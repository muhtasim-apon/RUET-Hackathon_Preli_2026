// Package api turns raw HTTP bodies into validated events and wires the
// HTTP routes. Validation is table-driven: one field list per event type.
package api

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"nightwatch/internal/model"
)

type fkind int

const (
	kStr       fkind = iota
	kPosInt          // integer > 0
	kNonNegInt       // integer >= 0
	kInt             // any integer
	kBool
	kTS         // YYYY-MM-DDTHH:MM:SS+06:00
	kDateOrNull // YYYY-MM-DD or null; key required
	kObj
	kArr
	kEnum
	kOptStr // may be absent or null
)

type field struct {
	path string
	kind fkind
	enum []string
}

var (
	segments = []string{"STUDENT", "SALARIED", "BUSINESS", "ELDERLY", "EXPAT_FAMILY", "GENERAL"}
	ageBands = []string{"18-25", "26-35", "36-45", "46-59", "60+"}
	rails    = []string{"NPSB", "BEFTN", "RTGS", "INTERNAL"}
	modes    = []string{"ONLINE", "POS"}
	verdicts = []string{"FRAUD", "LEGIT"}
)

var customer = []field{
	{"customer", kObj, nil},
	{"customer.id", kStr, nil},
	{"customer.segment", kEnum, segments},
	{"customer.age_band", kEnum, ageBands},
	{"customer.account_age_days", kNonNegInt, nil},
	{"customer.last_active_days", kNonNegInt, nil},
	{"customer.avg_monthly_out", kNonNegInt, nil},
	{"customer.home_geo", kStr, nil},
}

func with(base []field, extra ...field) []field {
	out := append([]field{}, base...)
	return append(out, extra...)
}

// specs lists the required fields of every event type (PS §7.3–7.7).
var specs = map[string][]field{
	model.TAnalystVerdict: {{"ref_seq", kPosInt, nil}, {"verdict", kEnum, verdicts}},
	model.TBeneficiaryAdd: with(customer,
		field{"beneficiary", kObj, nil}, field{"beneficiary.account_id", kStr, nil},
		field{"beneficiary.bank", kStr, nil}, field{"beneficiary.name", kStr, nil}),
	model.TBillPay: with(customer, field{"account_id", kStr, nil}, field{"amount", kPosInt, nil},
		field{"biller_category", kStr, nil}),
	model.TCardTxn: with(customer, field{"account_id", kStr, nil}, field{"amount", kPosInt, nil},
		field{"card_id", kStr, nil}, field{"merchant", kObj, nil}, field{"merchant.id", kStr, nil},
		field{"merchant.category", kStr, nil}, field{"merchant.country", kStr, nil},
		field{"entry_mode", kEnum, modes}),
	model.TDeviceChange: with(customer, field{"old_device_id", kStr, nil}, field{"new_device_id", kStr, nil}),
	model.TLogin: with(customer, field{"device_id", kStr, nil}, field{"geo", kStr, nil},
		field{"success", kBool, nil}),
	model.TMFSCashout: with(customer, field{"account_id", kStr, nil}, field{"amount", kPosInt, nil},
		field{"agent_id", kStr, nil}, field{"geo", kStr, nil}, field{"memo", kOptStr, nil}),
	model.TPasswordReset: with(customer, field{"device_id", kStr, nil}, field{"method", kStr, nil}),
	model.TRemittanceIn: with(customer, field{"account_id", kStr, nil}, field{"amount", kPosInt, nil},
		field{"source_country", kStr, nil}),
	model.TRulesUpdate: {{"rules", kObj, nil}},
	model.TSalaryCredit: with(customer, field{"account_id", kStr, nil}, field{"amount", kPosInt, nil},
		field{"source", kStr, nil}),
	model.TSessionEnd: {},
	model.TSessionStart: {
		{"config", kObj, nil}, {"config.night_start", kTS, nil}, {"config.night_end", kTS, nil},
		{"config.hold_capacity_per_hour", kNonNegInt, nil}, {"config.gap_timeout_ms", kNonNegInt, nil},
		{"config.accounts", kArr, nil}, {"config.rules", kObj, nil},
	},
	model.TSimSwap: customer,
	model.TTransfer: with(customer, field{"account_id", kStr, nil}, field{"amount", kPosInt, nil},
		field{"rail", kEnum, rails}, field{"device_id", kStr, nil}, field{"geo", kStr, nil},
		field{"counterparty", kObj, nil}, field{"counterparty.account_id", kStr, nil},
		field{"counterparty.bank", kStr, nil}, field{"counterparty.name", kStr, nil},
		field{"counterparty.first_seen", kDateOrNull, nil}, field{"memo", kOptStr, nil}),
}

var tsRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\+06:00$`)
var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// ParseTS parses the contest timestamp format strictly.
func ParseTS(s string) (time.Time, bool) {
	if !tsRe.MatchString(s) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// ParseDate parses YYYY-MM-DD strictly (calendar-valid).
func ParseDate(s string) (time.Time, bool) {
	if !dateRe.MatchString(s) {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02", s, model.Dhaka)
	return t, err == nil
}

// check returns "" or an error code for one field.
func check(e *model.Event, f field) string {
	v := e.Get(f.path)
	switch f.kind {
	case kOptStr:
		if v.Absent() || v.K == model.KString {
			return ""
		}
		return model.ErrInvalidField
	case kDateOrNull:
		if v.K == model.KMissing {
			return model.ErrMissingField
		}
		if v.K == model.KNull {
			return ""
		}
		if v.K != model.KString {
			return model.ErrInvalidField
		}
		if _, ok := ParseDate(v.S); !ok {
			return model.ErrInvalidField
		}
		return ""
	}
	if v.Absent() {
		return model.ErrMissingField
	}
	// Integers must be written as integers: 100.0 or 1e3 is not an integer
	// literal, so it is a non-integer value (PS 8.4 INVALID_FIELD).
	if f.kind == kPosInt || f.kind == kNonNegInt || f.kind == kInt {
		if n, ok := rawAt(e.Raw, f.path).(json.Number); ok && strings.ContainsAny(string(n), ".eE") {
			return model.ErrInvalidField
		}
	}
	switch f.kind {
	case kStr:
		if v.K != model.KString {
			return model.ErrInvalidField
		}
	case kEnum:
		if v.K != model.KString {
			return model.ErrInvalidField
		}
		for _, x := range f.enum {
			if v.S == x {
				return ""
			}
		}
		return model.ErrInvalidField
	case kPosInt:
		if v.K != model.KInt || v.I <= 0 {
			return model.ErrInvalidField
		}
	case kNonNegInt:
		if v.K != model.KInt || v.I < 0 {
			return model.ErrInvalidField
		}
	case kInt:
		if v.K != model.KInt {
			return model.ErrInvalidField
		}
	case kBool:
		if v.K != model.KBool {
			return model.ErrInvalidField
		}
	case kTS:
		if v.K != model.KString {
			return model.ErrInvalidField
		}
		if _, ok := ParseTS(v.S); !ok {
			return model.ErrInvalidField
		}
	case kObj:
		if _, ok := rawAt(e.Raw, f.path).(map[string]any); !ok {
			return model.ErrInvalidField
		}
	case kArr:
		if _, ok := rawAt(e.Raw, f.path).([]any); !ok {
			return model.ErrInvalidField
		}
	}
	return ""
}

func rawAt(m map[string]any, path string) any {
	var cur any = m
	for _, p := range strings.Split(path, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

// Parse decodes and statelessly validates one request body. It returns the
// event or an error code (all 400s). Order: JSON → envelope → type → fields.
func Parse(body []byte, arrived time.Time) (*model.Event, string) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, model.ErrMalformedJSON
	}
	if dec.More() { // trailing garbage after the object
		return nil, model.ErrMalformedJSON
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, model.ErrMalformedJSON
	}
	e := &model.Event{Raw: m, Arrived: arrived}

	// Envelope.
	for _, f := range []field{{"session_id", kStr, nil}, {"seq", kPosInt, nil}, {"type", kStr, nil},
		{"ts", kTS, nil}, {"received_at", kTS, nil}} {
		if code := check(e, f); code != "" {
			return nil, code
		}
	}
	e.SessionID = e.Str("session_id")
	if e.SessionID == "" {
		return nil, model.ErrInvalidField
	}
	e.Seq = e.Get("seq").I
	e.Type = e.Str("type")
	ts, _ := ParseTS(e.Str("ts"))
	recv, _ := ParseTS(e.Str("received_at"))
	e.TS = ts
	if recv.Before(ts) { // "never earlier than ts" (D6)
		return nil, model.ErrInvalidField
	}

	spec, known := specs[e.Type]
	if !known {
		return nil, model.ErrUnknownType
	}
	for _, f := range spec {
		if code := check(e, f); code != "" {
			return nil, code
		}
	}
	if e.Type == model.TSessionStart {
		if code := checkConfig(e); code != "" {
			return nil, code
		}
	}
	if e.Type == model.TSessionStart || e.Type == model.TRulesUpdate {
		path := "rules"
		if e.Type == model.TSessionStart {
			path = "config.rules"
		}
		if code := checkRuleset(rawAt(m, path).(map[string]any)); code != "" {
			return nil, code
		}
	}
	e.PayloadKey = payloadKey(m)
	return e, ""
}

func checkConfig(e *model.Event) string {
	accts := rawAt(e.Raw, "config.accounts").([]any)
	for _, a := range accts {
		am, ok := a.(map[string]any)
		if !ok {
			return model.ErrInvalidField
		}
		sub := &model.Event{Raw: am}
		for _, f := range []field{{"account_id", kStr, nil}, {"customer_id", kStr, nil}, {"balance", kInt, nil}} {
			if code := check(sub, f); code != "" {
				return code
			}
		}
	}
	return ""
}

// checkRuleset does a light shape check. Rulesets from the grader are always
// well-formed (RL §1.1), so this only guards against garbage.
func checkRuleset(rs map[string]any) string {
	sub := &model.Event{Raw: rs}
	for _, f := range []field{{"default", kObj, nil}, {"rules", kArr, nil}} {
		if code := check(sub, f); code != "" {
			return code
		}
	}
	return ""
}

// payloadKey is the canonical payload used to detect duplicates: every field
// except received_at (decision D2), with map keys sorted by encoding/json.
func payloadKey(m map[string]any) string {
	c := make(map[string]any, len(m))
	for k, v := range m {
		if k == "received_at" {
			continue
		}
		c[k] = v
	}
	b, _ := json.Marshal(c)
	return string(b)
}
