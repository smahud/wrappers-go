// Parity: nous/src/main.py:2995-3012,3676-3680,3774-3780,3956-3961; nvidia-python/src/main.py:3355-3376,3403-3414,3924-3932; openrouter/src/main.py:1511-1519,1590-1598 | AUTH-034, CONTRACT-024
package httpx

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// MaxTokensCap is the operational output ceiling (1,000,000). Values above it are REJECTED with 400, never
// clamped (CONTRACT-024).
const MaxTokensCap = 1000000

type numKind int

const (
	numAbsent numKind = iota // missing or JSON null
	numBool                  // true / false (a Python int subclass)
	numInt                   // integer literal of any size
	numOther                 // float, string, array, object, NaN, ...
)

type numVal struct {
	kind numKind
	v    int64 // value for numBool and numInt, saturated at +-MaxInt64 for huge literals
}

func classify(o *jsonedit.Obj, field string) numVal {
	raw, ok := o.Get(field)
	if !ok {
		return numVal{kind: numAbsent}
	}
	return classifyRaw(raw)
}

func classifyRaw(raw json.RawMessage) numVal {
	s := string(raw)
	switch s {
	case "", "null":
		return numVal{kind: numAbsent}
	case "true":
		return numVal{kind: numBool, v: 1}
	case "false":
		return numVal{kind: numBool, v: 0}
	}
	if strings.ContainsAny(s, ".eE") || s == "NaN" || strings.Contains(s, "Infinity") {
		return numVal{kind: numOther}
	}
	if c := s[0]; c != '-' && (c < '0' || c > '9') {
		return numVal{kind: numOther}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		if s[0] == '-' {
			return numVal{kind: numInt, v: -1 << 63}
		}
		return numVal{kind: numInt, v: 1<<63 - 1}
	}
	return numVal{kind: numInt, v: n}
}

func notPositive(field string) string { return field + " must be a positive integer" }
func overCap(field string) string {
	return field + " exceeds maximum allowed value of " + strconv.Itoa(MaxTokensCap)
}

// ValidateMaxTokens is validate_max_tokens_field (Nous and OpenRouter local guard): an absent or null field is
// fine unless required ("<field> is required and must be a positive integer"); a bool, a non-integer or a
// value <= 0 is "<field> must be a positive integer"; a value above the cap is "<field> exceeds maximum
// allowed value of 1000000". It returns "" when the field is acceptable.
func ValidateMaxTokens(o *jsonedit.Obj, field string, required bool) string {
	n := classify(o, field)
	switch {
	case n.kind == numAbsent:
		if required {
			return field + " is required and must be a positive integer"
		}
		return ""
	case n.kind == numBool || n.kind == numOther:
		return notPositive(field)
	case n.v <= 0:
		return notPositive(field)
	case n.v > MaxTokensCap:
		return overCap(field)
	}
	return ""
}

// ValidateChatMaxTokensNvidia is the NVIDIA /v1/chat/completions rule: max_tokens, when present, must be an
// integer > 0 (a bool passes as in Python, where True is an int); then max_tokens and max_completion_tokens are
// each capped at 1,000,000 (the cap is the only check max_completion_tokens gets).
func ValidateChatMaxTokensNvidia(o *jsonedit.Obj) string {
	if n := classify(o, "max_tokens"); n.kind != numAbsent {
		if n.kind == numOther || n.v <= 0 {
			return notPositive("max_tokens")
		}
	}
	for _, f := range []string{"max_tokens", "max_completion_tokens"} {
		if n := classify(o, f); n.kind == numInt && n.v > MaxTokensCap {
			return overCap(f)
		}
	}
	return ""
}

// ValidateResponsesMaxTokens is the Responses rule (NVIDIA always; Nous and OpenRouter when their guard is
// active): max_output_tokens then max_tokens, each checked for positivity (bool rejected) and then for the cap
// before the next field is looked at.
func ValidateResponsesMaxTokens(o *jsonedit.Obj) string {
	for _, f := range []string{"max_output_tokens", "max_tokens"} {
		if msg := ValidateMaxTokens(o, f, false); msg != "" {
			return msg
		}
	}
	return ""
}

// ValidateMessagesMaxTokens is the NOUS /v1/messages rule only (validate_max_tokens_field with required=True):
// an absent or null max_tokens is "max_tokens is required and must be a positive integer"; a bool, a non-integer
// or a value <= 0 is the distinct "max_tokens must be a positive integer". NVIDIA has its own wording, see
// ValidateMessagesMaxTokensNvidia. It returns the message for an {"type":"error",...} body, or "".
func ValidateMessagesMaxTokens(o *jsonedit.Obj) string {
	return ValidateMaxTokens(o, "max_tokens", true)
}

// ValidateMessagesMaxTokensNvidia is the NVIDIA /v1/messages rule (nvidia-python/src/main.py:3924-3932, always
// on): every absent, null, bool, non-integer or <= 0 max_tokens is "max_tokens is required and must be a
// positive integer"; a value above 1,000,000 is "max_tokens exceeds maximum allowed value of 1000000".
func ValidateMessagesMaxTokensNvidia(o *jsonedit.Obj) string {
	n := classify(o, "max_tokens")
	if n.kind == numAbsent || n.kind == numBool || n.kind == numOther || n.v <= 0 {
		return "max_tokens is required and must be a positive integer"
	}
	if n.v > MaxTokensCap {
		return overCap("max_tokens")
	}
	return ""
}

// NativeProtocolValidation parses NATIVE_PROTOCOL_VALIDATION (default false; stripped, lower-cased, in
// {1,true,yes,on}). Nous and OpenRouter read it once at import.
func NativeProtocolValidation(raw string) bool {
	switch asciiLower(pyStrip(raw)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
