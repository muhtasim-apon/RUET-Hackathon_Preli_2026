package engine

import (
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"nightwatch/internal/features"
	"nightwatch/internal/model"
	"nightwatch/internal/rules"
)

// hourKey buckets HOLD capacity by the Dhaka clock hour of the event (PS §10.3).
func hourKey(t time.Time) string { return t.In(model.Dhaka).Format("2006-01-02T15") }

func encode(r *model.Response) Result {
	r.Normalize()
	b, err := json.Marshal(r)
	if err != nil {
		return Result{500, model.ErrorBody("INTERNAL")}
	}
	return Result{200, b}
}

// moneyIn: step 1 of the pipeline — always credited, even into a frozen account.
func (s *Session) moneyIn(ev *model.Event) Result {
	acct := ev.Str("account_id")
	s.bal[acct] += ev.Amount()
	b := s.bal[acct]
	return encode(&model.Response{
		Decision: model.Approve, ReasonCodes: []string{model.ReasonNone},
		BalanceAfter: &b,
		Explanation:  fmt.Sprintf("APPROVE: %s of %d Taka credited to %s; money coming in is always credited, no rules run.", ev.Type, ev.Amount(), acct),
	})
}

// moneyOut runs PS §10.2 steps 2–7.
func (s *Session) moneyOut(ev *model.Event) Result {
	acct := ev.Str("account_id")
	amt := ev.Amount()
	avail := s.bal[acct]

	if s.frozen[acct] { // step 2
		b := avail
		return encode(&model.Response{Decision: model.Decline, ReasonCodes: []string{model.ReasonFrozen}, BalanceAfter: &b,
			Explanation: fmt.Sprintf("DECLINE (ACCOUNT_FROZEN): account %s was frozen earlier tonight.", acct)})
	}
	if avail < amt { // step 3
		b := avail
		return encode(&model.Response{Decision: model.Decline, ReasonCodes: []string{model.ReasonInsufficient}, BalanceAfter: &b,
			Explanation: fmt.Sprintf("DECLINE (INSUFFICIENT_FUNDS): available balance %d is lower than the amount %d.", avail, amt)})
	}

	// step 4: rule engine
	s.comp.Refresh(s.ruleset) // late-bind rules whose compilation missed the budget
	src := &factSource{s: s, ev: ev, balance: avail, cache: map[string]model.Val{}}
	res := s.ruleset.Evaluate(src)
	decision, reasons := res.Decision, res.Reasons
	note := ""

	// step 5: analyst capacity
	if decision == model.Hold {
		k := hourKey(ev.TS)
		if s.holdCount[k] >= s.holdCap {
			decision, reasons = model.Approve, []string{model.ReasonHoldCap}
			note = fmt.Sprintf(" The analysts' capacity of %d holds for hour %s was already used, so it is approved.", s.holdCap, k)
		} else {
			s.holdCount[k]++
		}
	}

	// step 6: freeze
	actions := []model.Action{}
	if decision == model.Decline && res.FreezeMatched {
		actions = append(actions, model.Action{Type: "FREEZE", AccountID: acct})
		s.frozen[acct] = true
	}

	// step 7: money effect
	internalTo := ""
	if ev.Type == model.TTransfer && ev.Str("rail") == "INTERNAL" {
		internalTo = ev.Str("counterparty.account_id")
	}
	switch decision {
	case model.Approve:
		s.bal[acct] -= amt
		if internalTo != "" {
			s.bal[internalTo] += amt
		}
	case model.Hold:
		s.bal[acct] -= amt
		s.holds[ev.Seq] = &hold{account: acct, amount: amt, open: true, internalTo: internalTo}
	}
	b := s.bal[acct]
	return encode(&model.Response{
		Decision: decision, ReasonCodes: reasons, MatchedRules: res.Matched, Actions: actions,
		BalanceAfter: &b, Facts: res.Facts,
		Explanation: explain(decision, reasons, res, s.ruleset, len(actions) > 0) + note,
	})
}

// verdict applies an ANALYST_VERDICT (PS §10.4).
func (s *Session) verdict(ev *model.Event) {
	ref := ev.Get("ref_seq").I
	v := ev.Str("verdict")
	target, ok := s.bySeq[ref]
	if !ok {
		return // never processed, given up or still in the future: no effect
	}
	if v == "FRAUD" && target.Type == model.TTransfer {
		if cp := target.Str("counterparty.account_id"); cp != "" {
			s.fraudPayees[cp] = true
		}
	}
	h, ok := s.holds[ref]
	if !ok || !h.open {
		return
	}
	h.open = false
	if v == "FRAUD" {
		s.bal[h.account] += h.amount // released
	} else if v == "LEGIT" && h.internalTo != "" {
		s.bal[h.internalTo] += h.amount // captured; internal payee credited now
	}
}

func explain(decision string, reasons []string, res rules.Result, rs *rules.Ruleset, froze bool) string {
	var sb strings.Builder
	if len(res.Matched) == 0 {
		fmt.Fprintf(&sb, "%s by ruleset default (%s); no rule matched", decision, strings.Join(reasons, ","))
	} else {
		fmt.Fprintf(&sb, "%s by %s (%s)", decision, strings.Join(res.Matched, ", "), strings.Join(reasons, ","))
	}
	if froze {
		sb.WriteString("; account frozen")
	}
	if len(res.Facts) > 0 {
		keys := make([]string, 0, len(res.Facts))
		for k := range res.Facts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			v := res.Facts[k]
			if v == nil {
				parts = append(parts, k+"=null")
			} else {
				parts = append(parts, fmt.Sprintf("%s=%v", k, v))
			}
		}
		sb.WriteString("; facts: " + strings.Join(parts, ", "))
	}
	sb.WriteString(".")
	return sb.String()
}

// factSource resolves facts for the current money-out event (RL §1.5).
type factSource struct {
	s       *Session
	ev      *model.Event
	balance int64
	cache   map[string]model.Val
}

func (f *factSource) Fact(name string) model.Val {
	if v, ok := f.cache[name]; ok {
		return v
	}
	v := f.compute(name)
	f.cache[name] = v
	return v
}

func (f *factSource) compute(name string) model.Val {
	ev := f.ev
	switch rules.FactClass(name) {
	case "event":
		return ev.Get(strings.TrimPrefix(name, "event."))
	case "feature":
		return features.Compute(name, ev, f.s.hist)
	case "builtin":
		return f.builtin(name)
	}
	return model.Missing()
}

func (f *factSource) builtin(name string) model.Val {
	ev := f.ev
	if !model.IsMoneyOut(ev.Type) {
		return model.Missing()
	}
	isTransfer := ev.Type == model.TTransfer
	switch name {
	case "account.balance":
		return model.Int(f.balance)
	case "txn.hour":
		return model.Int(int64(ev.TS.In(model.Dhaka).Hour()))
	case "txn.geo_is_home":
		geo := ev.Get("geo")
		home := ev.Get("customer.home_geo")
		if geo.K != model.KString || home.K != model.KString {
			return model.Missing()
		}
		return model.Bool(geo.S == home.S)
	case "txn.amount_pct_of_monthly_avg":
		amt := ev.Get("amount")
		avg := ev.Get("customer.avg_monthly_out")
		if amt.K != model.KInt {
			return model.Missing()
		}
		d := int64(1)
		if avg.K == model.KInt && avg.I > 1 {
			d = avg.I
		}
		q := new(big.Int).Mul(big.NewInt(amt.I), big.NewInt(100))
		q.Div(q, big.NewInt(d)) // both non-negative → floor
		if !q.IsInt64() {
			return model.Missing()
		}
		return model.Int(q.Int64())
	case "counterparty.is_new":
		if !isTransfer {
			return model.Missing()
		}
		fs := ev.Get("counterparty.first_seen")
		if fs.K == model.KMissing {
			return model.Missing()
		}
		return model.Bool(fs.K == model.KNull)
	case "counterparty.first_seen_days":
		if !isTransfer {
			return model.Missing()
		}
		fs := ev.Get("counterparty.first_seen")
		if fs.K != model.KString {
			return model.Missing()
		}
		d, err := time.ParseInLocation("2006-01-02", fs.S, model.Dhaka)
		if err != nil {
			return model.Missing()
		}
		y, m, dd := ev.TS.In(model.Dhaka).Date()
		today := time.Date(y, m, dd, 0, 0, 0, 0, model.Dhaka)
		return model.Int(int64(today.Sub(d).Hours() / 24))
	case "counterparty.confirmed_fraud":
		if !isTransfer {
			return model.Missing()
		}
		return model.Bool(f.s.fraudPayees[ev.Str("counterparty.account_id")])
	case "counterparty.mins_since_beneficiary_add":
		if !isTransfer {
			return model.Missing()
		}
		cp := ev.Get("counterparty.account_id")
		cust := ev.Get("customer.id")
		if cp.Absent() || cust.Absent() {
			return model.Missing()
		}
		for i := len(f.s.hist) - 1; i >= 0; i-- {
			h := f.s.hist[i]
			if h.Type != model.TBeneficiaryAdd {
				continue
			}
			if !h.Get("customer.id").Equal(cust) || !h.Get("beneficiary.account_id").Equal(cp) {
				continue
			}
			return model.Int(features.MinutesBetween(h.TS, ev.TS))
		}
		return model.Missing()
	}
	return model.Missing()
}
