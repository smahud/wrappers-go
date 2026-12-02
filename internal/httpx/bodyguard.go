// Parity: common/body_guard.py:35-189 (JSONBodyGuard) | AUTH-030, AUTH-031, AUTH-032, CONTRACT-022, DEPLOY-039
package httpx

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/logx"
)

// DefaultGuardMaxBuffer is the largest body the guard inspects (64 MiB); larger bodies are handed through unchecked.
const DefaultGuardMaxBuffer = 64 * 1024 * 1024

// guardInferencePaths are inspected whatever their Content-Type says.
var guardInferencePaths = PathSet("/v1/chat/completions", "/v1/responses", "/v1/messages")

// errDisconnected is what a handler reads when the client vanished while the guard buffered the body.
var errDisconnected = errors.New("httpx: client disconnected while the request body was read")

// GuardOptions configures JSONBodyGuard.
type GuardOptions struct {
	// MaxBuffer is the inspection ceiling (default 64 MiB).
	MaxBuffer int64
	// AllowNonObject lists paths that are never inspected (the opt-out hook; empty in production).
	AllowNonObject map[string]struct{}
	// Log receives the rejection warning.
	Log *logx.Logger
}

// JSONBodyGuard rejects syntactically valid JSON bodies that are not objects with a shaped 400 (AUTH-030,
// AUTH-031): only POST, PUT and PATCH; the three inference paths always, every other path only when the
// Content-Type is absent/empty or contains "json". Empty and malformed bodies pass through unchanged (the
// route returns its own 400); objects are replayed byte-exact, whitespace included.
func JSONBodyGuard(opts GuardOptions) Middleware {
	maxBuf := opts.MaxBuffer
	if maxBuf <= 0 {
		maxBuf = DefaultGuardMaxBuffer
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w := AsWriter(rw)
			if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch {
				next.ServeHTTP(w, r)
				return
			}
			path := pathText(r.URL.Path)
			if _, skip := opts.AllowNonObject[path]; skip {
				next.ServeHTTP(w, r)
				return
			}
			if _, always := guardInferencePaths[path]; !always {
				ct := asciiLower(latin1(lastValue(r.Header, "Content-Type")))
				if ct != "" && !strings.Contains(ct, "json") {
					next.ServeHTTP(w, r)
					return
				}
			}
			var raw []byte
			if r.Body != nil && r.Body != http.NoBody {
				var err error
				raw, err = io.ReadAll(io.LimitReader(r.Body, maxBuf+1))
				if err != nil {
					r.Body = io.NopCloser(errReader{errDisconnected})
					next.ServeHTTP(w, r)
					return
				}
				if int64(len(raw)) > maxBuf {
					// Too large to inspect: hand the whole body through untouched.
					r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
					next.ServeHTTP(w, r)
					return
				}
			}
			if len(bytes.Trim(raw, " \t\n\r\v\f")) > 0 {
				if typ, err := jsonedit.PyType(raw); err == nil && typ != "dict" {
					logged := typ
					if typ == "null" {
						logged = "NoneType" // the log prints type(parsed).__name__, the body prints "null"
					}
					opts.Log.Warnf("%s", logx.BodyGuardReject(path, logged))
					rejectNonObject(w, path, typ)
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			next.ServeHTTP(w, r)
		})
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func lastValue(h http.Header, name string) string {
	if vs := h[http.CanonicalHeaderKey(name)]; len(vs) > 0 {
		return vs[len(vs)-1]
	}
	return ""
}

// guardIsAnthropicPath is the surface test of the 400 body shape.
func guardIsAnthropicPath(path string) bool {
	return strings.HasPrefix(path, "/v1/messages") || strings.HasPrefix(path, "/v1/complete")
}

// GuardMessage is the exact 400 message of the guard for a body of Python type got ("null", "list", "str",
// "int", "float", "bool").
func GuardMessage(got string) string {
	return "Request body must be a JSON object, got " + got + `. Send an object like {"model": "...", "messages": [...]}.`
}

// GuardBody is the json.dumps (default separators, ensure_ascii) body of the guard 400 for path: Anthropic
// surfaces (paths starting /v1/messages or /v1/complete, which also matches /v1/completions and
// /v1/messages/count_tokens) get {"type":"error","error":{...}}, every other path the OpenAI shape with
// code invalid_body_shape.
func GuardBody(path, got string) []byte {
	msg := GuardMessage(got)
	if guardIsAnthropicPath(path) {
		return encode(obj("type", "error", "error", obj("type", "invalid_request_error", "message", msg)), jsonedit.PyDefault)
	}
	return encode(obj("error", obj("type", "invalid_request_error", "message", msg, "code", "invalid_body_shape")), jsonedit.PyDefault)
}

func rejectNonObject(w *Writer, path, got string) {
	body := GuardBody(path, got)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	_ = w.Fail(http.StatusBadRequest, h, body)
}
