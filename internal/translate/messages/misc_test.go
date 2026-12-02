// Parity: tests for common/translations/shared.py:35-105,169-296; tests/test_protocol_conversion_matrix.py:132-150; tests/test_active_responses_fallback_continuation.py | TRANSLATIONS-026, TRANSLATIONS-041, TRANSLATIONS-045, TRANSLATIONS-049, RESPONSES-050, CONTRACT-026, CONTRACT-045, CONTRACT-053
package messages

import (
	"encoding/json"
	"strings"
	"testing"
)

func dsml(t *testing.T, text string) (string, []string) {
	t.Helper()
	clean, tools := ParseDSMLFromText(text)
	var out []string
	for _, tl := range tools {
		out = append(out, string(tl.Bytes()))
	}
	return clean, out
}

func TestC_TRANSLATIONS_026_dsml_leakage_parsing(t *testing.T) {
	pinClock(t, 5000, 7)
	// tests/test_protocol_conversion_matrix.py::test_dsml_parsing
	clean, tools := dsml(t, `Here is text <|DSML|tool_calls><|DSML|invoke name="run_code"><|DSML|parameter name="code">print('hi')</|DSML|parameter></|DSML|invoke></|DSML|tool_calls> after text`)
	eqStr(t, clean, "Here is text  after text")
	if len(tools) != 1 {
		t.Fatalf("tools: %v", tools)
	}
	matches(t, `^\{"type":"tool_use","id":"toolu_dsml_5000_[0-9a-f]{4}","name":"run_code","input":\{"code":"print\('hi'\)"\}\}$`, tools[0])

	// fullwidth bars, extra attributes (string="false" ignored), several invokes, duplicate params (last wins, first position)
	clean, tools = dsml(t, "<\uff5cDSML\uff5ctool_calls><\uff5cDSML\uff5cinvoke name=\"f\" x=\"1\"><\uff5cDSML\uff5cparameter name=\"a\" string=\"false\">1</\uff5cDSML\uff5cparameter>"+
		"<\uff5cDSML\uff5cparameter name=\"b\">2</\uff5cDSML\uff5cparameter><\uff5cDSML\uff5cparameter name=\"a\">3</\uff5cDSML\uff5cparameter></\uff5cDSML\uff5cinvoke>"+
		"<\uff5cDSML\uff5cinvoke name=\"g\"></\uff5cDSML\uff5cinvoke></\uff5cDSML\uff5ctool_calls>tail")
	eqStr(t, clean, "tail")
	if len(tools) != 2 {
		t.Fatalf("tools: %v", tools)
	}
	matches(t, `"name":"f","input":\{"a":"3","b":"2"\}\}$`, tools[0])
	matches(t, `"name":"g","input":\{\}\}$`, tools[1])

	// multiline parameter value and a name containing newline-free text
	_, tools = dsml(t, "<|DSML|tool_calls><|DSML|invoke name=\"w\"><|DSML|parameter name=\"c\">line1\nline2</|DSML|parameter></|DSML|invoke></|DSML|tool_calls>")
	matches(t, `"input":\{"c":"line1\\nline2"\}\}$`, tools[0])

	// two regions: text before/between/after joined, then stripped
	clean, tools = dsml(t, ` a <|DSML|tool_calls><|DSML|invoke name="x"></|DSML|invoke></|DSML|tool_calls> b <|DSML|tool_calls><|DSML|invoke name="y"></|DSML|invoke></|DSML|tool_calls> c `)
	eqStr(t, clean, "a  b  c")
	if len(tools) != 2 {
		t.Fatalf("tools: %v", tools)
	}

	// unterminated region: remaining text stays, no tool (normalised form)
	clean, tools = dsml(t, `pre <|DSML|tool_calls><|DSML|invoke name="x">`)
	eqStr(t, clean, `pre |DSML|tool_calls>|DSML|invoke name="x">`)
	if len(tools) != 0 {
		t.Fatalf("tools: %v", tools)
	}

	// no DSML => original text, no tools; DSML without a tool_calls region => original (not normalised, not stripped)
	clean, tools = dsml(t, "  plain  ")
	eqStr(t, clean, "  plain  ")
	clean, tools = dsml(t, "  mentions <|DSML|foo> only  ")
	eqStr(t, clean, "  mentions <|DSML|foo> only  ")
	clean, tools = dsml(t, "")
	eqStr(t, clean, "")
	if len(tools) != 0 {
		t.Fatalf("tools: %v", tools)
	}
	// region without a parsable invoke yields clean text, no tools
	clean, tools = dsml(t, `a <|DSML|tool_calls>junk</|DSML|tool_calls> b`)
	eqStr(t, clean, "a  b")
	if len(tools) != 0 {
		t.Fatalf("tools: %v", tools)
	}
}

func TestC_CONTRACT_053_no_dsml_leakage_and_special_tokens(t *testing.T) {
	pinClock(t, 5000, 7)
	// Non-stream: DSML markup never reaches the Anthropic text block; it becomes structured tool_use
	got := o2a(t, `{"choices":[{"message":{"content":"x <|DSML|tool_calls><|DSML|invoke name=\"f\"><|DSML|parameter name=\"p\">v</|DSML|parameter></|DSML|invoke></|DSML|tool_calls>"}}]}`, "m", "r")
	if strings.Contains(strings.Split(got, `"tool_use"`)[0], "DSML") || !strings.Contains(got, `"input":{"p":"v"}`) {
		t.Fatalf("%s", got)
	}
	// special tokens are filtered from reasoning text
	for in, want := range map[string]string{
		"a<|end_of_turn|>b": "ab",
		"<|tool_calls_section_begin|>x<|tool_call_begin|><|tool_call_end|><|tool_calls_section_end|>": "x",
		"❓answer回答":                   "answer",
		"<thinking>t</thinking>":      "t",
		"<|tool_call|><|tool_calls|>": "",
		"clean":                       "clean",
	} {
		eqStr(t, FilterSpecialTokens(in), want)
	}
	// inline reasoning is extracted to reasoning content and stripped from visible text
	got = o2a(t, `{"choices":[{"message":{"content":"<think>why</think>because</think>"}}]}`, "m", "r")
	if !strings.Contains(got, `"thinking":"why"`) || !strings.Contains(got, `"text":"because"`) || strings.Contains(got, "</think>") {
		t.Fatalf("%s", got)
	}
}

func norm(t *testing.T, status int, body string) string {
	t.Helper()
	return string(NormalizeUpstreamError(status, []byte(body)).Bytes())
}

func TestC_TRANSLATIONS_045_normalize_upstream_error(t *testing.T) {
	// empty / None
	eqStr(t, norm(t, 500, ""), `{"error":{"message":"HTTP 500","type":"server_error","code":500}}`)
	eqStr(t, string(NormalizeUpstreamErrorValue(404, nil).Bytes()), `{"error":{"message":"HTTP 404","type":"not_found_error","code":404}}`)
	eqStr(t, norm(t, 0, ""), `{"error":{"message":"Unknown upstream error","type":"api_error","code":0}}`)
	eqStr(t, norm(t, 400, "null"), `{"error":{"message":"HTTP 400","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, "0"), `{"error":{"message":"HTTP 400","type":"api_error","code":400}}`)

	// dict with error dict: message / msg / str(err); type default api_error
	eqStr(t, norm(t, 400, `{"error":{"message":"bad","type":"invalid_request_error"}}`), `{"error":{"message":"bad","type":"invalid_request_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{"message":"bad"}}`), `{"error":{"message":"bad","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{"msg":"short"}}`), `{"error":{"message":"short","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{"code":5}}`), `{"error":{"message":"{'code': 5}","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{"message":"","msg":"m2","type":""}}`), `{"error":{"message":"m2","type":"api_error","code":400}}`)
	// dict with top-level message / other dict
	eqStr(t, norm(t, 400, `{"message":"top","type":"t"}`), `{"error":{"message":"top","type":"t","code":400}}`)
	eqStr(t, norm(t, 400, `{"message":"top"}`), `{"error":{"message":"top","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"foo":"é","n":1}`), `{"error":{"message":"{\"foo\": \"\\u00e9\", \"n\": 1}","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":"flat string"}`), `{"error":{"message":"{\"error\": \"flat string\"}","type":"api_error","code":400}}`)

	// non-JSON text and the status -> type mapping
	for status, typ := range map[int]string{429: "rate_limit_error", 401: "authentication_error", 402: "authentication_error", 403: "authentication_error",
		404: "not_found_error", 500: "server_error", 502: "server_error", 599: "server_error", 418: "api_error", 400: "api_error", 200: "api_error"} {
		eqStr(t, norm(t, status, "plain failure"), `{"error":{"message":"plain failure","type":"`+typ+`","code":`+itoa(status)+`}}`)
	}
	// the status mapping overrides an upstream-supplied type
	eqStr(t, norm(t, 429, `{"error":{"message":"slow","type":"custom"}}`), `{"error":{"message":"slow","type":"rate_limit_error","code":429}}`)

	// double-encoded: JSON string holding JSON; message that is itself a JSON object text
	eqStr(t, norm(t, 400, `"{\"error\":{\"message\":\"inner\",\"type\":\"x\"}}"`), `{"error":{"message":"inner","type":"x","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{"message":"{\"error\":{\"message\":\"deep\",\"type\":\"dt\"}}"}}`), `{"error":{"message":"deep","type":"dt","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{"message":"{\"message\":\"flat\"}","type":"keep"}}`), `{"error":{"message":"flat","type":"keep","code":400}}`)
	eqStr(t, norm(t, 400, `"\"twice\""`), `{"error":{"message":"twice","type":"api_error","code":400}}`)

	// scalars: str(parsed); fixed points keep the text
	eqStr(t, norm(t, 400, "123"), `{"error":{"message":"123","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, "[1, 2]"), `{"error":{"message":"[1, 2]","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, "true"), `{"error":{"message":"True","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, "  {\"message\": \"ws\"}  "), `{"error":{"message":"ws","type":"api_error","code":400}}`)

	// anti-bot: HTML / Cloudflare page replaced, type api_error, not auth (status mapping skipped)
	for _, status := range []int{403, 429, 401, 503} {
		eqStr(t, norm(t, status, "<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>cloudflare</body></html>"),
			`{"error":{"message":"`+AntiBotMessage+`","type":"api_error","code":`+itoa(status)+`}}`)
	}
	eqStr(t, norm(t, 403, `{"error":{"message":"Attention Required! | Cloudflare cf-ray: 123"}}`),
		`{"error":{"message":"`+AntiBotMessage+`","type":"api_error","code":403}}`)
	eqStr(t, norm(t, 403, `<?xml version="1.0"?><x/>`), `{"error":{"message":"`+AntiBotMessage+`","type":"api_error","code":403}}`)
	// a single generic marker is not enough; the sanitised message itself still counts as anti-bot
	eqStr(t, norm(t, 403, "access denied"), `{"error":{"message":"access denied","type":"authentication_error","code":403}}`)
	eqStr(t, norm(t, 403, AntiBotMessage), `{"error":{"message":"`+AntiBotMessage+`","type":"api_error","code":403}}`)

	// 2000 code point cap (characters, not bytes)
	long := strings.Repeat("x", 5000)
	got := NormalizeUpstreamError(500, []byte(long))
	inner, _ := got.Obj("error")
	msg, _ := inner.Str("message")
	if len(msg) != 2000 {
		t.Fatalf("len %d", len(msg))
	}
	long = strings.Repeat("é", 3000)
	inner, _ = NormalizeUpstreamError(500, []byte(long)).Obj("error")
	msg, _ = inner.Str("message")
	if n := len([]rune(msg)); n != 2000 {
		t.Fatalf("runes %d", n)
	}
	// big dict: json.dumps truncated to 2000
	big := `{"k":"` + strings.Repeat("a", 3000) + `"}`
	inner, _ = NormalizeUpstreamError(500, []byte(big)).Obj("error")
	msg, _ = inner.Str("message")
	if len(msg) != 2000 || !strings.HasPrefix(msg, `{"k": "aaa`) {
		t.Fatalf("big dict message len %d", len(msg))
	}

	// parsed value API (dict handed over already parsed)
	eqStr(t, string(NormalizeUpstreamErrorValue(401, []byte(`{"error":{"message":"nope"}}`)).Bytes()), `{"error":{"message":"nope","type":"authentication_error","code":401}}`)
	eqStr(t, string(NormalizeUpstreamErrorValue(500, []byte(`[1]`)).Bytes()), `{"error":{"message":"[1]","type":"server_error","code":500}}`)
}

func TestC_CONTRACT_045_upstream_error_envelope(t *testing.T) {
	// message extraction order: error.message / error.msg / str(error) / top-level message / JSON dump
	eqStr(t, norm(t, 400, `{"error":{"message":"A","msg":"B"},"message":"C"}`), `{"error":{"message":"A","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{"msg":"B"},"message":"C"}`), `{"error":{"message":"B","type":"api_error","code":400}}`)
	eqStr(t, norm(t, 400, `{"error":{},"message":"C"}`), `{"error":{"message":"{}","type":"api_error","code":400}}`)
	// error key that is not a dict falls to the top-level message
	eqStr(t, norm(t, 400, `{"error":"s","message":"C"}`), `{"error":{"message":"C","type":"api_error","code":400}}`)
	// anti-bot is not an auth failure; native text keeps going through the same envelope
	eqStr(t, norm(t, 403, "<html>blocked</html>"), `{"error":{"message":"`+AntiBotMessage+`","type":"api_error","code":403}}`)
	// code is the HTTP status
	eqStr(t, norm(t, 503, "down"), `{"error":{"message":"down","type":"server_error","code":503}}`)
}

func rawMsgs(ss ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(ss))
	for i, s := range ss {
		out[i] = json.RawMessage(s)
	}
	return out
}

func joinMsgs(ms []json.RawMessage) string {
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = string(m)
	}
	return strings.Join(parts, "|")
}

func TestC_TRANSLATIONS_041_repair_orphan_tool_messages(t *testing.T) {
	// tests/test_protocol_conversion_matrix.py::test_orphan_tool_message_repair
	got := RepairOrphanToolMessages(rawMsgs(`{"role":"user","content":"Hi"}`, `{"role":"tool","tool_call_id":"orphan_call_1","content":"Result data"}`))
	eqStr(t, joinMsgs(got), `{"role":"user","content":"Hi"}|{"role":"user","content":"Tool result for orphan_call_1: Result data"}`)

	// seen in a PRECEDING assistant message => kept byte-identical; a later assistant does not rescue an earlier tool
	got = RepairOrphanToolMessages(rawMsgs(
		`{"role":"tool","tool_call_id":"c1","content":"early"}`,
		`{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}},"x",{"id":""},{"nope":1}]}`,
		` {"role":"tool", "tool_call_id":"c1","content":"ok"}`,
		`{"role":"tool","tool_call_id":"","content":"empty id"}`,
		`{"role":"tool","content":"no id"}`,
		`{"role":"tool","tool_call_id":"zz","content":[{"type":"text","text":"a"},{"type":"image","x":1},{"type":"text","text":"b"}]}`,
		`"not a dict"`, `5`, `null`, `[1]`,
		`{"role":"system","content":"s"}`,
		`{"role":"tool","tool_call_id":"c9","content":null}`,
		`{"role":"tool","tool_call_id":"c9"}`,
	))
	eqStr(t, joinMsgs(got), strings.Join([]string{
		`{"role":"user","content":"Tool result for c1: early"}`,
		`{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}},"x",{"id":""},{"nope":1}]}`,
		` {"role":"tool", "tool_call_id":"c1","content":"ok"}`,
		`{"role":"user","content":"Tool result: empty id"}`,
		`{"role":"user","content":"Tool result: no id"}`,
		`{"role":"user","content":"Tool result for zz: a b"}`,
		`{"role":"system","content":"s"}`,
		`{"role":"user","content":"Tool result for c9: None"}`,
		`{"role":"user","content":"Tool result for c9: "}`,
	}, "|"))

	// Nous variant: list content is str(list); a missing/empty id is always an orphan; seen ids are kept
	got = RepairOrphanToolMessagesNous(rawMsgs(
		`{"role":"assistant","tool_calls":[{"id":"c1"}]}`,
		`{"role":"tool","tool_call_id":"c1","content":"ok"}`,
		`{"role":"tool","tool_call_id":"zz","content":[{"type":"text","text":"a"}]}`,
		`{"role":"tool","content":"no id"}`,
		`{"role":"tool","tool_call_id":"","content":"empty"}`,
		`{"role":"tool","tool_call_id":"q"}`,
		`7`,
	))
	eqStr(t, joinMsgs(got), strings.Join([]string{
		`{"role":"assistant","tool_calls":[{"id":"c1"}]}`,
		`{"role":"tool","tool_call_id":"c1","content":"ok"}`,
		`{"role":"user","content":"Tool result for zz: [{'type': 'text', 'text': 'a'}]"}`,
		`{"role":"user","content":"Tool result: no id"}`,
		`{"role":"user","content":"Tool result: empty"}`,
		`{"role":"user","content":"Tool result for q: "}`,
	}, "|"))

	if len(RepairOrphanToolMessages(nil)) != 0 {
		t.Fatal("nil in, empty out")
	}
}

func TestC_RESPONSES_050_shared_orphan_repair_variant(t *testing.T) {
	// list content joined with a single space from text blocks (nvidia's own variant joins with "")
	got := RepairOrphanToolMessages(rawMsgs(`{"role":"tool","tool_call_id":"t1","content":[{"type":"text","text":"x"},{"type":"text","text":"y"}]}`))
	eqStr(t, joinMsgs(got), `{"role":"user","content":"Tool result for t1: x y"}`)
	// no-op for a tool message whose id was seen in a preceding assistant tool_calls
	in := rawMsgs(`{"role":"assistant","content":null,"tool_calls":[{"id":"t1","type":"function","function":{"name":"f","arguments":"{}"}}]}`, `{"role":"tool","tool_call_id":"t1","content":"r"}`)
	eqStr(t, joinMsgs(RepairOrphanToolMessages(in)), joinMsgs(in))
	// non-dict messages are dropped
	eqStr(t, joinMsgs(RepairOrphanToolMessages(rawMsgs(`"a"`, `1`, `{"role":"user","content":"u"}`))), `{"role":"user","content":"u"}`)
}

func TestC_CONTRACT_026_role_and_orphan_validation(t *testing.T) {
	chat := []struct {
		name  string
		check bool
		msgs  []string
		want  string // "" = ok
	}{
		{"unknown role", true, []string{`{"role":"user","content":"x"}`, `{"role":"narrator","content":"x"}`}, "Invalid role: 'narrator' (must be one of: system, user, assistant, tool, developer, function)"},
		{"non-string role", true, []string{`{"role":5}`}, "Invalid role: 5 (must be one of: system, user, assistant, tool, developer, function)"},
		{"list role", true, []string{`{"role":["a"]}`}, "Invalid role: ['a'] (must be one of: system, user, assistant, tool, developer, function)"},
		{"quote role", true, []string{`{"role":"it's"}`}, `Invalid role: "it's" (must be one of: system, user, assistant, tool, developer, function)`},
		{"function ok", true, []string{`{"role":"function","content":"x"}`, `{"role":"developer"}`, `{"content":"x"}`, `{"role":null}`}, ""},
		{"native keeps unknown", false, []string{`{"role":"narrator"}`}, ""},
		{"tool without id", false, []string{`{"role":"tool","content":"x"}`}, "tool role requires tool_call_id"},
		{"tool empty id", true, []string{`{"role":"tool","tool_call_id":"","content":"x"}`}, "tool role requires tool_call_id"},
		{"tool with id", true, []string{`{"role":"tool","tool_call_id":"c","content":"x"}`}, ""},
		{"role checked before tool id per message", true, []string{`{"role":"tool"}`, `{"role":"bad"}`}, "tool role requires tool_call_id"},
		{"non-dict ignored", true, []string{`"x"`, `5`, `null`}, ""},
	}
	for _, c := range chat {
		err := ValidateChatMessages(rawMsgs(c.msgs...), c.check)
		got := ""
		if err != nil {
			got = err.Message
			if err.Error() != err.Message {
				t.Fatal("Error()")
			}
		}
		if got != c.want {
			t.Fatalf("chat %s: got %q want %q", c.name, got, c.want)
		}
	}
	anth := []struct {
		name  string
		check bool
		msgs  []string
		want  string
	}{
		{"unknown role", true, []string{`{"role":"function"}`}, "Invalid role: 'function'"},
		{"allowed", true, []string{`{"role":"user"}`, `{"role":"assistant"}`, `{"role":"tool","tool_use_id":"t"}`, `{"role":"system"}`, `{"role":"developer"}`}, ""},
		{"not cross dialect", false, []string{`{"role":"function"}`}, ""},
		{"tool without ids", true, []string{`{"role":"tool","content":"x"}`}, "tool message requires tool_use_id"},
		{"tool with call id", true, []string{`{"role":"tool","tool_call_id":"c"}`}, ""},
		{"tool with empty ids", false, []string{`{"role":"tool","tool_use_id":"","tool_call_id":""}`}, "tool message requires tool_use_id"},
	}
	for _, c := range anth {
		err := ValidateAnthropicMessages(rawMsgs(c.msgs...), c.check)
		got := ""
		if err != nil {
			got = err.Message
		}
		if got != c.want {
			t.Fatalf("anthropic %s: got %q want %q", c.name, got, c.want)
		}
	}
	// orphan tool results in Responses->Chat conversion are repaired rather than forwarded
	got := RepairOrphanToolMessages(rawMsgs(`{"role":"tool","tool_call_id":"lost","content":"r"}`))
	eqStr(t, joinMsgs(got), `{"role":"user","content":"Tool result for lost: r"}`)
}

func TestC_TRANSLATIONS_049_strip_cache_control(t *testing.T) {
	in := mo(t, `{"model":"m","cache_control":{"type":"ephemeral"},"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],
		"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}},{"type":"tool_result","content":[{"type":"text","text":"n","cache_control":null}]}]}],
		"tools":[{"name":"t","input_schema":{"type":"object","properties":{"cache_control":{"type":"string"}}},"cache_control":{"x":[{"cache_control":1}]}}],"keep":"cache_control"}`)
	StripCacheControl(in)
	eq(t, in, `{"model":"m","system":[{"type":"text","text":"s"}],`+
		`"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"tool_result","content":[{"type":"text","text":"n"}]}]}],`+
		`"tools":[{"name":"t","input_schema":{"type":"object","properties":{}}}],"keep":"cache_control"}`)
	// a schema property named cache_control is removed too: the reference pops the key from every nested dict
}

func TestC_TRANSLATIONS_049_strip_cache_control_recursive(t *testing.T) {
	in := mo(t, `{"a":{"cache_control":{"t":1},"b":[{"cache_control":2,"c":3},[{"cache_control":4}]]},"d":"x"}`)
	if StripCacheControl(in) != in {
		t.Fatal("must return the same object (in place)")
	}
	eq(t, in, `{"a":{"b":[{"c":3},[{}]]},"d":"x"}`)
	// escaped key spelling is the same key
	in = mo(t, `{"cache\u005fcontrol":1,"k":{"cache\u005fcontrol":2,"z":1}}`)
	StripCacheControl(in)
	eq(t, in, `{"k":{"z":1}}`)
	// nothing to strip => bytes untouched (including spacing of untouched members)
	in = mo(t, `{"a": {"b": [1, 2]}}`)
	StripCacheControl(in)
	eq(t, in, `{"a":{"b": [1, 2]}}`) // member values keep their bytes
	// raw variant leaves the input alone and works on arrays
	src := json.RawMessage(`[{"cache_control":1,"x":2},{"y":[{"cache_control":3}]}]`)
	out := StripCacheControlRaw(src)
	eqStr(t, string(out), `[{"x":2},{"y":[{}]}]`)
	eqStr(t, string(src), `[{"cache_control":1,"x":2},{"y":[{"cache_control":3}]}]`)
	if StripCacheControl(nil) != nil {
		t.Fatal("nil")
	}
	// the Chat->Anthropic converter never emits cache_control (covered with the request tests); stripping a clone does
	// not touch the original
	orig := mo(t, `{"messages":[{"content":[{"cache_control":{}}]}]}`)
	clone := orig.Clone()
	StripCacheControl(clone)
	if string(orig.Bytes()) == string(clone.Bytes()) {
		t.Fatal("clone must diverge")
	}
}
