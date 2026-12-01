// Parity: python-dotenv 1.x dotenv/parser.py + variables.py + main.py load_dotenv(override=False, interpolate=True) as called by nvidia-python/src/main.py:1158-1163 and openrouter/src/main.py:251-259 | HOT-003
package envfile

import (
	"regexp"
	"strings"
)

// The nvidia and openrouter wrappers load their boot .env with python-dotenv load_dotenv(), whose
// grammar differs from the shared hot-reload grammar (HOT-005): quoted values may carry a trailing
// comment, double-quoted values decode backslash escapes and may span lines, every value is
// interpolated (${NAME} / ${NAME:-default}), a quote followed by other text invalidates the whole line,
// and "export" must be followed by horizontal whitespace. This file transcribes the python-dotenv
// parser step by step (the regular expressions of dotenv/parser.py become explicit scanners because
// Go's RE2 has no backtracking and Python's \s is str.isspace).

// dotenvBinding is one parsed statement: key (non-empty) and value; hasValue is false for a bare name
// ("FOO" without "=", python-dotenv value None).
type dotenvBinding struct {
	key      string
	value    string
	hasValue bool
}

// universalNewlines is what open(path, encoding="utf-8") does in text mode: \r\n and \r become \n.
func universalNewlines(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

type dotenvReader struct {
	r   []rune
	pos int
}

func (d *dotenvReader) hasNext() bool { return d.pos < len(d.r) }

// peek returns the next character and false at the end of the string (python peek(1) == "").
func (d *dotenvReader) peek() (rune, bool) {
	if d.pos >= len(d.r) {
		return 0, false
	}
	return d.r[d.pos], true
}

func isHSpace(c rune) bool { return isPySpace(c) && c != '\n' && c != '\r' }

// skipSpace is the regex \s* (all=true, multiline whitespace) or [^\S\r\n]* (all=false).
func (d *dotenvReader) skipSpace(all bool) {
	for d.pos < len(d.r) {
		c := d.r[d.pos]
		if all && isPySpace(c) || !all && isHSpace(c) {
			d.pos++
			continue
		}
		return
	}
}

// restOfLine is _rest_of_line: [^\r\n]*(?:\r|\n|\r\n)?
func (d *dotenvReader) restOfLine() {
	for d.pos < len(d.r) && d.r[d.pos] != '\n' && d.r[d.pos] != '\r' {
		d.pos++
	}
	if d.pos < len(d.r) {
		if d.r[d.pos] == '\r' && d.pos+1 < len(d.r) && d.r[d.pos+1] == '\n' {
			d.pos++
		}
		d.pos++
	}
}

// parseKey returns (key, isComment, ok). A "#" yields no key; failure of the key regex is !ok.
func (d *dotenvReader) parseKey() (string, bool, bool) {
	c, has := d.peek()
	switch {
	case has && c == '#':
		return "", true, true
	case has && c == '\'':
		// '([^']+)' : at least one non-quote character, then the closing quote.
		start := d.pos + 1
		i := start
		for i < len(d.r) && d.r[i] != '\'' {
			i++
		}
		if i == start || i >= len(d.r) {
			return "", false, false
		}
		d.pos = i + 1
		return string(d.r[start:i]), false, true
	default:
		// ([^=\#\s]+)
		start := d.pos
		i := start
		for i < len(d.r) && d.r[i] != '=' && d.r[i] != '#' && !isPySpace(d.r[i]) {
			i++
		}
		if i == start {
			return "", false, false
		}
		d.pos = i
		return string(d.r[start:i]), false, true
	}
}

// quoted matches '((?:\\'|[^'])*)' (or the double-quote twin) with Python's backtracking order: the
// greedy path prefers the two-character escape \q; when it reaches the end of the text without a
// closing quote the regex backtracks to the last escape pair and reads its backslash as an ordinary
// character, so the escaped quote becomes the closing quote.
func (d *dotenvReader) quoted(q rune) (string, bool) {
	start := d.pos + 1
	i := start
	lastEsc := -1
	for i < len(d.r) {
		c := d.r[i]
		if c == '\\' && i+1 < len(d.r) && d.r[i+1] == q {
			lastEsc = i
			i += 2
			continue
		}
		if c == q {
			d.pos = i + 1
			return string(d.r[start:i]), true
		}
		i++
	}
	if lastEsc < 0 {
		return "", false
	}
	d.pos = lastEsc + 2
	return string(d.r[start : lastEsc+1]), true
}

// decodeEscapes is decode_escapes(regex, value): unicode-escape decoding of the matched two-character
// sequences only (single quotes: \\ and \'; double quotes: \\ \' \" \a \b \f \n \r \t \v).
func decodeEscapes(s string, double bool) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	rs := []rune(s)
	var b strings.Builder
	for i := 0; i < len(rs); i++ {
		if rs[i] == '\\' && i+1 < len(rs) {
			n := rs[i+1]
			var out rune
			ok := true
			switch n {
			case '\\', '\'':
				out = n
			case '"':
				out, ok = '"', double
			case 'a':
				out, ok = 7, double
			case 'b':
				out, ok = 8, double
			case 'f':
				out, ok = 12, double
			case 'n':
				out, ok = 10, double
			case 'r':
				out, ok = 13, double
			case 't':
				out, ok = 9, double
			case 'v':
				out, ok = 11, double
			default:
				ok = false
			}
			if ok {
				b.WriteRune(out)
				i++
				continue
			}
		}
		b.WriteRune(rs[i])
	}
	return b.String()
}

// parseUnquotedValue is ([^\r\n]*) followed by re.sub(r"\s+#.*", "", part).rstrip(): everything from
// the whitespace run that precedes the first '#' that has whitespace before it is dropped.
func (d *dotenvReader) parseUnquotedValue() string {
	start := d.pos
	for d.pos < len(d.r) && d.r[d.pos] != '\n' && d.r[d.pos] != '\r' {
		d.pos++
	}
	part := d.r[start:d.pos]
	for j := 1; j < len(part); j++ {
		if part[j] == '#' && isPySpace(part[j-1]) {
			k := j - 1
			for k > 0 && isPySpace(part[k-1]) {
				k--
			}
			part = part[:k]
			break
		}
	}
	return pyRStrip(string(part))
}

func (d *dotenvReader) parseValue() (string, bool) {
	c, has := d.peek()
	switch {
	case has && c == '\'':
		v, ok := d.quoted('\'')
		return decodeEscapes(v, false), ok
	case has && c == '"':
		v, ok := d.quoted('"')
		return decodeEscapes(v, true), ok
	case !has || c == '\n' || c == '\r':
		return "", true
	default:
		return d.parseUnquotedValue(), true
	}
}

// parseBinding is parser.parse_binding; ok is false for a line python-dotenv reports as unparseable
// (it is skipped through the end of that line). key=="" with ok means a comment or a blank tail.
func (d *dotenvReader) parseBinding() (dotenvBinding, bool) {
	d.skipSpace(true)
	if !d.hasNext() {
		return dotenvBinding{}, true
	}
	fail := func() (dotenvBinding, bool) {
		d.restOfLine()
		return dotenvBinding{}, false
	}
	// (?:export[^\S\r\n]+)?
	if d.pos+6 < len(d.r) && string(d.r[d.pos:d.pos+6]) == "export" && isHSpace(d.r[d.pos+6]) {
		d.pos += 6
		d.skipSpace(false)
	}
	key, comment, ok := d.parseKey()
	if !ok {
		return fail()
	}
	d.skipSpace(false)
	b := dotenvBinding{key: key}
	if c, has := d.peek(); has && c == '=' {
		d.pos++
		d.skipSpace(false)
		v, ok := d.parseValue()
		if !ok {
			return fail()
		}
		b.value, b.hasValue = v, true
	}
	// (?:[^\S\r\n]*#[^\r\n]*)?
	save := d.pos
	d.skipSpace(false)
	if c, has := d.peek(); has && c == '#' {
		for d.pos < len(d.r) && d.r[d.pos] != '\n' && d.r[d.pos] != '\r' {
			d.pos++
		}
	} else {
		d.pos = save
	}
	// [^\S\r\n]*(?:\r\n|\n|\r|$)
	d.skipSpace(false)
	if c, has := d.peek(); !has {
		// end of text
	} else if c == '\n' {
		d.pos++
	} else {
		return fail()
	}
	if comment {
		b.key = ""
	}
	return b, true
}

// parseDotenv returns the bindings with a key, in file order.
func parseDotenv(text string) []dotenvBinding {
	d := &dotenvReader{r: []rune(universalNewlines(text))}
	var out []dotenvBinding
	for d.hasNext() {
		b, ok := d.parseBinding()
		if ok && b.key != "" {
			out = append(out, b)
		}
	}
	return out
}

// posixVariable is variables._posix_variable: ${name} or ${name:-default}.
var posixVariable = regexp.MustCompile(`\$\{([^}:]*)(?::-([^}]*))?\}`)

// interpolate is the join of the python-dotenv atoms of value. lookup resolves a name: found=false
// means "not in env" (the default applies); a bare-name binding resolved earlier counts as present
// with the empty value.
func interpolate(value string, lookup func(string) (string, bool)) string {
	if !strings.Contains(value, "${") {
		return value
	}
	var b strings.Builder
	cursor := 0
	for _, m := range posixVariable.FindAllStringSubmatchIndex(value, -1) {
		b.WriteString(value[cursor:m[0]])
		name := value[m[2]:m[3]]
		def := ""
		if m[4] >= 0 {
			def = value[m[4]:m[5]]
		}
		if v, ok := lookup(name); ok {
			b.WriteString(v)
		} else {
			b.WriteString(def)
		}
		cursor = m[1]
	}
	b.WriteString(value[cursor:])
	return b.String()
}

// DotenvLookup resolves a variable of the process environment for interpolation; nil means an empty
// environment.
type DotenvLookup func(name string) (string, bool)

// resolveDotenv is main.resolve_variables(values, override=False) followed by the load of
// set_as_environment_variables as far as the file's own result goes: the returned snapshot holds the
// final value of every key that has one (a later bare "NAME" line voids an earlier value of that name,
// as in the python dict). Interpolation sees the file's earlier results first and the process
// environment over them (override=False: os.environ wins).
func resolveDotenv(bs []dotenvBinding, env DotenvLookup) Snapshot {
	newValues := map[string]*string{}
	for _, b := range bs {
		if !b.hasValue {
			newValues[b.key] = nil
			continue
		}
		v := interpolate(b.value, func(name string) (string, bool) {
			if env != nil {
				if ev, ok := env(name); ok {
					return ev, true
				}
			}
			if nv, ok := newValues[name]; ok {
				if nv == nil {
					return "", true
				}
				return *nv, true
			}
			return "", false
		})
		newValues[b.key] = &v
	}
	snap := Snapshot{}
	for k, v := range newValues {
		if v != nil {
			snap[k] = *v
		}
	}
	return snap
}

// ParseDotenv parses content with the python-dotenv grammar and interpolates it against env (the
// process environment at load time; nil for none).
func ParseDotenv(text string, env DotenvLookup) Snapshot {
	return resolveDotenv(parseDotenv(text), env)
}
