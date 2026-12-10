package compiler

import (
	"encoding/json"
	"strings"
	"testing"

	"nightwatch/internal/rules"
)

// TestExtractOutcome checks the deterministic reading of the fixed outcome
// words (RL §1.7: "the form may vary, never the word").
func TestExtractOutcome(t *testing.T) {
	type want struct {
		dec, reason  string
		freeze, stop *bool
	}
	T, F := true, false
	cases := []struct {
		text string
		want want
	}{
		{"Decline it as an account takeover, freeze the account, and don't check any further rules if the SIM was swapped.",
			want{"DECLINE", "ACCOUNT_TAKEOVER", &T, &T}},
		{"Hold it for the analysts as mule activity and keep checking the rest when 3 or more people paid in.",
			want{"HOLD", "MULE_ACTIVITY", &F, &F}},
		{"Approve it with no fraud reason and don't check any further rules if the payee is the salary account.",
			want{"APPROVE", "NONE", &F, &T}},
		{`Decline it as a social engineering scam and keep checking the rest when the memo contains "hold" or "approve".`,
			want{"DECLINE", "SOCIAL_ENGINEERING_SCAM", &F, &F}},
	}
	for _, c := range cases {
		o := ExtractOutcome(c.text)
		if o.Decision != c.want.dec || o.Reason != c.want.reason {
			t.Errorf("%q: got %s/%s, want %s/%s", c.text, o.Decision, o.Reason, c.want.dec, c.want.reason)
		}
		if o.Freeze == nil || *o.Freeze != *c.want.freeze {
			t.Errorf("%q: freeze %v", c.text, o.Freeze)
		}
		if o.Stop == nil || *o.Stop != *c.want.stop {
			t.Errorf("%q: stop %v", c.text, o.Stop)
		}
	}
}

func node(t *testing.T, s string) *rules.Node {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var x any
	if err := d.Decode(&x); err != nil {
		t.Fatal(err)
	}
	n, err := rules.ParseNode(x)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestCheckCatchesMistranslations: the validator must flag a number or a
// quoted literal that went missing, and an unknown keyword.
func TestCheckCatchesMistranslations(t *testing.T) {
	text := `Hold it for the analysts as mule activity and keep checking the rest when the memo contains any of "gift" and the amount is 5000 or more.`
	good := node(t, `{"all":[{"fact":"event.memo","op":"contains_any","value":["gift"]},{"fact":"event.amount","op":"gte","value":5000}]}`)
	if issues := Check(good, text); len(issues) != 0 {
		t.Fatalf("good translation flagged: %v", issues)
	}
	wrongNum := node(t, `{"all":[{"fact":"event.memo","op":"contains_any","value":["gift"]},{"fact":"event.amount","op":"gte","value":500}]}`)
	if issues := Check(wrongNum, text); len(issues) == 0 {
		t.Fatal("wrong number not flagged")
	}
	lostQuote := node(t, `{"all":[{"fact":"event.amount","op":"gte","value":5000}]}`)
	if issues := Check(lostQuote, text); len(issues) == 0 {
		t.Fatal("missing quoted literal not flagged")
	}
	unknown := node(t, `{"all":[{"fact":"f.made_up_feature","op":"gte","value":5000},{"fact":"event.memo","op":"contains_any","value":["gift"]}]}`)
	if issues := Check(unknown, text); len(issues) == 0 {
		t.Fatal("unknown keyword not flagged")
	}
}
