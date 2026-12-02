// Parity: common/translations/shared.py:107-166; nous/src/main.py:3911-3925; openrouter/src/main.py:1748-1769; nvidia-python/src/responses_compat.py:840-848 | STREAMING-033, RESPONSES-048, TRANSLATIONS-036
package responses

import (
	"bytes"
	"encoding/json"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/sse"
)

// Remember is remember_responses_stream as a translator decorator: every frame the inner translator emits is inspected
// (each "data:" line, in order) and, when it is a response.completed event whose response has status "completed" and a
// truthy id, onCompleted runs BEFORE that frame is handed to emit, so a client that stops reading at response.completed
// (or at [DONE]) can still continue the conversation. The frame is forwarded unchanged. Failed or interrupted turns
// (response.failed, Fail, a client that disappears first) never invoke the callback.
func Remember(inner sse.Translator, onCompleted func(response *jsonedit.Obj)) sse.Translator {
	return &rememberTx{inner: inner, on: onCompleted}
}

type rememberTx struct {
	inner sse.Translator
	on    func(response *jsonedit.Obj)
}

func (r *rememberTx) wrap(emit func([]byte)) func([]byte) {
	return func(frame []byte) {
		r.inspect(frame)
		emit(frame)
	}
}

func (r *rememberTx) inspect(frame []byte) {
	if r.on == nil || !bytes.Contains(frame, []byte("response.completed")) {
		return
	}
	var sc sse.Scanner
	frames, _ := sc.Feed(frame)
	frames = append(frames, sc.Flush()...)
	for _, f := range frames {
		for _, p := range f.Payloads() {
			if string(p) == "[DONE]" {
				continue
			}
			ev, err := jsonedit.Parse(p)
			if err != nil {
				continue
			}
			if typ, ok := ev.Str("type"); !ok || typ != "response.completed" {
				continue
			}
			resp := jsonedit.NewObj()
			if rr, has := getTruthy(ev, "response"); has { // event.get('response') or {}
				ro, isObj := parseObj(rr)
				if !isObj {
					continue
				}
				resp = ro
			}
			if st, ok := resp.Str("status"); ok && st == "completed" {
				if _, hasID := getTruthy(resp, "id"); hasID {
					r.on(resp)
				}
			}
		}
	}
}

func (r *rememberTx) Frame(f sse.Frame, emit func([]byte)) (bool, error) {
	return r.inner.Frame(f, r.wrap(emit))
}
func (r *rememberTx) EOF(emit func([]byte))               { r.inner.EOF(r.wrap(emit)) }
func (r *rememberTx) Fail(cause error, emit func([]byte)) { r.inner.Fail(cause, r.wrap(emit)) }

// AssistantMessage is responses_output_to_assistant_message: one assistant chat message reconstructed from a
// Responses object so a later role=tool result is not orphaned: the output_text of message items joined, the
// reasoning_text of reasoning items joined into reasoning_content, function_call items as tool_calls (id = call_id or
// id). content is the text, null when there is none but there are tool calls, "" otherwise.
func AssistantMessage(response *jsonedit.Obj) *jsonedit.Obj {
	var text, reasoning string
	var calls []*jsonedit.Obj
	if outRaw, ok := getTruthy(response, "output"); ok {
		items, _ := arrElems(outRaw)
		for _, itRaw := range items {
			item, isObj := parseObj(itRaw)
			if !isObj {
				continue
			}
			kind, _ := item.Str("type")
			switch kind {
			case "message", "reasoning":
				want, dst := "output_text", &text
				if kind == "reasoning" {
					want, dst = "reasoning_text", &reasoning
				}
				cr, has := getTruthy(item, "content")
				if !has {
					continue
				}
				parts, _ := arrElems(cr)
				for _, pr := range parts {
					part, isPart := parseObj(pr)
					if !isPart {
						continue
					}
					if pt, _ := part.Str("type"); pt != want {
						continue
					}
					if s, isStr := part.Str("text"); isStr {
						*dst += s
					}
				}
			case "function_call":
				id := raw("null")
				if v, ok := getTruthy(item, "call_id"); ok {
					id = v
				} else if v, ok := getTruthy(item, "id"); ok {
					id = v
				} else if v, ok := item.Get("id"); ok { // call_id falsy then item.get('id') whatever it is
					id = raw(v)
				}
				name := jsonString("")
				if v, ok := item.Get("name"); ok {
					name = raw(v)
				}
				args := jsonString("")
				if v, ok := item.Get("arguments"); ok {
					args = raw(v)
				}
				calls = append(calls, obj("id", id, "type", "function", "function", obj("name", name, "arguments", args)))
			}
		}
	}
	msg := jsonedit.NewObj()
	_ = msg.Set("role", "assistant")
	switch {
	case text != "":
		_ = msg.Set("content", text)
	case len(calls) > 0:
		msg.SetRaw("content", raw("null"))
	default:
		_ = msg.Set("content", "")
	}
	if len(calls) > 0 {
		msg.SetRaw("tool_calls", arr(calls...))
	}
	if reasoning != "" {
		_ = msg.Set("reasoning_content", reasoning)
	}
	return msg
}

// TurnMessages is the chat message list stored for a completed turn: the COMPLETE list sent upstream for the turn
// (replayed history plus the current input) followed by the new assistant message, never a delta
// (RESPONSES-048). Every element is raw JSON; nothing is re-encoded.
func TurnMessages(sent []json.RawMessage, assistant *jsonedit.Obj) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(sent)+1)
	out = append(out, sent...)
	return append(out, json.RawMessage(assistant.Bytes()))
}

// ReplayInput is the NVIDIA history replay (handle_responses_api): the stored messages are prepended to the request
// input before input_to_messages runs: a list becomes stored+list, a string becomes stored+[{"role":"user",
// "content":<string>}], an absent or null input becomes stored; any other input type is left as it is (replaced=false).
func ReplayInput(stored []json.RawMessage, input raw, present bool) (out raw, replaced bool) {
	join := func(tail []raw) raw {
		b := []byte{'['}
		for i, m := range stored {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, m...)
		}
		for i, m := range tail {
			if i > 0 || len(stored) > 0 {
				b = append(b, ',')
			}
			b = append(b, m...)
		}
		return append(b, ']')
	}
	if !present || kindOf(input) == kNull {
		return join(nil), true
	}
	switch kindOf(input) {
	case kArr:
		els, _ := arrElems(input)
		return join(els), true
	case kStr:
		user := obj("role", "user", "content", input)
		return join([]raw{user.Bytes()}), true
	}
	return input, false
}
