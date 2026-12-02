// Parity: common/compat.py:341-558; common/translations/shared.py:107-166; nvidia-python/src/responses_compat.py:840-848,861-880 | TRANSLATIONS-017, TRANSLATIONS-018, TRANSLATIONS-036, STREAMING-019, STREAMING-020, STREAMING-033, RESPONSES-048, CONTRACT-035, TRANSLATIONS-005
package responses

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/respstore"
	"github.com/smahud/wrappers-go/internal/sse"
)

var testNow = func() time.Time { return time.Unix(1700000000, 500000000) }

func chatChunk(delta string, finish string) string {
	f := "null"
	if finish != "" {
		f = `"` + finish + `"`
	}
	return `data: {"choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + f + `}]}` + "\n\n"
}

// events parses emitted frames into their type names ("[DONE]" for the terminal).
func events(t *testing.T, out []string) []string {
	t.Helper()
	var types []string
	for _, f := range out {
		if f == DoneFrame {
			types = append(types, "[DONE]")
			continue
		}
		var sc sse.Scanner
		fs, _ := sc.Feed([]byte(f))
		fs = append(fs, sc.Flush()...)
		if len(fs) != 1 {
			t.Fatalf("emitted slice is not exactly one frame: %q", f)
		}
		ev, err := jsonedit.Parse(fs[0].Data)
		if err != nil {
			t.Fatalf("frame data: %v: %q", err, f)
		}
		typ, _ := ev.Str("type")
		types = append(types, typ)
	}
	return types
}

func countOf(types []string, want string) int {
	n := 0
	for _, t := range types {
		if t == want {
			n++
		}
	}
	return n
}

func TestC_STREAMING_019_EventOrderTextAndReasoningAndTools(t *testing.T) {
	tx := NewChatToResponses("m", testNow)
	out := runChat(tx, []string{
		chatChunk(`{"reasoning_content":"r"}`, ""),
		chatChunk(`{"content":"a"}`, ""),
		chatChunk(`{"tool_calls":[{"index":0,"id":"c0","function":{"name":"f","arguments":"{}"}}]}`, ""),
		chatChunk(`{}`, "tool_calls"),
		"data: [DONE]\n\n",
	})
	want := []string{
		"response.created", "response.in_progress", "response.output_item.added", "response.content_part.added",
		"response.output_item.added", "response.reasoning_text.delta", // reasoning item at output_index 1
		"response.output_text.delta",
		"response.output_item.added", "response.function_call_arguments.delta", // tool item at output_index 2
		"response.reasoning_text.done", "response.output_item.done",
		"response.output_text.done", "response.content_part.done", "response.output_item.done",
		"response.function_call_arguments.done", "response.output_item.done",
		"response.completed", "[DONE]",
	}
	if got := events(t, out); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events\n got: %v\nwant: %v", got, want)
	}
	// sequence numbers increase by one from 1; the terminal [DONE] carries none.
	for i, f := range out[:len(out)-1] {
		if !strings.Contains(f, fmt.Sprintf(`"sequence_number": %d,`, i+1)) {
			t.Fatalf("frame %d: sequence_number: %q", i, f)
		}
	}
	// completed: usage ALWAYS zeros, output ordered by output_index (message 0, reasoning 1, tool 2).
	var completed string
	for _, f := range out {
		if strings.HasPrefix(f, "event: response.completed") {
			completed = f
		}
	}
	for _, frag := range []string{`"usage": {"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}`, `"parallel_tool_calls": true`,
		`"tool_choice": "auto"`, `"tools": []`, `"status": "completed"`} {
		if !strings.Contains(completed, frag) {
			t.Fatalf("completed lacks %s: %s", frag, completed)
		}
	}
	iMsg, iRsn, iTool := strings.Index(completed, `"type": "message"`), strings.Index(completed, `"type": "reasoning"`), strings.Index(completed, `"type": "function_call"`)
	if !(iMsg >= 0 && iMsg < iRsn && iRsn < iTool) {
		t.Fatalf("output order: %d %d %d in %s", iMsg, iRsn, iTool, completed)
	}
}

func TestC_STREAMING_019_ReasoningOnlyStillClosesEveryItem(t *testing.T) {
	out := runChat(NewChatToResponses("m", testNow), []string{chatChunk(`{"reasoning":"only"}`, "stop"), "data: [DONE]\n\n"})
	got := events(t, out)
	for _, need := range []string{"response.output_item.added", "response.reasoning_text.done", "response.output_text.done",
		"response.content_part.done", "response.completed"} {
		if countOf(got, need) == 0 {
			t.Fatalf("missing %s in %v", need, got)
		}
	}
	if countOf(got, "response.output_item.done") != 2 || got[len(got)-1] != "[DONE]" {
		t.Fatalf("events = %v", got)
	}
}

func TestC_STREAMING_019_ChunkingInvariance(t *testing.T) {
	frames := []string{
		chatChunk(`{"role":"assistant"}`, ""),
		chatChunk(`{"content":"héllo 😀"}`, ""),
		chatChunk(`{"reasoning_content":"think"}`, ""),
		chatChunk(`{"tool_calls":[{"index":0,"id":"c","function":{"name":"fn","arguments":"{\"a\""}}]}`, ""),
		chatChunk(`{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}`, ""),
		chatChunk(`{}`, "tool_calls"),
		"data: [DONE]\n\n",
	}
	input := strings.Join(frames, "")
	ref := strings.Join(runChat(NewChatToResponses("m", testNow), frames), "")
	rng := rand.New(rand.NewSource(7))
	for iter := 0; iter < 200; iter++ {
		tx := NewChatToResponses("m", testNow)
		var sc sse.Scanner
		var out strings.Builder
		emit := func(b []byte) { out.Write(b) }
		rest := []byte(input)
		for len(rest) > 0 {
			n := 1 + rng.Intn(40)
			if n > len(rest) {
				n = len(rest)
			}
			fs, err := sc.Feed(rest[:n])
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range fs {
				if _, err := tx.Frame(f, emit); err != nil {
					t.Fatal(err)
				}
			}
			rest = rest[n:]
		}
		for _, f := range sc.Flush() {
			tx.Frame(f, emit)
		}
		tx.EOF(emit)
		if out.String() != ref {
			t.Fatalf("iter %d: output depends on chunking", iter)
		}
	}
}

func TestC_STREAMING_020_ExactlyOneTerminalAndNeverBoth(t *testing.T) {
	cases := map[string][]string{
		"error type frame":   {chatChunk(`{"content":"p"}`, ""), `data: {"type":"error","error":{"message":"boom"}}` + "\n\n", "data: [DONE]\n\n"},
		"error bare":         {`data: {"error":{"message":"quota"}}` + "\n\n", "data: [DONE]\n\n"},
		"truncated":          {chatChunk(`{"content":"p"}`, "")},
		"empty":              nil,
		"error after finish": {chatChunk(`{}`, "stop"), `data: {"error":"late"}` + "\n\n", "data: [DONE]\n\n"},
	}
	for name, frames := range cases {
		got := events(t, runChat(NewChatToResponses("m", testNow), frames))
		if countOf(got, "response.failed") != 1 || countOf(got, "response.completed") != 0 || countOf(got, "[DONE]") != 1 || got[len(got)-1] != "[DONE]" {
			t.Fatalf("%s: %v", name, got)
		}
		// the open items are closed normally before response.failed
		if countOf(got, "response.output_text.done") != 1 || got[len(got)-2] != "response.failed" {
			t.Fatalf("%s: %v", name, got)
		}
	}
	for name, frames := range map[string][]string{
		"done":    {chatChunk(`{"content":"x"}`, ""), "data: [DONE]\n\n"},
		"finish":  {chatChunk(`{"content":"x"}`, "stop")},
		"both":    {chatChunk(`{"content":"x"}`, "length"), "data: [DONE]\n\n"},
		"garbage": {"data: nope\n\n", "data: [DONE]\n\n"},
	} {
		got := events(t, runChat(NewChatToResponses("m", testNow), frames))
		if countOf(got, "response.completed") != 1 || countOf(got, "response.failed") != 0 || countOf(got, "[DONE]") != 1 || got[len(got)-1] != "[DONE]" {
			t.Fatalf("%s: %v", name, got)
		}
	}
}

func TestC_STREAMING_020_FailPathNeverFabricatesSuccess(t *testing.T) {
	for _, cause := range []error{errors.New("idle timeout"), errors.New("connection reset by peer"), nil} {
		tx := NewChatToResponses("m", testNow)
		var out []string
		emit := func(b []byte) { out = append(out, string(b)) }
		var sc sse.Scanner
		fs, _ := sc.Feed([]byte(chatChunk(`{"content":"partial"}`, "stop")))
		for _, f := range fs {
			tx.Frame(f, emit)
		}
		tx.Fail(cause, emit) // even a finish_reason already seen must not turn a transport failure into success
		got := events(t, out)
		if countOf(got, "response.failed") != 1 || countOf(got, "response.completed") != 0 || got[len(got)-1] != "[DONE]" {
			t.Fatalf("%v: %v", cause, got)
		}
		msg := "upstream stream error"
		if cause != nil {
			msg += ": " + cause.Error()
		}
		if !strings.Contains(out[len(out)-2], `"message": "`+msg+`"`) {
			t.Fatalf("failed frame lacks %q: %s", msg, out[len(out)-2])
		}
		// a second terminal never follows
		before := len(out)
		tx.EOF(emit)
		tx.Fail(cause, emit)
		if len(out) != before || !tx.Finished() {
			t.Fatalf("a finished translator emitted more: %q", out[before:])
		}
		if f, _ := tx.Frame(sse.Frame{Raw: []byte("data: {}\n\n")}, emit); f || len(out) != before {
			t.Fatal("a frame after the terminal must be ignored")
		}
	}
	// Fail before any frame still opens the stream properly (created ... then failed).
	tx := NewChatToResponses("m", testNow)
	var out []string
	tx.Fail(errors.New("dial"), func(b []byte) { out = append(out, string(b)) })
	got := events(t, out)
	if got[0] != "response.created" || got[len(got)-2] != "response.failed" {
		t.Fatalf("%v", got)
	}
}

func TestC_STREAMING_020_ErrorMessageIsTruncatedTo2000(t *testing.T) {
	long := strings.Repeat("界", 2500)
	out := runChat(NewChatToResponses("m", testNow), []string{`data: {"error":{"message":"` + long + `"}}` + "\n\n"})
	failed := out[len(out)-2]
	if !strings.Contains(failed, strings.Repeat("界", 2000)+`"`) || strings.Contains(failed, strings.Repeat("界", 2001)) {
		t.Fatalf("message must be cut to 2000 code points: %d bytes", len(failed))
	}
}

func TestC_STREAMING_020_MalformedChoiceShapeIsATranslatorError(t *testing.T) {
	// The reference raises on these shapes; a raise must never become a completed turn.
	for _, bad := range []string{
		`{"choices":["x"]}`, `{"choices":5}`, `{"choices":[{"delta":"str"}]}`, `{"choices":[{"delta":{"tool_calls":[{"function":"x"}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":99999999,"function":{}}]}}]}`, `{"choices":[{"delta":{"tool_calls":[{"index":-5}]}}]}`,
	} {
		tx := NewChatToResponses("m", testNow)
		var sc sse.Scanner
		fs, _ := sc.Feed([]byte("data: " + bad + "\n\n"))
		var out []string
		emit := func(b []byte) { out = append(out, string(b)) }
		_, err := tx.Frame(fs[0], emit)
		if err == nil {
			t.Fatalf("%s: expected a translator error", bad)
		}
		tx.Fail(err, emit)
		got := events(t, out)
		if countOf(got, "response.failed") != 1 || countOf(got, "response.completed") != 0 {
			t.Fatalf("%s: %v", bad, got)
		}
	}
}

func TestC_TRANSLATIONS_017_ToolIDsAndNames(t *testing.T) {
	out := runChat(NewChatToResponses("m", testNow), []string{
		chatChunk(`{"tool_calls":[{"index":0,"function":{"name":"al","arguments":""}}]}`, ""),
		chatChunk(`{"tool_calls":[{"index":0,"id":"late","function":{"name":"pha","arguments":"{}"}}]}`, ""),
		chatChunk(`{"tool_calls":[{"index":1,"function":{"name":"b"}}]}`, "stop"),
	})
	joined := strings.Join(out, "")
	// Without an id the call id is call_<idx>_<ms>; a later id overrides; names concatenate into the item, never into deltas.
	if !strings.Contains(joined, `"id": "call_0_1700000000500"`) {
		t.Fatalf("auto id missing: %s", joined)
	}
	if !strings.Contains(joined, `"item_id": "late", "output_index": 1, "name": "alpha", "arguments": "{}"`) {
		t.Fatalf("done event: %s", joined)
	}
	if strings.Contains(joined, `"delta": "al"`) || strings.Contains(joined, `"delta": "pha"`) {
		t.Fatal("function names must never be argument deltas")
	}
	if strings.Count(joined, `"type": "response.function_call_arguments.delta"`) != 1 {
		t.Fatalf("only the non-empty string arguments produce a delta: %s", joined)
	}
}

func TestC_TRANSLATIONS_018_SourceFailureClosesInnerOnce(t *testing.T) {
	// Compose: the inner translator fails, the outer reports response.failed and nothing is emitted afterwards.
	inner := &fakeTx{}
	tx := Compose(inner, NewChatToResponses("m", testNow))
	var out []string
	emit := func(b []byte) { out = append(out, string(b)) }
	tx.Fail(errors.New("boom"), emit)
	got := events(t, out)
	if inner.fail != 1 || countOf(got, "response.failed") != 1 || countOf(got, "response.completed") != 0 || got[len(got)-1] != "[DONE]" {
		t.Fatalf("inner fails=%d events=%v", inner.fail, got)
	}
}

type fakeTx struct {
	frames, eof, fail int
	emitOnFrame       string
	emitOnEOF         string
	stopAfter         int
}

func (f *fakeTx) Frame(fr sse.Frame, emit func([]byte)) (bool, error) {
	f.frames++
	if f.emitOnFrame != "" {
		emit([]byte(f.emitOnFrame))
	}
	return f.stopAfter > 0 && f.frames >= f.stopAfter, nil
}
func (f *fakeTx) EOF(emit func([]byte)) {
	f.eof++
	if f.emitOnEOF != "" {
		emit([]byte(f.emitOnEOF))
	}
}
func (f *fakeTx) Fail(error, func([]byte)) { f.fail++ }

func TestC_STREAMING_019_ComposeChainsAnthropicStyleSourceIntoResponses(t *testing.T) {
	// A first translator that turns a trivial upstream frame into chat SSE (as msgstream does for Anthropic upstreams).
	first := &fakeTx{emitOnFrame: chatChunk(`{"content":"hi"}`, ""), emitOnEOF: chatChunk(`{}`, "stop") + "data: [DONE]\n\n"}
	tx := Compose(first, NewChatToResponses("m", testNow))
	var out []string
	emit := func(b []byte) { out = append(out, string(b)) }
	var sc sse.Scanner
	fs, _ := sc.Feed([]byte("event: ping\ndata: {}\n\n"))
	if stop, err := tx.Frame(fs[0], emit); stop || err != nil {
		t.Fatalf("%v %v", stop, err)
	}
	tx.EOF(emit)
	got := events(t, out)
	if got[0] != "response.created" || countOf(got, "response.output_text.delta") != 1 || got[len(got)-2] != "response.completed" || got[len(got)-1] != "[DONE]" {
		t.Fatalf("%v", got)
	}
	if first.eof != 1 {
		t.Fatalf("first.EOF called %d times", first.eof)
	}
}

func completedFrame(id, status string) string {
	return `event: response.completed` + "\n" + `data: {"type": "response.completed", "response": {"id": "` + id + `", "status": "` + status + `", "output": []}}` + "\n\n"
}

func TestC_STREAMING_033_PersistenceBeforeCompletedFrameIsExposed(t *testing.T) {
	var order []string
	var saved []string
	inner := NewChatToResponses("m", testNow)
	tx := Remember(inner, func(resp *jsonedit.Obj) {
		id, _ := resp.Str("id")
		saved = append(saved, id)
		order = append(order, "saved")
	})
	emit := func(b []byte) {
		if strings.HasPrefix(string(b), "event: response.completed") {
			order = append(order, "completed-exposed")
		}
		if string(b) == DoneFrame {
			order = append(order, "done")
		}
	}
	var sc sse.Scanner
	fs, _ := sc.Feed([]byte(chatChunk(`{"content":"x"}`, "stop") + "data: [DONE]\n\n"))
	for _, f := range fs {
		if _, err := tx.Frame(f, emit); err != nil {
			t.Fatal(err)
		}
	}
	tx.EOF(emit)
	if strings.Join(order, ",") != "saved,completed-exposed,done" {
		t.Fatalf("order = %v", order)
	}
	if len(saved) != 1 || saved[0] != "resp_1700000000500" {
		t.Fatalf("saved = %v", saved)
	}
}

func TestC_STREAMING_033_FailedAndInterruptedTurnsAreNeverStored(t *testing.T) {
	calls := 0
	count := func(*jsonedit.Obj) { calls++ }
	noop := func([]byte) {}
	// response.failed from an upstream error frame
	tx := Remember(NewChatToResponses("m", testNow), count)
	var sc sse.Scanner
	fs, _ := sc.Feed([]byte(`data: {"error":{"message":"x"}}` + "\n\n"))
	tx.Frame(fs[0], noop)
	tx.EOF(noop)
	// Fail (disconnect/transport) before completion
	tx2 := Remember(NewChatToResponses("m", testNow), count)
	tx2.Frame(sse.Frame{Raw: []byte(chatChunk(`{"content":"x"}`, ""))}, noop)
	tx2.Fail(errors.New("client gone"), noop)
	// A stream that is simply abandoned never reaches the callback
	tx3 := Remember(NewChatToResponses("m", testNow), count)
	tx3.Frame(sse.Frame{Raw: []byte(chatChunk(`{"content":"x"}`, "stop"))}, noop)
	if calls != 0 {
		t.Fatalf("callback invoked %d times for non-completed turns", calls)
	}
	// Only status == completed with a truthy id counts, regardless of how the frame is shaped.
	r := Remember(&fakeTx{emitOnEOF: completedFrame("", "completed")}, count)
	r.EOF(noop)
	r = Remember(&fakeTx{emitOnEOF: completedFrame("resp_1", "failed")}, count)
	r.EOF(noop)
	r = Remember(&fakeTx{emitOnEOF: completedFrame("resp_1", "completed")}, count)
	r.EOF(noop)
	if calls != 1 {
		t.Fatalf("callback invoked %d times, want 1", calls)
	}
	// Frames are forwarded unchanged and a nil callback is inert.
	var got []string
	Remember(&fakeTx{emitOnEOF: completedFrame("resp_1", "completed")}, nil).EOF(func(b []byte) { got = append(got, string(b)) })
	if len(got) != 1 || got[0] != completedFrame("resp_1", "completed") {
		t.Fatalf("forwarded = %q", got)
	}
}

func TestC_STREAMING_033_ClientStoppingAtCompletedCanStillContinue(t *testing.T) {
	// The assistant turn is saved before the client sees response.completed, so a client that closes right at the
	// completed frame can continue: the store already holds the history.
	now := time.Unix(1, 0)
	store := respstore.New(respstore.Config{MaxEntries: 10, MaxBytes: 1 << 20, TTLSec: 3600, Variant: respstore.VariantNvidia, Now: func() time.Time { return now }})
	sent := []json.RawMessage{json.RawMessage(`{"role": "user", "content": "hi"}`)}
	inner := NewChatToResponses("m", testNow)
	tx := Remember(inner, func(resp *jsonedit.Obj) {
		id, _ := resp.Str("id")
		store.Put("tenant", id, TurnMessages(sent, AssistantMessage(resp)))
	})
	stopped := false
	emit := func(b []byte) {
		if strings.HasPrefix(string(b), "event: response.completed") {
			stopped = true // the client hangs up exactly here
			if !store.Has("tenant", inner.ResponseID()) {
				t.Fatal("history must already be stored when the completed frame is exposed")
			}
		}
	}
	var sc sse.Scanner
	fs, _ := sc.Feed([]byte(chatChunk(`{"content":"Hello"}`, "stop")))
	for _, f := range fs {
		tx.Frame(f, emit)
	}
	tx.EOF(emit)
	if !stopped {
		t.Fatal("no completed frame")
	}
}

func TestC_RESPONSES_048_StoredHistoryIsTheCompleteListNotADelta(t *testing.T) {
	now := time.Unix(1, 0)
	store := respstore.New(respstore.Config{MaxEntries: 10, MaxBytes: 1 << 20, TTLSec: 3600, Variant: respstore.VariantNvidia, Now: func() time.Time { return now }})
	var turnIDs []string
	runTurn := func(input string, prev string, reply string) string {
		var stored []json.RawMessage
		if prev != "" {
			stored, _ = store.Get("t", prev)
		}
		inRaw, _ := json.Marshal(input)
		replayed, replaced := ReplayInput(stored, inRaw, true)
		if !replaced {
			t.Fatal("string input must be replayed")
		}
		// input_to_messages is the caller's job: here the replay list is already the chat message list.
		o := jsonedit.NewObj()
		o.SetRaw("a", replayed)
		list, _ := o.Arr("a")
		inner := NewChatToResponses("m", func() time.Time { return time.Unix(1700000000+int64(len(turnIDs)), 0) })
		tx := Remember(inner, func(resp *jsonedit.Obj) {
			id, _ := resp.Str("id")
			store.Put("t", id, TurnMessages(list, AssistantMessage(resp)))
		})
		emit := func([]byte) {}
		var sc sse.Scanner
		fs, _ := sc.Feed([]byte(chatChunk(`{"content":`+string(mustJSON(reply))+`}`, "stop")))
		for _, f := range fs {
			tx.Frame(f, emit)
		}
		tx.EOF(emit)
		turnIDs = append(turnIDs, inner.ResponseID())
		return inner.ResponseID()
	}
	a := runTurn("one", "", "reply-A")
	b := runTurn("two", a, "reply-B")
	c := runTurn("three", b, "reply-C")
	got, ok := store.Get("t", c)
	if !ok {
		t.Fatal("turn 3 not stored")
	}
	if len(got) != 6 {
		t.Fatalf("turn 3 history has %d messages, want 6 (u1 a1 u2 a2 u3 a3): %q", len(got), got)
	}
	wantContents := []string{"one", "reply-A", "two", "reply-B", "three", "reply-C"}
	for i, m := range got {
		o, _ := jsonedit.Parse(m)
		if s, _ := o.Str("content"); s != wantContents[i] {
			t.Fatalf("message %d content = %q want %q", i, s, wantContents[i])
		}
	}
	// Earlier turns remain continuable independently (A -> B -> C chain, each list already contains earlier history).
	if hb, _ := store.Get("t", b); len(hb) != 4 {
		t.Fatalf("turn 2 history = %d", len(hb))
	}
}

func mustJSON(s string) []byte { b, _ := json.Marshal(s); return b }

func TestC_TRANSLATIONS_036_ReplayInputAndAssistantMessage(t *testing.T) {
	stored := []json.RawMessage{json.RawMessage(`{"role": "user", "content": "old"}`), json.RawMessage(`{"role": "assistant", "content": "older"}`)}
	cases := []struct {
		name    string
		input   string
		present bool
		want    string
		replace bool
	}{
		{"list", `[{"role":"user","content":"new"}]`, true, `[{"role": "user", "content": "old"},{"role": "assistant", "content": "older"},{"role":"user","content":"new"}]`, true},
		{"empty list", `[]`, true, `[{"role": "user", "content": "old"},{"role": "assistant", "content": "older"}]`, true},
		{"string", `"hello"`, true, `[{"role": "user", "content": "old"},{"role": "assistant", "content": "older"},{"role":"user","content":"hello"}]`, true},
		{"null", `null`, true, `[{"role": "user", "content": "old"},{"role": "assistant", "content": "older"}]`, true},
		{"absent", ``, false, `[{"role": "user", "content": "old"},{"role": "assistant", "content": "older"}]`, true},
		{"object left alone", `{"a":1}`, true, `{"a":1}`, false},
		{"number left alone", `5`, true, `5`, false},
	}
	for _, c := range cases {
		got, replaced := ReplayInput(stored, json.RawMessage(c.input), c.present)
		if string(got) != c.want || replaced != c.replace {
			t.Fatalf("%s: %s %v want %s %v", c.name, got, replaced, c.want, c.replace)
		}
	}
	if got, _ := ReplayInput(nil, json.RawMessage(`[{"a":1}]`), true); string(got) != `[{"a":1}]` {
		t.Fatalf("no stored history: %s", got)
	}

	resp, _ := jsonedit.Parse([]byte(`{"id":"resp_1","status":"completed","output":[
		{"type":"reasoning","content":[{"type":"reasoning_text","text":"think "},{"type":"reasoning_text","text":"more"}]},
		{"type":"message","content":[{"type":"output_text","text":"Hel"},{"type":"output_text","text":"lo"},{"type":"refusal","text":"no"}]},
		{"type":"function_call","call_id":"call_a","id":"fc_1","name":"alpha","arguments":"{\"x\":1}"},
		{"type":"function_call","id":"fc_2","name":"beta","arguments":"{}"}]}`))
	a := AssistantMessage(resp)
	want := `{"role":"assistant","content":"Hello","tool_calls":[{"id":"call_a","type":"function","function":{"name":"alpha","arguments":"{\"x\":1}"}},{"id":"fc_2","type":"function","function":{"name":"beta","arguments":"{}"}}],"reasoning_content":"think more"}`
	if string(a.Bytes()) != want {
		t.Fatalf("assistant = %s\n want %s", a.Bytes(), want)
	}
	// tool-only turn: content null so a later role=tool result is not orphaned; no text and no calls: "".
	only, _ := jsonedit.Parse([]byte(`{"output":[{"type":"function_call","call_id":"c","name":"n","arguments":"{}"}]}`))
	if got := string(AssistantMessage(only).Bytes()); got != `{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"n","arguments":"{}"}}]}` {
		t.Fatalf("tool-only = %s", got)
	}
	empty, _ := jsonedit.Parse([]byte(`{}`))
	if got := string(AssistantMessage(empty).Bytes()); got != `{"role":"assistant","content":""}` {
		t.Fatalf("empty = %s", got)
	}
}

func TestC_CONTRACT_035_PersistenceOnlyOnCompletedTurn(t *testing.T) {
	now := time.Unix(1, 0)
	store := respstore.New(respstore.Config{MaxEntries: 10, MaxBytes: 1 << 20, TTLSec: 3600, Variant: respstore.VariantNvidia, Now: func() time.Time { return now }})
	save := func(resp *jsonedit.Obj) {
		id, _ := resp.Str("id")
		store.Put("t", id, TurnMessages(nil, AssistantMessage(resp)))
	}
	noop := func([]byte) {}
	for _, frames := range [][]string{
		{`data: {"error":{"message":"x"}}` + "\n\n"},
		{chatChunk(`{"content":"partial"}`, "")},
	} {
		tx := Remember(NewChatToResponses("m", testNow), save)
		for _, f := range frames {
			tx.Frame(sse.Frame{Raw: []byte(f)}, noop)
		}
		tx.EOF(noop)
	}
	if store.Len() != 0 {
		t.Fatalf("failed/truncated turns must never be stored: %q", store.Keys())
	}
	tx := Remember(NewChatToResponses("m", testNow), save)
	tx.Frame(sse.Frame{Raw: []byte(chatChunk(`{"content":"ok"}`, "stop"))}, noop)
	tx.EOF(noop)
	if store.Len() != 1 {
		t.Fatalf("completed turn must be stored: %d", store.Len())
	}
}

func TestC_TRANSLATIONS_005_NativeMessagesModeAndNativeDecisions(t *testing.T) {
	for in, want := range map[string]string{"": "native", "native": "native", "NATIVE": "native", " Translate ": "translate",
		"translate": "translate", "bogus": "native", "anthropic": "native", "1": "native"} {
		if got := NativeMessagesMode(in); got != want {
			t.Fatalf("NativeMessagesMode(%q) = %q want %q", in, got, want)
		}
	}
	// Chat/Responses clients on an OpenAI upstream are native; on layer 2 never native (Responses->Chat->Messages).
	type row struct {
		layer, mode string
		native      bool
	}
	for _, r := range []row{{"1", "auto", true}, {"1", "native", true}, {"1", "chat", false}, {"2", "auto", false}, {"2", "native", false}, {"2", "chat", false}} {
		l, m := r.layer, r.mode
		got, err := NewCompat(envFunc(&l, &m), 300, nil).UseNativeUpstream()
		if err != nil || got != r.native {
			t.Fatalf("layer %s mode %s: native=%v %v want %v", l, m, got, err, r.native)
		}
	}
}

func TestC_TRANSLATIONS_001_OnInvalidReportsSwallowedError(t *testing.T) {
	bad := "9"
	c := NewCompat(envFunc(&bad, nil), 300, nil)
	var seen error
	c.OnInvalid = func(err error) { seen = err }
	if c.Layer() != LayerOpenAI {
		t.Fatal("runtime accessor falls back to 1")
	}
	var ve *ValueError
	if !errors.As(seen, &ve) || !errors.Is(seen, ErrInvalidLayer) {
		t.Fatalf("seen = %v", seen)
	}
	if seen.Error() != "COMPATIBILITY_LAYER must be 1 (OpenAI), 2 (Anthropic) or 3 (Auto), got '9'. Set it explicitly or remove it (defaults to 1)." {
		t.Fatalf("message = %q", seen.Error())
	}
	// An invalid RESPONSES_UPSTREAM_MODE is checked first and also fails startup.
	m := "bogus"
	one := "1"
	if _, err := NewCompat(envFunc(&one, &m), 300, nil).Validate(); !errors.Is(err, ErrInvalidMode) {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewCompat(envFunc(&bad, &m), 300, nil).Validate(); !errors.Is(err, ErrInvalidMode) {
		t.Fatalf("mode error must win over the layer error: %v", err)
	}
	// "TRUE", "0", "openai", "auto" are all invalid (value is not lower-cased).
	for _, v := range []string{"0", "4", "openai", "auto", "TRUE"} {
		vv := v
		if _, err := NewCompat(envFunc(&vv, nil), 300, nil).Validate(); !errors.Is(err, ErrInvalidLayer) {
			t.Fatalf("%q: %v", v, err)
		}
	}
}
