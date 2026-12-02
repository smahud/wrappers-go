// Parity: common/translations/anthropic_stream.py:46-353; nvidia-python/src/anthropic_compat.py:697-1308; nous/src/main.py:1950-2245; openrouter/src/main.py:3047-3420 | TRANSLATIONS-030, CONTRACT-016, CONTRACT-017, STREAMING-042, STREAMING-043, STREAMING-050
package msgstream

import (
	"strings"
	"testing"
)

const sigVal = "d3JhcHBlci10aGlua2luZy12MQ=="

// want renders expected events given as "name|json" pairs.
func want(evs ...string) string {
	var b strings.Builder
	for _, e := range evs {
		i := strings.IndexByte(e, '|')
		b.WriteString("event: " + e[:i] + "\ndata: " + e[i+1:] + "\n\n")
	}
	return b.String()
}

func startEv(model string, inTok int, cache bool, two bool) string {
	u := `{"input_tokens": ` + itoa(inTok) + `, "output_tokens": 0, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}`
	if two {
		u = `{"input_tokens": 0, "output_tokens": 0}`
	}
	return `message_start|{"type": "message_start", "message": {"id": "msg_1700000000000", "type": "message", "role": "assistant", "model": "` + model +
		`", "content": [], "stop_reason": null, "stop_sequence": null, "usage": ` + u + `}}`
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func cbStart(i int, blk string) string {
	return `content_block_start|{"type": "content_block_start", "index": ` + itoa(i) + `, "content_block": ` + blk + `}`
}
func cbStop(i int) string {
	return `content_block_stop|{"type": "content_block_stop", "index": ` + itoa(i) + `}`
}
func cbDelta(i int, d string) string {
	return `content_block_delta|{"type": "content_block_delta", "index": ` + itoa(i) + `, "delta": ` + d + `}`
}
func textD(i int, s string) string {
	return cbDelta(i, `{"type": "text_delta", "text": "`+s+`"}`)
}
func thinkD(i int, s string) string {
	return cbDelta(i, `{"type": "thinking_delta", "thinking": "`+s+`"}`)
}
func sigD(i int) string { return cbDelta(i, `{"type": "signature_delta", "signature": "`+sigVal+`"}`) }
func jsonD(i int, s string) string {
	return cbDelta(i, `{"type": "input_json_delta", "partial_json": "`+s+`"}`)
}
func toolStart(i int, id, name string) string {
	return cbStart(i, `{"type": "tool_use", "id": "`+id+`", "name": "`+name+`", "input": {}}`)
}
func msgDelta(stop, usage string) string {
	return `message_delta|{"type": "message_delta", "delta": {"stop_reason": "` + stop + `", "stop_sequence": null}, "usage": ` + usage + `}`
}

const stopEv = `message_stop|{"type": "message_stop"}`
const textStart = `{"type": "text", "text": ""}`
const thinkStart = `{"type": "thinking", "thinking": ""}`

func use4(in, out int, cache int) string {
	return `{"input_tokens": ` + itoa(in) + `, "output_tokens": ` + itoa(out) + `, "cache_creation_input_tokens": 0, "cache_read_input_tokens": ` + itoa(cache) + `}`
}

// mixedStream is thinking, text, then two parallel tools with interleaved argument fragments and a usage-carrying finish.
func mixedStream() []string {
	return []string{
		chat(`{"reasoning_content":"r1"}`, ""), chat(`{"content":"hi"}`, ""),
		chat(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"f","arguments":"{\"x\""}}]}`, ""),
		chat(`{"tool_calls":[{"index":1,"id":"b","function":{"name":"g","arguments":"{"}}]}`, ""),
		chat(`{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}`, ""),
		chat(`{"tool_calls":[{"index":1,"function":{"arguments":"}"}}]}`, ""),
		chatU(`{}`, `"tool_calls"`, `{"prompt_tokens":9,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":3}}`), chatDone,
	}
}

func mixedWant(start string, usage string) string {
	return want(start, cbStart(0, thinkStart), thinkD(0, "r1"), sigD(0), cbStop(0),
		cbStart(1, textStart), textD(1, "hi"), cbStop(1),
		toolStart(2, "a", "f"), jsonD(2, `{\"x\"`), toolStart(3, "b", "g"), jsonD(3, "{"), jsonD(2, ":1}"), jsonD(3, "}"),
		cbStop(2), cbStop(3), msgDelta("tool_use", usage), stopEv)
}

func TestC_CONTRACT_017_GoldenThinkingTextParallelTools(t *testing.T) {
	cases := []struct {
		o     Options
		start string
		usage string
	}{
		{Options{Style: StyleNvidia, Model: "m", InputTokens: 7}, startEv("m", 7, true, false), use4(9, 4, 3)},
		{Options{Style: StyleNous, Model: "m"}, startEv("m", 0, true, false), use4(9, 4, 0)},
		{Options{Style: StyleOpenRouter, Model: "m"}, startEv("m", 0, false, true), `{"input_tokens": 9, "output_tokens": 4}`},
	}
	for _, c := range cases {
		w := mixedWant(c.start, c.usage)
		for _, chunks := range splitAll(strings.Join(mixedStream(), "")) {
			r := chatRun(c.o, chunks...)
			if r.Out != w {
				t.Fatalf("%s chunks=%d\n got:\n%s\nwant:\n%s", c.o.Style, len(chunks), r.Out, w)
			}
		}
	}
	// the shared machine: same block layout, ensure_ascii=False frames, usage zeros in message_start, usage from the finish chunk
	w := mixedWant(startEv("m", 0, true, false), use4(9, 4, 0))
	if r := chatRun(Options{Style: StyleShared, Model: "m"}, mixedStream()...); r.Out != w {
		t.Fatalf("shared\n got:\n%s\nwant:\n%s", r.Out, w)
	}
}

func TestC_TRANSLATIONS_030_SharedStateMachine(t *testing.T) {
	// ensure_ascii=False frames; message_start once with usage zeros incl. cache fields; id msg_<ms>
	r := chatRun(Options{Style: StyleShared, Model: "mödel"}, chat(`{"content":"wörld"}`, ""), chat(`{"content":"!"}`, `"stop"`))
	w := want(strings.Replace(startEv("m", 0, true, false), `"m"`, `"mödel"`, 1), cbStart(0, textStart), textD(0, "wörld"), textD(0, "!"), cbStop(0), msgDelta("end_turn", use4(0, 0, 0)), stopEv)
	if r.Out != w {
		t.Fatalf("got:\n%s\nwant:\n%s", r.Out, w)
	}
	// finish_reason map is strict; function_call maps to tool_use; unknown falls to end_turn; no inference after a tool
	for fr, stop := range map[string]string{"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use", "function_call": "tool_use", "content_filter": "refusal", "weird": "end_turn"} {
		r := chatRun(Options{Style: StyleShared, Model: "m"}, chat(`{"tool_calls":[{"index":0,"id":"t","function":{"name":"f","arguments":"{}"}}]}`, ""), chat(`{}`, `"`+fr+`"`))
		if !strings.Contains(r.Out, `"stop_reason": "`+stop+`"`) {
			t.Fatalf("finish_reason %q: want stop_reason %q in %s", fr, stop, r.Out)
		}
	}
	// a tool seen earlier never forces tool_use over an explicit stop
	r = chatRun(Options{Style: StyleShared, Model: "m"}, chat(`{"tool_calls":[{"index":0,"id":"t","function":{"name":"f","arguments":"{}"}}]}`, ""), chat(`{}`, `"stop"`))
	if !strings.Contains(r.Out, `"stop_reason": "end_turn"`) {
		t.Fatalf("B-06 violated: %s", r.Out)
	}
	// tool block id/name fallbacks: toolu_<anthropic index>, name ''
	r = chatRun(Options{Style: StyleShared, Model: "m"}, chat(`{"content":"x"}`, ""), chat(`{"tool_calls":[{"index":3,"function":{"arguments":"{}"}}]}`, ""))
	if !strings.Contains(r.Out, `"content_block": {"type": "tool_use", "id": "toolu_1", "name": "", "input": {}}`) {
		t.Fatalf("fallbacks: %s", r.Out)
	}
	// error chunk: close every block (thinking gets its signature), one error event typed from the upstream, nothing after
	r = chatRun(Options{Style: StyleShared, Model: "m"}, chat(`{"reasoning_content":"r"}`, ""),
		`data: {"error":{"type":"rate_limit_error","message":"slow down"}}`+"\n\n", chat(`{"content":"late"}`, `"stop"`), chatDone)
	w = want(startEv("m", 0, true, false), cbStart(0, thinkStart), thinkD(0, "r"), sigD(0), cbStop(0),
		`error|{"type": "error", "error": {"type": "rate_limit_error", "message": "slow down"}}`)
	if r.Out != w {
		t.Fatalf("got:\n%s\nwant:\n%s", r.Out, w)
	}
	// post-finish chunks are dropped and counted, with a warning
	var warns []string
	tx := NewChatToAnthropic(Options{Style: StyleShared, Model: "m", Clock: fixedClock, Warn: func(s string) { warns = append(warns, s) }})
	r = drive(tx, []string{chat(`{"content":"a"}`, `"stop"`), chat(`{"content":"b"}`, ""), chat(`{"tool_calls":[{"index":0,"id":"x","function":{"name":"n"}}]}`, ""),
		`data: {"usage":{"prompt_tokens":1}}` + "\n\n", chatDone}, nil)
	if strings.Contains(r.Out, `"b"`) || count(r.Out, "event: message_stop") != 1 || tx.Summary().DroppedAfterFinish != 2 || len(warns) != 2 || !strings.Contains(warns[0], "AFTER finish_reason") {
		t.Fatalf("dropped=%d warns=%v out=%s", tx.Summary().DroppedAfterFinish, warns, r.Out)
	}
	// force_done (EOF with no finish_reason): message_start when not started, blocks closed, tool_use only when a tool
	// block was open, usage from the last chunk seen
	r = chatRun(Options{Style: StyleShared, Model: "m"}, chatU(`{"tool_calls":[{"index":0,"id":"t","function":{"name":"f","arguments":"{"}}]}`, "", `{"prompt_tokens":5,"completion_tokens":2}`))
	w = want(startEv("m", 0, true, false), toolStart(0, "t", "f"), jsonD(0, "{"), cbStop(0), msgDelta("tool_use", use4(5, 2, 0)), stopEv)
	if r.Out != w {
		t.Fatalf("force_done tool: got:\n%s\nwant:\n%s", r.Out, w)
	}
	r = chatRun(Options{Style: StyleShared, Model: "m"}, chat(`{"content":"x"}`, ""))
	if !strings.Contains(r.Out, `"stop_reason": "end_turn"`) || !strings.HasSuffix(r.Out, stopSuffix()) {
		t.Fatalf("force_done text: %s", r.Out)
	}
}

func stopSuffix() string { return want(stopEv) }

func TestC_STREAMING_050_ChatToAnthropicEmptyStream(t *testing.T) {
	w := map[Style]string{
		StyleNvidia:     want(startEv("m", 7, true, false), cbStart(0, textStart), cbStop(0), msgDelta("end_turn", use4(7, 1, 0)), stopEv),
		StyleNous:       want(startEv("m", 0, true, false), msgDelta("end_turn", use4(0, 0, 0)), stopEv),
		StyleOpenRouter: want(startEv("m", 0, false, true), msgDelta("end_turn", `{"input_tokens": 0, "output_tokens": 0}`), stopEv),
		StyleShared:     want(startEv("m", 0, true, false), msgDelta("end_turn", use4(0, 0, 0)), stopEv),
	}
	for st, ww := range w {
		for _, in := range [][]string{nil, {""}, {chatDone}, {": heartbeat\n\n"}} {
			r := chatRun(Options{Style: st, Model: "m", InputTokens: 7}, in...)
			if r.Out != ww {
				t.Fatalf("%s in=%q\n got:\n%s\nwant:\n%s", st, in, r.Out, ww)
			}
		}
	}
	// finish-only stream (no content at all)
	for st, ww := range w {
		r := chatRun(Options{Style: st, Model: "m", InputTokens: 7}, chat(`{}`, `"stop"`))
		if r.Out != ww {
			t.Fatalf("%s finish-only\n got:\n%s\nwant:\n%s", st, r.Out, ww)
		}
	}
}

func TestC_STREAMING_042_ChatToAnthropicUsage(t *testing.T) {
	body := []string{chat(`{"content":"abcdefgh"}`, "")}
	// NVIDIA: message_start input_tokens is the local estimate; message_delta reports the upstream usage when present,
	// else the estimate (output = max(1, (chars+3)//4)); cache_read from prompt_tokens_details.cached_tokens; cache_creation 0
	r := chatRun(Options{Style: StyleNvidia, Model: "m", InputTokens: 12}, append(append([]string{}, body...), chat(`{}`, `"stop"`))...)
	if !strings.Contains(r.Out, startEv("m", 12, true, false)[len("message_start|"):]) || !strings.Contains(r.Out, msgDelta("end_turn", use4(12, 2, 0))[len("message_delta|"):]) {
		t.Fatalf("nvidia usage-less: %s", r.Out)
	}
	r = chatRun(Options{Style: StyleNvidia, Model: "m", InputTokens: 12}, append(append([]string{}, body...), chatU(`{}`, `"stop"`, `{"prompt_tokens":30,"completion_tokens":40,"prompt_tokens_details":{"cached_tokens":5}}`))...)
	if !strings.Contains(r.Out, msgDelta("end_turn", use4(30, 40, 5))[len("message_delta|"):]) {
		t.Fatalf("nvidia usage: %s", r.Out)
	}
	// usage arriving after finish_reason (usage_after mode) is still consumed by NVIDIA
	r = chatRun(Options{Style: StyleNvidia, Model: "m", InputTokens: 12}, body[0], chat(`{}`, `"stop"`),
		`data: {"id":"c","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":6,"completion_tokens":7}}`+"\n\n", chatDone)
	if !strings.Contains(r.Out, msgDelta("end_turn", use4(6, 7, 0))[len("message_delta|"):]) {
		t.Fatalf("nvidia usage_after: %s", r.Out)
	}
	// Nous: from the finish chunk only (late usage is ignored, cache fields default 0, input_tokens alias accepted)
	r = chatRun(Options{Style: StyleNous, Model: "m"}, body[0], chat(`{}`, `"stop"`), `data: {"choices":[],"usage":{"prompt_tokens":6,"completion_tokens":7}}`+"\n\n", chatDone)
	if !strings.Contains(r.Out, msgDelta("end_turn", use4(0, 0, 0))[len("message_delta|"):]) {
		t.Fatalf("nous usage_after: %s", r.Out)
	}
	r = chatRun(Options{Style: StyleNous, Model: "m"}, body[0], chatU(`{}`, `"stop"`, `{"input_tokens":2,"output_tokens":3,"cache_read_input_tokens":4}`))
	if !strings.Contains(r.Out, msgDelta("end_turn", use4(2, 3, 4))[len("message_delta|"):]) {
		t.Fatalf("nous aliases: %s", r.Out)
	}
	// OpenRouter: two-field usage everywhere; usage is read only from a chunk that has choices
	r = chatRun(Options{Style: StyleOpenRouter, Model: "m"}, body[0], chatU(`{}`, `"stop"`, `{"prompt_tokens":8,"completion_tokens":9,"total_tokens":17}`), chatDone)
	if !strings.Contains(r.Out, `"usage": {"input_tokens": 8, "output_tokens": 9}}`) {
		t.Fatalf("openrouter usage: %s", r.Out)
	}
	r = chatRun(Options{Style: StyleOpenRouter, Model: "m"}, body[0], chat(`{}`, `"stop"`), `data: {"object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":9}}`+"\n\n", chatDone)
	if !strings.Contains(r.Out, `"usage": {"input_tokens": 0, "output_tokens": 0}}`) {
		t.Fatalf("openrouter late usage: %s", r.Out)
	}
}
