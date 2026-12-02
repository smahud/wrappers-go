// Parity: openrouter/src/main.py:3047-3420 | STREAMING-031, STREAMING-042, STREAMING-043, STREAMING-044, CONTRACT-019
package msgstream

import (
	"strconv"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/translate/messages"
)

// orFinishToStop is the OpenRouter stop_reason map: no function_call entry (it maps to end_turn there).
var orFinishToStop = map[string]string{
	"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use", "content_filter": "refusal",
}

// orState is _translate_openai_stream_to_anthropic. Observed behaviour kept on purpose: block_index only advances when
// a block is closed to make room for the next one (the open text/thinking block owns the current index), the
// finish_reason is only recorded (the stream continues to [DONE]/EOF) and message_start carries a two-field usage.
type orState struct {
	model           string
	msgID           string
	started         bool
	blockOpen       bool
	blockIndex      int
	textStarted     bool
	thinkingStarted bool
	thinkingIndex   int
	toolBlocks      map[string]int
	openTools       []int
	finishReason    raw
	inputTokens     raw
	outputTokens    raw
	upstreamErr     string
	hasErr          bool
	think           *messages.ThinkTagStreamFilter
}

func newORState(model string, clk Clock) *orState {
	return &orState{
		model: model, msgID: "msg_" + strconv.FormatInt(clk.millis(), 10), toolBlocks: map[string]int{},
		inputTokens: raw("0"), outputTokens: raw("0"), think: messages.NewThinkTagStreamFilter(),
	}
}

func (s *orState) start(e *emitter) {
	if s.started {
		return
	}
	s.started = true
	e.event("message_start", obj("type", "message_start", "message", obj(
		"id", s.msgID, "type", "message", "role", "assistant", "model", s.model, "content", []any{},
		"stop_reason", nil, "stop_sequence", nil, "usage", obj("input_tokens", 0, "output_tokens", 0))))
}

// openThinking is the shared "thinking not started yet" prologue: close only an open TEXT block, give the thinking
// block the next index.
func (s *orState) openThinking(e *emitter) {
	if s.thinkingStarted {
		return
	}
	if s.blockOpen && s.textStarted {
		e.event("content_block_stop", evBlockStop(s.blockIndex))
		s.blockIndex++
		s.textStarted = false
		s.blockOpen = false
	}
	s.thinkingIndex = s.blockIndex
	e.event("content_block_start", evBlockStart(s.thinkingIndex, obj("type", "thinking", "thinking", "")))
	s.thinkingStarted = true
	s.blockOpen = true
	s.blockIndex++
}

func (s *orState) closeThinking(e *emitter) {
	e.event("content_block_delta", messages.SignatureDeltaEvent(s.thinkingIndex))
	e.event("content_block_stop", evBlockStop(s.thinkingIndex))
	s.thinkingStarted = false
	s.blockOpen = false
}

// emitFiltered is _emit_filtered: think-tag filter pieces with the R-02 block lifecycle.
func (s *orState) emitFiltered(ps []messages.Piece, e *emitter) {
	for _, p := range ps {
		if p.Text == "" {
			continue
		}
		if p.Kind == messages.Thinking {
			s.openThinking(e)
			e.event("content_block_delta", evThinkingDelta(s.thinkingIndex, p.Text))
			continue
		}
		if pyStrip(p.Text) == "" && !s.textStarted {
			continue
		}
		if !s.textStarted {
			if s.blockOpen && s.thinkingStarted {
				s.closeThinking(e)
			}
			e.event("content_block_start", evBlockStart(s.blockIndex, obj("type", "text", "text", "")))
			s.textStarted = true
			s.blockOpen = true
		}
		e.event("content_block_delta", evTextDelta(s.blockIndex, p.Text))
	}
}

// chunk handles one parsed data object. It returns done=true when the frame ended the loop (an upstream error).
func (s *orState) chunk(data *jsonedit.Obj, e *emitter) (done bool, err error) {
	if errRaw, ok := data.Get("error"); ok && (kindOf(raw(errRaw)) == kObj || kindOf(raw(errRaw)) == kStr) {
		msg, _ := errorParts(raw(errRaw), "type")
		s.upstreamErr = errMessageOrDefault(msg)
		s.hasErr = true
		return true, nil
	}
	if obj, _ := data.Str("object"); obj != "chat.completion.chunk" {
		return false, nil
	}
	choices, ok := data.Get("choices")
	if !ok || !truthy(raw(choices)) {
		return false, nil
	}
	els, ok := arrElems(raw(choices))
	if !ok || len(els) == 0 {
		return false, nil
	}
	choice, ok := parseObj(els[0])
	if !ok {
		return false, attrError(els[0])
	}
	dr, has := choice.Get("delta")
	if !has {
		dr = raw("{}")
	}
	delta, ok := parseObj(raw(dr))
	if !ok {
		return false, attrError(raw(dr))
	}
	if uc, ok := getTruthy(data, "usage"); ok {
		u, ok := parseObj(uc)
		if !ok {
			return false, attrError(uc)
		}
		if r, ok := u.Get("prompt_tokens"); ok {
			s.inputTokens = raw(r)
		}
		if r, ok := u.Get("completion_tokens"); ok {
			s.outputTokens = raw(r)
		}
	}

	// reasoning: reasoning_content when it is a string, else reasoning when it is a string, else ''
	reason := ""
	if r, ok := delta.Get("reasoning_content"); ok {
		if str, ok := decodeStr(raw(r)); ok {
			reason = str
		} else if r2, ok := delta.Get("reasoning"); ok {
			reason, _ = decodeStr(raw(r2))
		}
	} else if r2, ok := delta.Get("reasoning"); ok {
		reason, _ = decodeStr(raw(r2))
	}
	if reason != "" {
		s.openThinking(e)
		e.event("content_block_delta", evThinkingDelta(s.thinkingIndex, reason))
	}

	if c, ok := getTruthy(delta, "content"); ok {
		if str, ok := decodeStr(c); ok {
			s.emitFiltered(s.think.Feed(str), e)
		}
	}

	if tcr, ok := getTruthy(delta, "tool_calls"); ok {
		tcs, _ := arrElems(tcr)
		for _, tcRaw := range tcs {
			tc, ok := parseObj(tcRaw)
			if !ok {
				continue
			}
			oi, has := tc.Get("index")
			if !has {
				oi = raw("0")
			}
			key := string(oi)
			fn, err := orEmptyObj(tc, "function")
			if err != nil {
				return false, err
			}
			if _, seen := s.toolBlocks[key]; !seen {
				s.emitFiltered(s.think.FlushToolBoundary(), e)
				if s.blockOpen && s.textStarted {
					e.event("content_block_stop", evBlockStop(s.blockIndex))
					s.blockIndex++
					s.textStarted = false
					s.blockOpen = false
				} else if s.blockOpen && s.thinkingStarted {
					s.closeThinking(e)
				}
				s.toolBlocks[key] = s.blockIndex
				s.openTools = append(s.openTools, s.blockIndex)
				var tid raw
				if r, ok := getTruthy(tc, "id"); ok {
					tid = r
				} else {
					tid = strRaw("toolu_" + strconv.Itoa(s.blockIndex))
				}
				name := raw(strRaw(""))
				if r, ok := getTruthy(fn, "name"); ok {
					name = r
				}
				e.event("content_block_start", evBlockStart(s.blockIndex, obj("type", "tool_use", "id", tid, "name", name, "input", jsonedit.NewObj())))
				s.blockOpen = true
				s.blockIndex++
			}
			if args, ok := getTruthy(fn, "arguments"); ok {
				e.event("content_block_delta", evInputJSONDelta(s.toolBlocks[key], args))
			}
		}
	}

	if fr, ok := getTruthy(choice, "finish_reason"); ok {
		s.finishReason = fr
	}
	return false, nil
}

// closeOpen closes the open text/thinking block and then every open tool block, lowest index first.
func (s *orState) closeOpen(e *emitter) {
	if s.blockOpen && s.textStarted {
		e.event("content_block_stop", evBlockStop(s.blockIndex))
		s.textStarted = false
	}
	if s.blockOpen && s.thinkingStarted {
		s.closeThinking(e)
	}
	for _, ti := range s.openTools {
		e.event("content_block_stop", evBlockStop(ti))
	}
	s.openTools = s.openTools[:0]
	s.blockOpen = false
}

// finish is the loop epilogue: filter flush, block closure, then the error event (terminal, no message_delta/stop) or
// the success terminal message_delta + message_stop.
func (s *orState) finish(e *emitter) {
	s.start(e)
	s.emitFiltered(s.think.Close(), e)
	s.closeOpen(e)
	if s.hasErr {
		e.event("error", evError(strRaw("api_error"), truncRunes(s.upstreamErr, 2000)))
		return
	}
	stop := "end_turn"
	if name, ok := decodeStr(s.finishReason); ok {
		if m, ok := orFinishToStop[name]; ok {
			stop = m
		}
	}
	e.event("message_delta", obj("type", "message_delta", "delta", obj("stop_reason", stop, "stop_sequence", nil),
		"usage", obj("input_tokens", s.inputTokens, "output_tokens", s.outputTokens)))
	e.event("message_stop", evStop())
}

// failure is the `except Exception` path: close the blocks (no filter flush) and emit the error event; never a
// message_stop.
func (s *orState) failure(msg string, e *emitter) {
	s.start(e)
	s.closeOpen(e)
	e.event("error", evError(strRaw("api_error"), "upstream stream error: "+truncRunes(msg, 2000)))
}
