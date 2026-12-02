// Parity: common/model/sanitize.py:1-75 | MODEL-037
package model

import (
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// wsClass is Python's Unicode \s for str patterns (str.isspace characters).
const wsClass = `[\t-\r\x1c-\x20\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]`

var (
	secretValueRe = regexp.MustCompile(`(?i)(bearer` + wsClass + `+|(?:nvapi|sk|ghp|github_pat)[_\-])[A-Za-z0-9_\-\.]+`)
	// accountValueRe lacks the two \b assertions (RE2 \b is ASCII-only, Python's is Unicode); redactAccount checks
	// them by hand.
	accountValueRe  = regexp.MustCompile(`(?i)(account|tenant|project)(` + wsClass + `*(?:[:=]` + wsClass + `*)?['"]?)([A-Za-z0-9][A-Za-z0-9._:-]{2,127})`)
	functionValueRe = regexp.MustCompile(`(?i)(function(?:` + wsClass + `+id)?` + wsClass + `*['"])([^'"]{3,256})(['"])`)
	sensitiveKeyRe  = regexp.MustCompile(`(?i)(authorization|api[_-]?key|access[_-]?token|refresh[_-]?token|secret|password|credential|prompt|messages?|request[_-]?body|input|content)`)
	accountHintRe   = regexp.MustCompile(`(?i)(?:account|tenant|project)[^A-Za-z0-9]+([A-Za-z0-9._:-]{3,128})`)
)

var allowedTopLevel = map[string]struct{}{
	"status": {}, "title": {}, "detail": {}, "message": {}, "code": {}, "type": {}, "error": {},
	"request_id": {}, "requestId": {}, "trace_id": {}, "traceId": {}, "retry_after": {},
}

// DefaultDetailChars is the default bound of sanitize_error_detail output.
const DefaultDetailChars = 4000

const redacted = "[REDACTED]"

func isWordRune(r rune) bool { return r == '_' || pyIsAlnum(r) }

func wordBefore(s string, i int) bool {
	if i <= 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return isWordRune(r)
}

func wordAt(s string, i int) bool {
	if i >= len(s) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return isWordRune(r)
}

// redactAccount replaces the identifier that follows "account|tenant|project" (optionally after ':' or '=' and a
// quote) while keeping the label: "Function not found for account acct" -> "... for account [REDACTED]".
func redactAccount(s string) string {
	var out strings.Builder
	pos, scan := 0, 0
	for scan <= len(s) {
		loc := accountValueRe.FindStringSubmatchIndex(s[scan:])
		if loc == nil {
			break
		}
		start, kwEnd, idStart, end := scan+loc[0], scan+loc[3], scan+loc[6], scan+loc[1]
		if !wordBefore(s, start) && !wordAt(s, kwEnd) {
			out.WriteString(s[pos:idStart])
			out.WriteString(redacted)
			pos, scan = end, end
			continue
		}
		_, w := utf8.DecodeRuneInString(s[start:])
		scan = start + w
	}
	out.WriteString(s[pos:])
	return out.String()
}

// redactFunction replaces the quoted value of "function [id] 'x'".
func redactFunction(s string) string {
	var out strings.Builder
	pos, scan := 0, 0
	for scan <= len(s) {
		loc := functionValueRe.FindStringSubmatchIndex(s[scan:])
		if loc == nil {
			break
		}
		start, labelEnd, valEnd, end := scan+loc[0], scan+loc[3], scan+loc[5], scan+loc[1]
		if !wordBefore(s, start) {
			out.WriteString(s[pos:labelEnd])
			out.WriteString(redacted)
			out.WriteString(s[valEnd:end])
			pos, scan = end, end
			continue
		}
		_, w := utf8.DecodeRuneInString(s[start:])
		scan = start + w
	}
	out.WriteString(s[pos:])
	return out.String()
}

func redactIdentifiers(s string) string { return redactFunction(redactAccount(s)) }

func redactSecrets(s string) string {
	return secretValueRe.ReplaceAllString(s, "${1}"+redacted)
}

// scrubRaw is sanitize._scrub over a decoded JSON value. The result is one of: *jsonedit.Obj, []any, string,
// json.RawMessage (integers, booleans), float64, nil.
func scrubRaw(raw json.RawMessage, top bool) interface{} {
	if len(raw) == 0 {
		return nil
	}
	switch raw[0] {
	case '{':
		obj, err := jsonedit.Parse(raw)
		if err != nil {
			return nil
		}
		out := jsonedit.NewObj()
		for _, m := range obj.Members() {
			if sensitiveKeyRe.MatchString(m.Key) {
				_ = out.Set(m.Key, redacted)
				continue
			}
			if _, ok := allowedTopLevel[m.Key]; top && !ok {
				_ = out.Set(m.Key, redacted)
				continue
			}
			_ = out.Set(m.Key, scrubRaw(m.Raw, false))
		}
		return out
	case '[':
		holder := jsonedit.NewObj()
		holder.SetRaw("v", raw)
		elems, _ := holder.Arr("v")
		if len(elems) > 32 {
			elems = elems[:32]
		}
		out := make([]interface{}, len(elems))
		for i, e := range elems {
			out[i] = scrubRaw(e, false)
		}
		return out
	case '"':
		s, _ := decodeJSONString(raw)
		return redactIdentifiers(redactSecrets(truncRunes(s, 4000)))
	case 'n':
		return nil
	case 't', 'f':
		return json.RawMessage(raw)
	}
	if isIntLiteral(raw) {
		return json.RawMessage(raw)
	}
	f, ok := jsonNumber(raw)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

func finishSanitized(scrubbed interface{}, maxChars int) string {
	b, err := jsonedit.Marshal(scrubbed, jsonedit.SSEData)
	if err != nil {
		return truncRunes("null", maxChars)
	}
	return truncRunes(string(b), maxChars)
}

// SanitizeErrorValue sanitizes an already decoded payload (a dict, list or scalar given as raw JSON).
func SanitizeErrorValue(payload json.RawMessage, maxChars int) string {
	return finishSanitized(scrubRaw(payload, true), maxChars)
}

// SanitizeErrorDetail returns bounded, JSON-safe, credential- and content-redacted diagnostics. A payload that
// parses as JSON is scrubbed structurally (sensitive keys, top-level allow-list, lists cut to 32 elements, strings
// cut to 4000 then secrets and account/tenant/project/function identifiers redacted, NaN/Inf -> null); any other
// text is cut to maxChars, redacted and returned as a JSON string. The output is json.dumps(...)[:maxChars].
func SanitizeErrorDetail(payload string, maxChars int) string {
	if !strings.HasPrefix(payload, "\ufeff") {
		if _, err := jsonedit.PyType([]byte(payload)); err == nil {
			doc := strings.Trim(payload, " \t\n\r")
			return finishSanitized(scrubRaw(json.RawMessage(doc), true), maxChars)
		}
	}
	text := redactIdentifiers(redactSecrets(truncRunes(payload, maxChars)))
	return finishSanitized(text, maxChars)
}

// ErrorText is common.model.errors.error_text for a string payload (first 4000 characters).
func ErrorText(payload string) string { return truncRunes(payload, 4000) }

// ErrorTextValue is error_text for a decoded JSON payload: json.dumps(payload, ensure_ascii=False)[:4000].
func ErrorTextValue(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
	if payload[0] == 'n' {
		return ""
	}
	b, err := jsonedit.Marshal(payload, jsonedit.SSEData)
	if err != nil {
		return truncRunes(PyStr(payload), 4000)
	}
	return truncRunes(string(b), 4000)
}

// ProviderAccountHint extracts a provider account identifier hint from (already stringified) error text without
// returning the raw text: the 3..128 character identifier after "account|tenant|project" and a separator.
func ProviderAccountHint(text string) string {
	m := accountHintRe.FindStringSubmatch(truncRunes(text, 4000))
	if m == nil {
		return ""
	}
	return m[1]
}

// ErrorAccountScope is the account scope of an upstream error observation (MODEL-059): the fingerprint of the
// account hint when the error payload carries one, else the fingerprint of the API key. The key itself never leaves
// this function.
func ErrorAccountScope(apiKey, payloadText string) string {
	if hint := ProviderAccountHint(payloadText); hint != "" {
		return CredentialFingerprint(hint)
	}
	return CredentialFingerprint(apiKey)
}
