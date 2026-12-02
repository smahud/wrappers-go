// Parity: common/translations/shared.py:848-852; common/translations/anthropic_stream.py:117-353; nvidia-python/src/anthropic_compat.py:1135-1308; nous/src/main.py:1768-2245; openrouter/src/main.py:3047-3420 | STREAMING-016, STREAMING-043, STREAMING-044, CONTRACT-016, CONTRACT-019, TRANSLATIONS-030
package msgstream

import (
	"errors"
	"strings"
	"testing"
)

const errChunk = `data: {"error":{"message":"bad","type":"server_error"}}` + "\n\n"

// TestC_STREAMING_016_DoneMatrix is the table of the [DONE] termination matrix for the two stream families this
// package owns. The Responses rows (exactly one [DONE] after response.completed/failed) and the native rows (upstream
// [DONE] forwarded, none added) belong to translate/responses and pump.
func TestC_STREAMING_016_DoneMatrix(t *testing.T) {
	endTurn := anth("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`)
	stopEv := anth("message_stop", `{"type":"message_stop"}`)
	text := anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`)
	anthErr := anth("error", `{"type":"error","error":{"type":"api_error","message":"e"}}`)

	// Anthropic upstream -> OpenAI chat: [DONE] exactly once, at message_stop, never after an error frame.
	a2c := []struct {
		name  string
		in    []string
		done  int
		doneL bool // [DONE] is the last frame
		errs  int
	}{
		{"complete turn", []string{text, endTurn, stopEv}, 1, true, 0},
		{"message_stop only", []string{stopEv}, 1, true, 0},
		{"error event", []string{text, anthErr}, 0, false, 1},
		{"error then message_stop never read", []string{anthErr, stopEv}, 0, false, 1},
		{"EOF without message_stop", []string{text, endTurn}, 0, false, 1},
		{"zero bytes", nil, 0, false, 1},
	}
	for _, c := range a2c {
		r := anthRun(c.in...)
		if got := count(r.Out, "data: [DONE]\n\n"); got != c.done {
			t.Fatalf("a2c %s: %d [DONE], want %d: %q", c.name, got, c.done, r.Out)
		}
		if c.doneL && !strings.HasSuffix(r.Out, "data: [DONE]\n\n") {
			t.Fatalf("a2c %s: [DONE] not last: %q", c.name, r.Out)
		}
		if got := count(r.Out, `"code": "upstream_error"`); got != c.errs {
			t.Fatalf("a2c %s: %d error frames, want %d", c.name, got, c.errs)
		}
		if c.errs > 0 && count(r.Out, "[DONE]") != 0 {
			t.Fatalf("a2c %s: [DONE] after an error frame", c.name)
		}
		if strings.Contains(r.Out, "event:") {
			t.Fatalf("a2c %s: the chat dialect has no event: lines", c.name)
		}
	}

	// OpenAI chat upstream -> Anthropic: never a [DONE], even when the upstream sent one; the stream ends with
	// message_stop, or with a terminal error event (then no message_stop, except NVIDIA's transport path).
	ends := func(out string) (stop, errEv bool) {
		evs := parseEvents(t, out)
		last := evs[len(evs)-1].Name
		return last == "message_stop", last == "error"
	}
	c2a := []struct {
		name string
		in   []string
		fail error
		stop bool // ends with message_stop
	}{
		{"finish and upstream [DONE]", []string{chat(`{"content":"a"}`, `"stop"`), chatDone}, nil, true},
		{"EOF without [DONE]", []string{chat(`{"content":"a"}`, "")}, nil, true},
		{"upstream [DONE] only", []string{chatDone}, nil, true},
		{"empty", nil, nil, true},
		{"explicit error frame", []string{chat(`{"content":"a"}`, ""), errChunk, chatDone}, nil, false},
	}
	for _, st := range allStyles {
		for _, c := range c2a {
			r := chatRun(Options{Style: st, Model: "m", InputTokens: 2}, c.in...)
			if strings.Contains(r.Out, "[DONE]") || strings.Contains(r.Out, "data: [") {
				t.Fatalf("%s/%s: [DONE] on an Anthropic stream: %q", st, c.name, r.Out)
			}
			gotStop, gotErr := ends(r.Out)
			if c.stop && !gotStop {
				t.Fatalf("%s/%s: does not end with message_stop:\n%s", st, c.name, r.Out)
			}
			if !c.stop && !gotErr && !(st == StyleNous) { // Nous does not stop on an error frame (STREAMING-028)
				t.Fatalf("%s/%s: does not end with a terminal error event:\n%s", st, c.name, r.Out)
			}
			if !c.stop && count(r.Out, "event: message_stop") != 0 {
				t.Fatalf("%s/%s: message_stop after an error event:\n%s", st, c.name, r.Out)
			}
		}
	}
	// the Nous translated stream (stream_with_heartbeat with a state object) appends no [DONE] of its own on [DONE],
	// EOF or transport failure; the upstream [DONE] only triggers the state's terminal events.
	for _, in := range [][]string{{chat(`{"content":"a"}`, ""), chatDone}, {chat(`{"content":"a"}`, "")}} {
		r := chatRun(Options{Style: StyleNous, Model: "m"}, in...)
		if strings.Contains(r.Out, "[DONE]") || !strings.HasSuffix(r.Out, stopSuffix()) {
			t.Fatalf("nous: %q", r.Out)
		}
	}
	if r := drive(NewChatToAnthropic(Options{Style: StyleNous, Model: "m", Clock: fixedClock}), []string{chat(`{"content":"a"}`, "")}, errors.New("reset")); strings.Contains(r.Out, "[DONE]") {
		t.Fatalf("nous transport failure: %q", r.Out)
	}
	// a [DONE] ends the OpenRouter/Nous stream (the translator reports stop); NVIDIA and the shared machine keep reading
	// to EOF and ignore it.
	for st, wantStop := range map[Style]bool{StyleOpenRouter: true, StyleNous: true, StyleNvidia: false, StyleShared: false} {
		r := chatRun(Options{Style: st, Model: "m"}, chat(`{"content":"a"}`, ""), chatDone)
		if (r.End == endStop) != wantStop {
			t.Fatalf("%s: [DONE] end=%s, want stop=%v", st, r.End, wantStop)
		}
	}
}

// TestC_CONTRACT_019_ErrorTransparency: an upstream failure is never shown as a successful turn, a transport error is
// never injected as model text, and a foreign-protocol frame is never forwarded.
func TestC_CONTRACT_019_ErrorTransparency(t *testing.T) {
	text := chat(`{"content":"partial"}`, "")
	transport := errors.New("read tcp 127.0.0.1:1: connection reset by peer")
	for _, st := range allStyles {
		// explicit error frame -> error event, never a message_delta/message_stop turn (Nous finalises only on EOF/[DONE])
		r := chatRun(Options{Style: st, Model: "m"}, text, errChunk)
		if !strings.Contains(r.Out, "event: error\n") {
			t.Fatalf("%s: error frame not surfaced:\n%s", st, r.Out)
		}
		if st != StyleNous && (strings.Contains(r.Out, "event: message_delta") || strings.Contains(r.Out, "event: message_stop")) {
			t.Fatalf("%s: failed turn terminated like a success:\n%s", st, r.Out)
		}
		// transport failure: no text_delta carries the failure, and the error text never appears inside a delta
		r = drive(NewChatToAnthropic(Options{Style: st, Model: "m", Clock: fixedClock}), []string{text}, transport)
		for _, e := range parseEvents(t, r.Out) {
			if e.Name != "content_block_delta" {
				continue
			}
			if strings.Contains(e.Raw, "upstream stream error") || strings.Contains(e.Raw, "connection reset") {
				t.Fatalf("%s: transport error injected as model text: %s", st, e.Raw)
			}
		}
		switch st {
		case StyleNvidia, StyleOpenRouter, StyleShared:
			if !strings.Contains(r.Out, `"message": "upstream stream error: read tcp`) {
				t.Fatalf("%s: transport failure not surfaced as an error event:\n%s", st, r.Out)
			}
		case StyleNous:
			// Nous surfaces the cause as an SSE comment and finalises with the state's terminal events.
			if !strings.Contains(r.Out, ": upstream-error ClientPayloadError\n\n") {
				t.Fatalf("nous: no upstream-error comment:\n%s", r.Out)
			}
		}
	}
	// frames of a foreign protocol are never forwarded: an Anthropic event fed to the chat->Anthropic path and a chat
	// chunk fed to the Anthropic->chat path produce no output of the foreign dialect.
	foreign := anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"LEAK"}}`)
	for _, st := range allStyles {
		r := chatRun(Options{Style: st, Model: "m"}, foreign)
		if strings.Contains(r.Out, "LEAK") {
			t.Fatalf("%s: foreign frame forwarded: %s", st, r.Out)
		}
	}
	if r := anthRun(chat(`{"content":"LEAK"}`, `"stop"`)); strings.Contains(r.Out, "LEAK") || strings.Contains(r.Out, `"choices"`) {
		t.Fatalf("a2c forwarded a chat frame: %q", r.Out)
	}
	// Anthropic->chat: an upstream error is an error frame, never assistant content
	r := anthRun(anth("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))
	if strings.Contains(r.Out, `"choices"`) || !strings.Contains(r.Out, `"overloaded_error"`) {
		t.Fatalf("a2c error surfaced as content: %q", r.Out)
	}
}

// TestC_STREAMING_044_ErrorEventWireShapeAndTypes injects an upstream error frame at the start, mid-stream (after
// thinking) and after a tool for each family and compares the event-type sequence and the error payload.
func TestC_STREAMING_044_ErrorEventWireShapeAndTypes(t *testing.T) {
	think := chat(`{"reasoning_content":"r"}`, "")
	tool := chat(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"f","arguments":"{"}}]}`, "")
	pos := []struct {
		name string
		in   []string
		seq  string
	}{
		{"start", []string{errChunk}, "message_start error"},
		{"mid", []string{think, errChunk}, "message_start content_block_start:0 content_block_delta:0/thinking_delta content_block_delta:0/signature_delta content_block_stop:0 error"},
		{"tool", []string{tool, errChunk}, "message_start content_block_start:0 content_block_delta:0/input_json_delta content_block_stop:0 error"},
	}
	type fam struct {
		etype, msg string
	}
	fams := map[Style]fam{
		StyleShared:     {"server_error", "bad"},                     // upstream type, bare message
		StyleNvidia:     {"api_error", "upstream stream error: bad"}, // fixed type, prefixed
		StyleNous:       {"server_error", "bad"},                     // upstream type, bare message
		StyleOpenRouter: {"api_error", "bad"},                        // fixed type, bare message
	}
	for _, p := range pos {
		for _, st := range allStyles {
			r := chatRun(Options{Style: st, Model: "m"}, p.in...)
			eqSeq(t, r.Out, p.seq)
			f := fams[st]
			want := "event: error\ndata: {\"type\": \"error\", \"error\": {\"type\": \"" + f.etype + "\", \"message\": \"" + f.msg + "\"}}\n\n"
			if !strings.HasSuffix(r.Out, want) {
				t.Fatalf("%s/%s: error wire shape\n got: %q\nwant suffix: %q", st, p.name, r.Out, want)
			}
		}
	}
	// message is cut to 2000 code points; a non-dict error is str(err) with the default type; a missing type falls back
	long := strings.Repeat("é", 2100)
	for _, st := range allStyles {
		r := chatRun(Options{Style: st, Model: "m"}, `data: {"error":{"message":"`+long+`"}}`+"\n\n")
		var msg string
		for _, e := range parseEvents(t, r.Out) {
			if e.Name == "error" {
				msg = e.Obj["error"].(map[string]any)["message"].(string)
			}
		}
		wantLen := 2000
		if st == StyleNvidia {
			wantLen = 2000 + len("upstream stream error: ")
		}
		if n := len([]rune(msg)); n != wantLen {
			t.Fatalf("%s: message length %d, want %d", st, n, wantLen)
		}
		r = chatRun(Options{Style: st, Model: "m"}, `data: {"error":"plain"}`+"\n\n")
		if !strings.Contains(r.Out, `"type": "api_error"`) || !strings.Contains(r.Out, "plain") {
			t.Fatalf("%s: non-dict error: %s", st, r.Out)
		}
	}
	// error frames are bare objects: a chunk carrying both error and choices is a normal chunk
	for _, st := range allStyles {
		r := chatRun(Options{Style: st, Model: "m"}, `data: {"error":{"message":"x"},"choices":[{"delta":{"content":"ok"},"finish_reason":null}]}`+"\n\n")
		if strings.Contains(r.Out, "event: error") && st != StyleOpenRouter {
			t.Fatalf("%s: error alongside choices treated as an error frame: %s", st, r.Out)
		}
	}
	// transport exception path (STREAMING-024b): NVIDIA is the only family that follows the error with message_stop
	boom := errors.New("boom")
	wantTail := map[Style]string{
		StyleNvidia:     "error message_stop",
		StyleOpenRouter: "error",
		StyleShared:     "error",
	}
	for st, tail := range wantTail {
		r := drive(NewChatToAnthropic(Options{Style: st, Model: "m", Clock: fixedClock}), []string{chat(`{"content":"hi"}`, "")}, boom)
		if s := seqStr(t, r.Out); !strings.HasSuffix(s, tail) || !strings.HasPrefix(s, "message_start content_block_start:0 content_block_delta:0/text_delta content_block_stop:0") {
			t.Fatalf("%s transport: %s", st, s)
		}
		if !strings.Contains(r.Out, `"message": "upstream stream error: boom"`) {
			t.Fatalf("%s transport message: %s", st, r.Out)
		}
	}
	// the Anthropic error event also terminates the Summary
	tx := NewChatToAnthropic(Options{Style: StyleNvidia, Model: "m", Clock: fixedClock})
	drive(tx, []string{errChunk}, nil)
	if s := tx.Summary(); !s.Finished || !s.Errored || s.ErrorMessage != "bad" {
		t.Fatalf("summary %+v", s)
	}
}

// TestC_STREAMING_043_PostFinishAndDuplicateFinish pins the per-family handling of chunks after finish_reason.
func TestC_STREAMING_043_PostFinishAndDuplicateFinish(t *testing.T) {
	dup := []string{chat(`{"content":"a"}`, `"stop"`), chat(`{"content":"b"}`, `"length"`), chatDone}
	post := []string{chat(`{"content":"a"}`, `"stop"`), chat(`{"content":"late"}`, ""),
		chat(`{"tool_calls":[{"index":0,"id":"x","function":{"name":"n","arguments":"{}"}}]}`, ""), chatDone}
	text := "content_block_start:0 content_block_delta:0/text_delta"
	cases := []struct {
		st        Style
		name      string
		in        []string
		seq       string
		stopCause string
	}{
		// NVIDIA keeps reading to EOF; late content becomes blocks closed at the end; a later finish_reason wins.
		{StyleNvidia, "dup", dup, "message_start " + text + " content_block_delta:0/text_delta content_block_stop:0 message_delta message_stop", "max_tokens"},
		{StyleNvidia, "post", post, "message_start " + text + " content_block_delta:0/text_delta content_block_stop:0 content_block_start:1 content_block_delta:1/input_json_delta content_block_stop:1 message_delta message_stop", "end_turn"},
		// OpenRouter Messages records finish_reason and continues until [DONE]/EOF.
		{StyleOpenRouter, "dup", dup, "message_start " + text + " content_block_delta:0/text_delta content_block_stop:0 message_delta message_stop", "max_tokens"},
		{StyleOpenRouter, "post", post, "message_start " + text + " content_block_delta:0/text_delta content_block_stop:0 content_block_start:1 content_block_delta:1/input_json_delta content_block_stop:1 message_delta message_stop", "end_turn"},
		// The shared machine drops post-finish content and counts it.
		{StyleShared, "dup", dup, "message_start " + text + " content_block_stop:0 message_delta message_stop", "end_turn"},
		{StyleShared, "post", post, "message_start " + text + " content_block_stop:0 message_delta message_stop", "end_turn"},
		// Nous has no guard: a chunk after the finish is translated again (STREAMING-028); the duplicate finish is not
		// repeated (`not self.finished`).
		{StyleNous, "dup", dup, "message_start " + text + " content_block_stop:0 message_delta message_stop content_block_start:1 content_block_delta:1/text_delta", "end_turn"},
		{StyleNous, "post", post, "message_start " + text + " content_block_stop:0 message_delta message_stop content_block_start:1 content_block_delta:1/text_delta content_block_stop:1 content_block_start:2 content_block_delta:2/input_json_delta", "end_turn"},
	}
	for _, c := range cases {
		r := chatRun(Options{Style: c.st, Model: "m"}, c.in...)
		eqSeq(t, r.Out, c.seq)
		if got := count(r.Out, `"stop_reason": "`+c.stopCause+`"`); got != 1 {
			t.Fatalf("%s/%s: want stop_reason %s once:\n%s", c.st, c.name, c.stopCause, r.Out)
		}
		if got := count(r.Out, "event: message_delta"); got != 1 {
			t.Fatalf("%s/%s: %d message_delta", c.st, c.name, got)
		}
	}
	// shared machine: usage from a late chunk is retained for force_done, content dropped and counted
	tx := NewChatToAnthropic(Options{Style: StyleShared, Model: "m", Clock: fixedClock})
	drive(tx, post, nil)
	if tx.Summary().DroppedAfterFinish != 2 {
		t.Fatalf("dropped=%d", tx.Summary().DroppedAfterFinish)
	}
	// usage after finish (usage_after mode): NVIDIA reports it, the others keep what the finish chunk carried
	late := `data: {"id":"c","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":6,"completion_tokens":7}}` + "\n\n"
	r := chatRun(Options{Style: StyleNvidia, Model: "m"}, chat(`{"content":"a"}`, `"stop"`), late, chatDone)
	if !strings.Contains(r.Out, `"input_tokens": 6, "output_tokens": 7`) {
		t.Fatalf("nvidia late usage: %s", r.Out)
	}
}

// TestC_TRANSLATIONS_030_StyleVariants pins the observable differences between the four state machines.
func TestC_TRANSLATIONS_030_StyleVariants(t *testing.T) {
	// ensure_ascii: NVIDIA/Nous escape non-ASCII in their frames, the shared machine and OpenRouter do not
	for st, wantEsc := range map[Style]bool{StyleNvidia: true, StyleNous: true, StyleShared: false, StyleOpenRouter: false} {
		r := chatRun(Options{Style: st, Model: "m"}, chat(`{"content":"ü"}`, `"stop"`))
		if got := strings.Contains(r.Out, `\`+`u00fc`); got != wantEsc || (!wantEsc && !strings.Contains(r.Out, "ü")) {
			t.Fatalf("%s ensure_ascii: %s", st, r.Out)
		}
	}
	// message ids: msg_<ms> everywhere, msg_<request id> for NVIDIA when given
	r := chatRun(Options{Style: StyleNvidia, Model: "m", RequestID: "req42"}, chat(`{}`, `"stop"`))
	if !strings.Contains(r.Out, `"id": "msg_req42"`) {
		t.Fatalf("nvidia request id: %s", r.Out)
	}
	// function_call: shared maps it to tool_use, NVIDIA falls to end_turn
	fc := chat(`{}`, `"function_call"`)
	if r := chatRun(Options{Style: StyleShared, Model: "m"}, fc); !strings.Contains(r.Out, `"stop_reason": "tool_use"`) {
		t.Fatalf("shared function_call: %s", r.Out)
	}
	if r := chatRun(Options{Style: StyleNvidia, Model: "m"}, fc); !strings.Contains(r.Out, `"stop_reason": "end_turn"`) {
		t.Fatalf("nvidia function_call: %s", r.Out)
	}
	// DSML: NVIDIA turns DSML tool markup into a tool_use block, Nous drops DSML-looking content, the others leave it text
	dsml := chat(`{"content":"<|DSML|tool_calls><|DSML|invoke name=\"f\"><|DSML|parameter name=\"a\">1</|DSML|parameter></|DSML|invoke></|DSML|tool_calls>"}`, "") + chat(`{}`, `"stop"`)
	if r := chatRun(Options{Style: StyleNvidia, Model: "m"}, dsml); !strings.Contains(r.Out, `"name": "f"`) || !strings.Contains(r.Out, `"partial_json": "{\"a\": \"1\"}"`) {
		t.Fatalf("nvidia dsml: %s", r.Out)
	}
	if r := chatRun(Options{Style: StyleNous, Model: "m"}, dsml); strings.Contains(r.Out, "DSML") || strings.Contains(r.Out, "text_delta") {
		t.Fatalf("nous dsml leaked: %s", r.Out)
	}
	// reasoning-only streams: only NVIDIA adds the empty text block of STREAMING-025
	want := map[Style]string{
		StyleNvidia: "message_start content_block_start:0 content_block_delta:0/thinking_delta content_block_delta:0/signature_delta content_block_stop:0 content_block_start:1 content_block_stop:1 message_delta message_stop",
	}
	for _, st := range allStyles {
		r := chatRun(Options{Style: st, Model: "m"}, chat(`{"reasoning_content":"think"}`, ""), chat(`{}`, `"stop"`), chatDone)
		w := want[st]
		if w == "" {
			w = "message_start content_block_start:0 content_block_delta:0/thinking_delta content_block_delta:0/signature_delta content_block_stop:0 message_delta message_stop"
		}
		eqSeq(t, r.Out, w)
	}
	// Style names (used in logs and test names)
	for st, n := range map[Style]string{StyleShared: "shared", StyleNvidia: "nvidia", StyleNous: "nous", StyleOpenRouter: "openrouter"} {
		if st.String() != n {
			t.Fatalf("%d.String() = %q", int(st), st.String())
		}
	}
}
