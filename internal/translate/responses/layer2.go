// Parity: common/compat.py:243-258; nvidia-python/src/main.py:3641-3722 (_compat2_proxy status/body decisions); nous/src/main.py:3715-3716,3835-3836; openrouter/src/main.py:1553-1574 | TRANSLATIONS-019
package responses

import (
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/sse"
)

// Layer-2 (Anthropic Messages upstream) error handling that is pure data: which statuses rotate to the next key on
// NVIDIA, the three synthetic bodies of its key loop, and the Anthropic error envelope. There is deliberately no
// cross-dialect error translation here: a status >= 400 from the upstream is returned with the upstream JSON body
// unchanged on every surface (the proxy core owns the loop, the header forwarding and the lease ownership).

// Layer2Rotates is the NVIDIA _compat2_proxy retry predicate for a failed Messages call: 401, 402, 403, 408, 409, 429 or
// any status >= 500 moves on to the next key (the last status and body are returned when the keys run out); any other
// failing status (400, 404, 413, 422, ...) is returned immediately.
func Layer2Rotates(status int) bool {
	switch status {
	case 401, 402, 403, 408, 409, 429:
		return true
	}
	return status >= 500
}

func errorBody(message, typ string) []byte {
	inner := jsonedit.NewObj()
	_ = inner.Set("message", message)
	_ = inner.Set("type", typ)
	outer := jsonedit.NewObj()
	outer.SetRaw("error", inner.Bytes())
	b, err := outer.Encode(jsonedit.Starlette)
	if err != nil { // only a lone surrogate in message can fail; the stored form is the best that exists
		return outer.Bytes()
	}
	return b
}

// Layer2ExhaustedBody is the initial last_data of the loop and the body returned when no key could be acquired: status
// 429 with {"error":{"message":"All keys exhausted or rate-limited","type":"rate_limit_error"}}.
func Layer2ExhaustedBody() []byte {
	return errorBody("All keys exhausted or rate-limited", "rate_limit_error")
}

// Layer2RateLimitedBody is the last_data recorded after a 429 from the upstream (status 429, key rotated).
func Layer2RateLimitedBody() []byte { return errorBody("rate limited", "rate_limit_error") }

// Layer2TransportErrorBody is the last_data of a transport exception: status 502 and
// {"error":{"message":"upstream error: <err>","type":"api_error"}}.
func Layer2TransportErrorBody(errText string) []byte {
	return errorBody("upstream error: "+errText, "api_error")
}

// Layer2NonJSONBody wraps an upstream body that is not valid JSON the way the loop does: the bytes decoded as UTF-8
// with replacement characters become the message of an api_error. A body that is valid JSON is returned unchanged
// (never re-encoded), whatever its shape.
func Layer2NonJSONBody(data []byte) []byte {
	if _, err := jsonedit.PyType(data); err == nil {
		return data
	}
	return errorBody(string(sse.ToValidUTF8(data)), "api_error")
}

// AnthropicErrorSurface is anthropic_error_surface: {"type":"error","error":<content>} with content kept byte-exact.
func AnthropicErrorSurface(content []byte) []byte {
	outer := jsonedit.NewObj()
	_ = outer.Set("type", "error")
	outer.SetRaw("error", content)
	b, err := outer.Encode(jsonedit.Starlette)
	if err != nil {
		return outer.Bytes()
	}
	return b
}
