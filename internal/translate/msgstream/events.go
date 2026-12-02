// Parity: common/translations/anthropic_stream.py:62-65; nvidia-python/src/anthropic_compat.py:63-64; nous/src/main.py:4046; openrouter/src/main.py:3062-3066 | TRANSLATIONS-030, STREAMING-044
package msgstream

import (
	"strconv"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Style selects the family of the Python reference a Chat -> Anthropic translator reproduces. The four state machines
// are observably different (STREAMING-021..031, 043, 044) and a drop-in must reproduce each of them.
type Style int

const (
	// StyleShared is common.translations.anthropic_stream.AnthropicStreamState (TRANSLATIONS-030, CONTRACT-016/017):
	// the reference machine, exported and tested but not wired to an active wrapper. ensure_ascii=False frames.
	StyleShared Style = iota
	// StyleNvidia is nvidia-python anthropic_compat.stream_openai_to_anthropic (TRANSLATIONS-024/025, STREAMING-021..025):
	// message_start first, think-tag filter, DSML, estimates, ensure_ascii=True frames.
	StyleNvidia
	// StyleNous is nous AnthropicStreamState + stream_with_heartbeat (STREAMING-028): dict events, no post-finish guard,
	// usage only from the finish chunk, ensure_ascii=True frames.
	StyleNous
	// StyleOpenRouter is openrouter _translate_openai_stream_to_anthropic (STREAMING-031): message_start first with a
	// two-field usage, only chat.completion.chunk objects, finish_reason recorded until [DONE]/EOF, ensure_ascii=False.
	StyleOpenRouter
)

func (s Style) String() string {
	switch s {
	case StyleShared:
		return "shared"
	case StyleNvidia:
		return "nvidia"
	case StyleNous:
		return "nous"
	case StyleOpenRouter:
		return "openrouter"
	}
	return "style(" + strconv.Itoa(int(s)) + ")"
}

// profile is the json.dumps flavour the family serialises its frames with.
func (s Style) profile() jsonedit.Profile {
	switch s {
	case StyleNvidia, StyleNous:
		return jsonedit.PyDefault // json.dumps(data): ensure_ascii=True
	}
	return jsonedit.SSEData // json.dumps(data, ensure_ascii=False)
}

// Clock holds the only sources of time in the package (message ids, tool-id fallbacks, `created`). Tests replace
// them; production callers leave the zero value, which means the wall clock.
type Clock struct {
	NowMillis func() int64
	NowUnix   func() int64
	// RandHex8 returns 8 random hex digits (the chatcmpl id suffix).
	RandHex8 func() string
}

func (c Clock) millis() int64 {
	if c.NowMillis != nil {
		return c.NowMillis()
	}
	return time.Now().UnixNano() / int64(time.Millisecond)
}

func (c Clock) unix() int64 {
	if c.NowUnix != nil {
		return c.NowUnix()
	}
	return time.Now().Unix()
}

// emitter renders events and hands them to the pump callback. One emit call per event (the pump flushes after each).
type emitter struct {
	out  func([]byte)
	prof jsonedit.Profile
}

func (e *emitter) send(b []byte) {
	if e.out != nil {
		e.out(b)
	}
}

// event writes "event: <name>\ndata: <json>\n\n".
func (e *emitter) event(name string, o *jsonedit.Obj) {
	data, err := o.Encode(e.prof)
	if err != nil {
		data = o.Bytes()
	}
	b := make([]byte, 0, len(name)+len(data)+16)
	b = append(b, "event: "...)
	b = append(b, name...)
	b = append(b, "\ndata: "...)
	b = append(b, data...)
	b = append(b, '\n', '\n')
	e.send(b)
}

// data writes "data: <json>\n\n" (OpenAI chat dialect, no event line).
func (e *emitter) data(o *jsonedit.Obj) {
	data, err := o.Encode(e.prof)
	if err != nil {
		data = o.Bytes()
	}
	b := make([]byte, 0, len(data)+8)
	b = append(b, "data: "...)
	b = append(b, data...)
	b = append(b, '\n', '\n')
	e.send(b)
}

// obj builds an ordered object from alternating key/value arguments. Values may be string, int, int64, bool, nil, raw,
// *jsonedit.Obj and []any; keys are always strings. It panics on a malformed call (a programming error).
func obj(kv ...any) *jsonedit.Obj {
	o := jsonedit.NewObj()
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i].(string)
		switch v := kv[i+1].(type) {
		case raw:
			o.SetRaw(k, v)
		default:
			if err := o.Set(k, v); err != nil {
				o.SetRaw(k, raw("null"))
			}
		}
	}
	return o
}

// ---- Anthropic event builders shared by the four machines (key order is the Python dict insertion order) ----

func evBlockStart(index int, block *jsonedit.Obj) *jsonedit.Obj {
	return obj("type", "content_block_start", "index", index, "content_block", block)
}

func evBlockStop(index int) *jsonedit.Obj {
	return obj("type", "content_block_stop", "index", index)
}

func evBlockDelta(index int, delta *jsonedit.Obj) *jsonedit.Obj {
	return obj("type", "content_block_delta", "index", index, "delta", delta)
}

func evTextDelta(index int, text string) *jsonedit.Obj {
	return evBlockDelta(index, obj("type", "text_delta", "text", text))
}

func evThinkingDelta(index int, text string) *jsonedit.Obj {
	return evBlockDelta(index, obj("type", "thinking_delta", "thinking", text))
}

func evInputJSONDelta(index int, partial raw) *jsonedit.Obj {
	return evBlockDelta(index, obj("type", "input_json_delta", "partial_json", partial))
}

func evStop() *jsonedit.Obj { return obj("type", "message_stop") }

func evError(etype raw, message string) *jsonedit.Obj {
	return obj("type", "error", "error", obj("type", etype, "message", message))
}

// closeEvent is a (event name, payload) pair; machines build their output as a list when ordering matters.
type closeEvent struct {
	name string
	obj  *jsonedit.Obj
}
