// Parity: common/translations/shared.py:760-875; common/compat.py:323-338 | TRANSLATIONS-014, TRANSLATIONS-015, TRANSLATIONS-016, STREAMING-016, STREAMING-017, STREAMING-018, STREAMING-042, STREAMING-050, CONTRACT-019
package msgstream

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/sse"
	"github.com/smahud/wrappers-go/internal/translate/messages"
)

// chatFinish is finish_map of stream_anthropic_to_openai; every other truthy stop_reason falls to "stop".
var chatFinish = map[string]string{"end_turn": "stop", "max_tokens": "length", "tool_use": "tool_calls", "refusal": "content_filter"}

// AnthropicToChat translates an Anthropic Messages SSE stream into OpenAI chat.completion.chunk SSE
// (stream_anthropic_to_openai). It implements sse.Translator.
//
// Terminal rules (STREAMING-016, TRANSLATIONS-015, STREAMING-018):
//   - message_stop emits exactly one `data: [DONE]` and the stream continues to be read (a second message_stop would emit
//     a second one, as in the reference);
//   - an Anthropic `error` event emits one bare {"error": ...} frame and ends the stream: never a finish chunk, never
//     [DONE];
//   - EOF without a message_stop emits the same error frame shape and no [DONE];
//   - an exception (a payload that is not a JSON object, a transport failure) emits nothing: Fail is silent.
//
// No initial role chunk is emitted and message_start is never read, so prompt_tokens is 0 unless message_delta carries
// input_tokens. One value translates one stream and is not safe for concurrent use.
type AnthropicToChat struct {
	model    string
	id       string
	clk      Clock
	prof     jsonedit.Profile
	lb       lineBuf
	curEvent string
	sawStop  bool
	ended    bool
	em       emitter
}

var _ sse.Translator = (*AnthropicToChat)(nil)

// NewAnthropicToChat returns a translator whose chunks carry model (the request model, not the upstream one).
func NewAnthropicToChat(model string, clk Clock) *AnthropicToChat {
	suffix := ""
	if clk.RandHex8 != nil {
		suffix = clk.RandHex8()
	} else {
		var b [4]byte
		_, _ = rand.Read(b[:])
		suffix = hex.EncodeToString(b[:])
	}
	return &AnthropicToChat{
		model: model, clk: clk, prof: jsonedit.PyDefault,
		id: "chatcmpl-" + strconv.FormatInt(clk.millis(), 10) + "-" + suffix,
	}
}

// ID is the constant chatcmpl id of this stream.
func (t *AnthropicToChat) ID() string { return t.id }

// SawMessageStop reports whether an Anthropic message_stop was seen.
func (t *AnthropicToChat) SawMessageStop() bool { return t.sawStop }

// Frame consumes one scanner frame. stop=true follows an Anthropic error event (its frame has been emitted).
func (t *AnthropicToChat) Frame(f sse.Frame, emit func([]byte)) (bool, error) {
	if t.ended {
		return true, nil
	}
	t.em = emitter{prof: t.prof, out: emit}
	t.lb.write(f.Raw)
	defer t.lb.compact()
	for {
		line, ok := t.lb.next()
		if !ok {
			return false, nil
		}
		stop, err := t.line(line)
		if err != nil {
			return false, err
		}
		if stop {
			t.ended = true
			return true, nil
		}
	}
}

// EOF handles the end of the upstream: the unterminated last line is read first, then a stream that never produced a
// message_stop gets the error frame (an abnormal EOF must not look like a complete turn).
func (t *AnthropicToChat) EOF(emit func([]byte)) {
	if t.ended {
		return
	}
	t.em = emitter{prof: t.prof, out: emit}
	if rest := t.lb.rest(); rest != "" {
		t.lb.write([]byte("\n"))
		t.lb.compact()
		if line, ok := t.lb.next(); ok {
			stop, err := t.line(line)
			if err != nil {
				t.ended = true
				return
			}
			if stop {
				t.ended = true
				return
			}
		}
	}
	t.ended = true
	if !t.sawStop {
		t.errorFrame("upstream stream ended without message_stop", strRaw("api_error"))
	}
}

// Fail emits nothing: when the underlying iterator raises, the exception propagates and no frame is produced.
func (t *AnthropicToChat) Fail(cause error, emit func([]byte)) { t.ended = true }

func (t *AnthropicToChat) line(line string) (stop bool, err error) {
	s := pyStrip(line)
	if s == "" {
		return false, nil
	}
	if strings.HasPrefix(s, "event:") {
		t.curEvent = pyStrip(s[6:])
		return false, nil
	}
	if !strings.HasPrefix(s, "data:") {
		return false, nil
	}
	data := pyStrip(s[5:])
	if data == "" {
		return false, nil
	}
	d, val, ok := parseData(data)
	if !ok {
		return false, nil
	}
	if d == nil {
		return false, attrError(val) // data.get(...) on a list/str/number
	}
	evt := t.curEvent
	if tr, ok := getTruthy(d, "type"); ok {
		if str, isStr := decodeStr(tr); isStr {
			evt = str
		} else {
			evt = "\x00non-string-type"
		}
	}
	switch evt {
	case "content_block_delta":
		return false, t.blockDelta(d)
	case "content_block_start":
		return false, t.blockStart(d)
	case "message_delta":
		return false, t.messageDelta(d)
	case "message_stop":
		t.sawStop = true
		t.em.send([]byte("data: [DONE]\n\n"))
	case "error":
		t.upstreamError(d)
		return true, nil
	}
	return false, nil
}

// chunk renders one chat.completion.chunk: {id, object, created, model, choices:[{index:0, delta, finish_reason}]}.
func (t *AnthropicToChat) chunk(delta *jsonedit.Obj, finish raw, usage *jsonedit.Obj) {
	o := obj("id", t.id, "object", "chat.completion.chunk", "created", t.clk.unix(), "model", t.model,
		"choices", []any{obj("index", 0, "delta", delta, "finish_reason", finish)})
	if usage != nil {
		o.SetRaw("usage", raw(usage.Bytes()))
	}
	t.em.data(o)
}

func (t *AnthropicToChat) blockDelta(d *jsonedit.Obj) error {
	delta, err := orEmptyObj(d, "delta")
	if err != nil {
		return err
	}
	dt, _ := delta.Str("type")
	switch dt {
	case "text_delta":
		if text, ok := getTruthy(delta, "text"); ok {
			t.chunk(obj("content", raw(text)), raw("null"), nil)
		}
	case "thinking_delta":
		if th, ok := getTruthy(delta, "thinking"); ok {
			if s, isStr := decodeStr(th); isStr {
				th = strRaw(messages.FilterSpecialTokens(s)) // H-09; the frame is emitted even when the result is empty
			}
			t.chunk(obj("reasoning_content", raw(th)), raw("null"), nil)
		}
	case "input_json_delta":
		partial, ok := delta.Get("partial_json")
		if !ok {
			partial = strRaw("")
		}
		t.chunk(obj("tool_calls", []any{obj("index", t.indexOf(d), "function", obj("arguments", raw(partial)))}), raw("null"), nil)
	}
	return nil
}

// indexOf is data.get("index", 0).
func (t *AnthropicToChat) indexOf(d *jsonedit.Obj) raw {
	if r, ok := d.Get("index"); ok {
		return raw(r)
	}
	return raw("0")
}

func (t *AnthropicToChat) blockStart(d *jsonedit.Obj) error {
	cb, err := orEmptyObj(d, "content_block")
	if err != nil {
		return err
	}
	if typ, _ := cb.Str("type"); typ != "tool_use" {
		return nil
	}
	idx := t.indexOf(d)
	var tid raw
	if r, ok := getTruthy(cb, "id"); ok {
		tid = r
	} else {
		tid = strRaw("call_" + pyStr(idx))
	}
	name := strRaw("")
	if r, ok := getTruthy(cb, "name"); ok {
		name = r
	}
	t.chunk(obj("tool_calls", []any{obj("index", idx, "id", tid, "type", "function", "function", obj("name", name, "arguments", ""))}), raw("null"), nil)
	return nil
}

func (t *AnthropicToChat) messageDelta(d *jsonedit.Obj) error {
	delta, err := orEmptyObj(d, "delta")
	if err != nil {
		return err
	}
	finish := raw("null")
	if sr, ok := getTruthy(delta, "stop_reason"); ok {
		switch kindOf(sr) {
		case kObj, kArr:
			return &pyError{msg: "unhashable type: '" + pyTypeName(sr) + "'"}
		case kStr:
			name, _ := decodeStr(sr)
			if m, ok := chatFinish[name]; ok {
				finish = strRaw(m)
			} else {
				finish = strRaw("stop")
			}
		default:
			finish = strRaw("stop")
		}
	}
	usage, err := orEmptyObj(d, "usage")
	if err != nil {
		return err
	}
	var oai *jsonedit.Obj
	if usage.Len() > 0 {
		in, ok := usage.Get("input_tokens")
		if !ok {
			in = raw("0")
		}
		out, ok := usage.Get("output_tokens")
		if !ok {
			out = raw("0")
		}
		total, err := pyAdd(raw(in), raw(out))
		if err != nil {
			return err
		}
		oai = obj("prompt_tokens", raw(in), "completion_tokens", raw(out), "total_tokens", total)
	}
	t.chunk(jsonedit.NewObj(), finish, oai)
	return nil
}

// upstreamError is the `error` event branch: one bare error frame, then the generator returns.
func (t *AnthropicToChat) upstreamError(d *jsonedit.Obj) {
	errRaw, ok := getTruthy(d, "error")
	var msg string
	etype := strRaw("api_error")
	if ok {
		if e, isObj := parseObj(errRaw); isObj {
			if m, ok := getTruthy(e, "message"); ok {
				msg = pyStr(m)
			} else {
				msg = "upstream error"
			}
			if tr, ok := getTruthy(e, "type"); ok {
				etype = tr
			}
		} else {
			msg = pyStr(errRaw)
			if msg == "" {
				msg = "upstream error"
			}
		}
	} else {
		msg = "upstream error" // `data.get("error") or {}` is an empty dict
	}
	t.errorFrame(msg, etype)
}

// errorFrame is _error_frame: {"error": {"message": str(message)[:2000], "type": etype, "code": "upstream_error"}}.
func (t *AnthropicToChat) errorFrame(message string, etype raw) {
	t.em.data(obj("error", obj("message", truncRunes(message, 2000), "type", etype, "code", "upstream_error")))
}

// pyAdd is `a + b` for the operand kinds a JSON usage object can hold; a TypeError otherwise.
func pyAdd(a, b raw) (raw, error) {
	ka, kb := kindOf(a), kindOf(b)
	switch {
	case (ka == kNum || ka == kBool) && (kb == kNum || kb == kBool):
		if sum, ok := numAdd(boolNum(a), boolNum(b)); ok {
			return sum, nil
		}
	case ka == kStr && kb == kStr:
		x, _ := decodeStr(a)
		y, _ := decodeStr(b)
		return strRaw(x + y), nil
	case ka == kArr && kb == kArr:
		xs, _ := arrElems(a)
		ys, _ := arrElems(b)
		parts := make([]string, 0, len(xs)+len(ys))
		for _, e := range append(xs, ys...) {
			parts = append(parts, string(e))
		}
		return raw("[" + strings.Join(parts, ",") + "]"), nil
	}
	return nil, &pyError{msg: "unsupported operand type(s) for +: '" + pyTypeName(a) + "' and '" + pyTypeName(b) + "'"}
}

func boolNum(r raw) raw {
	switch string(r) {
	case "true":
		return raw("1")
	case "false":
		return raw("0")
	}
	return r
}
