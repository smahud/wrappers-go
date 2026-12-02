// Parity: common/model/identity.py,registry.py | MODEL-018, MODEL-019, MODEL-020, MODEL-023, MODEL-024
package model

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestC_MODEL_018_concrete_identity_exact_never_rejected(t *testing.T) {
	l := mustLocal(t, "nvidia", Options{})
	n := mustLocal(t, "nous", Options{})
	cases := []struct {
		l                     *Local
		in, canonical, pmodel string
	}{
		{l, "provider/model-a", "nvidia/provider/model-a", "provider/model-a"},
		{l, "nvidia/provider/model-a", "nvidia/provider/model-a", "provider/model-a"},
		{l, "provider/model[128k]", "nvidia/provider/model[128k]", "provider/model[128k]"},
		{l, "Provider/Model-A", "nvidia/Provider/Model-A", "Provider/Model-A"},
		{l, "NVIDIA/x", "nvidia/NVIDIA/x", "NVIDIA/x"}, // prefix match is case-sensitive
		{l, "nvidia/nvidia/x", "nvidia/nvidia/x", "nvidia/x"},
		{l, "nvidia/", "nvidia/", ""},
		{l, "provider%2Fmodel-a", "nvidia/provider/model-a", "provider/model-a"},
		{l, "provider%2fmodel-a", "nvidia/provider/model-a", "provider/model-a"},
		{l, "  spaced  ", "nvidia/spaced", "spaced"},
		{l, "plain", "nvidia/plain", "plain"},
		{n, "unknown/provider-model", "nous/unknown/provider-model", "unknown/provider-model"},
	}
	for _, c := range cases {
		ref, err := c.l.Resolve(c.in, nil)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if ref.CanonicalID != c.canonical || ref.ProviderModelID != c.pmodel || ref.IsAlias || ref.ResolutionRevision != "local" {
			t.Errorf("%q -> %+v, want canonical %q provider_model_id %q is_alias=false revision local", c.in, ref, c.canonical, c.pmodel)
		}
	}
	// Catalog membership is never checked: the call plan of an uncatalogued model is produced.
	if _, err := n.CallPlan("unknown/provider-model", "openai_chat", nil); err != nil {
		t.Fatal(err)
	}
	for _, empty := range []string{"", "   ", "%20", " "} {
		if _, err := l.Resolve(empty, nil); err == nil || err.Error() != "model name is empty" || !IsValueError(err) {
			t.Errorf("empty %q: err = %v", empty, err)
		}
	}
	// Name case is preserved in the requested name as well.
	ref, _ := l.Resolve("  MiXeD/Case%2DID ", nil)
	if ref.RequestedName != "MiXeD/Case-ID" {
		t.Errorf("requested name = %q", ref.RequestedName)
	}
}

func TestC_MODEL_019_alias_scope_precedence_case_insensitive(t *testing.T) {
	r := NewAliasResolver()
	bind := func(scopeType, scopeID, alias, target, rev string) {
		t.Helper()
		if err := r.Bind(AliasBinding{ScopeType: scopeType, ScopeID: scopeID, Alias: alias, CanonicalTarget: target, Revision: rev, Source: "manifest"}); err != nil {
			t.Fatal(err)
		}
	}
	bind("client", "claude-a", "sonnet", "nvidia/provider/model-a", "r1")
	a, _ := r.Resolve("sonnet", "nvidia", []Scope{{"client", "claude-a"}}, "")
	b, _ := r.Resolve("sonnet", "nvidia", []Scope{{"client", "claude-b"}}, "")
	if !a.IsAlias || a.ProviderModelID != "provider/model-a" || a.ResolutionRevision != "r1" {
		t.Errorf("scoped hit: %+v", a)
	}
	if b.IsAlias || b.ProviderModelID != "sonnet" || b.CanonicalID != "nvidia/sonnet" {
		t.Errorf("client-scoped alias must be invisible without its scope: %+v", b)
	}
	// Case-insensitive alias key: 'Sonnet' hits alias 'sonnet'; the requested name keeps the caller's case.
	c, _ := r.Resolve("  SoNNet ", "nvidia", []Scope{{"client", "claude-a"}}, "")
	if !c.IsAlias || c.RequestedName != "SoNNet" || c.CanonicalID != "nvidia/provider/model-a" {
		t.Errorf("case-insensitive: %+v", c)
	}
	// Alias lookups happen after URL-decoding as well.
	bind("global", "*", "a/b", "nvidia/g/ab", "")
	if d, _ := r.Resolve("A%2FB", "nvidia", nil, "rev"); !d.IsAlias || d.CanonicalID != "nvidia/g/ab" || d.ResolutionRevision != "rev" {
		t.Errorf("decoded alias: %+v", d)
	}

	// Precedence: chain order (deduplicated) -> global; scopes without a binding are skipped, not terminal (CM-1).
	bind("global", "*", "opus", "nvidia/global-model", "g")
	bind("client", "c2", "opus", "nvidia/client2-model", "")
	bind("team", "t1", "opus", "nvidia/team-model", "t")
	got, _ := r.Resolve("opus", "nvidia", []Scope{{"client", "c1"}, {"team", "t1"}, {"client", "c2"}}, "x")
	if got.CanonicalID != "nvidia/team-model" || got.ResolutionRevision != "t" {
		t.Errorf("first scope holding a binding wins: %+v", got)
	}
	got, _ = r.Resolve("opus", "nvidia", []Scope{{"client", "c1"}, {"client", "c2"}, {"client", "c2"}}, "x")
	if got.CanonicalID != "nvidia/client2-model" || got.ResolutionRevision != "x" { // empty binding revision echoes the caller's
		t.Errorf("skip scopes without a binding: %+v", got)
	}
	got, _ = r.Resolve("opus", "nvidia", []Scope{{"client", "c1"}}, "")
	if got.CanonicalID != "nvidia/global-model" {
		t.Errorf("global is searched last: %+v", got)
	}
	// Last write wins inside one key; the alias key is case-insensitive.
	bind("client", "c2", "OPUS", "nvidia/client2-newer", "n")
	got, _ = r.Resolve("opus", "nvidia", []Scope{{"client", "c2"}}, "")
	if got.CanonicalID != "nvidia/client2-newer" || got.ResolutionRevision != "n" {
		t.Errorf("last write wins: %+v", got)
	}
	// An alias target is not looked up in any catalog; an empty alias or target is rejected.
	if err := r.Bind(AliasBinding{ScopeType: "client", ScopeID: "c", Alias: " %20 ", CanonicalTarget: "nvidia/x"}); err == nil || err.Error() != "alias and canonical target are required" {
		t.Errorf("empty alias: %v", err)
	}
	if err := r.Bind(AliasBinding{ScopeType: "client", ScopeID: "c", Alias: "x"}); err == nil {
		t.Error("empty target accepted")
	}

	// LocalModelRegistry.resolve appends ("wrapper", provider) before global and always passes revision "local".
	l := mustLocal(t, "nvidia", Options{})
	if err := l.BindAlias(AliasBinding{ScopeType: "wrapper", ScopeID: "nvidia", Alias: "haiku", CanonicalTarget: "nvidia/w/haiku"}); err != nil {
		t.Fatal(err)
	}
	if err := l.BindAlias(AliasBinding{ScopeType: "global", ScopeID: "*", Alias: "haiku", CanonicalTarget: "nvidia/g/haiku"}); err != nil {
		t.Fatal(err)
	}
	ref, _ := l.Resolve("Haiku", nil)
	if ref.CanonicalID != "nvidia/w/haiku" || ref.ResolutionRevision != "local" || !ref.IsAlias {
		t.Errorf("wrapper scope is injected: %+v", ref)
	}
	ref, _ = l.Resolve("haiku", []Scope{{"wrapper", "nvidia"}, {"client", "x"}})
	if ref.CanonicalID != "nvidia/w/haiku" {
		t.Errorf("explicit wrapper scope keeps its chain position: %+v", ref)
	}
	if err := l.BindAlias(AliasBinding{ScopeType: "client", ScopeID: "c1", Alias: "sonnet", CanonicalTarget: "nvidia/provider/model-a", Revision: "r2"}); err != nil {
		t.Fatal(err)
	}
	if ref, _ = l.Resolve("sonnet", []Scope{{"client", "c1"}}); ref.ResolutionRevision != "r2" || ref.ProviderModelID != "provider/model-a" {
		t.Errorf("revision echo: %+v", ref)
	}
	// The client-scoped alias is invisible without that scope: concrete 'sonnet'.
	if ref, _ = l.Resolve("sonnet", nil); ref.IsAlias || ref.ProviderModelID != "sonnet" {
		t.Errorf("concrete: %+v", ref)
	}
}

func TestC_MODEL_020_alias_target_errors_at_resolve_time(t *testing.T) {
	p := &rawAliasPersister{fakePersister: *newFakePersister(), rows: []AliasBinding{
		{ScopeType: "wrapper", ScopeID: "nvidia", Alias: "noslash", CanonicalTarget: "justmodel", Source: "manifest"},
		{ScopeType: "wrapper", ScopeID: "nvidia", Alias: "other", CanonicalTarget: "nous/model", Source: "manifest"},
		{ScopeType: "wrapper", ScopeID: "nvidia", Alias: "fine", CanonicalTarget: "nvidia/ok", Source: "manifest"},
	}}
	l := mustLocal(t, "nvidia", Options{Persister: p})
	_, err := l.Resolve("noslash", nil)
	if err == nil || err.Error() != "alias target is not canonical: justmodel" || !IsValueError(err) {
		t.Errorf("no slash: %v", err)
	}
	_, err = l.Resolve("other", nil)
	if err == nil || err.Error() != "alias target provider 'nous' does not match wrapper provider 'nvidia'" {
		t.Errorf("provider mismatch: %v", err)
	}
	if _, err = l.CallPlan("other", "openai_chat", nil); err == nil || !IsValueError(err) {
		t.Errorf("call plan must surface the same ValueError: %v", err)
	}
	if ref, err := l.Resolve("fine", nil); err != nil || ref.CanonicalID != "nvidia/ok" {
		t.Errorf("good row: %+v %v", ref, err)
	}
	// Ingestion validates: BindAlias refuses a foreign target up front.
	if err := l.BindAlias(AliasBinding{ScopeType: "client", ScopeID: "c", Alias: "x", CanonicalTarget: "nous/m"}); err == nil ||
		err.Error() != "alias target must belong to the registry provider" {
		t.Errorf("bind foreign: %v", err)
	}
}

func TestC_MODEL_023_unknown_model_call_plan_synthesized_not_stored(t *testing.T) {
	for _, prov := range []string{"nvidia", "nous", "openrouter"} {
		l := mustLocal(t, prov, Options{})
		plan, err := l.CallPlan("never/ingested-model", "openai_chat", nil)
		if err != nil {
			t.Fatalf("%s: %v", prov, err)
		}
		if plan.Model.ProviderModelID != "never/ingested-model" || plan.Path != "/v1/chat/completions" ||
			plan.ModelSubstitutionAllowed() || !plan.KeyRotationAllowed || plan.TimeoutClass != "default" ||
			plan.ParameterRules.Len() != 0 || plan.BaseURL == "" {
			t.Errorf("%s: %+v", prov, plan)
		}
		for _, surface := range []string{"openai_responses", "anthropic_messages"} {
			if _, err := l.CallPlan("never/ingested-model", surface, nil); err != nil {
				t.Errorf("%s/%s: %v", prov, surface, err)
			}
		}
		// The transient profile is NOT stored: the registry listing does not show it.
		if len(l.Profiles()) != 0 {
			t.Errorf("%s: transient profile was stored: %v", prov, l.Profiles())
		}
		if _, ok := l.Profile("nvidia/never/ingested-model"); ok {
			t.Error("stored")
		}
		// A surface the manifest does not support is the only failure.
		_, err = l.CallPlan("never/ingested-model", "bogus", nil)
		if err == nil || err.Error() != "model "+prov+"/never/ingested-model does not support client surface bogus" {
			t.Errorf("%s: unsupported surface: %v", prov, err)
		}
		if _, ok := err.(*CallPlanError); !ok {
			t.Errorf("want *CallPlanError, got %T", err)
		}
	}
}

func TestC_MODEL_024_manifest_protocol_adapter_derivation(t *testing.T) {
	type want struct{ upstream, path, adapter string }
	table := map[string]map[string]want{
		"nvidia": {
			"openai_chat":        {"openai_chat", "/v1/chat/completions", "nvidia.chat.v1"},
			"openai_responses":   {"openai_responses", "/v1/responses", "nvidia.responses.native.v1"},
			"anthropic_messages": {"openai_chat", "/v1/chat/completions", "anthropic-to-nvidia-chat.v2"},
		},
		"nous": {
			"openai_chat":        {"openai_chat", "/v1/chat/completions", "nous.chat.v1"},
			"openai_responses":   {"openai_responses", "/v1/responses", "nous.responses.native.v1"},
			"anthropic_messages": {"openai_chat", "/v1/chat/completions", "anthropic-to-nous-chat.v1"},
		},
		"openrouter": {
			"openai_chat":        {"openai_chat", "/v1/chat/completions", "openrouter.chat.v1"},
			"openai_responses":   {"openai_responses", "/v1/responses", "openrouter.responses.native.v1"},
			"anthropic_messages": {"openai_chat", "/v1/chat/completions", "anthropic-to-openrouter-chat.v1"},
		},
	}
	endpoints := map[string]string{"nvidia": "https://integrate.api.nvidia.com", "nous": "https://inference-api.nousresearch.com", "openrouter": "https://openrouter.ai/api"}
	for prov, surfaces := range table {
		l := mustLocal(t, prov, Options{})
		for surface, w := range surfaces {
			plan, err := l.CallPlan("provider/model-a", surface, nil)
			if err != nil {
				t.Fatal(err)
			}
			if plan.UpstreamSurface != w.upstream || plan.Path != w.path || plan.AdapterName != w.adapter ||
				plan.AdapterVersion != "1" || plan.ModelField != "model" || plan.BaseURL != endpoints[prov] || plan.ClientSurface != surface {
				t.Errorf("%s/%s: %+v", prov, surface, plan)
			}
		}
		if l.Manifest().Fallback {
			t.Errorf("%s used the fallback manifest", prov)
		}
	}
	// Protocol order follows the manifest key order (nous lists anthropic_messages before openai_responses).
	var order []string
	for _, p := range mustLocal(t, "nous", Options{}).DefaultProtocols() {
		order = append(order, p.ClientSurface)
	}
	if strings.Join(order, ",") != "openai_chat,anthropic_messages,openai_responses" {
		t.Errorf("nous protocol order = %v", order)
	}

	// Frozen/removed providers' manifests are not embedded; unknown providers fall back (and log).
	logged := ""
	for _, name := range []string{"test-provider", "coarena", "blackbox", "opencode"} {
		l := mustLocal(t, name, Options{Logf: func(f string, a ...interface{}) { logged = f }})
		if !l.Manifest().Fallback || logged == "" {
			t.Errorf("%s: fallback=%v logged=%q", name, l.Manifest().Fallback, logged)
		}
		got := map[string]string{}
		for _, p := range l.DefaultProtocols() {
			got[p.ClientSurface] = p.AdapterName + "|" + p.UpstreamSurface + "|" + p.Path + "|" + p.BaseURL
		}
		wantFB := map[string]string{
			"openai_chat":        "chat_passthrough|openai_chat|/v1/chat/completions|",
			"openai_responses":   "chat_translate|openai_chat|/v1/chat/completions|",
			"anthropic_messages": "chat_translate|openai_chat|/v1/chat/completions|",
		}
		for k, v := range wantFB {
			if got[k] != v {
				t.Errorf("%s fallback %s = %q want %q", name, k, got[k], v)
			}
		}
		logged = ""
	}

	// Corrupt / empty / non-object manifests, unknown surfaces skipped, endpoint kept when adapters are empty.
	mk := func(doc string) *Local {
		return mustLocal(t, "xprov", Options{Manifests: fstest.MapFS{"manifests/providers/xprov.json": {Data: []byte(doc)}}})
	}
	for _, doc := range []string{`{not json`, `[]`, `{}`, `{"adapters": {}}`, `{"adapters": null}`, `""`} {
		if !mk(doc).Manifest().Fallback {
			t.Errorf("manifest %s must fall back", doc)
		}
	}
	l := mk(`{"default_endpoint": "https://e.test", "adapters": {"weird": "x", "openai_responses": "my.chat.adapter", "anthropic_messages": "native.v9"}}`)
	var got []string
	for _, p := range l.DefaultProtocols() {
		got = append(got, p.ClientSurface+">"+p.UpstreamSurface+">"+p.Path+">"+p.BaseURL)
	}
	if strings.Join(got, ";") != "openai_responses>openai_chat>/v1/chat/completions>https://e.test;anthropic_messages>anthropic_messages>/v1/messages>https://e.test" {
		t.Errorf("derivation: %v", got)
	}
	if l.Manifest().Fallback {
		t.Error("a manifest with adapters is not a fallback")
	}
	empty := mk(`{"default_endpoint": "https://e2.test", "adapters": {}}`)
	if empty.DefaultProtocols()[0].BaseURL != "https://e2.test" {
		t.Error("endpoint of an adapter-less manifest is kept")
	}
}

func TestC_MODEL_024_embedded_manifest_set_is_exactly_the_three_active_providers(t *testing.T) {
	var names []string
	walk := func(dir string) {
		fsys := EmbeddedManifests()
		ents, err := readDirNames(fsys, dir)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, ents...)
	}
	walk("manifests/providers")
	if strings.Join(names, ",") != "nous.json,nvidia.json,openrouter.json" {
		t.Errorf("embedded manifests = %v", names)
	}
}
