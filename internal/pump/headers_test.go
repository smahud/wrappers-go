// Parity: common/http_headers.py:1-30, tests/test_nvidia_native_response_headers.py:44-86, nvidia-python/src/main.py:3760-3761,3793,4822-4826, nous/src/main.py:3650-3655, openrouter/src/main.py:1323-1327,1374-1384 | STREAMING-001
package pump

import (
	"net/http"
	"strings"
	"testing"
)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

func sent(rec *recW, name string) (string, bool) {
	for k, vs := range rec.hdr {
		if strings.EqualFold(k, name) && len(vs) > 0 {
			return vs[0], true
		}
	}
	return "", false
}

// TestC_STREAMING_001_native_default_headers: a native stream carries text/event-stream with charset, the
// lower-case cache-control no-cache and x-accel-buffering no defaults, and the upstream status.
func TestC_STREAMING_001_native_default_headers(t *testing.T) {
	rec := newRecW()
	if _, err := Native(hw(rec), 200, nil, newChunkSrc(nil, "data: x\n\n").Source(), Opts{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"content-type": "text/event-stream; charset=utf-8", "cache-control": "no-cache", "x-accel-buffering": "no",
	} {
		if got, ok := sent(rec, name); !ok || got != want {
			t.Fatalf("%s = %q (present %v), want %q", name, got, ok, want)
		}
	}
	// lower-case names on the wire (Starlette/uvicorn), no canonicalised duplicates
	for k := range rec.hdr {
		if k != strings.ToLower(k) {
			t.Fatalf("header name %q is not lower-case", k)
		}
	}
	if _, ok := sent(rec, "connection"); ok {
		t.Fatal("native streams do not add connection: keep-alive")
	}
	if rec.statusCode() != 200 {
		t.Fatalf("status %d", rec.statusCode())
	}
}

// TestC_STREAMING_001_upstream_headers_override_defaults: the upstream headers are spread AFTER the wrapper
// defaults, so an upstream cache-control or content-type wins; the upstream status is kept.
func TestC_STREAMING_001_upstream_headers_override_defaults(t *testing.T) {
	for _, tc := range []struct {
		name         string
		up           http.Header
		status       int
		wantCache    string
		wantType     string
		wantAccel    string
		wantExtraKey string
	}{
		{"no_store", hdr("Cache-Control", "no-store", "X-Request-Id", "r-1"), 200, "no-store", "text/event-stream; charset=utf-8", "no", "x-request-id"},
		{"charset_type", hdr("Content-Type", "text/event-stream; charset=utf-8"), 200, "no-cache", "text/event-stream; charset=utf-8", "no", ""},
		{"vendor_json", hdr("content-type", "application/vnd.provider+json"), 200, "no-cache", "application/vnd.provider+json", "no", ""},
		{"accel_override", hdr("X-Accel-Buffering", "yes"), 206, "no-cache", "text/event-stream; charset=utf-8", "yes", ""},
	} {
		rec := newRecW()
		if _, err := Native(hw(rec), tc.status, tc.up, newChunkSrc(nil, "data: x\n\n").Source(), Opts{}); err != nil {
			t.Fatal(err)
		}
		if got, _ := sent(rec, "cache-control"); got != tc.wantCache {
			t.Fatalf("%s: cache-control %q want %q", tc.name, got, tc.wantCache)
		}
		if got, _ := sent(rec, "content-type"); got != tc.wantType {
			t.Fatalf("%s: content-type %q want %q", tc.name, got, tc.wantType)
		}
		if got, _ := sent(rec, "x-accel-buffering"); got != tc.wantAccel {
			t.Fatalf("%s: x-accel-buffering %q want %q", tc.name, got, tc.wantAccel)
		}
		if tc.wantExtraKey != "" {
			if got, ok := sent(rec, tc.wantExtraKey); !ok || got != "r-1" {
				t.Fatalf("%s: %s %q", tc.name, tc.wantExtraKey, got)
			}
		}
		if rec.statusCode() != tc.status {
			t.Fatalf("%s: status %d want %d", tc.name, rec.statusCode(), tc.status)
		}
		// one value per header (no duplicate content-type from a canonical default plus the upstream one)
		n := 0
		for k := range rec.hdr {
			if strings.EqualFold(k, "content-type") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%s: %d content-type entries", tc.name, n)
		}
	}
}

// TestC_STREAMING_001_upstream_header_filter: upstream_response_headers lower-cases, sanitises, drops hop-by-hop,
// Connection-named, framing and credential headers; local x-context-* annotations win over upstream copies.
func TestC_STREAMING_001_upstream_header_filter(t *testing.T) {
	up := hdr(
		"X-Request-Id", "req-9",
		"Retry-After", "7",
		"Cache-Control", "no-store",
		"Connection", "keep-alive, X-Hop-Custom",
		"X-Hop-Custom", "dropme",
		"Keep-Alive", "timeout=5",
		"Transfer-Encoding", "chunked",
		"Upgrade", "h2c",
		"TE", "trailers",
		"Content-Length", "123",
		"Content-Encoding", "gzip",
		"Trailer", "x",
		"Proxy-Connection", "keep-alive",
		"Authorization", "Bearer sk-secret",
		"Proxy-Authorization", "Basic abc",
		"X-Api-Key", "k",
		"Api-Key", "k",
		"X-Goog-Api-Key", "k",
		"Cookie", "a=b",
		"Set-Cookie", "a=b",
		"X-Context-Recovered", "upstream-value",
		"X-Dirty", "a\x00b\x1fc\x7fd\te",
	)
	local := hdr("X-Context-Recovered", "true", "X-Context-Dropped", "3")
	got := UpstreamHeaders(up, local)
	want := map[string]string{
		"x-request-id": "req-9", "retry-after": "7", "cache-control": "no-store",
		"x-context-recovered": "true", "x-context-dropped": "3", "x-dirty": "abcd\te",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v want keys %v", got, want)
	}
	for k, v := range want {
		if vs := got[k]; len(vs) != 1 || vs[0] != v {
			t.Fatalf("%s = %v want %q (all: %v)", k, vs, v, got)
		}
	}
	// a repeated header keeps its last value (dict comprehension in the original)
	rep := http.Header{"X-Dup": {"first", "last"}}
	if got := UpstreamHeaders(rep, nil); got["x-dup"][0] != "last" {
		t.Fatalf("repeated header: %v", got)
	}
	// a local header that is itself credential/hop-by-hop is filtered too
	if got := UpstreamHeaders(nil, hdr("Set-Cookie", "x", "X-Context-Ok", "1")); len(got) != 1 || got["x-context-ok"][0] != "1" {
		t.Fatalf("local filter: %v", got)
	}
	// values are bounded
	if v := UpstreamHeaders(hdr("X-Long", strings.Repeat("a", 9000)), nil)["x-long"][0]; len(v) != 8192 {
		t.Fatalf("long value %d", len(v))
	}
}

// TestC_STREAMING_001_translated_headers: translated streams send exactly the three fixed SSE headers on top of
// whatever the surface supplies; Connection keep-alive is added by the translated runner when absent.
func TestC_STREAMING_001_translated_headers(t *testing.T) {
	// nvidia /v1/responses adapter: ONLY the three headers
	h := TranslatedHeaders(nil)
	if len(h) != 3 || h["cache-control"][0] != "no-cache" || h["connection"][0] != "keep-alive" || h["x-accel-buffering"][0] != "no" {
		t.Fatalf("fixed headers: %v", h)
	}
	// nvidia /v1/messages: upstream and x-wrapper-* headers merged first, the fixed three win
	h = TranslatedHeaders(hdr("X-Wrapper-Key", "key1", "Cache-Control", "no-store", "X-Request-Id", "r"))
	if h["cache-control"][0] != "no-cache" || h["x-wrapper-key"][0] != "key1" || h["x-request-id"][0] != "r" {
		t.Fatalf("merged: %v", h)
	}
	rec := newRecW()
	st := &stubTx{echo: true}
	if _, err := Translated(hw(rec), 200, h, newChunkSrc(nil, "data: x\n\n").Source(), st, Opts{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"content-type": "text/event-stream; charset=utf-8", "cache-control": "no-cache",
		"connection": "keep-alive", "x-accel-buffering": "no", "x-wrapper-key": "key1",
	} {
		if got, _ := sent(rec, name); got != want {
			t.Fatalf("%s = %q want %q", name, got, want)
		}
	}
	// a translated stream without caller headers still gets connection: keep-alive
	rec = newRecW()
	if _, err := Translated(hw(rec), 0, nil, newChunkSrc(nil).Source(), &stubTx{}, Opts{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := sent(rec, "connection"); got != "keep-alive" {
		t.Fatalf("connection %q", got)
	}
	if rec.statusCode() != 200 {
		t.Fatalf("default status %d", rec.statusCode())
	}
}
