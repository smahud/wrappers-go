// Parity: common/context_recovery.py:1-260; tests/test_context_recovery.py | RESPONSES-026, RESPONSES-027, RESPONSES-028, RESPONSES-031
package ctxrecovery

import (
	"bytes"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

const ctxErrorBody = `{"error": {"code": "context_length_exceeded", "message": "This model's maximum context length is 10000 tokens. However, you requested 12000 tokens (8000 in the messages, 4000 in the completion)."}}`

const bodyJSON = `{"model":"exact/model","max_tokens":4000,"messages":[{"role":"system","content":"preserve"},{"role":"assistant","tool_calls":[{"id":"call_x","type":"function","function":{"name":"run","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_x","content":"keep result"},{"role":"user","content":"current request"}],"tools":[{"type":"function","function":{"name":"run","parameters":{"type":"object"}}}],"future_field":{"opaque":["keep",null]}}`

func mustObj(t *testing.T, doc string) *jsonedit.Obj {
	t.Helper()
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse %s: %v", doc, err)
	}
	return o
}

func ev(t *testing.T, status int, body string) (Evidence, bool) {
	t.Helper()
	return ParseContextError(status, []byte(body))
}

func numStr(n Num) string {
	if !n.Set {
		return "None"
	}
	return strings.TrimSpace(string(Evidence{ContextWindow: n}.JSON()[len(`{"context_window": `):strings.Index(string(Evidence{ContextWindow: n}.JSON()), ",")]))
}

func triple(e Evidence) [3]string {
	return [3]string{numStr(e.ContextWindow), numStr(e.InputTokens), numStr(e.MaxOutputTokens)}
}

func TestC_RESPONSES_026_StatusGate(t *testing.T) {
	for _, st := range []int{200, 401, 404, 429, 503, 399, 500} {
		if _, ok := ev(t, st, ctxErrorBody); ok {
			t.Errorf("status %d produced evidence", st)
		}
	}
	for _, st := range []int{400, 413, 422} {
		e, ok := ev(t, st, ctxErrorBody)
		if !ok || triple(e) != [3]string{"10000", "8000", "None"} {
			t.Errorf("status %d: ok=%v %v", st, ok, triple(e))
		}
	}
}

func TestC_RESPONSES_026_BodyDecoding(t *testing.T) {
	// plain (non-JSON) text is treated as {'message': text}
	e, ok := ev(t, 400, "This model's maximum context length is 10000 tokens (8000 in the messages)")
	if !ok || triple(e) != [3]string{"10000", "8000", "None"} {
		t.Errorf("plain text: %v %v", ok, triple(e))
	}
	// a JSON document that is not an object yields nothing, even with a context-looking string inside
	for _, doc := range []string{`["maximum context length is 10000"]`, `"maximum context length is 10000"`, `5`, `null`, `true`} {
		if _, ok := ev(t, 400, doc); ok {
			t.Errorf("non-dict %s produced evidence", doc)
		}
	}
	// message text: detail.message || detail.detail, only when a str
	if e, ok := ev(t, 400, `{"detail":"maximum context length is 4096"}`); !ok || triple(e) != [3]string{"4096", "None", "None"} {
		t.Errorf("detail fallback: %v %v", ok, triple(e))
	}
	if e, ok := ev(t, 400, `{"error":{"message":"","detail":"maximum context length is 2048"}}`); !ok || e.ContextWindow.V != 2048 {
		t.Errorf("empty message falls to detail: %v %v", ok, triple(e))
	}
	if _, ok := ev(t, 400, `{"error":{"message":["maximum context length is 2048"]}}`); ok {
		t.Error("a list message must not be scanned")
	}
	if _, ok := ev(t, 400, `{"error":{"message":7}}`); ok {
		t.Error("a numeric message must not be scanned")
	}
	// the serialised echoed request is never scanned
	if _, ok := ev(t, 400, `{"input":"maximum context length is 10 tokens","messages":[{"content":"prompt is too long"}]}`); ok {
		t.Error("echoed request scanned")
	}
	// code gate without numbers
	if e, ok := ev(t, 400, `{"error":{"code":"CONTEXT_LENGTH_EXCEEDED"}}`); !ok || triple(e) != [3]string{"None", "None", "None"} {
		t.Errorf("code: %v %v", ok, triple(e))
	}
	if e, ok := ev(t, 400, `{"error":{"type":"prompt_too_long"}}`); !ok || e.ContextWindow.Set {
		t.Errorf("type as code: %v", ok)
	}
	// the message is truncated to 16000 characters before the patterns run
	long := strings.Repeat("x", 16000) + " maximum context length is 4096"
	if _, ok := ev(t, 400, `{"error":{"message":"`+long+`"}}`); ok {
		t.Error("text beyond 16000 characters was scanned")
	}
	inside := strings.Repeat("x", 15000) + " maximum context length is 4096"
	if e, ok := ev(t, 400, `{"error":{"message":"`+inside+`"}}`); !ok || e.ContextWindow.V != 4096 {
		t.Errorf("text within the limit: %v", ok)
	}
}

func TestC_RESPONSES_026_NestedMetadataRaw(t *testing.T) {
	// OpenRouter-style wrapped error: metadata.raw is a JSON string parsed recursively
	inner := strings.ReplaceAll(ctxErrorBody, `"`, `\"`)
	e, ok := ev(t, 400, `{"error":{"metadata":{"raw":"`+inner+`"}}}`)
	if !ok || triple(e) != [3]string{"10000", "8000", "None"} {
		t.Errorf("nested: %v %v", ok, triple(e))
	}
	// the nested result wins even when the outer text has its own evidence
	e, ok = ev(t, 400, `{"error":{"message":"maximum context length is 1","metadata":{"raw":"{\"error\":{\"message\":\"maximum context length is 2\"}}"}}}`)
	if !ok || e.ContextWindow.V != 2 {
		t.Errorf("nested precedence: %v %v", ok, triple(e))
	}
	// nested without evidence: the outer message is used
	e, ok = ev(t, 400, `{"error":{"message":"maximum context length is 3","metadata":{"raw":"{\"error\":{\"message\":\"nothing\"}}"}}}`)
	if !ok || e.ContextWindow.V != 3 {
		t.Errorf("nested fallthrough: %v %v", ok, triple(e))
	}
	// non-string raw is ignored
	if _, ok := ev(t, 400, `{"error":{"metadata":{"raw":{"error":{"message":"maximum context length is 3"}}}}}`); ok {
		t.Error("object raw scanned")
	}
	// a status-200 style gate also applies to the nested call (same status)
	if _, ok := ev(t, 404, `{"error":{"metadata":{"raw":"{\"error\":{\"message\":\"maximum context length is 3\"}}"}}}`); ok {
		t.Error("status gate bypassed")
	}
}

func TestC_RESPONSES_026_ObjectEntryPoint(t *testing.T) {
	o := mustObj(t, ctxErrorBody)
	e, ok := ParseContextErrorObj(400, o)
	if !ok || triple(e) != [3]string{"10000", "8000", "None"} {
		t.Fatalf("obj: %v %v", ok, triple(e))
	}
	if _, ok := ParseContextErrorObj(429, o); ok {
		t.Fatal("gate")
	}
	if _, ok := ParseContextErrorObj(400, nil); ok {
		t.Fatal("nil")
	}
}

func TestC_RESPONSES_027_ProviderShapes(t *testing.T) {
	cases := []struct {
		name string
		body string
		want [3]string
	}{
		{"prompt too long", `{"error":{"message":"prompt is too long: 213462 tokens > 200000 maximum"}}`, [3]string{"200000", "213462", "None"}},
		{"sum", `{"error":{"message":"input length and max_tokens exceed context limit: 8000 + 4000 > 10000"}}`, [3]string{"10000", "8000", "None"}},
		{"max_tokens le", `{"error":{"message":"max_tokens must be <= 8192"}}`, [3]string{"None", "None", "8192"}},
		{"fastapi", `{"detail":[{"loc":["body","max_tokens"],"type":"less_than_equal","ctx":{"le":8192},"input":100000}]}`, [3]string{"None", "None", "8192"}},
		{"structured", `{"error":{"code":"context_length_exceeded","max_context_length":10000,"input_tokens":8000}}`, [3]string{"10000", "8000", "None"}},
		{"structured alt", `{"error":{"code":"context_length_exceeded","context_length":9000,"prompt_tokens":"700","max_output_tokens":512}}`, [3]string{"9000", "700", "512"}},
		{"nvidia details", `{"details":{"type":"context_length","limit":1048576,"actual":1129054}}`, [3]string{"1048576", "1129054", "None"}},
		{"nvidia nested details", `{"error":{"details":{"type":"context_length","limit":2048,"actual":3000}}}`, [3]string{"2048", "3000", "None"}},
		{"openai", ctxErrorBody, [3]string{"10000", "8000", "None"}},
		{"max_completion_tokens at most", `{"error":{"message":"max_completion_tokens should be at most 16384"}}`, [3]string{"None", "None", "16384"}},
		{"unicode le", `{"error":{"message":"max_output_tokens must be ≤ 4096"}}`, [3]string{"None", "None", "4096"}},
		{"is limited to", `{"error":{"message":"max_tokens is limited to 2,048"}}`, [3]string{"None", "None", "2048"}},
		{"quoted field", `{"error":{"message":"'max_tokens' cannot exceed 1000"}}`, [3]string{"None", "None", "1000"}},
		{"must not exceed", `{"error":{"message":"max_tokens must not exceed 99"}}`, [3]string{"None", "None", "99"}},
		{"maximum output tokens", `{"error":{"message":"maximum output tokens is 8192"}}`, [3]string{"None", "None", "8192"}},
		{"maximum completion length", `{"error":{"message":"Maximum completion length: 777"}}`, [3]string{"None", "None", "777"}},
		{"input token count", `{"error":{"message":"maximum context window is 4096 tokens; input token count is 5000"}}`, [3]string{"4096", "5000", "None"}},
		{"prompt tokens in input", `{"error":{"message":"maximum context length of 1000, but 1500 prompt tokens"}}`, [3]string{"1000", "1500", "None"}},
		{"max context window is", `{"error":{"message":"max context window = 32768"}}`, [3]string{"32768", "None", "None"}},
		{"case insensitive", `{"error":{"message":"MAXIMUM CONTEXT LENGTH IS 128000"}}`, [3]string{"128000", "None", "None"}},
		{"definite by text only", `{"error":{"message":"the context window would exceed the limit"}}`, [3]string{"None", "None", "None"}},
		{"too long by text only", `{"error":{"message":"your prompt is too long"}}`, [3]string{"None", "None", "None"}},
	}
	for _, c := range cases {
		e, ok := ev(t, 400, c.body)
		if !ok || triple(e) != c.want {
			t.Errorf("%s: ok=%v got %v want %v", c.name, ok, triple(e), c.want)
		}
	}
}

func TestC_RESPONSES_027_NumberSyntax(t *testing.T) {
	cases := []struct {
		msg  string
		want string // context window or "None" when no evidence
	}{
		{"maximum context length is 8192 tokens", "8192"},
		{"maximum context length is 8,192 tokens", "8192"},
		{"maximum context length is 1,048,576 tokens", "1048576"},
		{"maximum context length is 999999999999999999", "999999999999999999"},
		{"maximum context length is 10000. However", "10000"},
		{"maximum context length is 10000, however", "10000"},
		{"maximum context length is 0", "None"},
		{"maximum context length is 1M tokens", "NONE"},
		{"maximum context length is 8.5k tokens", "NONE"},
		{"maximum context length is 10000.5 tokens", "NONE"},
		{"maximum context length is 12,34 tokens", "NONE"},
		{"maximum context length is 1,2345 tokens", "NONE"},
		{"maximum context length is 1234567890123456789 tokens", "NONE"},
		{"maximum context length is 100k", "NONE"},
		{"maximum context length is x4096", "NONE"},
		{"maximum context lengthis4096", "NONE"},
		{"maximum context length is 4096_000", "NONE"},
		{"maximum context length is 4096abc", "NONE"},
		// six comma groups: five groups are matched, then the lookahead sees ",7" and every shorter form fails too
		{"maximum context length is 1,234,567,890,123,456,789 tokens", "NONE"},
	}
	for _, c := range cases {
		body := `{"error":{"message":"` + c.msg + `"}}`
		e, ok := ev(t, 400, body)
		switch c.want {
		case "NONE":
			if ok {
				t.Errorf("%q: unexpected evidence %v", c.msg, triple(e))
			}
		case "None":
			if !ok || e.ContextWindow.Set {
				t.Errorf("%q: expected evidence with unset window, got ok=%v %v", c.msg, ok, triple(e))
			}
		default:
			if !ok || numStr(e.ContextWindow) != c.want {
				t.Errorf("%q: got ok=%v %v want %s", c.msg, ok, triple(e), c.want)
			}
		}
	}
	// five comma groups after 1-18 digits is the maximum accepted form; beyond int64 the value saturates
	if e, ok := ev(t, 400, `{"error":{"message":"maximum context length is 234,567,890,123,456,789"}}`); !ok || e.ContextWindow.V != 234567890123456789 {
		t.Errorf("five groups: ok=%v %v", ok, triple(e))
	}
	if e, ok := ev(t, 400, `{"error":{"message":"maximum context length is 999999999999999999,999,999,999,999,999"}}`); !ok || e.ContextWindow.V != 9223372036854775807 {
		t.Errorf("33-digit number saturates: ok=%v %v", ok, triple(e))
	}
}

func TestC_RESPONSES_027_Quirks(t *testing.T) {
	// the NVIDIA details type with no usable limit is NOT definite on its own
	if _, ok := ev(t, 400, `{"details":{"type":"context_length","limit":"n/a","actual":-3}}`); ok {
		t.Error("details without usable numbers must not be definite")
	}
	// ... but it fills gaps when another condition made the error definite; existing parsed values win
	e, ok := ev(t, 400, `{"details":{"type":"context_length","limit":500,"actual":700},"error":{"message":"maximum context length is 1000"}}`)
	if !ok || triple(e) != [3]string{"1000", "700", "None"} {
		t.Errorf("existing wins: %v %v", ok, triple(e))
	}
	// details that is not a dict or has another type is ignored
	if _, ok := ev(t, 400, `{"details":[{"type":"context_length","limit":5,"actual":6}]}`); ok {
		t.Error("list details")
	}
	// 'max_tokens must be at least N' and a loc under tools[0].max_tokens are not evidence
	if _, ok := ev(t, 400, `{"error":{"message":"max_tokens must be at least 4096"}}`); ok {
		t.Error("at least")
	}
	if _, ok := ev(t, 400, `{"detail":[{"loc":["body","tools",0,"max_tokens"],"type":"less_than_equal","ctx":{"le":1}}]}`); ok {
		t.Error("nested loc")
	}
	// the minimum of several FastAPI caps wins; items of another type or without a positive le are skipped
	e, ok = ev(t, 422, `{"detail":[{"loc":["body","max_tokens"],"type":"less_than_equal","ctx":{"le":8192}},{"loc":["body","max_completion_tokens"],"type":"less_than_equal","ctx":{"le":4096}},{"loc":["body","max_tokens"],"type":"greater_than","ctx":{"le":1}},{"loc":["body","max_tokens"],"type":"less_than_equal","ctx":{"le":0}},"x",{"loc":[],"type":"less_than_equal"}]}`)
	if !ok || triple(e) != [3]string{"None", "None", "4096"} {
		t.Errorf("min caps: %v %v", ok, triple(e))
	}
	// a bare max_tokens loc (no body prefix) is accepted; a foreign part is not
	if e, ok := ev(t, 422, `{"detail":[{"loc":["max_tokens"],"type":"less_than_equal","ctx":{"le":10}}]}`); !ok || e.MaxOutputTokens.V != 10 {
		t.Errorf("bare loc: %v", ok)
	}
	if _, ok := ev(t, 422, `{"detail":[{"loc":["query","max_tokens"],"type":"less_than_equal","ctx":{"le":10}}]}`); ok {
		t.Error("foreign loc part")
	}
	// lazy backtracking: the first ': A + B > C' has an invalid number, the second is valid
	e, ok = ev(t, 400, `{"error":{"message":"input length and max_tokens exceed context limit: 12345678901234567890 + 4 > 5 ; again context limit: 8000 + 4000 > 10000"}}`)
	if !ok || triple(e) != [3]string{"10000", "8000", "None"} {
		t.Errorf("lazy retry: %v %v", ok, triple(e))
	}
	// the JSON field order of the persisted evidence
	if got := string(Evidence{ContextWindow: Num{V: 1, Set: true}, MaxOutputTokens: Num{V: 3, Set: true}}.JSON()); got != `{"context_window": 1, "input_tokens": null, "max_output_tokens": 3}` {
		t.Errorf("asdict json: %s", got)
	}
}

func plan(t *testing.T, payload, errBody string, status int, attempted bool) (Plan, *jsonedit.Obj, []byte) {
	t.Helper()
	o := mustObj(t, payload)
	before := append([]byte(nil), o.Bytes()...)
	return PlanRecovery(o, status, []byte(errBody), attempted), o, before
}

func TestC_RESPONSES_028_ReducesToExactRoom(t *testing.T) {
	for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		body := mustObj(t, bodyJSON)
		raw, _ := body.Get("max_tokens")
		body.Delete("max_tokens")
		body.SetRaw(field, raw)
		before := append([]byte(nil), body.Bytes()...)
		p := PlanRecovery(body, 400, []byte(ctxErrorBody), false)
		if p.Action != ActionReducedOutput || p.RetryPayload == nil || p.Evidence == nil {
			t.Fatalf("%s: %+v", field, p)
		}
		if triple(*p.Evidence) != [3]string{"10000", "8000", "None"} {
			t.Fatalf("%s evidence %v", field, triple(*p.Evidence))
		}
		got, _ := p.RetryPayload.Get(field)
		if string(got) != "2000" {
			t.Fatalf("%s reduced to %s, want 2000", field, got)
		}
		if !bytes.Equal(body.Bytes(), before) {
			t.Fatalf("%s: payload mutated", field)
		}
		again := PlanRecovery(p.RetryPayload, 400, []byte(ctxErrorBody), true)
		if again.RetryPayload != nil || again.Action != ActionRetryExhausted || again.Evidence == nil {
			t.Fatalf("%s: second plan %+v", field, again)
		}
	}
}

func TestC_RESPONSES_028_DecisionTable(t *testing.T) {
	const tooLong = `{"error":{"message":"prompt is too long: 213462 tokens > 200000 maximum"}}`
	const codeOnly = `{"error":{"code":"context_length_exceeded"}}`
	cases := []struct {
		name    string
		payload string
		err     string
		status  int
		att     bool
		action  string
	}{
		{"not a context error", bodyJSON, `{"error":{"message":"invalid model"}}`, 400, false, ActionNotContextError},
		{"wrong status", bodyJSON, ctxErrorBody, 429, false, ActionNotContextError},
		{"retry exhausted", bodyJSON, ctxErrorBody, 400, true, ActionRetryExhausted},
		{"input does not fit", bodyJSON, tooLong, 400, false, ActionCompactInput},
		{"room exactly zero", bodyJSON, `{"error":{"message":"maximum context length is 8000; 8000 in the messages"}}`, 400, false, ActionCompactInput},
		{"no candidates", bodyJSON, codeOnly, 400, false, ActionCompactInputOrReduceOut},
		{"cap not below current", `{"max_tokens":2000,"messages":[]}`, ctxErrorBody, 400, false, ActionCompactInputOrReduceOut},
		{"cap equal current", `{"max_tokens":2000}`, ctxErrorBody, 400, false, ActionCompactInputOrReduceOut},
		{"no explicit field", `{"messages":[]}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"two fields", `{"max_tokens":4000,"max_completion_tokens":4000}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"null field", `{"max_tokens":null}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"string field", `{"max_tokens":"4000"}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"bool field", `{"max_tokens":true}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"float field", `{"max_tokens":4000.0}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"zero field", `{"max_tokens":0}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"negative field", `{"max_tokens":-5}`, ctxErrorBody, 400, false, ActionSetExplicitOutputLimit},
		{"thinking budget", `{"max_tokens":4000,"thinking":{"type":"enabled","budget_tokens":2048}}`, ctxErrorBody, 400, false, ActionAdjustReasoningBudget},
		{"min_tokens", `{"max_tokens":4000,"min_tokens":2500}`, ctxErrorBody, 400, false, ActionAdjustReasoningBudget},
		{"min_new_tokens as digit string", `{"max_tokens":4000,"min_new_tokens":"2500"}`, ctxErrorBody, 400, false, ActionAdjustReasoningBudget},
		{"floor equal cap", `{"max_tokens":4000,"min_tokens":2000}`, ctxErrorBody, 400, false, ActionAdjustReasoningBudget},
		{"floor below cap", `{"max_tokens":4000,"min_tokens":1999}`, ctxErrorBody, 400, false, ActionReducedOutput},
		{"ignored non positive floor", `{"max_tokens":4000,"min_tokens":-9,"thinking":"x","reasoning":{"budget_tokens":true}}`, ctxErrorBody, 400, false, ActionReducedOutput},
	}
	for _, c := range cases {
		p, _, _ := plan(t, c.payload, c.err, c.status, c.att)
		if p.Action != c.action {
			t.Errorf("%s: action %s want %s", c.name, p.Action, c.action)
		}
		if (p.RetryPayload != nil) != (c.action == ActionReducedOutput) {
			t.Errorf("%s: retry payload presence wrong", c.name)
		}
		if (p.Evidence == nil) != (c.action == ActionNotContextError) {
			t.Errorf("%s: evidence presence wrong", c.name)
		}
	}
}

func TestC_RESPONSES_028_ReasoningControlsFloor(t *testing.T) {
	for _, ctl := range []string{
		`"reasoning_budget":2000`, `"max_thinking_tokens":2000`,
		`"reasoning":{"budget_tokens":2000}`, `"reasoning":{"max_tokens":2000}`,
		`"thinking":{"budget_tokens":2000}`, `"thinking":{"max_tokens":2000}`,
		`"chat_template_kwargs":{"reasoning_budget":2000}`, `"chat_template_kwargs":{"max_thinking_tokens":2000}`,
		`"chat_template_kwargs":{"thinking_budget":2000}`,
	} {
		p, o, before := plan(t, `{"model":"m","max_tokens":4000,`+ctl+`}`, ctxErrorBody, 400, false)
		if p.Action != ActionAdjustReasoningBudget || p.RetryPayload != nil {
			t.Errorf("%s: %s", ctl, p.Action)
		}
		if !bytes.Equal(o.Bytes(), before) {
			t.Errorf("%s: payload mutated", ctl)
		}
	}
}

func TestC_RESPONSES_028_OutputCapFromEvidence(t *testing.T) {
	// the smaller of (window - input) and the provider output cap
	p, _, _ := plan(t, `{"max_tokens":4000}`, `{"error":{"message":"maximum context length is 10000 tokens; 8000 in the messages; max_tokens must be <= 1500"}}`, 400, false)
	if got, _ := p.RetryPayload.Get("max_tokens"); p.Action != ActionReducedOutput || string(got) != "1500" {
		t.Errorf("min of room and cap: %s %s", p.Action, got)
	}
	// only a provider output cap, no window
	p, _, _ = plan(t, `{"max_completion_tokens":9000}`, `{"error":{"message":"max_completion_tokens must be <= 8192"}}`, 400, false)
	if got, _ := p.RetryPayload.Get("max_completion_tokens"); p.Action != ActionReducedOutput || string(got) != "8192" {
		t.Errorf("cap only: %s %s", p.Action, got)
	}
	// a window without an input count gives no room
	p, _, _ = plan(t, `{"max_tokens":4000}`, `{"error":{"message":"maximum context length is 10000 tokens"}}`, 400, false)
	if p.Action != ActionCompactInputOrReduceOut {
		t.Errorf("window only: %s", p.Action)
	}
}

func TestC_RESPONSES_031_PayloadNeverMutatedAndOnlyFieldChanges(t *testing.T) {
	body := mustObj(t, bodyJSON)
	body.SetRaw("stream", []byte("true"))
	body.SetRaw("previous_response_id", []byte(`"native-history-id"`))
	before := append([]byte(nil), body.Bytes()...)
	p := PlanRecovery(body, 400, []byte(ctxErrorBody), false)
	if p.Action != ActionReducedOutput {
		t.Fatal(p.Action)
	}
	if !bytes.Equal(body.Bytes(), before) {
		t.Fatal("client payload mutated")
	}
	want := mustObj(t, string(before))
	want.SetRaw("max_tokens", []byte("2000"))
	if !bytes.Equal(p.RetryPayload.Bytes(), want.Bytes()) {
		t.Fatalf("retry differs beyond the single field:\n got %s\nwant %s", p.RetryPayload.Bytes(), want.Bytes())
	}
	// key order, future fields, null and tools are untouched
	if keys := strings.Join(p.RetryPayload.Keys(), ","); keys != strings.Join(body.Keys(), ",") {
		t.Fatalf("key order changed: %s", keys)
	}
	// mutating the retry never reaches the original
	p.RetryPayload.SetRaw("model", []byte(`"other"`))
	if !bytes.Equal(body.Bytes(), before) {
		t.Fatal("retry shares state with the original")
	}
}

func TestC_RESPONSES_031_StateOneRepairAcrossKeyRotation(t *testing.T) {
	st := NewState(true)
	body := mustObj(t, bodyJSON)
	original := append([]byte(nil), body.Bytes()...)

	// attempt 1 on key A: context error -> one reduced retry
	if got := st.Prepare(body); got != body {
		t.Fatal("Prepare must return the payload itself before any repair")
	}
	retry, p := st.Observe(body, 400, []byte(ctxErrorBody))
	if retry == nil || p.Action != ActionReducedOutput || !st.Attempted {
		t.Fatalf("first observe: %+v attempted=%v", p, st.Attempted)
	}
	h := st.Headers()
	if h[HeaderRecovery] != "reduced_output" || h[HeaderHint] != HintReduced || h[HeaderOutputTokens] != "2000" {
		t.Fatalf("headers %v", h)
	}
	// attempt 2 (same key) fails with a quota error: not a context error, rotate
	if r, p := st.Observe(retry, 429, []byte(`{"error":{"message":"rate limited"}}`)); r != nil || p.Evidence != nil {
		t.Fatalf("429 must not recover: %+v", p)
	}
	// attempt 3 on key B starts from the client's original payload but keeps the reduced ceiling
	rotated := st.Prepare(body)
	if v, _ := rotated.Get("max_tokens"); string(v) != "2000" {
		t.Fatalf("ceiling lost across rotation: %s", v)
	}
	if !bytes.Equal(body.Bytes(), original) {
		t.Fatal("client body mutated")
	}
	// the repair is global to the request: another context error is retry_exhausted, no second retry
	r, p2 := st.Observe(rotated, 400, []byte(ctxErrorBody))
	if r != nil || p2.Action != ActionRetryExhausted {
		t.Fatalf("second repair: %+v", p2)
	}
	if st.Headers()[HeaderRecovery] != ActionRetryExhausted || st.Headers()[HeaderHint] != HintCompact {
		t.Fatalf("headers after exhaustion %v", st.Headers())
	}
	// Headers returns a copy
	h2 := st.Headers()
	h2["X"] = "y"
	if _, ok := st.Headers()["X"]; ok {
		t.Fatal("Headers leaked internal map")
	}
}

func TestC_RESPONSES_031_StateNeverCoercesInvalidOutput(t *testing.T) {
	for _, bad := range []string{`"4000"`, `true`, `null`, `4000.0`, `[4000]`} {
		st := NewState(true)
		st.Attempted, st.outputField, st.outputTokens, st.hasCeiling = true, "max_tokens", 2000, true
		body := mustObj(t, `{"model":"m","max_tokens":`+bad+`}`)
		if got := st.Prepare(body); got != body {
			t.Errorf("%s: Prepare changed an invalid value", bad)
		}
		if r, p := st.Observe(body, 400, []byte(`{"error":{"message":"invalid output value"}}`)); r != nil || p.Evidence != nil {
			t.Errorf("%s: unexpected recovery %+v", bad, p)
		}
	}
	// a ceiling is never raised: a value already at or below it is untouched
	st := NewState(true)
	st.Attempted, st.outputField, st.outputTokens, st.hasCeiling = true, "max_tokens", 2000, true
	low := mustObj(t, `{"max_tokens":1000}`)
	if st.Prepare(low) != low {
		t.Error("lower value rewritten")
	}
	eq := mustObj(t, `{"max_tokens":2000}`)
	if st.Prepare(eq) != eq {
		t.Error("equal value rewritten")
	}
	noField := mustObj(t, `{"model":"m"}`)
	if st.Prepare(noField) != noField {
		t.Error("absent field added")
	}
}

func TestC_RESPONSES_031_DisabledStateIsInert(t *testing.T) {
	st := NewState(false)
	body := mustObj(t, bodyJSON)
	if r, p := st.Observe(body, 400, []byte(ctxErrorBody)); r != nil || p.Evidence != nil || len(st.Headers()) != 0 || st.Attempted {
		t.Fatalf("disabled state acted: %+v", p)
	}
	if st.Prepare(body) != body {
		t.Fatal("disabled Prepare changed the payload")
	}
}

func TestC_RESPONSES_031_RetryFailureKeepsOriginalError(t *testing.T) {
	// retry that fails with the same error is returned to the client (retry_exhausted), bounded at two upstream calls
	st := NewState(true)
	body := mustObj(t, bodyJSON)
	calls := 0
	payload := body
	for i := 0; i < 5; i++ {
		calls++
		retry, _ := st.Observe(payload, 400, []byte(ctxErrorBody))
		if retry == nil {
			break
		}
		payload = retry
	}
	if calls != 2 {
		t.Fatalf("upstream calls = %d, want 2", calls)
	}
	if st.Headers()[HeaderRecovery] != "retry_exhausted" {
		t.Fatalf("headers %v", st.Headers())
	}
}
