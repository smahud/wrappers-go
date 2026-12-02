// Parity: nvidia-python/src/main.py:3347-3358,3485-3492,3901-3923; nous/src/main.py:3607-3610,3668-3671,3764-3768,3947-3951; openrouter/src/main.py:1488-1530,1577-1584 | AUTH-033, CONTRACT-023
package httpx

import (
	"errors"
	"net/http"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Route-level malformed-JSON messages. The text after "Invalid JSON: " is Python's JSONDecodeError message,
// which jsonedit reproduces (for example "Expecting value: line 1 column 1 (char 0)" for an empty body).
const (
	// MsgInvalidJSON is used by NVIDIA /v1/complete, /v1/messages (first parse), count_tokens and the
	// embeddings-like routes.
	MsgInvalidJSON = "Invalid JSON"
	// MsgInvalidJSONBody is used by Nous completions and embeddings and by every OpenRouter surface.
	MsgInvalidJSONBody = "Invalid JSON body"
)

// InvalidJSONDetail is "Invalid JSON: <exc>" for a parse error (NVIDIA and Nous chat, Nous responses and
// messages, Anthropic-shaped validation after the first parse).
func InvalidJSONDetail(err error) string {
	var se *jsonedit.SyntaxError
	if errors.As(err, &se) {
		return "Invalid JSON: " + se.Error()
	}
	if err == nil {
		return MsgInvalidJSON
	}
	return "Invalid JSON: " + err.Error()
}

// WriteBadRequestOpenAI writes a 400 invalid_request_error in the NVIDIA/OpenRouter OpenAI shape
// {"error":{"message":m,"type":"invalid_request_error"}}.
func WriteBadRequestOpenAI(w *Writer, message string) {
	_ = WriteJSON(w, http.StatusBadRequest, OpenAIErrorBody(message, "invalid_request_error"), nil)
}

// WriteBadRequestNous writes a 400 in the Nous OpenAI shape {"error":{"type":"invalid_request_error","message":m}}.
func WriteBadRequestNous(w *Writer, message string) {
	_ = WriteJSON(w, http.StatusBadRequest, NousErrorBody("invalid_request_error", message), nil)
}

// WriteBadRequestAnthropic writes a 400 in the Anthropic shape {"type":"error","error":{...}}.
func WriteBadRequestAnthropic(w *Writer, message string) {
	_ = WriteJSON(w, http.StatusBadRequest, AnthropicErrorBody("invalid_request_error", message), nil)
}
