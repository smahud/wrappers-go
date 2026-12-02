// Parity: robustness and boundary tests for every translate/messages converter | TRANSLATIONS-007, TRANSLATIONS-010, TRANSLATIONS-012, TRANSLATIONS-013, TRANSLATIONS-045, TRANSLATIONS-053, TRANSLATIONS-049, CONTRACT-053
package messages

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// exerciseAll runs every converter over one parsed document and asserts the universal properties: no panic, the input is
// never mutated, and every produced object is valid JSON that parses back.
func exerciseAll(t testing.TB, doc *jsonedit.Obj) {
	t.Helper()
	before := string(doc.Bytes())
	check := func(name string, o *jsonedit.Obj) {
		if o == nil {
			return
		}
		if _, err := jsonedit.Parse(o.Bytes()); err != nil {
			t.Fatalf("%s produced invalid JSON %q: %v (input %s)", name, o.Bytes(), err, before)
		}
	}
	check("chat2anthropic", OpenAIChatToAnthropicRequest(doc))
	check("a2o", AnthropicToOpenAIResponse(doc, "m"))
	check("o2a", OpenAIToAnthropicResponse(doc, "m", ""))
	check("o2a-rid", OpenAIToAnthropicResponse(doc, "", "msg_1"))
	check("normalize", NormalizeUpstreamErrorValue(500, doc.Bytes()))
	check("normalize-text", NormalizeUpstreamError(429, doc.Bytes()))
	_, _ = ExtractInternalReasoning(doc)
	if s, ok := doc.Str("content"); ok {
		_, _ = ParseDSMLFromText(s)
		_, _ = ExtractInlineThinking(s)
		_ = StripTrailingThinkTags(s)
		_ = FilterSpecialTokens(s)
	}
	if els, ok := doc.Arr("messages"); ok {
		_ = RepairOrphanToolMessages(els)
		_ = RepairOrphanToolMessagesNous(els)
		_ = ValidateChatMessages(els, true)
		_ = ValidateAnthropicMessages(els, true)
	}
	if v, ok := doc.Get("max_tokens"); ok {
		_, _ = ValidateMaxTokens(v, true, "max_tokens", false)
	}
	if after := string(doc.Bytes()); after != before {
		t.Fatalf("input mutated:\nbefore %s\n after %s", before, after)
	}
	clone := doc.Clone()
	StripCacheControl(clone)
	if strings.Contains(string(clone.Bytes()), `"cache_control"`) {
		t.Fatalf("cache_control survived: %s", clone.Bytes())
	}
	if string(doc.Bytes()) != before {
		t.Fatal("original changed by stripping a clone")
	}
}

type gen struct{ rng *rand.Rand }

var genKeys = []string{"model", "messages", "role", "content", "tool_calls", "tool_call_id", "id", "type", "text", "function", "name",
	"arguments", "image_url", "url", "choices", "message", "finish_reason", "usage", "prompt_tokens", "completion_tokens", "input_tokens",
	"output_tokens", "reasoning_content", "reasoning", "stop", "stream", "max_tokens", "tools", "tool_choice", "parameters", "strict",
	"description", "error", "msg", "cache_control", "stop_reason", "thinking", "input", "prompt_tokens_details", "cached_tokens", "x"}

var genStrings = []string{"", "a", "user", "assistant", "tool", "system", "developer", "function", "text", "image_url", "tool_use", "thinking",
	"<think>r</think>x", "x</think>", "data:image/png;base64,QQ", "data:nocomma", "https://x/y.png", "{\"a\":1}", "[1,2]", "not json",
	"<|DSML|tool_calls><|DSML|invoke name=\"f\"><|DSML|parameter name=\"p\">v</|DSML|parameter></|DSML|invoke></|DSML|tool_calls>",
	"é世界", "auto", "none", "required", "stop", "length", "tool_calls", "end_turn", "tool_use", "msg_1", "\n", "<html>cloudflare</html>"}

func (g gen) value(depth int) string {
	switch n := g.rng.Intn(10); {
	case n < 2 || depth <= 0:
		return fmt.Sprintf("%q", genStrings[g.rng.Intn(len(genStrings))])
	case n == 2:
		return []string{"0", "1", "-1", "2.5", "1e3", "99999999999999999999", "-0"}[g.rng.Intn(7)]
	case n == 3:
		return []string{"true", "false", "null"}[g.rng.Intn(3)]
	case n < 6:
		var parts []string
		for i := g.rng.Intn(4); i > 0; i-- {
			parts = append(parts, g.value(depth-1))
		}
		return "[" + strings.Join(parts, ",") + "]"
	default:
		return g.object(depth - 1)
	}
}

func (g gen) object(depth int) string {
	var parts []string
	for i := g.rng.Intn(6); i > 0; i-- {
		parts = append(parts, fmt.Sprintf("%q:%s", genKeys[g.rng.Intn(len(genKeys))], g.value(depth)))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// Translators never panic on arbitrary JSON (design 6.6: fuzz target for translators).
func TestC_TRANSLATIONS_053_translators_never_panic_on_arbitrary_json(t *testing.T) {
	g := gen{rand.New(rand.NewSource(53))}
	for i := 0; i < 3000; i++ {
		doc, err := jsonedit.Parse([]byte(g.object(4)))
		if err != nil {
			t.Fatal(err)
		}
		exerciseAll(t, doc)
	}
}

func FuzzTranslatorsNoPanic(f *testing.F) {
	for _, s := range []string{
		`{}`, `{"messages":[{"role":"user","content":"x"}]}`,
		`{"choices":[{"message":{"content":"<think>a</think>b","tool_calls":[{"id":"1","function":{"name":"f","arguments":"{"}}]},"finish_reason":"stop"}]}`,
		`{"content":[{"type":"tool_use","input":{"a":1}},{"type":"thinking","thinking":"t"}],"usage":{"input_tokens":1}}`,
		`{"error":{"message":"{\"error\":{\"message\":\"x\"}}"}}`,
		`{"messages":[{"role":"tool","content":[{"type":"text","text":"a"}]},{"role":"assistant","tool_calls":[{"id":"x"}]}],"tools":[{"function":{"name":"n","strict":1}}],"tool_choice":{"type":"function","function":{}}}`,
		`{"stop":["a",1],"max_tokens":1e400,"messages":[{"role":"user","content":[{"type":"image_url","image_url":"data:,"}]}]}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		doc, err := jsonedit.Parse(b)
		if err != nil {
			t.Skip()
		}
		exerciseAll(t, doc)
	})
}

// Unknown-field boundary: the Chat->Anthropic converter drops everything the matrix says it drops and nothing else;
// the shared response converters carry only the documented fields.
func TestC_TRANSLATIONS_010_unknown_field_boundary(t *testing.T) {
	out := OpenAIChatToAnthropicRequest(mo(t, `{"model":"m","messages":[],"zzz_future":{"a":1},"user":"u","n":3,"temperature":1,"top_k":null}`))
	for _, k := range out.Keys() {
		switch k {
		case "model", "messages", "max_tokens", "temperature":
		default:
			t.Fatalf("unexpected key %q in %s", k, out.Bytes())
		}
	}
	a := AnthropicToOpenAIResponse(mo(t, `{"content":"x","zzz":1,"stop_sequence":null,"container":{"id":"c"}}`), "m")
	for _, k := range a.Keys() {
		switch k {
		case "id", "object", "created", "model", "choices", "usage":
		default:
			t.Fatalf("unexpected key %q", k)
		}
	}
	o := OpenAIToAnthropicResponse(mo(t, `{"choices":[{"message":{"content":"x"}}],"zzz":1,"system_fingerprint":"f","service_tier":"t"}`), "m", "")
	if got := strings.Join(o.Keys(), ","); got != "id,type,role,model,content,stop_reason,stop_sequence,usage" {
		t.Fatalf("keys %s", got)
	}
}

func TestPyReprAndStr(t *testing.T) {
	cases := map[string]string{
		`null`: "None", `true`: "True", `false`: "False", `5`: "5", `-0`: "0", `1.5`: "1.5", `1e3`: "1000.0", `"a"`: "a",
		`[1,"a",null,{"k":[true]}]`: "[1, 'a', None, {'k': [True]}]", `{"a":"it's"}`: `{'a': "it's"}`, `{"a":"q\"'"}`: `{'a': 'q"\''}`,
		`"é\n\t\u0001"`: "é\n\t\x01", `1e999`: "inf", `-1e999`: "-inf", `NaN`: "nan", `100000000000000000000`: "100000000000000000000",
	}
	for in, want := range cases {
		eqStr(t, pyStr(raw(in)), want)
	}
	eqStr(t, pyRepr(raw(`"é\n\x7f"`[0:0]+`"é\n\u007f"`)), `'é\n\x7f'`)
	eqStr(t, truncRunes("aé世界z", 3), "aé世")
	eqStr(t, truncRunes("abc", 10), "abc")
	if truthy(raw(`0.0`)) || truthy(raw(`-0`)) || truthy(raw(`0e5`)) || !truthy(raw(`0.1`)) || !truthy(raw(`NaN`)) || truthy(raw(`[]`)) || truthy(raw(`{}`)) || !truthy(raw(`[0]`)) || truthy(raw(`""`)) || truthy(raw(`null`)) || truthy(raw(`false`)) {
		t.Fatal("truthiness")
	}
}
