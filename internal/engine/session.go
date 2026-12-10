package engine

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"nightwatch/internal/model"
	"nightwatch/internal/rules"
)

// compile budget: the whole /decide reply must arrive within 8 s (PS §12).
const compileBudget = 6500 * time.Millisecond

// replyCap is a safety net; the gap timer guarantees much faster progress.
const replyCap = 7600 * time.Millisecond

type request struct {
	ev    *model.Event
	reply chan Result
}

type stored struct {
	payloadKey string
	res        Result
}

type pending struct {
	ev      *model.Event
	waiters []chan Result
	future  *rulesFuture // speculative compile for RULES_UPDATE / SESSION_START
}

type rulesFuture struct {
	done chan struct{}
	rs   *rules.Ruleset
}

type hold struct {
	account    string
	amount     int64
	open       bool
	internalTo string
}

// Session is one night. All fields below inbox are owned by the run goroutine.
type Session struct {
	id      string
	inbox   chan request
	quit    chan struct{}
	stopped chan struct{}
	active  atomic.Int64
	comp    RuleCompiler
	log     *slog.Logger

	// config
	holdCap  int64
	gap      time.Duration
	accounts map[string]bool

	// sequencer
	nextSeq   int64
	processed map[int64]*stored
	pend      map[int64]*pending
	timer     *time.Timer
	timerC    <-chan time.Time

	// bank state
	bal         map[string]int64
	frozen      map[string]bool
	holds       map[int64]*hold
	holdCount   map[string]int64
	fraudPayees map[string]bool
	hist        []*model.Event
	bySeq       map[int64]*model.Event
	ruleset     *rules.Ruleset
}

func newSession(start *model.Event, comp RuleCompiler, log *slog.Logger) *Session {
	s := &Session{
		id: start.SessionID, inbox: make(chan request, 512), quit: make(chan struct{}),
		stopped: make(chan struct{}), comp: comp, log: log,
		accounts: map[string]bool{}, processed: map[int64]*stored{}, pend: map[int64]*pending{},
		bal: map[string]int64{}, frozen: map[string]bool{}, holds: map[int64]*hold{},
		holdCount: map[string]int64{}, fraudPayees: map[string]bool{}, bySeq: map[int64]*model.Event{},
		nextSeq: start.Seq, gap: 1500 * time.Millisecond,
	}
	if s.nextSeq < 1 {
		s.nextSeq = 1
	}
	if v := start.Get("config.hold_capacity_per_hour"); v.K == model.KInt {
		s.holdCap = v.I
	}
	if v := start.Get("config.gap_timeout_ms"); v.K == model.KInt {
		s.gap = time.Duration(v.I) * time.Millisecond
	}
	if accts, ok := start.Raw["config"].(map[string]any)["accounts"].([]any); ok {
		for _, a := range accts {
			am := a.(map[string]any)
			id, _ := am["account_id"].(string)
			s.accounts[id] = true
			s.bal[id] = model.FromJSON(am["balance"]).I
		}
	}
	s.ruleset = &rules.Ruleset{DefaultDecision: model.Approve, DefaultReason: model.ReasonNone}
	s.touch()
	return s
}

func (s *Session) touch()                { s.active.Store(time.Now().UnixNano()) }
func (s *Session) lastActive() time.Time { return time.Unix(0, s.active.Load()) }
func (s *Session) stop()                 { close(s.quit) }

// submit hands the event to the actor and waits for its reply.
// ok=false means the actor is gone (evicted).
func (s *Session) submit(ev *model.Event) (Result, bool) {
	s.touch()
	r := request{ev: ev, reply: make(chan Result, 1)}
	select {
	case s.inbox <- r:
	case <-s.stopped:
		return Result{}, false
	}
	remaining := replyCap - time.Since(ev.Arrived)
	if remaining < 100*time.Millisecond {
		remaining = 100 * time.Millisecond
	}
	select {
	case res := <-r.reply:
		return res, true
	case <-time.After(remaining):
		s.log.Error("reply timeout", "session", s.id, "seq", ev.Seq)
		return Result{503, model.ErrorBody("TIMEOUT")}, true
	}
}

func (s *Session) run() {
	defer close(s.stopped)
	for {
		select {
		case <-s.quit:
			return
		case r := <-s.inbox:
			s.safe(func() { s.handle(r) })
		case <-s.timerC:
			s.timerC = nil
			s.safe(s.onGap)
		}
	}
}

// safe keeps one bad event from killing the whole night.
func (s *Session) safe(f func()) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Error("panic in session", "session", s.id, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		}
	}()
	f()
}

func (s *Session) handle(r request) {
	ev := r.ev
	// UNKNOWN_ACCOUNT needs the night's config (PS §8.4).
	if model.IsMoney(ev.Type) {
		if !s.accounts[ev.Str("account_id")] {
			r.reply <- Result{400, model.ErrorBody(model.ErrUnknownAccount)}
			return
		}
		if ev.Type == model.TTransfer && ev.Str("rail") == "INTERNAL" && !s.accounts[ev.Str("counterparty.account_id")] {
			r.reply <- Result{400, model.ErrorBody(model.ErrUnknownAccount)}
			return
		}
	}
	if st, ok := s.processed[ev.Seq]; ok { // duplicate of a processed event
		if st.payloadKey == ev.PayloadKey {
			r.reply <- st.res
		} else {
			r.reply <- Result{409, model.ErrorBody(model.ErrPayloadMismatch)}
		}
		return
	}
	if p, ok := s.pend[ev.Seq]; ok { // duplicate of a buffered event
		if p.ev.PayloadKey == ev.PayloadKey {
			p.waiters = append(p.waiters, r.reply)
		} else {
			r.reply <- Result{409, model.ErrorBody(model.ErrPayloadMismatch)}
		}
		return
	}
	if ev.Seq < s.nextSeq { // its slot was given up
		r.reply <- Result{409, model.ErrorBody(model.ErrStaleSeq)}
		return
	}
	p := &pending{ev: ev, waiters: []chan Result{r.reply}}
	if ev.Type == model.TRulesUpdate || ev.Type == model.TSessionStart {
		p.future = s.startCompile(ev) // compile speculatively, even while buffered
	}
	s.pend[ev.Seq] = p
	s.drain()
}

func (s *Session) startCompile(ev *model.Event) *rulesFuture {
	f := &rulesFuture{done: make(chan struct{})}
	var raw map[string]any
	if ev.Type == model.TRulesUpdate {
		raw, _ = ev.Raw["rules"].(map[string]any)
	} else {
		raw, _ = ev.Raw["config"].(map[string]any)["rules"].(map[string]any)
	}
	deadline := ev.Arrived.Add(compileBudget)
	go func() {
		defer close(f.done)
		defer func() {
			if p := recover(); p != nil {
				s.log.Error("panic in compile", "panic", fmt.Sprint(p))
			}
		}()
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		f.rs = s.comp.CompileRuleset(ctx, raw)
	}()
	return f
}

// drain processes every buffered event whose turn has come.
func (s *Session) drain() {
	for {
		p, ok := s.pend[s.nextSeq]
		if !ok {
			break
		}
		delete(s.pend, s.nextSeq)
		var res Result
		s.safe(func() { res = s.process(p) })
		if res.Status == 0 {
			res = Result{200, model.AckBody}
		}
		s.processed[p.ev.Seq] = &stored{payloadKey: p.ev.PayloadKey, res: res}
		for _, w := range p.waiters {
			w <- res
		}
		s.nextSeq++
	}
	s.armGap()
}

// armGap starts the gap timer when something is buffered behind a missing seq.
func (s *Session) armGap() {
	if len(s.pend) == 0 {
		s.disarm()
		return
	}
	if s.timerC != nil {
		return
	}
	earliest := time.Time{}
	for _, p := range s.pend {
		if earliest.IsZero() || p.ev.Arrived.Before(earliest) {
			earliest = p.ev.Arrived
		}
	}
	wait := time.Until(earliest.Add(s.gap))
	if wait < 0 {
		wait = 0
	}
	s.timer = time.NewTimer(wait)
	s.timerC = s.timer.C
}

func (s *Session) disarm() {
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer, s.timerC = nil, nil
}

// onGap gives up every missing seq below the lowest buffered one (decision D3).
func (s *Session) onGap() {
	s.timer = nil
	if len(s.pend) == 0 {
		return
	}
	lowest := int64(-1)
	for seq := range s.pend {
		if lowest < 0 || seq < lowest {
			lowest = seq
		}
	}
	if lowest > s.nextSeq {
		s.log.Info("gap timeout: giving up seqs", "session", s.id, "from", s.nextSeq, "to", lowest-1)
		s.nextSeq = lowest
	}
	s.drain()
}

// process applies one event in its turn and returns its response.
func (s *Session) process(p *pending) Result {
	ev := p.ev
	defer func() {
		s.hist = append(s.hist, ev)
		s.bySeq[ev.Seq] = ev
	}()
	switch {
	case ev.Type == model.TSessionStart || ev.Type == model.TRulesUpdate:
		<-p.future.done
		if p.future.rs != nil {
			s.ruleset = p.future.rs
		}
		return Result{200, model.AckBody}
	case model.IsMoneyIn(ev.Type):
		return s.moneyIn(ev)
	case model.IsMoneyOut(ev.Type):
		return s.moneyOut(ev)
	case ev.Type == model.TAnalystVerdict:
		s.verdict(ev)
	}
	return Result{200, model.AckBody}
}
