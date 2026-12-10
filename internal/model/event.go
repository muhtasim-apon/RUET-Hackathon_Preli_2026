package model

import (
	"strings"
	"time"
)

// Event types (Problem Statement §7.3).
const (
	TAnalystVerdict = "ANALYST_VERDICT"
	TBeneficiaryAdd = "BENEFICIARY_ADD"
	TBillPay        = "BILL_PAY"
	TCardTxn        = "CARD_TXN"
	TDeviceChange   = "DEVICE_CHANGE"
	TLogin          = "LOGIN"
	TMFSCashout     = "MFS_CASHOUT"
	TPasswordReset  = "PASSWORD_RESET"
	TRemittanceIn   = "REMITTANCE_IN"
	TRulesUpdate    = "RULES_UPDATE"
	TSalaryCredit   = "SALARY_CREDIT"
	TSessionEnd     = "SESSION_END"
	TSessionStart   = "SESSION_START"
	TSimSwap        = "SIM_SWAP"
	TTransfer       = "TRANSFER"
)

// Dhaka is Bangladesh Standard Time (UTC+06:00, no DST).
var Dhaka = time.FixedZone("BST", 6*3600)

// IsMoneyIn reports event types that credit the account (PS §10.1).
func IsMoneyIn(t string) bool { return t == TSalaryCredit || t == TRemittanceIn }

// IsMoneyOut reports event types that debit the account (PS §10.1).
func IsMoneyOut(t string) bool {
	return t == TTransfer || t == TMFSCashout || t == TCardTxn || t == TBillPay
}

// IsMoney reports any event that carries an amount.
func IsMoney(t string) bool { return IsMoneyIn(t) || IsMoneyOut(t) }

// Event is one validated request. Raw keeps the exact decoded JSON (numbers as
// json.Number) so that any dotted path can be read as a fact.
type Event struct {
	Raw        map[string]any
	SessionID  string
	Seq        int64
	Type       string
	TS         time.Time
	Arrived    time.Time // wall clock when our server received the request
	PayloadKey string    // canonical payload (without received_at) for duplicate detection
}

// Get reads a dotted path ("customer.id", "counterparty.first_seen").
// A missing key gives KMissing; an explicit null gives KNull.
func (e *Event) Get(path string) Val {
	var cur any = e.Raw
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return Missing()
		}
		v, ok := m[part]
		if !ok {
			return Missing()
		}
		cur = v
	}
	return FromJSON(cur)
}

// Has reports whether the dotted path exists (even if null).
func (e *Event) Has(path string) bool { return e.Get(path).K != KMissing }

// Str returns a string field or "" when absent / not a string.
func (e *Event) Str(path string) string {
	v := e.Get(path)
	if v.K == KString {
		return v.S
	}
	return ""
}

// Amount returns the integer amount (0 if absent).
func (e *Event) Amount() int64 {
	v := e.Get("amount")
	if v.K == KInt {
		return v.I
	}
	return 0
}
