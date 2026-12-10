package features

import (
	"testing"
	"time"

	"nightwatch/internal/model"
)

var t0 = time.Date(2026, 12, 10, 23, 0, 0, 0, model.Dhaka)

func ev(typ string, at time.Time, raw map[string]any) *model.Event {
	raw["type"] = typ
	return &model.Event{Raw: raw, Type: typ, TS: at}
}

func login(cust, dev string, ok bool, at time.Time) *model.Event {
	return ev(model.TLogin, at, map[string]any{
		"customer": map[string]any{"id": cust}, "device_id": dev, "success": ok})
}

func transfer(acct, payee string, amount int64, at time.Time) *model.Event {
	return ev(model.TTransfer, at, map[string]any{
		"account_id": acct, "amount": amount, "customer": map[string]any{"id": "C-1"},
		"counterparty": map[string]any{"account_id": payee, "first_seen": nil}})
}

func want(t *testing.T, name string, got model.Val, w model.Val) {
	t.Helper()
	if got.K != w.K || !got.Equal(w) && !(got.Absent() && w.Absent()) {
		t.Errorf("%s = %+v, want %+v", name, got, w)
	}
}

// Windows include both ends: an event exactly W minutes old counts, one a
// second older does not; only events with the same key count; failed logins
// only; events after the current one never count.
func TestWindowBoundariesAndKeys(t *testing.T) {
	cur := transfer("A-1", "P-9", 100, t0)
	hist := []*model.Event{
		login("C-1", "D-1", false, t0.Add(-45*time.Minute)),             // exactly 45 min: counts
		login("C-1", "D-1", false, t0.Add(-45*time.Minute-time.Second)), // 1 s too old
		login("C-2", "D-1", false, t0.Add(-5*time.Minute)),              // other customer
		login("C-1", "D-1", true, t0.Add(-5*time.Minute)),               // success
		login("C-1", "D-1", false, t0),                                  // same instant: counts
	}
	want(t, "f.failed_logins_45m", Compute("f.failed_logins_45m", cur, hist), model.Int(2))
	want(t, "f.failed_logins_20m", Compute("f.failed_logins_20m", cur, hist), model.Int(1))
}

// Minutes-since is floored, missing when nothing happened, and ★ features
// include the current event while plain ones do not.
func TestMinsSinceAndIncludeCurrent(t *testing.T) {
	cur := transfer("A-1", "P-9", 700, t0)
	hist := []*model.Event{ // seq order == time order within a night
		transfer("A-1", "P-2", 200, t0.Add(-40*time.Minute)),
		transfer("A-1", "P-1", 300, t0.Add(-10*time.Minute-59*time.Second)),
		transfer("A-2", "P-9", 50, t0.Add(-1*time.Minute)),
	}
	want(t, "f.mins_since_out", Compute("f.mins_since_out", cur, hist), model.Int(10)) // A-1 only; 10m59s floors to 10
	want(t, "f.out_sum_30m", Compute("f.out_sum_30m", cur, hist), model.Int(300))
	want(t, "f.out_sum_30m_inc", Compute("f.out_sum_30m_inc", cur, hist), model.Int(1000))
	want(t, "f.out_count_10m", Compute("f.out_count_10m", cur, hist), model.Int(0))
	want(t, "f.senders_15m", Compute("f.senders_15m", cur, hist), model.Int(2)) // A-2 earlier + A-1 now, to P-9
	want(t, "f.mins_since_sim_swap", Compute("f.mins_since_sim_swap", cur, hist), model.Missing())
}
