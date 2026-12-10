package rules

import (
	"encoding/json"
	"testing"

	"nightwatch/internal/model"
)

type facts map[string]model.Val

func (f facts) Fact(name string) model.Val {
	if v, ok := f[name]; ok {
		return v
	}
	return model.Missing()
}

func num(s string) json.Number { return json.Number(s) }

// TestEvalLeafStrict covers the strict operator semantics of RL §1.4: every
// operator except is_missing is false on a missing, null or wrong-typed fact
// (including neq and not_in), and there is no type coercion.
func TestEvalLeafStrict(t *testing.T) {
	cases := []struct {
		name  string
		fact  model.Val
		op    string
		value any
		want  bool
	}{
		{"eq int", model.Int(5), "eq", num("5"), true},
		{"eq int vs string", model.Int(5), "eq", "5", false},
		{"eq bool vs 1", model.Bool(true), "eq", num("1"), false},
		{"neq same", model.Str("a"), "neq", "b", true},
		{"neq on missing is false", model.Missing(), "neq", "b", false},
		{"neq on null is false", model.Null(), "neq", "b", false},
		{"neq wrong type is false", model.Int(1), "neq", "1", false},
		{"gt", model.Int(10), "gt", num("9"), true},
		{"gte boundary", model.Int(10), "gte", num("10"), true},
		{"lt boundary", model.Int(10), "lt", num("10"), false},
		{"lte boundary", model.Int(10), "lte", num("10"), true},
		{"gt on string is false", model.Str("10"), "gt", num("9"), false},
		{"gt on bool is false", model.Bool(true), "gt", num("0"), false},
		{"int64 above 2^53", model.Int(9007199254740993), "gt", num("9007199254740992"), true},
		{"in", model.Str("NPSB"), "in", []any{"BEFTN", "NPSB"}, true},
		{"in no cross-type", model.Int(1), "in", []any{"1", true}, false},
		{"in empty list", model.Str("x"), "in", []any{}, false},
		{"not_in empty list", model.Str("x"), "not_in", []any{}, true},
		{"not_in on missing is false", model.Missing(), "not_in", []any{"x"}, false},
		{"contains_any ignores case", model.Str("You WON the Lottery"), "contains_any", []any{"lottery"}, true},
		{"contains_any bangla NFC", model.Str("পুরস্কার জিতেছেন"), "contains_any", []any{"পুরস্কার"}, true},
		{"contains_any empty list", model.Str("abc"), "contains_any", []any{}, false},
		{"contains_any empty string element", model.Str("abc"), "contains_any", []any{""}, true},
		{"contains_any on int", model.Int(5), "contains_any", []any{"5"}, false},
		{"is_missing missing", model.Missing(), "is_missing", nil, true},
		{"is_missing null", model.Null(), "is_missing", nil, true},
		{"is_missing present", model.Str(""), "is_missing", nil, false},
	}
	for _, c := range cases {
		if got := EvalLeaf(c.fact, c.op, c.value); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestGroupsAndNot(t *testing.T) {
	src := facts{}
	if !(&Node{Kind: "all"}).Eval(src) {
		t.Error("empty all must be true")
	}
	if (&Node{Kind: "any"}).Eval(src) {
		t.Error("empty any must be false")
	}
	// not(neq on a missing fact) is true: neq is false on missing.
	n := &Node{Kind: "not", Kids: []*Node{{Kind: "leaf", Fact: "event.memo", Op: "neq", Value: "x"}}}
	if !n.Eval(src) {
		t.Error("not(false) must be true")
	}
}

func TestParseNodeRejectsBadShapes(t *testing.T) {
	bad := []string{
		`{"fact":"event.amount","op":"approx","value":1}`,
		`{"fact":"event.amount","op":"in","value":5}`,
		`{"all":[{"all":[{"all":[{"all":[{"all":[{"all":[{"all":[{"all":[{"all":[{"fact":"a","op":"eq","value":1}]}]}]}]}]}]}]}]}]}`,
	}
	for _, s := range bad {
		var x any
		d := json.NewDecoder(stringsReader(s))
		d.UseNumber()
		if err := d.Decode(&x); err != nil {
			t.Fatal(err)
		}
		if _, err := ParseNode(x); err == nil {
			t.Errorf("ParseNode accepted %s", s)
		}
	}
}

func rule(id string, prio int64, when *Node, dec, reason string, freeze, stop bool) *Rule {
	return &Rule{ID: id, Priority: prio, Enabled: true, When: when, Decision: dec,
		Reason: reason, Freeze: freeze, Stop: stop, Compiled: true}
}

var always = &Node{Kind: "all"}
var never = &Node{Kind: "any"}

// TestEvaluatePolicy covers rule order, stop, disabled and uncompiled rules,
// the default, and decision D1 per the organisers' clarification: the strictest
// matched decision wins, and reason_codes come only from matched rules with
// that decision (evaluation order, de-duplicated, NONE dropped).
func TestEvaluatePolicy(t *testing.T) {
	rs := &Ruleset{DefaultDecision: model.Approve, DefaultReason: model.ReasonNone}
	rs.Rules = []*Rule{
		rule("R-B", 10, always, model.Hold, "MULE_ACTIVITY", false, false),
		rule("R-A", 10, always, model.Approve, "NONE", false, false),
		rule("R-C", 20, always, model.Decline, "ACCOUNT_TAKEOVER", true, true),
		rule("R-D", 30, always, model.Decline, "CARD_TESTING", false, false), // after stop
	}
	off := rule("R-0", 1, always, model.Decline, "X", false, true)
	off.Enabled = false
	broken := rule("R-1", 2, always, model.Decline, "Y", false, true)
	broken.Compiled = false
	rs.Rules = append(rs.Rules, off, broken)
	SortRules(rs.Rules)

	res := rs.Evaluate(facts{})
	if got, want := res.Matched, []string{"R-A", "R-B", "R-C"}; !equal(got, want) {
		t.Fatalf("matched %v, want %v", got, want)
	}
	if res.Decision != model.Decline || !res.FreezeMatched {
		t.Fatalf("decision %s freeze %v", res.Decision, res.FreezeMatched)
	}
	if got, want := res.Reasons, []string{"ACCOUNT_TAKEOVER"}; !equal(got, want) {
		t.Fatalf("reasons %v, want %v (the HOLD rule's reason must not appear)", got, want)
	}

	// Two DECLINE rules and a HOLD rule: both DECLINE reasons, in order, deduped.
	multi := &Ruleset{DefaultDecision: model.Approve, DefaultReason: model.ReasonNone, Rules: []*Rule{
		rule("R-1", 1, always, model.Decline, "CARD_TESTING", false, false),
		rule("R-2", 2, always, model.Hold, "MULE_ACTIVITY", false, false),
		rule("R-3", 3, always, model.Decline, "ACCOUNT_TAKEOVER", false, false),
		rule("R-4", 4, always, model.Decline, "CARD_TESTING", false, false),
	}}
	res = multi.Evaluate(facts{})
	if res.Decision != model.Decline || !equal(res.Reasons, []string{"CARD_TESTING", "ACCOUNT_TAKEOVER"}) ||
		!equal(res.Matched, []string{"R-1", "R-2", "R-3", "R-4"}) {
		t.Fatalf("multi: %+v", res)
	}

	// HOLD beats APPROVE: only the HOLD reason.
	hold := &Ruleset{DefaultDecision: model.Approve, DefaultReason: model.ReasonNone, Rules: []*Rule{
		rule("R-1", 1, always, model.Approve, "NONE", false, false),
		rule("R-2", 2, always, model.Hold, "DORMANT_REACTIVATION", false, false),
	}}
	res = hold.Evaluate(facts{})
	if res.Decision != model.Hold || !equal(res.Reasons, []string{"DORMANT_REACTIVATION"}) {
		t.Fatalf("hold: %+v", res)
	}

	none := &Ruleset{DefaultDecision: model.Hold, DefaultReason: "DORMANT_REACTIVATION",
		Rules: []*Rule{rule("R-X", 1, never, model.Decline, "X", false, false)}}
	res = none.Evaluate(facts{})
	if res.Decision != model.Hold || !equal(res.Reasons, []string{"DORMANT_REACTIVATION"}) || len(res.Matched) != 0 {
		t.Fatalf("default: %+v", res)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
