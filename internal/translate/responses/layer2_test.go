// Parity: common/compat.py:243-258; nvidia-python/src/main.py:3641-3722 | TRANSLATIONS-019
package responses

import "testing"

// Helper-level assertions for the pure layer-2 decisions. The key loop, header forwarding and lease ownership that
// complete TRANSLATIONS-019 live in the proxy core and the NVIDIA/Nous/OpenRouter surfaces.

func TestC_TRANSLATIONS_019_Layer2RotationSet(t *testing.T) {
	rotate := map[int]bool{401: true, 402: true, 403: true, 408: true, 409: true, 429: true, 500: true, 502: true, 503: true, 504: true, 599: true}
	for st := 200; st < 600; st++ {
		want := rotate[st]
		if !want && st >= 500 {
			want = true
		}
		if got := Layer2Rotates(st); got != want {
			t.Fatalf("status %d: rotates = %v want %v", st, got, want)
		}
	}
	for _, st := range []int{400, 404, 405, 413, 422, 499} {
		if Layer2Rotates(st) {
			t.Fatalf("status %d must be returned immediately", st)
		}
	}
}

func TestC_TRANSLATIONS_019_Layer2SyntheticBodies(t *testing.T) {
	cases := []struct {
		name string
		got  []byte
		want string
	}{
		{"exhausted", Layer2ExhaustedBody(), `{"error":{"message":"All keys exhausted or rate-limited","type":"rate_limit_error"}}`},
		{"ratelimited", Layer2RateLimitedBody(), `{"error":{"message":"rate limited","type":"rate_limit_error"}}`},
		{"transport", Layer2TransportErrorBody("boom <&> é"), `{"error":{"message":"upstream error: boom <&> é","type":"api_error"}}`},
		{"nonjson", Layer2NonJSONBody([]byte("Bad Gateway\n")), `{"error":{"message":"Bad Gateway\n","type":"api_error"}}`},
		{"nonjson-invalid-utf8", Layer2NonJSONBody([]byte("a\xe2\x82b")), "{\"error\":{\"message\":\"a�b\",\"type\":\"api_error\"}}"},
	}
	for _, c := range cases {
		if string(c.got) != c.want {
			t.Fatalf("%s: %s want %s", c.name, c.got, c.want)
		}
	}
}

func TestC_TRANSLATIONS_019_Layer2JSONBodyIsUnchanged(t *testing.T) {
	for _, in := range []string{
		`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`,
		`{ "type" : "error", "big": 12345678901234567890, "n": 1.0 }`,
		`["a"]`, `null`, `"text"`,
	} {
		if got := string(Layer2NonJSONBody([]byte(in))); got != in {
			t.Fatalf("valid JSON body re-encoded: %s -> %s", in, got)
		}
	}
}

func TestC_TRANSLATIONS_019_AnthropicErrorSurface(t *testing.T) {
	got := string(AnthropicErrorSurface([]byte(`{"type":"invalid_request_error","message":"x","n":1.0}`)))
	want := `{"type":"error","error":{"type":"invalid_request_error","message":"x","n":1.0}}`
	if got != want {
		t.Fatalf("%s want %s", got, want)
	}
}
