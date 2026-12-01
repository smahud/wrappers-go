// Parity: common/env_reload.py:92-112 (parse_env_file); nous/src/main.py:462-496 (private boot parser); python-dotenv load_dotenv (dotenv.go) | HOT-003, HOT-005, HOT-006
package envfile

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// Snapshot is one parsed .env file: name -> value, later duplicates overwrite earlier ones.
type Snapshot map[string]string

// Dialect selects the line grammar. The hot-reload service of every wrapper uses DialectShared
// (HOT-005). The boot load differs per wrapper (HOT-003): nvidia and openrouter call python-dotenv
// load_dotenv() (DialectDotenv); nous parses its boot file with a private loader that has no "export "
// handling (DialectNousBoot, otherwise the shared grammar).
type Dialect int

const (
	// DialectShared is the HOT-005 grammar of common/env_reload.parse_env_file.
	DialectShared Dialect = iota
	// DialectNousBoot is nous/src/main.py load_dotenv: same grammar without the "export " prefix.
	DialectNousBoot
	// DialectDotenv is python-dotenv load_dotenv() (override=False, interpolate=True), the boot loader of
	// nvidia and openrouter (HOT-003): see dotenv.go. Hot reload never uses it.
	DialectDotenv
)

// Parse error texts (HOT-006).
const (
	ErrTextNUL    = "binary/corrupt content (NUL byte)"
	ErrTextNotUTF = "undecodable content (non-UTF-8)"
)

// ReadError is the "read error: <exc>" parse failure.
type ReadError struct{ Err error }

func (e *ReadError) Error() string { return "read error: " + e.Err.Error() }
func (e *ReadError) Unwrap() error { return e.Err }

// ContentError is a binary or undecodable file: the caller keeps its last-known-good state.
type ContentError struct{ Text string }

func (e *ContentError) Error() string { return e.Text }

// ParseFile parses a full .env snapshot. A missing file is a valid empty snapshot (HOT-006).
// A read error, a NUL byte or invalid UTF-8 returns a non-nil error and a nil snapshot; the NUL check
// happens before the UTF-8 check and a UTF-8 BOM is NOT stripped (the first name carries U+FEFF).
func ParseFile(path string) (Snapshot, error) {
	return ParseFileDialect(path, DialectShared)
}

// ParseFileDialect is ParseFile with an explicit grammar.
func ParseFileDialect(path string, d Dialect) (Snapshot, error) {
	return ParseFileEnv(path, d, nil)
}

// ParseFileEnv is ParseFileDialect where DialectDotenv interpolates ${NAME} against env (the process
// environment at load time; the other dialects ignore it).
func ParseFileEnv(path string, d Dialect, env DotenvLookup) (Snapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return Snapshot{}, nil
		}
		return nil, &ReadError{Err: err}
	}
	return ParseBytesEnv(raw, d, env)
}

// ParseBytes parses file content.
func ParseBytes(raw []byte, d Dialect) (Snapshot, error) { return ParseBytesEnv(raw, d, nil) }

// ParseBytesEnv is ParseBytes with an interpolation environment for DialectDotenv. A NUL byte or
// invalid UTF-8 is a content error for every dialect: python-dotenv would abort the import
// (UnicodeDecodeError / embedded null byte); the Go boot skips the file and reports a problem.
func ParseBytesEnv(raw []byte, d Dialect, env DotenvLookup) (Snapshot, error) {
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, &ContentError{Text: ErrTextNUL}
	}
	if !utf8.Valid(raw) {
		return nil, &ContentError{Text: ErrTextNotUTF}
	}
	if d == DialectDotenv {
		return ParseDotenv(string(raw), env), nil
	}
	return ParseText(string(raw), d), nil
}

// ParseText applies the line grammar of HOT-005 to decoded text: per Python str.splitlines() line,
// strip; skip empty and '#'-lines; optional case-insensitive "export " prefix (7 chars) followed by
// lstrip; skip lines without '='; split on the FIRST '='; name=strip() (skip if empty); value=strip();
// a value of at least 2 characters with the same first and last character, either ' or ", loses both
// (no escapes, no comment handling inside quotes); otherwise the value is cut at the first " #" and
// right-stripped. No identifier validation, no expansion, no multi-line values.
//
// DialectDotenv delegates to ParseDotenv with an empty process environment.
func ParseText(text string, d Dialect) Snapshot {
	if d == DialectDotenv {
		return ParseDotenv(text, nil)
	}
	snap := Snapshot{}
	for _, line := range splitLines(text) {
		s := pyStrip(line)
		if s == "" || s[0] == '#' {
			continue
		}
		if d == DialectShared && len(s) >= 7 && asciiLower7(s[:7]) == "export " {
			s = pyLStrip(s[7:])
		}
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			continue
		}
		name := pyStrip(s[:eq])
		if name == "" {
			continue
		}
		value := pyStrip(s[eq+1:])
		if len(value) >= 2 && value[0] == value[len(value)-1] && (value[0] == '\'' || value[0] == '"') {
			value = value[1 : len(value)-1]
		} else if i := strings.Index(value, " #"); i >= 0 {
			value = pyRStrip(value[:i])
		}
		snap[name] = value
	}
	return snap
}

func asciiLower7(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// isPySpace is Python str.isspace for one character.
func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

func pyStrip(s string) string  { return strings.TrimFunc(s, isPySpace) }
func pyLStrip(s string) string { return strings.TrimLeftFunc(s, isPySpace) }
func pyRStrip(s string) string { return strings.TrimRightFunc(s, isPySpace) }

// PyStrip exposes Python str.strip() whitespace semantics to the other packages of the runtime shell.
func PyStrip(s string) string { return pyStrip(s) }

// splitLines is Python str.splitlines(): \n, \r\n, \r, \v, \f, \x1c, \x1d, \x1e, \x85,  ,  .
func splitLines(s string) []string {
	var out []string
	start := 0
	i := 0
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, s[start:i])
			i += size
			start = i
		case '\r':
			out = append(out, s[start:i])
			i += size
			if i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
		default:
			i += size
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// Equal reports whether two snapshots hold the same variables.
func (s Snapshot) Equal(o Snapshot) bool {
	if len(s) != len(o) {
		return false
	}
	for k, v := range s {
		if ov, ok := o[k]; !ok || ov != v {
			return false
		}
	}
	return true
}

// String is a debug form that never prints values (secret hygiene, HOT-040).
func (s Snapshot) String() string { return fmt.Sprintf("Snapshot(%d variables)", len(s)) }
