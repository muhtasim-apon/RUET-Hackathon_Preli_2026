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
)

// slowProvider answers like docProvider, but only after the reply budget of
// SESSION_START has passed (a slow or overloaded model).
type slowProvider struct{ delay time.Duration }

func (slowProvider) Name() string { return "slow-fixture" }

func (p slowProvider) Complete(ctx context.Context, system, user string) (string, error) {
	select {
	case <-time.After(p.delay):
		return docProvider{}.Complete(ctx, system, user)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// A rule whose compilation misses the SESSION_START budget must not be lost
// for the whole night: it is bound as soon as the compilation finishes.
func TestSlowCompileIsBoundLate(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	comp := compiler.New(log, slowProvider{delay: 6500 * time.Millisecond})
	srv := httptest.NewServer(api.NewMux(engine.NewRegistry(comp, log), log))
	defer srv.Close()

	text := "If the customer's SIM was swapped 60 minutes ago or less, and it's a transfer to a payee they have never paid before, and on top of both of those either the amount is 50000 Taka or more or the account has already sent 1 or more outgoing payments (transfers, MFS cash-outs, card payments or bill payments) in the 10 minutes before this one, then decline it as an account takeover, freeze the account, and don't check any further rules."
	start := `{"session_id":"LATE","seq":1,"type":"SESSION_START","ts":"2026-12-10T22:30:00+06:00","received_at":"2026-12-10T22:30:00+06:00","config":{"night_start":"2026-12-10T22:30:00+06:00","night_end":"2026-12-11T04:00:00+06:00","hold_capacity_per_hour":5,"gap_timeout_ms":1500,"accounts":[{"account_id":"A-1","customer_id":"C-1","balance":80000}],"rules":{"version":"R-1","default":{"decision":"APPROVE","reason":"NONE"},"rules":[{"id":"R-ATO-02","priority":10,"enabled":true,"text":` + quote(text) + `}]}}}`
	post := func(body string) map[string]any {
		t.Helper()
		r, err := http.Post(srv.URL+"/decide", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		if r.StatusCode != 200 {
			t.Fatalf("status %d %v", r.StatusCode, m)
		}
		return m
	}
	t0 := time.Now()
	if m := post(start); m["decision"] != "ACK" {
		t.Fatalf("start: %v", m)
	}
	if el := time.Since(t0); el > 7*time.Second {
		t.Fatalf("SESSION_START took %v, over the reply budget", el)
	}
	time.Sleep(1500 * time.Millisecond) // the background compilation finishes meanwhile
	post(`{"session_id":"LATE","seq":2,"type":"SIM_SWAP","ts":"2026-12-10T22:50:00+06:00","received_at":"2026-12-10T22:50:00+06:00",` + cust + `}`)
	m := post(transfer("LATE", 3, 50000, "NPSB", "X-771"))
	if m["decision"] != "DECLINE" || len(m["actions"].([]any)) != 1 {
		t.Fatalf("late-bound rule did not apply: %v", m)
	}
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }
