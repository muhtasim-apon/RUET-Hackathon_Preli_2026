package model

import "encoding/json"

// Decisions and reason codes (PS §8.2, §8.3).
const (
	Approve = "APPROVE"
	Hold    = "HOLD"
	Decline = "DECLINE"
	Ack     = "ACK"

	ReasonNone         = "NONE"
	ReasonFrozen       = "ACCOUNT_FROZEN"
	ReasonInsufficient = "INSUFFICIENT_FUNDS"
	ReasonHoldCap      = "HOLD_CAPACITY_EXCEEDED"
)

// Action is the only action type: FREEZE.
type Action struct {
	Type      string `json:"type"`
	AccountID string `json:"account_id"`
}

// Response is the HTTP 200 body. Slices must never be nil (JSON null).
type Response struct {
	Decision     string         `json:"decision"`
	ReasonCodes  []string       `json:"reason_codes"`
	MatchedRules []string       `json:"matched_rules"`
	Actions      []Action       `json:"actions"`
	BalanceAfter *int64         `json:"balance_after,omitempty"`
	Facts        map[string]any `json:"facts,omitempty"`
	Explanation  string         `json:"explanation,omitempty"`
}

// Normalize replaces nil slices with empty ones.
func (r *Response) Normalize() {
	if r.ReasonCodes == nil || len(r.ReasonCodes) == 0 {
		r.ReasonCodes = []string{ReasonNone}
	}
	if r.MatchedRules == nil {
		r.MatchedRules = []string{}
	}
	if r.Actions == nil {
		r.Actions = []Action{}
	}
}

// AckBody is the exact body for every non-money event (PS §8.2).
var AckBody = []byte(`{"decision":"ACK","reason_codes":["NONE"],"matched_rules":[],"actions":[]}`)

// ErrorBody renders {"error":"CODE"}.
func ErrorBody(code string) []byte {
	b, _ := json.Marshal(map[string]string{"error": code})
	return b
}

// Error codes (PS §8.4).
const (
	ErrMalformedJSON   = "MALFORMED_JSON"
	ErrMissingField    = "MISSING_FIELD"
	ErrInvalidField    = "INVALID_FIELD"
	ErrUnknownType     = "UNKNOWN_TYPE"
	ErrUnknownSession  = "UNKNOWN_SESSION"
	ErrUnknownAccount  = "UNKNOWN_ACCOUNT"
	ErrPayloadMismatch = "PAYLOAD_MISMATCH"
	ErrStaleSeq        = "STALE_SEQ"
)
