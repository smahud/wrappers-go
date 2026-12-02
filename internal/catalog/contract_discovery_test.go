// Parity: common/model/routing.py:27-132; common/model/metadata.py:83-96; nous/src/main.py:632-662,810-870,3425-3500; nvidia-python/src/main.py:3249-3274; openrouter/src/main.py:2235-2352; tests/test_model_routing_metadata.py; tests/test_context_metadata.py:272-310 | MODEL-046, MODEL-053, MODEL-056, MODEL-049
package catalog

import (
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

func str(t *testing.T, o *jsonedit.Obj, k string) string {
	t.Helper()
	s, ok := o.Str(k)
	if !ok {
		t.Fatalf("%s missing or not a string in %s", k, o.Bytes())
	}
	return s
}

func raw(o *jsonedit.Obj, k string) string {
	v, ok := o.Get(k)
	if !ok {
		return "<absent>"
	}
	return string(v)
}

func TestC_MODEL_056_join_upstream_url(t *testing.T) {
	for _, tc := range []struct{ base, path, want string }{
		{"https://openrouter.ai/api/v1", "/v1/chat/completions", "https://openrouter.ai/api/v1/chat/completions"},
		{"https://openrouter.ai/api/v1/", "/v1/chat/completions", "https://openrouter.ai/api/v1/chat/completions"},
		{"https://inference-api.nousresearch.com", "/v1/chat/completions", "https://inference-api.nousresearch.com/v1/chat/completions"},
		{"  https://inference-api.nousresearch.com//  ", "v1/chat/completions", "https://inference-api.nousresearch.com/v1/chat/completions"},
		{"", "/v1/chat/completions", "/v1/chat/completions"},
		{"", "v1/models", "/v1/models"},
		{"https://h.test/api", "/v1/chat/completions", "https://h.test/api/v1/chat/completions"},
		{"https://h.test/v1", "/v2/x", "https://h.test/v1/v2/x"},
		{"https://h.test/v1?x=1", "/v1/chat/completions", "https://h.test/v1?x=1/chat/completions"},
	} {
		if got := JoinUpstreamURL(tc.base, tc.path); got != tc.want {
			t.Errorf("JoinUpstreamURL(%q, %q) = %q, want %q", tc.base, tc.path, got, tc.want)
		}
	}
}

func TestC_MODEL_056_endpoint_descriptor_keys_values_and_overrides(t *testing.T) {
	d := EndpointDescriptor("openrouter", "https://openrouter.ai/api/v1/", Route{})
	want := `{"path":"/v1/chat/completions","client_path":"/v1/chat/completions","upstream_path":"/api/v1/chat/completions",` +
		`"url":"https://openrouter.ai/api/v1/chat/completions","base_url":"https://openrouter.ai/api/v1","host":"openrouter",` +
		`"kind":"chat","protocol":"openai","client_surface":"openai_chat","model_field":"model","streaming":true,` +
		`"route_source":"wrapper_contract","route_confidence":"exact"}`
	if string(d.Bytes()) != want {
		t.Fatalf("descriptor:\n%s\nwant\n%s", d.Bytes(), want)
	}
	// defaults are overridable
	d2 := EndpointDescriptor("nous", "https://inference-api.nousresearch.com", Route{ClientPath: "/v1/embeddings", Kind: "embedding", ClientSurface: "openai_embeddings", ModelField: "input_model"})
	if str(t, d2, "client_path") != "/v1/embeddings" || str(t, d2, "kind") != "embedding" || str(t, d2, "client_surface") != "openai_embeddings" ||
		str(t, d2, "model_field") != "input_model" || str(t, d2, "url") != "https://inference-api.nousresearch.com/v1/embeddings" {
		t.Fatalf("override descriptor: %s", d2.Bytes())
	}
	// an empty base yields the bare path and a "/" fallback never appears for a real path
	d3 := EndpointDescriptor("nous", "", Route{})
	if str(t, d3, "url") != "/v1/chat/completions" || str(t, d3, "upstream_path") != "/v1/chat/completions" || str(t, d3, "base_url") != "" {
		t.Fatalf("empty base descriptor: %s", d3.Bytes())
	}
}

func TestC_MODEL_056_enrich_attaches_exact_route_preserves_provider_facts_and_never_mutates(t *testing.T) {
	src := mustObj(t, `{"id":"demo/model","architecture":{"modality":"text->text"}}`)
	before := string(src.Bytes())
	got := EnrichOpenAICatalogEntry(src, "openrouter", "https://openrouter.ai/api/v1", Route{})
	if string(src.Bytes()) != before {
		t.Fatalf("input mutated: %s", src.Bytes())
	}
	if str(t, got, "id") != "demo/model" || raw(got, "architecture") != `{"modality":"text->text"}` {
		t.Fatalf("provider facts lost: %s", got.Bytes())
	}
	eps, _ := got.Arr("endpoints")
	weps, _ := got.Arr("wrapper_endpoints")
	if len(eps) != 1 || len(weps) != 1 || string(eps[0]) != string(weps[0]) {
		t.Fatalf("endpoints=%s wrapper_endpoints=%s", raw(got, "endpoints"), raw(got, "wrapper_endpoints"))
	}
	ep, _ := jsonedit.Parse(eps[0])
	if str(t, ep, "url") != "https://openrouter.ai/api/v1/chat/completions" || str(t, ep, "route_confidence") != "exact" {
		t.Fatalf("endpoint = %s", eps[0])
	}
	if got.Has("provider_endpoints") {
		t.Fatal("provider_endpoints must only exist when the entry had native endpoints")
	}
	rm, ok := got.Obj("routing_metadata")
	if !ok {
		t.Fatalf("no routing_metadata: %s", got.Bytes())
	}
	wantRM := `{"source":"wrapper_contract","provider":"openrouter","client_surface":"openai_chat","primary_endpoint":"https://openrouter.ai/api/v1/chat/completions",` +
		`"client_path":"/v1/chat/completions","upstream_path":"/api/v1/chat/completions","model_field":"model","model_identity_preserved":true,"route_confidence":"exact"}`
	if string(rm.Bytes()) != wantRM {
		t.Fatalf("routing_metadata:\n%s\nwant\n%s", rm.Bytes(), wantRM)
	}
}

func TestC_MODEL_056_native_endpoints_are_kept_under_provider_endpoints(t *testing.T) {
	src := mustObj(t, `{"id":"m","endpoints":[{"native":true}]}`)
	got := EnrichOpenAICatalogEntry(src, "nous", "https://inference-api.nousresearch.com", Route{})
	if raw(got, "provider_endpoints") != `[{"native":true}]` {
		t.Fatalf("provider_endpoints = %s", raw(got, "provider_endpoints"))
	}
	if raw(got, "endpoints") != `[{"native":true}]` {
		t.Fatalf("native endpoints must stay untouched: %s", raw(got, "endpoints"))
	}
	weps, _ := got.Arr("wrapper_endpoints")
	if len(weps) != 1 {
		t.Fatalf("wrapper_endpoints = %s", raw(got, "wrapper_endpoints"))
	}
	// setdefault: an existing provider_endpoints is not overwritten
	src2 := mustObj(t, `{"id":"m","endpoints":[{"n":2}],"provider_endpoints":["keep"]}`)
	got2 := EnrichOpenAICatalogEntry(src2, "nous", "https://x.test", Route{})
	if raw(got2, "provider_endpoints") != `["keep"]` {
		t.Fatalf("provider_endpoints overwritten: %s", raw(got2, "provider_endpoints"))
	}
	// an empty or non-list endpoints value is replaced by the wrapper descriptor
	for _, doc := range []string{`{"id":"m","endpoints":[]}`, `{"id":"m","endpoints":"x"}`, `{"id":"m","endpoints":null}`} {
		g := EnrichOpenAICatalogEntry(mustObj(t, doc), "nous", "https://x.test", Route{})
		eps, ok := g.Arr("endpoints")
		if !ok || len(eps) != 1 || g.Has("provider_endpoints") {
			t.Fatalf("%s -> %s", doc, g.Bytes())
		}
	}
	// a nil entry behaves like {}
	g := EnrichOpenAICatalogEntry(nil, "nous", "https://x.test", Route{})
	if !g.Has("routing_metadata") || !g.Has("endpoints") {
		t.Fatalf("nil entry: %s", g.Bytes())
	}
}

func nowSec() float64 { return 1_700_000_000 }

func TestC_MODEL_053_limit_aliases_only_when_context_window_known(t *testing.T) {
	known := model.AnnotateCatalog(mustObj(t, `{"id":"vendor/real","context_length":1048576,"max-output":8192,"future_catalog":{"x":1}}`), "nous", nowSec(), 21600, model.ScopeProviderCatalog)
	d := model.DiscoveryLimits(known, nowSec())
	for _, k := range []string{"context_window", "context_length", "max_context_window"} {
		if raw(d, k) != "1048576" {
			t.Errorf("%s = %s", k, raw(d, k))
		}
	}
	if raw(d, "max_output_tokens") != "8192" {
		t.Errorf("max_output_tokens = %s", raw(d, "max_output_tokens"))
	}
	if raw(d, "max_input_tokens") != "<absent>" {
		t.Errorf("max_input_tokens must be absent when unknown: %s", raw(d, "max_input_tokens"))
	}
	cm, _ := d.Obj("context_metadata")
	if str(t, cm, "source") != "nous" {
		t.Fatalf("context_metadata.source = %s", cm.Bytes())
	}

	unknown := model.AnnotateCatalog(mustObj(t, `{"id":"vendor/unknown"}`), "nous", nowSec(), 21600, model.ScopeProviderCatalog)
	u := model.DiscoveryLimits(unknown, nowSec())
	for _, k := range []string{"context_window", "context_length", "max_context_window", "max_input_tokens", "max_output_tokens"} {
		if raw(u, k) != "<absent>" {
			t.Errorf("unknown model must not carry %s (got %s): no default such as 131072", k, raw(u, k))
		}
	}
	if !u.Has("context_metadata") {
		t.Fatal("context_metadata is always present")
	}
}

func TestC_MODEL_053_nvidia_known_context_rows_expose_all_aliases_and_keep_source(t *testing.T) {
	official := model.AnnotateCatalog(mustObj(t, `{"id":"nvidia/nemotron-3-ultra-550b-a55b","context":1048576,"max-output":8192}`), "ngc", nowSec(), 21600, model.ScopeProviderCatalog)
	row := DiscoveryEntry(official, EntryContext{Provider: "nvidia", BaseURL: "https://integrate.api.nvidia.com", Now: nowSec()})
	for _, k := range []string{"context_window", "context_length", "max_context_window"} {
		if raw(row, k) != "1048576" {
			t.Errorf("%s = %s", k, raw(row, k))
		}
	}
	if raw(row, "max_output_tokens") != "8192" {
		t.Errorf("max_output_tokens = %s", raw(row, "max_output_tokens"))
	}
	cm, _ := row.Obj("context_metadata")
	if str(t, cm, "source") != "ngc" {
		t.Fatalf("context_metadata.source = %s", cm.Bytes())
	}
}

func TestC_MODEL_053_nous_model_meta_drops_template_defaults_and_keeps_native_fields(t *testing.T) {
	d := &NousDiscovery{BaseURL: "https://inference-api.nousresearch.com", Aliases: model.NewDynamicAliases("nous"), CompatibilityLayer: "1", Now: nowSec}
	d.Aliases.Set("vendor/real", true)
	for _, id := range []string{"vendor/real", "sonnet"} {
		raw_ := model.AnnotateCatalog(mustObj(t, `{"id":"vendor/real","context_length":1048576,"future_catalog":{"x":1}}`), "nous", nowSec(), 21600, model.ScopeProviderCatalog)
		got := d.ModelMeta(id, raw_, nil)
		if raw(got, "context_window") != "1048576" || raw(got, "max_context_window") != "1048576" || raw(got, "context_length") != "1048576" {
			t.Fatalf("%s: %s", id, got.Bytes())
		}
		if raw(got, "future_catalog") != `{"x":1}` {
			t.Fatalf("%s: native field lost: %s", id, got.Bytes())
		}
		if got.Has("max_tokens") {
			t.Fatalf("%s: template max_tokens must not appear", id)
		}
	}
	unknown := d.ModelMeta("vendor/unknown", mustObj(t, `{"id":"vendor/unknown"}`), nil)
	if unknown.Has("context_window") || unknown.Has("max_context_window") {
		t.Fatalf("unknown model got numeric context fields: %s", unknown.Bytes())
	}
	// a model missing from upstream altogether is a last-resort row without any numeric default
	last := d.ModelMeta("vendor/not-listed", nil, nil)
	if last.Has("context_window") || last.Has("max_context_window") {
		t.Fatalf("last-resort row got numeric context fields: %s", last.Bytes())
	}
	wm, _ := last.Obj("wrapper_metadata")
	if str(t, wm, "metadata_source") != "last_resort_manifest" || raw(wm, "native_fields_preserved") != "false" || raw(wm, "is_alias") != "false" {
		t.Fatalf("wrapper_metadata = %s", wm.Bytes())
	}
}

func TestC_MODEL_053_probe_floor_never_becomes_a_context_window_alias(t *testing.T) {
	entry := model.AnnotateCatalog(mustObj(t, `{"id":"x"}`), "upstream", nowSec(), 21600, model.ScopeProviderCatalog)
	obs := []model.ContextObservation{{Limits: model.ContextLimits{InputTokens: 131072}, CheckedAt: nowSec(), ExpiresAt: nowSec() + 3600, Source: "probe", Scope: "account"}}
	row := DiscoveryEntry(entry, EntryContext{Provider: "openrouter", BaseURL: "https://openrouter.ai/api/v1", Observations: obs, Now: nowSec()})
	if row.Has("context_window") || row.Has("context_length") || row.Has("max_context_window") {
		t.Fatalf("a verified floor leaked into the window aliases: %s", row.Bytes())
	}
	cm, _ := row.Obj("context_metadata")
	if raw(cm, "verified_context_window") != "131072" || str(t, cm, "status") != "observed_floor" {
		t.Fatalf("context_metadata = %s", cm.Bytes())
	}
	// published values win over empirical evidence
	pub := model.AnnotateCatalog(mustObj(t, `{"id":"x","context_length":1048576}`), "upstream", nowSec(), 21600, model.ScopeProviderCatalog)
	obs2 := []model.ContextObservation{{Limits: model.ContextLimits{ContextWindow: 8192}, CheckedAt: nowSec(), ExpiresAt: nowSec() + 3600}}
	row2 := DiscoveryEntry(pub, EntryContext{Provider: "openrouter", BaseURL: "https://openrouter.ai/api/v1", Observations: obs2, Now: nowSec()})
	if raw(row2, "context_window") != "1048576" {
		t.Fatalf("published window must win: %s", row2.Bytes())
	}
}

func TestC_MODEL_046_nvidia_alias_rows_in_discovery_lists(t *testing.T) {
	visible := func() []*jsonedit.Obj {
		return []*jsonedit.Obj{mustObj(t, `{"id":"vendor/target"}`), mustObj(t, `{"id":"vendor/other"}`)}
	}
	// bound target + visibility all/catalog: the three aliases are appended in haiku, sonnet, opus order
	got := AppendNvidiaAliases(visible(), "vendor/target", "all", false)
	if a := ids(got); strings.Join(a, ",") != "vendor/target,vendor/other,haiku,sonnet,opus" {
		t.Fatalf("ids = %v", a)
	}
	want := `{"id":"haiku","object":"model","owned_by":"alias","rooted_model":"vendor/target","dynamic_alias":true,"availability_state":"available","available":true}`
	if string(got[2].Bytes()) != want {
		t.Fatalf("alias row:\n%s\nwant\n%s", got[2].Bytes(), want)
	}
	if a := ids(AppendNvidiaAliases(visible(), "vendor/target", "catalog", false)); len(a) != 5 {
		t.Fatalf("catalog visibility: %v", a)
	}
	// default (available-only) visibility: only when the target itself is among the visible rows
	if a := ids(AppendNvidiaAliases(visible(), "vendor/target", "available", false)); len(a) != 5 {
		t.Fatalf("target visible: %v", a)
	}
	if a := ids(AppendNvidiaAliases(visible(), "vendor/missing", "available", false)); len(a) != 2 {
		t.Fatalf("target not visible: aliases must not be advertised, got %v", a)
	}
	// no target or an active access filter: nothing appended
	if a := ids(AppendNvidiaAliases(visible(), "", "all", false)); len(a) != 2 {
		t.Fatalf("no target: %v", a)
	}
	if a := ids(AppendNvidiaAliases(visible(), "vendor/target", "all", true)); len(a) != 2 {
		t.Fatalf("access filter: %v", a)
	}
	// an alias already present is not duplicated
	v := append(visible(), mustObj(t, `{"id":"sonnet"}`))
	got = AppendNvidiaAliases(v, "vendor/target", "all", false)
	if a := ids(got); strings.Join(a, ",") != "vendor/target,vendor/other,sonnet,haiku,opus" {
		t.Fatalf("with existing alias: %v", a)
	}
}

func TestC_MODEL_046_nous_get_model_meta_for_alias_unbound_bound_and_native(t *testing.T) {
	d := &NousDiscovery{BaseURL: "https://inference-api.nousresearch.com", Aliases: model.NewDynamicAliases("nous"), CompatibilityLayer: "2", Now: nowSec}
	// unbound alias: no rooted_model, provider_model_id null
	un := d.ModelMeta("sonnet", mustObj(t, `{"id":"sonnet","object":"model"}`), nil)
	if raw(un, "dynamic_alias") != "true" || un.Has("rooted_model") {
		t.Fatalf("unbound alias: %s", un.Bytes())
	}
	wm, _ := un.Obj("wrapper_metadata")
	if raw(wm, "provider_model_id") != "null" || str(t, wm, "metadata_source") != "wrapper_alias" || raw(wm, "is_alias") != "true" ||
		raw(wm, "native_fields_preserved") != "false" || str(t, wm, "source") != "wrapper-nous" || str(t, wm, "requested_model_id") != "sonnet" {
		t.Fatalf("wrapper_metadata = %s", wm.Bytes())
	}
	// bound alias
	d.Aliases.Set("vendor/real", true)
	b := d.ModelMeta("sonnet", mustObj(t, `{"id":"sonnet"}`), nil)
	if str(t, b, "rooted_model") != "vendor/real" || raw(b, "dynamic_alias") != "true" || str(t, b, "object") != "model" {
		t.Fatalf("bound alias: %s", b.Bytes())
	}
	wm, _ = b.Obj("wrapper_metadata")
	if str(t, wm, "provider_model_id") != "vendor/real" || str(t, wm, "rooted_model") != "vendor/real" {
		t.Fatalf("wrapper_metadata = %s", wm.Bytes())
	}
	// a native row keeps provider fields and gets provider_catalog metadata with the compatibility layer
	n := d.ModelMeta("vendor/real", mustObj(t, `{"id":"vendor/real","created":123,"description":"native"}`), nil)
	if raw(n, "created") != "123" || str(t, n, "description") != "native" {
		t.Fatalf("native fields overwritten: %s", n.Bytes())
	}
	wm, _ = n.Obj("wrapper_metadata")
	wantWM := `{"source":"wrapper-nous","metadata_source":"provider_catalog","provider_model_id":"vendor/real","requested_model_id":"vendor/real","native_fields_preserved":true,"compatibility_layer":"2"}`
	if string(wm.Bytes()) != wantWM {
		t.Fatalf("native wrapper_metadata:\n%s\nwant\n%s", wm.Bytes(), wantWM)
	}
	// every row passes through the routing enricher (MODEL-056)
	if !n.Has("routing_metadata") || !un.Has("routing_metadata") || !b.Has("routing_metadata") {
		t.Fatal("routing metadata missing on a discovery row")
	}
	// an alias requested while upstream holds the concrete row: the native row is the base, id restored to the alias
	a := d.ModelMeta("sonnet", mustObj(t, `{"id":"vendor/real","context_length":4096}`), nil)
	if str(t, a, "id") != "sonnet" {
		t.Fatalf("alias id not restored: %s", a.Bytes())
	}
	wm, _ = a.Obj("wrapper_metadata")
	// Quirk reproduced from the original: base aliases the native dict, so base["id"] = alias also rewrites
	// native["id"] before provider_model_id is read from it.
	if str(t, wm, "provider_model_id") != "sonnet" || str(t, wm, "requested_model_id") != "sonnet" {
		t.Fatalf("wrapper_metadata = %s", wm.Bytes())
	}
}

func TestC_MODEL_046_nous_list_has_alias_rows_routing_metadata_and_availability(t *testing.T) {
	d := &NousDiscovery{BaseURL: "https://inference-api.nousresearch.com", Aliases: model.NewDynamicAliases("nous"), CompatibilityLayer: "1", Now: nowSec}
	up := []*jsonedit.Obj{mustObj(t, `{"id":"vendor/real","context_length":2048,"future":{"x":1}}`), mustObj(t, `{"id":"vendor/other"}`)}
	status := map[string]*jsonedit.Obj{"vendor/real": mustObj(t, `{"state":"available","reason_code":"ok","checked_at":12.5}`)}
	list := d.List(NousListInput{Upstream: up, Status: status, CatalogCached: true, CatalogState: mustObj(t, `{"state":"fresh"}`)})
	if raw(list, "dynamic_alias_target") != "null" || raw(list, "free_only") != "false" || raw(list, "catalog_cached") != "true" ||
		str(t, list, "object") != "list" || str(t, list, "free_policy") != "free_suffix_or_allowlist" {
		t.Fatalf("envelope: %s", list.Bytes())
	}
	data, _ := list.Arr("data")
	models, _ := list.Arr("models")
	if len(data) != len(models) {
		t.Fatal("data and models must be the same list")
	}
	// unbound: every alias NAME is listed (sorted) after the upstream rows
	if len(data) != 2+len(model.AliasNames("nous")) {
		t.Fatalf("rows = %d", len(data))
	}
	first, _ := jsonedit.Parse(data[0])
	if str(t, first, "id") != "vendor/real" || raw(first, "future") != `{"x":1}` || raw(first, "context_window") != "2048" ||
		str(t, first, "availability_state") != "available" || str(t, first, "reason_code") != "ok" || raw(first, "checked_at") != "12.5" ||
		raw(first, "catalog_listed") != "true" || str(t, first, "availability_scope") != "account" {
		t.Fatalf("native row: %s", first.Bytes())
	}
	second, _ := jsonedit.Parse(data[1])
	if str(t, second, "availability_state") != "unknown" || raw(second, "checked_at") != "null" || str(t, second, "reason_code") != "" {
		t.Fatalf("row without status: %s", second.Bytes())
	}
	// bound: alias rows carry rooted_model
	d.Aliases.Set("vendor/real", true)
	list = d.List(NousListInput{Upstream: up})
	if str(t, list, "dynamic_alias_target") != "vendor/real" {
		t.Fatalf("dynamic_alias_target = %s", raw(list, "dynamic_alias_target"))
	}
	data, _ = list.Arr("data")
	var sonnet *jsonedit.Obj
	for _, r := range data {
		o, _ := jsonedit.Parse(r)
		if id, _ := o.Str("id"); id == "sonnet" {
			sonnet = o
		}
	}
	if sonnet == nil {
		t.Fatal("sonnet alias row missing")
	}
	// the target is in the upstream catalog: the alias row is the native row re-id'd (no rooted_model on it)
	if raw(sonnet, "context_window") != "2048" || raw(sonnet, "future") != `{"x":1}` {
		t.Fatalf("sonnet = %s", sonnet.Bytes())
	}
	// the target is NOT in the upstream catalog: the synthetic alias row carries dynamic_alias and rooted_model
	d.Aliases.Set("vendor/unlisted", true)
	data2, _ := d.List(NousListInput{Upstream: up}).Arr("data")
	for _, r := range data2 {
		o, _ := jsonedit.Parse(r)
		if id, _ := o.Str("id"); id == "sonnet" {
			if str(t, o, "rooted_model") != "vendor/unlisted" || raw(o, "dynamic_alias") != "true" {
				t.Fatalf("synthetic sonnet = %s", o.Bytes())
			}
		}
	}
	if raw(list, "catalog_state") != "null" || raw(list, "catalog_cached") != "false" {
		t.Fatalf("envelope without state: %s", list.Bytes())
	}
}

func TestC_MODEL_046_nous_list_curated_entries_only_when_upstream_is_empty_and_ids_are_unique(t *testing.T) {
	d := &NousDiscovery{BaseURL: "https://inference-api.nousresearch.com", Aliases: model.NewDynamicAliases("nous"), Now: nowSec}
	cur := []*jsonedit.Obj{mustObj(t, `{"id":"curated/free:free"}`), mustObj(t, `{"id":"curated/free:free"}`)}
	list := d.List(NousListInput{Curated: cur})
	data, _ := list.Arr("data")
	count := 0
	for _, r := range data {
		o, _ := jsonedit.Parse(r)
		if id, _ := o.Str("id"); id == "curated/free:free" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("curated listed %d times, want exactly once (de-duplicated)", count)
	}
	up := []*jsonedit.Obj{mustObj(t, `{"id":"vendor/a"}`)}
	list = d.List(NousListInput{Upstream: up, Curated: cur})
	data, _ = list.Arr("data")
	for _, r := range data {
		o, _ := jsonedit.Parse(r)
		if id, _ := o.Str("id"); id == "curated/free:free" {
			t.Fatal("curated entries are discovery only when the upstream catalog is empty")
		}
	}
	// default (no default alias row) must not have invented a model: no alias row has a rooted_model while unbound
	for _, r := range data {
		o, _ := jsonedit.Parse(r)
		if o.Has("rooted_model") {
			t.Fatalf("unbound alias row has rooted_model: %s", o.Bytes())
		}
	}
}

func TestC_MODEL_049_free_only_filter_helpers(t *testing.T) {
	for _, v := range []string{"yes", "TRUE", " 1 ", "on", "y"} {
		if !FreeOnlyValue(v) {
			t.Errorf("FreeOnlyValue(%q) = false", v)
		}
	}
	for _, v := range []string{"", "no", "0", "false", "off", "enabled"} {
		if FreeOnlyValue(v) {
			t.Errorf("FreeOnlyValue(%q) = true", v)
		}
	}
	for id, want := range map[string]bool{"a/b:free": true, "a/b-free": true, " A/B:FREE ": true, "a/b": false, "": false, "a:free/b": false, "a/free-model": false} {
		if got := IsFreeSuffix(id); got != want {
			t.Errorf("IsFreeSuffix(%q) = %v, want %v", id, got, want)
		}
	}
	if !IsFreeModel("niche/model", "x, Niche/Model ") || !IsFreeModel("org/bare", "BARE") || IsFreeModel("org/other", "bare") || IsFreeModel("", "x") {
		t.Fatal("allowlist semantics (full id or bare name, case-insensitive)")
	}
	if !IsFreeModel("org/m:free", "") || IsFreeModel("org:free/m", "") {
		t.Fatal("free suffix applies to the id or its bare name only")
	}
	if !EntryIsFree(mustObj(t, `{"id":"a/b:free"}`)) || EntryIsFree(mustObj(t, `{"id":"a/b","pricing":{"prompt":"0"}}`)) ||
		!EntryIsFree(mustObj(t, `{"model":"x-free"}`)) || !EntryIsFree(mustObj(t, `{"slug":"y:free"}`)) || EntryIsFree(nil) {
		t.Fatal("EntryIsFree must use the id (id, model, slug) and never the price")
	}
	entries := []*jsonedit.Obj{mustObj(t, `{"id":"a:free"}`), mustObj(t, `{"id":"b"}`), mustObj(t, `{"id":"c-free"}`)}
	got := FilterEntries(entries, EntryIsFree)
	if a := ids(got); strings.Join(a, ",") != "a:free,c-free" || len(entries) != 3 {
		t.Fatalf("filtered = %v", a)
	}
}

func TestC_MODEL_049_free_only_nous_list_and_model_allowed(t *testing.T) {
	d := &NousDiscovery{BaseURL: "https://inference-api.nousresearch.com", Aliases: model.NewDynamicAliases("nous"), Allowlist: "niche/model", Now: nowSec}
	if !d.ModelAllowed(false, "anything") || d.ModelAllowed(true, "") || d.ModelAllowed(true, "vendor/paid") || !d.ModelAllowed(true, "vendor/x:free") || !d.ModelAllowed(true, "niche/model") {
		t.Fatal("ModelAllowed")
	}
	up := []*jsonedit.Obj{mustObj(t, `{"id":"vendor/paid"}`), mustObj(t, `{"id":"vendor/x:free"}`), mustObj(t, `{"id":"niche/model"}`)}
	list := d.List(NousListInput{Upstream: up, FreeOnly: true})
	got := idsOfList(t, list)
	if strings.Join(got, ",") != "vendor/x:free,niche/model" {
		t.Fatalf("FREE_ONLY list (target unset: no alias rows) = %v", got)
	}
	// an alias resolves to a free target: alias rows appear and pass the filter
	d.Aliases.Set("vendor/x:free", true)
	list = d.List(NousListInput{Upstream: up, FreeOnly: true})
	got = idsOfList(t, list)
	if len(got) != 2+len(model.AliasNames("nous")) || !contains(got, "sonnet") {
		t.Fatalf("FREE_ONLY with a free target: %v", got)
	}
	// a paid target hides the aliases again
	d.Aliases.Set("vendor/paid", true)
	got = idsOfList(t, d.List(NousListInput{Upstream: up, FreeOnly: true}))
	if contains(got, "sonnet") {
		t.Fatalf("a paid target must hide aliases under FREE_ONLY: %v", got)
	}
}

func idsOfList(t *testing.T, list *jsonedit.Obj) []string {
	t.Helper()
	data, _ := list.Arr("data")
	var out []string
	for _, r := range data {
		o, _ := jsonedit.Parse(r)
		id, _ := o.Str("id")
		out = append(out, id)
	}
	return out
}

func contains(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

func TestC_MODEL_056_discovery_entry_keeps_every_upstream_field_and_adds_availability(t *testing.T) {
	raw_ := model.AnnotateCatalog(mustObj(t, `{"id":"a/m","context_length":1000,"top_provider":{"context_length":10},"pricing":{"prompt":"0"},"zzz":[1,2,3]}`), "or", nowSec(), 21600, model.ScopeProviderCatalog)
	before := string(raw_.Bytes())
	row := DiscoveryEntry(raw_, EntryContext{Provider: "openrouter", BaseURL: "https://openrouter.ai/api/v1", Status: mustObj(t, `{"state":"cooldown","reason_code":"rate_limited","checked_at":5}`), Now: nowSec()})
	if string(raw_.Bytes()) != before {
		t.Fatal("DiscoveryEntry mutated its input")
	}
	for _, k := range []string{"top_provider", "pricing", "zzz"} {
		if !row.Has(k) {
			t.Errorf("upstream field %s dropped", k)
		}
	}
	if raw(row, "zzz") != "[1,2,3]" || raw(row, "context_window") != "1000" {
		t.Fatalf("row: %s", row.Bytes())
	}
	if str(t, row, "availability_state") != "cooldown" || str(t, row, "reason_code") != "rate_limited" || raw(row, "checked_at") != "5" || raw(row, "catalog_listed") != "true" {
		t.Fatalf("availability: %s", row.Bytes())
	}
	rm, _ := row.Obj("routing_metadata")
	if str(t, rm, "provider") != "openrouter" || str(t, rm, "primary_endpoint") != "https://openrouter.ai/api/v1/chat/completions" {
		t.Fatalf("routing_metadata = %s", rm.Bytes())
	}
}
