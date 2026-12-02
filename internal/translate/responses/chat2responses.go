// Parity: common/compat.py:341-558 | TRANSLATIONS-017, TRANSLATIONS-018, STREAMING-019, STREAMING-020, TRANSLATIONS-052
package responses

import (
	"errors"
	"strconv"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/sse"
)

// maxToolIndex bounds a tool_calls index: the Python pads a list up to it, which an adversarial index would turn into
// unbounded memory; beyond it the stream fails.
const maxToolIndex = 1 << 16

var (
	errBadChunk     = errors.New("responses: malformed chat chunk")
	errToolIndex    = errors.New("responses: tool_calls index out of range")
	errNegativeTool = errors.New("responses: negative tool_calls index")
)

const (
	msgNoCompletion   = "upstream stream ended without completion"
	defaultUpstreamEr = "upstream error"
	errMessageLimit   = 2000
)

type toolAcc struct {
	callID      string
	name, args  string
	outputIndex int
	added       bool
}

// ChatToResponses is translate_openai_chat_sse_to_responses as an sse.Translator: OpenAI Chat SSE frames in,
// Responses SSE frames out ("event: <type>\ndata: {...}\n\n", sequence_number from 1, usage always zeros).
//
// Order: response.created, response.in_progress, the eagerly opened message item and its output_text part, then per
// chat chunk the text / reasoning / tool-call deltas, and at the end every open item is closed. The stream ends in
// response.completed + [DONE] only when the upstream sent [DONE] or a finish_reason; an upstream error frame or a
// truncated stream ends in response.failed + [DONE] and never in a fabricated response.completed. [DONE] from the
// upstream only sets a flag (the closing sequence runs at EOF), exactly one terminal is ever emitted.
// It is not safe for concurrent use.
type ChatToResponses struct {
	model string
	now   func() time.Time
	fr    *Framer

	respID, msgID, rsnID string
	createdAt            int64

	fullText      string
	reasoningOn   bool
	accReason     string
	rsnIndex      int
	nextOutputIdx int
	tools         []*toolAcc
	upstreamError string // Python str(...) of the recorded error; hasErr says whether it is truthy
	hasErr        bool
	sawDone       bool
	sawFinish     bool
	started       bool
	finished      bool
}

// NewChatToResponses builds the translator and fixes the response id, message id, reasoning id and created_at from
// now() the way the Python generator does at its first iteration. model is echoed in every response object. now may
// be nil (time.Now).
func NewChatToResponses(model string, now func() time.Time) *ChatToResponses {
	if now == nil {
		now = time.Now
	}
	t := now()
	ms := strconv.FormatInt(t.UnixNano()/int64(time.Millisecond), 10)
	return &ChatToResponses{
		model: model, now: now, fr: NewFramer(StyleCompat),
		respID: "resp_" + ms, msgID: "msg_" + ms, rsnID: "rsn_" + ms,
		createdAt: t.Unix(), rsnIndex: 1, nextOutputIdx: 1,
	}
}

// ResponseID is the id of the response being produced (resp_<ms>).
func (t *ChatToResponses) ResponseID() string { return t.respID }

// Finished reports whether the terminal (response.completed or response.failed, then [DONE]) has been emitted.
func (t *ChatToResponses) Finished() bool { return t.finished }

func obj(kv ...interface{}) *jsonedit.Obj {
	o := jsonedit.NewObj()
	for i := 0; i+1 < len(kv); i += 2 {
		switch v := kv[i+1].(type) {
		case *jsonedit.Obj:
			o.SetRaw(kv[i].(string), v.Bytes())
		case raw:
			o.SetRaw(kv[i].(string), v)
		default:
			_ = o.Set(kv[i].(string), v)
		}
	}
	return o
}

func zeroUsage() *jsonedit.Obj {
	return obj("input_tokens", 0, "output_tokens", 0, "total_tokens", 0)
}

func arr(items ...*jsonedit.Obj) raw {
	out := []byte{'['}
	for i, it := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, it.Bytes()...)
	}
	return append(out, ']')
}

func (t *ChatToResponses) send(emit func([]byte), typ string, fields *jsonedit.Obj) {
	emit(t.fr.Frame(typ, fields))
}

func (t *ChatToResponses) messageItem(status string, completed bool) *jsonedit.Obj {
	if !completed {
		return obj("id", t.msgID, "type", "message", "status", status, "role", "assistant", "content", raw("[]"))
	}
	part := obj("type", "output_text", "text", t.fullText, "annotations", raw("[]"))
	return obj("id", t.msgID, "type", "message", "status", status, "role", "assistant", "content", arr(part))
}

func (t *ChatToResponses) reasoningItem(done bool) *jsonedit.Obj {
	if !done {
		return obj("id", t.rsnID, "type", "reasoning", "status", "in_progress", "summary", raw("[]"), "content", raw("[]"))
	}
	return obj("id", t.rsnID, "type", "reasoning", "status", "completed", "summary", raw("[]"),
		"content", arr(obj("type", "reasoning_text", "text", t.accReason)))
}

func (a *toolAcc) item(status string) *jsonedit.Obj {
	args := a.args
	if status == "in_progress" {
		args = ""
	}
	return obj("id", a.callID, "type", "function_call", "status", status, "call_id", a.callID, "name", a.name, "arguments", args)
}

// start emits the four opening events once.
func (t *ChatToResponses) start(emit func([]byte)) {
	if t.started {
		return
	}
	t.started = true
	t.send(emit, "response.created", obj("response", obj("id", t.respID, "object", "response", "created_at", t.createdAt,
		"model", t.model, "status", "in_progress", "output", raw("[]"), "usage", zeroUsage())))
	t.send(emit, "response.in_progress", obj("response", obj("id", t.respID, "status", "in_progress")))
	t.send(emit, "response.output_item.added", obj("output_index", 0, "item", t.messageItem("in_progress", false)))
	t.send(emit, "response.content_part.added", obj("item_id", t.msgID, "output_index", 0, "content_index", 0,
		"part", obj("type", "output_text", "text", "", "annotations", raw("[]"))))
}

// Frame consumes one upstream chat frame. The opening events are emitted before the first frame (even a comment or an
// empty one), as the Python generator yields them before reading its source. An error return is a translator failure
// (a malformed chunk shape that makes the reference raise); the caller then invokes Fail.
func (t *ChatToResponses) Frame(f sse.Frame, emit func([]byte)) (bool, error) {
	if t.finished {
		return false, nil
	}
	t.start(emit)
	for _, p := range f.Payloads() {
		if err := t.payload(p, emit); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (t *ChatToResponses) payload(p []byte, emit func([]byte)) error {
	if string(p) == "[DONE]" {
		t.sawDone = true
		return nil
	}
	c, err := jsonedit.Parse(p)
	if err != nil {
		return nil // unparsable data and non-object JSON are skipped
	}
	if typ, ok := c.Str("type"); ok && typ == "error" {
		var msg raw = raw("null")
		if e, has := getTruthy(c, "error"); has { // c.get('error') or {}
			if eo, isObj := parseObj(e); isObj {
				if m, has := eo.Get("message"); has {
					msg = raw(m)
				}
			} else {
				msg = jsonString(pyStr(e))
			}
		}
		t.recordError(msg, false)
		return nil
	}
	if e, has := getNotNull(c, "error"); has && !c.Has("choices") {
		var msg raw
		if eo, isObj := parseObj(e); isObj {
			m, ok := eo.Get("message")
			if !ok {
				m = raw("null")
			}
			msg = raw(m)
		} else {
			msg = jsonString(pyStr(e))
		}
		t.recordError(msg, true)
		return nil
	}
	if !c.Has("choices") {
		return nil
	}
	choice, err := firstChoice(c)
	if err != nil {
		return err
	}
	if _, has := getNotNull(choice, "finish_reason"); has {
		t.sawFinish = true
	}
	delta := jsonedit.NewObj()
	if d, has := getTruthy(choice, "delta"); has {
		do, isObj := parseObj(d)
		if !isObj {
			return errBadChunk
		}
		delta = do
	}
	if cr, has := delta.Get("content"); has {
		if s, isStr := decodeStr(raw(cr)); isStr && s != "" {
			t.fullText += s
			t.send(emit, "response.output_text.delta", obj("item_id", t.msgID, "output_index", 0, "content_index", 0, "delta", s))
		}
	}
	if reason := reasoningDelta(delta); reason != "" {
		if !t.reasoningOn {
			t.reasoningOn = true
			t.rsnIndex = t.nextOutputIdx
			t.nextOutputIdx++
			t.send(emit, "response.output_item.added", obj("output_index", t.rsnIndex, "item", t.reasoningItem(false)))
		}
		t.accReason += reason
		t.send(emit, "response.reasoning_text.delta", obj("item_id", t.rsnID, "output_index", t.rsnIndex, "content_index", 0, "delta", reason))
	}
	return t.toolCalls(delta, emit)
}

// firstChoice is (c.get('choices') or [{}])[0] or {}: a falsy choices value or first element yields {}, a non-object
// truthy first element makes the reference raise.
func firstChoice(c *jsonedit.Obj) (*jsonedit.Obj, error) {
	r, _ := c.Get("choices")
	if !truthy(r) {
		return jsonedit.NewObj(), nil
	}
	els, isArr := arrElems(r)
	if !isArr || len(els) == 0 {
		return nil, errBadChunk
	}
	if !truthy(els[0]) {
		return jsonedit.NewObj(), nil
	}
	o, isObj := parseObj(els[0])
	if !isObj {
		return nil, errBadChunk
	}
	return o, nil
}

// reasoningDelta picks reasoning_content when it is a str (even an empty one), else reasoning when it is a str.
func reasoningDelta(delta *jsonedit.Obj) string {
	if r, ok := delta.Get("reasoning_content"); ok {
		if s, isStr := decodeStr(raw(r)); isStr {
			return s
		}
	}
	if r, ok := delta.Get("reasoning"); ok {
		if s, isStr := decodeStr(raw(r)); isStr {
			return s
		}
	}
	return ""
}

// recordError stores upstream_error: message is the raw JSON of the message (or null). withDefault applies the
// `or 'upstream error'` of the bare-error branch.
func (t *ChatToResponses) recordError(msg raw, withDefault bool) {
	if truthy(msg) {
		t.upstreamError, t.hasErr = pyStr(msg), true
		return
	}
	if withDefault {
		t.upstreamError, t.hasErr = defaultUpstreamEr, true
		return
	}
	t.upstreamError, t.hasErr = "", false // upstream_error = None / falsy: no failure is reported
}

func (t *ChatToResponses) toolCalls(delta *jsonedit.Obj, emit func([]byte)) error {
	tcr, has := getTruthy(delta, "tool_calls")
	if !has {
		return nil
	}
	els, isArr := arrElems(tcr)
	if !isArr {
		switch kindOf(tcr) {
		case kStr, kObj:
			return nil // iterating a str or dict yields non-dict items, all skipped
		}
		return errBadChunk
	}
	for _, e := range els {
		tc, isObj := parseObj(e)
		if !isObj {
			continue
		}
		var fn *jsonedit.Obj
		if fr, has := getTruthy(tc, "function"); has {
			fo, isFnObj := parseObj(fr)
			if !isFnObj {
				return errBadChunk
			}
			fn = fo
		} else {
			fn = jsonedit.NewObj()
		}
		acc, err := t.toolAcc(tc)
		if err != nil {
			return err
		}
		if nr, ok := fn.Get("name"); ok {
			if s, isStr := decodeStr(raw(nr)); isStr && s != "" {
				acc.name += s
			}
		}
		if !acc.added {
			acc.added = true
			t.send(emit, "response.output_item.added", obj("output_index", acc.outputIndex, "item", acc.item("in_progress")))
		}
		// Function names are item metadata, never JSON argument deltas.
		if ar, ok := fn.Get("arguments"); ok {
			if s, isStr := decodeStr(raw(ar)); isStr && s != "" {
				acc.args += s
				t.send(emit, "response.function_call_arguments.delta", obj("item_id", acc.callID, "output_index", acc.outputIndex, "delta", s))
			}
		}
	}
	return nil
}

// toolAcc is _get_tool_acc: the accumulator for tc.index (a bool counts as the int 0/1; a non-int index appends).
func (t *ChatToResponses) toolAcc(tc *jsonedit.Obj) (*toolAcc, error) {
	idx := len(t.tools)
	if ir, ok := tc.Get("index"); ok {
		switch kindOf(ir) {
		case kBool:
			idx = 0
			if ir[0] == 't' {
				idx = 1
			}
		case kNum:
			if n, isInt := tc.Int("index"); isInt {
				if n > maxToolIndex {
					return nil, errToolIndex
				}
				if n < 0 { // Python negative indexing: only an existing slot can be addressed
					if int(-n) > len(t.tools) {
						return nil, errNegativeTool
					}
					n += int64(len(t.tools))
				}
				idx = int(n)
			}
		}
	}
	var acc *toolAcc
	if idx < len(t.tools) {
		acc = t.tools[idx]
	}
	if acc == nil {
		id := ""
		if r, ok := getTruthy(tc, "id"); ok {
			id = pyStr(r)
		}
		if id == "" {
			id = "call_" + strconv.Itoa(idx) + "_" + strconv.FormatInt(t.now().UnixNano()/int64(time.Millisecond), 10)
		}
		acc = &toolAcc{callID: id, outputIndex: t.nextOutputIdx}
		t.nextOutputIdx++
		for len(t.tools) <= idx {
			t.tools = append(t.tools, nil)
		}
		t.tools[idx] = acc
	}
	if r, ok := getTruthy(tc, "id"); ok {
		acc.callID = pyStr(r) // a later id overrides
	}
	return acc, nil
}

// EOF is the end of the upstream stream: it closes every open item and emits response.completed, or response.failed
// when an upstream error was recorded or the stream ended with neither [DONE] nor a finish_reason; then [DONE].
func (t *ChatToResponses) EOF(emit func([]byte)) {
	t.start(emit)
	t.finish(emit, "")
}

// Fail is a transport, idle or context failure: the open items are closed and the turn ends in response.failed with the
// recorded upstream error or "upstream stream error: <cause>", then [DONE]. It never emits response.completed.
func (t *ChatToResponses) Fail(cause error, emit func([]byte)) {
	t.start(emit)
	msg := "upstream stream error"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	t.finish(emit, msg)
}

func (t *ChatToResponses) finish(emit func([]byte), failMessage string) {
	if t.finished {
		return
	}
	t.finished = true
	if t.reasoningOn {
		t.send(emit, "response.reasoning_text.done", obj("item_id", t.rsnID, "output_index", t.rsnIndex, "content_index", 0, "text", t.accReason))
		t.send(emit, "response.output_item.done", obj("output_index", t.rsnIndex, "item", t.reasoningItem(true)))
	}
	t.send(emit, "response.output_text.done", obj("item_id", t.msgID, "output_index", 0, "content_index", 0, "text", t.fullText))
	t.send(emit, "response.content_part.done", obj("item_id", t.msgID, "output_index", 0, "content_index", 0,
		"part", obj("type", "output_text", "text", t.fullText, "annotations", raw("[]"))))
	t.send(emit, "response.output_item.done", obj("output_index", 0, "item", t.messageItem("completed", true)))
	for _, a := range t.tools {
		if a == nil {
			continue
		}
		t.send(emit, "response.function_call_arguments.done", obj("item_id", a.callID, "output_index", a.outputIndex, "name", a.name, "arguments", a.args))
		t.send(emit, "response.output_item.done", obj("output_index", a.outputIndex, "item", a.item("completed")))
	}
	switch {
	case t.hasErr:
		t.failed(emit, t.upstreamError)
		return
	case failMessage != "":
		t.failed(emit, failMessage)
		return
	case !t.sawDone && !t.sawFinish:
		// A truncated stream must not become a successful turn the client would persist.
		t.failed(emit, msgNoCompletion)
		return
	}
	// output sorted by output_index: the message at 0, then reasoning / tool items in open order.
	items := make([]*jsonedit.Obj, t.nextOutputIdx)
	items[0] = t.messageItem("completed", true)
	if t.reasoningOn {
		items[t.rsnIndex] = t.reasoningItem(true)
	}
	for _, a := range t.tools {
		if a != nil {
			items[a.outputIndex] = a.item("completed")
		}
	}
	out := make([]*jsonedit.Obj, 0, len(items))
	for _, it := range items {
		if it != nil {
			out = append(out, it)
		}
	}
	t.send(emit, "response.completed", obj("response", obj("id", t.respID, "object", "response", "created_at", t.createdAt,
		"model", t.model, "status", "completed", "output", arr(out...), "parallel_tool_calls", true, "tool_choice", "auto",
		"tools", raw("[]"), "usage", zeroUsage())))
	emit([]byte(DoneFrame))
}

func (t *ChatToResponses) failed(emit func([]byte), message string) {
	t.send(emit, "response.failed", obj("response", obj("id", t.respID, "object", "response", "created_at", t.createdAt,
		"model", t.model, "status", "failed", "error", obj("code", "upstream_error", "message", truncRunes(message, errMessageLimit)))))
	emit([]byte(DoneFrame))
}
