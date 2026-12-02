// Parity: nvidia-python/src/anthropic_compat.py:697-1308 | TRANSLATIONS-024, TRANSLATIONS-025, STREAMING-021, STREAMING-022, STREAMING-023, STREAMING-024, STREAMING-025, STREAMING-042, STREAMING-043, STREAMING-044
package msgstream

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/translate/messages"
)

// nvFinishToStop is NVIDIA's _FINISH_TO_STOP: function_call is NOT mapped (it falls to end_turn, unlike the shared
// machine), and the final stop_reason is never promoted to tool_use (see finish).
var nvFinishToStop = map[string]string{
	"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use", "content_filter": "refusal",
}

const syntheticThinkingText = "[Reasoning not supported by this model; responding directly.]"

const pySpaceClass = `[\t\n\v\f\r \x1c-\x1f\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]`

var (
	dsmlInvokeRe = regexp.MustCompile(`\|DSML\|invoke` + pySpaceClass + `+name="([^"]+)"[^>]*>([\s\S]*?)</\|DSML\|invoke>`)
	dsmlParamRe  = regexp.MustCompile(`\|DSML\|parameter` + pySpaceClass + `+name="([^"]+)"[^>]*>([\s\S]*?)</\|DSML\|parameter>`)
	dsmlEndRe    = regexp.MustCompile(`</\|DSML\|tool_calls>`)
	dsmlStartRe  = regexp.MustCompile(`\|DSML\|tool_calls>`)
)

// nvState is stream_openai_to_anthropic. The variable names follow the Python closure state one to one.
type nvState struct {
	model          string
	msgID          string
	inputTokens    int64
	expectThinking bool
	synthetic      bool
	clk            Clock

	started        bool
	textIndex      int // -1 = None
	thinkingIndex  int
	openIdx        int
	toolMap        map[string]int
	toolIdx        []int // values of toolMap, ascending
	nextIndex      int
	sentTextOrTool bool
	finalStop      string
	usage          *jsonedit.Obj // last non-empty upstream usage object
	inDSML         bool
	dsmlBuf        []rune
	generatedChars int
	realThinking   bool
	synthThinking  bool
	errored        bool
	explicitErr    bool
	errMsg         string
	think          *messages.ThinkTagStreamFilter
	finished       bool
}

func newNvState(model, requestID string, inputTokens int64, expectThinking, synthetic bool, clk Clock) *nvState {
	id := "msg_" + strconv.FormatInt(clk.millis(), 10)
	if requestID != "" {
		id = "msg_" + requestID
	}
	return &nvState{
		model: model, msgID: id, inputTokens: inputTokens, expectThinking: expectThinking, synthetic: synthetic, clk: clk,
		textIndex: -1, thinkingIndex: -1, openIdx: -1, toolMap: map[string]int{}, finalStop: "end_turn",
		think: messages.NewThinkTagStreamFilter(),
	}
}

func (s *nvState) start(e *emitter) {
	if s.started {
		return
	}
	s.started = true
	usage := obj("input_tokens", s.inputTokens, "output_tokens", 0, "cache_creation_input_tokens", 0, "cache_read_input_tokens", 0)
	e.event("message_start", obj("type", "message_start", "message", obj(
		"id", s.msgID, "type", "message", "role", "assistant", "model", s.model, "content", []any{},
		"stop_reason", nil, "stop_sequence", nil, "usage", usage)))
}

func (s *nvState) isToolIdx(i int) bool {
	for _, v := range s.toolIdx {
		if v == i {
			return true
		}
	}
	return false
}

// stopOpen closes the open TEXT/THINKING block only (R-02: tool blocks stay open concurrently).
func (s *nvState) stopOpen(e *emitter) {
	if s.openIdx < 0 || s.isToolIdx(s.openIdx) {
		return
	}
	if s.openIdx == s.thinkingIndex {
		e.event("content_block_delta", messages.SignatureDeltaEvent(s.openIdx))
	}
	e.event("content_block_stop", evBlockStop(s.openIdx))
	if s.openIdx == s.textIndex {
		s.textIndex = -1
	}
	if s.openIdx == s.thinkingIndex {
		s.thinkingIndex = -1
	}
	s.openIdx = -1
}

// stopAllTools closes every open tool_use block, lowest index first, and forgets them (tool_map.clear()).
func (s *nvState) stopAllTools(e *emitter) {
	for _, ai := range s.toolIdx {
		e.event("content_block_stop", evBlockStop(ai))
		if s.openIdx == ai {
			s.openIdx = -1
		}
	}
	s.toolIdx = s.toolIdx[:0]
	s.toolMap = map[string]int{}
}

func (s *nvState) maybeSynthetic(e *emitter) {
	if s.expectThinking && !s.realThinking && !s.synthThinking {
		s.emitSyntheticThinking(e)
	}
}

func (s *nvState) emitSyntheticThinking(e *emitter) {
	if s.synthThinking || s.realThinking {
		return
	}
	if !s.synthetic { // V25: synthetic thinking is opt-in (WRAPPER_SYNTHETIC_THINKING)
		return
	}
	s.synthThinking = true
	s.stopOpen(e)
	s.thinkingIndex = s.nextIndex
	s.openIdx = s.thinkingIndex
	s.nextIndex++
	e.event("content_block_start", evBlockStart(s.thinkingIndex, obj("type", "thinking", "thinking", "")))
	e.event("content_block_delta", evThinkingDelta(s.thinkingIndex, syntheticThinkingText))
	e.event("content_block_delta", messages.SignatureDeltaEvent(s.thinkingIndex))
	e.event("content_block_stop", evBlockStop(s.thinkingIndex))
	if s.openIdx == s.thinkingIndex {
		s.openIdx = -1
		s.thinkingIndex = -1
	}
}

func (s *nvState) emitText(text string, e *emitter) {
	s.maybeSynthetic(e)
	if s.textIndex < 0 {
		s.stopOpen(e)
		s.textIndex = s.nextIndex
		s.openIdx = s.textIndex
		s.nextIndex++
		s.sentTextOrTool = true
		e.event("content_block_start", evBlockStart(s.textIndex, obj("type", "text", "text", "")))
	}
	e.event("content_block_delta", evTextDelta(s.textIndex, text))
}

func (s *nvState) emitThinkingStart(e *emitter) {
	if s.thinkingIndex >= 0 {
		return
	}
	s.stopOpen(e)
	s.thinkingIndex = s.nextIndex
	s.openIdx = s.thinkingIndex
	s.nextIndex++
	s.realThinking = true
	e.event("content_block_start", evBlockStart(s.thinkingIndex, obj("type", "thinking", "thinking", "")))
}

func (s *nvState) emitThinkingDelta(text string, e *emitter) {
	s.emitThinkingStart(e)
	e.event("content_block_delta", evThinkingDelta(s.thinkingIndex, text))
}

// emitPieces replays think-filter pieces. During feed (guardTail=false) a whitespace-only text piece never opens a
// text block; at a tool boundary / close it is emitted when it has content or a text block is open.
func (s *nvState) emitPieces(ps []messages.Piece, e *emitter) {
	for _, p := range ps {
		if p.Text == "" {
			continue
		}
		if p.Kind == messages.Thinking {
			s.emitThinkingDelta(p.Text, e)
			continue
		}
		if pyStrip(p.Text) == "" && s.textIndex < 0 {
			continue
		}
		s.emitText(p.Text, e)
	}
}

func (s *nvState) toolID(ai int) string {
	return fmt.Sprintf("toolu_%d_%04x_%d", s.clk.millis(), hash4(strconv.Itoa(ai)), ai)
}

// hash4 stands in for Python's per-process-random `hash(x) % 10000` (ids only need to be unique-looking).
func hash4(name string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(name); i++ {
		h ^= uint32(name[i])
		h *= 16777619
	}
	return h % 10000
}

func normalizeDSML(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "｜", "|"), "<|DSML|", "|DSML|")
}

func sliceRunes(r []rune, from int) []rune {
	if from <= 0 {
		return r
	}
	if from >= len(r) {
		return nil
	}
	return r[from:]
}

func runeOffset(s string, byteOff int) int { return utf8.RuneCountInString(s[:byteOff]) }

// processDSML is process_dsml. Offsets found in the normalised buffer are applied to the raw buffer in code points,
// exactly as the reference does (normalising "<|DSML|" drops one character, so the leftover can begin with a stray
// character of the markup; kept on purpose).
func (s *nvState) processDSML(chunk string, e *emitter) {
	s.dsmlBuf = append(s.dsmlBuf, []rune(chunk)...)
	for {
		normalized := normalizeDSML(string(s.dsmlBuf))
		if m := dsmlInvokeRe.FindStringSubmatchIndex(normalized); m != nil {
			toolName := normalized[m[2]:m[3]]
			inner := normalized[m[4]:m[5]]
			pairEnd := runeOffset(normalized, m[1])
			ai := s.nextIndex
			toolID := fmt.Sprintf("toolu_dsml_%d_%04x_%d", s.clk.millis(), hash4(toolName), ai)
			s.maybeSynthetic(e)
			s.sentTextOrTool = true
			s.stopOpen(e)
			s.openIdx = ai
			s.nextIndex++
			e.event("content_block_start", evBlockStart(ai, obj("type", "tool_use", "id", toolID, "name", toolName, "input", jsonedit.NewObj())))

			params := jsonedit.NewObj()
			for _, pm := range dsmlParamRe.FindAllStringSubmatch(inner, -1) {
				_ = params.Set(pm[1], pm[2])
			}
			partial, err := params.Encode(jsonedit.PyDefault)
			if err != nil {
				partial = params.Bytes()
			}
			e.event("content_block_delta", evInputJSONDelta(ai, raw(strRawJSON(string(partial)))))
			e.event("content_block_stop", evBlockStop(ai))
			if s.openIdx == ai {
				s.openIdx = -1
			}
			s.dsmlBuf = sliceRunes(s.dsmlBuf, pairEnd)
			continue
		}
		if m := dsmlEndRe.FindStringIndex(normalized); m != nil {
			matchIdx := runeOffset(normalized, m[0])
			tagLen := utf8.RuneCountInString(normalized[m[0]:m[1]])
			s.inDSML = false
			after := sliceRunes(s.dsmlBuf, matchIdx+tagLen)
			s.dsmlBuf = nil
			if len(after) > 0 {
				s.parseAndEmit(string(after), false, e)
			}
			continue
		}
		if m := dsmlStartRe.FindStringIndex(normalized); m != nil {
			s.inDSML = true
			s.dsmlBuf = sliceRunes(s.dsmlBuf, runeOffset(normalized, m[1]))
			continue
		}
		break
	}
}

// strRawJSON encodes s as a JSON string value.
func strRawJSON(s string) string { return string(strRaw(s)) }

// emitFilteredContent is _emit_filtered_content.
func (s *nvState) emitFilteredContent(text string, e *emitter) {
	s.emitPieces(s.think.Feed(text), e)
}

// parseAndEmit is parse_and_emit.
func (s *nvState) parseAndEmit(chunk string, isReasoning bool, e *emitter) {
	if s.inDSML {
		s.processDSML(chunk, e)
		return
	}
	if isReasoning {
		// anti-trace: reasoning_content is never marker-parsed
		s.emitThinkingDelta(chunk, e)
		return
	}
	idx := strings.Index(chunk, "<|DSML|tool_calls>")
	if idx == -1 {
		idx = strings.Index(chunk, "｜DSML｜tool_calls>")
	}
	if idx != -1 {
		before, after := chunk[:idx], chunk[idx:]
		if before != "" {
			s.emitFilteredContent(before, e)
		}
		s.inDSML = true
		s.processDSML(after, e)
		return
	}
	s.emitFilteredContent(chunk, e)
}

// chunk handles one parsed data object of the main loop (tail=false) or of the unterminated final line (tail=true: only
// the error check, reasoning, content and finish_reason are handled and exceptions are swallowed).
// stop=true means the loop ended (explicit error frame).
func (s *nvState) chunk(c *jsonedit.Obj, tail bool, e *emitter) (stop bool, err error) {
	if !tail {
		if uc, ok := getTruthy(c, "usage"); ok {
			if u, ok := parseObj(uc); ok {
				s.usage = u
			}
		}
	}
	if errRaw, ok := getNotNull(c, "error"); ok && !c.Has("choices") {
		msg, _ := errorParts(errRaw, "type")
		s.errored, s.explicitErr = true, true
		s.errMsg = errMessageOrDefault(msg)
		return true, nil
	}
	ch, err := choicesFirst(c)
	if err != nil {
		return false, err
	}
	if ch == nil {
		return false, nil
	}
	var delta *jsonedit.Obj
	if dr, has := ch.Get("delta"); has {
		d, ok := parseObj(raw(dr))
		if !ok {
			return false, attrError(raw(dr))
		}
		delta = d
	} else {
		delta = jsonedit.NewObj()
	}

	contentText := ""
	if cr, ok := getTruthy(delta, "content"); ok {
		contentText, _ = decodeStr(cr)
	}
	reasoning, hasReasoning := reasoningStr(delta)
	if hasReasoning && reasoning != "" {
		s.generatedChars += runeLen(reasoning)
		s.parseAndEmit(reasoning, true, e)
	}
	if contentText != "" {
		s.generatedChars += runeLen(contentText)
		s.parseAndEmit(contentText, false, e)
	}

	if !tail {
		if tcr, ok := getTruthy(delta, "tool_calls"); ok {
			tcs, _ := arrElems(tcr)
			for _, tcRaw := range tcs {
				tc, ok := parseObj(tcRaw)
				if !ok {
					return false, attrError(tcRaw)
				}
				oi, has := tc.Get("index")
				if !has {
					oi = raw("0")
				}
				key := string(oi)
				var fn *jsonedit.Obj
				if fr, has := tc.Get("function"); has {
					f, ok := parseObj(raw(fr))
					if !ok {
						return false, attrError(raw(fr))
					}
					fn = f
				} else {
					fn = jsonedit.NewObj()
				}
				if _, seen := s.toolMap[key]; !seen {
					s.emitPieces(s.think.FlushToolBoundary(), e)
					s.maybeSynthetic(e)
					s.stopOpen(e)
					ai := s.nextIndex
					s.toolMap[key] = ai
					s.toolIdx = append(s.toolIdx, ai)
					s.openIdx = ai
					var tid raw
					if r, ok := getTruthy(tc, "id"); ok {
						tid = r
					} else {
						tid = strRaw(s.toolID(ai))
					}
					name := raw(strRaw(""))
					if r, ok := fn.Get("name"); ok {
						name = raw(r)
					}
					s.sentTextOrTool = true
					e.event("content_block_start", evBlockStart(ai, obj("type", "tool_use", "id", tid, "name", name, "input", jsonedit.NewObj())))
					s.nextIndex++
				}
				ai := s.toolMap[key]
				if args, ok := getTruthy(fn, "arguments"); ok {
					if str, ok := decodeStr(args); ok {
						s.generatedChars += runeLen(str)
					}
					e.event("content_block_delta", evInputJSONDelta(ai, args))
				}
			}
		}
	}

	if fr, ok := getTruthy(ch, "finish_reason"); ok {
		s.finalStop = "end_turn"
		if name, ok := decodeStr(fr); ok {
			if m, ok := nvFinishToStop[name]; ok {
				s.finalStop = m
			}
		}
	}
	return false, nil
}

// closeAll is the shared closing sequence of the reference's `finally` and post-loop code: filter flush, the open
// text/thinking block, every tool block.
func (s *nvState) closeAll(e *emitter) {
	s.emitPieces(s.think.Close(), e)
	if s.openIdx >= 0 && !s.isToolIdx(s.openIdx) {
		if s.openIdx == s.thinkingIndex {
			e.event("content_block_delta", messages.SignatureDeltaEvent(s.openIdx))
		}
		e.event("content_block_stop", evBlockStop(s.openIdx))
		s.openIdx = -1
	}
	s.stopAllTools(e)
}

// finish emits the terminal sequence once: success (message_delta + message_stop), the explicit error event (nothing
// after it) or, when transport is true, the transport-failure error event followed by message_stop.
func (s *nvState) finish(e *emitter) {
	if s.finished {
		return
	}
	s.finished = true
	s.start(e)
	s.closeAll(e)
	if s.errored {
		e.event("error", evError(strRaw("api_error"), "upstream stream error: "+truncRunes(s.errMsg, 2000)))
		if !s.explicitErr {
			// abrupt transport failure: no provider error event existed to terminate the lifecycle
			e.event("message_stop", evStop())
		}
		return
	}
	if !s.sentTextOrTool {
		e.event("content_block_start", evBlockStart(s.nextIndex, obj("type", "text", "text", "")))
		e.event("content_block_stop", evBlockStop(s.nextIndex))
	}
	// NOTE: the reference's "prefer tool_use when tools were emitted" test reads tool_map after stop_all_tools() has
	// cleared it, so it can never fire: the stop_reason stays the mapped finish_reason (matrix text says otherwise;
	// the code is authoritative, design Q8).
	estimated := int64((s.generatedChars + 3) / 4)
	if estimated < 1 {
		estimated = 1
	}
	var reportedIn, reportedOut raw = intRaw(s.inputTokens), intRaw(estimated)
	cached := raw("0")
	if s.usage != nil {
		if r, ok := s.usage.Get("prompt_tokens"); ok {
			reportedIn = raw(r)
		}
		if r, ok := s.usage.Get("completion_tokens"); ok {
			reportedOut = raw(r)
		}
		if det, ok := getTruthy(s.usage, "prompt_tokens_details"); ok {
			if d, ok := parseObj(det); ok {
				if r, ok := d.Get("cached_tokens"); ok {
					cached = raw(r)
				}
			}
		}
	}
	e.event("message_delta", obj("type", "message_delta", "delta", obj("stop_reason", s.finalStop, "stop_sequence", nil),
		"usage", obj("input_tokens", reportedIn, "output_tokens", reportedOut, "cache_creation_input_tokens", 0, "cache_read_input_tokens", cached)))
	e.event("message_stop", evStop())
}

// fail is the transport-exception path (not a client disconnect).
func (s *nvState) fail(msg string, e *emitter) {
	if s.finished {
		return
	}
	s.errored, s.explicitErr = true, false
	if msg == "" {
		msg = "upstream connection error"
	}
	s.errMsg = msg
	s.finish(e)
}
