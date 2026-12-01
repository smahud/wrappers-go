// Parity: docs/architecture/CORE_V2_DESIGN.md:305-308 (secret scanner of section 5.6) | KEYPOOL-045, CONTRACT-051
package inv

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Finding is one secret found in a sink. It never contains the secret.
type Finding struct {
	Source string // response body, header, log line, ...
	Masked string // first three characters + ***
	Form   string // raw, json-escaped, url-escaped, base64, pattern
	Offset int
}

// Scanner searches sinks for the injected fake credentials and for strings
// shaped like real provider keys.
type Scanner struct {
	secrets  []string
	patterns []*regexp.Regexp
}

var keyShapes = []*regexp.Regexp{
	regexp.MustCompile(`nvapi-[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`sk-or-v1-[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9_\-]{24,}`),
}

// NewScanner builds a scanner for the given secrets (empty values are ignored).
func NewScanner(secrets ...string) *Scanner {
	s := &Scanner{patterns: keyShapes}
	s.Add(secrets...)
	return s
}

// Add registers more secrets.
func (s *Scanner) Add(secrets ...string) {
	for _, x := range secrets {
		if strings.TrimSpace(x) != "" {
			s.secrets = append(s.secrets, x)
		}
	}
}

func mask(x string) string {
	if len(x) > 3 {
		x = x[:3]
	}
	return x + "***"
}

type form struct{ name, needle string }

// forms lists the encodings of a secret, dropping encodings identical to an earlier one.
func forms(secret string) []form {
	jsonEsc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `/`, `\/`).Replace(secret)
	all := []form{
		{"raw", secret},
		{"json-escaped", jsonEsc},
		{"url-escaped", url.QueryEscape(secret)},
		{"url-path", url.PathEscape(secret)},
		{"base64", base64.StdEncoding.EncodeToString([]byte(secret))},
		{"base64url", base64.RawURLEncoding.EncodeToString([]byte(secret))},
	}
	var out []form
	seen := map[string]bool{}
	for _, f := range all {
		if f.needle != "" && !seen[f.needle] {
			seen[f.needle] = true
			out = append(out, f)
		}
	}
	return out
}

// Scan reports every occurrence of a secret (in any registered encoding) or a
// key-shaped string in data.
func (s *Scanner) Scan(source string, data []byte) []Finding {
	var out []Finding
	for _, sec := range s.secrets {
		for _, f := range forms(sec) {
			if i := bytes.Index(data, []byte(f.needle)); i >= 0 {
				out = append(out, Finding{Source: source, Masked: mask(sec), Form: f.name, Offset: i})
			}
		}
	}
	for _, re := range s.patterns {
		for _, loc := range re.FindAllIndex(data, -1) {
			out = append(out, Finding{Source: source, Masked: mask(string(data[loc[0]:loc[1]])), Form: "pattern", Offset: loc[0]})
		}
	}
	return dedupe(out)
}

func dedupe(in []Finding) []Finding {
	seen := map[Finding]bool{}
	var out []Finding
	for _, f := range in {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// ScanHeader scans every header name and value.
func (s *Scanner) ScanHeader(source string, h http.Header) []Finding {
	var b bytes.Buffer
	for k, vs := range h {
		for _, v := range vs {
			b.WriteString(k + ": " + v + "\n")
		}
	}
	return s.Scan(source+" headers", b.Bytes())
}

// ScanLines scans a log stream line by line (findings name the line number).
func (s *Scanner) ScanLines(source string, r io.Reader) []Finding {
	var out []Finding
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for n := 1; sc.Scan(); n++ {
		for _, f := range s.Scan(source, sc.Bytes()) {
			f.Offset = n
			out = append(out, f)
		}
	}
	return out
}

// AssertClean fails t when data contains a secret.
func (s *Scanner) AssertClean(t TB, source string, data []byte) {
	t.Helper()
	for _, f := range s.Scan(source, data) {
		t.Errorf("secret leak in %s: %s (%s) at %d", f.Source, f.Masked, f.Form, f.Offset)
	}
}

// AssertHeaderClean fails t when a header carries a secret.
func (s *Scanner) AssertHeaderClean(t TB, source string, h http.Header) {
	t.Helper()
	for _, f := range s.ScanHeader(source, h) {
		t.Errorf("secret leak in %s: %s (%s)", f.Source, f.Masked, f.Form)
	}
}
