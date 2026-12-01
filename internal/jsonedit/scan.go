// Parity: common/body_guard.py:111-125 (json.loads grammar); CPython Lib/json + Modules/_json.c scanner | TRANSLATIONS-053
package jsonedit

import (
	"bytes"
	"unicode/utf8"
)

// Value kinds reported by the scanner (Python type of json.loads(value)).
const (
	kObject = 'o'
	kArray  = 'a'
	kString = 's'
	kBool   = 'b'
	kNull   = 'z'
	kInt    = 'i'
	kFloat  = 'f'
)

// collector gathers the members of the top-level object during the single validating pass.
type collector struct {
	members []Member
	idx     map[string]int
}

func (c *collector) add(rawKey []byte, key string, raw []byte) {
	if c.idx == nil {
		c.idx = make(map[string]int, 8)
	}
	if i, ok := c.idx[key]; ok { // Python dict: last value wins, first position (and first key object) stays
		c.members[i].Raw = raw
		return
	}
	c.idx[key] = len(c.members)
	c.members = append(c.members, Member{Key: key, Raw: raw, rawKey: rawKey})
}

// scanner validates a document with exactly the grammar and error texts of CPython's json.loads (3.11).
type scanner struct {
	doc   []byte // UTF-8, BOM already removed, known to be valid UTF-8
	depth int
}

func (s *scanner) fail(msg string, pos int) error { return newSyntaxError(s.doc, msg, pos) }

func (s *scanner) ws(i int) int {
	for i < len(s.doc) {
		switch s.doc[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (s *scanner) hasLit(i int, lit string) bool {
	return len(s.doc)-i >= len(lit) && string(s.doc[i:i+len(lit)]) == lit
}

// value scans one JSON value starting exactly at i (no leading whitespace) and returns its end offset.
func (s *scanner) value(i int) (int, byte, error) {
	if i >= len(s.doc) {
		return 0, 0, s.fail("Expecting value", i)
	}
	switch c := s.doc[i]; c {
	case '"':
		end, err := s.str(i)
		return end, kString, err
	case '{':
		end, err := s.object(i, nil)
		return end, kObject, err
	case '[':
		end, err := s.array(i)
		return end, kArray, err
	case 'n':
		if s.hasLit(i, "null") {
			return i + 4, kNull, nil
		}
	case 't':
		if s.hasLit(i, "true") {
			return i + 4, kBool, nil
		}
	case 'f':
		if s.hasLit(i, "false") {
			return i + 5, kBool, nil
		}
	case 'N':
		if s.hasLit(i, "NaN") {
			return i + 3, kFloat, nil
		}
	case 'I':
		if s.hasLit(i, "Infinity") {
			return i + 8, kFloat, nil
		}
	case '-':
		if s.hasLit(i, "-Infinity") {
			return i + 9, kFloat, nil
		}
	}
	return s.number(i)
}

func (s *scanner) number(start int) (int, byte, error) {
	d := s.doc
	i := start
	if i < len(d) && d[i] == '-' {
		i++
	}
	if i >= len(d) || !isDigit(d[i]) {
		return 0, 0, s.fail("Expecting value", start)
	}
	intStart := i
	if d[i] == '0' {
		i++
	} else {
		for i < len(d) && isDigit(d[i]) {
			i++
		}
	}
	intDigits := i - intStart
	kind := byte(kInt)
	if i+1 < len(d) && d[i] == '.' && isDigit(d[i+1]) {
		i += 2
		for i < len(d) && isDigit(d[i]) {
			i++
		}
		kind = kFloat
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
			i = e
			kind = kFloat
		}
	}
	if kind == kInt && intDigits > maxIntDigits {
		return 0, 0, intLimitError(intDigits)
	}
	return i, kind, nil
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// atLeastRunes reports whether b holds at least n code points.
func atLeastRunes(b []byte, n int) bool {
	for n > 0 {
		if len(b) == 0 {
			return false
		}
		_, sz := decodeRuneWTF8(b)
		b = b[sz:]
		n--
	}
	return true
}

// str scans a JSON string whose opening quote is at begin and returns the offset after the closing quote.
func (s *scanner) str(begin int) (int, error) {
	d := s.doc
	i := begin + 1
	for {
		for i < len(d) && d[i] != '"' && d[i] != '\\' && d[i] >= 0x20 {
			i++
		}
		if i >= len(d) {
			return 0, s.fail("Unterminated string starting at", begin)
		}
		switch c := d[i]; {
		case c == '"':
			return i + 1, nil
		case c < 0x20:
			return 0, s.fail("Invalid control character at", i)
		}
		// backslash
		i++
		if i >= len(d) {
			return 0, s.fail("Unterminated string starting at", begin)
		}
		switch d[i] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			i++
		case 'u':
			u := i
			i++
			// CPython: "end >= len" is checked in characters, so a string that ends right after the four hex digits
			// reports an \uXXXX error (not "Unterminated").
			if !atLeastRunes(d[i:], 5) {
				return 0, s.fail("Invalid \\uXXXX escape", u)
			}
			for k := 0; k < 4; k++ {
				if !isHex(d[i+k]) {
					return 0, s.fail("Invalid \\uXXXX escape", u)
				}
			}
			i += 4
		default:
			return 0, s.fail("Invalid \\escape", i-1)
		}
	}
}

func (s *scanner) enter() error {
	s.depth++
	if s.depth > MaxDepth {
		return ErrDepth
	}
	return nil
}

func (s *scanner) array(i int) (int, error) {
	if err := s.enter(); err != nil {
		return 0, err
	}
	defer func() { s.depth-- }()
	i = s.ws(i + 1)
	if i < len(s.doc) && s.doc[i] == ']' {
		return i + 1, nil
	}
	for {
		end, _, err := s.value(i)
		if err != nil {
			return 0, err
		}
		i = s.ws(end)
		if i < len(s.doc) && s.doc[i] == ']' {
			return i + 1, nil
		}
		if i >= len(s.doc) || s.doc[i] != ',' {
			return 0, s.fail("Expecting ',' delimiter", i)
		}
		i = s.ws(i + 1)
	}
}

// object scans an object starting at the '{' at i. When col is non-nil the members are collected.
func (s *scanner) object(i int, col *collector) (int, error) {
	if err := s.enter(); err != nil {
		return 0, err
	}
	defer func() { s.depth-- }()
	i = s.ws(i + 1)
	if i < len(s.doc) && s.doc[i] == '}' {
		return i + 1, nil
	}
	for {
		if i >= len(s.doc) || s.doc[i] != '"' {
			return 0, s.fail("Expecting property name enclosed in double quotes", i)
		}
		kEnd, err := s.str(i)
		if err != nil {
			return 0, err
		}
		kStart := i
		i = s.ws(kEnd)
		if i >= len(s.doc) || s.doc[i] != ':' {
			return 0, s.fail("Expecting ':' delimiter", i)
		}
		i = s.ws(i + 1)
		vStart := i
		vEnd, _, err := s.value(i)
		if err != nil {
			return 0, err
		}
		if col != nil {
			rk := s.doc[kStart:kEnd:kEnd]
			col.add(rk, decodeString(rk, true), s.doc[vStart:vEnd:vEnd])
		}
		i = s.ws(vEnd)
		if i < len(s.doc) && s.doc[i] == '}' {
			return i + 1, nil
		}
		if i >= len(s.doc) || s.doc[i] != ',' {
			return 0, s.fail("Expecting ',' delimiter", i)
		}
		i = s.ws(i + 1)
	}
}

// prepare strips a UTF-8 BOM (json.loads(bytes) decodes it away) and checks UTF-8 validity the way
// bytes.decode('utf-8') does. The returned slice aliases b.
func prepare(b []byte) ([]byte, error) {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(b) {
		if err := utf8Error(b); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// scanDocument validates a whole document (value, trailing whitespace, no extra data) and returns the kind.
func (s *scanner) scanDocument(col *collector) (kind byte, start, end int, err error) {
	i := s.ws(0)
	var e int
	if i < len(s.doc) && s.doc[i] == '{' && col != nil {
		e, err = s.object(i, col)
		kind = kObject
	} else {
		e, kind, err = s.value(i)
	}
	if err != nil {
		return 0, 0, 0, err
	}
	if j := s.ws(e); j != len(s.doc) {
		return 0, 0, 0, s.fail("Extra data", j)
	}
	return kind, i, e, nil
}

// decodeString decodes a JSON string token (quotes included, already validated). Lone surrogate escapes are encoded
// as 3-byte WTF-8 sequences when wtf is true (so distinct keys stay distinct), else as U+FFFD.
func decodeString(raw []byte, wtf bool) string {
	body := raw[1 : len(raw)-1]
	if bytes.IndexByte(body, '\\') < 0 {
		return string(body)
	}
	out := make([]byte, 0, len(body))
	for i := 0; i < len(body); {
		c := body[i]
		if c != '\\' {
			out = append(out, c)
			i++
			continue
		}
		e := body[i+1]
		i += 2
		switch e {
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r := hex4(body[i:])
			i += 4
			if r >= 0xD800 && r <= 0xDBFF && i+6 <= len(body) && body[i] == '\\' && body[i+1] == 'u' {
				if r2 := hex4(body[i+2:]); r2 >= 0xDC00 && r2 <= 0xDFFF {
					r = 0x10000 + (r-0xD800)<<10 + (r2 - 0xDC00)
					i += 6
				}
			}
			switch {
			case r >= 0xD800 && r <= 0xDFFF:
				if wtf {
					out = append(out, 0xE0|byte(r>>12), 0x80|byte(r>>6)&0x3F, 0x80|byte(r)&0x3F)
				} else {
					out = append(out, "�"...)
				}
			default:
				out = utf8.AppendRune(out, rune(r))
			}
		default: // '"', '\\', '/'
			out = append(out, e)
		}
	}
	return string(out)
}

func hex4(b []byte) rune {
	var r rune
	for k := 0; k < 4; k++ {
		c := b[k]
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		default:
			r = r<<4 | rune(c-'A'+10)
		}
	}
	return r
}
