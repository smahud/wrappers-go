// Parity: common/model/profile_store.py:12-167; common/model/identity.py:12-24; common/model/validation.py:25-35 | MODEL-018, MODEL-025, MODEL-028, MODEL-029, MODEL-037
package model

import (
	"encoding/json"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

func TestPyStr_matches_python_str_of_decoded_json(t *testing.T) {
	for raw, want := range map[string]string{
		`"plain"`: "plain", `true`: "True", `false`: "False", `null`: "None", `123`: "123", `-0`: "0", `1.5`: "1.5", `1e20`: "1e+20",
		`[1, "a", null]`: "[1, 'a', None]", `{"a": [true], "b": {"c": 1.0}}`: "{'a': [True], 'b': {'c': 1.0}}",
		`["it's"]`: `["it's"]`, `["a\"b'c"]`: `['a"b\'c']`, `["é\n\u0001"]`: `['é\n\x01']`, `NaN`: "nan", `-Infinity`: "-inf",
	} {
		if got := PyStr(json.RawMessage(raw)); got != want {
			t.Errorf("PyStr(%s) = %q, want %q", raw, got, want)
		}
	}
	for raw, want := range map[string]bool{`0`: false, `0.0`: false, `""`: false, `[]`: false, `{}`: false, `null`: false, `false`: false,
		`1`: true, `"0"`: true, `[0]`: true, `{"a":1}`: true, `true`: true, `-1.5`: true} {
		if got := PyTruthy(json.RawMessage(raw)); got != want {
			t.Errorf("PyTruthy(%s) = %v", raw, got)
		}
	}
	if PyStr(nil) != "None" || PyTruthy(nil) {
		t.Error("absent value is None")
	}
	if got := PyReprStr("tab\t\u2028x\U0001F600\u0080"); got != "'tab\\t\\u2028x\U0001F600\\x80'" {
		t.Errorf("%q", got)
	}
}

func TestParseProfile_rejects_what_the_reference_loader_skips(t *testing.T) {
	good := `{"canonical_id": "nvidia/a", "provider": "nvidia", "provider_model_id": "a"}`
	p, err := ParseProfile([]byte(good))
	if err != nil || p.LifecycleState != "active" || p.Policy.Len() != 0 || p.RequestRules.Len() != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	for name, doc := range map[string]string{
		"not json":           `{`,
		"not an object":      `[]`,
		"missing id":         `{"provider": "nvidia", "provider_model_id": "a"}`,
		"missing provider":   `{"canonical_id": "a", "provider_model_id": "a"}`,
		"unknown capability": `{"canonical_id": "a", "provider": "n", "provider_model_id": "a", "capabilities": {"telepathy": true}}`,
		"unknown limit":      `{"canonical_id": "a", "provider": "n", "provider_model_id": "a", "limits": {"max_vibes": 1}}`,
		"protocol missing":   `{"canonical_id": "a", "provider": "n", "provider_model_id": "a", "protocols": [{"client_surface": "x"}]}`,
		"protocol unknown":   `{"canonical_id": "a", "provider": "n", "provider_model_id": "a", "protocols": [{"client_surface": "x", "upstream_surface": "y", "path": "p", "adapter_name": "a", "zzz": 1}]}`,
		"limit type":         `{"canonical_id": "a", "provider": "n", "provider_model_id": "a", "limits": {"context_window": "5"}}`,
		"policy not object":  `{"canonical_id": "a", "provider": "n", "provider_model_id": "a", "policy": [1]}`,
	} {
		if _, err := ParseProfile([]byte(doc)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Empty/missing optional objects become {}; capability values round trip, anthropic_messages keeps its type.
	rt := `{"canonical_id": "a", "provider": "n", "provider_model_id": "a", "capabilities": {"anthropic_messages": "native", "input_modalities": ["text"], "tools": true, "vision": false}, "limits": {"context_window": 5}, "policy": null, "provenance": {}}`
	q, err := ParseProfile([]byte(rt))
	if err != nil {
		t.Fatal(err)
	}
	if q.Capabilities.AnthropicMessages != "native" || q.Capabilities.Vision == nil || *q.Capabilities.Vision || *q.Limits.ContextWindow != 5 {
		t.Errorf("%+v", q)
	}
	b, _ := q.JSON(jsonedit.SSEData)
	q2, err := ParseProfile(b)
	if err != nil {
		t.Fatal(err)
	}
	if b2, _ := q2.JSON(jsonedit.SSEData); string(b2) != string(b) {
		t.Error("round trip")
	}
}

func TestLocal_provider_name_validation_and_accessors(t *testing.T) {
	if _, err := NewLocal("bad name", Options{}); err == nil {
		t.Error("invalid provider accepted")
	}
	l, err := NewLocal("  NVidia ", Options{})
	if err != nil || l.Provider() != "nvidia" {
		t.Fatalf("%v", err)
	}
	if err := l.BindAlias(AliasBinding{ScopeType: "client", ScopeID: "z", Alias: "A", CanonicalTarget: "nvidia/x"}); err != nil {
		t.Fatal(err)
	}
	if err := l.BindAlias(AliasBinding{ScopeType: "client", ScopeID: "a", Alias: "B", CanonicalTarget: "nvidia/y", Source: "s"}); err != nil {
		t.Fatal(err)
	}
	as := l.Aliases()
	if len(as) != 2 || as[0].ScopeID != "a" || as[0].Source != "s" || as[1].Source != DefaultAliasSource || as[0].ScopeKey() != "client:a" {
		t.Errorf("%+v", as)
	}
	if got := encObj(t, as[1].Obj()); got != `{"scope_type": "client", "scope_id": "z", "alias": "A", "canonical_target": "nvidia/x", "revision": "", "source": "manifest", "scope_key": "client:z"}` {
		t.Error(got)
	}
	if err := l.BindExplicitAliases("  other/model ", []string{"x", "y"}, "", "", ""); err != nil {
		t.Fatal(err)
	}
	ref, _ := l.Resolve("Y", nil)
	if ref.CanonicalID != "nvidia/other/model" || ref.ResolutionRevision != "env" {
		t.Errorf("%+v", ref)
	}
	if err := l.BindExplicitAliases("m", []string{"ok", " "}, "wrapper", "nvidia", "r"); err == nil {
		t.Error("empty alias accepted")
	}
	if r, _ := l.Resolve("ok", nil); !r.IsAlias {
		t.Error("aliases bound before the failing one must stay (Python applies them one by one)")
	}
	if IsValueError(nil) || IsValueError(json.Unmarshal([]byte("{"), new(int))) {
		t.Error("IsValueError")
	}
	if !IsValueError(&CallPlanError{Msg: "x"}) || !IsValueError(&ValueError{Msg: "x"}) {
		t.Error("IsValueError")
	}
}
