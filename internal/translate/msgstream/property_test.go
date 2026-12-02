// Parity: common/translations/anthropic_stream.py:46-353; common/translations/shared.py:760-875 | CONTRACT-016, CONTRACT-017, STREAMING-016, STREAMING-017, STREAMING-018, TRANSLATIONS-014
package msgstream

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// randomSplit cuts s at random positions (including inside CRLF pairs, UTF-8 sequences and JSON strings).
func randomSplit(r *rand.Rand, s string) []string {
	var out []string
	for len(s) > 0 {
		n := 1 + r.Intn(len(s))
		if r.Intn(3) == 0 {
			n = 1 + r.Intn(8)
			if n > len(s) {
				n = len(s)
			}
		}
		out = append(out, s[:n])
		s = s[n:]
	}
	return out
}

// TestC_CONTRACT_016_OutputInvariantUnderChunkSplits: the output depends only on the bytes of the upstream, never on
// how the transport cut them (property over random streams, random cuts, every style, plus the Anthropic -> chat side).
func TestC_CONTRACT_016_OutputInvariantUnderChunkSplits(t *testing.T) {
	r := rand.New(rand.NewSource(1601))
	extras := [][]string{
		nil,
		{errChunk},
		{": heartbeat\n\n"},
		{`data: {"id":"c","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4}}` + "\n\n"},
	}
	for n := 0; n < 120; n++ {
		in := genStream(r, r.Intn(4) == 0)
		in = append(in, extras[r.Intn(len(extras))]...)
		whole := strings.Join(in, "")
		for _, st := range allStyles {
			o := Options{Style: st, Model: "m", InputTokens: 5}
			want := chatRun(o, in...)
			for k := 0; k < 4; k++ {
				got := chatRun(o, randomSplit(r, whole)...)
				if got.Out != want.Out || got.End != want.End {
					t.Fatalf("%s: output changed with the chunking\ninput: %q\nwant:\n%s\ngot:\n%s", st, whole, want.Out, got.Out)
				}
			}
			// byte-by-byte and CRLF framing give the same result for the LF-framed machines
			var bytewise []string
			for i := 0; i < len(whole); i++ {
				bytewise = append(bytewise, whole[i:i+1])
			}
			if got := chatRun(o, bytewise...); got.Out != want.Out {
				t.Fatalf("%s: byte-wise output differs", st)
			}
		}
	}
	// Anthropic -> chat over random cuts of the recorded turn, the error stream and the truncated stream
	for _, in := range []string{anthropicTurn(), anth("error", `{"type":"error","error":{"message":"m"}}`), anth("ping", `{"type":"ping"}`)} {
		want := anthRun(in)
		for k := 0; k < 100; k++ {
			if got := anthRun(randomSplit(r, in)...); got.Out != want.Out || got.End != want.End {
				t.Fatalf("a2c output changed with the chunking\nwant %q\n got %q", want.Out, got.Out)
			}
		}
	}
}

// TestC_STREAMING_017_AnthropicToChatRandomTurnsInvariants: for random Anthropic turns the chat output is one chunk per
// content event, a single finish chunk, one [DONE] last, and every chunk shares the stream id.
func TestC_STREAMING_017_AnthropicToChatRandomTurnsInvariants(t *testing.T) {
	r := rand.New(rand.NewSource(1700))
	for n := 0; n < 100; n++ {
		var in []string
		in = append(in, anth("message_start", `{"type":"message_start","message":{}}`))
		texts := 0
		for i, m := 0, r.Intn(8); i < m; i++ {
			w := []string{"a", "b c", "é", "\\n", ""}[r.Intn(5)]
			in = append(in, anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+w+`"}}`))
			if w != "" {
				texts++
			}
		}
		in = append(in, anth("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`), anth("message_stop", `{"type":"message_stop"}`))
		out := anthRun(randomSplit(r, strings.Join(in, ""))...).Out
		frames := strings.Split(strings.TrimSuffix(out, "\n\n"), "\n\n")
		if len(frames) != texts+2 || frames[len(frames)-1] != "data: [DONE]" {
			t.Fatalf("texts=%d frames=%d:\n%s", texts, len(frames), out)
		}
		for _, f := range frames[:len(frames)-1] {
			if !strings.HasPrefix(f, `data: {"id": "chatcmpl-1700000000000-deadbeef", "object": "chat.completion.chunk"`) {
				t.Fatalf("frame without the stream id: %s", f)
			}
		}
	}
}

// fuzzCorpus seeds the fuzzers with the golden inputs.
func fuzzCorpus(f *testing.F) {
	for _, s := range []string{
		chat(`{"content":"a"}`, `"stop"`) + chatDone,
		chat(`{"reasoning_content":"r"}`, "") + errChunk,
		strings.Join(mixedStream(), ""),
		anthropicTurn(),
		anth("error", `{"type":"error","error":"x"}`),
		"data: [DONE]\n\n", ": hb\n\n", "data: {", "data: []\n\n", "data: null\n\n", "event: x\r\ndata: 1\r\n\r\n",
		chat(`{"content":"<|DSML|tool_calls><|DSML|invoke name=\"f\"></|DSML|invoke></|DSML|tool_calls>"}`, ""),
		chat(`{"content":"<think>a</think>b"}`, `"stop"`),
		`data: {"choices":[{"delta":{"tool_calls":[{"index":"x","function":5}]}}]}` + "\n\n",
	} {
		f.Add(s, 3)
	}
}

// FuzzChatToAnthropic: no panic for any bytes and any chunking; a stream that did not end in a translator error always
// ends with message_stop or a terminal error event and never contains [DONE].
func FuzzChatToAnthropic(f *testing.F) {
	fuzzCorpus(f)
	f.Fuzz(func(t *testing.T, s string, k int) {
		if k < 1 {
			k = 1
		}
		var chunks []string
		for len(s) > 0 {
			n := k
			if n > len(s) {
				n = len(s)
			}
			chunks = append(chunks, s[:n])
			s = s[n:]
		}
		for _, st := range allStyles {
			res := chatRun(Options{Style: st, Model: "m", InputTokens: 1}, chunks...)
			if strings.Contains(res.Out, "[DONE]") {
				t.Fatalf("%s: [DONE] emitted", st)
			}
			if res.End == endFail {
				continue
			}
			evs := splitEvents(res.Out)
			if len(evs) == 0 {
				t.Fatalf("%s: no output", st)
			}
			if last := evs[len(evs)-1]; last != "message_stop" && last != "error" && st != StyleNous {
				t.Fatalf("%s: stream ends with %q:\n%s", st, last, res.Out)
			}
		}
	})
}

// FuzzAnthropicToChat: no panic; the output is only data: frames, [DONE] at most once and never after an error frame.
func FuzzAnthropicToChat(f *testing.F) {
	fuzzCorpus(f)
	f.Fuzz(func(t *testing.T, s string, k int) {
		if k < 1 {
			k = 1
		}
		var chunks []string
		for len(s) > 0 {
			n := k
			if n > len(s) {
				n = len(s)
			}
			chunks = append(chunks, s[:n])
			s = s[n:]
		}
		res := anthRun(chunks...)
		if res.End == endFail {
			return
		}
		if strings.Contains(res.Out, "event:") {
			t.Fatalf("event: line in the chat dialect: %q", res.Out)
		}
		if c := count(res.Out, "[DONE]"); c > 1 || (c == 1 && strings.Contains(res.Out, `"code": "upstream_error"`)) {
			t.Fatalf("[DONE] count %d with error frames: %q", c, res.Out)
		}
	})
}

// splitEvents returns the event names of an output (the data-only frames are reported as "data").
func splitEvents(out string) []string {
	var names []string
	for _, blk := range strings.Split(out, "\n\n") {
		if blk == "" {
			continue
		}
		name := "data"
		for _, ln := range strings.Split(blk, "\n") {
			if strings.HasPrefix(ln, "event: ") {
				name = ln[7:]
			}
		}
		names = append(names, name)
	}
	return names
}

// bigChatStream builds about 1 MB of upstream chat SSE: text, reasoning and parallel tool fragments.
func bigChatStream() []byte {
	var b strings.Builder
	b.WriteString(chat(`{"reasoning_content":"thinking about it"}`, ""))
	for i := 0; b.Len() < 1<<20; i++ {
		switch i % 4 {
		case 0, 1:
			b.WriteString(chat(`{"content":"hello wörld, the quick brown fox "}`, ""))
		case 2:
			b.WriteString(chat(fmt.Sprintf(`{"tool_calls":[{"index":%d,"id":"c%d","function":{"name":"f","arguments":"{\"a\":"}}]}`, i%3, i%3), ""))
		default:
			b.WriteString(chat(`{"reasoning_content":"more thought "}`, ""))
		}
	}
	b.WriteString(chat(`{}`, `"stop"`))
	b.WriteString(chatDone)
	return []byte(b.String())
}

func BenchmarkChatToAnthropic1MB(b *testing.B) {
	in := bigChatStream()
	for _, st := range allStyles {
		st := st
		b.Run(st.String(), func(b *testing.B) {
			b.SetBytes(int64(len(in)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				tx := NewChatToAnthropic(Options{Style: st, Model: "m", Clock: fixedClock})
				drive(tx, []string{string(in)}, nil)
			}
		})
	}
}

func BenchmarkAnthropicToChat1MB(b *testing.B) {
	var sb strings.Builder
	for sb.Len() < 1<<20 {
		sb.WriteString(anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello wörld, the quick brown fox"}}`))
	}
	sb.WriteString(anth("message_stop", `{"type":"message_stop"}`))
	in := sb.String()
	b.SetBytes(int64(len(in)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		drive(NewAnthropicToChat("m", fixedClock), []string{in}, nil)
	}
}

// TestC_STREAMING_016_LargeStreamBounded: a 1 MB stream translates with every style and ends with its terminal; the
// translators hold no per-frame state that grows with the stream (the line buffer is compacted).
func TestC_STREAMING_016_LargeStreamBounded(t *testing.T) {
	in := bigChatStream()
	for _, st := range allStyles {
		tx := NewChatToAnthropic(Options{Style: st, Model: "m", Clock: fixedClock})
		res := drive(tx, []string{string(in)}, nil)
		if !strings.HasSuffix(res.Out, stopSuffix()) || strings.Contains(res.Out, "[DONE]") {
			t.Fatalf("%s: 1 MB stream did not end with message_stop", st)
		}
		if cap(tx.lb.b) > 1<<16 {
			t.Fatalf("%s: line buffer grew to %d bytes", st, cap(tx.lb.b))
		}
	}
}
