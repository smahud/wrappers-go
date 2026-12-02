// Parity: starlette/responses.py JSONResponse/PlainTextResponse; common/body_guard.py:172-189; common/middleware.py:272-290; nvidia-python/src/main.py:2798,2806,2844; openrouter/src/main.py:981-995; nous/src/main.py:3212-3216 | AUTH-006, AUTH-007, AUTH-025, AUTH-028, AUTH-031, AUTH-033, CONTRACT-022, CONTRACT-023
package httpx

import (
	"net/http"
	"strconv"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// obj builds an ordered JSON object from alternating key / value pairs.
func obj(kv ...any) *jsonedit.Obj {
	o := jsonedit.NewObj()
	for i := 0; i+1 < len(kv); i += 2 {
		if err := o.Set(kv[i].(string), kv[i+1]); err != nil {
			// Only strings and *Obj values are passed by this package; Set cannot fail on those.
			o.SetRaw(kv[i].(string), []byte(`null`))
		}
	}
	return o
}

func encode(o *jsonedit.Obj, p jsonedit.Profile) []byte {
	b, err := o.Encode(p)
	if err != nil {
		return o.Bytes()
	}
	return b
}

// OpenAIErrorBody is {"error":{"message":m,"type":t}} as Starlette's JSONResponse renders it (compact,
// UTF-8). It is the shape of the NVIDIA and OpenRouter local errors, for every API family (AUTH-006).
func OpenAIErrorBody(message, typ string) []byte {
	return encode(obj("error", obj("message", message, "type", typ)), jsonedit.Starlette)
}

// NousErrorBody is {"error":{"type":t,"message":m}}: the key order of the Nous HTTPException detail (AUTH-006).
func NousErrorBody(typ, message string) []byte {
	return encode(obj("error", obj("type", typ, "message", message)), jsonedit.Starlette)
}

// AnthropicErrorBody is {"type":"error","error":{"type":t,"message":m}}.
func AnthropicErrorBody(typ, message string) []byte {
	return encode(obj("type", "error", "error", obj("type", typ, "message", message)), jsonedit.Starlette)
}

// DetailBody is FastAPI's default error shape {"detail":d} (404, 405, dashboard and registry framework errors).
func DetailBody(detail string) []byte {
	return encode(obj("detail", detail), jsonedit.Starlette)
}

// WriteJSON sends body as an application/json response the way Starlette's JSONResponse does: Content-Type
// and Content-Length are set, extra headers are applied with Set. The Writer's staged response is replaced
// when it is not yet committed; after commit nothing is written and ErrCommitted is returned.
func WriteJSON(w *Writer, status int, body []byte, extra http.Header) error {
	h := http.Header{}
	for k, vs := range extra {
		h[k] = vs
	}
	h.Set("Content-Type", "application/json")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	return w.Fail(status, h, body)
}

// WritePlain sends a PlainTextResponse (text/plain; charset=utf-8, Content-Length set).
func WritePlain(w *Writer, status int, text string, extra http.Header) error {
	h := http.Header{}
	for k, vs := range extra {
		h[k] = vs
	}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(text)))
	return w.Fail(status, h, []byte(text))
}

// writeTooLarge sends the size limiter rejection: Content-Type is the only header, no Content-Length
// (the ASGI limiter sets none, so the original response is chunked); AUTH-028.
func writeTooLarge(w *Writer, max int64) {
	body := encode(obj("error", obj("type", "request_too_large",
		"message", "Request body exceeds maximum size of "+strconv.FormatInt(max, 10)+" bytes")), jsonedit.PyDefault)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	if err := w.Fail(http.StatusRequestEntityTooLarge, h, nil); err != nil {
		return
	}
	// Committing the head before the body keeps net/http from computing a Content-Length.
	w.Flush()
	_, _ = w.Write(body)
}
