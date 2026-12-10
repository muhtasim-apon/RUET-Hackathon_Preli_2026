package compiler

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"nightwatch/internal/rules"
)

var (
	quotedRe = regexp.MustCompile(`"([^"]*)"|“([^”]*)”`)
	numRe    = regexp.MustCompile(`\d+`)
)

// quoted returns the double-quoted literals of a text, in order.
func quoted(text string) []string {
	var out []string
	for _, m := range quotedRe.FindAllStringSubmatch(text, -1) {
		if m[1] != "" || strings.HasPrefix(m[0], `"`) {
			out = append(out, m[1])
		} else {
			out = append(out, m[2])
		}
	}
	return out
}

func stripQuoted(text string) string { return quotedRe.ReplaceAllString(text, " ") }

// implied numbers carried by a feature keyword besides the digits in its name.
var implied = map[string][]string{
	"f.dev_big_60m":    {"10000"},
	"f.small_card_10m": {"100"},
}

// Check returns human-readable problems with a translation (empty = clean):
// unknown keywords, numbers of the text missing from the rule (or invented),
// quoted literals missing from the rule.
func Check(n *rules.Node, text string) []string {
	var issues []string
	astNums := map[string]bool{}
	valueNums := map[string]bool{}
	astStrs := map[string]bool{}
	addNum := func(s string, fromValue bool) {
		s = strings.TrimLeft(s, "-")
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			s = strconv.FormatInt(i, 10)
		}
		astNums[s] = true
		if fromValue {
			valueNums[s] = true
		}
	}
	var addVal func(v any)
	addVal = func(v any) {
		switch t := v.(type) {
		case json.Number:
			addNum(string(t), true)
		case string:
			astStrs[t] = true
			for _, d := range numRe.FindAllString(t, -1) {
				addNum(d, false)
			}
		case []any:
			for _, e := range t {
				addVal(e)
			}
		}
	}
	n.Leaves(func(l *rules.Node) {
		switch rules.FactClass(l.Fact) {
		case "unknown":
			if !strings.HasPrefix(l.Fact, "unknown.") {
				issues = append(issues, fmt.Sprintf("%q is not a keyword of the table (use the exact keyword whose meaning fits, or unknown.<name> if nothing fits)", l.Fact))
			}
		}
		for _, d := range numRe.FindAllString(l.Fact, -1) {
			addNum(d, false)
		}
		for _, d := range implied[l.Fact] {
			addNum(d, false)
		}
		if l.Op != "is_missing" {
			addVal(l.Value)
		}
	})

	body := stripQuoted(text)
	textNums := map[string]bool{}
	for _, d := range numRe.FindAllString(body, -1) {
		if i, err := strconv.ParseInt(d, 10, 64); err == nil {
			d = strconv.FormatInt(i, 10)
		}
		textNums[d] = true
	}
	for d := range textNums {
		if !astNums[d] {
			issues = append(issues, fmt.Sprintf("the number %s in the text does not appear in your rule (as a value or in a keyword's window)", d))
		}
	}
	for d := range valueNums {
		if !textNums[d] && !quotedHas(text, d) {
			issues = append(issues, fmt.Sprintf("the value %s in your rule does not appear in the text", d))
		}
	}
	for _, q := range quoted(text) {
		if !astStrs[q] {
			issues = append(issues, fmt.Sprintf("the quoted text %q must appear exactly as a string value", q))
		}
	}
	return issues
}

func quotedHas(text, d string) bool {
	for _, q := range quoted(text) {
		if strings.Contains(q, d) {
			return true
		}
	}
	return false
}

// Outcome is what the deterministic extractor could read with certainty.
type Outcome struct {
	Decision string
	Reason   string
	Freeze   *bool
	Stop     *bool
}

var (
	approveRe = regexp.MustCompile(`\bapprov(e|es|ed|ing|al)\b`)
	declineRe = regexp.MustCompile(`\bdeclin(e|es|ed|ing)\b`)
	holdRe    = regexp.MustCompile(`\b(hold|holds|holding)\s+(it|this|the|that|them)\b|\b(be|is|gets|get|been|being)\s+held\b|\bheld\s+for\b|\bon\s+hold\b|\bhold\s+for\s+the\s+analysts\b`)
	freezeRe  = regexp.MustCompile(`\bfreez(e|es|ing)\b|\bfrozen\b`)
	stopRe    = regexp.MustCompile(`\bfurther\s+rules?\b|\bany\s+further\b|\bno\s+more\s+rules\b|\bno\s+other\s+rules?\b|\bdon'?t\s+check\s+any\b|\bdo\s+not\s+check\s+any\b`)
	contRe    = regexp.MustCompile(`\bkeep\s+checking\b|\bthe\s+rest\b|\bcontinue\s+checking\b|\bremaining\s+rules\b|\bgo\s+on\s+checking\b|\bcarry\s+on\s+checking\b`)
)

var reasonPhrases = []struct {
	re   *regexp.Regexp
	code string
}{
	{regexp.MustCompile(`\baccount\s+takeover\b`), "ACCOUNT_TAKEOVER"},
	{regexp.MustCompile(`\bmule\s+activity\b`), "MULE_ACTIVITY"},
	{regexp.MustCompile(`\bsocial\s+engineering\s+scam\b`), "SOCIAL_ENGINEERING_SCAM"},
	{regexp.MustCompile(`\bcard\s+testing\b`), "CARD_TESTING"},
	{regexp.MustCompile(`\bdormant\s+reactivation\b`), "DORMANT_REACTIVATION"},
	{regexp.MustCompile(`\bno\s+fraud\s+reason\b`), "NONE"},
}

// ExtractOutcome reads the fixed outcome words (RL §1.7: "the form may vary,
// never the word"). Quoted literals are removed first so memo words such as
// "hold" cannot interfere. Fields stay empty/nil when not certain.
func ExtractOutcome(text string) Outcome {
	t := strings.ToLower(stripQuoted(text))
	t = strings.ReplaceAll(t, "’", "'")
	var o Outcome
	var decs []string
	if approveRe.MatchString(t) {
		decs = append(decs, "APPROVE")
	}
	if holdRe.MatchString(t) {
		decs = append(decs, "HOLD")
	}
	if declineRe.MatchString(t) {
		decs = append(decs, "DECLINE")
	}
	if len(decs) == 1 {
		o.Decision = decs[0]
	}
	var reasons []string
	for _, p := range reasonPhrases {
		if p.re.MatchString(t) {
			reasons = append(reasons, p.code)
		}
	}
	if len(reasons) == 1 {
		o.Reason = reasons[0]
	}
	f := freezeRe.MatchString(t)
	o.Freeze = &f
	s, c := stopRe.MatchString(t), contRe.MatchString(t)
	if s != c {
		o.Stop = &s
	}
	return o
}
