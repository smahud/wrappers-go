// Parity: common/translations/anthropic_stream.py:46-353; nvidia-python/src/anthropic_compat.py:697-1308; nous/src/main.py:1796-1946,1950-2245; openrouter/src/main.py:3047-3420 | TRANSLATIONS-030, STREAMING-016, STREAMING-042, STREAMING-043, STREAMING-044, STREAMING-050, CONTRACT-016, CONTRACT-017, CONTRACT-019
package msgstream

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/sse"
)

// Options configures a ChatToAnthropic translator. Only Style and Model are mandatory.
type Options struct {
	Style Style
	// Model is the model name echoed in message_start (the request model, not the upstream one).
	Model string
	// RequestID, InputTokens, ExpectThinking and SyntheticThinking are NVIDIA's request-derived inputs
	// (msg_<request id>, the local input-token estimate, WRAPPER_SYNTHETIC_THINKING opt-in).
	RequestID         string
	InputTokens       int64
	ExpectThinking    bool
	SyntheticThinking bool
	// Clock replaces the wall clock (message ids, tool-id fallbacks).
	Clock Clock
	// Warn receives the shared machine's "dropped content after finish_reason" warning (the WARNING log of B-05).
	Warn func(string)
	// ErrName maps a transport error to the exception class name Nous prints in its `: upstream-error <Name>` comment.
	// The default reports TimeoutError for timeouts and ClientPayloadError otherwise.
	ErrName func(error) string
}

// Summary is what a service needs after the stream ended (the NVIDIA `capture` dict and the shared state counters).
type Summary struct {
	// Finished is true once the translator emitted its terminal (success or error).
	Finished bool
	// Errored is true when the terminal was an Anthropic error event; ErrorMessage is the upstream/transport message.
	Errored      bool
	ErrorMessage string
	// DroppedAfterFinish counts content chunks dropped after finish_reason (shared machine only).
	DroppedAfterFinish int
}

// ChatToAnthropic translates an OpenAI chat SSE stream into Anthropic Messages SSE events. It implements
// sse.Translator and owns the terminal rules of the Anthropic surface: the stream always ends with message_stop or a
// terminal error event and never contains [DONE] (STREAMING-016, CONTRACT-016).
//
// One value translates one stream and is not safe for concurrent use.
type ChatToAnthropic struct {
	o     Options
	em    emitter
	lb    lineBuf
	begun bool
	ended bool

	sh *sharedState
	nv *nvState
	no *nousState
	or *orState
}

var _ sse.Translator = (*ChatToAnthropic)(nil)

// NewChatToAnthropic returns a translator for o.Style.
func NewChatToAnthropic(o Options) *ChatToAnthropic {
	t := &ChatToAnthropic{o: o}
	t.em.prof = o.Style.profile()
	switch o.Style {
	case StyleNvidia:
		t.nv = newNvState(o.Model, o.RequestID, o.InputTokens, o.ExpectThinking, o.SyntheticThinking, o.Clock)
	case StyleNous:
		t.no = newNousState(o.Model, o.Clock)
	case StyleOpenRouter:
		t.or = newORState(o.Model, o.Clock)
	default:
		t.o.Style = StyleShared
		t.sh = newSharedState(o.Model, o.Clock, o.Warn)
	}
	return t
}

// Summary reports the outcome of the stream so far.
func (t *ChatToAnthropic) Summary() Summary {
	s := Summary{Finished: t.ended}
	switch {
	case t.nv != nil:
		s.Errored, s.ErrorMessage = t.nv.errored, t.nv.errMsg
	case t.or != nil:
		s.Errored, s.ErrorMessage = t.or.hasErr, t.or.upstreamErr
	case t.sh != nil:
		s.Errored, s.ErrorMessage, s.DroppedAfterFinish = t.sh.upstreamErr != "", t.sh.upstreamErr, t.sh.dropped
	}
	return s
}

// begin emits message_start up front for the machines whose Python generator yields it before reading the stream.
func (t *ChatToAnthropic) begin() {
	if t.begun {
		return
	}
	t.begun = true
	switch {
	case t.nv != nil:
		t.nv.start(&t.em)
	case t.or != nil:
		t.or.start(&t.em)
	}
}

// Frame consumes one scanner frame. stop=true means the translator already emitted its terminal (an upstream [DONE]
// for OpenRouter, an explicit upstream error frame for NVIDIA/OpenRouter, a Nous [DONE]); a non-nil error is a
// translation exception, for which the caller must invoke Fail.
func (t *ChatToAnthropic) Frame(f sse.Frame, emit func([]byte)) (bool, error) {
	if t.ended {
		return true, nil
	}
	t.em.out = emit
	if t.no != nil {
		return t.nousFrame(f.Raw)
	}
	t.begin()
	b := f.Raw
	if t.or != nil {
		b = normalizeCR(b)
	}
	t.lb.write(b)
	defer t.lb.compact()
	for {
		line, ok := t.lb.next()
		if !ok {
			return false, nil
		}
		stop, err := t.line(line, false)
		if stop || err != nil {
			return stop, err
		}
	}
}

// EOF ends the stream when the upstream closed without a terminator.
func (t *ChatToAnthropic) EOF(emit func([]byte)) {
	if t.ended {
		return
	}
	t.em.out = emit
	t.begin()
	switch {
	case t.sh != nil:
		if tail := strings.TrimSpace(t.lb.rest()); tail != "" {
			t.lb.write([]byte("\n"))
			t.lb.compact()
			for {
				line, ok := t.lb.next()
				if !ok {
					break
				}
				if _, err := t.line(line, true); err != nil {
					break
				}
			}
		}
		t.ended = true
		t.sh.forceDone("end_turn", &t.em)
	case t.nv != nil:
		t.nvTail()
		t.ended = true
		t.nv.finish(&t.em)
	case t.no != nil:
		t.ended = true
		t.no.done(&t.em)
	case t.or != nil:
		t.ended = true
		t.or.finish(&t.em)
	}
}

// Fail ends the stream after an idle/transport/context failure or a translation exception: the per-surface error
// terminal is emitted (see each branch for the reference behaviour).
func (t *ChatToAnthropic) Fail(cause error, emit func([]byte)) {
	if t.ended {
		return
	}
	t.ended = true
	t.em.out = emit
	t.begun = true
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	switch {
	case t.nv != nil:
		t.nv.fail(msg, &t.em)
	case t.or != nil:
		t.or.failure(msg, &t.em)
	case t.no != nil:
		// Nous finalises with the state's terminal events; a transport cause is surfaced as a comment first
		// (stream_with_heartbeat, N-05). A translation exception carries no comment.
		var pe *pyError
		if cause != nil && !errors.As(cause, &pe) && cause != context.Canceled {
			t.em.send([]byte(": upstream-error " + t.errName(cause) + "\n\n"))
		}
		t.no.done(&t.em)
	default:
		// The shared machine has no transport path in the reference (it is a library). It terminates like every
		// Anthropic stream error: blocks closed, one error event, nothing after it.
		t.sh.startEvents(&t.em)
		t.sh.closeEverything(&t.em)
		t.sh.finished = true
		t.sh.upstreamErr = errMessageOrDefault(strRaw(msg))
		t.em.event("error", evError(strRaw("api_error"), "upstream stream error: "+truncRunes(msg, 2000)))
	}
}

func (t *ChatToAnthropic) errName(err error) string {
	if t.o.ErrName != nil {
		return t.o.ErrName(err)
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) || strings.Contains(strings.ToLower(err.Error()), "timeout") {
		return "TimeoutError"
	}
	return "ClientPayloadError"
}

// line handles one complete line (tail=true: the unterminated final line at EOF, NVIDIA's reduced handler whose
// exceptions are swallowed).
func (t *ChatToAnthropic) line(line string, tail bool) (stop bool, err error) {
	trimmed := pyStrip(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return false, nil
	}
	data := pyStrip(trimmed[5:])
	switch {
	case t.or != nil:
		if data == "" {
			return false, nil
		}
		if data == "[DONE]" {
			t.ended = true
			t.or.finish(&t.em)
			return true, nil
		}
	default:
		if data == "[DONE]" {
			return false, nil
		}
	}
	obj, val, ok := parseData(data)
	if !ok {
		return false, nil
	}
	switch {
	case t.nv != nil:
		if obj == nil {
			if tail {
				return false, nil
			}
			return false, attrError(val)
		}
		stopNow, err := t.nv.chunk(obj, tail, &t.em)
		if err != nil {
			if tail {
				return false, nil
			}
			return false, err
		}
		if stopNow {
			t.ended = true
			t.nv.finish(&t.em)
			return true, nil
		}
	case t.or != nil:
		if obj == nil {
			return false, attrError(val)
		}
		done, err := t.or.chunk(obj, &t.em)
		if err != nil {
			return false, err
		}
		if done {
			t.ended = true
			t.or.finish(&t.em)
			return true, nil
		}
	default:
		return false, t.buffered(func(e *emitter) error { return t.sharedChunk(obj, e) })
	}
	return false, nil
}

// nvTail is the `if buffer:` block after the NVIDIA read loop: the unterminated last line, handled by the reduced
// handler, every exception swallowed.
func (t *ChatToAnthropic) nvTail() {
	trimmed := pyStrip(t.lb.rest())
	if !strings.HasPrefix(trimmed, "data:") {
		return
	}
	data := pyStrip(trimmed[5:])
	if data == "" || data == "[DONE]" {
		return
	}
	obj, _, ok := parseData(data)
	if !ok || obj == nil {
		return
	}
	_, _ = t.nv.chunk(obj, true, &t.em)
}

// sharedChunk is translate_chunk for a parsed value: non-dict values only start the message.
func (t *ChatToAnthropic) sharedChunk(obj *jsonedit.Obj, e *emitter) error {
	if obj == nil {
		if !t.sh.finished {
			t.sh.startEvents(e)
		}
		return nil
	}
	return t.sh.chunk(obj, e)
}

// buffered runs a machine whose Python translate_chunk returns a list: its events are emitted only when the whole
// chunk translated; an exception discards them (state changes stay, as in the reference).
func (t *ChatToAnthropic) buffered(fn func(e *emitter) error) error {
	var evs [][]byte
	be := &emitter{prof: t.em.prof, out: func(b []byte) { evs = append(evs, append([]byte(nil), b...)) }}
	if err := fn(be); err != nil {
		return err
	}
	for _, b := range evs {
		t.em.send(b)
	}
	return nil
}

// nousFrame is stream_with_heartbeat's block handling: every `data:` line of the block is one payload.
func (t *ChatToAnthropic) nousFrame(rawFrame []byte) (bool, error) {
	blk := bytes.ReplaceAll(rawFrame, []byte("\r\n"), []byte("\n"))
	for _, ln := range bytes.Split(blk, []byte("\n")) {
		ln = asciiStrip(ln)
		if !bytes.HasPrefix(ln, []byte("data:")) {
			continue
		}
		stop, err := t.nousPayload(asciiStrip(ln[5:]))
		if err != nil || stop {
			return stop, err
		}
	}
	return false, nil
}

func (t *ChatToAnthropic) nousPayload(data []byte) (bool, error) {
	if len(data) == 0 {
		return false, nil
	}
	if string(data) == "[DONE]" || string(data) == `"[DONE]"` {
		t.ended = true
		t.no.done(&t.em)
		return true, nil
	}
	obj, val, ok := parseData(string(data))
	if !ok {
		return false, nil // B-10: an unparsable frame is dropped, never turned into text
	}
	return false, t.buffered(func(e *emitter) error {
		if obj != nil {
			return t.no.chunk(obj, e)
		}
		t.no.startEvent(e)
		return nousNonObject(val)
	})
}

// nousNonObject evaluates translate_chunk for a JSON value that is not an object: `"choices" not in chunk` returns
// quietly for a str/list without it and raises for the rest.
func nousNonObject(val raw) error {
	switch kindOf(val) {
	case kStr:
		s, _ := decodeStr(val)
		if !strings.Contains(s, "choices") {
			return nil
		}
		return attrError(val)
	case kArr:
		els, _ := arrElems(val)
		for _, e := range els {
			if s, ok := decodeStr(e); ok && s == "choices" {
				return attrError(val)
			}
		}
		return nil
	}
	return &pyError{msg: "argument of type '" + pyTypeName(val) + "' is not iterable"}
}
