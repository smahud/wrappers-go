// Parity: starlette.responses.JSONResponse.render; CPython json.dumps (encoder.py, Modules/_json.c); common/compat.py:261-262 | TRANSLATIONS-053
package jsonedit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Profile selects one of the three serialisations the Python originals use.
type Profile int

const (
	// Starlette is JSONResponse: ensure_ascii=False, allow_nan=False, separators (",", ":").
	Starlette Profile = iota
	// PyDefault is json.dumps(obj): separators (", ", ": "), ensure_ascii=True, allow_nan=True.
	PyDefault
	// SSEData is json.dumps(obj, ensure_ascii=False) as used in "data: ..." frames: separators (", ", ": "), UTF-8.
	SSEData

	// compact is the internal storage form: Starlette spacing but NaN/Infinity allowed (they are valid Python input).
	compact Profile = 100

	// lenient is a flag bit: lone surrogates are replaced instead of failing, so that a NaN error later in the document
	// can win over the surrogate error (Python raises the NaN ValueError inside json.dumps, before .encode runs).
	lenient Profile = 1 << 10
)

func (p Profile) base() Profile { return p &^ lenient }

func (p Profile) itemSep() string {
	if p.base() == Starlette || p.base() == compact {
		return ","
	}
	return ", "
}

func (p Profile) keySep() string {
	if p.base() == Starlette || p.base() == compact {
		return ":"
	}
	return ": "
}

func (p Profile) ensureASCII() bool { return p.base() == PyDefault }
func (p Profile) allowNaN() bool    { return p.base() != Starlette }

// ErrNaN mirrors Python's ValueError("Out of range float values are not JSON compliant") for the Starlette profile.
var ErrNaN = errors.New("Out of range float values are not JSON compliant")

// ErrSurrogate mirrors the UnicodeEncodeError Python raises when a lone surrogate must be encoded as UTF-8.
var ErrSurrogate = errors.New("jsonedit: lone surrogate cannot be encoded as UTF-8")

const hexDigits = "0123456789abcdef"

func appendEscapedRune(dst []byte, r rune, p Profile) ([]byte, error) {
	switch r {
	case '"':
		return append(dst, '\\', '"'), nil
	case '\\':
		return append(dst, '\\', '\\'), nil
	case '\n':
		return append(dst, '\\', 'n'), nil
	case '\r':
		return append(dst, '\\', 'r'), nil
	case '\t':
		return append(dst, '\\', 't'), nil
	case '\b':
		return append(dst, '\\', 'b'), nil
	case '\f':
		return append(dst, '\\', 'f'), nil
	}
	if r < 0x20 {
		return appendU(dst, uint32(r)), nil
	}
	if p.ensureASCII() {
		switch {
		case r < 0x7f:
			return append(dst, byte(r)), nil
		case r < 0x10000:
			return appendU(dst, uint32(r)), nil
		default:
			r -= 0x10000
			dst = appendU(dst, 0xD800+uint32(r>>10))
			return appendU(dst, 0xDC00+uint32(r&0x3FF)), nil
		}
	}
	if r >= 0xD800 && r <= 0xDFFF {
		if p&lenient != 0 {
			return append(dst, "\uFFFD"...), nil
		}
		return dst, ErrSurrogate
	}
	return utf8.AppendRune(dst, r), nil
}

func appendU(dst []byte, u uint32) []byte {
	return append(dst, '\\', 'u', hexDigits[u>>12&0xF], hexDigits[u>>8&0xF], hexDigits[u>>4&0xF], hexDigits[u&0xF])
}

// appendString appends s as a JSON string. Invalid UTF-8 becomes U+FFFD (a Python str cannot hold it).
func appendString(dst []byte, s string, p Profile) ([]byte, error) {
	dst = append(dst, '"')
	var err error
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' && c < 0x7f {
				dst = append(dst, c)
			} else if dst, err = appendEscapedRune(dst, rune(c), p); err != nil {
				return dst, err
			}
			i++
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			r = 0xFFFD
		}
		if dst, err = appendEscapedRune(dst, r, p); err != nil {
			return dst, err
		}
		i += n
	}
	return append(dst, '"'), nil
}

// appendRawString re-encodes a validated JSON string token (quotes included) in profile p, keeping lone surrogate
// escapes as the code units Python would hold.
func appendRawString(dst []byte, raw []byte, p Profile) ([]byte, error) {
	body := raw[1 : len(raw)-1]
	dst = append(dst, '"')
	var err error
	for i := 0; i < len(body); {
		c := body[i]
		var r rune
		switch {
		case c == '\\':
			e := body[i+1]
			i += 2
			switch e {
			case 'b':
				r = '\b'
			case 'f':
				r = '\f'
			case 'n':
				r = '\n'
			case 'r':
				r = '\r'
			case 't':
				r = '\t'
			case 'u':
				r = hex4(body[i:])
				i += 4
				if r >= 0xD800 && r <= 0xDBFF && i+6 <= len(body) && body[i] == '\\' && body[i+1] == 'u' {
					if r2 := hex4(body[i+2:]); r2 >= 0xDC00 && r2 <= 0xDFFF {
						r = 0x10000 + (r-0xD800)<<10 + (r2 - 0xDC00)
						i += 6
					}
				}
			default:
				r = rune(e)
			}
		case c < utf8.RuneSelf:
			r = rune(c)
			i++
		default:
			var n int
			r, n = decodeRuneWTF8(body[i:])
			i += n
		}
		if dst, err = appendEscapedRune(dst, r, p); err != nil {
			return dst, err
		}
	}
	return append(dst, '"'), nil
}

// pyFloatRepr returns Python's repr(float) for finite f.
func pyFloatRepr(f float64) string {
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	return pyFloatFmt(strconv.FormatFloat(f, 'e', -1, 64))
}

func pyFloatFmt(e string) string {
	neg := ""
	if e[0] == '-' {
		neg, e = "-", e[1:]
	}
	ei := strings.IndexByte(e, 'e')
	mant, expS := e[:ei], e[ei+1:]
	exp, _ := strconv.Atoi(expS)
	digits := mant
	if len(mant) > 1 { // d.ddd
		digits = mant[:1] + mant[2:]
	}
	decpt := exp + 1
	if decpt > -4 && decpt <= 16 {
		switch {
		case decpt <= 0:
			return neg + "0." + zeros(-decpt) + digits
		case decpt >= len(digits):
			return neg + digits + zeros(decpt-len(digits)) + ".0"
		default:
			return neg + digits[:decpt] + "." + digits[decpt:]
		}
	}
	m := digits[:1]
	if len(digits) > 1 {
		m += "." + digits[1:]
	}
	x := decpt - 1
	sign := "+"
	if x < 0 {
		sign, x = "-", -x
	}
	xs := strconv.Itoa(x)
	if len(xs) < 2 {
		xs = "0" + xs
	}
	return neg + m + "e" + sign + xs
}

func zeros(n int) string {
	if n <= 0 {
		return ""
	}
	return string(bytes.Repeat([]byte{'0'}, n))
}

func appendFloat(dst []byte, f float64, bits int, p Profile) ([]byte, error) {
	switch {
	case math.IsNaN(f):
		if !p.allowNaN() {
			return dst, ErrNaN
		}
		return append(dst, "NaN"...), nil
	case math.IsInf(f, 1):
		if !p.allowNaN() {
			return dst, ErrNaN
		}
		return append(dst, "Infinity"...), nil
	case math.IsInf(f, -1):
		if !p.allowNaN() {
			return dst, ErrNaN
		}
		return append(dst, "-Infinity"...), nil
	}
	if bits == 32 {
		if f == 0 {
			return append(dst, pyFloatRepr(f)...), nil
		}
		return append(dst, pyFloatFmt(strconv.FormatFloat(f, 'e', -1, 32))...), nil
	}
	return append(dst, pyFloatRepr(f)...), nil
}

// Marshal serialises v in profile p. Supported without reflection: nil, bool, string, all int/uint/float kinds,
// json.Number, json.RawMessage (re-encoded in p), *Obj, []any, []string, map[string]any (keys sorted: Go maps have
// no order, use *Obj when order matters). Anything else goes through encoding/json (HTML escaping off) and is then
// re-encoded in p.
func Marshal(v any, p Profile) ([]byte, error) {
	out, err := appendValue(nil, v, p)
	return out, surrogateLast(err, func() error { _, e := appendValue(nil, v, p|lenient); return e })
}

// surrogateLast lets any other encoding error (NaN) take precedence over ErrSurrogate, as in Python.
func surrogateLast(err error, retry func() error) error {
	if err == ErrSurrogate {
		if e2 := retry(); e2 != nil {
			return e2
		}
	}
	return err
}

func appendValue(dst []byte, v any, p Profile) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(dst, "null"...), nil
	case bool:
		if x {
			return append(dst, "true"...), nil
		}
		return append(dst, "false"...), nil
	case string:
		return appendString(dst, x, p)
	case int:
		return strconv.AppendInt(dst, int64(x), 10), nil
	case int8:
		return strconv.AppendInt(dst, int64(x), 10), nil
	case int16:
		return strconv.AppendInt(dst, int64(x), 10), nil
	case int32:
		return strconv.AppendInt(dst, int64(x), 10), nil
	case int64:
		return strconv.AppendInt(dst, x, 10), nil
	case uint:
		return strconv.AppendUint(dst, uint64(x), 10), nil
	case uint8:
		return strconv.AppendUint(dst, uint64(x), 10), nil
	case uint16:
		return strconv.AppendUint(dst, uint64(x), 10), nil
	case uint32:
		return strconv.AppendUint(dst, uint64(x), 10), nil
	case uint64:
		return strconv.AppendUint(dst, x, 10), nil
	case float64:
		return appendFloat(dst, x, 64, p)
	case float32:
		return appendFloat(dst, float64(x), 32, p)
	case json.Number:
		return appendRawValue(dst, []byte(x), p)
	case json.RawMessage:
		return appendRawValue(dst, x, p)
	case *Obj:
		if x == nil {
			return append(dst, "null"...), nil
		}
		if p.base() == compact {
			return append(dst, x.Bytes()...), nil
		}
		return x.appendEncoded(dst, p)
	case Obj:
		if p.base() == compact {
			return append(dst, x.Bytes()...), nil
		}
		return x.appendEncoded(dst, p)
	case []any:
		if x == nil {
			return append(dst, "null"...), nil
		}
		dst = append(dst, '[')
		var err error
		for i, e := range x {
			if i > 0 {
				dst = append(dst, p.itemSep()...)
			}
			if dst, err = appendValue(dst, e, p); err != nil {
				return dst, err
			}
		}
		return append(dst, ']'), nil
	case []string:
		if x == nil {
			return append(dst, "null"...), nil
		}
		dst = append(dst, '[')
		var err error
		for i, e := range x {
			if i > 0 {
				dst = append(dst, p.itemSep()...)
			}
			if dst, err = appendString(dst, e, p); err != nil {
				return dst, err
			}
		}
		return append(dst, ']'), nil
	case map[string]any:
		if x == nil {
			return append(dst, "null"...), nil
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		dst = append(dst, '{')
		var err error
		for i, k := range keys {
			if i > 0 {
				dst = append(dst, p.itemSep()...)
			}
			if dst, err = appendString(dst, k, p); err != nil {
				return dst, err
			}
			dst = append(dst, p.keySep()...)
			if dst, err = appendValue(dst, x[k], p); err != nil {
				return dst, err
			}
		}
		return append(dst, '}'), nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Ptr && rv.IsNil() {
		return append(dst, "null"...), nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return dst, fmt.Errorf("jsonedit: %w", err)
	}
	return appendRawValue(dst, bytes.TrimRight(buf.Bytes(), "\n"), p)
}

// appendRawValue validates raw JSON and re-encodes it in profile p (Python json.loads -> json.dumps round trip).
func appendRawValue(dst []byte, raw []byte, p Profile) ([]byte, error) {
	doc, err := prepare(raw)
	if err != nil {
		return dst, err
	}
	s := &scanner{doc: doc}
	_, start, end, err := s.scanDocument(nil)
	if err != nil {
		return dst, err
	}
	if p.base() == compact { // storage form: validated, trimmed, otherwise verbatim
		return append(dst, doc[start:end]...), nil
	}
	r := &reformatter{doc: doc, p: p}
	out, _ := r.value(dst, start)
	return out, r.err
}

// Reformat parses doc exactly as Python json.loads would and re-serialises it in profile p: nested duplicate keys
// collapse (last value, first position), integers lose "-0", floats take Python's repr, strings are re-escaped.
func Reformat(doc []byte, p Profile) ([]byte, error) {
	out, err := appendRawValue(nil, doc, p)
	return out, surrogateLast(err, func() error { _, e := appendRawValue(nil, doc, p|lenient); return e })
}

// reformatter walks an already validated document.
type reformatter struct {
	doc []byte
	p   Profile
	err error // first encoding error; the walk always continues so positions stay correct
}

func (r *reformatter) note(err error) {
	if err != nil && r.err == nil {
		r.err = err
	}
}

func (r *reformatter) ws(i int) int {
	for i < len(r.doc) {
		switch r.doc[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// strEnd returns the offset after the string token starting at i.
func (r *reformatter) strEnd(i int) int {
	i++
	for {
		switch r.doc[i] {
		case '"':
			return i + 1
		case '\\':
			if r.doc[i+1] == 'u' {
				i += 6
			} else {
				i += 2
			}
		default:
			i++
		}
	}
}

func (r *reformatter) numEnd(i int) (int, bool) {
	d := r.doc
	if d[i] == '-' {
		i++
	}
	if d[i] == '0' {
		i++
	} else {
		for i < len(d) && isDigit(d[i]) {
			i++
		}
	}
	float := false
	if i+1 < len(d) && d[i] == '.' && isDigit(d[i+1]) {
		i += 2
		for i < len(d) && isDigit(d[i]) {
			i++
		}
		float = true
	}
	if i < len(d) && (d[i] == 'e' || d[i] == 'E') {
		e := i + 1
		if e < len(d) && (d[e] == '+' || d[e] == '-') {
			e++
		}
		if e < len(d) && isDigit(d[e]) {
			for e < len(d) && isDigit(d[e]) {
				e++
			}
			i, float = e, true
		}
	}
	return i, float
}

func (r *reformatter) value(dst []byte, i int) ([]byte, int) {
	d := r.doc
	var err error
	switch c := d[i]; {
	case c == '"':
		e := r.strEnd(i)
		dst, err = appendRawString(dst, d[i:e], r.p)
		r.note(err)
		return dst, e
	case c == '{':
		return r.object(dst, i)
	case c == '[':
		dst = append(dst, '[')
		i = r.ws(i + 1)
		if d[i] == ']' {
			return append(dst, ']'), i + 1
		}
		for first := true; ; first = false {
			if !first {
				dst = append(dst, r.p.itemSep()...)
			}
			dst, i = r.value(dst, i)
			i = r.ws(i)
			if d[i] == ']' {
				return append(dst, ']'), i + 1
			}
			i = r.ws(i + 1)
		}
	case c == 'n':
		return append(dst, "null"...), i + 4
	case c == 't':
		return append(dst, "true"...), i + 4
	case c == 'f':
		return append(dst, "false"...), i + 5
	case c == 'N':
		dst, err = appendFloat(dst, math.NaN(), 64, r.p)
		r.note(err)
		return dst, i + 3
	case c == 'I':
		dst, err = appendFloat(dst, math.Inf(1), 64, r.p)
		r.note(err)
		return dst, i + 8
	case c == '-' && d[i+1] == 'I':
		dst, err = appendFloat(dst, math.Inf(-1), 64, r.p)
		r.note(err)
		return dst, i + 9
	}
	e, isFloat := r.numEnd(i)
	tok := d[i:e]
	if !isFloat {
		if len(tok) == 2 && tok[0] == '-' && tok[1] == '0' {
			return append(dst, '0'), e
		}
		return append(dst, tok...), e
	}
	f, _ := strconv.ParseFloat(string(tok), 64) // ErrRange yields +-Inf, as float() does in Python
	dst, err = appendFloat(dst, f, 64, r.p)
	r.note(err)
	return dst, e
}

type reMember struct {
	key string
	val []byte
	err error // encoding error of this value; dropped when a later duplicate key overwrites the member
}

func (r *reformatter) object(dst []byte, i int) ([]byte, int) {
	d := r.doc
	i = r.ws(i + 1)
	if d[i] == '}' {
		return append(dst, "{}"...), i + 1
	}
	var ms []reMember
	idx := map[string]int{}
	for {
		ke := r.strEnd(i)
		key := decodeString(d[i:ke], true)
		kenc, kerr := appendRawString(nil, d[i:ke], r.p)
		i = r.ws(ke) // ':'
		i = r.ws(i + 1)
		outer := r.err
		r.err = nil
		var val []byte
		val, i = r.value(nil, i)
		verr := r.err
		r.err = outer
		if verr == nil {
			verr = kerr
		}
		if j, ok := idx[key]; ok {
			ms[j].val, ms[j].err = val, verr
		} else {
			idx[key] = len(ms)
			ms = append(ms, reMember{key: string(kenc), val: val, err: verr})
		}
		i = r.ws(i)
		if d[i] == '}' {
			i++
			break
		}
		i = r.ws(i + 1)
	}
	dst = append(dst, '{')
	for n, m := range ms {
		r.note(m.err)
		if n > 0 {
			dst = append(dst, r.p.itemSep()...)
		}
		dst = append(dst, m.key...)
		dst = append(dst, r.p.keySep()...)
		dst = append(dst, m.val...)
	}
	return append(dst, '}'), i
}
