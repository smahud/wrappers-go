// Parity: common/compat.py:25-131,341-558 (Python truthiness, str(), repr(), strip and slicing semantics used by the Responses adapter) | TRANSLATIONS-001, TRANSLATIONS-003, TRANSLATIONS-017, TRANSLATIONS-018, STREAMING-019, STREAMING-020
package responses

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// raw is one JSON value exactly as it appeared in the input. The adapter never decodes a payload into Go values: every
// Python expression over a parsed chunk (c.get(k) or d, isinstance, str(x), x[:n]) is evaluated over raw bytes.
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

// getTruthy returns o.get(k) when it is present and truthy (the left side of `o.get(k) or default`).
func getTruthy(o *jsonedit.Obj, k string) (raw, bool) {
	r, ok := o.Get(k)
	if ok && truthy(r) {
		return raw(r), true
	}
	return nil, false
}

func getNotNull(o *jsonedit.Obj, k string) (raw, bool) {
	r, ok := o.Get(k)
	if ok && kindOf(r) != kNull {
		return raw(r), true
	}
	return nil, false
}

func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

func pyStrip(s string) string { return strings.TrimFunc(s, isPySpace) }

// truncRunes is s[:n] for a Python str (code points, not bytes).
func truncRunes(s string, n int) string {
	if len(s) <= n {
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
			b.WriteString(`\x` + hexN(int(r), 2))
		case r < 0x7f:
			b.WriteRune(r)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r <= 0xff:
			b.WriteString(`\x` + hexN(int(r), 2))
		case r <= 0xffff:
			b.WriteString(`\u` + hexN(int(r), 4))
		default:
			b.WriteString(`\U` + hexN(int(r), 8))
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func hexN(n, width int) string {
	h := strconv.FormatInt(int64(n), 16)
	for len(h) < width {
		h = "0" + h
	}
	return h
}

// jsonString renders s as a compact JSON string value (UTF-8, no HTML escaping).
func jsonString(s string) raw {
	b, _ := jsonedit.Marshal(s, jsonedit.Starlette)
	return b
}
