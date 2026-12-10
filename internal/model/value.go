// Package model holds the JSON-level types shared by every layer: typed fact
// values, decoded events and the response envelope.
package model

import (
	"encoding/json"
	"math"
	"strconv"
)

// Kind is the JSON type of a fact value. Missing and Null are both "absent"
// for every operator except is_missing (Rule Language §1.4).
type Kind uint8

const (
	KMissing Kind = iota
	KNull
	KString
	KInt
	KFloat
	KBool
	KOther // objects / arrays: present, but no operator accepts them
)

// Val is a strictly typed JSON scalar. Booleans are never numbers.
type Val struct {
	K Kind
	S string
	I int64
	F float64
	B bool
}

func Missing() Val           { return Val{K: KMissing} }
func Null() Val              { return Val{K: KNull} }
func Str(s string) Val       { return Val{K: KString, S: s} }
func Int(i int64) Val        { return Val{K: KInt, I: i} }
func Bool(b bool) Val        { return Val{K: KBool, B: b} }
func (v Val) Absent() bool   { return v.K == KMissing || v.K == KNull }
func (v Val) IsNumber() bool { return v.K == KInt || v.K == KFloat }

// FromJSON converts a value decoded with json.Decoder.UseNumber into a Val.
func FromJSON(x any) Val {
	switch t := x.(type) {
	case nil:
		return Null()
	case string:
		return Str(t)
	case bool:
		return Bool(t)
	case json.Number:
		return NumberVal(t)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 9e18 {
			return Int(int64(t))
		}
		return Val{K: KFloat, F: t}
	case int:
		return Int(int64(t))
	case int64:
		return Int(t)
	default:
		return Val{K: KOther}
	}
}

// NumberVal parses a JSON number literal, keeping whole numbers exact (int64).
func NumberVal(n json.Number) Val {
	if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
		return Int(i)
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil {
		return Val{K: KOther}
	}
	if f == math.Trunc(f) && math.Abs(f) < 9e18 {
		return Int(int64(f))
	}
	return Val{K: KFloat, F: f}
}

func (v Val) num() float64 {
	if v.K == KInt {
		return float64(v.I)
	}
	return v.F
}

// Equal is strict JSON equality: same JSON type and same value.
func (v Val) Equal(o Val) bool {
	switch {
	case v.K == KString && o.K == KString:
		return v.S == o.S
	case v.K == KBool && o.K == KBool:
		return v.B == o.B
	case v.K == KInt && o.K == KInt:
		return v.I == o.I
	case v.IsNumber() && o.IsNumber():
		return v.num() == o.num()
	}
	return false
}

// Compare returns -1/0/1 for two numbers; ok=false if either is not a number.
func (v Val) Compare(o Val) (int, bool) {
	if !v.IsNumber() || !o.IsNumber() {
		return 0, false
	}
	if v.K == KInt && o.K == KInt {
		switch {
		case v.I < o.I:
			return -1, true
		case v.I > o.I:
			return 1, true
		}
		return 0, true
	}
	a, b := v.num(), o.num()
	switch {
	case a < b:
		return -1, true
	case a > b:
		return 1, true
	}
	return 0, true
}

// Key is a type-tagged identity used for "number of different values"
// (values of different types differ).
func (v Val) Key() string {
	switch v.K {
	case KString:
		return "s:" + v.S
	case KInt:
		return "n:" + strconv.FormatInt(v.I, 10)
	case KFloat:
		return "n:" + strconv.FormatFloat(v.F, 'g', -1, 64)
	case KBool:
		if v.B {
			return "b:true"
		}
		return "b:false"
	}
	return ""
}

// JSON returns the value for the response "facts" object (nil = null).
func (v Val) JSON() any {
	switch v.K {
	case KString:
		return v.S
	case KInt:
		return v.I
	case KFloat:
		return v.F
	case KBool:
		return v.B
	}
	return nil
}
