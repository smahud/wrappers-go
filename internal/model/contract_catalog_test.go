// Parity: common/model/registry.py:31-81,187-266; common/model/validation.py:1-76 | MODEL-025, MODEL-026, MODEL-028, MODEL-029, MODEL-030, MODEL-031
package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

func manualProfile() ModelProfile {
	p := NewModelProfile("nvidia/provider/model-a", "nvidia", "provider/model-a")
	p.ProfileRevision = "manual-r7"
	p.Capabilities = CapabilityProfile{Tools: BoolPtr(true), Reasoning: BoolPtr(true)}
	p.Limits = LimitProfile{MaxOutputTokens: I64(16384)}
	p.Protocols = []ProtocolProfile{NewProtocol("openai_chat", "openai_chat", "/v1/chat/completions", "custom.v3")}
	p.RequestRules = mustObj(`{"remove_parameters": ["reasoning_effort"]}`)
	p.Provenance = mustObj(`{"source": "manual_manifest"}`)
	return p
}

func TestC_MODEL_025_catalog_refresh_never_changes_protocols_or_profile(t *testing.T) {
	ps := newFakePersister()
	l := mustLocal(t, "nvidia", Options{Persister: ps})
	if err := l.RegisterProfile(manualProfile(), true); err != nil {
		t.Fatal(err)
	}
	ids, err := l.RegisterCatalog(entries(t, `{"id": "provider/model-a", "metadata": "new-catalog"}`), "catalog-r8")
	if err != nil || len(ids) != 1 || ids[0] != "nvidia/provider/model-a" {
		t.Fatalf("%v %v", ids, err)
	}
	check := func(l *Local) {
		t.Helper()
		r, ok := l.Profile("nvidia/provider/model-a")
		if !ok {
			t.Fatal("profile missing")
		}
		if r.ProfileRevision != "manual-r7" || r.CatalogRevision != "catalog-r8" || r.Protocols[0].AdapterName != "custom.v3" ||
			len(r.Protocols) != 1 || r.Limits.MaxOutputTokens == nil || *r.Limits.MaxOutputTokens != 16384 ||
			r.Capabilities.Reasoning == nil || !*r.Capabilities.Reasoning || r.Capabilities.Tools == nil || !*r.Capabilities.Tools {
			t.Errorf("manual profile damaged: %+v", r)
		}
		if raw, _ := r.RequestRules.Get("remove_parameters"); string(raw) != `["reasoning_effort"]` {
			t.Errorf("request_rules = %s", r.RequestRules.Bytes())
		}
		if src, _ := r.Provenance.Str("source"); src != "manual_manifest" {
			t.Errorf("provenance.source = %q", src)
		}
		if _, ok := r.Provenance.Get("catalog"); !ok {
			t.Error("provenance.catalog missing")
		}
	}
	check(l)
	// Persisted profiles loaded from the store keep their protocols across refreshes as well.
	l2 := mustLocal(t, "nvidia", Options{Persister: ps})
	check(l2)
	if _, err := l2.RegisterCatalog(entries(t, `{"id": "provider/model-a", "context_length": 4096}`), "catalog-r9"); err != nil {
		t.Fatal(err)
	}
	r, _ := l2.Profile("nvidia/provider/model-a")
	if r.ProfileRevision != "manual-r7" || r.CatalogRevision != "catalog-r9" || r.Protocols[0].AdapterName != "custom.v3" {
		t.Errorf("after second refresh: %+v", r)
	}
	// A brand-new catalog id, in contrast, gets the manifest protocols at creation.
	if _, err := l2.RegisterCatalog(entries(t, `"fresh/model"`), "r1"); err != nil {
		t.Fatal(err)
	}
	if f, _ := l2.Profile("nvidia/fresh/model"); len(f.Protocols) != 3 || f.Protocols[0].AdapterName != "nvidia.chat.v1" {
		t.Errorf("new profile protocols: %+v", f.Protocols)
	}
}

func TestC_MODEL_026_never_substitute_invariants_are_constants(t *testing.T) {
	if ModelSubstitution || ProviderSubstitution || !KeyRotation || !Transparent {
		t.Fatal("global flags changed")
	}
	pol := DefaultPolicy()
	if got := encObj(t, pol); got != `{"transparent": true, "model_substitution": false, "provider_substitution": false, "key_rotation": true}` {
		t.Errorf("default policy = %s", got)
	}
	ref := ModelRef{RequestedName: "a", CanonicalID: "nvidia/a", Provider: "nvidia", ProviderModelID: "a"}
	if ref.ModelChanged() {
		t.Error("model_changed must be false")
	}
	if got := encObj(t, ref.Obj()); !strings.Contains(got, `"alias_resolved": false, "model_changed": false}`) {
		t.Errorf("ref payload %s", got)
	}
	l := mustLocal(t, "nvidia", Options{})
	plan, _ := l.CallPlan("x/y", "openai_chat", nil)
	if plan.ModelSubstitutionAllowed() || !strings.Contains(encObj(t, plan.Obj()), `"model_substitution_allowed": false`) {
		t.Error("plan allows substitution")
	}

	// register_profile rejects substitution-enabled policies and foreign providers.
	for _, flag := range []string{"model_substitution", "provider_substitution"} {
		p := NewModelProfile("nvidia/m", "nvidia", "m")
		p.Policy = obj(t, fmt.Sprintf(`{"%s": true}`, flag))
		err := l.RegisterProfile(p, false)
		if err == nil || err.Error() != "transparent registry cannot register substitution-enabled profile" || !IsValueError(err) {
			t.Errorf("%s: %v", flag, err)
		}
	}
	foreign := NewModelProfile("nous/m", "nous", "m")
	if err := l.RegisterProfile(foreign, false); err == nil || err.Error() != "profile provider 'nous' != registry 'nvidia'" {
		t.Errorf("foreign: %v", err)
	}
	if len(l.Profiles()) != 0 {
		t.Error("a rejected profile was stored")
	}
	// A profile that nevertheless carries truthy flags (hand-edited store) cannot yield a call plan.
	for flag, msg := range map[string]string{
		"model_substitution":    "invalid profile: model substitution is forbidden",
		"provider_substitution": "invalid profile: provider substitution is forbidden",
	} {
		p := NewModelProfile("nvidia/m", "nvidia", "m")
		p.Protocols = []ProtocolProfile{NewProtocol("openai_chat", "openai_chat", "/v1/chat/completions", "a")}
		p.Policy = obj(t, fmt.Sprintf(`{"%s": 1}`, flag))
		_, err := BuildCallPlan(p, ModelRef{}, "openai_chat")
		if _, ok := err.(*CallPlanError); !ok || err.Error() != msg {
			t.Errorf("%s: %v", flag, err)
		}
	}
	// Alias targets must belong to the registry's own provider.
	if err := l.BindAlias(AliasBinding{ScopeType: "wrapper", ScopeID: "nvidia", Alias: "x", CanonicalTarget: "openrouter/m"}); err == nil {
		t.Error("cross-provider alias accepted")
	}
}

func TestC_MODEL_028_catalog_entry_validation_limits(t *testing.T) {
	str := func(s string) CatalogEntry { return StringEntry(s) }
	big := func(n int) CatalogEntry {
		return ObjectEntry(obj(t, `{"id": "provider/model", "metadata": "`+strings.Repeat("x", n)+`"}`))
	}
	many := make([]CatalogEntry, MaxCatalogEntries+1)
	for i := range many {
		many[i] = str("m")
	}
	cases := []struct {
		name string
		in   []CatalogEntry
		err  string
	}{
		{"ok-empty", nil, ""},
		{"10000 ok", many[:MaxCatalogEntries], ""},
		{"10001", many, "catalog contains too many models"},
		{"newline in id", []CatalogEntry{ObjectEntry(obj(t, `{"id": "provider/\nmodel"}`))}, "model id contains control characters"},
		{"70000 metadata", []CatalogEntry{big(70000)}, "catalog metadata is too large"},
		{"just under", []CatalogEntry{big(65000)}, ""},
		{"dict without id", []CatalogEntry{ObjectEntry(obj(t, `{"name": "x"}`))}, "model id is required"},
		{"empty id falls to model", []CatalogEntry{ObjectEntry(obj(t, `{"id": "", "model": "m"}`))}, ""},
		{"empty both", []CatalogEntry{ObjectEntry(obj(t, `{"id": "", "model": ""}`))}, "model id is required"},
		{"null id", []CatalogEntry{ObjectEntry(obj(t, `{"id": null}`))}, "model id is required"},
		{"numeric id converted with str()", []CatalogEntry{ObjectEntry(obj(t, `{"id": 123}`))}, ""},
		{"dot segment", []CatalogEntry{str("a/./b")}, "model id contains invalid path segment"},
		{"dotdot segment", []CatalogEntry{ObjectEntry(obj(t, `{"id": "../x"}`))}, "model id contains invalid path segment"},
		{"too long", []CatalogEntry{str(strings.Repeat("x", 513))}, "model id is too long"},
		{"512 ok", []CatalogEntry{str(strings.Repeat("x", 512))}, ""},
		{"blank string", []CatalogEntry{str("   ")}, "model id is required"},
		{"non-dict non-str", entries(t, `5`), "catalog entry must be a model id or object"},
		{"null entry", entries(t, `null`), "catalog entry must be a model id or object"},
		{"list entry", entries(t, `["a"]`), "catalog entry must be a model id or object"},
	}
	for _, c := range cases {
		err := ValidateCatalogEntries(c.in)
		if c.err == "" && err != nil || c.err != "" && (err == nil || err.Error() != c.err || !IsValueError(err)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.err)
		}
	}
	// A batch is rejected as a whole on the first failure: nothing is registered.
	l := mustLocal(t, "nvidia", Options{})
	_, err := l.IngestCatalog(entries(t, `"good/one"`, `{"id": "bad/\nid"}`, `"good/two"`), "r")
	if err == nil || len(l.Profiles()) != 0 {
		t.Fatalf("batch not rejected atomically: %v %v", err, l.Profiles())
	}
	ids, err := l.IngestCatalog(entries(t, `"good/one"`, `"good/two"`), "r")
	if err != nil || len(ids) != 2 || len(l.Profiles()) != 2 {
		t.Fatalf("valid batch: %v %v", ids, err)
	}
}

func TestC_MODEL_029_new_catalog_profile_shape_and_provenance(t *testing.T) {
	l := mustLocal(t, "nvidia", Options{Now: fixedClock(1700000000.5)})
	ids, err := l.RegisterCatalog(entries(t,
		`"provider/model-a"`,
		`"nvidia/already"`,
		`{"id": "vendor/dict-model", "context_length": 8192, "max-output": 512, "unknown_field": {"z": [1, null]}}`,
		`{"model": "via-model"}`,
		`7`,
	), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "nvidia/already,nvidia/provider/model-a,nvidia/vendor/dict-model,nvidia/via-model" {
		t.Errorf("ids must be sorted and unique: %v", ids)
	}
	p, _ := l.Profile("nvidia/provider/model-a")
	want := `{"canonical_id": "nvidia/provider/model-a", "provider": "nvidia", "provider_model_id": "provider/model-a", ` +
		`"lifecycle_state": "active", "profile_revision": "r1", "catalog_revision": "r1", ` +
		`"capabilities": {"input_modalities": [], "output_modalities": [], "streaming": null, "openai_chat": null, "openai_responses": null, "anthropic_messages": null, "embeddings": null, "vision": null, "audio_input": null, "audio_output": null, "image_generation": null, "tools": null, "parallel_tools": null, "structured_output": null, "reasoning": null, "thinking": null}, ` +
		`"limits": {"context_window": null, "max_input_tokens": null, "max_output_tokens": null, "max_tools": null, "max_images": null, "max_request_bytes": null, "max_stream_duration_sec": null}, ` +
		`"protocols": [` +
		`{"client_surface": "openai_chat", "upstream_surface": "openai_chat", "path": "/v1/chat/completions", "adapter_name": "nvidia.chat.v1", "adapter_version": "1", "model_field": "model", "streaming": null, "base_url": "https://integrate.api.nvidia.com"}, ` +
		`{"client_surface": "openai_responses", "upstream_surface": "openai_responses", "path": "/v1/responses", "adapter_name": "nvidia.responses.native.v1", "adapter_version": "1", "model_field": "model", "streaming": null, "base_url": "https://integrate.api.nvidia.com"}, ` +
		`{"client_surface": "anthropic_messages", "upstream_surface": "openai_chat", "path": "/v1/chat/completions", "adapter_name": "anthropic-to-nvidia-chat.v2", "adapter_version": "1", "model_field": "model", "streaming": null, "base_url": "https://integrate.api.nvidia.com"}], ` +
		`"request_rules": {}, "policy": {"transparent": true, "model_substitution": false, "provider_substitution": false, "key_rotation": true}, ` +
		`"provenance": {"source": "provider_catalog", "metadata": {}, "catalog_limits": {}}}`
	b, _ := p.JSON(jsonedit.SSEData)
	if string(b) != want {
		t.Errorf("string-entry profile\n got  %s\n want %s", b, want)
	}
	if a, _ := l.Profile("nvidia/already"); a.ProviderModelID != "already" || a.CanonicalID != "nvidia/already" {
		t.Errorf("prefixed id: %+v", a)
	}
	d, _ := l.Profile("nvidia/vendor/dict-model")
	if *d.Limits.ContextWindow != 8192 || *d.Limits.MaxOutputTokens != 512 || d.Limits.MaxInputTokens != nil {
		t.Errorf("limits %+v", d.Limits)
	}
	meta, _ := d.Provenance.Obj("metadata")
	if got := string(meta.Bytes()); got != `{"id":"vendor/dict-model","context_length":8192,"max-output":512,"unknown_field":{"z": [1, null]}}` {
		t.Errorf("metadata must keep the provider's fields and order: %s", got)
	}
	cl, _ := d.Provenance.Obj("catalog_limits")
	if strings.Join(cl.Keys(), ",") != "context_window,max_output_tokens" {
		t.Errorf("catalog_limits keys %v", cl.Keys())
	}
	cw, _ := cl.Obj("context_window")
	if src, _ := cw.Str("source"); src != "legacy_provider_catalog" {
		t.Errorf("catalog_limits holds the full observed context_metadata: %s", cw.Bytes())
	}
	if st, _ := cw.Bool("stale"); !st {
		t.Error("legacy catalog metadata is stale")
	}
	if p2, ok := l.Profile("nvidia/via-model"); !ok || p2.ProviderModelID != "via-model" {
		t.Errorf("model key: %+v", p2)
	}
	// A duplicate id inside one batch is an existing profile the second time (provenance.catalog is added).
	if _, err := l.RegisterCatalog(entries(t, `"dup/m"`, `"dup/m"`), "r2"); err != nil {
		t.Fatal(err)
	}
	if dp, _ := l.Profile("nvidia/dup/m"); !dp.Provenance.Has("catalog") || dp.ProfileRevision != "r2" {
		t.Errorf("duplicate: %s", dp.Provenance.Bytes())
	}
	// Persisted JSON round trips through ParseProfile.
	rt, err := ParseProfile(b)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := rt.JSON(jsonedit.SSEData)
	if string(b2) != string(b) {
		t.Errorf("round trip changed the document\n %s\n %s", b2, b)
	}
}

func TestC_MODEL_030_catalog_refresh_merge_rules(t *testing.T) {
	ps := newFakePersister()
	now := 1700000000.0
	l := mustLocal(t, "nvidia", Options{Persister: ps, Now: fixedClock(now)})
	const key = "nvidia/nemotron-3-ultra-550b-a55b"
	ann := func(doc string) []CatalogEntry {
		o := AnnotateCatalog(obj(t, doc), "ngc", now, 21600, ScopeProviderCatalog)
		return []CatalogEntry{ObjectEntry(o)}
	}
	cw := func(l *Local) int64 {
		p, _ := l.Profile(key)
		if p.Limits.ContextWindow == nil {
			return -1
		}
		return *p.Limits.ContextWindow
	}
	if _, err := l.RegisterCatalog(ann(`{"id": "`+key+`", "context": 1048576}`), "rev"); err != nil || cw(l) != 1048576 {
		t.Fatalf("initial: %d %v", cw(l), err)
	}
	if _, err := l.RegisterCatalog(ann(`{"id": "`+key+`", "context": 2097152}`), "rev2"); err != nil || cw(l) != 2097152 {
		t.Fatalf("changed catalog limit must refresh: %d", cw(l))
	}
	if _, err := l.RegisterCatalog(entries(t, `{"id": "`+key+`"}`), "rev3"); err != nil || cw(l) != 2097152 {
		t.Fatalf("absence must not erase: %d", cw(l))
	}
	p, _ := l.Profile(key)
	if p.ProfileRevision != "rev" || p.CatalogRevision != "rev3" {
		t.Errorf("profile_revision untouched, catalog_revision updated: %+v", p)
	}
	reloaded := mustLocal(t, "nvidia", Options{Persister: ps, Now: fixedClock(now)})
	if cw(reloaded) != 2097152 {
		t.Fatalf("persisted refresh lost: %d", cw(reloaded))
	}
	// Manual limits survive: non-null without a catalog_limits entry means explicit.
	manual := NewModelProfile("nvidia/vendor/manual", "nvidia", "vendor/manual")
	manual.Limits.ContextWindow = I64(777)
	if err := l.RegisterProfile(manual, true); err != nil {
		t.Fatal(err)
	}
	if _, err := l.RegisterCatalog(entries(t, `{"id": "vendor/manual", "context_length": 999, "max_output_tokens": 55, "max_prompt_tokens": 66}`), "c"); err != nil {
		t.Fatal(err)
	}
	m, _ := l.Profile("nvidia/vendor/manual")
	if *m.Limits.ContextWindow != 777 {
		t.Errorf("manual context_window overwritten: %d", *m.Limits.ContextWindow)
	}
	// ...while null limits are filled and become catalog-owned.
	if m.Limits.MaxOutputTokens == nil || *m.Limits.MaxOutputTokens != 55 || *m.Limits.MaxInputTokens != 66 {
		t.Errorf("null limits must be filled: %+v", m.Limits)
	}
	if _, err := l.RegisterCatalog(entries(t, `{"id": "vendor/manual", "max_output_tokens": 56}`), "c2"); err != nil {
		t.Fatal(err)
	}
	if m, _ = l.Profile("nvidia/vendor/manual"); *m.Limits.MaxOutputTokens != 56 || *m.Limits.ContextWindow != 777 {
		t.Errorf("catalog-owned limit must follow the catalog: %+v", m.Limits)
	}
	// provenance.catalog is replaced with the newest entry.
	catalog, _ := m.Provenance.Obj("catalog")
	meta, _ := catalog.Obj("metadata")
	if string(meta.Bytes()) != `{"id":"vendor/manual","max_output_tokens":56}` {
		t.Errorf("provenance.catalog.metadata = %s", meta.Bytes())
	}
	// Capabilities: fill only unknown values; explicit false/true is never overwritten; false declared never fills.
	cp := NewModelProfile("nvidia/vendor/caps", "nvidia", "vendor/caps")
	cp.Capabilities = CapabilityProfile{Vision: BoolPtr(false), Tools: BoolPtr(true), InputModalities: []string{"text"}}
	if err := l.RegisterProfile(cp, false); err != nil {
		t.Fatal(err)
	}
	if _, err := l.RegisterCatalog(entries(t, `{"id": "vendor/caps", "architecture": {"input_modalities": ["image", "text", "audio"], "output_modalities": ["audio"]}, "streaming": false, "supported_parameters": ["tools"], "capabilities": ["embeddings"]}`), "c"); err != nil {
		t.Fatal(err)
	}
	c, _ := l.Profile("nvidia/vendor/caps")
	if c.Capabilities.Vision == nil || *c.Capabilities.Vision {
		t.Error("explicit false vision was overwritten")
	}
	if strings.Join(c.Capabilities.InputModalities, ",") != "text" {
		t.Errorf("known input modalities must be kept: %v", c.Capabilities.InputModalities)
	}
	if strings.Join(c.Capabilities.OutputModalities, ",") != "audio" || c.Capabilities.AudioOutput == nil || !*c.Capabilities.AudioOutput ||
		c.Capabilities.AudioInput == nil || !*c.Capabilities.AudioInput || c.Capabilities.Embeddings == nil || !*c.Capabilities.Embeddings {
		t.Errorf("unknown values must be filled: %+v", c.Capabilities)
	}
	if c.Capabilities.Streaming != nil {
		t.Error("a declared false never fills an unknown value")
	}
}

func TestC_MODEL_031_capability_extraction_only_declared_facts(t *testing.T) {
	caps := func(doc string) CapabilityProfile { return DeclaredCapabilities(obj(t, doc)) }
	tr := func(b *bool) bool { return b != nil && *b }

	// No metadata at all: everything stays unknown; text-only is never assumed.
	empty := caps(`{"id": "meta/llama-3.1-8b-instruct"}`)
	if len(empty.InputModalities) != 0 || len(empty.OutputModalities) != 0 || empty.Vision != nil || empty.Tools != nil ||
		empty.Streaming != nil || empty.Embeddings != nil {
		t.Errorf("empty: %+v", empty)
	}
	// OpenRouter / Nous shape.
	or := caps(`{"id": "x", "architecture": {"input_modalities": ["text", "image", "bogus", "file"], "output_modalities": ["text"]}, "supported_parameters": ["temperature", "tools"]}`)
	if strings.Join(or.InputModalities, ",") != "image,text" || strings.Join(or.OutputModalities, ",") != "text" ||
		!tr(or.Vision) || or.AudioInput != nil || or.AudioOutput != nil || or.ImageGeneration != nil || !tr(or.Tools) {
		t.Errorf("openrouter: %+v", or)
	}
	// NVIDIA shape: input/output arrays, streaming flag, capabilities list.
	nv := caps(`{"id": "x", "input": ["audio", "text", "video"], "output": ["image", "audio"], "streaming": true, "capabilities": ["embeddings"]}`)
	if strings.Join(nv.InputModalities, ",") != "audio,text,video" || strings.Join(nv.OutputModalities, ",") != "audio,image" ||
		!tr(nv.AudioInput) || !tr(nv.AudioOutput) || !tr(nv.ImageGeneration) || nv.Vision != nil || !tr(nv.Streaming) || !tr(nv.Embeddings) {
		t.Errorf("nvidia: %+v", nv)
	}
	// streaming is taken only when it is a JSON boolean; false is recorded as false.
	if c := caps(`{"streaming": "true"}`); c.Streaming != nil {
		t.Error("string streaming accepted")
	}
	if c := caps(`{"streaming": false}`); c.Streaming == nil || *c.Streaming {
		t.Error("false streaming not recorded")
	}
	// architecture without usable lists falls back to the top-level arrays.
	if c := caps(`{"architecture": {"input_modalities": "text"}, "input": ["image"]}`); !tr(c.Vision) {
		t.Errorf("fallback to entry.input: %+v", c)
	}
	// architecture lists win over top-level arrays, even when they hold no known modality.
	if c := caps(`{"architecture": {"input_modalities": ["file"]}, "input": ["image"]}`); c.Vision != nil || len(c.InputModalities) != 0 {
		t.Errorf("architecture precedence: %+v", c)
	}
	// Non-list supported_parameters / capabilities, other members, and model names infer nothing.
	if c := caps(`{"id": "vendor/vision-embedding-tools", "supported_parameters": "tools", "capabilities": "embeddings", "architecture": "x"}`); c.Tools != nil || c.Embeddings != nil || c.Vision != nil {
		t.Errorf("inference: %+v", c)
	}
	if c := caps(`{"supported_parameters": [1, null, {"tools": 1}]}`); c.Tools != nil {
		t.Errorf("non-string parameter: %+v", c)
	}
	// Python: modality tuple is sorted and de-duplicated; unknown values are dropped.
	if c := caps(`{"input": ["text", "text", "image", "IMAGE"]}`); strings.Join(c.InputModalities, ",") != "image,text" {
		t.Errorf("dedupe: %v", c.InputModalities)
	}
	// Registered profile: absent metadata leaves input_modalities empty (test_local_registry_loads_provider_manifest).
	l := mustLocal(t, "nvidia", Options{})
	if _, err := l.RegisterCatalog(entries(t, `{"id": "provider/model-a"}`), "r1"); err != nil {
		t.Fatal(err)
	}
	if p, _ := l.Profile("nvidia/provider/model-a"); len(p.Capabilities.InputModalities) != 0 {
		t.Errorf("%v", p.Capabilities.InputModalities)
	}
	_ = json.Marshal
}
