// Package compiler is the AI core: it turns each English rule text into a
// compiled rules.Rule with an LLM (Claude Haiku first, Gemini as fallback),
// checks the translation deterministically, and caches it by text.
package compiler

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"nightwatch/internal/model"
	"nightwatch/internal/rules"
)

//go:embed prompt.md
var SystemPrompt string

// Provider is one LLM backend.
type Provider interface {
	Name() string
	Complete(ctx context.Context, system, user string) (string, error)
}

// Compiled is the translation of one rule text.
type Compiled struct {
	When     *rules.Node
	Decision string
	Reason   string
	Freeze   bool
	Stop     bool
	Source   string
	Issues   []string // remaining validator warnings (empty = clean)
}

// Compiler implements engine.RuleCompiler.
type Compiler struct {
	providers  []Provider
	hedgeAfter time.Duration
	cache      sync.Map // sha256(text) → *Compiled
	sf         singleflight.Group
	sem        chan struct{}
	log        *slog.Logger
	down       sync.Map // provider name → time.Time until which it is skipped
	retry      sync.Map // text hash → time.Time of the last background retry
}

func New(log *slog.Logger, providers ...Provider) *Compiler {
	return &Compiler{providers: providers, hedgeAfter: 3500 * time.Millisecond,
		sem: make(chan struct{}, 16), log: log}
}

// SetHedge sets how long a provider may run before the next one starts too.
func (c *Compiler) SetHedge(d time.Duration) { c.hedgeAfter = d }

// Providers lists configured backends (for startup logs).
func (c *Compiler) Providers() []string {
	out := []string{}
	for _, p := range c.providers {
		out = append(out, p.Name())
	}
	return out
}

// CompileRuleset compiles a whole ruleset. It never fails: a rule that cannot
// be translated in time is kept with Compiled=false and never matches (D4).
func (c *Compiler) CompileRuleset(ctx context.Context, raw map[string]any) *rules.Ruleset {
	rs := &rules.Ruleset{DefaultDecision: model.Approve, DefaultReason: model.ReasonNone}
	if raw == nil {
		return rs
	}
	if v, ok := raw["version"].(string); ok {
		rs.Version = v
	}
	if d, ok := raw["default"].(map[string]any); ok {
		if s, ok := d["decision"].(string); ok && validDecision[s] {
			rs.DefaultDecision = s
		}
		if s, ok := d["reason"].(string); ok && validReason[s] {
			rs.DefaultReason = s
		}
	}
	list, _ := raw["rules"].([]any)
	var wg sync.WaitGroup
	for _, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		r := &rules.Rule{Enabled: true}
		r.ID, _ = m["id"].(string)
		if n, ok := m["priority"].(json.Number); ok {
			r.Priority, _ = n.Int64()
		}
		if b, ok := m["enabled"].(bool); ok {
			r.Enabled = b
		}
		r.Text, _ = m["text"].(string)
		rs.Rules = append(rs.Rules, r)

		// Already-structured rule (not expected, but free to support).
		if when, ok := m["when"]; ok {
			if n, err := rules.ParseNode(when); err == nil {
				r.When, r.Compiled = n, true
				if then, ok := m["then"].(map[string]any); ok {
					r.Decision, _ = then["decision"].(string)
					r.Reason, _ = then["reason"].(string)
					r.Freeze, _ = then["freeze"].(bool)
				}
				r.Stop, _ = m["stop"].(bool)
				r.Source = "structured"
				continue
			}
		}
		if r.Text == "" {
			continue
		}
		if !r.Enabled {
			// Never evaluated; warm the cache in the background for a later update.
			go func(text string) {
				bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				_, _ = c.CompileText(bg, text)
			}(r.Text)
			continue
		}
		wg.Add(1)
		go func(r *rules.Rule) {
			defer wg.Done()
			cr, err := c.CompileText(ctx, r.Text)
			if err != nil {
				c.log.Error("rule not compiled; it will never match", "rule", r.ID, "err", err.Error())
				return
			}
			r.When, r.Decision, r.Reason, r.Freeze, r.Stop = cr.When, cr.Decision, cr.Reason, cr.Freeze, cr.Stop
			r.Source, r.Compiled = cr.Source, true
		}(r)
	}
	wg.Wait()
	rules.SortRules(rs.Rules)
	rs.ComputeFactKeys()
	for _, r := range rs.Rules {
		if r.Compiled {
			b, _ := json.Marshal(r.When.ToJSON())
			c.log.Info("rule compiled", "version", rs.Version, "rule", r.ID, "source", r.Source,
				"decision", r.Decision, "reason", r.Reason, "freeze", r.Freeze, "stop", r.Stop, "when", string(b))
		}
	}
	return rs
}

// CompileText translates one rule text, using the cache and singleflight.
func (c *Compiler) CompileText(ctx context.Context, text string) (*Compiled, error) {
	key := hashText(text)
	if v, ok := c.cache.Load(key); ok {
		return v.(*Compiled), nil
	}
	ch := c.sf.DoChan(key, func() (any, error) {
		// Detach from the caller: callers stop waiting at their own deadline,
		// but the compilation keeps going (up to lateBudget) so the cache is
		// filled and nights that timed out bind the rule late (Refresh).
		cctx, cancel := context.WithTimeout(context.Background(), lateBudget)
		defer cancel()
		cr, err := c.translate(cctx, text)
		if err == nil && len(cr.Issues) == 0 {
			c.cache.Store(key, cr)
		} else if err == nil {
			c.cache.Store(key, cr) // best effort; still better than nothing
		}
		return cr, err
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(*Compiled), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// lateBudget bounds a compilation that outlives the request that started it.
const lateBudget = 30 * time.Second

// Refresh binds rules of a live ruleset whose compilation missed the reply
// budget, as soon as the background compilation has finished (late binding),
// and re-starts a failed compilation at most every 5 s. It never blocks; it
// is called by the night's actor before each rule evaluation.
func (c *Compiler) Refresh(rs *rules.Ruleset) {
	changed := false
	for _, r := range rs.Rules {
		if r.Compiled || !r.Enabled || r.Text == "" {
			continue
		}
		key := hashText(r.Text)
		if v, ok := c.cache.Load(key); ok {
			cr := v.(*Compiled)
			r.When, r.Decision, r.Reason, r.Freeze, r.Stop = cr.When, cr.Decision, cr.Reason, cr.Freeze, cr.Stop
			r.Source, r.Compiled = cr.Source+" (late)", true
			changed = true
			c.log.Info("rule bound late", "version", rs.Version, "rule", r.ID, "source", cr.Source)
			continue
		}
		if last, ok := c.retry.Load(key); ok && time.Since(last.(time.Time)) < 5*time.Second {
			continue
		}
		c.retry.Store(key, time.Now())
		go func(text string) {
			bg, cancel := context.WithTimeout(context.Background(), lateBudget)
			defer cancel()
			_, _ = c.CompileText(bg, text)
		}(r.Text)
	}
	if changed {
		rs.ComputeFactKeys()
	}
}

func hashText(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

type attemptResult struct {
	cr  *Compiled
	err error
	who string
}

// downFor is how long a provider that just failed (spend limit, outage, bad
// key) is skipped over: the next provider starts immediately instead of
// waiting for it to fail again.
const downFor = 30 * time.Second

func (c *Compiler) isDown(p Provider) bool {
	v, ok := c.down.Load(p.Name())
	return ok && time.Now().Before(v.(time.Time))
}

// translate races the providers: the primary starts at once; the fallback
// starts when the primary fails or after hedgeAfter. First clean answer wins.
func (c *Compiler) translate(ctx context.Context, text string) (*Compiled, error) {
	if len(c.providers) == 0 {
		return nil, errors.New("no LLM provider configured")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan attemptResult, len(c.providers))
	started := 0
	start := func(i int) {
		started++
		p := c.providers[i]
		go func() {
			r := c.attempt(ctx, p, text)
			r.who = p.Name()
			results <- r
		}()
	}
	start(0)
	next := 1
	for next < len(c.providers) && c.isDown(c.providers[next-1]) {
		start(next) // previous provider failed recently: don't wait for it
		next++
	}
	var hedge <-chan time.Time
	if next < len(c.providers) {
		t := time.NewTimer(c.hedgeAfter)
		defer t.Stop()
		hedge = t.C
	}
	var best *Compiled
	var errs []string
	for done := 0; done < started || next < len(c.providers); {
		if done == started && next < len(c.providers) {
			start(next) // everything running has finished without a clean answer
			next++
			continue
		}
		select {
		case <-hedge:
			hedge = nil
			if next < len(c.providers) {
				start(next)
				next++
			}
		case r := <-results:
			done++
			if r.err != nil {
				errs = append(errs, r.err.Error())
				if !errors.Is(r.err, context.Canceled) && !errors.Is(r.err, context.DeadlineExceeded) {
					c.down.Store(r.who, time.Now().Add(downFor))
				}
				continue
			}
			c.down.Delete(r.who)
			if len(r.cr.Issues) == 0 {
				return r.cr, nil
			}
			if best == nil || len(r.cr.Issues) < len(best.Issues) {
				best = r.cr
			}
		case <-ctx.Done():
			if best != nil {
				return best, nil
			}
			return nil, fmt.Errorf("compile deadline: %v (%s)", ctx.Err(), strings.Join(errs, "; "))
		}
	}
	if best != nil {
		return best, nil
	}
	return nil, fmt.Errorf("all providers failed: %s", strings.Join(errs, "; "))
}

// attempt asks one provider, validates, and retries once with feedback.
func (c *Compiler) attempt(ctx context.Context, p Provider, text string) attemptResult {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return attemptResult{err: ctx.Err()}
	}
	user := "Rule text:\n" + text
	var best *Compiled
	for try := 0; try < 2; try++ {
		t0 := time.Now()
		out, err := p.Complete(ctx, SystemPrompt, user)
		ms := time.Since(t0).Milliseconds()
		if err != nil {
			c.log.Warn("llm call failed", "provider", p.Name(), "ms", ms, "err", err.Error())
			if best != nil {
				return attemptResult{cr: best}
			}
			return attemptResult{err: fmt.Errorf("%s: %w", p.Name(), err)}
		}
		cr, perr := ParseOutput(out, text)
		if perr != nil {
			c.log.Warn("llm output rejected", "provider", p.Name(), "ms", ms, "err", perr.Error(), "out", trunc(out, 400))
			user = "Rule text:\n" + text + "\n\nYour previous answer was not valid: " + perr.Error() + "\nReturn only the corrected JSON object."
		} else {
			cr.Source = p.Name()
			c.log.Info("llm translated", "provider", p.Name(), "ms", ms, "issues", strings.Join(cr.Issues, " | "))
			if len(cr.Issues) == 0 {
				return attemptResult{cr: cr}
			}
			if best == nil || len(cr.Issues) < len(best.Issues) {
				best = cr
			}
			user = "Rule text:\n" + text + "\n\nYour previous answer:\n" + trunc(out, 3000) +
				"\n\nA checker found these problems:\n- " + strings.Join(cr.Issues, "\n- ") +
				"\nRe-read the rule text and the keyword table. Return only the corrected JSON object (if your answer was right, return it unchanged)."
		}
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < 2500*time.Millisecond {
			break
		}
	}
	if best != nil {
		return attemptResult{cr: best}
	}
	return attemptResult{err: fmt.Errorf("%s: no valid output", p.Name())}
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

var validDecision = map[string]bool{model.Approve: true, model.Hold: true, model.Decline: true}
var validReason = map[string]bool{"ACCOUNT_TAKEOVER": true, "MULE_ACTIVITY": true, "SOCIAL_ENGINEERING_SCAM": true,
	"CARD_TESTING": true, "DORMANT_REACTIVATION": true, "NONE": true}

// ParseOutput decodes the model's JSON, validates it and applies the
// deterministic outcome extractor. A hard error means "unusable".
func ParseOutput(out, text string) (*Compiled, error) {
	js := extractJSON(out)
	if js == "" {
		return nil, errors.New("no JSON object found")
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(js)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("invalid JSON: %v", err)
	}
	if then, ok := m["then"].(map[string]any); ok { // tolerate {when, then:{...}, stop}
		for k, v := range then {
			if _, exists := m[k]; !exists {
				m[k] = v
			}
		}
	}
	whenRaw, ok := m["when"]
	if !ok {
		return nil, errors.New(`missing "when"`)
	}
	when, err := rules.ParseNode(whenRaw)
	if err != nil {
		return nil, fmt.Errorf("bad condition: %v", err)
	}
	cr := &Compiled{When: when}
	cr.Decision, _ = m["decision"].(string)
	cr.Reason, _ = m["reason"].(string)
	cr.Freeze, _ = m["freeze"].(bool)
	cr.Stop, _ = m["stop"].(bool)

	// Deterministic outcome words override the model when unambiguous.
	o := ExtractOutcome(text)
	if o.Decision != "" {
		cr.Decision = o.Decision
	}
	if o.Reason != "" {
		cr.Reason = o.Reason
	}
	if o.Freeze != nil {
		cr.Freeze = *o.Freeze
	}
	if o.Stop != nil {
		cr.Stop = *o.Stop
	}
	if !validDecision[cr.Decision] {
		return nil, fmt.Errorf("decision %q is not APPROVE/HOLD/DECLINE", cr.Decision)
	}
	if !validReason[cr.Reason] {
		return nil, fmt.Errorf("reason %q is not a valid reason code", cr.Reason)
	}
	cr.Issues = Check(cr.When, text)
	return cr, nil
}

func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	i := strings.Index(s, "{")
	j := strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return ""
	}
	return s[i : j+1]
}

// Warmer is implemented by providers that can prepare themselves (prompt
// cache, connection, key checks) before the first real request.
type Warmer interface {
	Warm(ctx context.Context) error
}

const warmText = "Approve it with no fraud reason and keep checking the rest if all of an empty list of conditions are met, which is always true."

// Warm prepares every provider once at boot and keeps prompt caches alive.
func (c *Compiler) Warm(every time.Duration) {
	run := func() {
		for _, p := range c.providers {
			w, ok := p.(Warmer)
			if !ok {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			t0 := time.Now()
			err := w.Warm(ctx)
			cancel()
			if err != nil {
				c.down.Store(p.Name(), time.Now().Add(downFor))
				c.log.Warn("warm-up failed", "provider", p.Name(), "ms", time.Since(t0).Milliseconds(), "err", err.Error())
			} else {
				c.log.Info("warm-up ok", "provider", p.Name(), "ms", time.Since(t0).Milliseconds())
			}
		}
	}
	go func() {
		run()
		if every <= 0 {
			return
		}
		t := time.NewTicker(every)
		defer t.Stop()
		for range t.C {
			run()
		}
	}()
}
