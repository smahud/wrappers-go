// Parity: openrouter/src/main.py:3557-3629 (Python truthiness of request values), aiohttp/yarl URL building used by _mgmt_request | OPENROUTER-043, OPENROUTER-044, OPENROUTER-045
package mgmt

import (
	"strconv"
	"strings"
)

// pyTruthy is Python bool() of the decoded JSON value spelled by raw (a compact or member-trimmed JSON
// value): null, false, 0, 0.0, "", [] and {} are falsy, everything else (NaN included) is truthy.
func pyTruthy(raw []byte) bool {
	raw = trimJSONSpace(raw)
	if len(raw) == 0 {
		return false
	}
	switch raw[0] {
	case 'n', 'f':
		return false
	case 't':
		return true
	case '"':
		return len(raw) > 2
	case '[', '{':
		return len(trimJSONSpace(raw[1:len(raw)-1])) > 0
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		// Out-of-range spellings (huge integers) are non-zero numbers.
		return true
	}
	return f != 0
}

func trimJSONSpace(b []byte) []byte {
	i, j := 0, len(b)
	for i < j && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	for j > i && (b[j-1] == ' ' || b[j-1] == '\t' || b[j-1] == '\n' || b[j-1] == '\r') {
		j--
	}
	return b[i:j]
}

const hexUpper = "0123456789ABCDEF"

func isUnreserved(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~'
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// quoter is the yarl _Quoter used when aiohttp turns a URL string into a request URL: characters outside
// unreserved+safe are percent-encoded (UTF-8, upper-case hex); a valid %XX sequence is decoded when it spells an
// allowed character and kept encoded otherwise (protected characters always stay encoded); a lone "%" becomes %25.
// With qs, a space becomes "+" and a raw "+", "&", "=", ";" are kept as written (an escaped one stays escaped).
type quoter struct {
	safe      string
	protected string
	qs        bool
}

var (
	// yarl _PATH_QUOTER: safe="@:", protected="/+", sub-delimiters allowed.
	pathQuoter = quoter{safe: "@:" + "!$&'()*+,;=", protected: "/+"}
	// yarl _QUERY_QUOTER for the query part of a URL string: safe="?/:@", qs.
	queryQuoter = quoter{safe: "?/:@" + "!$'()*,", qs: true}
)

func (q quoter) allowed(c byte) bool {
	return isUnreserved(c) || strings.IndexByte(q.safe, c) >= 0 || strings.IndexByte(q.protected, c) >= 0
}

func (q quoter) quote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '%':
			if i+2 < len(s) {
				h, ok1 := unhex(s[i+1])
				l, ok2 := unhex(s[i+2])
				if ok1 && ok2 {
					dec := h<<4 | l
					switch {
					case strings.IndexByte(q.protected, dec) >= 0:
						b.WriteByte('%')
						b.WriteByte(hexUpper[h])
						b.WriteByte(hexUpper[l])
					case dec < 0x80 && (isUnreserved(dec) || (strings.IndexByte(q.safe, dec) >= 0 && !(q.qs && (dec == '+' || dec == '&' || dec == '=' || dec == ';')))):
						b.WriteByte(dec)
					default:
						b.WriteByte('%')
						b.WriteByte(hexUpper[h])
						b.WriteByte(hexUpper[l])
					}
					i += 2
					continue
				}
			}
			b.WriteString("%25")
		case q.qs && c == ' ':
			b.WriteByte('+')
		case q.qs && (c == '+' || c == '&' || c == '=' || c == ';'):
			// A raw query delimiter in a URL string is kept (yarl does not requote it); only an existing
			// escape of one of them stays escaped (handled above).
			b.WriteByte(c)
		case q.allowed(c):
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexUpper[c>>4])
			b.WriteByte(hexUpper[c&15])
		}
	}
	return b.String()
}

// formQuote encodes one query parameter value the way yarl does for params={"k": v} (qs mode, no requoting of
// existing escapes: a "%" is always encoded).
func formQuote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case isUnreserved(c) || strings.IndexByte("!$'()*,?/:@", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexUpper[c>>4])
			b.WriteByte(hexUpper[c&15])
		}
	}
	return b.String()
}

// normalizePath is yarl's dot-segment removal for absolute URLs ("." dropped, ".." pops one segment, a trailing
// "." or ".." leaves a trailing slash).
func normalizePath(path string) string {
	if !strings.Contains(path, ".") {
		return path
	}
	segs := strings.Split(path, "/")
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		switch s {
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		case ".":
		default:
			out = append(out, s)
		}
	}
	if last := segs[len(segs)-1]; last == "." || last == ".." {
		out = append(out, "")
	}
	res := strings.Join(out, "/")
	if !strings.HasPrefix(res, "/") {
		res = "/" + res
	}
	return res
}
