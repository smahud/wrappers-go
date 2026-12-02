// Parity: nvidia-python/src/main.py:1038-1148, nous/src/main.py:2846-2905, openrouter/src/main.py:1037-1111 | STREAMING-041
package pump

import (
	"strings"
	"testing"
	"time"
)

const (
	openaiUsage    = "data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":22,\"total_tokens\":33,\"prompt_tokens_details\":{\"cached_tokens\":5}}}\n\n"
	anthropicStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":40,\"output_tokens\":1,\"cached_tokens\":9}}}\n\n"
	anthropicDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":77}}\n\n"
	responsesDone  = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":4}}}\n\n"
)

func sniffOf(t *testing.T, mode UsageMode, wire string, size int) Usage {
	t.Helper()
	rec := newRecW()
	out, err := Native(hw(rec), 200, nil, newChunkSrc(nil, splitChunks(wire, size)...).Source(), Opts{Usage: mode})
	if err != nil {
		t.Fatal(err)
	}
	if string(rec.body()) != wire { // pass-through: telemetry never touches the client bytes
		t.Fatalf("sniffer changed the stream: %q", rec.body())
	}
	return out.Usage
}

// TestC_STREAMING_041_usage_shapes_generic: the Nous/OpenRouter sniffer understands top-level usage (OpenAI chat or
// Anthropic message_delta), message.usage (message_start) and response.usage (response.completed) and keeps the
// max over every frame, whatever the chunking.
func TestC_STREAMING_041_usage_shapes_generic(t *testing.T) {
	cases := []struct {
		name string
		wire string
		want Usage
	}{
		{"openai_chat", "data: {\"choices\":[{\"delta\":{}}]}\n\n" + openaiUsage + "data: [DONE]\n\n", Usage{Prompt: 11, Completion: 22}},
		{"anthropic", anthropicStart + anthropicDelta, Usage{Prompt: 40, Completion: 77}},
		{"responses", responsesDone, Usage{Prompt: 3, Completion: 4}},
		{"max_not_last", "data: {\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":60}}\n\ndata: {\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":6}}\n\n", Usage{Prompt: 50, Completion: 60}},
		{"both_names_max", "data: {\"usage\":{\"input_tokens\":7,\"prompt_tokens\":9,\"output_tokens\":8,\"completion_tokens\":2}}\n\n", Usage{Prompt: 9, Completion: 8}},
		{"null_and_zero_values", "data: {\"usage\":{\"prompt_tokens\":null,\"completion_tokens\":0,\"input_tokens\":4}}\n\n", Usage{Prompt: 4}},
		{"string_numbers", "data: {\"usage\":{\"prompt_tokens\":\"12\",\"completion_tokens\":\"3\"}}\n\n", Usage{Prompt: 12, Completion: 3}},
		{"usage_beats_message", "data: {\"usage\":{\"prompt_tokens\":1},\"message\":{\"usage\":{\"prompt_tokens\":99}}}\n\n", Usage{Prompt: 1}},
		{"non_object_usage_falls_through", "data: {\"usage\":5,\"message\":{\"usage\":{\"prompt_tokens\":8}}}\n\n", Usage{Prompt: 8}},
		{"bad_value_abandons_frame", "data: {\"usage\":{\"prompt_tokens\":\"x\",\"completion_tokens\":9}}\n\n", Usage{}},
		{"unparsable_and_comments_ignored", ": c\n\ndata: {not json\n\ndata: [DONE]\n\ndata: 5\n\n" + openaiUsage, Usage{Prompt: 11, Completion: 22}},
		{"crlf_lines", strings.ReplaceAll(openaiUsage, "\n", "\r\n"), Usage{Prompt: 11, Completion: 22}},
		{"data_without_space", "data:{\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":3}}\n\n", Usage{Prompt: 2, Completion: 3}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			for _, size := range []int{1, 3, 7, 64, len(tc.wire) + 1} {
				if got := sniffOf(t, UsageGeneric, tc.wire, size); got != tc.want {
					t.Fatalf("chunk size %d: usage %+v want %+v", size, got, tc.want)
				}
			}
			// every single split point
			for k := 1; k < len(tc.wire); k++ {
				rec := newRecW()
				out, err := Native(hw(rec), 200, nil, newChunkSrc(nil, tc.wire[:k], tc.wire[k:]).Source(), Opts{Usage: UsageGeneric})
				if err != nil || out.Usage != tc.want || string(rec.body()) != tc.wire {
					t.Fatalf("split@%d: usage %+v (%v)", k, out.Usage, err)
				}
			}
		})
	}
}

// TestC_STREAMING_041_usage_nvidia_variant: the NVIDIA sniffer folds usage, message.usage and response.usage of
// every frame (max), reads cached tokens (prompt_tokens_details.cached_tokens or cached_tokens), skips a name whose
// value does not convert and parses the unterminated residual line at close.
func TestC_STREAMING_041_usage_nvidia_variant(t *testing.T) {
	cases := []struct {
		name string
		wire string
		want Usage
	}{
		{"openai_cached", openaiUsage, Usage{Prompt: 11, Completion: 22, Cached: 5}},
		{"anthropic_cached", anthropicStart + anthropicDelta, Usage{Prompt: 40, Completion: 77, Cached: 9}},
		{"responses", responsesDone, Usage{Prompt: 3, Completion: 4}},
		{"all_three_in_one_frame", "data: {\"usage\":{\"prompt_tokens\":1},\"message\":{\"usage\":{\"prompt_tokens\":6}},\"response\":{\"usage\":{\"completion_tokens\":8}}}\n\n", Usage{Prompt: 6, Completion: 8}},
		{"fallthrough_to_next_name", "data: {\"usage\":{\"input_tokens\":\"abc\",\"prompt_tokens\":13}}\n\n", Usage{Prompt: 13}},
		{"negative_clamped", "data: {\"usage\":{\"prompt_tokens\":-4,\"completion_tokens\":2}}\n\n", Usage{Completion: 2}},
		{"details_object_wins", "data: {\"usage\":{\"prompt_tokens_details\":{\"cached_tokens\":2},\"cached_tokens\":50}}\n\n", Usage{Cached: 2}},
		{"direct_cached_tokens", "data: {\"usage\":{\"cached_tokens\":6}}\n\n", Usage{Cached: 6}},
		{"residual_without_newline", "data: {\"x\":1}\n\ndata: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20}}", Usage{Prompt: 10, Completion: 20}},
		{"residual_done_ignored", openaiUsage + "data: [DONE]", Usage{Prompt: 11, Completion: 22, Cached: 5}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			for _, size := range []int{1, 5, len(tc.wire) + 1} {
				if got := sniffOf(t, UsageNvidia, tc.wire, size); got != tc.want {
					t.Fatalf("chunk size %d: usage %+v want %+v", size, got, tc.want)
				}
			}
		})
	}
	// the Nous/OpenRouter sniffers drop the unterminated residual line
	if got := sniffOf(t, UsageGeneric, "data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20}}", 4); got != (Usage{}) {
		t.Fatalf("generic sniffer parsed a residual line: %+v", got)
	}
	if u := (Usage{Prompt: 3, Completion: 4}); u.Total() != 7 {
		t.Fatal("Total")
	}
}

// TestC_STREAMING_041_usage_off_and_oversized_line: UsageOff reports nothing; a line beyond the sniff bound is
// dropped from telemetry without touching a single forwarded byte or the lines after it.
func TestC_STREAMING_041_usage_off_and_oversized_line(t *testing.T) {
	if got := sniffOf(t, UsageOff, openaiUsage, 9); got != (Usage{}) {
		t.Fatalf("UsageOff reported %+v", got)
	}
	big := "data: {\"pad\":\"" + strings.Repeat("x", maxSniffLine+10) + "\"}\n\n" + openaiUsage
	if got := sniffOf(t, UsageGeneric, big, 1<<16); got != (Usage{Prompt: 11, Completion: 22}) {
		t.Fatalf("usage after an oversized line: %+v", got)
	}
}

// TestC_STREAMING_041_recorded_on_client_disconnect: the outcome (and OnFinish, the telemetry hook) carries the
// usage seen so far even when the client disconnects, and recording never raises into the stream.
func TestC_STREAMING_041_recorded_on_client_disconnect(t *testing.T) {
	rec := newRecW()
	rec.failAfter = 1 // the second write fails: the client is gone after the usage frame
	cs := newChunkSrc(nil, anthropicStart, anthropicDelta, "data: [DONE]\n\n")
	var fin finishCount
	out, err := Native(hw(rec), 200, nil, cs.Source(), Opts{Usage: UsageNvidia, OnFinish: fin.fn()})
	if err == nil || out.End != EndClientGone {
		t.Fatalf("expected client gone, got %v %+v", err, out)
	}
	if fin.n != 1 || fin.out.Usage != (Usage{Prompt: 40, Completion: 77, Cached: 9}) {
		t.Fatalf("finish %d usage %+v", fin.n, fin.out.Usage)
	}
	// translated runner: same
	rec = newRecW()
	rec.failAfter = 0
	st := &stubTx{echo: true}
	var fin2 finishCount
	out, _ = Translated(hw(rec), 200, nil, newChunkSrc(nil, openaiUsage).Source(), st, Opts{Usage: UsageGeneric, OnFinish: fin2.fn()})
	if out.End != EndClientGone || fin2.out.Usage != (Usage{Prompt: 11, Completion: 22}) {
		t.Fatalf("translated: %+v", fin2.out)
	}
}

// TestC_STREAMING_041_outcome_counters: first-byte latency, chunk/byte counters and the status the telemetry
// (metrics.record_request streaming=1, ttft_ms) needs.
func TestC_STREAMING_041_outcome_counters(t *testing.T) {
	rec := newRecW()
	clk := newFakeClock()
	src := newPipeSrc()
	var out Outcome
	wait := runAsync(func() { out, _ = Native(hw(rec), 201, nil, src.Source(), Opts{Clock: clk}) })
	waitFor(t, "head", func() bool { return rec.statusCode() == 201 })
	clk.Advance(1500 * time.Millisecond) // 1.5 s before the first byte
	_ = src.Write("data: a\n\n")
	_ = src.Write("data: bb\n\n")
	waitFor(t, "chunks", func() bool { return rec.nWrites() == 2 })
	src.End()
	wait(t)
	if out.Status != 201 || out.Chunks != 2 || out.BytesIn != 19 || out.BytesOut != 19 || out.FirstByte.Milliseconds() != 1500 {
		t.Fatalf("outcome %+v (first byte %v)", out, out.FirstByte)
	}
}
