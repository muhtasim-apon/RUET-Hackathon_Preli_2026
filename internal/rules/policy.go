package rules

import "nightwatch/internal/model"

// ---------------------------------------------------------------------------
// Decision D1 — how several matched rules combine (organisers' clarification,
// 10 Dec 2026):
//   * final decision = the strictest matched decision (DECLINE > HOLD > APPROVE)
//   * reason_codes   = reasons only of the matched rules whose decision is that
//                      winning decision, in evaluation order, de-duplicated,
//                      NONE dropped; ["NONE"] if nothing is left
//   * no rule matched → ruleset default {decision, reason}
// ---------------------------------------------------------------------------

const (
	dedupeReasons  = true
	dropNoneReason = true
)

var severity = map[string]int{model.Approve: 0, model.Hold: 1, model.Decline: 2}

// Result is the outcome of the rule engine (PS §10.2 step 4).
type Result struct {
	Decision      string
	Reasons       []string
	Matched       []string
	FreezeMatched bool // some matched DECLINE rule has freeze:true
	Facts         map[string]any
}

// Evaluate runs the live ruleset for one money-out event.
func (rs *Ruleset) Evaluate(src FactSource) Result {
	res := Result{Matched: []string{}}
	best := -1
	type hit struct{ decision, reason string }
	var hits []hit
	for _, r := range rs.Rules {
		if !r.Enabled || !r.Compiled {
			continue
		}
		if !r.When.Eval(src) {
			continue
		}
		res.Matched = append(res.Matched, r.ID)
		hits = append(hits, hit{r.Decision, r.Reason})
		if s, ok := severity[r.Decision]; ok && s > best {
			best = s
			res.Decision = r.Decision
		}
		if r.Decision == model.Decline && r.Freeze {
			res.FreezeMatched = true
		}
		if r.Stop {
			break
		}
	}
	if len(res.Matched) == 0 {
		res.Decision = rs.DefaultDecision
		res.Reasons = []string{rs.DefaultReason}
	} else {
		var reasons []string
		for _, h := range hits {
			if h.decision == res.Decision { // only rules that share the winning decision
				reasons = append(reasons, h.reason)
			}
		}
		res.Reasons = combineReasons(reasons)
	}
	if res.Decision == "" {
		res.Decision = model.Approve
	}
	if len(res.Reasons) == 0 || res.Reasons[0] == "" {
		res.Reasons = []string{model.ReasonNone}
	}
	res.Facts = make(map[string]any, len(rs.FactKeys))
	for _, k := range rs.FactKeys {
		res.Facts[k] = src.Fact(k).JSON()
	}
	return res
}

func combineReasons(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, r := range in {
		if dropNoneReason && r == model.ReasonNone {
			continue
		}
		if dedupeReasons && seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	if len(out) == 0 {
		return []string{model.ReasonNone}
	}
	return out
}
