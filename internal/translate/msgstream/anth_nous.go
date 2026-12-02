// Parity: nous/src/main.py:1950-2245,4038-4046 | STREAMING-028, STREAMING-043, STREAMING-044, STREAMING-042, TRANSLATIONS-030
package msgstream

import (
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/translate/messages"
)

// nousState is nous AnthropicStreamState (STREAMING-028). Notable observed behaviour, kept on purpose:
//   - translate_chunk has no `finished` guard, so a chunk after finish_reason is still translated;
//   - usage is read ONLY from the finish chunk (late usage chunks are not retained);
//   - content containing "DSML" is dropped instead of being parsed;
//   - an error frame sets finished but does not stop the stream (the state has no upstream_error attribute).
type nousState struct {
	model        string
	index        int
	started      bool
	currentBlock string
	toolMap      map[string]int
	openTools    []int
	finished     bool
	msgID        string
	think        *messages.ThinkTagStreamFilter
}

func newNousState(model string, clk Clock) *nousState {
	return &nousState{
		model: model, index: -1, toolMap: map[string]int{},
		msgID: "msg_" + strconv.FormatInt(clk.millis(), 10), think: messages.NewThinkTagStreamFilter(),
	}
}

// usage is _usage(raw): prompt_tokens|input_tokens, completion_tokens|output_tokens and the cache fields, each `or 0`.
func nousUsage(u *jsonedit.Obj) *jsonedit.Obj {
	pick := func(a, b string) raw {
		if u == nil {
			return raw("0")
		}
		if r, ok := u.Get(a); ok {
			return orZero(raw(r), true)
		}
		r, ok := u.Get(b)
		return orZero(raw(r), ok)
	}
	one := func(k string) raw {
		if u == nil {
			return raw("0")
		}
		r, ok := u.Get(k)
		return orZero(raw(r), ok)
	}
	return obj("input_tokens", pick("prompt_tokens", "input_tokens"), "output_tokens", pick("completion_tokens", "output_tokens"),
		"cache_creation_input_tokens", one("cache_creation_input_tokens"), "cache_read_input_tokens", one("cache_read_input_tokens"))
}

func (s *nousState) startEvent(e *emitter) {
	if s.started {
		return
	}
	s.started = true
	e.event("message_start", obj("type", "message_start", "message", obj(
		"id", s.msgID, "type", "message", "role", "assistant", "model", s.model,
		"content", []any{}, "stop_reason", nil, "stop_sequence", nil, "usage", nousUsage(nil))))
}

func (s *nousState) closeTools(e *emitter) {
	for _, ti := range s.openTools {
		e.event("content_block_stop", evBlockStop(ti))
	}
	s.openTools = s.openTools[:0]
}

// closeText closes the open text/thinking block at the current index (signature first for thinking).
func (s *nousState) closeText(e *emitter) {
	if s.currentBlock != "" && s.currentBlock != "tool_use" {
		if s.currentBlock == "thinking" {
			e.event("content_block_delta", messages.SignatureDeltaEvent(s.index))
		}
		e.event("content_block_stop", evBlockStop(s.index))
	}
}

// openBlock is the shared prologue of _emit_thinking_block/_emit_text_block: when the current block differs, close
// every open tool block, then the text/thinking block, and open the new one.
func (s *nousState) openBlock(kind string, e *emitter) {
	if s.currentBlock == kind {
		return
	}
	s.closeTools(e)
	s.closeText(e)
	s.index++
	var blk *jsonedit.Obj
	if kind == "thinking" {
		blk = obj("type", "thinking", "thinking", "")
	} else {
		blk = obj("type", "text", "text", "")
	}
	e.event("content_block_start", evBlockStart(s.index, blk))
	s.currentBlock = kind
}

func (s *nousState) emitThinking(piece string, e *emitter) {
	s.openBlock("thinking", e)
	e.event("content_block_delta", evThinkingDelta(s.index, piece))
}

func (s *nousState) emitText(piece string, e *emitter) {
	s.openBlock("text", e)
	e.event("content_block_delta", evTextDelta(s.index, piece))
}

// emitPieces replays filter pieces. wsGuard mirrors the two Python variants: during feed a whitespace-only text piece
// never opens a text block; at the tool boundary / close it is emitted when `piece.strip()` or a text block is open
// (the two expressions are equivalent: strip-empty and no text block means skip).
func (s *nousState) emitPieces(ps []messages.Piece, e *emitter) {
	for _, p := range ps {
		if p.Text == "" {
			continue
		}
		if p.Kind == messages.Thinking {
			s.emitThinking(p.Text, e)
			continue
		}
		if pyStrip(p.Text) == "" && s.currentBlock != "text" {
			continue
		}
		s.emitText(p.Text, e)
	}
}

// chunk is translate_chunk. A nil chunk stands for a JSON value that is not an object (handled by the caller).
func (s *nousState) chunk(c *jsonedit.Obj, e *emitter) error {
	s.startEvent(e)

	if errRaw, ok := getNotNull(c, "error"); ok && !c.Has("choices") {
		msg, etype := errorParts(errRaw, "type")
		s.closeTools(e)
		s.closeText(e)
		s.currentBlock = ""
		e.event("error", evError(etype, truncRunes(pyStr(msg), 2000)))
		s.finished = true
		return nil
	}
	if !c.Has("choices") {
		return nil
	}
	ch, err := firstChoice(c)
	if err != nil {
		return err
	}
	delta, err := orEmptyObj(ch, "delta")
	if err != nil {
		return err
	}

	if reason, ok := reasoningStr(delta); ok {
		s.openBlock("thinking", e)
		e.event("content_block_delta", evThinkingDelta(s.index, reason))
	}

	// DSML-looking content is dropped, never emitted as text.
	content, hasContent := getStr(delta, "content")
	if hasContent && strings.Contains(strings.ReplaceAll(content, "｜", "|"), "DSML") {
		hasContent = false
	}
	if hasContent {
		s.emitPieces(s.think.Feed(content), e)
	}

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
				s.emitPieces(s.think.FlushToolBoundary(), e)
				if s.currentBlock != "" && s.currentBlock != "tool_use" {
					s.closeText(e)
					s.currentBlock = ""
				}
				s.index++
				s.toolMap[key] = s.index
				s.openTools = append(s.openTools, s.index)
				var tid raw
				if r, ok := getTruthy(tc, "id"); ok {
					tid = r
				} else {
					tid = strRaw("toolu_" + strconv.Itoa(s.index))
				}
				name := raw(strRaw(""))
				if r, ok := getTruthy(fn, "name"); ok {
					name = r
				}
				e.event("content_block_start", evBlockStart(s.index, obj("type", "tool_use", "id", tid, "name", name, "input", jsonedit.NewObj())))
				s.currentBlock = "tool_use"
			}
			tidx := s.toolMap[key]
			if args, ok := fn.Get("arguments"); ok && kindOf(raw(args)) != kNull {
				var partial raw
				if truthy(raw(args)) {
					partial = raw(args)
				} else {
					partial = strRaw("")
				}
				e.event("content_block_delta", evInputJSONDelta(tidx, partial))
			}
		}
	}

	if fr, ok := getTruthy(ch, "finish_reason"); ok && !s.finished {
		s.finished = true
		s.emitPieces(s.think.Close(), e)
		s.closeTools(e)
		s.closeText(e)
		stop := "end_turn"
		if name, ok := decodeStr(fr); ok {
			if m, ok := sharedFinishToStop[name]; ok {
				stop = m
			}
		}
		cu, _ := orEmptyObj(c, "usage")
		e.event("message_delta", obj("type", "message_delta", "delta", obj("stop_reason", stop, "stop_sequence", nil), "usage", nousUsage(cu)))
		e.event("message_stop", evStop())
		s.currentBlock = ""
	}
	return nil
}

// done is state.done(): terminal events when the stream ended (or [DONE] arrived) without a finish_reason.
func (s *nousState) done(e *emitter) {
	if s.finished {
		return
	}
	s.startEvent(e)
	s.emitPieces(s.think.Close(), e)
	wasInTool := s.currentBlock == "tool_use" || len(s.openTools) > 0
	s.closeTools(e)
	s.closeText(e)
	s.currentBlock = ""
	stop := "end_turn"
	if len(s.toolMap) > 0 && wasInTool {
		stop = "tool_use"
	}
	e.event("message_delta", obj("type", "message_delta", "delta", obj("stop_reason", stop, "stop_sequence", nil), "usage", nousUsage(nil)))
	e.event("message_stop", evStop())
	s.finished = true
}
