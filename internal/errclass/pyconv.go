// Parity: common/translations/shared.py:299-367; nvidia-python/src/main.py:1983-2007 | KEYPOOL-046, TRANSLATIONS-047, CONTRACT-012
package errclass

import (
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// pyIsSpace mirrors Python str.isspace for the characters str.strip removes.
func pyIsSpace(r rune) bool {
	if r >= 0x1c && r <= 0x1f {
		return true
	}
	return unicode.IsSpace(r)
}

// PyStrip mirrors Python str.strip() (no arguments).
func PyStrip(s string) string {
	return strings.TrimFunc(s, pyIsSpace)
}

// PyLStrip mirrors Python str.lstrip() (no arguments).
func PyLStrip(s string) string {
	return strings.TrimLeftFunc(s, pyIsSpace)
}

// pyIntString parses s the way Python int(str) does for ASCII digits: optional
// surrounding whitespace, optional sign, digits with single underscores between
// digits. Values beyond int64 saturate (the only consumers clamp to <= 300 s).
func pyIntString(s string) (int64, bool) {
	s = PyStrip(s)
	if s == "" {
		return 0, false
	}
	neg := false
	switch s[0] {
	case '+':
		s = s[1:]
	case '-':
		neg = true
		s = s[1:]
	}
	if s == "" {
		return 0, false
	}
	var v int64
	prevDigit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' {
			if !prevDigit || i == len(s)-1 {
				return 0, false
			}
			prevDigit = false
			continue
		}
		if c < '0' || c > '9' {
			return 0, false
		}
		prevDigit = true
		if v > (math.MaxInt64-int64(c-'0'))/10 {
			v = math.MaxInt64
			continue
		}
		v = v*10 + int64(c-'0')
	}
	if neg {
		return -v, true
	}
	return v, true
}

// PyInt exposes pyIntString for sibling packages (env integers use the same grammar).
func PyInt(s string) (int64, bool) { return pyIntString(s) }

// pyFloatString parses s the way Python float(str) does, except that inf/nan
// are rejected (callers treat them as unparseable). Underscore digit grouping is
// accepted as in Python.
func pyFloatString(s string) (float64, bool) {
	s = PyStrip(s)
	if s == "" {
		return 0, false
	}
	if strings.ContainsAny(s, "xXpP") {
		return 0, false
	}
	if strings.Contains(s, "_") {
		for i := 0; i < len(s); i++ {
			if s[i] != '_' {
				continue
			}
			if i == 0 || i == len(s)-1 || !isASCIIDigit(s[i-1]) || !isASCIIDigit(s[i+1]) {
				return 0, false
			}
		}
		s = strings.ReplaceAll(s, "_", "")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

// truncToInt64 mirrors int(float) with saturation.
func truncToInt64(f float64) int64 {
	if f >= 9.2e18 {
		return math.MaxInt64
	}
	if f <= -9.2e18 {
		return math.MinInt64
	}
	return int64(f)
}

var rfcMonths = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var rfcDays = map[string]bool{"mon": true, "tue": true, "wed": true, "thu": true, "fri": true, "sat": true, "sun": true}

// email.utils tz table (minutes encoded as +-hhmm like the stdlib).
var rfcZones = map[string]int{
	"UT": 0, "UTC": 0, "GMT": 0, "Z": 0,
	"AST": -400, "ADT": -300, "EST": -500, "EDT": -400,
	"CST": -600, "CDT": -500, "MST": -700, "MDT": -600,
	"PST": -800, "PDT": -700,
}

// parseRFC2822 mirrors email.utils.parsedate_to_datetime for the forms HTTP
// servers emit. aware reports whether a usable zone was present (Python returns
// a naive datetime for a missing, unknown or "-0000" zone).
func parseRFC2822(s string) (t time.Time, aware bool, ok bool) {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) > 0 {
		f0 := strings.ToLower(fields[0])
		if strings.HasSuffix(f0, ",") || rfcDays[f0] {
			fields = fields[1:]
		} else if i := strings.IndexByte(f0, ','); i > 0 && rfcDays[f0[:i]] {
			fields[0] = fields[0][i+1:]
		}
	}
	if len(fields) < 4 {
		return time.Time{}, false, false
	}
	day, err := strconv.Atoi(fields[0])
	if err != nil || day < 1 || day > 31 {
		return time.Time{}, false, false
	}
	mon, found := rfcMonths[strings.ToLower(strings.TrimSuffix(fields[1], ","))]
	if !found {
		return time.Time{}, false, false
	}
	year, err := strconv.Atoi(fields[2])
	if err != nil || year < 0 {
		return time.Time{}, false, false
	}
	if len(fields[2]) <= 2 {
		if year > 68 {
			year += 1900
		} else {
			year += 2000
		}
	}
	tm := strings.Split(fields[3], ":")
	if len(tm) < 2 || len(tm) > 3 {
		return time.Time{}, false, false
	}
	hh, e1 := strconv.Atoi(tm[0])
	mm, e2 := strconv.Atoi(tm[1])
	ss := 0
	var e3 error
	if len(tm) == 3 {
		ss, e3 = strconv.Atoi(tm[2])
	}
	if e1 != nil || e2 != nil || e3 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 || ss < 0 || ss > 59 {
		return time.Time{}, false, false
	}
	offMin := 0
	if len(fields) >= 5 {
		z := fields[4]
		if v, found := rfcZones[strings.ToUpper(z)]; found {
			aware = true
			offMin = (v/100)*60 + v%100
		} else if len(z) == 5 && (z[0] == '+' || z[0] == '-') {
			hhmm, err := strconv.Atoi(z[1:])
			if err == nil {
				if z == "-0000" {
					aware = false
				} else {
					aware = true
					offMin = (hhmm/100)*60 + hhmm%100
					if z[0] == '-' {
						offMin = -offMin
					}
				}
			}
		}
	}
	t = time.Date(year, time.Month(mon), day, hh, mm, ss, 0, time.UTC).Add(-time.Duration(offMin) * time.Minute)
	return t, aware, true
}
