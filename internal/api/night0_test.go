package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nightwatch/internal/api"
	"nightwatch/internal/compiler"
	"nightwatch/internal/engine"
	"nightwatch/internal/replay"
)

// docProvider is a test double for the LLM: it answers with the translations
// printed in the Rule Language document (§1.7) for the Night 0 texts.
type docProvider struct{}

func (docProvider) Name() string { return "doc-fixture" }

func (docProvider) Complete(_ context.Context, _, user string) (string, error) {
	if strings.Contains(user, "failed to log in") {
		return `{"when":{"all":[{"fact":"f.failed_logins_45m","op":"gte","value":2},{"fact":"f.mins_since_sim_swap","op":"lte","value":60}]},"decision":"HOLD","reason":"ACCOUNT_TAKEOVER","freeze":false,"stop":false}`, nil
	}
	return "```json\n" + `{"when":{"all":[{"fact":"f.mins_since_sim_swap","op":"lte","value":60},{"fact":"counterparty.is_new","op":"eq","value":true},{"any":[{"fact":"event.amount","op":"gte","value":50000},{"fact":"f.out_count_10m","op":"gte","value":1}]}]},"decision":"DECLINE","reason":"ACCOUNT_TAKEOVER","freeze":true,"stop":true}` + "\n```", nil
}

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	comp := compiler.New(log, docProvider{})
	srv := httptest.NewServer(api.NewMux(engine.NewRegistry(comp, log), log))
	t.Cleanup(srv.Close)
	return srv
}

func TestNight0AllAnswersMatch(t *testing.T) {
	srv := newServer(t)
	n, err := replay.Load("../../testdata/night0.json")
	if err != nil {
		t.Fatal(err)
	}
	for run := 0; run < 3; run++ {
		outs := replay.Run(srv.URL, n, "-t"+string(rune('a'+run)), 60*time.Millisecond)
		if len(outs) != len(n.Deliveries) {
			t.Fatalf("got %d answers, want %d", len(outs), len(n.Deliveries))
		}
		for _, o := range outs {
			for _, p := range o.Problems {
				t.Errorf("run %d seq %d: %s (body %s)", run, o.Seq, p, o.Raw)
			}
		}
	}
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url+"/decide", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHealth(t *testing.T) {
	srv := newServer(t)
	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(b) != `{"status":"ok"}` {
		t.Fatalf("health: %d %s", resp.StatusCode, b)
	}
	for path, want := range map[string]int{"/": 200, "/nope": 404} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("GET %s: %d, want %d", path, r.StatusCode, want)
		}
	}
}

const start = `{"session_id":"%s","seq":1,"type":"SESSION_START","ts":"2026-12-10T22:30:00+06:00","received_at":"2026-12-10T22:30:00+06:00","config":{"night_start":"2026-12-10T22:30:00+06:00","night_end":"2026-12-11T04:00:00+06:00","hold_capacity_per_hour":1,"gap_timeout_ms":300,"accounts":[{"account_id":"A-1","customer_id":"C-1","balance":1000},{"account_id":"A-2","customer_id":"C-2","balance":0}],"rules":{"version":"R-1","default":{"decision":"APPROVE","reason":"NONE"},"rules":[]}}}`

const cust = `"customer":{"id":"C-1","segment":"SALARIED","age_band":"26-35","avg_monthly_out":30000,"home_geo":"Rajshahi","account_age_days":1460,"last_active_days":1}`

func transfer(sess string, seq int, amount any, rail, cp string) string {
	a, _ := json.Marshal(amount)
	return `{"session_id":"` + sess + `","seq":` + itoa(seq) + `,"type":"TRANSFER","ts":"2026-12-10T23:00:00+06:00","received_at":"2026-12-10T23:00:01+06:00",` + cust +
		`,"account_id":"A-1","rail":"` + rail + `","device_id":"D-1","geo":"Dhaka","counterparty":{"account_id":"` + cp + `","bank":"B","name":"N","first_seen":null},"amount":` + string(a) + `}`
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestValidationLedgerAndSequencer(t *testing.T) {
	srv := newServer(t)
	s := "S-T1"
	if c, b := post(t, srv.URL, strings.Replace(start, "%s", s, 1)); c != 200 || !strings.Contains(b, `"ACK"`) {
		t.Fatalf("start: %d %s", c, b)
	}
	cases := []struct {
		name, body string
		code       int
		want       string
	}{
		{"malformed", `{"session_id":`, 400, "MALFORMED_JSON"},
		{"array", `[1,2]`, 400, "MALFORMED_JSON"},
		{"unknown session", strings.Replace(transfer("S-NOPE", 2, 10, "NPSB", "X"), "", "", 1), 400, "UNKNOWN_SESSION"},
		{"amount zero", transfer(s, 2, 0, "NPSB", "X"), 400, "INVALID_FIELD"},
		{"amount string", transfer(s, 2, "10", "NPSB", "X"), 400, "INVALID_FIELD"},
		{"amount float", transfer(s, 2, 1.5, "NPSB", "X"), 400, "INVALID_FIELD"},
		{"bad rail", transfer(s, 2, 10, "SWIFT", "X"), 400, "INVALID_FIELD"},
		{"internal to unknown", transfer(s, 2, 10, "INTERNAL", "A-9"), 400, "UNKNOWN_ACCOUNT"},
		{"unknown type", `{"session_id":"` + s + `","seq":2,"type":"NOPE","ts":"2026-12-10T23:00:00+06:00","received_at":"2026-12-10T23:00:00+06:00"}`, 400, "UNKNOWN_TYPE"},
		{"missing ts", `{"session_id":"` + s + `","seq":2,"type":"SESSION_END","received_at":"2026-12-10T23:00:00+06:00"}`, 400, "MISSING_FIELD"},
		{"null ts", `{"session_id":"` + s + `","seq":2,"type":"SESSION_END","ts":null,"received_at":"2026-12-10T23:00:00+06:00"}`, 400, "MISSING_FIELD"},
		{"Z timestamp", `{"session_id":"` + s + `","seq":2,"type":"SESSION_END","ts":"2026-12-10T17:00:00Z","received_at":"2026-12-10T23:00:00+06:00"}`, 400, "INVALID_FIELD"},
		{"seq zero", `{"session_id":"` + s + `","seq":0,"type":"SESSION_END","ts":"2026-12-10T23:00:00+06:00","received_at":"2026-12-10T23:00:00+06:00"}`, 400, "INVALID_FIELD"},
		{"first_seen absent", strings.Replace(transfer(s, 2, 10, "NPSB", "X"), `,"first_seen":null`, "", 1), 400, "MISSING_FIELD"},
	}
	for _, c := range cases {
		code, body := post(t, srv.URL, c.body)
		if code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: got %d %s, want %d %s", c.name, code, body, c.code, c.want)
		}
	}

	// seq 2: internal transfer 400 of 1000 → APPROVE, balance 600; A-2 credited.
	code, body := post(t, srv.URL, transfer(s, 2, 400, "INTERNAL", "A-2"))
	if code != 200 || !strings.Contains(body, `"balance_after":600`) || !strings.Contains(body, `"APPROVE"`) {
		t.Fatalf("seq2: %d %s", code, body)
	}
	// duplicate → identical; mismatch → 409
	if c2, b2 := post(t, srv.URL, transfer(s, 2, 400, "INTERNAL", "A-2")); c2 != 200 || b2 != body {
		t.Fatalf("duplicate: %d %s", c2, b2)
	}
	if c2, b2 := post(t, srv.URL, transfer(s, 2, 401, "INTERNAL", "A-2")); c2 != 409 || !strings.Contains(b2, "PAYLOAD_MISMATCH") {
		t.Fatalf("mismatch: %d %s", c2, b2)
	}
	// seq 3: exactly the balance → allowed; seq 4: 1 more → INSUFFICIENT_FUNDS
	if c3, b3 := post(t, srv.URL, transfer(s, 3, 600, "NPSB", "X")); c3 != 200 || !strings.Contains(b3, `"balance_after":0`) {
		t.Fatalf("seq3: %d %s", c3, b3)
	}
	if c4, b4 := post(t, srv.URL, transfer(s, 4, 1, "NPSB", "X")); c4 != 200 || !strings.Contains(b4, "INSUFFICIENT_FUNDS") {
		t.Fatalf("seq4: %d %s", c4, b4)
	}
	// gap: send seq 6 (5 missing) → answered after the 300 ms gap; late 5 → STALE_SEQ
	t0 := time.Now()
	if c6, b6 := post(t, srv.URL, `{"session_id":"`+s+`","seq":6,"type":"SESSION_END","ts":"2026-12-10T23:30:00+06:00","received_at":"2026-12-10T23:30:00+06:00"}`); c6 != 200 || !strings.Contains(b6, "ACK") {
		t.Fatalf("seq6: %d %s", c6, b6)
	}
	if el := time.Since(t0); el < 250*time.Millisecond || el > 2*time.Second {
		t.Fatalf("gap wait %v", el)
	}
	if c5, b5 := post(t, srv.URL, transfer(s, 5, 1, "NPSB", "X")); c5 != 409 || !strings.Contains(b5, "STALE_SEQ") {
		t.Fatalf("late seq5: %d %s", c5, b5)
	}
}
