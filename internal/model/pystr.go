// Parity: common/model/identity.py:12-24 (urllib.parse.unquote, str.strip, str.lower); common/model/validation.py:25-35 (str(), truthiness) | MODEL-018, MODEL-028, MODEL-037
package model

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// This file holds the small Python-semantics helpers the model plane needs: str.strip(), str.lower(),
// urllib.parse.unquote(), str slicing by code points, str()/truthiness of a decoded JSON value and repr().

func isPySpace(r rune) bool {
	if r >= 0x1c && r <= 0x1f {
		return true
	}
	return unicode.IsSpace(r)
}

// PyStrip is Python str.strip() with no argument (Unicode whitespace, including U+001C..U+001F).
func PyStrip(s string) string {
	return strings.TrimFunc(s, isPySpace)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isCased(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) }

func isCaseIgnorable(r rune) bool {
	switch r {
	case '\'', '.', ':', '·', '’', '­':
		return true
	}
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk)
}

func finalSigma(rs []rune, i int) bool {
	before := false
	for j := i - 1; j >= 0; j-- {
		if isCaseIgnorable(rs[j]) {
			continue
		}
		before = isCased(rs[j])
		break
	}
	if !before {
		return false
	}
	for j := i + 1; j < len(rs); j++ {
		if isCaseIgnorable(rs[j]) {
			continue
		}
		return !isCased(rs[j])
	}
	return true
}

// PyLower is Python str.lower(): full Unicode lower-casing, including U+0130 -> "i̇" and the final-sigma rule.
func PyLower(s string) string {
	if isASCII(s) {
		return strings.ToLower(s)
	}
	rs := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range rs {
		switch r {
		case 0x130:
			b.WriteString("i̇")
		case 0x3a3:
			if finalSigma(rs, i) {
				b.WriteRune(0x3c2)
			} else {
				b.WriteRune(0x3c3)
			}
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// truncRunes is Python s[:n] by code points (a negative n drops |n| code points from the end).
func truncRunes(s string, n int) string {
	if n >= 0 {
		if len(s) <= n { // fewer bytes than the limit means fewer code points too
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
	rs := []rune(s)
	keep := len(rs) + n
	if keep <= 0 {
		return ""
	}
	return string(rs[:keep])
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func inRange(b byte, lo, hi byte) bool { return b >= lo && b <= hi }

// invalidPrefixLen is the length of the maximal subpart of an ill-formed UTF-8 sequence that Python's "replace"
// error handler turns into one U+FFFD. b[0] starts an invalid sequence.
func invalidPrefixLen(b []byte) int {
	c := b[0]
	var lo, hi byte
	need := 0
	switch {
	case inRange(c, 0xc2, 0xdf):
		return 1
	case c == 0xe0:
		lo, hi, need = 0xa0, 0xbf, 2
	case c == 0xed:
		lo, hi, need = 0x80, 0x9f, 2
	case inRange(c, 0xe1, 0xec), c == 0xee, c == 0xef:
		lo, hi, need = 0x80, 0xbf, 2
	case c == 0xf0:
		lo, hi, need = 0x90, 0xbf, 3
	case inRange(c, 0xf1, 0xf3):
		lo, hi, need = 0x80, 0xbf, 3
	case c == 0xf4:
		lo, hi, need = 0x80, 0x8f, 3
	default:
		return 1
	}
	if len(b) < 2 || !inRange(b[1], lo, hi) {
		return 1
	}
	n := 2
	for n <= need && n < len(b) && inRange(b[n], 0x80, 0xbf) {
		n++
	}
	return n
}

func decodeUTF8Replace(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for i := 0; i < len(b); {
		if b[i] < utf8.RuneSelf {
			sb.WriteByte(b[i])
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			sb.Write(b[i : i+size])
			i += size
			continue
		}
		sb.WriteRune(utf8.RuneError)
		i += invalidPrefixLen(b[i:])
	}
	return sb.String()
}

// PyUnquote is urllib.parse.unquote(s) (percent-decoding, UTF-8 with errors="replace", '+' untouched). Python splits
// the text into ASCII runs and decodes each run on its own; non-ASCII characters pass through unchanged.
func PyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] >= utf8.RuneSelf {
			_, size := utf8.DecodeRuneInString(s[i:])
			out.WriteString(s[i : i+size])
			i += size
			continue
		}
		j := i
		for j < len(s) && s[j] < utf8.RuneSelf {
			j++
		}
		chunk := s[i:j]
		raw := make([]byte, 0, len(chunk))
		for k := 0; k < len(chunk); k++ {
			if chunk[k] == '%' && k+2 < len(chunk) && hexVal(chunk[k+1]) >= 0 && hexVal(chunk[k+2]) >= 0 {
				raw = append(raw, byte(hexVal(chunk[k+1])<<4|hexVal(chunk[k+2])))
				k += 2
				continue
			}
			raw = append(raw, chunk[k])
		}
		out.WriteString(decodeUTF8Replace(raw))
		i = j
	}
	return out.String()
}

// PyReprStr is Python repr() of a str.
func PyReprStr(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == rune(quote), r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\x`)
			b.WriteString(hex2(int(r)))
		case r < 0x7f:
			b.WriteRune(r)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r <= 0xff:
			b.WriteString(`\x`)
			b.WriteString(hex2(int(r)))
		case r <= 0xffff:
			b.WriteString(`\u`)
			b.WriteString(hexN(int(r), 4))
		default:
			b.WriteString(`\U`)
			b.WriteString(hexN(int(r), 8))
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func hex2(v int) string { return hexN(v, 2) }

func hexN(v, n int) string {
	s := strconv.FormatInt(int64(v), 16)
	for len(s) < n {
		s = "0" + s
	}
	return s
}

// jsonNumber parses a raw JSON number literal (including the NaN/Infinity spellings Python accepts).
func jsonNumber(raw []byte) (float64, bool) {
	switch string(raw) {
	case "NaN":
		return math.NaN(), true
	case "Infinity":
		return math.Inf(1), true
	case "-Infinity":
		return math.Inf(-1), true
	}
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f, true
		}
		return 0, false
	}
	return f, true
}

func isIntLiteral(raw []byte) bool {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return false
	}
	for _, c := range raw {
		if c == '.' || c == 'e' || c == 'E' || c == 'N' || c == 'I' {
			return false
		}
	}
	return true
}

// decodeJSONString decodes a raw JSON string token (lone surrogate escapes become U+FFFD).
func decodeJSONString(raw []byte) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// PyTruthy is bool(value) for a decoded JSON value (absent or empty raw means Python None).
func PyTruthy(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	switch raw[0] {
	case 'n', 'f':
		return false
	case 't':
		return true
	case '"':
		s, ok := decodeJSONString(raw)
		return !ok || s != ""
	case '[':
		o := jsonedit.NewObj()
		o.SetRaw("v", raw)
		arr, ok := o.Arr("v")
		return !ok || len(arr) > 0
	case '{':
		o := jsonedit.NewObj()
		o.SetRaw("v", raw)
		inner, ok := o.Obj("v")
		return !ok || inner.Len() > 0
	}
	if f, ok := jsonNumber(raw); ok {
		return f != 0 || math.IsNaN(f)
	}
	return true
}

// PyStr is str(value) for a decoded JSON value (None -> "None", True -> "True", containers -> their repr).
func PyStr(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "None"
	}
	if raw[0] == '"' {
		if s, ok := decodeJSONString(raw); ok {
			return s
		}
	}
	return pyRepr(raw)
}

func pyRepr(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "None"
	}
	switch raw[0] {
	case 'n':
		return "None"
	case 't':
		return "True"
	case 'f':
		return "False"
	case '"':
		s, _ := decodeJSONString(raw)
		return PyReprStr(s)
	case '[':
		o := jsonedit.NewObj()
		o.SetRaw("v", raw)
		arr, ok := o.Arr("v")
		if !ok {
			return string(raw)
		}
		parts := make([]string, len(arr))
		for i, e := range arr {
			parts[i] = pyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case '{':
		o := jsonedit.NewObj()
		o.SetRaw("v", raw)
		inner, ok := o.Obj("v")
		if !ok {
			return string(raw)
		}
		ms := inner.Members()
		parts := make([]string, len(ms))
		for i, m := range ms {
			parts[i] = PyReprStr(m.Key) + ": " + pyRepr(m.Raw)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if isIntLiteral(raw) {
		s := string(raw)
		if s == "-0" {
			return "0"
		}
		return s
	}
	f, ok := jsonNumber(raw)
	if !ok {
		return string(raw)
	}
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	b, err := jsonedit.Marshal(f, jsonedit.PyDefault)
	if err != nil {
		return string(raw)
	}
	return string(b)
}
