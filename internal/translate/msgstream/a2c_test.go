// Parity: common/translations/shared.py:760-875; common/compat.py:323-338 | TRANSLATIONS-014, TRANSLATIONS-015, STREAMING-017, STREAMING-018, STREAMING-042, STREAMING-050
package msgstream

import (
	"errors"
	"strings"
	"testing"
)

// cc renders one expected chat.completion.chunk frame the way json.dumps (defaults) does.
func cc(delta, finish, extra string) string {
	return `data: {"id": "chatcmpl-1700000000000-deadbeef", "object": "chat.completion.chunk", "created": 1700000000, "model": "claude-x", "choices": [{"index": 0, "delta": ` +
		delta + `, "finish_reason": ` + finish + `}]` + extra + "}\n\n"
}

const doneFrame = "data: [DONE]\n\n"

// anthropicTurn is a recorded Anthropic stream: text, thinking with control tokens, two tools, usage, stop.
func anthropicTurn() string {
	return anth("message_start", `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":11,"output_tokens":1}}}`) +
		anth("ping", `{"type":"ping"}`) +
		anth("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi ü"}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":""}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"<|end_of_turn|>ab❓<thinking>"}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"回答"}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":""}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"zz"}}`) +
		anth("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		anth("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"get","input":{}}}`) +
		anth("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","name":null,"input":{}}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`) +
		anth("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":""}}`) +
		anth("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`) +
		anth("message_stop", `{"type":"message_stop"}`)
}

func anthropicTurnWant() string {
	return cc(`{"content": "Hi \u00fc"}`, "null", "") +
		cc(`{"reasoning_content": "ab"}`, "null", "") +
		cc(`{"reasoning_content": ""}`, "null", "") +
		cc(`{"tool_calls": [{"index": 1, "id": "toolu_1", "type": "function", "function": {"name": "get", "arguments": ""}}]}`, "null", "") +
		cc(`{"tool_calls": [{"index": 2, "id": "call_2", "type": "function", "function": {"name": "", "arguments": ""}}]}`, "null", "") +
		cc(`{"tool_calls": [{"index": 1, "function": {"arguments": "{\"a\":"}}]}`, "null", "") +
		cc(`{"tool_calls": [{"index": 2, "function": {"arguments": ""}}]}`, "null", "") +
		cc(`{}`, `"tool_calls"`, `, "usage": {"prompt_tokens": 0, "completion_tokens": 9, "total_tokens": 9}`) +
		doneFrame
}

func TestC_TRANSLATIONS_014_AnthropicToChatGolden(t *testing.T) {
	in := anthropicTurn()
	want := anthropicTurnWant()
	for _, chunks := range splitAll(in) {
		r := anthRun(chunks...)
		if r.Out != want || r.End != endEOF {
			t.Fatalf("chunks=%d end=%s\n got:\n%s\nwant:\n%s", len(chunks), r.End, r.Out, want)
		}
	}
	// no initial role chunk, no event: lines, exactly one [DONE]
	if strings.Contains(want, "event:") || strings.Contains(want, `"role"`) || count(want, "[DONE]") != 1 {
		t.Fatal("golden itself violates the contract")
	}
	// the id is constant for the stream and the model is the request model
	tx := NewAnthropicToChat("m-ü", fixedClock)
	if tx.ID() != "chatcmpl-1700000000000-deadbeef" {
		t.Fatalf("id %q", tx.ID())
	}
	r := drive(tx, []string{anth("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`), anth("message_stop", `{"type":"message_stop"}`)}, nil)
	if !strings.Contains(r.Out, `"model": "m-\u00fc"`) {
		t.Fatalf("model not ensure_ascii escaped: %s", r.Out)
	}
}

func TestC_TRANSLATIONS_014_LineParsing(t *testing.T) {
	// partial-line buffering, the event: fallback type, unparsable data dropped, CRLF framing, data without a space.
	in := "event: content_block_delta\r\ndata:{\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"a\"}}\r\n\r\n" +
		"data: {not json}\n\n" +
		"event: message_stop\ndata: {}\n\n"
	want := cc(`{"content": "a"}`, "null", "") + doneFrame
	for _, chunks := range splitAll(in) {
		if r := anthRun(chunks...); r.Out != want {
			t.Fatalf("chunks=%d\n got: %q\nwant: %q", len(chunks), r.Out, want)
		}
	}
	// a non-string type never matches a branch and never falls back to the event name
	r := anthRun("event: message_stop\ndata: {\"type\": 5}\n\n")
	if r.Out != cc(`{}`, "null", "")[:0]+errFrame("upstream stream ended without message_stop", "api_error") {
		t.Fatalf("got %q", r.Out)
	}
}

func errFrame(msg, typ string) string {
	return `data: {"error": {"message": "` + msg + `", "type": "` + typ + `", "code": "upstream_error"}}` + "\n\n"
}

func TestC_TRANSLATIONS_015_ErrorAndTruncation(t *testing.T) {
	text := anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`)
	cases := []struct {
		name, in, want string
		end            ended
	}{
		{"error event stops the stream", text + anth("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`) + text + anth("message_stop", `{"type":"message_stop"}`),
			cc(`{"content": "x"}`, "null", "") + errFrame("Overloaded", "overloaded_error"), endStop},
		{"non-dict error is str(err)", anth("error", `{"type":"error","error":"boom"}`), errFrame("boom", "api_error"), endStop},
		{"list error is repr", anth("error", `{"type":"error","error":["a",1]}`), errFrame("['a', 1]", "api_error"), endStop},
		{"missing error object", anth("error", `{"type":"error"}`), errFrame("upstream error", "api_error"), endStop},
		{"empty message and type", anth("error", `{"type":"error","error":{"message":"","type":null}}`), errFrame("upstream error", "api_error"), endStop},
		{"EOF without message_stop", text, cc(`{"content": "x"}`, "null", "") + errFrame("upstream stream ended without message_stop", "api_error"), endEOF},
		{"message_stop then EOF is clean", text + anth("message_stop", `{"type":"message_stop"}`), cc(`{"content": "x"}`, "null", "") + doneFrame, endEOF},
	}
	for _, c := range cases {
		for _, chunks := range splitAll(c.in) {
			r := anthRun(chunks...)
			if r.Out != c.want || r.End != c.end {
				t.Fatalf("%s chunks=%d end=%s\n got: %q\nwant: %q", c.name, len(chunks), r.End, r.Out, c.want)
			}
		}
	}
	// the message is cut to 2000 code points
	long := strings.Repeat("é", 2500)
	r := anthRun(anth("error", `{"type":"error","error":{"message":"`+long+`"}}`))
	want := errFrame(strings.Repeat(`\u00e9`, 2000), "api_error")
	if r.Out != want {
		t.Fatalf("truncation: got %d bytes want %d", len(r.Out), len(want))
	}
	// error frames are bare {"error":...} objects: no choices, never a finish chunk, never [DONE]
	if strings.Contains(r.Out, "choices") || strings.Contains(r.Out, "[DONE]") {
		t.Fatal("error frame must be bare")
	}
}

// TestAnthropicToChatConsumesHeartbeatComments proves ONLY the translator clause of TRANSLATIONS-016
// (translate_anthropic_stream_to_openai_chat: heartbeat comments are consumed by the line parser, never forwarded).
// It deliberately does not carry the TestC_TRANSLATIONS_016 prefix: the remaining clauses (insertion only at an
// event boundary, passthrough_anthropic_sse with add_heartbeats=False injecting nothing, response and key
// released exactly once) are owned by internal/pump (WP10) and a partial proof must not read as PASS for the ID.
// Interface request for WP10: add TestC_TRANSLATIONS_016_* aliases/tests there.
func TestAnthropicToChatConsumesHeartbeatComments(t *testing.T) {
	// layer 2 chains heartbeat -> translator: heartbeat comments are consumed by the line parser, never forwarded,
	// and never change the translation (the idle-gap insertion itself is the pump's, WP10).
	in := anthropicTurn()
	want := anthropicTurnWant()
	hb := ": heartbeat\n\n"
	var withHB strings.Builder
	for _, blk := range strings.SplitAfter(in, "\n\n") {
		withHB.WriteString(hb)
		withHB.WriteString(blk)
	}
	withHB.WriteString(hb)
	for _, chunks := range splitAll(withHB.String()) {
		r := anthRun(chunks...)
		if r.Out != want {
			t.Fatalf("chunks=%d\n got: %q\nwant: %q", len(chunks), r.Out, want)
		}
		if strings.Contains(r.Out, "heartbeat") {
			t.Fatal("heartbeat comment forwarded")
		}
	}
	// the chat-side translator ends a completed turn with exactly one [DONE] (STREAMING-016 matrix); the
	// passthrough (Anthropic wire) never appends one, which is the pump's native relay and not asserted here.
	r := anthRun(anth("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`), anth("message_stop", `{"type":"message_stop"}`))
	if count(r.Out, "[DONE]") != 1 {
		t.Fatalf("want exactly one [DONE]: %q", r.Out)
	}
}

func TestC_STREAMING_017_FinishAndUsageMapping(t *testing.T) {
	md := func(delta, usage string) string {
		u := ""
		if usage != "" {
			u = `,"usage":` + usage
		}
		return anth("message_delta", `{"type":"message_delta","delta":`+delta+u+`}`)
	}
	cases := []struct{ name, in, finish, extra string }{
		{"end_turn", md(`{"stop_reason":"end_turn"}`, ""), `"stop"`, ""},
		{"max_tokens", md(`{"stop_reason":"max_tokens"}`, ""), `"length"`, ""},
		{"tool_use", md(`{"stop_reason":"tool_use"}`, ""), `"tool_calls"`, ""},
		{"refusal", md(`{"stop_reason":"refusal"}`, ""), `"content_filter"`, ""},
		{"any other non-null is stop", md(`{"stop_reason":"pause_turn"}`, ""), `"stop"`, ""},
		{"non-string truthy is stop", md(`{"stop_reason":7}`, ""), `"stop"`, ""},
		{"null is null", md(`{"stop_reason":null}`, ""), `null`, ""},
		{"absent is null", md(`{}`, ""), `null`, ""},
		{"empty string is null", md(`{"stop_reason":""}`, ""), `null`, ""},
		{"usage with both", md(`{"stop_reason":"end_turn"}`, `{"input_tokens":4,"output_tokens":6}`), `"stop"`, `, "usage": {"prompt_tokens": 4, "completion_tokens": 6, "total_tokens": 10}`},
		{"usage output only defaults prompt to 0", md(`{"stop_reason":"end_turn"}`, `{"output_tokens":6}`), `"stop"`, `, "usage": {"prompt_tokens": 0, "completion_tokens": 6, "total_tokens": 6}`},
		{"empty usage object is absent", md(`{"stop_reason":"end_turn"}`, `{}`), `"stop"`, ""},
		{"float usage", md(`{"stop_reason":"end_turn"}`, `{"input_tokens":1.5,"output_tokens":2}`), `"stop"`, `, "usage": {"prompt_tokens": 1.5, "completion_tokens": 2, "total_tokens": 3.5}`},
	}
	for _, c := range cases {
		r := anthRun(c.in, anth("message_stop", `{"type":"message_stop"}`))
		if want := cc(`{}`, c.finish, c.extra) + doneFrame; r.Out != want {
			t.Fatalf("%s\n got: %q\nwant: %q", c.name, r.Out, want)
		}
	}
	// message_start, content_block_stop, ping and unknown events produce no output; the type falls back to the event name
	quiet := anth("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":3}}}`) +
		anth("content_block_stop", `{"type":"content_block_stop","index":0}`) + anth("ping", `{"type":"ping"}`) +
		anth("mystery", `{"type":"mystery"}`) + "event: ping\ndata: {}\n\n"
	r := anthRun(quiet, anth("message_stop", `{"type":"message_stop"}`))
	if r.Out != doneFrame {
		t.Fatalf("quiet events produced %q", r.Out)
	}
	// text/thinking starts are ignored, tool_use starts are not
	r = anthRun(anth("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`), anth("message_stop", `{"type":"message_stop"}`))
	if r.Out != doneFrame {
		t.Fatalf("thinking start produced %q", r.Out)
	}
	// the tool index is the Anthropic block index, never renumbered
	r = anthRun(anth("content_block_start", `{"type":"content_block_start","index":5,"content_block":{"type":"tool_use","id":"t","name":"n"}}`), anth("message_stop", `{"type":"message_stop"}`))
	if !strings.Contains(r.Out, `"index": 5`) {
		t.Fatalf("index renumbered: %s", r.Out)
	}
}

func TestC_STREAMING_018_ErrorAndAbnormalEOF(t *testing.T) {
	// an error event returns immediately: nothing after it is read, no finish chunk, no [DONE]
	r := anthRun(anth("error", `{"type":"error","error":{"type":"api_error","message":"x"}}`) + anth("message_stop", `{"type":"message_stop"}`))
	if r.Out != errFrame("x", "api_error") || r.End != endStop {
		t.Fatalf("got %q end=%s", r.Out, r.End)
	}
	// EOF without message_stop: the same frame shape with the fixed message
	r = anthRun(anth("ping", `{"type":"ping"}`))
	if r.Out != errFrame("upstream stream ended without message_stop", "api_error") || r.End != endEOF {
		t.Fatalf("got %q end=%s", r.Out, r.End)
	}
	// an unterminated last line is still read before the abnormal-EOF decision
	r = anthRun("data: {\"type\":\"message_stop\"}")
	if r.Out != doneFrame {
		t.Fatalf("tail message_stop: %q", r.Out)
	}
	r = anthRun("data: {\"type\":\"error\",\"error\":{\"message\":\"tail\"}}")
	if r.Out != errFrame("tail", "api_error") {
		t.Fatalf("tail error: %q", r.Out)
	}
	// when the underlying iterator raises the exception propagates: no frame at all
	tx := NewAnthropicToChat("m", fixedClock)
	r = drive(tx, []string{anth("ping", `{"type":"ping"}`)}, errors.New("connection reset"))
	if r.Out != "" || r.End != endFail {
		t.Fatalf("transport failure emitted %q", r.Out)
	}
	// a payload that is not a JSON object raises AttributeError in the reference (data.get): no frame, translator error
	for _, bad := range []string{`[1]`, `"s"`, `5`, `null`, `true`} {
		r = anthRun("data: " + bad + "\n\n")
		if r.Out != "" || r.End != endFail || r.Err == nil || !strings.Contains(r.Err.Error(), "object has no attribute 'get'") {
			t.Fatalf("%s: out=%q end=%s err=%v", bad, r.Out, r.End, r.Err)
		}
	}
	// heartbeat comments pass through the line parser harmlessly
	r = anthRun(": heartbeat\n\n", anth("message_stop", `{"type":"message_stop"}`), ": heartbeat\n\n")
	if r.Out != doneFrame {
		t.Fatalf("heartbeat: %q", r.Out)
	}
	// the translator is idle after it ended: a late frame is ignored
	if stop, err := tx.Frame(frameOf("data: {}\n\n"), func([]byte) { t.Fatal("emitted after end") }); !stop || err != nil {
		t.Fatalf("stop=%v err=%v", stop, err)
	}
}

func TestC_STREAMING_042_AnthropicToChatUsage(t *testing.T) {
	// usage object on the finish chunk comes from message_delta.usage; message_start usage is never captured
	r := anthRun(anth("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":99,"output_tokens":1}}}`),
		anth("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`),
		anth("message_stop", `{"type":"message_stop"}`))
	if want := cc(`{}`, `"stop"`, `, "usage": {"prompt_tokens": 0, "completion_tokens": 4, "total_tokens": 4}`) + doneFrame; r.Out != want {
		t.Fatalf("got %q", r.Out)
	}
	// key absent when message_delta carried no usage
	r = anthRun(anth("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`), anth("message_stop", `{"type":"message_stop"}`))
	if strings.Contains(r.Out, "usage") {
		t.Fatalf("usage invented: %q", r.Out)
	}
	// a null usage field mirrors Python: None + int raises TypeError
	r = anthRun(anth("message_delta", `{"type":"message_delta","delta":{},"usage":{"input_tokens":null,"output_tokens":1}}`))
	if r.End != endFail || r.Err == nil || !strings.Contains(r.Err.Error(), "unsupported operand type(s) for +: 'NoneType' and 'int'") {
		t.Fatalf("end=%s err=%v", r.End, r.Err)
	}
}

func TestC_STREAMING_050_AnthropicToChatEmptyStream(t *testing.T) {
	// zero bytes: a single error frame, no [DONE]
	r := anthRun()
	if r.Out != errFrame("upstream stream ended without message_stop", "api_error") || r.End != endEOF || strings.Contains(r.Out, "[DONE]") {
		t.Fatalf("got %q end=%s", r.Out, r.End)
	}
	r = anthRun("")
	if r.Out != errFrame("upstream stream ended without message_stop", "api_error") {
		t.Fatalf("got %q", r.Out)
	}
}
