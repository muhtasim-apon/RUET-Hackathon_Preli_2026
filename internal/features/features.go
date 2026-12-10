// Package features computes the f.* history features of the keyword table
// (Rule Language §1.6 and §2). Every feature is one row of a declarative table.
package features

import (
	"fmt"
	"time"

	"nightwatch/internal/model"
)

type aggKind int

const (
	aggCount     aggKind = iota
	aggDistinct          // number of different values of distinctPath
	aggSum               // sum of amount (events without amount skipped)
	aggMax               // largest amount
	aggLatest            // value at latestPath of the latest qualifying event
	aggMinsSince         // whole minutes since the latest qualifying event
)

type spec struct {
	types        map[string]bool
	key          string // shared key path ("account_id", "customer.id", ...)
	window       time.Duration
	filter       func(*model.Event) bool
	includeCur   bool
	agg          aggKind
	distinctPath string
	latestPath   string
	zeroIfNone   bool // false → missing if none
}

var outTypes = []string{model.TTransfer, model.TMFSCashout, model.TCardTxn, model.TBillPay}

func types(ts ...string) map[string]bool {
	m := map[string]bool{}
	for _, t := range ts {
		m[t] = true
	}
	return m
}

func failed(e *model.Event) bool {
	v := e.Get("success")
	return v.K == model.KBool && !v.B
}
func succeeded(e *model.Event) bool {
	v := e.Get("success")
	return v.K == model.KBool && v.B
}
func amountAtLeast(n int64) func(*model.Event) bool {
	return func(e *model.Event) bool { v := e.Get("amount"); return v.K == model.KInt && v.I >= n }
}
func amountAtMost(n int64) func(*model.Event) bool {
	return func(e *model.Event) bool { v := e.Get("amount"); return v.K == model.KInt && v.I <= n }
}
func newPayee(e *model.Event) bool { return e.Get("counterparty.first_seen").Absent() }

const min = time.Minute

var table = map[string]spec{
	"f.agents_90m":               {types: types(model.TMFSCashout), key: "account_id", window: 90 * min, includeCur: true, agg: aggDistinct, distinctPath: "agent_id", zeroIfNone: true},
	"f.bills_20m":                {types: types(model.TBillPay), key: "account_id", window: 20 * min, agg: aggCount, zeroIfNone: true},
	"f.card_30m":                 {types: types(model.TCardTxn), key: "card_id", window: 30 * min, agg: aggCount, zeroIfNone: true},
	"f.card_cnt_5m":              {types: types(model.TCardTxn), key: "card_id", window: 5 * min, agg: aggCount, zeroIfNone: true},
	"f.card_count_10m":           {types: types(model.TCardTxn), key: "card_id", window: 10 * min, agg: aggCount, zeroIfNone: true},
	"f.card_max_120m":            {types: types(model.TCardTxn), key: "card_id", window: 120 * min, includeCur: true, agg: aggMax},
	"f.card_max_30m":             {types: types(model.TCardTxn), key: "card_id", window: 30 * min, agg: aggMax},
	"f.card_txn_15m":             {types: types(model.TCardTxn), key: "card_id", window: 15 * min, agg: aggCount, zeroIfNone: true},
	"f.cash_count_60m":           {types: types(model.TMFSCashout), key: "customer.id", window: 60 * min, agg: aggCount, zeroIfNone: true},
	"f.cash_max_45m":             {types: types(model.TMFSCashout), key: "account_id", window: 45 * min, agg: aggMax},
	"f.cashouts_10m":             {types: types(model.TMFSCashout), key: "account_id", window: 10 * min, agg: aggCount, zeroIfNone: true},
	"f.cp_senders_30m":           {types: types(model.TTransfer), key: "counterparty.account_id", window: 30 * min, includeCur: true, agg: aggDistinct, distinctPath: "account_id", zeroIfNone: true},
	"f.cust_amt_60m":             {types: types(model.TTransfer, model.TLogin), key: "customer.id", window: 60 * min, agg: aggSum, zeroIfNone: true},
	"f.dev_big_60m":              {types: types(model.TTransfer, model.TMFSCashout), key: "device_id", window: 60 * min, filter: amountAtLeast(10000), agg: aggCount, zeroIfNone: true},
	"f.dev_fail_30m":             {types: types(model.TLogin), key: "device_id", window: 30 * min, filter: failed, agg: aggCount, zeroIfNone: true},
	"f.dev_people_60m":           {types: types(model.TLogin, model.TTransfer), key: "device_id", window: 60 * min, agg: aggDistinct, distinctPath: "customer.id", zeroIfNone: true},
	"f.devices_60m":              {types: types(model.TLogin), key: "customer.id", window: 60 * min, agg: aggDistinct, distinctPath: "device_id", zeroIfNone: true},
	"f.failed_25m":               {types: types(model.TLogin), key: "customer.id", window: 25 * min, filter: failed, agg: aggCount, zeroIfNone: true},
	"f.last_memo":                {types: types(model.TTransfer), key: "account_id", agg: aggLatest, latestPath: "memo"},
	"f.last_out_memo":            {types: types(model.TTransfer, model.TMFSCashout), key: "account_id", agg: aggLatest, latestPath: "memo"},
	"f.last_reset_method":        {types: types(model.TPasswordReset), key: "customer.id", agg: aggLatest, latestPath: "method"},
	"f.mins_since_device_change": {types: types(model.TDeviceChange), key: "customer.id", agg: aggMinsSince},
	"f.mins_since_fail":          {types: types(model.TLogin), key: "customer.id", filter: failed, agg: aggMinsSince},
	"f.mins_since_login":         {types: types(model.TLogin), key: "customer.id", filter: succeeded, agg: aggMinsSince},
	"f.mins_since_out":           {types: types(outTypes...), key: "account_id", agg: aggMinsSince},
	"f.mins_since_reset":         {types: types(model.TPasswordReset), key: "customer.id", agg: aggMinsSince},
	"f.mins_since_sim_swap":      {types: types(model.TSimSwap), key: "customer.id", agg: aggMinsSince},
	"f.new_device":               {types: types(model.TDeviceChange), key: "customer.id", agg: aggLatest, latestPath: "new_device_id"},
	"f.out_cnt_60m":              {types: types(outTypes...), key: "account_id", window: 60 * min, agg: aggCount, zeroIfNone: true},
	"f.out_new_sum_90m":          {types: types(model.TTransfer), key: "account_id", window: 90 * min, filter: newPayee, agg: aggSum, zeroIfNone: true},
	"f.out_sum_30m_inc":          {types: types(outTypes...), key: "account_id", window: 30 * min, includeCur: true, agg: aggSum, zeroIfNone: true},
	"f.payers_60m":               {types: types(model.TTransfer), key: "counterparty.account_id", window: 60 * min, agg: aggDistinct, distinctPath: "account_id", zeroIfNone: true},
	"f.senders_15m":              {types: types(model.TTransfer), key: "counterparty.account_id", window: 15 * min, includeCur: true, agg: aggDistinct, distinctPath: "account_id", zeroIfNone: true},
	"f.senders_to_cp_60m":        {types: types(model.TTransfer), key: "counterparty.account_id", window: 60 * min, includeCur: true, agg: aggDistinct, distinctPath: "account_id", zeroIfNone: true},
	"f.small_card_10m":           {types: types(model.TCardTxn), key: "card_id", window: 10 * min, filter: amountAtMost(100), agg: aggCount, zeroIfNone: true},
	"f.tr_max_60m":               {types: types(model.TTransfer), key: "account_id", window: 60 * min, agg: aggMax},
}

func init() {
	for _, n := range []int{20, 30, 45, 60} {
		table[fmt.Sprintf("f.failed_logins_%dm", n)] = spec{types: types(model.TLogin), key: "customer.id", window: time.Duration(n) * min, filter: failed, agg: aggCount, zeroIfNone: true}
	}
	for _, n := range []int{10, 15, 20, 25, 30} {
		table[fmt.Sprintf("f.out_count_%dm", n)] = spec{types: types(outTypes...), key: "account_id", window: time.Duration(n) * min, agg: aggCount, zeroIfNone: true}
	}
	for _, n := range []int{15, 30, 60, 90} {
		table[fmt.Sprintf("f.out_sum_%dm", n)] = spec{types: types(outTypes...), key: "account_id", window: time.Duration(n) * min, agg: aggSum, zeroIfNone: true}
	}
}

// Known reports whether name is a feature of the keyword table.
func Known(name string) bool { _, ok := table[name]; return ok }

// Names returns every feature keyword (for the prompt / tests).
func Names() []string {
	out := make([]string, 0, len(table))
	for k := range table {
		out = append(out, k)
	}
	return out
}

// Compute returns the value of feature name for cur, given the night's history
// (every processed event before cur, in seq order).
func Compute(name string, cur *model.Event, hist []*model.Event) model.Val {
	s, ok := table[name]
	if !ok {
		return model.Missing()
	}
	key := cur.Get(s.key)
	if key.Absent() || key.K == model.KOther {
		return model.Missing() // current event has no value at the key
	}
	t := cur.TS
	qualifies := func(e *model.Event) bool {
		if !s.types[e.Type] {
			return false
		}
		k := e.Get(s.key)
		if k.Absent() || !k.Equal(key) {
			return false
		}
		if s.filter != nil && !s.filter(e) {
			return false
		}
		return true
	}
	inWindow := func(e *model.Event) bool {
		if s.window == 0 {
			return true
		}
		return !e.TS.Before(t.Add(-s.window)) && !e.TS.After(t)
	}

	var picked []*model.Event
	for _, e := range hist {
		if qualifies(e) && inWindow(e) {
			picked = append(picked, e)
		}
	}
	if s.includeCur && qualifies(cur) {
		picked = append(picked, cur)
	}

	none := func() model.Val {
		if s.zeroIfNone {
			return model.Int(0)
		}
		return model.Missing()
	}
	switch s.agg {
	case aggCount:
		return model.Int(int64(len(picked)))
	case aggDistinct:
		seen := map[string]bool{}
		for _, e := range picked {
			v := e.Get(s.distinctPath)
			if v.Absent() || v.K == model.KOther {
				continue
			}
			seen[v.Key()] = true
		}
		return model.Int(int64(len(seen)))
	case aggSum:
		var sum int64
		for _, e := range picked {
			if v := e.Get("amount"); v.K == model.KInt {
				sum += v.I
			}
		}
		return model.Int(sum)
	case aggMax:
		found := false
		var mx int64
		for _, e := range picked {
			if v := e.Get("amount"); v.K == model.KInt {
				if !found || v.I > mx {
					mx = v.I
				}
				found = true
			}
		}
		if !found {
			return none()
		}
		return model.Int(mx)
	case aggLatest:
		if len(picked) == 0 {
			return model.Missing()
		}
		v := picked[len(picked)-1].Get(s.latestPath)
		if v.Absent() {
			return model.Missing()
		}
		return v
	case aggMinsSince:
		if len(picked) == 0 {
			return model.Missing()
		}
		return model.Int(MinutesBetween(picked[len(picked)-1].TS, t))
	}
	return none()
}

// MinutesBetween is whole minutes from a to b, rounded down.
func MinutesBetween(a, b time.Time) int64 {
	d := b.Sub(a)
	m := int64(d / time.Minute)
	if d < 0 && d%time.Minute != 0 {
		m-- // floor for negative spans (never expected)
	}
	return m
}
