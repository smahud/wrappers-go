// Parity: tests for common/translations/shared.py:555-757; tests/test_protocol_conversion_matrix.py:17-130; tests/test_thinking_signature_contract.py | TRANSLATIONS-012, TRANSLATIONS-013, TRANSLATIONS-029, CONTRACT-053
package messages

import (
	"strings"
	"testing"
)

func a2o(t *testing.T, in, model string) string {
	t.Helper()
	o := mo(t, in)
	before := string(o.Bytes())
	out := AnthropicToOpenAIResponse(o, model)
	if string(o.Bytes()) != before {
		t.Fatal("input mutated")
	}
	matches(t, `^chatcmpl-5000-[0-9a-f]{12}$`, mustStr(t, out, "id"))
	out.Set("id", "ID")
	return string(out.Bytes())
}

func TestC_TRANSLATIONS_012_anthropic_to_openai_response(t *testing.T) {
	pinClock(t, 5000, 7)
	// tests/test_protocol_conversion_matrix.py::test_anthropic_to_openai_response_conversion
	got := a2o(t, `{"id":"msg_12345","type":"message","role":"assistant","model":"claude-3-5-sonnet-20241022","content":[
		{"type":"thinking","thinking":"Let me think about this."},{"type":"text","text":"Hello world!"},
		{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"location":"Berlin"}}],
		"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":20}}`, "")
	eqStr(t, got, `{"id":"ID","object":"chat.completion","created":7,"model":"claude-3-5-sonnet-20241022","choices":[{"index":0,"message":{"role":"assistant","content":"Hello world!","reasoning_content":"Let me think about this.","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"get_weather","arguments":"{\"location\": \"Berlin\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)

	// already OpenAI (has choices) => returned unchanged (idempotent); the id never derives from msg_
	oai := mo(t, `{"id":"chatcmpl-123","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}]}`)
	if AnthropicToOpenAIResponse(oai, "m") != oai {
		t.Fatal("choices-bearing object must be returned unchanged")
	}
	if AnthropicToOpenAIResponse(nil, "m") != nil {
		t.Fatal("nil must pass through")
	}

	// model fallback, string content, empty content => "" (no tool calls), cache tokens ignored, redacted_thinking ignored
	eqStr(t, a2o(t, `{"content":"plain","usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":99,"cache_creation_input_tokens":5}}`, "req-model"),
		`{"id":"ID","object":"chat.completion","created":7,"model":"req-model","choices":[{"index":0,"message":{"role":"assistant","content":"plain"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)
	eqStr(t, a2o(t, `{"model":"","content":[{"type":"redacted_thinking","data":"x"},{"type":"server_tool_use","id":"s"}],"stop_reason":"end_turn"}`, ""),
		`{"id":"ID","object":"chat.completion","created":7,"model":"","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)

	// tool-only: content null; finish mapping table; unknown/missing stop_reason follows tool presence
	for stop, want := range map[string]string{"end_turn": "stop", "stop_sequence": "stop", "max_tokens": "length", "tool_use": "tool_calls", "refusal": "content_filter", "pause_turn": "tool_calls"} {
		got := a2o(t, `{"content":[{"type":"tool_use","name":"f","input":{}}],"stop_reason":"`+stop+`"}`, "m")
		if !strings.Contains(got, `"content":null`) || !strings.Contains(got, `"finish_reason":"`+want+`"`) {
			t.Fatalf("stop_reason %s: %s", stop, got)
		}
	}
	got = a2o(t, `{"content":[{"type":"text","text":"x"}],"stop_reason":"pause_turn"}`, "m")
	if !strings.Contains(got, `"finish_reason":"stop"`) {
		t.Fatalf("%s", got)
	}

	// tool_use: missing id => call_<n> (n = calls so far), string input passes through, non-ASCII input is ensure_ascii
	eqStr(t, a2o(t, `{"content":[{"type":"tool_use","name":"a","input":{"k":"é"}},{"type":"tool_use","name":"b","input":"{\"raw\":1}"},{"type":"tool_use","name":"c"}]}`, "m"),
		`{"id":"ID","object":"chat.completion","created":7,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[`+
			`{"id":"call_0","type":"function","function":{"name":"a","arguments":"{\"k\": \"\\u00e9\"}"}},`+
			`{"id":"call_1","type":"function","function":{"name":"b","arguments":"{\"raw\":1}"}},`+
			`{"id":"call_2","type":"function","function":{"name":"c","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)

	// reasoning blocks accumulate, text without key skipped, "reasoning" alias works
	eqStr(t, a2o(t, `{"content":[{"type":"thinking","thinking":"a"},{"type":"reasoning","reasoning":"b"},{"type":"text"},{"type":"text","text":"x"},{"type":"text","text":"y"}]}`, "m"),
		`{"id":"ID","object":"chat.completion","created":7,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"xy","reasoning_content":"ab"},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)

	// JSON wrapper: non-object passes through, object converts
	b, err := AnthropicToOpenAIResponseJSON([]byte(`[1,2]`), "m")
	if err != nil || string(b) != `[1,2]` {
		t.Fatalf("%s %v", b, err)
	}
	if _, err := AnthropicToOpenAIResponseJSON([]byte(`{`), "m"); err == nil {
		t.Fatal("invalid JSON must error")
	}
	b, _ = AnthropicToOpenAIResponseJSON([]byte(`{"content":"z"}`), "m")
	if !strings.Contains(string(b), `"content":"z"`) {
		t.Fatalf("%s", b)
	}
}

func mustStr(t *testing.T, o interface{ Str(string) (string, bool) }, k string) string {
	t.Helper()
	s, ok := o.Str(k)
	if !ok {
		t.Fatalf("missing string %s", k)
	}
	return s
}

func o2a(t *testing.T, in, model, reqID string) string {
	t.Helper()
	o := mo(t, in)
	before := string(o.Bytes())
	out := OpenAIToAnthropicResponse(o, model, reqID)
	if string(o.Bytes()) != before {
		t.Fatal("input mutated")
	}
	return string(out.Bytes())
}

const sigJSON = `"signature":"d3JhcHBlci10aGlua2luZy12MQ=="`

func TestC_TRANSLATIONS_013_openai_to_anthropic_response(t *testing.T) {
	pinClock(t, 5000, 7)
	// tests/test_protocol_conversion_matrix.py::test_openai_to_anthropic_response_conversion
	got := o2a(t, `{"id":"chatcmpl-999","object":"chat.completion","model":"meta/llama-3.1-8b-instruct","choices":[{"index":0,"message":{
		"role":"assistant","content":"Hello user!","reasoning_content":"Internal reasoning step",
		"tool_calls":[{"id":"call_abc","type":"function","function":{"name":"calculate","arguments":"{\"x\": 42}"}}]},"finish_reason":"tool_calls"}],
		"usage":{"prompt_tokens":15,"completion_tokens":25}}`, "", "")
	eqStr(t, got, `{"id":"msg_chatcmpl-999","type":"message","role":"assistant","model":"meta/llama-3.1-8b-instruct","content":[`+
		`{"type":"thinking","thinking":"Internal reasoning step",`+sigJSON+`},{"type":"text","text":"Hello user!"},`+
		`{"type":"tool_use","id":"call_abc","name":"calculate","input":{"x":42}}],"stop_reason":"tool_use","stop_sequence":null,`+
		`"usage":{"input_tokens":15,"output_tokens":25,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`)

	// already Anthropic (type=message with content) => unchanged
	an := mo(t, `{"id":"msg_existing","type":"message","role":"assistant","content":[{"type":"text","text":"Already Anthropic"}]}`)
	if OpenAIToAnthropicResponse(an, "m", "") != an {
		t.Fatal("message must pass through")
	}
	// type=message without content is converted (like the reference)
	if !strings.Contains(o2a(t, `{"type":"message"}`, "m", ""), `"content":[{"type":"text","text":""}]`) {
		t.Fatal("type=message without content must convert")
	}

	// reasoning-only reply yields only the thinking block; nothing at all yields one empty text block
	eqStr(t, o2a(t, `{"choices":[{"message":{"content":"","reasoning_content":"r"},"finish_reason":"stop"}]}`, "m", "req"),
		`{"id":"msg_req","type":"message","role":"assistant","model":"m","content":[{"type":"thinking","thinking":"r",`+sigJSON+`}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`)
	eqStr(t, o2a(t, `{"choices":[{"message":{"content":null}}]}`, "m", "msg_x"),
		`{"id":"msg_x","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":""}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`)
	// no choices at all
	if !strings.Contains(o2a(t, `{}`, "m", ""), `"content":[{"type":"text","text":""}]`) {
		t.Fatal("empty response")
	}

	// inline think extraction when no reasoning field exists; reasoning present => only trailing closers stripped
	got = o2a(t, `{"choices":[{"message":{"content":"<think>plan</think>answer"},"finish_reason":"stop"}]}`, "m", "r")
	if !strings.Contains(got, `"content":[{"type":"thinking","thinking":"plan",`+sigJSON+`},{"type":"text","text":"answer"}]`) {
		t.Fatalf("%s", got)
	}
	got = o2a(t, `{"choices":[{"message":{"content":"<think>keep</think>answer</think>\n","reasoning":"r"},"finish_reason":"stop"}]}`, "m", "r")
	if !strings.Contains(got, `"content":[{"type":"thinking","thinking":"r",`+sigJSON+`},{"type":"text","text":"<think>keep</think>answer"}]`) {
		t.Fatalf("%s", got)
	}
	// mid-prose tag mention stays literal
	got = o2a(t, `{"choices":[{"message":{"content":"talks about <think> tags"}}]}`, "m", "r")
	if !strings.Contains(got, `"content":[{"type":"text","text":"talks about <think> tags"}]`) {
		t.Fatalf("%s", got)
	}
	// list content is not normalised and passes through
	got = o2a(t, `{"choices":[{"message":{"content":[{"type":"text","text":"p"}]}}]}`, "m", "r")
	if !strings.Contains(got, `"content":[{"type":"text","text":[{"type":"text","text":"p"}]}]`) {
		t.Fatalf("%s", got)
	}

	// DSML leakage: clean text block then tool_use blocks; finish None + tool_use => tool_use
	got = o2a(t, `{"choices":[{"message":{"content":"before <|DSML|tool_calls><|DSML|invoke name=\"run\"><|DSML|parameter name=\"a\">1</|DSML|parameter></|DSML|invoke></|DSML|tool_calls> after"}}]}`, "m", "r")
	if !strings.Contains(got, `"content":[{"type":"text","text":"before  after"},{"type":"tool_use","id":"toolu_dsml_5000_`) ||
		!strings.Contains(got, `"name":"run","input":{"a":"1"}}],"stop_reason":"tool_use"`) {
		t.Fatalf("%s", got)
	}
	// DSML-only text: no empty text block
	got = o2a(t, `{"choices":[{"message":{"content":"<|DSML|tool_calls><|DSML|invoke name=\"run\"></|DSML|invoke></|DSML|tool_calls>"}}]}`, "m", "r")
	if !strings.Contains(got, `"content":[{"type":"tool_use","id":"toolu_dsml_5000_`) {
		t.Fatalf("%s", got)
	}

	// tool_calls: input forms (dict as-is, bad JSON => raw string, non-object JSON kept as-is, non-str => raw str()), ids, names
	got = o2a(t, `{"choices":[{"message":{"content":null,"tool_calls":[
		{"id":"a","function":{"name":"f","arguments":{"d":1}}},
		{"id":"b","function":{"name":"g","arguments":"nope"}},
		{"id":"c","function":{"name":"h","arguments":"[1, 2]"}},
		{"function":{"name":"i","arguments":7}},
		{"id":"e","function":{"arguments":"5"}},
		"skip",
		{"id":"f"}]},"finish_reason":"tool_calls"}]}`, "m", "r")
	want := `"content":[` +
		`{"type":"tool_use","id":"a","name":"f","input":{"d":1}},` +
		`{"type":"tool_use","id":"b","name":"g","input":{"raw":"nope"}},` +
		`{"type":"tool_use","id":"c","name":"h","input":[1,2]},` +
		`{"type":"tool_use","id":"toolu_5000","name":"i","input":{"raw":"7"}},` +
		`{"type":"tool_use","id":"e","name":"","input":5},` +
		`{"type":"tool_use","id":"f","name":"","input":{}}]`
	if !strings.Contains(got, want) || !strings.Contains(got, `"stop_reason":"tool_use"`) {
		t.Fatalf("%s", got)
	}

	// stop_reason: an explicit finish_reason is authoritative even with tool_use blocks
	for fr, want := range map[string]string{"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use", "content_filter": "refusal", "function_call": "end_turn", "other": "end_turn"} {
		got := o2a(t, `{"choices":[{"message":{"content":"x","tool_calls":[{"id":"t","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"`+fr+`"}]}`, "m", "r")
		if !strings.Contains(got, `"stop_reason":"`+want+`"`) {
			t.Fatalf("finish %s: %s", fr, got)
		}
	}
	// tool call + finish length => max_tokens (blocks still present)
	got = o2a(t, `{"choices":[{"message":{"content":"x","tool_calls":[{"id":"t","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"length"}]}`, "m", "r")
	if !strings.Contains(got, `"stop_reason":"max_tokens"`) || !strings.Contains(got, `"type":"tool_use"`) {
		t.Fatalf("%s", got)
	}
	// finish_reason null + no tool => end_turn
	got = o2a(t, `{"choices":[{"message":{"content":"x"},"finish_reason":null}]}`, "m", "r")
	if !strings.Contains(got, `"stop_reason":"end_turn"`) {
		t.Fatalf("%s", got)
	}

	// usage: prompt_tokens or input_tokens; cached tokens surfaced but not subtracted
	got = o2a(t, `{"choices":[{"message":{"content":"x"}}],"usage":{"input_tokens":9,"output_tokens":4,"prompt_tokens_details":{"cached_tokens":3}}}`, "m", "r")
	if !strings.Contains(got, `"usage":{"input_tokens":9,"output_tokens":4,"cache_creation_input_tokens":0,"cache_read_input_tokens":3}`) {
		t.Fatalf("%s", got)
	}
	got = o2a(t, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"input_tokens":99,"prompt_tokens_details":{"cached_tokens":7}}}`, "m", "r")
	if !strings.Contains(got, `"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":0,"cache_read_input_tokens":7}`) {
		t.Fatalf("%s", got)
	}

	// id / model rules (NVIDIA passes request_id "msg_<unix seconds>")
	got = o2a(t, `{"id":"chatcmpl-1","model":"up","choices":[{"message":{"content":"x"}}]}`, "req-model", "msg_1700000000")
	if !strings.HasPrefix(got, `{"id":"msg_1700000000","type":"message","role":"assistant","model":"up"`) {
		t.Fatalf("%s", got)
	}
	got = o2a(t, `{"id":"msg_up","choices":[{"message":{"content":"x"}}]}`, "req-model", "")
	if !strings.HasPrefix(got, `{"id":"msg_up","type":"message","role":"assistant","model":"req-model"`) {
		t.Fatalf("%s", got)
	}
	got = o2a(t, `{"choices":[{"message":{"content":"x"}}]}`, "", "")
	if !strings.HasPrefix(got, `{"id":"msg_5000","type":"message","role":"assistant","model":""`) {
		t.Fatalf("%s", got)
	}

	b, err := OpenAIToAnthropicResponseJSON([]byte(`"str"`), "m", "")
	if err != nil || string(b) != `"str"` {
		t.Fatalf("%s %v", b, err)
	}
	if _, err := OpenAIToAnthropicResponseJSON([]byte(`{`), "m", ""); err == nil {
		t.Fatal("invalid JSON must error")
	}
}

func TestC_TRANSLATIONS_029_thinking_signature_contract(t *testing.T) {
	pinClock(t, 5000, 7)
	if ThinkingSignature() != "d3JhcHBlci10aGlua2luZy12MQ==" || ThinkingSignature() != SignatureValue {
		t.Fatalf("signature %q", ThinkingSignature())
	}
	// base64("wrapper-thinking-v1")
	eqStr(t, ThinkingSignature(), b64("wrapper-thinking-v1"))
	// stable and opaque
	if ThinkingSignature() != ThinkingSignature() || len(ThinkingSignature()) < 20 {
		t.Fatal("unstable signature")
	}
	// signature_delta_event(3)
	eq(t, SignatureDeltaEvent(3), `{"type":"content_block_delta","index":3,"delta":{"type":"signature_delta","signature":"d3JhcHBlci10aGlua2luZy12MQ=="}}`)

	// non-stream: every thinking block carries the signature (reasoning_content, reasoning, inline extraction)
	for _, in := range []string{
		`{"choices":[{"message":{"content":"answer","reasoning_content":"reason"}}]}`,
		`{"choices":[{"message":{"content":"answer","reasoning":"reason"}}]}`,
		`{"choices":[{"message":{"content":"<thinking>reason</thinking>answer"}}]}`,
	} {
		got := o2a(t, in, "m", "r")
		if !strings.Contains(got, `{"type":"thinking","thinking":"reason",`+sigJSON+`}`) {
			t.Fatalf("%s: %s", in, got)
		}
	}
	// an incoming thinking block (any signature) is accepted verbatim by the converter on the Anthropic->Chat side:
	// the a2o converter folds it into reasoning_content without rejecting it
	got := a2o(t, `{"content":[{"type":"thinking","thinking":"hmm","signature":"anything"},{"type":"text","text":"t"}]}`, "m")
	if !strings.Contains(got, `"reasoning_content":"hmm"`) {
		t.Fatalf("%s", got)
	}
}

// TestC_STREAMING_054_signature_constant_and_filter_dependency covers the pieces of the stream contract that live in the
// shared package: the signature_delta payload constant and the think-tag filter every translating stream depends on.
func TestC_STREAMING_054_signature_constant_and_filter_dependency(t *testing.T) {
	ev := SignatureDeltaEvent(0)
	d, ok := ev.Obj("delta")
	if !ok {
		t.Fatal("no delta")
	}
	if s, _ := d.Str("type"); s != "signature_delta" {
		t.Fatalf("delta type %q", s)
	}
	if s, _ := d.Str("signature"); s != "d3JhcHBlci10aGlua2luZy12MQ==" {
		t.Fatalf("signature %q", s)
	}
	// the filter dependency: a <think> span split across chunks is thinking, never visible text; closers are stripped,
	// whitespace-only pieces are consumer-droppable
	th, tx := collectFilter([]string{"<th", "ink>step", " one</thi", "nk>final", " answer</think>\n"})
	eqStr(t, th, "step one")
	eqStr(t, tx, "final answer")
	// reasoning_content is never marker-parsed: the converter keeps a literal closer in reasoning intact
	got := o2a(t, `{"choices":[{"message":{"content":"ans","reasoning_content":"quote </think> inside"}}]}`, "m", "r")
	if !strings.Contains(got, `"thinking":"quote </think> inside"`) {
		t.Fatalf("%s", got)
	}
}
