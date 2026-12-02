// Parity: common/translations/shared.py:760-875; common/translations/anthropic_stream.py:46-353 (Python truthiness, str(), slicing, strip over raw JSON values) | TRANSLATIONS-014, TRANSLATIONS-030
package msgstream

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// raw is one JSON value exactly as it appeared in the upstream frame. Translators never decode payloads into Go values:
// every Python expression (x.get(k) or d, isinstance, str(x), x[:n]) is evaluated over raw bytes so unknown values,
// numbers and nulls survive untouched.
type raw = json.RawMessage

const (
	kNull byte = iota
	kBool
	kNum
	kStr
	kArr
	kObj
	kBad
)

func kindOf(r raw) byte {
	if len(r) == 0 {
		return kBad
	}
	switch r[0] {
	case '{':
		return kObj
	case '[':
		return kArr
	case '"':
		return kStr
	case 't', 'f':
		return kBool
	case 'n':
		return kNull
	case 'N', 'I', '-':
		return kNum
	}
	if r[0] >= '0' && r[0] <= '9' {
		return kNum
	}
	return kBad
}

// pyTypeName is type(json.loads(r)).__name__.
func pyTypeName(r raw) string {
	switch kindOf(r) {
	case kNull:
		return "NoneType"
	case kBool:
		return "bool"
	case kNum:
		if isIntLiteral(r) {
			return "int"
		}
		return "float"
	case kStr:
		return "str"
	case kArr:
		return "list"
	case kObj:
		return "dict"
	}
	return "object"
}

func isIntLiteral(r raw) bool {
	for _, c := range r {
		if c == '.' || c == 'e' || c == 'E' || c == 'N' || c == 'I' {
			return false
		}
	}
	return true
}

func strRaw(s string) raw {
	b, _ := jsonedit.Marshal(s, jsonedit.Starlette)
	return b
}

func intRaw(n int64) raw { return raw(strconv.FormatInt(n, 10)) }

// decodeStr decodes a JSON string value (false when r is not a string).
func decodeStr(r raw) (string, bool) {
	if kindOf(r) != kStr {
		return "", false
	}
	o := jsonedit.NewObj()
	o.SetRaw("s", r)
	return o.Str("s")
}

func parseObj(r raw) (*jsonedit.Obj, bool) {
	if kindOf(r) != kObj {
		return nil, false
	}
	o, err := jsonedit.Parse(r)
	if err != nil {
		return nil, false
	}
	return o, true
}

func arrElems(r raw) ([]raw, bool) {
	if kindOf(r) != kArr {
		return nil, false
	}
	o := jsonedit.NewObj()
	o.SetRaw("a", r)
	els, ok := o.Arr("a")
	if !ok {
		return nil, false
	}
	out := make([]raw, len(els))
	for i, e := range els {
		out[i] = raw(e)
	}
	return out, true
}

func isZeroNumber(r raw) bool {
	s := string(r)
	if s == "NaN" || s == "Infinity" || s == "-Infinity" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 'e' || c == 'E' {
			break
		}
		if c >= '1' && c <= '9' {
			return false
		}
	}
	return true
}

// truthy mirrors Python bool(json.loads(r)).
func truthy(r raw) bool {
	switch kindOf(r) {
	case kNull:
		return false
	case kBool:
		return r[0] == 't'
	case kNum:
		return !isZeroNumber(r)
	case kStr:
		return len(r) > 2
	case kArr:
		els, _ := arrElems(r)
		return len(els) > 0
	case kObj:
		o, ok := parseObj(r)
		return ok && o.Len() > 0
	}
	return false
}

// getTruthy is the left operand of `o.get(k) or default`: the value when present and truthy.
func getTruthy(o *jsonedit.Obj, k string) (raw, bool) {
	r, ok := o.Get(k)
	if ok && truthy(r) {
		return raw(r), true
	}
	return nil, false
}

// getNotNull is `o.get(k) is not None`.
func getNotNull(o *jsonedit.Obj, k string) (raw, bool) {
	r, ok := o.Get(k)
	if ok && kindOf(r) != kNull {
		return raw(r), true
	}
	return nil, false
}

// getStr returns o.get(k) when it is a non-empty string (`isinstance(v, str) and v`).
func getStr(o *jsonedit.Obj, k string) (string, bool) {
	r, ok := o.Get(k)
	if !ok {
		return "", false
	}
	s, ok := decodeStr(r)
	if !ok || s == "" {
		return "", false
	}
	return s, true
}

// orEmptyObj evaluates `o.get(k) or {}` followed by a dict method call: a falsy value is the empty dict, a dict is
// returned and any other truthy value is the AttributeError Python would raise.
func orEmptyObj(o *jsonedit.Obj, k string) (*jsonedit.Obj, error) {
	r, ok := o.Get(k)
	if !ok || !truthy(r) {
		return jsonedit.NewObj(), nil
	}
	if d, ok := parseObj(r); ok {
		return d, nil
	}
	return nil, attrError(raw(r))
}

// pyError is an exception the Python translator would raise while handling a frame.
type pyError struct{ msg string }

func (e *pyError) Error() string { return e.msg }

func attrError(r raw) error {
	return &pyError{msg: "'" + pyTypeName(r) + "' object has no attribute 'get'"}
}

// firstChoice evaluates `(chunk.get("choices") or [{}])[0]` followed by a dict method call.
func firstChoice(chunk *jsonedit.Obj) (*jsonedit.Obj, error) {
	r, ok := chunk.Get("choices")
	if !ok || !truthy(r) {
		return jsonedit.NewObj(), nil
	}
	els, ok := arrElems(raw(r))
	if !ok {
		// a truthy non-list: indexing [0] on a str/dict is not meaningful for a chat chunk
		return jsonedit.NewObj(), nil
	}
	if len(els) == 0 {
		return jsonedit.NewObj(), nil
	}
	if c, ok := parseObj(els[0]); ok {
		return c, nil
	}
	return nil, attrError(els[0])
}

// choicesFirst is NVIDIA's `_cl = chunk.get('choices') or []; ch = _cl[0] or {}` followed by a dict method call:
// (nil, nil) when choices is falsy (the caller skips the chunk), the empty dict for a falsy first element.
func choicesFirst(chunk *jsonedit.Obj) (*jsonedit.Obj, error) {
	r, ok := chunk.Get("choices")
	if !ok || !truthy(r) {
		return nil, nil
	}
	els, ok := arrElems(raw(r))
	if !ok || len(els) == 0 {
		return nil, nil
	}
	if !truthy(els[0]) {
		return jsonedit.NewObj(), nil
	}
	if o, ok := parseObj(els[0]); ok {
		return o, nil
	}
	return nil, attrError(els[0])
}

// pySpace reports Python str.isspace characters.
func isPySpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func pyStrip(s string) string { return strings.TrimFunc(s, isPySpace) }

// truncRunes is s[:n] over code points.
func truncRunes(s string, n int) string {
	if len(s) <= n { // fewer bytes than n implies fewer runes than n
		return s
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// pyStr is str(json.loads(r)).
func pyStr(r raw) string {
	switch kindOf(r) {
	case kNull:
		return "None"
	case kBool:
		if r[0] == 't' {
			return "True"
		}
		return "False"
	case kNum:
		return pyNum(r)
	case kStr:
		s, _ := decodeStr(r)
		return s
	}
	return pyRepr(r)
}

func pyNum(r raw) string {
	s := string(r)
	switch s {
	case "NaN":
		return "nan"
	case "Infinity":
		return "inf"
	case "-Infinity":
		return "-inf"
	}
	if isIntLiteral(r) {
		return s
	}
	out, err := jsonedit.Reformat(r, jsonedit.PyDefault)
	if err != nil {
		return s
	}
	return string(out)
}

// pyRepr is repr(json.loads(r)) for containers and scalars.
func pyRepr(r raw) string {
	switch kindOf(r) {
	case kStr:
		s, _ := decodeStr(r)
		return pyStrRepr(s)
	case kArr:
		els, _ := arrElems(r)
		parts := make([]string, len(els))
		for i, e := range els {
			parts[i] = pyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case kObj:
		o, ok := parseObj(r)
		if !ok {
			return string(r)
		}
		ms := o.Members()
		parts := make([]string, len(ms))
		for i, m := range ms {
			parts[i] = pyStrRepr(m.Key) + ": " + pyRepr(raw(m.Raw))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return pyStr(r)
}

// pyStrRepr is repr(str): single quotes unless the text holds a single quote and no double quote.
func pyStrRepr(s string) string {
	q := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		q = '"'
	}
	var b strings.Builder
	b.WriteByte(q)
	for _, c := range s {
		switch {
		case c == rune(q) || c == '\\':
			b.WriteByte('\\')
			b.WriteRune(c)
		case c == '\n':
			b.WriteString("\\n")
		case c == '\r':
			b.WriteString("\\r")
		case c == '\t':
			b.WriteString("\\t")
		case c < 0x20 || c == 0x7f:
			b.WriteString("\\x")
			b.WriteString(hex2(int(c)))
		default:
			b.WriteRune(c)
		}
	}
	b.WriteByte(q)
	return b.String()
}

func hex2(n int) string {
	const d = "0123456789abcdef"
	return string([]byte{d[(n>>4)&15], d[n&15]})
}

// numAdd is `a + b` for two JSON numbers (ints stay ints, anything else is a float); ok is false when Python would
// raise TypeError (null, string, container operands).
func numAdd(a, b raw) (raw, bool) {
	if kindOf(a) != kNum || kindOf(b) != kNum {
		return nil, false
	}
	if isIntLiteral(a) && isIntLiteral(b) {
		x, e1 := strconv.ParseInt(string(a), 10, 64)
		y, e2 := strconv.ParseInt(string(b), 10, 64)
		if e1 == nil && e2 == nil {
			return intRaw(x + y), true
		}
	}
	x, e1 := strconv.ParseFloat(string(a), 64)
	y, e2 := strconv.ParseFloat(string(b), 64)
	if e1 != nil || e2 != nil {
		return nil, false
	}
	out, err := jsonedit.Marshal(x+y, jsonedit.PyDefault)
	if err != nil {
		return nil, false
	}
	return out, true
}

// orZero is `v or 0` over an optional raw value.
func orZero(r raw, present bool) raw {
	if present && truthy(r) {
		return r
	}
	return raw("0")
}

// reasoningStr is `reason = delta.get("reasoning_content") or delta.get("reasoning")` followed by
// `isinstance(reason, str) and reason`.
func reasoningStr(delta *jsonedit.Obj) (string, bool) {
	if r, ok := getTruthy(delta, "reasoning_content"); ok {
		s, ok := decodeStr(r)
		return s, ok
	}
	r, ok := delta.Get("reasoning")
	if !ok {
		return "", false
	}
	s, ok := decodeStr(raw(r))
	return s, ok && s != ""
}
