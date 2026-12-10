// Package rules is the deterministic rule engine: the compiled condition AST,
// strict operator semantics (Rule Language §1.3–1.4) and ruleset evaluation.
package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// Node is one condition: all / any / not / leaf.
type Node struct {
	Kind  string // "all", "any", "not", "leaf"
	Kids  []*Node
	Fact  string
	Op    string
	Value any // raw JSON value (json.Number, string, bool, nil, []any)
}

// Rule is one compiled rule. Compiled=false means the text could not be
// compiled; such a rule never matches (decision D4).
type Rule struct {
	ID       string
	Priority int64
	Enabled  bool
	Text     string
	When     *Node
	Decision string
	Reason   string
	Freeze   bool
	Stop     bool
	Compiled bool
	Source   string // which model compiled it (for logs)
}

// Ruleset is the live ruleset of a night.
type Ruleset struct {
	Version         string
	DefaultDecision string
	DefaultReason   string
	Rules           []*Rule  // sorted by priority, then id code point
	FactKeys        []string // facts echoed in responses (built-ins + features)
}

const maxDepth = 8

var validOps = map[string]bool{
	"eq": true, "neq": true, "gt": true, "gte": true, "lt": true, "lte": true,
	"in": true, "not_in": true, "contains_any": true, "is_missing": true,
}

// ParseNode converts decoded JSON into a Node, rejecting malformed shapes.
func ParseNode(x any) (*Node, error) { return parseNode(x, 0) }

func parseNode(x any, depth int) (*Node, error) {
	if depth > maxDepth {
		return nil, errors.New("condition nested too deeply")
	}
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("condition must be an object, got %T", x)
	}
	if v, ok := m["all"]; ok {
		return parseGroup("all", v, depth)
	}
	if v, ok := m["any"]; ok {
		return parseGroup("any", v, depth)
	}
	if v, ok := m["not"]; ok {
		k, err := parseNode(v, depth+1)
		if err != nil {
			return nil, err
		}
		return &Node{Kind: "not", Kids: []*Node{k}}, nil
	}
	fact, ok := m["fact"].(string)
	if !ok || fact == "" {
		return nil, errors.New("leaf needs a string 'fact'")
	}
	op, ok := m["op"].(string)
	if !ok || !validOps[op] {
		return nil, fmt.Errorf("leaf %q has invalid op %v", fact, m["op"])
	}
	val, hasVal := m["value"]
	if op != "is_missing" && !hasVal {
		return nil, fmt.Errorf("leaf %q op %s needs a value", fact, op)
	}
	switch op {
	case "gt", "gte", "lt", "lte":
		if _, ok := val.(json.Number); !ok {
			return nil, fmt.Errorf("leaf %q op %s needs a number", fact, op)
		}
	case "in", "not_in":
		if _, ok := val.([]any); !ok {
			return nil, fmt.Errorf("leaf %q op %s needs an array", fact, op)
		}
	case "contains_any":
		arr, ok := val.([]any)
		if !ok {
			return nil, fmt.Errorf("leaf %q contains_any needs an array", fact)
		}
		for _, el := range arr {
			if _, ok := el.(string); !ok {
				return nil, fmt.Errorf("leaf %q contains_any needs strings", fact)
			}
		}
	}
	return &Node{Kind: "leaf", Fact: fact, Op: op, Value: val}, nil
}

func parseGroup(kind string, v any, depth int) (*Node, error) {
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array", kind)
	}
	n := &Node{Kind: kind, Kids: []*Node{}}
	for _, c := range arr {
		k, err := parseNode(c, depth+1)
		if err != nil {
			return nil, err
		}
		n.Kids = append(n.Kids, k)
	}
	return n, nil
}

// Leaves calls f for every leaf.
func (n *Node) Leaves(f func(*Node)) {
	if n == nil {
		return
	}
	if n.Kind == "leaf" {
		f(n)
		return
	}
	for _, k := range n.Kids {
		k.Leaves(f)
	}
}

// ToJSON renders the node back to the Rule Language JSON (for logs/tests).
func (n *Node) ToJSON() any {
	switch n.Kind {
	case "all", "any":
		kids := make([]any, 0, len(n.Kids))
		for _, k := range n.Kids {
			kids = append(kids, k.ToJSON())
		}
		return map[string]any{n.Kind: kids}
	case "not":
		return map[string]any{"not": n.Kids[0].ToJSON()}
	}
	m := map[string]any{"fact": n.Fact, "op": n.Op}
	if n.Op != "is_missing" {
		m["value"] = n.Value
	}
	return m
}

// SortRules orders by priority ascending, ties by id in code-point order.
func SortRules(rs []*Rule) {
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].Priority != rs[j].Priority {
			return rs[i].Priority < rs[j].Priority
		}
		return rs[i].ID < rs[j].ID // Go string compare = byte order = code point order for UTF-8
	})
}
