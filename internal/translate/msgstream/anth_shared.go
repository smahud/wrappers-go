// Parity: common/translations/anthropic_stream.py:46-353 | TRANSLATIONS-030, CONTRACT-016, CONTRACT-017, CONTRACT-019, STREAMING-043, STREAMING-044
package msgstream

import (
	"strconv"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/translate/messages"
)

// finishToStop is _FINISH_TO_STOP of the shared machine (B-06: strict mapping, function_call included).
var sharedFinishToStop = map[string]string{
	"stop":           "end_turn",
	"length":         "max_tokens",
	"tool_calls":     "tool_use",
	"function_call":  "tool_use",
	"content_filter": "refusal",
}

// sharedState is AnthropicStreamState: OpenAI chat chunks in, Anthropic events out.
type sharedState struct {
	model        string
	index        int
	started      bool
	currentBlock string // "" | thinking | text | tool_use
	toolMap      map[string]int
	openTools    []int // ascending: block indices only ever grow
	finished     bool
	lastUsage    *jsonedit.Obj
	dropped      int
	upstreamErr  string
	msgID        string
	warn         func(string)
}

func newSharedState(model string, clk Clock, warn func(string)) *sharedState {
	return &sharedState{
		model: model, index: -1, toolMap: map[string]int{},
		msgID: "msg_" + strconv.FormatInt(clk.millis(), 10), warn: warn,
	}
}

func (s *sharedState) startEvents(e *emitter) {
	if s.started {
		return
	}
	s.started = true
	usage := obj("input_tokens", 0, "output_tokens", 0, "cache_creation_input_tokens", 0, "cache_read_input_tokens", 0)
	e.event("message_start", obj("type", "message_start", "message", obj(
		"id", s.msgID, "type", "message", "role", "assistant", "model", s.model,
		"content", []any{}, "stop_reason", nil, "stop_sequence", nil, "usage", usage)))
}

// closeBlock closes the open text/thinking block (tool blocks are tracked in openTools). A thinking block gets its
// signature_delta first (TRANSLATIONS-029, STREAMING-054).
func (s *sharedState) closeBlock(e *emitter) {
	if s.currentBlock == "" || s.currentBlock == "tool_use" {
		return
	}
	if s.currentBlock == "thinking" {
		e.event("content_block_delta", messages.SignatureDeltaEvent(s.index))
	}
	e.event("content_block_stop", evBlockStop(s.index))
	s.currentBlock = ""
}

// closeAllToolBlocks closes every open tool_use block, lowest index first (R-02).
func (s *sharedState) closeAllToolBlocks(e *emitter) {
	for _, idx := range s.openTools {
		e.event("content_block_stop", evBlockStop(idx))
	}
	s.openTools = s.openTools[:0]
	if s.currentBlock == "tool_use" {
		s.currentBlock = ""
	}
}

func (s *sharedState) closeEverything(e *emitter) {
	s.closeBlock(e)
	s.closeAllToolBlocks(e)
}

func usageOf(chunk *jsonedit.Obj) (*jsonedit.Obj, bool) {
	r, ok := getTruthy(chunk, "usage")
	if !ok {
		return nil, false
	}
	u, ok := parseObj(r)
	if !ok {
		return jsonedit.NewObj(), true
	}
	return u, true
}

// numField is `u.get(k, 0) or 0`.
func numField(u *jsonedit.Obj, k string) raw {
	if u == nil {
		return raw("0")
	}
	r, ok := u.Get(k)
	return orZero(raw(r), ok)
}

// chunk is translate_chunk.
func (s *sharedState) chunk(c *jsonedit.Obj, e *emitter) error {
	if s.finished {
		if u, ok := usageOf(c); ok {
			s.lastUsage = u
		}
		// B-05: post-finish content is counted (and logged) instead of silently dropped.
		if ch, err := firstChoice(c); err == nil {
			if d, err := orEmptyObj(ch, "delta"); err == nil {
				_, a := getTruthy(d, "content")
				_, b := getTruthy(d, "reasoning_content")
				_, r := getTruthy(d, "reasoning")
				_, t := getTruthy(d, "tool_calls")
				if a || b || r || t {
					s.dropped++
					if s.warn != nil {
						s.warn("[anthropic_stream] dropped content chunk received AFTER finish_reason (model=" + s.model +
							", total_dropped=" + strconv.Itoa(s.dropped) + ")")
					}
				}
			}
		}
		return nil
	}
	s.startEvents(e)

	// R-03: a mid-stream {"error": ...} frame is a real terminal error event.
	if errRaw, ok := getNotNull(c, "error"); ok && !c.Has("choices") {
		msg, etype := errorParts(errRaw, "type")
		s.upstreamErr = errMessageOrDefault(msg)
		s.closeEverything(e)
		e.event("error", evError(etype, truncRunes(pyStr(msg), 2000)))
		s.finished = true
		return nil
	}
	if !c.Has("choices") {
		if u, ok := usageOf(c); ok {
			s.lastUsage = u
		}
		return nil
	}
	if u, ok := usageOf(c); ok {
		s.lastUsage = u
	}
	ch, err := firstChoice(c)
	if err != nil {
		return err
	}
	delta, err := orEmptyObj(ch, "delta")
	if err != nil {
		return err
	}

	// reasoning / thinking delta
	reason, ok := reasoningStr(delta)
	if ok {
		if s.currentBlock != "thinking" {
			s.closeEverything(e)
			s.index++
			e.event("content_block_start", evBlockStart(s.index, obj("type", "thinking", "thinking", "")))
			s.currentBlock = "thinking"
		}
		e.event("content_block_delta", evThinkingDelta(s.index, reason))
	}

	// text content delta
	if content, ok := getStr(delta, "content"); ok {
		if s.currentBlock != "text" {
			s.closeEverything(e)
			s.index++
			e.event("content_block_start", evBlockStart(s.index, obj("type", "text", "text", "")))
			s.currentBlock = "text"
		}
		e.event("content_block_delta", evTextDelta(s.index, content))
	}

	// tool calls delta
	if tcs, ok := delta.Arr("tool_calls"); ok {
		for _, tcRaw := range tcs {
			tc, ok := parseObj(raw(tcRaw))
			if !ok {
				return attrError(raw(tcRaw))
			}
			oi, has := tc.Get("index")
			if !has {
				oi = raw("0")
			}
			key := string(oi)
			fn, err := orEmptyObj(tc, "function")
			if err != nil {
				return err
			}
			if _, seen := s.toolMap[key]; !seen {
				s.closeBlock(e)
				s.index++
				s.toolMap[key] = s.index
				s.openTools = append(s.openTools, s.index)
				var tid raw
				if r, ok := getTruthy(tc, "id"); ok {
					tid = r
				} else {
					tid = strRaw("toolu_" + strconv.Itoa(s.index))
				}
				var name raw
				if r, ok := getTruthy(fn, "name"); ok {
					name = r
				} else {
					name = strRaw("")
				}
				e.event("content_block_start", evBlockStart(s.index, obj("type", "tool_use", "id", tid, "name", name, "input", jsonedit.NewObj())))
				s.currentBlock = "tool_use"
			}
			if args, ok := getTruthy(fn, "arguments"); ok {
				e.event("content_block_delta", evInputJSONDelta(s.toolMap[key], args))
			}
		}
	}

	// finish reason -> terminal events (strict mapping, once)
	if fr, ok := getTruthy(ch, "finish_reason"); ok && !s.finished {
		s.finished = true
		s.closeEverything(e)
		stop := "end_turn"
		if name, ok := decodeStr(fr); ok {
			if m, ok := sharedFinishToStop[name]; ok {
				stop = m
			}
		}
		cu, _ := usageOf(c)
		s.terminal(stop, cu, e)
	}
	return nil
}

// terminal is _terminal_events: message_delta + message_stop, emitted exactly once. The usage is the current chunk's
// when truthy, else the last one seen.
func (s *sharedState) terminal(stop string, usage *jsonedit.Obj, e *emitter) {
	u := usage
	if u == nil {
		u = s.lastUsage
	}
	e.event("message_delta", obj("type", "message_delta",
		"delta", obj("stop_reason", stop, "stop_sequence", nil),
		"usage", obj("input_tokens", numField(u, "prompt_tokens"), "output_tokens", numField(u, "completion_tokens"),
			"cache_creation_input_tokens", 0, "cache_read_input_tokens", 0)))
	e.event("message_stop", evStop())
}

// forceDone is force_done(stop): terminal events when the stream ended without a finish_reason.
func (s *sharedState) forceDone(stop string, e *emitter) {
	if s.finished {
		return
	}
	s.finished = true
	s.startEvents(e)
	wasInTool := s.currentBlock == "tool_use" || len(s.openTools) > 0
	s.closeEverything(e)
	// B-06: inferring tool_use is legitimate only here (no authoritative finish_reason) and only for an open tool block.
	if stop == "end_turn" && len(s.toolMap) > 0 && wasInTool {
		stop = "tool_use"
	}
	e.event("message_delta", obj("type", "message_delta",
		"delta", obj("stop_reason", stop, "stop_sequence", nil),
		"usage", obj("input_tokens", numField(s.lastUsage, "prompt_tokens"), "output_tokens", numField(s.lastUsage, "completion_tokens"),
			"cache_creation_input_tokens", 0, "cache_read_input_tokens", 0)))
	e.event("message_stop", evStop())
}

// errorParts evaluates `msg = err.get("message") if isinstance(err, dict) else str(err)` and
// `etype = (err.get(typeKey) if isinstance(err, dict) else None) or "api_error"`. msg is returned as a raw value
// (null when the dict has no message: Python later formats it with str(), giving "None").
func errorParts(errRaw raw, typeKey string) (msg raw, etype raw) {
	etype = strRaw("api_error")
	if d, ok := parseObj(errRaw); ok {
		if m, ok := d.Get("message"); ok {
			msg = raw(m)
		} else {
			msg = raw("null")
		}
		if t, ok := getTruthy(d, typeKey); ok {
			etype = t
		}
		return msg, etype
	}
	return strRaw(pyStr(errRaw)), etype
}

// errMessageOrDefault is `msg or "upstream error"` rendered as text.
func errMessageOrDefault(msg raw) string {
	if truthy(msg) {
		return pyStr(msg)
	}
	return "upstream error"
}
