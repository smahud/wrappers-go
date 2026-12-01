// Parity: Python int()/float() as used by every `int(os.environ.get(NAME, default))` of the wrappers | CONTRACT-038
package envfile

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// NumError is the ValueError text of a failed int()/float() conversion.
type NumError struct {
	Name string
	Msg  string
}

func (e *NumError) Error() string {
	if e.Name == "" {
		return e.Msg
	}
	return e.Name + ": " + e.Msg
}

// PyRepr is Python repr() of a str (quote choice and escapes), used in the exact ValueError and
// startup messages (for example COMPATIBILITY_LAYER "got '9'").
func PyRepr(s string) string {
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
			fmt.Fprintf(&b, `\x%02x`, r)
		case r > 0x7f && !strconv.IsPrint(r):
			if r > 0xffff {
				fmt.Fprintf(&b, `\U%08x`, r)
			} else if r > 0xff {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				fmt.Fprintf(&b, `\x%02x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// asciiDigits maps every Unicode decimal digit (category Nd) to its ASCII digit, as Python int() and
// float() accept them ("٣" is 3). Nd runs are contiguous, ten per script, starting at the zero digit.
func asciiDigits(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r > 0x7f && unicode.IsDigit(r) {
			start := r
			for unicode.IsDigit(start - 1) {
				start--
			}
			r = '0' + (r-start)%10
		}
		b.WriteRune(r)
	}
	return b.String()
}

var pyIntRE = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*$`)

// PyInt is int(s): surrounding whitespace is ignored, an optional sign, ASCII digits with single
// underscores between digits. An empty or malformed string is the ValueError
// "invalid literal for int() with base 10: '<s>'". Values outside int64 are rejected.
func PyInt(s string) (int64, error) {
	t := asciiDigits(pyStrip(s))
	if !pyIntRE.MatchString(t) {
		return 0, &NumError{Msg: "invalid literal for int() with base 10: " + PyRepr(s)}
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(t, "_", ""), 10, 64)
	if err != nil {
		return 0, &NumError{Msg: "integer out of range: " + PyRepr(s)}
	}
	return n, nil
}

var pyFloatRE = regexp.MustCompile(`^[+-]?(([0-9]+(_[0-9]+)*)(\.([0-9]+(_[0-9]+)*)?)?|\.[0-9]+(_[0-9]+)*)([eE][+-]?[0-9]+(_[0-9]+)*)?$`)

// PyFloat is float(s): decimal/exponent literals with optional underscores, "inf"/"infinity"/"nan"
// (any case, optional sign), surrounding whitespace ignored. Malformed input is the ValueError
// "could not convert string to float: '<s>'".
func PyFloat(s string) (float64, error) {
	t := asciiDigits(pyStrip(s))
	bad := &NumError{Msg: "could not convert string to float: " + PyRepr(s)}
	switch strings.ToLower(strings.TrimLeft(t, "+-")) {
	case "inf", "infinity":
		if len(t)-len(strings.TrimLeft(t, "+-")) <= 1 {
			if strings.HasPrefix(t, "-") {
				return math.Inf(-1), nil
			}
			return math.Inf(1), nil
		}
		return 0, bad
	case "nan":
		if len(t)-len(strings.TrimLeft(t, "+-")) <= 1 {
			return math.NaN(), nil
		}
		return 0, bad
	}
	if !pyFloatRE.MatchString(t) {
		return 0, bad
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(t, "_", ""), 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0, bad
	}
	return f, nil
}

// Truthy is the shared truthy set (1, true, yes, on) after strip and lower-case.
func Truthy(v string) bool {
	switch strings.ToLower(pyStrip(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Int is int(os.environ.get(name, def)): an absent variable uses def; a variable that is set (even to
// the empty string) is converted and a bad value is an error (the original raises ValueError at import,
// which fails startup).
func (v *View) Int(name string, def int64) (int64, error) {
	s, ok := v.Lookup(name)
	if !ok {
		return def, nil
	}
	n, err := PyInt(s)
	if err != nil {
		return 0, &NumError{Name: name, Msg: err.Error()}
	}
	return n, nil
}

// Float is float(os.environ.get(name, def)).
func (v *View) Float(name string, def float64) (float64, error) {
	s, ok := v.Lookup(name)
	if !ok {
		return def, nil
	}
	f, err := PyFloat(s)
	if err != nil {
		return 0, &NumError{Name: name, Msg: err.Error()}
	}
	return f, nil
}
