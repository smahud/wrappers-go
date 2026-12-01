// Parity: tests/e2e_runtime/run_runtime_e2e.py (retry/model/credential checks), docs/architecture/CORE_V2_DESIGN.md:277-282 | KEYPOOL-022, CONTRACT-051
package inv

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"

	"github.com/smahud/wrappers-go/internal/testkit/mockup"
)

var credentialHeaders = map[string]bool{"Authorization": true, "X-Api-Key": true}

// RetryViolations checks the retry invariant over the requests of one client
// call: identical path, query, method and body bytes, identical exact model,
// and headers that differ only in the credential (plus the ignored names).
func RetryViolations(reqs []mockup.Request, ignoreHeaders ...string) []string {
	if len(reqs) < 2 {
		return nil
	}
	ignore := map[string]bool{}
	for _, h := range ignoreHeaders {
		ignore[http.CanonicalHeaderKey(h)] = true
	}
	var out []string
	first := reqs[0]
	for i, r := range reqs[1:] {
		at := fmt.Sprintf("attempt %d vs 1", i+2)
		if r.Method != first.Method || r.Path != first.Path || r.RawQuery != first.RawQuery {
			out = append(out, at+": method/path/query differ")
		}
		if !bytes.Equal(r.Body, first.Body) {
			out = append(out, at+": request body bytes differ")
		}
		if r.Model != first.Model {
			out = append(out, fmt.Sprintf("%s: model %q != %q", at, r.Model, first.Model))
		}
		for k := range union(first.Header, r.Header) {
			if credentialHeaders[k] || ignore[k] {
				continue
			}
			if strings.Join(first.Header[k], ",") != strings.Join(r.Header[k], ",") {
				out = append(out, fmt.Sprintf("%s: header %s differs", at, k))
			}
		}
	}
	return out
}

func union(a, b http.Header) map[string]bool {
	m := map[string]bool{}
	for k := range a {
		m[k] = true
	}
	for k := range b {
		m[k] = true
	}
	return m
}

// AssertRetryIdentical fails t on any RetryViolations entry.
func AssertRetryIdentical(t TB, reqs []mockup.Request, ignoreHeaders ...string) {
	t.Helper()
	for _, v := range RetryViolations(reqs, ignoreHeaders...) {
		t.Errorf("retry invariant: %s", v)
	}
}

// DistinctKeys returns how many distinct credentials the requests carried.
func DistinctKeys(reqs []mockup.Request) int {
	m := map[string]bool{}
	for _, r := range reqs {
		m[r.KeyLabel] = true
	}
	return len(m)
}

// AssertExactModel fails t when any request carried another model.
func AssertExactModel(t TB, reqs []mockup.Request, model string) {
	t.Helper()
	for _, r := range reqs {
		if r.Model != model {
			t.Errorf("request %d carried model %q, want %q", r.Seq, r.Model, model)
		}
	}
}

// LocalCredentialLeaks reports requests whose headers or body contain one of
// the local credentials (the wrapper's own BEARER_TOKEN must never be
// forwarded upstream).
func LocalCredentialLeaks(reqs []mockup.Request, local ...string) []string {
	sc := NewScanner(local...)
	sc.patterns = nil
	var out []string
	for _, r := range reqs {
		for _, f := range sc.ScanHeader(fmt.Sprintf("request %d", r.Seq), r.Header) {
			out = append(out, fmt.Sprintf("%s: %s (%s)", f.Source, f.Masked, f.Form))
		}
		for _, f := range sc.Scan(fmt.Sprintf("request %d body", r.Seq), r.Body) {
			out = append(out, fmt.Sprintf("%s: %s (%s)", f.Source, f.Masked, f.Form))
		}
	}
	return out
}

// AssertNoLocalCredentials fails t on any LocalCredentialLeaks entry.
func AssertNoLocalCredentials(t TB, reqs []mockup.Request, local ...string) {
	t.Helper()
	for _, v := range LocalCredentialLeaks(reqs, local...) {
		t.Errorf("local credential forwarded upstream: %s", v)
	}
}
