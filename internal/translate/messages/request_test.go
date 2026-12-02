// Parity: tests for common/translations/shared.py:878-1146; tests/test_compat_layer.py:132-190; tests/test_active_strict_tool_conversion.py | TRANSLATIONS-007, TRANSLATIONS-008, TRANSLATIONS-009, TRANSLATIONS-010, TRANSLATIONS-011
package messages

import (
	"testing"
)

func conv(t *testing.T, in string) string {
	t.Helper()
	o := mo(t, in)
	before := string(o.Bytes())
	out := OpenAIChatToAnthropicRequest(o)
	if after := string(o.Bytes()); after != before {
		t.Fatalf("input mutated:\nbefore %s\n after %s", before, after)
	}
	return string(out.Bytes())
}

func TestC_TRANSLATIONS_007_system_developer_roles(t *testing.T) {
	pinClock(t, 1000, 7)
	// non-dict input
	eqStr(t, string(OpenAIChatToAnthropicRequest(nil).Bytes()), `{"model":"","messages":[]}`)

	// system + developer (str, parts list joined with no separator, empty string kept), role missing => user,
	// unknown/function roles => user, non-dict messages skipped, assistant reasoning_content/reasoning/name dropped.
	got := conv(t, `{"model":"m","messages":[
		{"role":"system","content":"A"},
		{"role":"developer","content":[{"type":"text","text":"B"},{"type":"text","text":"C"},{"type":"image_url","image_url":{"url":"u"}},"x"]},
		"not a dict", 5, null,
		{"role":"user","content":"hi"},
		{"content":"x"},
		{"role":"function","content":"f"},
		{"role":"system","content":""},
		{"role":"system","content":null},
		{"role":"system","content":5}
	]}`)
	eqStr(t, got, `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"text","text":"x"},{"type":"text","text":"f"}]}],"system":"A\n\nBC\n\n","max_tokens":8192}`)

	// a single empty system part still yields system ""
	eqStr(t, conv(t, `{"messages":[{"role":"system","content":""}]}`), `{"model":"","messages":[],"system":"","max_tokens":8192}`)
	// no system messages => no system key
	eqStr(t, conv(t, `{"model":"m","messages":[{"role":"user","content":"u"}]}`), `{"model":"m","messages":[{"role":"user","content":"u"}],"max_tokens":8192}`)

	// empty / null user content is skipped, system message is removed from messages
	eqStr(t, conv(t, `{"model":"m","messages":[{"role":"user","content":""},{"role":"user","content":null},{"role":"user"},{"role":"user","content":[]}]}`),
		`{"model":"m","messages":[],"max_tokens":8192}`)

	// assistant reasoning_content / reasoning / name are dropped (no thinking block on this path)
	eqStr(t, conv(t, `{"model":"m","messages":[{"role":"assistant","content":"ok","reasoning_content":"r","reasoning":"r2","name":"n"}]}`),
		`{"model":"m","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}],"max_tokens":8192}`)

	// model: absent => "", null stays null (the reference copies chat_body.get('model','') verbatim)
	eqStr(t, conv(t, `{"messages":[]}`), `{"model":"","messages":[],"max_tokens":8192}`)
	eqStr(t, conv(t, `{"model":null,"messages":[]}`), `{"model":null,"messages":[],"max_tokens":8192}`)
	// messages that are not a list yield no messages
	eqStr(t, conv(t, `{"model":"m","messages":"oops"}`), `{"model":"m","messages":[],"max_tokens":8192}`)
}

func TestC_TRANSLATIONS_008_tool_results_calls_and_merge(t *testing.T) {
	pinClock(t, 1000, 7)
	got := conv(t, `{"model":"m","messages":[
		{"role":"user","content":"q"},
		{"role":"assistant","content":null,"tool_calls":[
			{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"a\":1}"}},
			{"id":"c2","function":{"name":"g","arguments":"not json"}},
			"skip",
			{"function":{"name":"h","arguments":"[1,2]"}},
			{"id":"c4","function":{"name":"i","arguments":{"z":1}}},
			{"id":"c5","function":{"name":"j","arguments":5}},
			{"id":"c6","function":{"name":"k"}},
			{"id":"c7"}
		]},
		{"role":"tool","tool_call_id":"c1","content":"r1"},
		{"role":"tool","tool_call_id":"c2","content":{"k":"é"}},
		{"role":"tool","content":null}
	]}`)
	want := `{"model":"m","messages":[` +
		`{"role":"user","content":"q"},` +
		`{"role":"assistant","content":[` +
		`{"type":"tool_use","id":"c1","name":"f","input":{"a":1}},` +
		`{"type":"tool_use","id":"c2","name":"g","input":{"raw":"not json"}},` +
		`{"type":"tool_use","id":"toolu_1000","name":"h","input":{"value":[1,2]}},` +
		`{"type":"tool_use","id":"c4","name":"i","input":{"z":1}},` +
		`{"type":"tool_use","id":"c5","name":"j","input":{"raw":"5"}},` +
		`{"type":"tool_use","id":"c6","name":"k","input":{}},` +
		`{"type":"tool_use","id":"c7","name":"","input":{}}]},` +
		`{"role":"user","content":[` +
		`{"type":"tool_result","tool_use_id":"c1","content":"r1"},` +
		`{"type":"tool_result","tool_use_id":"c2","content":"{\"k\": \"é\"}"},` +
		`{"type":"tool_result","tool_use_id":"","content":""}]}` +
		`],"max_tokens":8192}`
	eqStr(t, got, want)

	// assistant with nothing to send keeps content null; two such messages merge to an empty block list
	eqStr(t, conv(t, `{"model":"m","messages":[{"role":"assistant","content":null}]}`), `{"model":"m","messages":[{"role":"assistant","content":null}],"max_tokens":8192}`)
	eqStr(t, conv(t, `{"model":"m","messages":[{"role":"assistant","content":null},{"role":"assistant"}]}`), `{"model":"m","messages":[{"role":"assistant","content":[]}],"max_tokens":8192}`)

	// tool-call-only assistant (test_assistant_only_tool_calls_without_text) and text + calls
	eqStr(t, conv(t, `{"messages":[{"role":"assistant","content":"I see","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"x\":1}"}}]}]}`),
		`{"model":"","messages":[{"role":"assistant","content":[{"type":"text","text":"I see"},{"type":"tool_use","id":"call_1","name":"lookup","input":{"x":1}}]}],"max_tokens":8192}`)

	// consecutive user text merges into text blocks; user str then tool_result merges in order; no first-user repair
	eqStr(t, conv(t, `{"messages":[{"role":"assistant","content":"first"},{"role":"user","content":"a"},{"role":"tool","tool_call_id":"t","content":"r"},{"role":"user","content":"b"}]}`),
		`{"model":"","messages":[{"role":"assistant","content":[{"type":"text","text":"first"}]},{"role":"user","content":[{"type":"text","text":"a"},{"type":"tool_result","tool_use_id":"t","content":"r"},{"type":"text","text":"b"}]}],"max_tokens":8192}`)

	// the tool_use_id keeps a non-string truthy id verbatim; a falsy id becomes ""
	eqStr(t, conv(t, `{"messages":[{"role":"tool","tool_call_id":7,"content":"x"},{"role":"tool","tool_call_id":0,"content":"y"}]}`),
		`{"model":"","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":7,"content":"x"},{"type":"tool_result","tool_use_id":"","content":"y"}]}],"max_tokens":8192}`)
	// tool content that is a list is json.dumps(ensure_ascii=False)
	eqStr(t, conv(t, `{"messages":[{"role":"tool","tool_call_id":"t","content":[{"type":"text","text":"é"}]}]}`),
		`{"model":"","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"[{\"type\": \"text\", \"text\": \"é\"}]"}]}],"max_tokens":8192}`)
}

func TestC_TRANSLATIONS_009_multimodal_content(t *testing.T) {
	got := conv(t, `{"messages":[{"role":"user","content":[
		{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,AAA"}},
		{"type":"image_url","image_url":"https://x/a.png"},
		{"type":"image_url","image_url":{"url":"data:nocomma"}},
		{"type":"image_url","image_url":{"url":""}},
		{"type":"audio","text":"aud"},
		{"type":"file"},
		{"type":"text","text":""},
		{"type":"image_url","image_url":{"url":"data:;base64,ZZ"}},
		{"type":"image_url","image_url":{"url":"data:text/plain,hello,world"}},
		"not a dict",
		{"type":"image_url","image_url":{"url":7}}
	]}]}`)
	want := `{"model":"","messages":[{"role":"user","content":[` +
		`{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"AAA"}},` +
		`{"type":"text","text":"[image: https://x/a.png]"},` +
		`{"type":"text","text":"data:nocomma"},` +
		`{"type":"text","text":"aud"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"ZZ"}},` +
		`{"type":"image","source":{"type":"base64","media_type":"text/plain","data":"hello,world"}},` +
		`{"type":"text","text":"[image: 7]"}]}],"max_tokens":8192}`
	eqStr(t, got, want)

	// exactly one text block collapses to a plain string; http image URL => placeholder string (spec example)
	eqStr(t, conv(t, `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":""}]}]}`),
		`{"model":"","messages":[{"role":"user","content":"a"}],"max_tokens":8192}`)
	eqStr(t, conv(t, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/a.png"}}]}]}`),
		`{"model":"","messages":[{"role":"user","content":"[image: https://x/a.png]"}],"max_tokens":8192}`)
	// no blocks => message skipped
	eqStr(t, conv(t, `{"messages":[{"role":"user","content":[{"type":"file"},{"type":"image_url","image_url":{"url":""}}]}]}`),
		`{"model":"","messages":[],"max_tokens":8192}`)
	// non-list, non-str content => str(content) (Python repr)
	eqStr(t, conv(t, `{"messages":[{"role":"user","content":5},{"role":"user","content":{"a":1}}]}`),
		`{"model":"","messages":[{"role":"user","content":[{"type":"text","text":"5"},{"type":"text","text":"{'a': 1}"}]}],"max_tokens":8192}`)
	// the converter never emits cache_control, even when the input carries it
	eqStr(t, conv(t, `{"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,Q"},"cache_control":{}}]}]}`),
		`{"model":"","messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"Q"}}]}],"max_tokens":8192}`)
}

func TestC_TRANSLATIONS_010_parameters_defaults_dropped_fields(t *testing.T) {
	// every unmapped OpenAI field is dropped; max_completion_tokens is not mapped; max_tokens defaults to 8192
	got := conv(t, `{"model":"m","messages":[],"max_completion_tokens":100,"n":2,"seed":1,"user":"u","metadata":{"a":1},
		"response_format":{"type":"json_object"},"reasoning_effort":"low","parallel_tool_calls":true,"stream_options":{"include_usage":true},
		"logprobs":true,"frequency_penalty":0.1,"presence_penalty":0.2,"future_field":{"x":1},
		"stream":true,"temperature":0.5,"top_p":null,"top_k":3,"stop":["a","",0,"b",5]}`)
	eqStr(t, got, `{"model":"m","messages":[],"stream":true,"max_tokens":8192,"temperature":0.5,"top_k":3,"stop_sequences":["a","b","5"]}`)

	// explicit max_tokens is copied verbatim; null falls back to 8192
	eqStr(t, conv(t, `{"model":"m","messages":[],"max_tokens":100}`), `{"model":"m","messages":[],"max_tokens":100}`)
	eqStr(t, conv(t, `{"model":"m","messages":[],"max_tokens":null}`), `{"model":"m","messages":[],"max_tokens":8192}`)
	// stream flag: only when not null, always a bool
	eqStr(t, conv(t, `{"messages":[],"stream":null}`), `{"model":"","messages":[],"max_tokens":8192}`)
	eqStr(t, conv(t, `{"messages":[],"stream":0}`), `{"model":"","messages":[],"stream":false,"max_tokens":8192}`)
	eqStr(t, conv(t, `{"messages":[],"stream":"yes"}`), `{"model":"","messages":[],"stream":true,"max_tokens":8192}`)
	// stop: str => [stop]; list that filters to empty still emits []; other types ignored
	eqStr(t, conv(t, `{"messages":[],"stop":"END"}`), `{"model":"","messages":[],"max_tokens":8192,"stop_sequences":["END"]}`)
	eqStr(t, conv(t, `{"messages":[],"stop":["",null]}`), `{"model":"","messages":[],"max_tokens":8192,"stop_sequences":[]}`)
	eqStr(t, conv(t, `{"messages":[],"stop":5}`), `{"model":"","messages":[],"max_tokens":8192}`)
	// temperature / top_p / top_k copied when not null
	eqStr(t, conv(t, `{"messages":[],"temperature":0,"top_p":0.9,"top_k":0}`), `{"model":"","messages":[],"max_tokens":8192,"temperature":0,"top_p":0.9,"top_k":0}`)

	// full round trip (tests/test_compat_layer.py CHAT_REQ)
	full := conv(t, `{"model":"mock/default","max_tokens":100,"stream":true,"temperature":0.5,"stop":["END","STOP"],
		"messages":[{"role":"system","content":"You are helpful."},
		{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}},{"type":"text","text":"what is this?"}]},
		{"role":"assistant","content":"I see an image.","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"x\":1}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"found it"},
		{"role":"user","content":"now answer"}],
		"tools":[{"type":"function","function":{"name":"lookup","description":"d","parameters":{"type":"object","properties":{"x":{"type":"integer"}}}}}],
		"tool_choice":{"type":"function","function":{"name":"lookup"}}}`)
	eqStr(t, full, `{"model":"mock/default","messages":[`+
		`{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}},{"type":"text","text":"what is this?"}]},`+
		`{"role":"assistant","content":[{"type":"text","text":"I see an image."},{"type":"tool_use","id":"call_1","name":"lookup","input":{"x":1}}]},`+
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"found it"},{"type":"text","text":"now answer"}]}],`+
		`"system":"You are helpful.","stream":true,"max_tokens":100,"temperature":0.5,"stop_sequences":["END","STOP"],`+
		`"tools":[{"name":"lookup","description":"d","input_schema":{"type":"object","properties":{"x":{"type":"integer"}}}}],"tool_choice":{"type":"tool","name":"lookup"}}`)

	// API-level validation that precedes conversion (validate_max_tokens_field)
	cases := []struct {
		val     string
		present bool
		field   string
		req     bool
		ok      bool
		msg     string
	}{
		{"", false, "max_tokens", false, true, ""},
		{"null", true, "max_tokens", false, true, ""},
		{"", false, "max_tokens", true, false, "max_tokens is required and must be a positive integer"},
		{"100", true, "max_tokens", false, true, ""},
		{"1000000", true, "max_tokens", false, true, ""},
		{"1000001", true, "max_tokens", false, false, "max_tokens exceeds maximum allowed value of 1000000"},
		{"99999999999999999999", true, "max_tokens", false, false, "max_tokens exceeds maximum allowed value of 1000000"},
		{"0", true, "max_tokens", false, false, "max_tokens must be a positive integer"},
		{"-1", true, "max_tokens", false, false, "max_tokens must be a positive integer"},
		{"1.5", true, "max_tokens", false, false, "max_tokens must be a positive integer"},
		{"10.0", true, "max_tokens", false, false, "max_tokens must be a positive integer"},
		{"true", true, "max_tokens", false, false, "max_tokens must be a positive integer"},
		{`"10"`, true, "max_completion_tokens", false, false, "max_completion_tokens must be a positive integer"},
		{"[1]", true, "max_tokens", false, false, "max_tokens must be a positive integer"},
	}
	for _, c := range cases {
		msg, ok := ValidateMaxTokens([]byte(c.val), c.present, c.field, c.req)
		if ok != c.ok || msg != c.msg {
			t.Fatalf("ValidateMaxTokens(%s,%v): got (%q,%v) want (%q,%v)", c.val, c.present, msg, ok, c.msg, c.ok)
		}
	}
}

func TestC_TRANSLATIONS_011_tools_and_tool_choice(t *testing.T) {
	got := conv(t, `{"model":"m","messages":[],"tools":[
		"bad",
		{"type":"function","function":{"name":"a","description":"d","parameters":{"type":"object","properties":{"x":{}}},"strict":true}},
		{"name":"flat","parameters":{}},
		{"function":{"name":""}},
		{"function":{"name":5}},
		{"function":{}},
		{"type":"function","function":{"name":"s","strict":false,"description":null}},
		{"function":"notdict","name":"viaflat","description":"fd"}
	]}`)
	eqStr(t, got, `{"model":"m","messages":[],"max_tokens":8192,"tools":[`+
		`{"name":"a","description":"d","input_schema":{"type":"object","properties":{"x":{}}},"strict":true},`+
		`{"name":"flat","description":"","input_schema":{"type":"object","properties":{}}},`+
		`{"name":"s","description":"","input_schema":{"type":"object","properties":{}},"strict":false},`+
		`{"name":"viaflat","description":"fd","input_schema":{"type":"object","properties":{}}}]}`)

	// no surviving tool => no tools key; non-list tools ignored
	eqStr(t, conv(t, `{"model":"m","messages":[],"tools":[{"function":{"name":""}}]}`), `{"model":"m","messages":[],"max_tokens":8192}`)
	eqStr(t, conv(t, `{"model":"m","messages":[],"tools":{"a":1}}`), `{"model":"m","messages":[],"max_tokens":8192}`)

	// strict is forwarded verbatim in value and type
	eqStr(t, conv(t, `{"messages":[],"tools":[{"function":{"name":"a","strict":"yes"}},{"function":{"name":"b","strict":null}}]}`),
		`{"model":"","messages":[],"max_tokens":8192,"tools":[{"name":"a","description":"","input_schema":{"type":"object","properties":{}},"strict":"yes"},{"name":"b","description":"","input_schema":{"type":"object","properties":{}},"strict":null}]}`)

	// the converted schema is a copy owned by the outbound request
	in := mo(t, `{"messages":[],"tools":[{"function":{"name":"a","parameters":{"type":"object","properties":{"x":{"type":"integer"}}}}}]}`)
	before := string(in.Bytes())
	out := OpenAIChatToAnthropicRequest(in)
	out.SetRaw("tools", []byte(`[]`))
	if string(in.Bytes()) != before {
		t.Fatal("input affected by output mutation")
	}

	choice := []struct{ in, want string }{
		{`"auto"`, `{"type":"auto"}`},
		{`"none"`, `{"type":"none"}`},
		{`"required"`, `{"type":"any"}`},
		{`"whatever"`, `{"type":"auto"}`},
		{`{"type":"function","function":{"name":"lookup"}}`, `{"type":"tool","name":"lookup"}`},
		{`{"type":"function","function":{}}`, `{"type":"tool","name":""}`},
		{`{"type":"function","function":"lookup"}`, `{"type":"auto"}`},
		{`{"type":"function"}`, `{"type":"auto"}`},
		{`{"type":"none"}`, `{"type":"none"}`},
		{`{"type":"required"}`, `{"type":"any"}`},
		{`{"type":"auto"}`, `{"type":"auto"}`},
		{`{"type":"weird"}`, `{"type":"auto"}`},
		{`{}`, `{"type":"auto"}`},
	}
	for _, c := range choice {
		// tool_choice is emitted whenever not null, even without tools
		eqStr(t, conv(t, `{"messages":[],"tool_choice":`+c.in+`}`), `{"model":"","messages":[],"max_tokens":8192,"tool_choice":`+c.want+`}`)
	}
	// null and non-str/dict tool_choice emit nothing; no disable_parallel_tool_use mapping
	for _, in := range []string{`null`, `5`, `[1]`, `true`} {
		eqStr(t, conv(t, `{"messages":[],"tool_choice":`+in+`,"parallel_tool_calls":false}`), `{"model":"","messages":[],"max_tokens":8192}`)
	}
}
