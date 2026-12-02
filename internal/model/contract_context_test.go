// Parity: common/model/metadata.py:15-193; common/model_catalog.py:79-81; common/model_state.py:36-41,415-463 | MODEL-051, MODEL-052, MODEL-054, MODEL-055, MODEL-059, RESPONSES-035, RESPONSES-036, RESPONSES-037, RESPONSES-038, RESPONSES-039
package model

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

const now0 = 1700000000.5

func meta(t *testing.T, o *jsonedit.Obj) *jsonedit.Obj {
	t.Helper()
	m, ok := o.Obj("context_metadata")
	if !ok {
		t.Fatalf("no context_metadata in %s", o.Bytes())
	}
	return m
}

func intOf(o *jsonedit.Obj, k string) int64 { n, _ := o.Int(k); return n }

func extractDoc(t *testing.T, doc string) (ExtractedLimits, map[string]int64) {
	t.Helper()
	l := ExtractLimits(obj(t, doc))
	got := map[string]int64{}
	for _, k := range limitKeys {
		if v := l.Get(k); v > 0 {
			got[k] = v
		}
	}
	return l, got
}

func TestC_MODEL_051_explicit_context_limit_extraction(t *testing.T) {
	// Never from names, a bare max_tokens, booleans, floats or rounded labels.
	for _, doc := range []string{`{"id": "nvidia/nemotron-3-ultra-550b-a55b"}`, `{"max_tokens": 131072}`, `{"context_length": true}`,
		`{"context_length": 1.5}`, `{"context_length": "1M"}`, `{"context_length": 0}`, `{"context_length": -4}`, `{"context_length": "１２３"}`,
		`{"id": "vendor/model-1m-context", "name": "Model 1M"}`} {
		if _, got := extractDoc(t, doc); len(got) != 0 {
			t.Errorf("%s extracted %v", doc, got)
		}
		dm := ContextMetadata(obj(t, doc), now0)
		if s, _ := dm.Str("status"); s != "unknown" {
			t.Errorf("%s status %q", doc, s)
		}
		if _, ok := DiscoveryLimits(obj(t, doc), now0).Get("context_window"); ok {
			t.Errorf("%s: discovery invented a window", doc)
		}
	}
	// Aliases and string numbers (test_explicit_catalog_schemas).
	table := []struct {
		doc  string
		want map[string]int64
	}{
		{`{"context_length": 1048576}`, map[string]int64{"context_window": 1048576}},
		{`{"context_window": "1000000", "max_output_tokens": 8192}`, map[string]int64{"context_window": 1000000, "max_output_tokens": 8192}},
		{`{"context": 1048576, "max-output": 8192}`, map[string]int64{"context_window": 1048576, "max_output_tokens": 8192}},
		{`{"top_provider": {"context_length": 65536, "max_completion_tokens": 4096}}`, map[string]int64{"context_window": 65536, "max_output_tokens": 4096}},
		{`{"context_length": 1000000, "top_provider": {"context_length": 65536}}`, map[string]int64{"context_window": 1000000}},
		{`{"max_context_length": 5, "max_model_len": 6, "context": 7}`, map[string]int64{"context_window": 5}},
		{`{"max_prompt_tokens": 100, "maxOutput": 9, "max_output": 8}`, map[string]int64{"max_input_tokens": 100, "max_output_tokens": 8}},
		{`{"limits": {"max_prompt_tokens": 100, "context_window": 200}, "max_input_tokens": 50}`, map[string]int64{"context_window": 200, "max_input_tokens": 50}},
		{`{"context_length": 0, "context_window": 77}`, map[string]int64{"context_window": 77}},
	}
	for _, c := range table {
		_, got := extractDoc(t, c.doc)
		if len(got) != len(c.want) {
			t.Errorf("%s = %v, want %v", c.doc, got, c.want)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s[%s] = %d, want %d", c.doc, k, got[k], v)
			}
		}
	}
	// 'fields' records the source path.
	l, _ := extractDoc(t, `{"top_provider": {"context_length": 65536}, "limits": {"max_prompt_tokens": 1}}`)
	if l.Fields["context_window"] != "top_provider.context_length" || l.Fields["max_input_tokens"] != "limits.max_prompt_tokens" {
		t.Errorf("fields = %v", l.Fields)
	}
	// positive_int: ASCII-digit strings only.
	for raw, want := range map[string]int64{`5`: 5, `"7"`: 7, `" 12 "`: 12, `"007"`: 7} {
		if got, ok := PositiveInt(json.RawMessage(raw)); !ok || got != want {
			t.Errorf("PositiveInt(%s) = %d,%v", raw, got, ok)
		}
	}
	for _, raw := range []string{`true`, `false`, `null`, `0`, `-1`, `1.0`, `1e3`, `"1M"`, `""`, `"+5"`, `"1_0"`, `"٣"`, `[]`, `{}`} {
		if _, ok := PositiveInt(json.RawMessage(raw)); ok {
			t.Errorf("PositiveInt(%s) accepted", raw)
		}
	}
}

func TestC_MODEL_052_context_metadata_annotation_expiry_and_legacy(t *testing.T) {
	a := AnnotateCatalog(obj(t, `{"id": "x", "context": 1048576, "max-output": 8192, "future": {"opaque": true}}`), "src", 1000, 60, ScopeProviderCatalog)
	if got, want := encObj(t, meta(t, a)), `{"context_window": 1048576, "max_output_tokens": 8192, "fields": {"context_window": "context", "max_output_tokens": "max-output"}, "source": "src", "scope": "provider_catalog", "checked_at": 1000.0, "expires_at": 1060.0, "status": "known"}`; got != want {
		t.Errorf("annotate\n got  %s\n want %s", got, want)
	}
	// The original fields survive untouched and the input is not mutated (deep copy).
	if f, _ := a.Obj("future"); string(f.Bytes()) != `{"opaque":true}` {
		t.Error("unknown field lost")
	}
	in := obj(t, `{"id": "x"}`)
	_ = AnnotateCatalog(in, "s", 1, 1, ScopeProviderCatalog)
	if in.Has("context_metadata") {
		t.Error("input mutated")
	}
	// An output limit alone leaves status unknown; ttl is floored at 1 second.
	o := meta(t, AnnotateCatalog(obj(t, `{"max_output_tokens": 9}`), "s", 5, 0, "scope2"))
	if s, _ := o.Str("status"); s != "unknown" {
		t.Error("status must stay unknown without a context window")
	}
	if got := encObj(t, o); !strings.Contains(got, `"scope": "scope2", "checked_at": 5.0, "expires_at": 6.0`) {
		t.Errorf("ttl floor: %s", got)
	}

	// Stale flag: expires_at <= now, or not a number.
	fresh := AnnotateCatalog(obj(t, `{"context_length": 1000}`), "s", now0-5, 60, ScopeProviderCatalog)
	if st, _ := ContextMetadata(fresh, now0).Bool("stale"); st {
		t.Error("fresh entry flagged stale")
	}
	if st, _ := ContextMetadata(fresh, now0+55).Bool("stale"); !st {
		t.Error("expired entry not stale")
	}
	if st, _ := ContextMetadata(fresh, now0+55-0.0001).Bool("stale"); st {
		t.Error("stale one tick early")
	}
	for _, doc := range []string{`{"context_metadata": {"context_window": 5, "expires_at": "soon"}}`, `{"context_metadata": {"context_window": 5}}`,
		`{"context_metadata": {"context_window": 5, "expires_at": null}}`} {
		if st, _ := ContextMetadata(obj(t, doc), now0).Bool("stale"); !st {
			t.Errorf("%s must be stale", doc)
		}
	}
	// The stale check against the fixed time: expires_at == now is stale.
	eq := obj(t, `{"context_metadata": {"context_window": 5, "expires_at": 1700000000.5}}`)
	if st, _ := ContextMetadata(eq, now0).Bool("stale"); !st {
		t.Error("expires_at == now must be stale")
	}
	// Legacy entries: built from extraction, source legacy_provider_catalog, null times, always stale.
	leg := ContextMetadata(obj(t, `{"id": "x", "context_length": 131072}`), now0)
	if got, want := encObj(t, leg), `{"context_window": 131072, "fields": {"context_window": "context_length"}, "source": "legacy_provider_catalog", "scope": "provider_catalog", "checked_at": null, "expires_at": null, "status": "known", "stale": true}`; got != want {
		t.Errorf("legacy\n got  %s\n want %s", got, want)
	}
	if got := encObj(t, ContextMetadata(nil, now0)); !strings.Contains(got, `"status": "unknown"`) || !strings.Contains(got, `"stale": true`) {
		t.Errorf("nil entry: %s", got)
	}
	// ContextMetadata returns a copy: mutating it does not touch the entry.
	e := obj(t, `{"context_metadata": {"context_window": 5, "expires_at": 9999999999}}`)
	cm := ContextMetadata(e, now0)
	_ = cm.Set("context_window", 6)
	if m, _ := e.Obj("context_metadata"); intOf(m, "context_window") != 5 {
		t.Error("entry mutated through ContextMetadata")
	}
	// Annotated ttl of the catalog (CachedModelCatalog passes its ttl): checked_at + ttl exactly.
	c := meta(t, AnnotateCatalog(obj(t, `{}`), "s", 100.5, DefaultCatalogTTLSec, ScopeProviderCatalog))
	if got := encObj(t, c); !strings.Contains(got, `"expires_at": 21700.5`) {
		t.Errorf("default ttl: %s", got)
	}
}

func TestC_MODEL_054_endpoint_vs_published_context_precedence(t *testing.T) {
	ep := AnnotateCatalog(obj(t, `{"context_length": 131072}`), "https://endpoint.test/models", 1000, DefaultCatalogTTLSec, ScopeProviderCatalog)
	pub := AnnotateCatalog(obj(t, `{"context": 1048576, "max-output": 8192}`), "https://catalog.test/models", 2000, 99999999, ScopeProviderCatalog)
	m := MergeContextMetadata(ep, pub, now0)
	if intOf(m, "context_window") != 131072 || intOf(m, "max_output_tokens") != 8192 {
		t.Fatalf("merged = %s", m.Bytes())
	}
	fp, _ := m.Obj("field_provenance")
	cw, _ := fp.Obj("context_window")
	mo, _ := fp.Obj("max_output_tokens")
	if s, _ := cw.Str("source"); s != "https://endpoint.test/models" {
		t.Errorf("context_window provenance %s", cw.Bytes())
	}
	if s, _ := mo.Str("source"); s != "https://catalog.test/models" {
		t.Errorf("max_output_tokens provenance %s", mo.Bytes())
	}
	for _, k := range []string{"source", "scope", "checked_at", "expires_at", "stale"} {
		if !mo.Has(k) {
			t.Errorf("provenance lacks %s", k)
		}
	}
	if s, _ := m.Str("status"); s != "known" {
		t.Errorf("status %q", s)
	}
	// The selected base is the endpoint when it has a window, otherwise the published record.
	only := MergeContextMetadata(obj(t, `{"id": "x"}`), pub, now0)
	if s, _ := only.Str("source"); s != "https://catalog.test/models" || intOf(only, "context_window") != 1048576 {
		t.Errorf("published only: %s", only.Bytes())
	}
	both := MergeContextMetadata(AnnotateCatalog(obj(t, `{"max-output": 5}`), "s1", 1, 60, ScopeProviderCatalog),
		AnnotateCatalog(obj(t, `{"max_prompt_tokens": 6}`), "s2", 2, 60, ScopeProviderCatalog), now0)
	if s, _ := both.Str("status"); s != "unknown" || intOf(both, "max_output_tokens") != 5 || intOf(both, "max_input_tokens") != 6 {
		t.Errorf("neither has a window: %s", both.Bytes())
	}
	if s, _ := both.Str("source"); s != "s1" {
		t.Errorf("primary is the base when neither has a window: %s", both.Bytes())
	}
	// Inputs are not mutated.
	if ep.Has("field_provenance") || meta(t, ep).Has("field_provenance") {
		t.Error("input mutated")
	}
	// Published NVIDIA enrichment applies only to the hosted endpoint and exact ids; that gate is the caller's.
	if !EnrichmentApplies("https://integrate.api.nvidia.com", "nvidia/x", "nvidia/x") ||
		EnrichmentApplies("https://custom.nim.local", "nvidia/x", "nvidia/x") || EnrichmentApplies("https://integrate.api.nvidia.com/", "nvidia/x", "nvidia/x/") {
		t.Error("enrichment gate")
	}
}

func TestC_MODEL_055_empirical_observations_fill_gaps_only(t *testing.T) {
	unknown := AnnotateCatalog(obj(t, `{"id": "x"}`), "upstream", now0-5, 3600, ScopeProviderCatalog)
	published := AnnotateCatalog(obj(t, `{"id": "x", "context_length": 1048576}`), "upstream", now0-5, 3600, ScopeProviderCatalog)
	ob := func(cw, in, out int64, checked, expires float64) ContextObservation {
		return ContextObservation{Limits: ContextLimits{ContextWindow: cw, InputTokens: in, MaxOutputTokens: out}, CheckedAt: checked, ExpiresAt: expires}
	}
	// Floor only: verified_context_window, status observed_floor, never context_window.
	m := meta(t, MergeObservedContext(unknown, []ContextObservation{ob(0, 131072, 0, now0-3, now0+3600)}, now0))
	if intOf(m, "verified_context_window") != 131072 || m.Has("context_window") {
		t.Errorf("floor: %s", m.Bytes())
	}
	if s, _ := m.Str("status"); s != "observed_floor" {
		t.Error(s)
	}
	if s, _ := m.Str("source"); s != "empirical_probe" {
		t.Error(s)
	}
	if s, _ := m.Str("scope"); s != "account_endpoint" {
		t.Error(s)
	}
	if st, _ := m.Bool("stale"); st {
		t.Error("probe metadata is not stale")
	}
	// Exact window sets context_window and fills max_output_tokens only when unknown.
	m = meta(t, MergeObservedContext(unknown, []ContextObservation{ob(8192, 0, 512, now0-3, now0+3600)}, now0))
	if intOf(m, "context_window") != 8192 || intOf(m, "max_output_tokens") != 512 {
		t.Errorf("exact: %s", m.Bytes())
	}
	if s, _ := m.Str("status"); s != "probe_verified" {
		t.Error(s)
	}
	withOut := AnnotateCatalog(obj(t, `{"id": "x", "max_output_tokens": 4096}`), "u", now0-5, 3600, ScopeProviderCatalog)
	if m = meta(t, MergeObservedContext(withOut, []ContextObservation{ob(8192, 0, 512, now0-3, now0+3600)}, now0)); intOf(m, "max_output_tokens") != 4096 {
		t.Errorf("known output limit overwritten: %s", m.Bytes())
	}
	// Published window is never overridden; verification is attached as provenance.
	pm := meta(t, MergeObservedContext(published, []ContextObservation{ob(8192, 0, 0, now0-3, now0+3600)}, now0))
	if intOf(pm, "context_window") != 1048576 {
		t.Errorf("published overridden: %s", pm.Bytes())
	}
	probe, _ := pm.Obj("probe")
	if intOf(probe, "observed_context_window") != 8192 || probe.Has("verified_context_window") {
		t.Errorf("probe %s", probe.Bytes())
	}
	pm = meta(t, MergeObservedContext(published, []ContextObservation{ob(0, 517013, 0, now0-3, now0+3600)}, now0))
	probe, _ = pm.Obj("probe")
	if intOf(probe, "verified_context_window") != 517013 || intOf(pm, "context_window") != 1048576 || pm.Has("verified_context_window") {
		t.Errorf("probe floor %s", pm.Bytes())
	}
	if s, _ := probe.Str("source"); s != "empirical_probe" {
		t.Error(s)
	}
	// Expired observations are ignored; newest exact wins (ties keep the first); largest floor wins.
	if got := MergeObservedContext(unknown, []ContextObservation{ob(8192, 0, 0, 1, 2)}, now0); got.Has("context_window") || meta(t, got).Has("context_window") {
		t.Error("expired observation used")
	}
	m = meta(t, MergeObservedContext(unknown, []ContextObservation{ob(100, 0, 0, now0-10, now0+100), ob(200, 0, 0, now0-5, now0+200), ob(300, 0, 0, now0-5, now0+300)}, now0))
	if intOf(m, "context_window") != 200 {
		t.Errorf("newest exact: %s", m.Bytes())
	}
	m = meta(t, MergeObservedContext(unknown, []ContextObservation{ob(0, 100, 0, now0-10, now0+100), ob(0, 300, 0, now0-20, now0+200), ob(0, 200, 0, now0-5, now0+300)}, now0))
	if intOf(m, "verified_context_window") != 300 {
		t.Errorf("largest floor: %s", m.Bytes())
	}
	// Input is not mutated and empty observations return a copy.
	if meta(t, unknown).Has("verified_context_window") {
		t.Error("input mutated")
	}
	if got := MergeObservedContext(unknown, nil, now0); encObj(t, got) != encObj(t, unknown) {
		t.Error("no observations must be identity")
	}

	// record_context_limit: (provider-scoped) credential fingerprint, endpoint without query/credentials, positive
	// ints only, nothing stored when all absent, expires_at = now + max(60, ttl).
	rec, ok, err := BuildContextObservation("vendor/model", "key-a", "https://route.test/v1/responses?secret=hidden", ContextLimits{ContextWindow: 8192, InputTokens: -5, MaxOutputTokens: 0}, 30, now0)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if rec.Endpoint != "https://route.test/v1/responses" || rec.AccountScope != CredentialFingerprint("key-a") || rec.ExpiresAt != now0+60 ||
		rec.Limits != (ContextLimits{ContextWindow: 8192}) || rec.Source != "upstream_context_error" || rec.Scope != "account_endpoint" || rec.CheckedAt != now0 {
		t.Errorf("%+v", rec)
	}
	if rec.Limits.JSON() != `{"context_window": 8192, "input_tokens": null, "max_output_tokens": null}` {
		t.Errorf("limits_json %s", rec.Limits.JSON())
	}
	if rec2, _, _ := BuildContextObservation("m", "k", "https://h/p", ContextLimits{InputTokens: 7}, 7200, now0); rec2.ExpiresAt != now0+7200 {
		t.Errorf("ttl %v", rec2.ExpiresAt)
	}
	if _, ok, err := BuildContextObservation("m", "k", "https://h/p", ContextLimits{}, 60, now0); ok || err != nil {
		t.Errorf("all absent must store nothing: %v %v", ok, err)
	}
	if _, _, err := BuildContextObservation("../m", "k", "https://h/p", ContextLimits{ContextWindow: 1}, 60, now0); err == nil {
		t.Error("model id must be validated (MODEL-013)")
	}
	if _, _, err := BuildContextObservation("m", "k", "https://h:99999/p", ContextLimits{ContextWindow: 1}, 60, now0); err == nil {
		t.Error("an invalid port is a ValueError in the reference")
	}
	if e, _ := SafeEndpoint("https://u:p@Host.Test:8443/a/b?token=1#f"); e != "https://host.test:8443/a/b" {
		t.Errorf("safe endpoint %q", e)
	}
	// An observation read back through a store round trip merges identically (probe survives restart).
	back := ContextObservation{ModelID: "m", Limits: rec.Limits, CheckedAt: rec.CheckedAt, ExpiresAt: rec.ExpiresAt, Source: rec.Source, Scope: rec.Scope}
	if m := meta(t, MergeObservedContext(unknown, []ContextObservation{back}, now0+1)); intOf(m, "context_window") != 8192 {
		t.Errorf("%s", m.Bytes())
	}
	if m := meta(t, MergeObservedContext(unknown, []ContextObservation{back}, rec.ExpiresAt+1)); m.Has("verified_context_window") || intOf(m, "context_window") != 0 {
		t.Errorf("expired evidence must vanish: %s", m.Bytes())
	}
	_ = math.Pi
}

func TestC_MODEL_059_account_scope_fingerprint_and_hint_precedence(t *testing.T) {
	if CredentialFingerprint("") != "unknown" {
		t.Error("empty -> unknown")
	}
	fp := CredentialFingerprint("acct-123")
	if len(fp) != 24 {
		t.Errorf("fingerprint %q", fp)
	}
	if CredentialFingerprint("key-a") == fp || CredentialFingerprint("acct-123") != fp {
		t.Error("fingerprint must be stable and distinct")
	}
	// sha256("abc")[:24] known value.
	if got := CredentialFingerprint("abc"); got != "ba7816bf8f01cfea414140de" {
		t.Errorf("sha256 prefix: %s", got)
	}
	if got := CredentialFingerprint("é"); len(got) != 24 {
		t.Error(got)
	}
	// 404 'Function fn: Not found for account acct-123' -> scope of the account hint, not of the API key.
	payload := `{"detail": "Function fn: Not found for account acct-123"}`
	if got := ProviderAccountHint(payload); got != "acct-123" {
		t.Errorf("hint %q", got)
	}
	if got := ErrorAccountScope("key-a", payload); got != CredentialFingerprint("acct-123") || got == CredentialFingerprint("key-a") {
		t.Errorf("scope %q", got)
	}
	// No hint: the API key fingerprint; no key either: "unknown".
	if got := ErrorAccountScope("key-a", "rate limited"); got != CredentialFingerprint("key-a") {
		t.Error(got)
	}
	if got := ErrorAccountScope("", ""); got != "unknown" {
		t.Error(got)
	}
	// Hint shapes: separators, tenant/project, length bounds, first match, case-insensitive.
	for text, want := range map[string]string{
		"Account: 'acct-9' denied":            "acct-9",
		"TENANT=ten.ant_1":                    "ten.ant_1",
		"project  proj:a/b":                   "proj:a",
		"account ab":                          "",
		"account abc project zzzz":            "abc",
		"no hints here":                       "",
		"account " + strings.Repeat("x", 200): strings.Repeat("x", 128),
	} {
		if got := ProviderAccountHint(text); got != want {
			t.Errorf("hint(%q) = %q, want %q", text, got, want)
		}
	}
	// error_text of a decoded payload is json.dumps(ensure_ascii=False)[:4000].
	if got := ErrorTextValue(json.RawMessage(`{"detail":"é account acct-1"}`)); got != `{"detail": "é account acct-1"}` {
		t.Errorf("%q", got)
	}
	if got := ErrorAccountScope("k", ErrorTextValue(json.RawMessage(`{"detail":"Function 'fn-1': Not found for account 'acct-1'"}`))); got != CredentialFingerprint("acct-1") {
		t.Errorf("dict payload scope %q", got)
	}
}

func TestC_RESPONSES_035_catalog_context_limit_normalization(t *testing.T) {
	// The same table the reference tests use; positive_int and alias/container precedence.
	_, got := extractDoc(t, `{"context_length": 1000000, "top_provider": {"context_length": 65536}}`)
	if got["context_window"] != 1000000 {
		t.Errorf("top level must win: %v", got)
	}
	for _, c := range []struct {
		doc  string
		want int64
	}{
		{`{"context_window": "  42  "}`, 42}, {`{"context_length": "1M"}`, 0}, {`{"context_length": 0}`, 0}, {`{"context_length": false}`, 0},
		{`{"max_tokens": 4096, "context": 8}`, 8}, {`{"max_tokens": 4096}`, 0}, {`{"context_length": 1.0}`, 0},
		{`{"limits": {"max_model_len": 99}}`, 99}, {`{"limits": {"context_length": 0}, "top_provider": {"context_window": 11}}`, 11},
	} {
		if _, got := extractDoc(t, c.doc); got["context_window"] != c.want {
			t.Errorf("%s = %v, want %d", c.doc, got, c.want)
		}
	}
	// Field records use the container prefix.
	l, _ := extractDoc(t, `{"limits": {"max_completion_tokens": 3}}`)
	if l.Fields["max_output_tokens"] != "limits.max_completion_tokens" {
		t.Errorf("%v", l.Fields)
	}
}

func TestC_RESPONSES_036_context_metadata_annotation_and_staleness(t *testing.T) {
	a := AnnotateCatalog(obj(t, `{"id": "m", "context_window": 4096, "max_input_tokens": 3000}`), "https://p.test/v1/models", now0, DefaultCatalogTTLSec, ScopeProviderCatalog)
	m := meta(t, a)
	if intOf(m, "context_window") != 4096 || intOf(m, "max_input_tokens") != 3000 || m.Has("max_output_tokens") {
		t.Errorf("limits: %s", m.Bytes())
	}
	if s, _ := m.Str("status"); s != "known" {
		t.Error(s)
	}
	if got := encObj(t, m); !strings.Contains(got, `"checked_at": 1700000000.5, "expires_at": 1700021600.5`) {
		t.Errorf("window: %s", got)
	}
	if st, _ := ContextMetadata(a, now0+1).Bool("stale"); st {
		t.Error("stale")
	}
	if st, _ := ContextMetadata(a, now0+21600).Bool("stale"); !st {
		t.Error("expiry boundary")
	}
	if s, _ := AnnotateCatalog(obj(t, `{"max_output_tokens": 9}`), "s", now0, 60, ScopeProviderCatalog).Obj("context_metadata"); true {
		if st, _ := s.Str("status"); st != "unknown" {
			t.Error("output limit alone must not make status known")
		}
	}
	// Entries without metadata: source legacy, no fetch time, stale (never a fabricated fresh observation).
	leg := ContextMetadata(obj(t, `{"id": "m", "context_length": 8}`), now0)
	if s, _ := leg.Str("source"); s != "legacy_provider_catalog" {
		t.Error(s)
	}
	if v, _ := leg.Get("checked_at"); string(v) != "null" {
		t.Error("checked_at must be null")
	}
	if v, _ := leg.Get("expires_at"); string(v) != "null" {
		t.Error("expires_at must be null")
	}
	if st, _ := leg.Bool("stale"); !st {
		t.Error("legacy must be stale")
	}
}

func TestC_RESPONSES_037_discovery_fields_and_aliases(t *testing.T) {
	known := AnnotateCatalog(obj(t, `{"id": "m", "context_length": 1000, "max-output": 10, "max_prompt_tokens": 20}`), "src", now0, 60, ScopeProviderCatalog)
	d := DiscoveryLimits(known, now0)
	for _, k := range []string{"context_window", "context_length", "max_context_window"} {
		if intOf(d, k) != 1000 {
			t.Errorf("%s = %d", k, intOf(d, k))
		}
	}
	if intOf(d, "max_input_tokens") != 20 || intOf(d, "max_output_tokens") != 10 {
		t.Errorf("%s", d.Bytes())
	}
	if !d.Has("context_metadata") {
		t.Error("context_metadata missing")
	}
	// Unknown capacity omits every numeric field (no defaults).
	u := DiscoveryLimits(obj(t, `{"id": "nvidia/nemotron-3-ultra-550b-a55b"}`), now0)
	if strings.Join(u.Keys(), ",") != "context_metadata" {
		t.Errorf("unknown keys: %v", u.Keys())
	}
	if m, _ := u.Obj("context_metadata"); true {
		if s, _ := m.Str("status"); s != "unknown" {
			t.Error(s)
		}
	}
	// max_input/max_output are included only when known; an output limit alone adds no window aliases.
	o := DiscoveryLimits(AnnotateCatalog(obj(t, `{"max-output": 10}`), "s", now0, 60, ScopeProviderCatalog), now0)
	if strings.Join(o.Keys(), ",") != "context_metadata,max_output_tokens" {
		t.Errorf("output-only keys: %v", o.Keys())
	}
	if got := DiscoveryLimits(nil, now0); strings.Join(got.Keys(), ",") != "context_metadata" {
		t.Errorf("nil: %v", got.Keys())
	}
}

func TestC_RESPONSES_038_context_metadata_precedence_and_provenance(t *testing.T) {
	endpoint := AnnotateCatalog(obj(t, `{"context_length": 131072}`), "https://endpoint.test/v1/models", 1000, 21600, ScopeProviderCatalog)
	published := AnnotateCatalog(obj(t, `{"context": 1048576, "max-output": 8192}`), "https://catalog.test/models", 2000, 99999999, ScopeProviderCatalog)
	m := MergeContextMetadata(endpoint, published, now0)
	if intOf(m, "context_window") != 131072 || intOf(m, "max_output_tokens") != 8192 {
		t.Fatalf("%s", m.Bytes())
	}
	fp, _ := m.Obj("field_provenance")
	cw, _ := fp.Obj("context_window")
	if encObj(t, cw) != `{"source": "https://endpoint.test/v1/models", "scope": "provider_catalog", "checked_at": 1000.0, "expires_at": 22600.0, "stale": true}` {
		t.Errorf("%s", cw.Bytes())
	}
	mo, _ := fp.Obj("max_output_tokens")
	if encObj(t, mo) != `{"source": "https://catalog.test/models", "scope": "provider_catalog", "checked_at": 2000.0, "expires_at": 100001999.0, "stale": true}` {
		t.Errorf("%s", mo.Bytes())
	}
	// The record the status comes from: endpoint when it has a window or the published one has none.
	if s, _ := m.Str("source"); s != "https://endpoint.test/v1/models" {
		t.Error(s)
	}
	noWindow := AnnotateCatalog(obj(t, `{"max-output": 1}`), "https://endpoint.test/v1/models", 1000, 60, ScopeProviderCatalog)
	m2 := MergeContextMetadata(noWindow, published, now0)
	if s, _ := m2.Str("source"); s != "https://catalog.test/models" || intOf(m2, "context_window") != 1048576 || intOf(m2, "max_output_tokens") != 1 {
		t.Errorf("published fills only missing fields: %s", m2.Bytes())
	}
	if s, _ := m2.Str("status"); s != "known" {
		t.Error(s)
	}
	// Status is known iff the merged window is positive.
	m3 := MergeContextMetadata(noWindow, obj(t, `{"id": "y"}`), now0)
	if s, _ := m3.Str("status"); s != "unknown" {
		t.Errorf("status %q", s)
	}
	// A published value restored from disk keeps its own provenance and is never promoted to an endpoint record.
	if got := encObj(t, mustMerged(t, published)); !strings.Contains(got, `"source": "https://catalog.test/models"`) {
		t.Error(got)
	}
	// A custom base URL disables public enrichment.
	if EnrichmentApplies("https://my.nim.internal/v1", "a/b", "a/b") {
		t.Error("custom base must not be enriched")
	}
}

func mustMerged(t *testing.T, published *jsonedit.Obj) *jsonedit.Obj {
	t.Helper()
	return MergeContextMetadata(nil, published, now0)
}

func TestC_RESPONSES_039_empirical_observations_only_fill_gaps(t *testing.T) {
	unknown := AnnotateCatalog(obj(t, `{"id": "x"}`), "upstream", now0-5, 3600, ScopeProviderCatalog)
	published := AnnotateCatalog(obj(t, `{"id": "x", "context_length": 1000000}`), "upstream", now0-5, 3600, ScopeProviderCatalog)
	floor := []ContextObservation{{Limits: ContextLimits{InputTokens: 131072}, CheckedAt: now0 - 3, ExpiresAt: now0 + 3600}}
	m := meta(t, MergeObservedContext(unknown, floor, now0))
	if intOf(m, "verified_context_window") != 131072 || m.Has("context_window") {
		t.Errorf("floor never becomes the window: %s", m.Bytes())
	}
	if s, _ := m.Str("status"); s != "observed_floor" {
		t.Error(s)
	}
	exact := []ContextObservation{{Limits: ContextLimits{ContextWindow: 8192}, CheckedAt: now0 - 3, ExpiresAt: now0 + 3600}}
	if m = meta(t, MergeObservedContext(unknown, exact, now0)); intOf(m, "context_window") != 8192 {
		t.Error(m.Bytes())
	}
	if s, _ := m.Str("status"); s != "probe_verified" {
		t.Error(s)
	}
	// Published wins; probe provenance attached; discovery aliases are never changed by a probe.
	merged := MergeObservedContext(published, append(floor, exact...), now0)
	pm := meta(t, merged)
	if intOf(pm, "context_window") != 1000000 {
		t.Errorf("published overridden: %s", pm.Bytes())
	}
	probe, _ := pm.Obj("probe")
	if intOf(probe, "verified_context_window") != 131072 || intOf(probe, "observed_context_window") != 8192 {
		t.Errorf("probe: %s", probe.Bytes())
	}
	if d := DiscoveryLimits(merged, now0); intOf(d, "context_window") != 1000000 || intOf(d, "context_length") != 1000000 {
		t.Errorf("discovery aliases %s", d.Bytes())
	}
	// Floor-only without a published window: aliases stay absent.
	if d := DiscoveryLimits(MergeObservedContext(unknown, floor, now0), now0); d.Has("context_window") || d.Has("context_length") {
		t.Errorf("floor leaked into aliases: %s", d.Bytes())
	}
	// Expired / invalid observations are ignored.
	bad := []ContextObservation{{Limits: ContextLimits{ContextWindow: 8192}, CheckedAt: 1, ExpiresAt: 2}, {Limits: ContextLimits{}, CheckedAt: now0, ExpiresAt: now0 + 10}}
	if got := MergeObservedContext(unknown, bad, now0); encObj(t, got) != encObj(t, unknown) {
		t.Errorf("ignored observations changed the entry: %s", got.Bytes())
	}
}
