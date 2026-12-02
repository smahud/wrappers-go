// Parity: common/translations/shared.py:232-296,878-1146 (Python truthiness, str(), repr(), strip, slicing semantics used by the converters) | TRANSLATIONS-007, TRANSLATIONS-008, TRANSLATIONS-009, TRANSLATIONS-045
package messages

import (
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// raw is one JSON value exactly as it appeared in the input. The converters never decode a payload into Go values:
// every Python expression (x.get(k) or d, isinstance, str(x), x[:n]) is evaluated over raw bytes with the helpers in
// this file, so unknown fields, numbers and key order survive untouched.
type raw = json.RawMessage

// JSON kinds of a raw value.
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

// strRaw JSON-encodes s compactly (UTF-8, no HTML escaping).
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

// parseObj returns r as an object (false when it is not one).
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

// arrElems returns the raw elements of an array value.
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

// isZeroNumber reports whether a JSON number literal is zero (0, -0, 0.0, 0e5, ...).
func isZeroNumber(r raw) bool {
	s := string(r)
	if s == "NaN" || s == "Infinity" || s == "-Infinity" {
		return false // nan is truthy in Python; inf is non-zero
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

// getTruthy returns o.get(k) when it is present and truthy (the left side of Python's `o.get(k) or default`).
func getTruthy(o *jsonedit.Obj, k string) (raw, bool) {
	r, ok := o.Get(k)
	if ok && truthy(r) {
		return raw(r), true
	}
	return nil, false
}

// getNotNull returns o.get(k) when present and not null (Python `is not None` after .get).
func getNotNull(o *jsonedit.Obj, k string) (raw, bool) {
	r, ok := o.Get(k)
	if ok && kindOf(r) != kNull {
		return raw(r), true
	}
	return nil, false
}

// getStrIs reports whether o.get(k) is the string want.
func getStrIs(o *jsonedit.Obj, k, want string) bool {
	r, ok := o.Get(k)
	if !ok {
		return false
	}
	s, isStr := decodeStr(raw(r))
	return isStr && s == want
}

// isPySpace is str.isspace for one rune: unicode.IsSpace plus the ASCII separators 0x1c-0x1f.
func isPySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func pyLStrip(s string) string { return strings.TrimLeftFunc(s, isPySpace) }
func pyRStrip(s string) string { return strings.TrimRightFunc(s, isPySpace) }
func pyStrip(s string) string  { return strings.TrimFunc(s, isPySpace) }

// truncRunes is s[:n] for a Python str (code points, not bytes).
func truncRunes(s string, n int) string {
	if len(s) <= n { // fewer bytes than n implies fewer code points than n
		return s
	}
	i := 0
	for count := 0; i < len(s); count++ {
		if count == n {
			return s[:i]
		}
		_, w := utf8.DecodeRuneInString(s[i:])
		i += w
	}
	return s
}

// pyStr is str(json.loads(r)).
func pyStr(r raw) string {
	if s, ok := decodeStr(r); ok {
		return s
	}
	return pyRepr(r)
}

// pyRepr is repr(json.loads(r)) for JSON-derived Python values.
func pyRepr(r raw) string {
	switch kindOf(r) {
	case kNull:
		return "None"
	case kBool:
		if r[0] == 't' {
			return "True"
		}
		return "False"
	case kNum:
		return pyNumStr(r)
	case kStr:
		s, _ := decodeStr(r)
		return pyStrRepr(s)
	case kArr:
		els, _ := arrElems(r)
		var b strings.Builder
		b.WriteByte('[')
		for i, e := range els {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pyRepr(e))
		}
		b.WriteByte(']')
		return b.String()
	case kObj:
		o, ok := parseObj(r)
		if !ok {
			return "{}"
		}
		var b strings.Builder
		b.WriteByte('{')
		for i, m := range o.Members() {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pyStrRepr(m.Key))
			b.WriteString(": ")
			b.WriteString(pyRepr(raw(m.Raw)))
		}
		b.WriteByte('}')
		return b.String()
	}
	return string(r)
}

// pyNumStr renders a JSON number literal the way str() renders the Python int/float json.loads produces.
func pyNumStr(r raw) string {
	s := string(r)
	switch s {
	case "NaN":
		return "nan"
	case "Infinity":
		return "inf"
	case "-Infinity":
		return "-inf"
	}
	if strings.ContainsAny(s, ".eE") {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil && !math.IsInf(f, 0) {
			return s
		}
		if math.IsInf(f, 1) {
			return "inf"
		}
		if math.IsInf(f, -1) {
			return "-inf"
		}
		b, e := jsonedit.Marshal(f, jsonedit.PyDefault)
		if e != nil {
			return s
		}
		return string(b)
	}
	if s == "-0" {
		return "0"
	}
	return s
}

// pyStrRepr is repr(str).
func pyStrRepr(s string) string {
	quote := byte('\'')
	if strings.IndexByte(s, '\'') >= 0 && strings.IndexByte(s, '"') < 0 {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == rune(quote) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\x` + hex2(int(r)))
		case r < 0x7f:
			b.WriteRune(r)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r <= 0xff:
			b.WriteString(`\x` + hex2(int(r)))
		case r <= 0xffff:
			b.WriteString(`\u` + hexN(int(r), 4))
		default:
			b.WriteString(`\U` + hexN(int(r), 8))
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func hex2(n int) string { return hexN(n, 2) }

func hexN(n, width int) string {
	h := strconv.FormatInt(int64(n), 16)
	for len(h) < width {
		h = "0" + h
	}
	return h
}

// pyJSONDumps is json.dumps(value) (ensure_ascii=True, ", " / ": " separators) of a raw value; ok=false when the value
// cannot be re-encoded.
func pyJSONDumps(r raw) (string, bool) {
	out, err := jsonedit.Reformat(r, jsonedit.PyDefault)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// pyJSONDumpsUTF8 is json.dumps(value, ensure_ascii=False).
func pyJSONDumpsUTF8(r raw) (string, bool) {
	out, err := jsonedit.Reformat(r, jsonedit.SSEData)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// pyLoads is json.loads(text): the parsed value re-expressed as raw JSON (duplicate keys collapsed, floats in Python
// repr), or false when Python would raise.
func pyLoads(text string) (raw, bool) {
	if strings.HasPrefix(text, "\xef\xbb\xbf") { // json.loads(str) rejects a BOM
		return nil, false
	}
	b := []byte(text)
	if _, err := jsonedit.PyType(b); err != nil {
		return nil, false
	}
	out, err := jsonedit.Reformat(b, jsonedit.SSEData)
	if err != nil {
		return raw(strings.TrimSpace(text)), true
	}
	return raw(out), true
}

// compactRaw re-expresses a raw JSON value compactly (Starlette spacing); values Starlette cannot carry (NaN) keep the
// ", " spacing of the Python profile.
func compactRaw(r raw) raw {
	if out, err := jsonedit.Reformat(r, jsonedit.Starlette); err == nil {
		return out
	}
	if out, err := jsonedit.Reformat(r, jsonedit.SSEData); err == nil {
		return out
	}
	return r
}

// numVal is a Python number extracted from a raw value.
type numVal struct {
	isInt bool
	i     *big.Int
	f     float64
}

// numOf evaluates `x or 0` as a number for summing (bool counts as int, anything non-numeric as 0).
func numOf(r raw, present bool) numVal {
	if !present || !truthy(r) {
		return numVal{isInt: true, i: big.NewInt(0)}
	}
	switch kindOf(r) {
	case kBool:
		return numVal{isInt: true, i: big.NewInt(1)}
	case kNum:
		s := string(r)
		if !strings.ContainsAny(s, ".eE") && s != "NaN" && s != "Infinity" && s != "-Infinity" {
			if n, ok := new(big.Int).SetString(s, 10); ok {
				return numVal{isInt: true, i: n}
			}
		}
		f, _ := strconv.ParseFloat(s, 64)
		if s == "NaN" {
			f = math.NaN()
		}
		return numVal{f: f}
	}
	return numVal{isInt: true, i: big.NewInt(0)}
}

func (a numVal) float() float64 {
	if a.isInt {
		f, _ := new(big.Float).SetInt(a.i).Float64()
		return f
	}
	return a.f
}

// sumRaw is a + b as raw JSON.
func sumRaw(a, b numVal) raw {
	if a.isInt && b.isInt {
		return raw(new(big.Int).Add(a.i, b.i).String())
	}
	out, err := jsonedit.Marshal(a.float()+b.float(), jsonedit.SSEData)
	if err != nil {
		return raw("0")
	}
	return out
}

func decodeRune(s string) (rune, int) { return utf8.DecodeRuneInString(s) }

func itoa(n int) string { return strconv.Itoa(n) }
