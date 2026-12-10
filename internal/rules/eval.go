package rules

import (
	"encoding/json"
	"strings"

	"golang.org/x/text/unicode/norm"

	"nightwatch/internal/model"
)

// FactSource resolves a fact keyword for the current event.
type FactSource interface {
	Fact(name string) model.Val
}

// Eval evaluates a condition. Every condition is exactly true or false.
func (n *Node) Eval(src FactSource) bool {
	switch n.Kind {
	case "all":
		for _, k := range n.Kids {
			if !k.Eval(src) {
				return false
			}
		}
		return true // empty all is true
	case "any":
		for _, k := range n.Kids {
			if k.Eval(src) {
				return true
			}
		}
		return false // empty any is false
	case "not":
		return !n.Kids[0].Eval(src)
	}
	return EvalLeaf(src.Fact(n.Fact), n.Op, n.Value)
}

// EvalLeaf applies one operator with strict typing (RL §1.4). For every
// operator except is_missing, a missing/null/wrong-typed fact is false —
// including neq and not_in.
func EvalLeaf(fact model.Val, op string, value any) bool {
	if op == "is_missing" {
		return fact.Absent()
	}
	if fact.Absent() || fact.K == model.KOther {
		return false
	}
	switch op {
	case "eq", "neq":
		v := model.FromJSON(value)
		if !sameType(fact, v) {
			return false
		}
		if op == "eq" {
			return fact.Equal(v)
		}
		return !fact.Equal(v)
	case "gt", "gte", "lt", "lte":
		v := model.FromJSON(value)
		c, ok := fact.Compare(v)
		if !ok {
			return false
		}
		switch op {
		case "gt":
			return c > 0
		case "gte":
			return c >= 0
		case "lt":
			return c < 0
		}
		return c <= 0
	case "in", "not_in":
		arr, ok := value.([]any)
		if !ok {
			return false
		}
		found := false
		for _, el := range arr {
			if fact.Equal(model.FromJSON(el)) {
				found = true
				break
			}
		}
		if op == "in" {
			return found
		}
		return !found
	case "contains_any":
		arr, ok := value.([]any)
		if !ok || fact.K != model.KString {
			return false
		}
		hay := fold(fact.S)
		for _, el := range arr {
			s, ok := el.(string)
			if !ok {
				continue
			}
			if strings.Contains(hay, fold(s)) {
				return true
			}
		}
		return false
	}
	return false
}

// sameType: eq/neq need the same JSON type (numbers are one JSON type).
func sameType(a, b model.Val) bool {
	if a.IsNumber() && b.IsNumber() {
		return true
	}
	return a.K == b.K && a.K != model.KNull && a.K != model.KMissing && a.K != model.KOther
}

// fold = Unicode NFC normalization then lower-casing.
func fold(s string) string { return strings.ToLower(norm.NFC.String(s)) }

// ensure json is referenced (Value may hold json.Number).
var _ = json.Number("")
