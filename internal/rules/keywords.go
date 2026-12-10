package rules

import (
	"sort"
	"strings"

	"nightwatch/internal/features"
)

// EventFields are the event.<path> keywords of the keyword table (RL §2).
// Any other event path is not defined and therefore reads as missing.
var EventFields = map[string]bool{
	"type": true, "amount": true, "account_id": true,
	"customer.id": true, "customer.segment": true, "customer.age_band": true,
	"customer.account_age_days": true, "customer.last_active_days": true,
	"customer.avg_monthly_out": true, "customer.home_geo": true,
	"geo": true, "device_id": true, "rail": true, "memo": true,
	"counterparty.account_id": true, "counterparty.bank": true, "counterparty.name": true,
	"counterparty.first_seen": true, "agent_id": true, "card_id": true,
	"merchant.id": true, "merchant.category": true, "merchant.country": true,
	"entry_mode": true, "biller_category": true, "source": true, "source_country": true,
	"success": true, "old_device_id": true, "new_device_id": true, "method": true,
	"beneficiary.account_id": true, "beneficiary.bank": true, "beneficiary.name": true,
	"ref_seq": true, "verdict": true,
}

// BuiltIns are the built-in facts (RL §1.5 item 2).
var BuiltIns = map[string]bool{
	"account.balance": true, "txn.hour": true, "txn.geo_is_home": true,
	"txn.amount_pct_of_monthly_avg": true, "counterparty.is_new": true,
	"counterparty.first_seen_days": true, "counterparty.confirmed_fraud": true,
	"counterparty.mins_since_beneficiary_add": true,
}

// FactClass classifies a fact keyword: "event", "builtin", "feature" or "unknown".
func FactClass(name string) string {
	if strings.HasPrefix(name, "event.") {
		if EventFields[strings.TrimPrefix(name, "event.")] {
			return "event"
		}
		return "unknown"
	}
	if BuiltIns[name] {
		return "builtin"
	}
	if features.Known(name) {
		return "feature"
	}
	return "unknown"
}

// Echoed reports whether a fact belongs in the response "facts" object:
// built-ins and features only — never event.* and never undefined names.
func Echoed(name string) bool {
	c := FactClass(name)
	return c == "builtin" || c == "feature"
}

// ComputeFactKeys collects the echoed facts read by every enabled, compiled rule.
func (rs *Ruleset) ComputeFactKeys() {
	set := map[string]bool{}
	for _, r := range rs.Rules {
		if !r.Enabled || !r.Compiled {
			continue
		}
		r.When.Leaves(func(n *Node) {
			if Echoed(n.Fact) {
				set[n.Fact] = true
			}
		})
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	rs.FactKeys = keys
}
