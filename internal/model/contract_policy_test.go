// Parity: common/model/contracts.py; common/model/central_client.py:152-236; nvidia-python/src/main.py:1636-1777; nous/src/main.py:703-770 | MODEL-037, MODEL-040, MODEL-045, CONTRACT-010
package model

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestC_MODEL_037_sanitize_error_detail_redaction_rules(t *testing.T) {
	// The reference unit tests.
	text := SanitizeErrorValue(json.RawMessage(`{
		"status": 404,
		"detail": "Function not found for account acct",
		"authorization": "Bearer super-secret-token",
		"api_key": "nvapi-secret",
		"messages": [{"role": "user", "content": "private prompt"}]}`), DefaultDetailChars)
	for _, leak := range []string{"super-secret-token", "nvapi-secret", "private prompt", "account acct"} {
		if strings.Contains(text, leak) {
			t.Errorf("leaked %q in %s", leak, text)
		}
	}
	if !strings.Contains(text, "Function not found for account [REDACTED]") {
		t.Errorf("account label must be kept: %s", text)
	}
	bounded := SanitizeErrorValue(json.RawMessage(`{"detail": "`+strings.Repeat("x", 10000)+`"}`), 128)
	if runeLen(bounded) > 128 || runeLen(bounded) != 128 {
		t.Errorf("len = %d", runeLen(bounded))
	}

	cases := []struct{ in, want string }{
		// non-JSON text: redacted and returned as a JSON string
		{"Function not found for account acct", `"Function not found for account [REDACTED]"`},
		{"Bearer abc.def-1 and bearer\tzz", `"Bearer [REDACTED] and bearer\t[REDACTED]"`},
		{"keys nvapi-abc sk_live-1 ghp_xyz github_pat_a_b", `"keys nvapi-[REDACTED] sk_[REDACTED] ghp_[REDACTED] github_pat_[REDACTED]"`},
		{"tenant=\"tenant-9\" project 'p-777'", `"tenant=\"[REDACTED]\" project '[REDACTED]'"`},
		{"FUNCTION 'abcdef' and function id \"zzz\"", `"FUNCTION '[REDACTED]' and function id \"[REDACTED]\""`},
		{"xaccount acct-1 and accounts abc", `"xaccount acct-1 and accounts abc"`}, // \b is Unicode aware
		{"account ab", `"account ab"`}, // identifier needs 3..128 chars
		// JSON: top-level allow-list, sensitive keys at any level (the key "message" itself matches messages?), lists cut to 32, NaN/Inf -> null
		{`{"status": 1, "extra": 2, "detail": "d", "nested_ok": 1}`, `{"status": 1, "extra": "[REDACTED]", "detail": "d", "nested_ok": "[REDACTED]"}`},
		{`{"error": {"message": "m", "Content": "c", "extra": 3, "input_tokens": 9}}`, `{"error": {"message": "[REDACTED]", "Content": "[REDACTED]", "extra": 3, "input_tokens": "[REDACTED]"}}`},
		{`{"detail": NaN, "code": Infinity, "type": -Infinity, "message": 1e999}`, `{"detail": null, "code": null, "type": null, "message": "[REDACTED]"}`},
		{`{"detail": [1,2,3]}`, `{"detail": [1, 2, 3]}`},
		{`[{"a": "account abc"}]`, `[{"a": "account [REDACTED]"}]`}, // list at top level: children are not top-level dicts
		{`"account abc"`, `"account [REDACTED]"`},
		{`123`, `123`},
		{`null`, `null`},
		{`{"a": 1} trailing`, `"{\"a\": 1} trailing"`}, // invalid JSON -> text path
	}
	for _, c := range cases {
		if got := SanitizeErrorDetail(c.in, DefaultDetailChars); got != c.want {
			t.Errorf("SanitizeErrorDetail(%q)\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	// 40 elements -> 32.
	var parts []string
	for i := 0; i < 40; i++ {
		parts = append(parts, strconv.Itoa(i))
	}
	got := SanitizeErrorDetail(`{"detail": [`+strings.Join(parts, ",")+`]}`, DefaultDetailChars)
	if strings.Count(got, ",") != 31 {
		t.Errorf("list not truncated to 32: %s", got)
	}
	// Strings are cut to 4000 characters before redaction; output never exceeds max_chars.
	long := SanitizeErrorDetail(`{"detail": "`+strings.Repeat("é", 5000)+`"}`, 4000)
	if runeLen(long) != 4000 {
		t.Errorf("len %d", runeLen(long))
	}
	for _, m := range []int{0, 1, 40, 128} {
		if got := SanitizeErrorDetail(`{"detail": "`+strings.Repeat("a", 500)+`"}`, m); runeLen(got) > m {
			t.Errorf("max %d -> %d", m, runeLen(got))
		}
	}
	// Python slices from the end for a negative bound.
	if got := SanitizeErrorDetail(`"abcdef"`, -1); got != `"abcdef` {
		t.Errorf("%q", got)
	}
	if SanitizeErrorValue(nil, 100) != "null" {
		t.Error("nil payload")
	}
	// The reference-recorded vectors (1900+ generated inputs) are asserted in TestVectors_sanitize_error_detail.
}

func TestC_MODEL_040_local_resolution_never_touches_the_network_or_store(t *testing.T) {
	// 1. The package has no network client at all: static import scan of every non-test file.
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for _, imp := range af.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if path == "net" || strings.HasPrefix(path, "net/") || path == "os/exec" || strings.Contains(path, "regclient") {
				t.Errorf("%s imports %s: the model plane must be local-only", f, path)
			}
		}
	}
	if scanned < 10 {
		t.Fatalf("scanned %d files", scanned)
	}

	// 2. A failing persister (the DB is the only external dependency) never changes resolution or call plans:
	//    reads come from the snapshot, loads happen once at construction.
	ps := newFakePersister()
	l := mustLocal(t, "nous", Options{Persister: ps})
	ps.failSave = true
	ps.failLoad = true
	if _, err := l.RegisterCatalog(entries(t, `"vendor/m"`), "r"); err == nil {
		t.Error("save failure must be reported to the writer")
	}
	for i := 0; i < 3; i++ {
		plan, err := l.CallPlan("vendor/m", "openai_responses", nil)
		if err != nil || plan.Model.ProviderModelID != "vendor/m" || plan.Path != "/v1/responses" {
			t.Fatalf("plan: %+v %v", plan, err)
		}
	}
	if _, gerr := l.Guard("vendor/m", "openai_chat"); gerr != nil {
		t.Errorf("guard: %v", gerr)
	}
	// ...and the profile written in memory before the failed save is served.
	if _, ok := l.Profile("nous/vendor/m"); !ok {
		t.Error("in-memory snapshot must hold the registration")
	}
	// A load failure at construction is reported rather than silently ignored.
	if _, err := NewLocal("nous", Options{Persister: ps}); err == nil {
		t.Error("load failure swallowed")
	}

	// 3. The only outbound shapes are the two write-only sink payloads, with sanitised details.
	o := NewObservation("nvidia", "provider/model-a", CredentialFingerprint("k"), StateAccountUnavailable, 404, "NOT_DEPLOYED",
		`{"detail": "Function not found for account acct", "authorization": "Bearer s3cret"}`, "https://integrate.api.nvidia.com/v1/chat/completions")
	got := string(o.Payload().Bytes())
	if strings.Contains(got, "s3cret") || strings.Contains(got, "account acct") {
		t.Errorf("observation leaked: %s", got)
	}
	if o.CanonicalModelID != "nvidia/provider/model-a" || o.State != "account_unavailable" || o.HTTPStatus != 404 {
		t.Errorf("%+v", o)
	}
	if got := strings.Join(o.Payload().Keys(), ","); got != "provider,canonical_model_id,account_scope_hash,state,http_status,reason_code,reason_detail,endpoint" {
		t.Errorf("observation payload keys: %s", got)
	}
	if NewObservation("nvidia", "nvidia/x", "h", "unknown", 0, "", "", "").CanonicalModelID != "nvidia/x" {
		t.Error("prefix must not be doubled")
	}
	cp := CatalogPayload("nvidia", []interface{}{"a", obj(t, `{"id":"b"}`)}, "runtime-catalog")
	if string(cp.Bytes()) != `{"provider":"nvidia","models":["a",{"id":"b"}],"revision":"runtime-catalog"}` {
		t.Errorf("%s", cp.Bytes())
	}
	// validate_observation (the boundary used by both sides).
	if _, err := ValidateObservation("../model", "account", "available", "OK", "", ""); err == nil {
		t.Error("invalid model id accepted")
	}
	if _, err := ValidateObservation("provider/model", "account", "invented", "", "", ""); err == nil || err.Error() != "unknown model state: invented" {
		t.Errorf("%v", err)
	}
	v, err := ValidateObservation("provider/model", "", "mixed", strings.Repeat("c", 300), strings.Repeat("d", 5000), strings.Repeat("e", 600))
	if err != nil || v.AccountScope != "unknown" || runeLen(v.ReasonCode) != 256 || runeLen(v.ReasonDetail) != 4000 || runeLen(v.Endpoint) != 512 {
		t.Errorf("%+v %v", v, err)
	}
	if v, _ := ValidateObservation("m", "  ", "", "", "", ""); v.AccountScope != "unknown" || v.State != "unknown" {
		t.Errorf("%+v", v)
	}
}

func TestC_MODEL_045_dynamic_alias_binding_is_operator_seeded_only(t *testing.T) {
	nvidiaNames := strings.Fields(`haiku sonnet opus claude-haiku claude-sonnet claude-opus claude-3-5-haiku claude-3-5-sonnet claude-3-opus
		claude-3-haiku claude-3-sonnet claude-3-5-haiku-latest claude-3-5-sonnet-latest claude-3-5-haiku-20241022 claude-3-5-sonnet-20241022
		claude-haiku-4-5 claude-sonnet-4-5 claude-opus-4-5 claude-haiku-4-5-latest claude-sonnet-4-5-latest claude-opus-4-5-latest
		claude-sonnet-4 claude-opus-4 claude-haiku-4 claude-sonnet-4-6 claude-opus-4-6 claude-opus-4-1 claude-opus-4-8
		claude-sonnet-4-20250514 claude-opus-4-20250514 claude-haiku-4-20250514`)
	nousNames := strings.Fields(`sonnet opus haiku claude-sonnet-4-20250514 claude-opus-4-20250514 claude-haiku-4-20250514
		claude-sonnet-4-6 claude-opus-4-8 claude-haiku-4-5 claude-3-5-sonnet-20241022 claude-3-5-haiku-20241022
		claude-sonnet-4 claude-opus-4 claude-haiku-4 claude-sonnet claude-opus claude-haiku`)
	if len(AliasNames("nvidia")) != 31 || len(AliasNames("nous")) != 17 || len(AliasNames("openrouter")) != 0 {
		t.Fatalf("sizes %d %d %d", len(AliasNames("nvidia")), len(AliasNames("nous")), len(AliasNames("openrouter")))
	}
	nv, nous, or := NewDynamicAliases("nvidia"), NewDynamicAliases("nous"), NewDynamicAliases("openrouter")
	for _, n := range nvidiaNames {
		if !nv.IsAliasName(n) || !nv.IsAliasName("  "+strings.ToUpper(n)+" ") {
			t.Errorf("nvidia alias %q", n)
		}
		if got := nv.ResolveModel(n); got != n { // no binding: pass through UNCHANGED, never an invented default
			t.Errorf("unbound nvidia %q -> %q", n, got)
		}
	}
	for _, n := range nousNames {
		if !nous.IsAliasName(n) || nous.ResolveModel(n) != n {
			t.Errorf("nous alias %q", n)
		}
	}
	if or.IsAliasName("sonnet") || or.ResolveModel("sonnet") != "sonnet" || or.Target() != "" {
		t.Error("openrouter has no alias set")
	}
	// Bare claude-* without '/' is an alias name for NVIDIA only.
	if !nv.IsAliasName("claude-anything-new") || nous.IsAliasName("claude-anything-new") || nv.IsAliasName("claude-meta/llama") {
		t.Error("claude-* rule")
	}
	if nv.IsAliasName("") || nv.IsAliasName("meta/llama-3.1-8b-instruct") || nous.IsAliasName("Hermes-3") {
		t.Error("concrete ids are not aliases")
	}

	// Seeding: only the environment (DYNAMIC_ALIAS_TARGET; NVIDIA also ALIAS_DYNAMIC_TARGET).
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	ps := newFakePersister()
	local := mustLocal(t, "nvidia", Options{Persister: ps})
	if seed, ok := nv.Seed(env(map[string]string{"ALIAS_DYNAMIC_TARGET": "  minimaxai/minimax-m3 "})); !ok || seed != "minimaxai/minimax-m3" {
		t.Fatalf("nvidia fallback var: %q %v", seed, ok)
	}
	if err := nv.ApplySeed(env(map[string]string{"DYNAMIC_ALIAS_TARGET": "minimaxai/minimax-m3"}), local); err != nil {
		t.Fatal(err)
	}
	for _, n := range nvidiaNames {
		if got := nv.ResolveModel(n); got != "minimaxai/minimax-m3" {
			t.Errorf("bound %q -> %q", n, got)
		}
		// Also bound in the local registry under (wrapper, nvidia), revision env, source explicit_config.
		ref, err := local.Resolve(n, nil)
		if err != nil || !ref.IsAlias || ref.CanonicalID != "nvidia/minimaxai/minimax-m3" || ref.ResolutionRevision != "env" {
			t.Errorf("registry binding %q: %+v %v", n, ref, err)
		}
	}
	if len(ps.aliases) != 31 {
		t.Errorf("persisted %d bindings", len(ps.aliases))
	}
	for _, b := range ps.aliases {
		if b.Source != "explicit_config" || b.ScopeType != "wrapper" || b.ScopeID != "nvidia" || b.Revision != "env" {
			t.Errorf("%+v", b)
		}
		break
	}
	// Concrete requests never mutate alias state and pass through unchanged (including deprecated ids).
	for _, c := range []string{"meta/llama-3.1-8b-instruct", "nvidia/llama-3.1-nemotron-70b-instruct", "deprecated/old-model"} {
		if got := nv.ResolveModel(c); got != c {
			t.Errorf("concrete %q -> %q", c, got)
		}
	}
	if nv.Target() != "minimaxai/minimax-m3" {
		t.Error("target mutated by a concrete request")
	}
	// A seed that is itself an alias name is ignored; non-forced Set ignores unknown ids and alias names.
	nous2 := NewDynamicAliases("nous")
	if _, ok := nous2.Seed(env(map[string]string{"DYNAMIC_ALIAS_TARGET": "sonnet"})); ok || nous2.Target() != "" {
		t.Error("alias-name seed accepted")
	}
	if _, ok := nous2.Seed(env(map[string]string{"ALIAS_DYNAMIC_TARGET": "x/y"})); ok { // nous reads only DYNAMIC_ALIAS_TARGET
		t.Error("nous honours ALIAS_DYNAMIC_TARGET")
	}
	if nous2.Set("unknown/model", false) || nous2.Set("", true) || nous2.Set("opus", true) || nous2.Set("   ", true) || nous2.Target() != "" {
		t.Error("Set guards")
	}
	nous2.SetCatalogIDs([]string{"hermes/known", "opus", ""})
	if !nous2.Set("hermes/known", false) || nous2.Target() != "hermes/known" {
		t.Error("known id must bind")
	}
	if nous2.ResolveModel("Claude-Sonnet-4") != "hermes/known" || nous2.ResolveModel("hermes/known") != "hermes/known" {
		t.Error("nous resolve")
	}
	// Discovery reverse map claude-<org>-<name> -> <org>/<name> (NVIDIA, built from the catalog).
	nv2 := NewDynamicAliases("nvidia")
	nv2.SetCatalogIDs([]string{"meta/llama-3.1-8b-instruct", "claude-fake/x", "haiku"})
	if DiscoveryAlias("meta/llama-3.1-8b-instruct") != "claude-meta-llama-3.1-8b-instruct" {
		t.Error(DiscoveryAlias("meta/llama-3.1-8b-instruct"))
	}
	if got := nv2.ResolveModel("claude-meta-llama-3.1-8b-instruct"); got != "meta/llama-3.1-8b-instruct" {
		t.Errorf("discovery reverse: %q", got)
	}
	if got := nv2.ResolveModel("claude-unmapped-model"); got != "claude-unmapped-model" {
		t.Errorf("unmapped claude-*: %q", got)
	}
	if nv2.Set("never/in-catalog", false) || !nv2.Set("meta/llama-3.1-8b-instruct", false) {
		t.Error("non-forced set must require a known id")
	}
	if nv2.ResolveModel("") != "" {
		t.Error("empty")
	}
}

func TestC_MODEL_045_no_fallback_or_last_request_wins_markers_in_sources(t *testing.T) {
	forbidden := []string{"MODEL_FALLBACK_ENABLED", "_build_fallback_candidates", "select_fallback_model", "select_alternative_model",
		"set_dynamic_alias_target(m)", "MODEL_FALLBACK_MAX_HOPS", "No candidate models available"}
	root := filepath.Join("..", "..", "internal")
	_ = root
	var offenders []string
	err := filepath.Walk(filepath.Join("..", "..", "internal"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for _, f := range forbidden {
			if strings.Contains(string(b), f) {
				offenders = append(offenders, path+": "+f)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Errorf("model fallback / alias-mutation markers present: %v", offenders)
	}
}

func TestC_CONTRACT_010_transparent_model_choice_and_dynamic_aliases(t *testing.T) {
	l := mustLocal(t, "nous", Options{})
	// The exact requested id is the plan's model on every call (what each key retry will send).
	first, err := l.CallPlan("vendor/Exact-Model[8k]", "openai_chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		again, _ := l.CallPlan("vendor/Exact-Model[8k]", "openai_chat", nil)
		if again.Model != first.Model || again.Path != first.Path || again.AdapterName != first.AdapterName {
			t.Fatalf("plan changed between attempts: %+v vs %+v", again, first)
		}
	}
	if first.Model.ProviderModelID != "vendor/Exact-Model[8k]" || first.Model.IsAlias || first.ModelSubstitutionAllowed() {
		t.Errorf("%+v", first)
	}
	// Guard: concrete ids pass; empty ids are not checked.
	if plan, gerr := l.Guard("  vendor/Exact-Model[8k] ", "openai_chat"); gerr != nil || plan == nil {
		t.Errorf("%v", gerr)
	}
	if plan, gerr := l.Guard("   ", "openai_chat"); plan != nil || gerr != nil {
		t.Error("empty model id is not guarded")
	}
	// MODEL_CALL_PLAN_INVALID (400): unsupported surface, invalid profile.
	_, gerr := l.Guard("vendor/m", "bogus_surface")
	if gerr == nil || gerr.Status != 400 || gerr.Code != "MODEL_CALL_PLAN_INVALID" || gerr.Type != "invalid_request_error" ||
		gerr.Message != "model nous/vendor/m does not support client surface bogus_surface" {
		t.Errorf("%+v", gerr)
	}
	bad := NewModelProfile("nous/bad", "nous", "bad")
	bad.Protocols = []ProtocolProfile{NewProtocol("openai_chat", "", "/x", "a")}
	if err := l.RegisterProfile(bad, false); err != nil {
		t.Fatal(err)
	}
	if _, gerr = l.Guard("bad", "openai_chat"); gerr == nil || gerr.Status != 400 || gerr.Message != "model nous/bad has no upstream surface" {
		t.Errorf("%+v", gerr)
	}
	// MODEL_ID_MUTATION (500): resolution changed the identity (alias bound in the registry but the request was not
	// resolved first), never silently accepted.
	if err := l.BindExplicitAliases("hermes/target", []string{"sonnet"}, "wrapper", "nous", "env"); err != nil {
		t.Fatal(err)
	}
	_, gerr = l.Guard("sonnet", "openai_chat")
	if gerr == nil || gerr.Status != 500 || gerr.Code != "MODEL_ID_MUTATION" || gerr.Type != "server_error" ||
		gerr.Message != "Model identity changed during call-plan resolution" {
		t.Errorf("%+v", gerr)
	}
	// After the wrapper resolves the alias with its dynamic target, the call is exact and passes the guard.
	dyn := NewDynamicAliases("nous")
	dyn.Set("hermes/target", true)
	resolved := dyn.ResolveModel("sonnet")
	if resolved != "hermes/target" {
		t.Fatal(resolved)
	}
	plan, gerr := l.Guard(resolved, "openai_chat")
	if gerr != nil || plan.Model.ProviderModelID != "hermes/target" {
		t.Errorf("%+v %v", plan, gerr)
	}
	// SameProviderModelID is representation safe.
	for _, c := range []struct {
		a, b string
		want bool
	}{{"provider/m", "nous/provider/m", true}, {"nous/provider/m", "provider/m", true}, {"provider/m", "provider/n", false}, {" a ", "a", true},
		{"nous/nous/a", "nous/a", false}, {"nous/a", "NOUS/a", false}} {
		if SameProviderModelID("nous", c.a, c.b) != c.want {
			t.Errorf("SameProviderModelID(%q,%q) != %v", c.a, c.b, c.want)
		}
	}
	// The deprecated-model 410 and retired 404 envelopes are surface behaviour (WP19/WP16); the model plane never
	// maps an id to a different one: BuildCallPlan carries the requested id through unchanged.
	for _, id := range []string{"deprecated/old-model", "retired/model"} {
		p, err := l.CallPlan(id, "openai_chat", nil)
		if err != nil || p.Model.ProviderModelID != id {
			t.Errorf("%s: %+v %v", id, p, err)
		}
	}
}

func TestSnapshot_stability_and_concurrent_resolve_ingest_under_race(t *testing.T) {
	ps := newFakePersister()
	l := mustLocal(t, "openrouter", Options{Persister: ps})
	before := l.Snapshot()
	if _, err := l.RegisterCatalog(entries(t, `{"id": "a/m1", "context_length": 100}`), "r1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := before.Profile("openrouter/a/m1"); ok {
		t.Error("an old snapshot must not see later registrations")
	}
	held := l.Snapshot()
	if _, err := l.RegisterCatalog(entries(t, `{"id": "a/m1", "context_length": 200}`), "r2"); err != nil {
		t.Fatal(err)
	}
	if p, _ := held.Profile("openrouter/a/m1"); *p.Limits.ContextWindow != 100 || p.CatalogRevision != "r1" {
		t.Errorf("held snapshot changed: %+v", p)
	}

	var wg, readers sync.WaitGroup
	stop := make(chan struct{})
	errs := make(chan error, 64)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 150; i++ {
				id := "vendor/model-" + strconv.Itoa(w) + "-" + strconv.Itoa(i%10)
				if _, err := l.RegisterCatalog(entries(t, `{"id": "`+id+`", "context_length": `+strconv.Itoa(i+1)+`}`), "r"+strconv.Itoa(i)); err != nil {
					errs <- err
					return
				}
				if i%25 == 0 {
					if err := l.BindAlias(AliasBinding{ScopeType: "client", ScopeID: "c" + strconv.Itoa(w), Alias: "Alias" + strconv.Itoa(i), CanonicalTarget: "openrouter/" + id}); err != nil {
						errs <- err
						return
					}
				}
			}
		}(w)
	}
	for r := 0; r < 8; r++ {
		readers.Add(1)
		go func(r int) {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ref, err := l.Resolve("vendor/model-0-1", nil)
				if err != nil || ref.ProviderModelID != "vendor/model-0-1" || ref.IsAlias {
					errs <- err
					return
				}
				if _, err := l.CallPlan("any/unknown", "openai_chat", []Scope{{"client", "c1"}}); err != nil {
					errs <- err
					return
				}
				_ = l.Profiles()
			}
		}(r)
	}
	wg.Wait()
	close(stop)
	readers.Wait()
	select {
	case err := <-errs:
		t.Fatalf("worker error: %v", err)
	default:
	}
	if n := len(l.Profiles()); n != 41 {
		t.Errorf("profiles = %d", n)
	}
	// Everything registered was persisted and reloads into an equal registry.
	l2 := mustLocal(t, "openrouter", Options{Persister: ps})
	if len(l2.Profiles()) != 41 || len(l2.Aliases()) != len(l.Aliases()) {
		t.Errorf("reload: %d profiles, %d aliases", len(l2.Profiles()), len(l2.Aliases()))
	}
}
