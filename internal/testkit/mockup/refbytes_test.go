// Parity: tests/e2e_runtime/mock_upstream.py:68-262,330-420 | CONTRACT-051, DEPLOY-049
package mockup

import (
	"sort"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
)

// TestC_CONTRACT_051_every_chat_stream_mode_matches_reference_bytes compares the
// streamed bytes of every chat_completions branch of the reference with the
// literals of refgold_test.go (a transcription of mock_upstream.py run at the
// fixed clock 1700000000).
func TestC_CONTRACT_051_every_chat_stream_mode_matches_reference_bytes(t *testing.T) {
	s := newMock(t, Config{})
	modes := make([]string, 0, len(refChatStream))
	for m := range refChatStream {
		modes = append(modes, m)
	}
	sort.Strings(modes)
	if len(modes) < 26 {
		t.Fatalf("golden set shrank to %d modes", len(modes))
	}
	for _, mode := range modes {
		r := post(t, s, "/v1/chat/completions", reqBody("mock/"+mode, true), nil, fault.Options{})
		if r.Status != 200 || r.Header.Get("Content-Type") != "text/event-stream" || r.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: status %d ct %q cc %q", mode, r.Status, r.Header.Get("Content-Type"), r.Header.Get("Cache-Control"))
		}
		if string(r.Body) != refChatStream[mode] {
			t.Errorf("%s: bytes differ from reference\n got: %q\nwant: %q", mode, r.Body, refChatStream[mode])
		}
	}
}

// Every inventory mode of the reference MODES tuple is either golden-checked or a
// pre-stream rejection covered below (guards against a mode added without a golden).
func TestC_CONTRACT_051_golden_set_covers_every_reference_mode(t *testing.T) {
	rejected := map[string]bool{"http500": true, "http429": true}
	for _, m := range Modes {
		if _, ok := refChatStream[m]; !ok && !rejected[m] {
			t.Errorf("mode %s has no reference-byte golden", m)
		}
	}
}

func TestC_CONTRACT_051_chat_json_bodies_match_reference_bytes(t *testing.T) {
	s := newMock(t, Config{})
	for mode, want := range refChatJSON {
		r := post(t, s, "/v1/chat/completions", reqBody("mock/"+mode, false), nil, fault.Options{})
		if r.Status != 200 || r.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Errorf("%s: status %d ct %q", mode, r.Status, r.Header.Get("Content-Type"))
		}
		if string(r.Body) != want {
			t.Errorf("%s: body differs from reference\n got: %q\nwant: %q", mode, r.Body, want)
		}
	}
}

func TestC_CONTRACT_051_chat_rejections_match_reference(t *testing.T) {
	s := newMock(t, Config{})
	type rej struct {
		mode   string
		stream bool
		status int
		body   string
		retry  string
	}
	for _, c := range []rej{
		{"http500", true, 500, `{"error": {"message": "mock 500", "type": "server_error"}}`, ""},
		{"http500", false, 500, `{"error": {"message": "mock 500", "type": "server_error"}}`, ""},
		{"http429", true, 429, `{"error": {"message": "mock 429", "type": "rate_limit_error"}}`, "1"},
		{"http429", false, 429, `{"error": {"message": "mock 429", "type": "rate_limit_error"}}`, "1"},
		{"error", false, 500, `{"error": {"message": "mock exploded", "type": "server_error"}}`, ""},
	} {
		r := post(t, s, "/v1/chat/completions", reqBody("mock/"+c.mode, c.stream), nil, fault.Options{})
		if r.Status != c.status || string(r.Body) != c.body || r.Header.Get("Retry-After") != c.retry ||
			r.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Errorf("%s stream=%v: %d %q retry=%q ct=%q", c.mode, c.stream, r.Status, r.Body, r.Header.Get("Retry-After"), r.Header.Get("Content-Type"))
		}
	}
	// http429once: the first non-stream request is rejected, the following ones succeed.
	o := newMock(t, Config{})
	first := post(t, o, "/v1/chat/completions", reqBody("mock/http429once", false), nil, fault.Options{})
	if first.Status != 429 || string(first.Body) != `{"error": {"message": "mock 429 once", "type": "rate_limit_error"}}` {
		t.Errorf("first http429once: %d %q", first.Status, first.Body)
	}
	for i := 0; i < 2; i++ {
		next := post(t, o, "/v1/chat/completions", reqBody("mock/http429once", false), nil, fault.Options{})
		want := strings.Replace(refChatJSON["normal"], `"model": "mock/normal"`, `"model": "mock/http429once"`, 1)
		if next.Status != 200 || string(next.Body) != want {
			t.Errorf("http429once follow-up %d: %d %q", i, next.Status, next.Body)
		}
	}
}

// The second (effective) anthropic_messages definition of the reference.
func TestC_CONTRACT_051_anthropic_messages_match_reference_bytes(t *testing.T) {
	s := newMock(t, Config{})
	for mode, want := range refMessagesJSON {
		r := post(t, s, "/v1/messages", reqBody("mock/"+mode, false), nil, fault.Options{})
		if r.Status != 200 || r.Header.Get("Content-Type") != "application/json; charset=utf-8" || string(r.Body) != want {
			t.Errorf("json %s: %d %q\nwant %q", mode, r.Status, r.Body, want)
		}
	}
	for mode, want := range refMessagesStream {
		r := post(t, s, "/v1/messages", reqBody("mock/"+mode, true), nil, fault.Options{})
		if r.Status != 200 || r.Header.Get("Content-Type") != "text/event-stream" || r.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("stream %s: status %d ct %q", mode, r.Status, r.Header.Get("Content-Type"))
		}
		if string(r.Body) != want {
			t.Errorf("stream %s differs from reference\n got: %q\nwant: %q", mode, r.Body, want)
		}
	}
	r := post(t, s, "/v1/messages", reqBody("mock/error", false), nil, fault.Options{})
	if r.Status != 500 || string(r.Body) != `{"type": "error", "error": {"type": "api_error", "message": "anthropic mock exploded"}}` {
		t.Errorf("anthropic error: %d %q", r.Status, r.Body)
	}
}
