// Parity: common/body_guard.py:111-125,172-189; nvidia-python/src/main.py:3349-3354 | TRANSLATIONS-053
package jsonedit

import (
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"
)

// ErrNotObject is returned by Parse when the document is valid JSON whose top level is not an object.
// The concrete error is a *NotObjectError (errors.Is(err, ErrNotObject) holds) carrying the Python type
// name the original wrappers print in their 400 body ("list", "str", "int", "float", "bool", "null").
var ErrNotObject = errors.New("jsonedit: top-level JSON value is not an object")

// NotObjectError is the concrete error behind ErrNotObject.
type NotObjectError struct {
	// PyType is "null" for JSON null, else the Python type name of json.loads(doc).
	PyType string
}

func (e *NotObjectError) Error() string {
	return "request body must be a JSON object, got " + e.PyType
}

// Is makes errors.Is(err, ErrNotObject) true.
func (e *NotObjectError) Is(target error) bool { return target == ErrNotObject }

// SyntaxError reproduces the text of Python's json.JSONDecodeError / the ValueErrors json.loads raises
// for bytes input, so that "Invalid JSON: <exc>" 400 bodies can be built byte-identically.
type SyntaxError struct {
	Msg  string // Python message without position suffix
	Pos  int    // character (code point) index into the decoded document, as Python reports it
	Line int
	Col  int
	// Bare is set for errors that Python raises as plain ValueError/UnicodeDecodeError: Error() is Msg only.
	Bare bool
}

func (e *SyntaxError) Error() string {
	if e.Bare {
		return e.Msg
	}
	return e.Msg + ": line " + strconv.Itoa(e.Line) + " column " + strconv.Itoa(e.Col) + " (char " + strconv.Itoa(e.Pos) + ")"
}

// ErrDepth is returned for documents nested deeper than MaxDepth (Python raises RecursionError there,
// which the original wrappers do not catch as a JSON error).
var ErrDepth = errors.New("jsonedit: maximum recursion depth exceeded while decoding a JSON document")

// MaxDepth bounds container nesting for Parse / Reformat / PyType.
const MaxDepth = 1000

// maxIntDigits is CPython's default sys.get_int_max_str_digits() limit applied by json.loads to integer literals.
const maxIntDigits = 4300

// newSyntaxError converts a byte offset into Python's character-based position triple.
// doc is the document with any UTF-8 BOM already removed.
func newSyntaxError(doc []byte, msg string, bytePos int) *SyntaxError {
	if bytePos > len(doc) {
		bytePos = len(doc)
	}
	line := 1
	lastNL := -1 // char index of the last '\n' before pos
	ci := 0
	for i := 0; i < bytePos; {
		r, n := decodeRuneWTF8(doc[i:])
		if r == '\n' {
			line++
			lastNL = ci
		}
		i += n
		ci++
	}
	chars := ci
	col := chars + 1
	if lastNL >= 0 {
		col = chars - lastNL
	}
	return &SyntaxError{Msg: msg, Pos: chars, Line: line, Col: col}
}

func intLimitError(digits int) *SyntaxError {
	return &SyntaxError{
		Msg: fmt.Sprintf("Exceeds the limit (%d digits) for integer string conversion: value has %d digits; use sys.set_int_max_str_digits() to increase the limit",
			maxIntDigits, digits),
		Bare: true,
	}
}

// utf8Error reproduces the UnicodeDecodeError text of bytes.decode('utf-8') for the first invalid sequence.
// It returns nil when b is valid UTF-8.
func utf8Error(b []byte) *SyntaxError {
	i := 0
	for i < len(b) {
		c := b[i]
		if c < 0x80 {
			i++
			continue
		}
		n := 0
		lo, hi := byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			n = 2
		case c == 0xE0:
			n, lo = 3, 0xA0
		case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
			n = 3
		case c == 0xED: // json.loads decodes with errors='surrogatepass': encoded surrogates are accepted
			n = 3
		case c == 0xF0:
			n, lo = 4, 0x90
		case c >= 0xF1 && c <= 0xF3:
			n = 4
		case c == 0xF4:
			n, hi = 4, 0x8F
		default:
			return utf8Msg(i, i, c, "invalid start byte")
		}
		k := 1
		for ; k < n; k++ {
			if i+k >= len(b) {
				return utf8Msg(i, len(b)-1, c, "unexpected end of data")
			}
			d := b[i+k]
			l, h := byte(0x80), byte(0xBF)
			if k == 1 {
				l, h = lo, hi
			}
			if d < l || d > h {
				return utf8Msg(i, i+k-1, c, "invalid continuation byte")
			}
		}
		i += n
	}
	return nil
}

func utf8Msg(start, end int, lead byte, reason string) *SyntaxError {
	if start == end {
		return &SyntaxError{Bare: true, Msg: fmt.Sprintf("'utf-8' codec can't decode byte 0x%02x in position %d: %s", lead, start, reason)}
	}
	return &SyntaxError{Bare: true, Msg: fmt.Sprintf("'utf-8' codec can't decode bytes in position %d-%d: %s", start, end, reason)}
}

// decodeRuneWTF8 decodes one code point, accepting the 3-byte encodings of lone surrogates (what Python's
// 'surrogatepass' decoding of json.loads(bytes) produces). Other invalid bytes decode as (RuneError, 1).
func decodeRuneWTF8(b []byte) (rune, int) {
	if len(b) >= 3 && b[0] == 0xED && b[1] >= 0xA0 && b[1] <= 0xBF && b[2] >= 0x80 && b[2] <= 0xBF {
		return rune(b[0]&0x0F)<<12 | rune(b[1]&0x3F)<<6 | rune(b[2]&0x3F), 3
	}
	return utf8.DecodeRune(b)
}
