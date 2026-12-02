// Parity: dashboard/app.py:34-40,63-125,156-196,385-413,502-561,600-602 | DASHBOARD-014, DASHBOARD-015, DASHBOARD-016, DASHBOARD-017, DASHBOARD-018, DASHBOARD-022, DASHBOARD-025

package dashboardd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// orderedKeys returns the member names of a JSON object in document order.
func orderedKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %.80s", raw)
	}
	var keys []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func rawMember(t *testing.T, raw []byte, key string) json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m[key]
}

func parseCounters(t *testing.T, health, stats string) counterSet {
	t.Helper()
	return counterSet(mergeCounters(safeNumbers(parseBody([]byte(health))), safeNumbers(parseBody([]byte(stats)))))
}

func countersMap(t *testing.T, c counterSet) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(countersJSON(c), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestC_DASHBOARD_014_counters_projection_and_merge_precedence(t *testing.T) {
	// Reference vector (tests/test_unified_dashboard.py::test_numeric_projection...): booleans, non-finite values and
	// secret-named values are excluded; the metrics and key_pool containers contribute allow-listed numbers.
	body := `{"keys": true, "available": Infinity, "total_requests": 9, "metrics": {"total_tokens": 12, "secret": "bad"},` +
		` "key_pool": {"total_keys": 3, "available_keys": 2, "api_key": "bad"}}`
	got := countersMap(t, parseCounters(t, "{}", body))
	want := map[string]any{"total_requests": float64(9), "total_tokens": float64(12), "total_keys": float64(3), "available_keys": float64(2)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("safe_numbers = %v, want %v", got, want)
	}

	// Container precedence inside one body: body < metrics < summary < totals < key_pool (the later container wins).
	prec := `{"requests": 1, "metrics": {"requests": 2}, "summary": {"requests": 3}, "totals": {"requests": 4}, "key_pool": {"requests": 5}}`
	if got := countersMap(t, parseCounters(t, "{}", prec)); got["requests"] != float64(5) {
		t.Fatalf("container precedence: %v", got)
	}
	if got := countersMap(t, parseCounters(t, "{}", `{"requests": 1, "metrics": {"requests": 2}, "summary": {"requests": 3}, "totals": {"requests": 4}}`)); got["requests"] != float64(4) {
		t.Fatalf("totals over summary: %v", got)
	}
	// Stats overlays health.
	if got := countersMap(t, parseCounters(t, `{"requests": 1, "errors": 7}`, `{"requests": 2}`)); got["requests"] != float64(2) || got["errors"] != float64(7) {
		t.Fatalf("stats over health: %v", got)
	}
	// Value table: only int/float, not bool, finite.
	vals := map[string]bool{`1`: true, `0`: true, `-4`: true, `2.5`: true, `1e3`: true, `true`: false, `false`: false, `null`: false, `"7"`: false,
		`[1]`: false, `{"a":1}`: false, `NaN`: false, `Infinity`: false, `-Infinity`: false, `1e999`: false}
	for v, ok := range vals {
		c := parseCounters(t, fmt.Sprintf(`{"total_requests": %s}`, v), "{}")
		if _, has := c["total_requests"]; has != ok {
			t.Errorf("value %s: kept=%v want %v", v, has, ok)
		}
	}
	// Non-dict bodies and non-dict containers yield nothing; keys outside the allow-list are never copied.
	for _, b := range []string{`[1,2]`, `42`, `"x"`, `null`, ``, `<html>`} {
		if c := parseCounters(t, b, b); len(c) != 0 {
			t.Errorf("body %q produced %v", b, c)
		}
	}
	if c := parseCounters(t, `{"metrics": 5, "summary": [1], "totals": "x", "key_pool": null, "unknown_counter": 1, "secret": 2}`, "{}"); len(c) != 0 {
		t.Errorf("containers/unknown: %v", c)
	}
	for _, k := range numericFields {
		if c := parseCounters(t, fmt.Sprintf(`{%q: 1}`, k), "{}"); len(c) != 1 {
			t.Errorf("allow-listed %s not copied", k)
		}
	}
	if len(numericFields) != 27 {
		t.Fatalf("allow-list size %d, want 27", len(numericFields))
	}
	// Big integers survive exactly.
	if got := countersJSON(parseCounters(t, `{"total_tokens": 12345678901234567890}`, "{}")); string(got) != `{"total_tokens":12345678901234567890}` {
		t.Fatalf("big int: %s", got)
	}
}

func TestC_DASHBOARD_015_key_summary_including_the_openrouter_quirk(t *testing.T) {
	summ := func(health, stats string) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(keySummary(parseCounters(t, health, stats)), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	cases := []struct {
		name                  string
		health, stats         string
		total, avail, blocked any
	}{
		{"nvidia health keys/available", `{"status":"ok","keys":3,"available":2}`, `{}`, 3.0, 2.0, 1.0},
		{"nvidia stats key_pool", `{"status":"ok"}`, `{"key_pool":{"total_keys":4,"available_keys":1}}`, 4.0, 1.0, 3.0},
		{"nous keys_loaded", `{}`, `{"key_pool":{"keys_loaded":5,"available":5}}`, 5.0, 5.0, 0.0},
		{"total chain prefers keys", `{"keys":2,"total_keys":9,"keys_loaded":8}`, `{"available":1,"available_keys":0}`, 2.0, 1.0, 1.0},
		{"total chain total_keys over keys_loaded", `{"total_keys":9,"keys_loaded":8}`, `{"available_keys":6}`, 9.0, 6.0, 3.0},
		// OpenRouter /health exposes keys = AVAILABLE count: the dashboard reports total == available and blocked == 0
		// even though /stats.key_pool.total_keys exists (keys beats total_keys in the chain).
		{"openrouter quirk", `{"status":"ok","keys":2}`, `{"key_pool":{"total_keys":5,"available_keys":2}}`, 2.0, 2.0, 0.0},
		{"only total", `{"keys":4}`, `{}`, 4.0, nil, nil},
		{"only available", `{"available":4}`, `{}`, nil, 4.0, nil},
		{"floats", `{"keys":3.5,"available":1}`, `{}`, 3.5, 1.0, 2.5},
		{"nothing", `{}`, `{}`, nil, nil, nil},
		{"bool ignored", `{"keys":true,"available":true}`, `{}`, nil, nil, nil},
	}
	for _, c := range cases {
		m := summ(c.health, c.stats)
		if m["labels_redacted"] != true || len(m) != 4 {
			t.Errorf("%s: %v", c.name, m)
		}
		if m["total"] != c.total || m["available"] != c.avail || m["blocked"] != c.blocked {
			t.Errorf("%s: %v, want total=%v available=%v blocked=%v", c.name, m, c.total, c.avail, c.blocked)
		}
	}
	// End to end with wrapper fixtures; the order is total, available, blocked, labels_redacted.
	w := map[string]any{"openrouter": map[string]any{"status": "production", "port": 19831, "upstream": "OpenRouter"}}
	e := newEnv(t, w, nil)
	e.net.body(19831, "/health", 200, map[string]any{"status": "ok", "keys": 2})
	e.net.body(19831, "/stats", 200, map[string]any{"key_pool": map[string]any{"total_keys": 5, "available_keys": 2, "api_key": "PRIVATE_TOKEN"}})
	r := e.get("/api/status")
	cardRaw := cardRawOf(t, r.Body, "openrouter")
	ks := rawMember(t, cardRaw, "key_summary")
	if string(ks) != `{"total":2,"available":2,"blocked":0,"labels_redacted":true}` {
		t.Fatalf("key_summary = %s", ks)
	}
	if strings.Contains(r.text(), "PRIVATE_TOKEN") {
		t.Fatal("key_pool.api_key leaked")
	}
}

func cardRawOf(t *testing.T, status []byte, name string) []byte {
	t.Helper()
	var doc struct {
		Wrappers []json.RawMessage `json:"wrappers"`
	}
	if err := json.Unmarshal(status, &doc); err != nil {
		t.Fatal(err)
	}
	for _, w := range doc.Wrappers {
		if string(rawMember(t, w, "name")) == `"`+name+`"` {
			return w
		}
	}
	t.Fatalf("no card %s", name)
	return nil
}

func TestC_DASHBOARD_016_free_only_policy_table(t *testing.T) {
	type c struct {
		name     string
		wrapper  string
		upstream any
		health   any
		ready    any
		stats    any
		want     string
	}
	nv := `{"free_only":true,"mode":"provider_inherent_free","source":"NVIDIA NIM wrapper contract"}`
	free := func(mode string) string {
		return `{"free_only":true,"mode":"` + mode + `","source":"live wrapper policy"}`
	}
	paid := `{"free_only":false,"mode":"paid_and_free_allowed","source":"live wrapper policy"}`
	unk := `{"free_only":null,"mode":"not_reported","source":"wrapper did not report policy"}`
	fo := func(v any) map[string]any { return map[string]any{"free_only": v} }
	cases := []c{
		{"nvidia by name", "nvidia-python", "x", fo(false), nil, nil, nv},
		{"nvidia by upstream", "other", "NVIDIA NIM", fo(false), nil, nil, nv},
		{"nvidia upstream case", "other", "nvidia nim", nil, nil, nil, nv},
		{"openrouter true", "openrouter", "OpenRouter", fo(true), nil, nil, free("provider_free_suffix_only")},
		{"nous true", "nous", "Nous", fo(true), nil, nil, free("free_suffix_or_allowlist")},
		{"false", "nous", "Nous", fo(false), nil, nil, paid},
		{"not reported", "nous", "Nous", map[string]any{"status": "ok"}, nil, nil, unk},
		{"health first", "nous", "Nous", fo(false), fo(true), fo(true), paid},
		{"ready when health silent", "nous", "Nous", nil, fo(true), fo(false), free("free_suffix_or_allowlist")},
		{"stats last", "nous", "Nous", nil, nil, fo(false), paid},
		{"non-bool skipped", "nous", "Nous", fo("true"), fo(1), fo(false), paid},
		{"non-bool only", "nous", "Nous", fo("yes"), nil, nil, unk},
		{"non-dict body skipped", "nous", "Nous", []any{map[string]any{"free_only": true}}, nil, fo(true), free("free_suffix_or_allowlist")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := map[string]any{"status": "production", "port": 19841}
			if tc.upstream != nil {
				entry["upstream"] = tc.upstream
			}
			e := newEnv(t, map[string]any{tc.wrapper: entry}, nil)
			if tc.health != nil {
				e.net.body(19841, "/health", 200, tc.health)
			}
			if tc.ready != nil {
				e.net.body(19841, "/ready", 200, tc.ready)
			}
			if tc.stats != nil {
				e.net.body(19841, "/stats", 200, tc.stats)
			}
			r := e.get("/api/status")
			cr := cardRawOf(t, r.Body, tc.wrapper)
			if got := string(rawMember(t, cr, "model_policy")); got != tc.want {
				t.Fatalf("model_policy = %s, want %s", got, tc.want)
			}
			var pol map[string]any
			_ = json.Unmarshal([]byte(tc.want), &pol)
			var cd map[string]any
			_ = json.Unmarshal(cr, &cd)
			if cd["free_only"] != pol["free_only"] || cd["free_policy"] != pol["mode"] {
				t.Fatalf("top-level mirror: free_only=%v free_policy=%v", cd["free_only"], cd["free_policy"])
			}
		})
	}
}

func TestC_DASHBOARD_017_active_wrapper_status_object_exact_field_set(t *testing.T) {
	w := fixtureWrappers()
	w["alpha"] = map[string]any{"status": "production", "port": 19811, "upstream": "Alpha", "dashboard_stream": "native_sse", "service_kind": "provider",
		"client_qualification": map[string]any{"verified_model": "fake-model", "verified_clients": []string{"c1"}}}
	w["beta"] = map[string]any{"status": "production", "port": 19812, "client_qualification": "not-a-dict"}
	e := newEnv(t, w, nil)
	healthyWrapper(e.net, 19811)
	e.net.body(19811, "/metrics/models", 200, map[string]any{"models": []any{"u"}})
	e.net.body(19811, "/metrics/activity", 200, map[string]any{"rows": []any{1}})
	e.net.body(19811, "/metrics/chart/hourly", 200, map[string]any{"data": []any{1, 2}})
	e.net.body(19812, "/health", 401, map[string]any{"error": "no"})
	r := e.get("/api/status")
	alphaRaw := cardRawOf(t, r.Body, "alpha")
	want := []string{"name", "upstream", "port", "lifecycle", "status", "reachable", "health_http_status", "ready_http_status", "ready",
		"readiness", "counters", "key_summary", "free_only", "free_policy", "model_policy", "models_count", "capabilities_count",
		"endpoint_status", "auth_required", "realtime", "service_kind", "verified_model", "dashboard_available", "telemetry"}
	if got := orderedKeys(t, alphaRaw); !equalStrings(got, want) {
		t.Fatalf("alpha keys (%d) = %v", len(got), got)
	}
	tel := rawMember(t, alphaRaw, "telemetry")
	if got := orderedKeys(t, tel); !equalStrings(got, []string{"health", "ready", "stats", "models", "capabilities", "usage", "activity", "chart_hourly"}) {
		t.Fatalf("telemetry keys = %v", got)
	}
	var a map[string]any
	_ = json.Unmarshal(alphaRaw, &a)
	for k, v := range map[string]any{"name": "alpha", "upstream": "Alpha", "port": 19811.0, "lifecycle": "production", "status": "online",
		"reachable": true, "health_http_status": 200.0, "ready_http_status": 200.0, "ready": true, "readiness": "ready", "models_count": 2.0,
		"capabilities_count": 1.0, "auth_required": false, "realtime": "native_sse", "service_kind": "provider", "verified_model": "fake-model",
		"dashboard_available": false} {
		if a[k] != v {
			t.Errorf("alpha.%s = %#v, want %#v", k, a[k], v)
		}
	}
	if _, has := a["verified_clients"]; has {
		t.Error("verified_clients must not be copied")
	}
	at := a["telemetry"].(map[string]any)
	if len(at["models"].([]any)) != 2 || len(at["capabilities"].([]any)) != 1 {
		t.Fatalf("telemetry collections: %v", at)
	}
	if u := at["usage"].(map[string]any)["models"]; !reflect.DeepEqual(u, []any{"u"}) {
		t.Fatalf("telemetry.usage = %v", at["usage"])
	}
	if c := a["counters"].(map[string]any); c["keys"] != 2.0 || c["total_tokens"] != 12.0 {
		t.Fatalf("counters = %v", c)
	}
	// Defaults and protection: beta has no upstream/dashboard_stream/service_kind, a non-dict qualification, health 401.
	betaRaw := cardRawOf(t, r.Body, "beta")
	if got := orderedKeys(t, betaRaw); !equalStrings(got, want) {
		t.Fatalf("beta keys = %v", got)
	}
	var b map[string]any
	_ = json.Unmarshal(betaRaw, &b)
	if b["upstream"] != "beta" || b["realtime"] != "polling" || b["service_kind"] != nil || b["verified_model"] != nil ||
		b["status"] != "protected" || b["auth_required"] != true || b["lifecycle"] != "production" {
		t.Fatalf("beta = %.500v", b)
	}
	if string(rawMember(t, betaRaw, "models_count")) != "null" || string(rawMember(t, betaRaw, "capabilities_count")) != "null" {
		t.Fatal("counts must be null when no list was returned")
	}
	// auth_required: any endpoint code in (401, 403), including the /metrics fallback code.
	e2 := newEnv(t, map[string]any{"alpha": map[string]any{"status": "production", "port": 19811}}, nil)
	e2.net.body(19811, "/health", 200, map[string]any{})
	e2.net.body(19811, "/stats", 404, map[string]any{})
	e2.net.body(19811, "/metrics", 403, map[string]any{})
	if c := findCard(t, e2.status(), "alpha"); c["auth_required"] != true {
		t.Fatalf("auth_required with /metrics 403 = %v", c["auth_required"])
	}
	e3 := newEnv(t, map[string]any{"alpha": map[string]any{"status": "production", "port": 19811}}, nil)
	e3.net.body(19811, "/v1/models", 401, map[string]any{})
	if c := findCard(t, e3.status(), "alpha"); c["auth_required"] != true {
		t.Fatalf("auth_required with models 401 = %v", c["auth_required"])
	}
	// No raw health/stats copies and no key labels anywhere in the card.
	if strings.Contains(string(alphaRaw), "key1") || strings.Contains(string(alphaRaw), `"label"`) {
		t.Fatal("key labels in card")
	}
}

// oraclePublic is an independent implementation of public_json over decoded Go values (limited to objects with at
// most 100 members, whose order is then irrelevant).
func oraclePublic(v any, depth int, parent string) any {
	sensitive := map[string]bool{"token": true, "tokens": true, "live_keys": true, "api_key": true, "api_keys": true, "key_pool": true,
		"authorization": true, "credentials": true, "password": true, "secret": true, "source_root": true, "prompt": true, "messages": true,
		"request_headers": true, "response_headers": true, "error": true, "errors": true, "detail": true, "message": true, "last_error": true,
		"reason_detail": true}
	if depth > 5 {
		return nil
	}
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, item := range x {
			lk := strings.ToLower(k)
			if sensitive[lk] {
				_, isNum := item.(float64)
				_, isStr := item.(string)
				pricing := strings.ToLower(parent) == "pricing" && (lk == "prompt" || lk == "completion" || lk == "input" || lk == "output") && (isNum || isStr)
				counter := (lk == "error" || lk == "errors" || lk == "tokens") && isNum
				if !pricing && !counter {
					continue
				}
			}
			out[k] = oraclePublic(item, depth+1, k)
		}
		return out
	case []any:
		if len(x) > 250 {
			x = x[:250]
		}
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = oraclePublic(item, depth+1, "")
		}
		return out
	case string:
		if utf8.RuneCountInString(x) > 2000 {
			r := []rune(x)
			return string(r[:2000])
		}
		return x
	}
	return v
}

func TestC_DASHBOARD_018_public_json_redaction_and_bounding(t *testing.T) {
	norm := func(raw []byte) any {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("not JSON: %v: %.200s", err, raw)
		}
		return v
	}
	run := func(in string) any { return norm(publicJSON(parseBody([]byte(in)))) }

	// Sensitive names are dropped case-insensitively; everything else is kept.
	in := `{"Token":"a","TOKENS":["b"],"live_keys":[1],"api_key":"x","api_keys":{},"key_pool":{"a":1},"Authorization":"Bearer z","credentials":1,` +
		`"password":"p","secret":"s","source_root":"/r","prompt":"hi","messages":[],"request_headers":{},"response_headers":{},"error":"e","errors":["e"],` +
		`"detail":"d","message":"m","last_error":"l","reason_detail":"r","kept":1,"nested":{"secret":"x","fine":true}}`
	if got, want := run(in), norm([]byte(`{"kept":1,"nested":{"fine":true}}`)); !reflect.DeepEqual(got, want) {
		t.Fatalf("sensitive: %v", got)
	}
	// Numeric exceptions for error/errors/tokens (not for bool, string, null); other names never.
	if got, want := run(`{"error":3,"errors":2.5,"tokens":10,"token":5,"error_x":"e"}`), norm([]byte(`{"error":3,"errors":2.5,"tokens":10,"error_x":"e"}`)); !reflect.DeepEqual(got, want) {
		t.Fatalf("numeric exceptions: %v", got)
	}
	if got := run(`{"error":true,"errors":null,"tokens":"7"}`); !reflect.DeepEqual(got, map[string]any{}) {
		t.Fatalf("non-numeric exceptions: %v", got)
	}
	// pricing: only "prompt" is a sensitive name; under a parent named pricing it is kept when int/float/str (not bool).
	got := run(`{"pricing":{"prompt":"0","completion":0,"input":1.5,"output":true,"image":"x"},"other":{"prompt":"p","completion":1}}`)
	if want := norm([]byte(`{"pricing":{"prompt":"0","completion":0,"input":1.5,"output":true,"image":"x"},"other":{"completion":1}}`)); !reflect.DeepEqual(got, want) {
		t.Fatalf("pricing: %v", got)
	}
	if got, want := run(`{"pricing":{"prompt":true},"Pricing":{"prompt":2.5}}`), norm([]byte(`{"pricing":{},"Pricing":{"prompt":2.5}}`)); !reflect.DeepEqual(got, want) {
		t.Fatalf("pricing bool/case: %v", got)
	}
	// A pricing parent is not inherited through a list.
	if got, want := run(`{"pricing":[{"prompt":"1"}]}`), norm([]byte(`{"pricing":[{}]}`)); !reflect.DeepEqual(got, want) {
		t.Fatalf("pricing list: %v", got)
	}
	// Depth: a dict at depth 6 becomes null.
	if got, want := run(`{"a":{"a":{"a":{"a":{"a":{"a":{"a":1}}}}}}}`), norm([]byte(`{"a":{"a":{"a":{"a":{"a":{"a":null}}}}}}`)); !reflect.DeepEqual(got, want) {
		t.Fatalf("depth: %v", got)
	}
	// Lists nest by depth too: [[[[[[1]]]]]] (6 levels) keeps 5 levels then null.
	if got, want := run(`[[[[[[[1]]]]]]]`), norm([]byte(`[[[[[[null]]]]]]`)); !reflect.DeepEqual(got, want) {
		t.Fatalf("list depth: %v", got)
	}
	// First 100 keys (insertion order) and first 250 list items; strings cut to 2000 characters (code points).
	var b strings.Builder
	b.WriteString("{")
	for i := 0; i < 150; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"k%03d":%d`, i, i)
	}
	b.WriteString("}")
	pub := publicJSON(parseBody([]byte(b.String())))
	keys := orderedKeys(t, pub)
	if len(keys) != 100 || keys[0] != "k000" || keys[99] != "k099" {
		t.Fatalf("key cap: %d %v..%v", len(keys), keys[0], keys[len(keys)-1])
	}
	items := make([]string, 300)
	for i := range items {
		items[i] = fmt.Sprint(i)
	}
	if got := run(`{"l":[` + strings.Join(items, ",") + `]}`).(map[string]any)["l"].([]any); len(got) != 250 || got[249] != 249.0 {
		t.Fatalf("list cap: %d", len(got))
	}
	long := strings.Repeat("é", 2500)
	if got := run(`{"s":"` + long + `"}`).(map[string]any)["s"].(string); utf8.RuneCountInString(got) != 2000 {
		t.Fatalf("string cap: %d chars", utf8.RuneCountInString(got))
	}
	if got := run(`{"s":"` + strings.Repeat("a", 2000) + `"}`).(map[string]any)["s"].(string); len(got) != 2000 {
		t.Fatalf("2000 chars kept: %d", len(got))
	}
	if got := run(`{"s":"aé\n\"q\"","t":true,"f":false,"n":null,"i":-3,"x":1.5}`); !reflect.DeepEqual(got, norm([]byte(`{"s":"aé\n\"q\"","t":true,"f":false,"n":null,"i":-3,"x":1.5}`))) {
		t.Fatalf("scalars: %v", got)
	}

	// public_collection: list body or first list under the keys (in key order), at most 250 items, always a list.
	col := func(body string, keys ...string) any { return norm(publicCollection(parseBody([]byte(body)), keys...)) }
	if got := col(`[{"id":1,"secret":"s"}]`, "data"); !reflect.DeepEqual(got, norm([]byte(`[{"id":1}]`))) {
		t.Fatalf("list body: %v", got)
	}
	if got := col(`{"models":[1],"data":[2]}`, "data", "models"); !reflect.DeepEqual(got, []any{2.0}) {
		t.Fatalf("key order: %v", got)
	}
	if got := col(`{"data":"x","models":[3]}`, "data", "models"); !reflect.DeepEqual(got, []any{3.0}) {
		t.Fatalf("skip non-list: %v", got)
	}
	for _, body := range []string{`{"data":5}`, `{}`, `42`, `null`, ``} {
		if got := col(body, "data", "models"); !reflect.DeepEqual(got, []any{}) {
			t.Fatalf("%q -> %v, want []", body, got)
		}
	}
	if got := col(`{"data":[`+strings.Join(items, ",")+`]}`, "data").([]any); len(got) != 250 {
		t.Fatalf("collection cap %d", len(got))
	}
	// collection_count is the FULL length of the list, null otherwise.
	cnt := func(body string, keys ...string) string {
		return string(collectionCount(parseBody([]byte(body)), keys...))
	}
	if cnt(`{"data":[`+strings.Join(items, ",")+`]}`, "data") != "300" || cnt(`[1,2,3]`, "data") != "3" || cnt(`{"x":[1]}`, "data", "models") != "null" ||
		cnt(`{"models":[1,2]}`, "data", "models") != "2" || cnt(`7`, "data") != "null" {
		t.Fatal("collection_count")
	}

	// Differential property test against an independent oracle, with secret canaries planted under sensitive names.
	rng := rand.New(rand.NewSource(18))
	names := []string{"id", "name", "pricing", "prompt", "completion", "input", "output", "token", "tokens", "error", "errors", "Secret", "API_KEY",
		"key_pool", "data", "items", "x", "y", "message", "detail", "credentials"}
	var gen func(depth int) any
	gen = func(depth int) any {
		switch n := rng.Intn(9); {
		case depth > 7 || n < 3:
			switch rng.Intn(6) {
			case 0:
				return nil
			case 1:
				return rng.Intn(2) == 0
			case 2:
				return float64(rng.Intn(1000) - 500)
			case 3:
				return float64(rng.Intn(100)) / 4
			case 4:
				return strings.Repeat("ab", rng.Intn(1500))
			}
			return "v" + fmt.Sprint(rng.Intn(10))
		case n < 6:
			m := map[string]any{}
			for i, k := 0, rng.Intn(6); i < k; i++ {
				m[names[rng.Intn(len(names))]] = gen(depth + 1)
			}
			return m
		}
		n := rng.Intn(5)
		if depth <= 2 && rng.Intn(12) == 0 {
			n += 260 // exceeds the 250-item cap; its items are scalars so the case stays small
		}
		l := make([]any, n)
		for i := range l {
			if n > 250 {
				l[i] = float64(i)
			} else {
				l[i] = gen(depth + 1)
			}
		}
		return l
	}
	for i := 0; i < 400; i++ {
		v := gen(0)
		switch v.(type) {
		case map[string]any, []any:
		default:
			v = map[string]any{"x": v} // a probe body that is neither dict nor list is {} (covered above)
		}
		raw, _ := json.Marshal(v)
		body := parseBody(raw)
		var got any
		if err := json.Unmarshal(publicJSON(body), &got); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if want := oraclePublic(v, 0, ""); !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d differs\nin:   %.400s\ngot:  %.400v\nwant: %.400v", i, raw, got, want)
		}
	}
	for i := 0; i < 200; i++ {
		// Canaries under every sensitive name at random depths must never reach the output.
		canary := "PRIVATE_CANARY_" + fmt.Sprint(i)
		v := map[string]any{"a": map[string]any{"b": []any{map[string]any{names[7+rng.Intn(2)]: canary, "key_pool": map[string]any{"x": canary},
			"Authorization": []any{canary}, "ok": 1}}}, "password": canary, "secret": map[string]any{"c": canary}}
		raw, _ := json.Marshal(v)
		if out := publicJSON(parseBody(raw)); bytes.Contains(out, []byte("PRIVATE_CANARY")) {
			t.Fatalf("canary leaked: %s", out)
		}
	}
}

func TestC_DASHBOARD_018_total_status_size_stays_bounded(t *testing.T) {
	e := newEnv(t, map[string]any{"nvidia-python": map[string]any{"status": "production", "port": 19811, "upstream": "NVIDIA"}}, nil)
	desc := strings.Repeat("x", 300000)
	big := map[string]any{"data": func() []any {
		out := make([]any, 400)
		for i := range out {
			out[i] = map[string]any{"id": fmt.Sprint("m", i), "description": desc[:5000], "secret": "PRIVATE_TOKEN"}
		}
		return out
	}()}
	e.net.body(19811, "/health", 200, map[string]any{"status": "ok", "live_keys": []any{map[string]any{"token": "PRIVATE_TOKEN"}}})
	e.net.body(19811, "/v1/models", 200, big)
	e.net.body(8787, "/models", 200, map[string]any{"models": []any{map[string]any{"catalog_id": "n/d", "description": desc, "secret": "PRIVATE_TOKEN"}}})
	r := e.get("/api/status")
	if r.Status != 200 || strings.Contains(r.text(), "PRIVATE_TOKEN") {
		t.Fatalf("status %d private=%v", r.Status, strings.Contains(r.text(), "PRIVATE_TOKEN"))
	}
	if len(r.Body) > 4*1024*1024 {
		t.Fatalf("status body %d bytes", len(r.Body))
	}
	m := findCard(t, r.json(t), "nvidia-python")
	if got := len(m["telemetry"].(map[string]any)["models"].([]any)); got != 250 {
		t.Fatalf("telemetry.models = %d, want 250 (models_count %v)", got, m["models_count"])
	}
	if m["models_count"] != 400.0 {
		t.Fatalf("models_count %v is the full count", m["models_count"])
	}
	// The single-description case of the reference test stays under 250 KB.
	e2 := newEnv(t, map[string]any{"nvidia-python": map[string]any{"status": "production", "port": 19811}}, nil)
	e2.net.body(8787, "/models", 200, map[string]any{"models": []any{map[string]any{"catalog_id": "nvidia/demo", "secret": "PRIVATE_TOKEN", "description": desc}}})
	r2 := e2.get("/api/status")
	if len(r2.Body) >= 250_000 || strings.Contains(r2.text(), "PRIVATE_TOKEN") {
		t.Fatalf("size %d", len(r2.Body))
	}
}

func TestC_DASHBOARD_022_snapshot_envelope_and_counts(t *testing.T) {
	w := fixtureWrappers()
	w["model-registry"] = map[string]any{"status": "production", "port": 19200, "upstream": "internal", "service_kind": "internal"}
	e := newEnv(t, w, nil)
	e.net.body(19811, "/health", 200, map[string]any{"status": "ok", "keys": 3, "available": 2, "live_keys": []any{map[string]any{"token": "PRIVATE_TOKEN"}}, "secret": "PRIVATE_TOKEN", "source_root": "private_path"})
	e.net.body(19811, "/ready", 401, map[string]any{"error": "PRIVATE_TOKEN"})
	e.net.body(19811, "/stats", 200, map[string]any{"total_requests": 91, "key_pool": map[string]any{"api_key": "PRIVATE_TOKEN"}})
	e.net.refuse(19812, "/health")
	e.net.body(19200, "/health", 200, map[string]any{"status": "ok"})
	e.net.body(19200, "/ready", 200, map[string]any{"ready": true})
	r := e.get("/api/status")
	if got := orderedKeys(t, r.Body); !equalStrings(got, []string{"checked_at", "read_only", "stream", "wrappers", "model_planes", "counts"}) {
		t.Fatalf("envelope keys = %v", got)
	}
	d := r.json(t)
	if d["checked_at"] != float64(e.clk.Now().Unix()) || d["read_only"] != true {
		t.Fatalf("checked_at/read_only: %v %v", d["checked_at"], d["read_only"])
	}
	stream := rawMember(t, r.Body, "stream")
	if string(stream) != `{"transport":"sse","source":"bounded server-side snapshots","interval_sec":5,"authenticated":false}` {
		t.Fatalf("stream = %s", stream)
	}
	// Reference vector (alpha online+protected ready, beta offline, two pending) plus the internal registry.
	want := `{"active":3,"inference_active":2,"internal_active":1,"online":2,"ready":1,"inference_online":1,"inference_ready":0,"internal_online":1,"pending":2}`
	if got := string(rawMember(t, r.Body, "counts")); got != want {
		t.Fatalf("counts = %s\nwant     %s", got, want)
	}
	if findCard(t, d, "alpha")["readiness"] != "protected" || findCard(t, d, "beta")["status"] != "offline" {
		t.Fatalf("cards: %v", d["wrappers"])
	}
	// The reference's two-wrapper vector exactly.
	e2 := newEnv(t, nil, nil)
	e2.net.body(19811, "/health", 200, map[string]any{"status": "ok"})
	e2.net.body(19811, "/ready", 401, map[string]any{})
	e2.net.refuse(19812, "/health")
	want2 := `{"active":2,"inference_active":2,"internal_active":0,"online":1,"ready":0,"inference_online":1,"inference_ready":0,"internal_online":0,"pending":2}`
	if got := string(rawMember(t, e2.get("/api/status").Body, "counts")); got != want2 {
		t.Fatalf("reference counts = %s", got)
	}
	// authenticated mirrors "a credential header was forwarded".
	e2.clk.Advance(10 * time.Second)
	if s := string(rawMember(t, e2.get("/api/status", "Authorization", "Bearer fake").Body, "stream")); !strings.HasSuffix(s, `"authenticated":true}`) {
		t.Fatalf("authenticated stream = %s", s)
	}
	// Active wrappers and the plane snapshot are gathered concurrently: both sets of probes are in flight at once.
	e3 := newEnv(t, nil, nil)
	started := make(chan struct{}, 64)
	release := make(chan struct{})
	e3.net.gate = func(c call) {
		if c.Path == "/health" {
			started <- struct{}{}
			<-release
		}
	}
	done := make(chan struct{})
	go func() { e3.get("/api/status"); close(done) }()
	seen := map[int]bool{}
	deadline := time.After(3 * time.Second)
	for len(seen) < 4 {
		select {
		case <-started:
		case <-deadline:
			t.Fatalf("health probes in flight concurrently for ports %v only", seen)
		}
		for _, p := range e3.net.ports() {
			if p == 19811 || p == 19812 || p == 8787 || p == 9200 {
				seen[p] = true
			}
		}
	}
	close(release)
	<-done
}

func TestC_DASHBOARD_025_api_status_offline_card_secrets_and_503(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.net.body(19811, "/health", 200, map[string]any{"status": "ok", "keys": 3, "available": 2, "live_keys": []any{map[string]any{"token": "PRIVATE_TOKEN"}},
		"secret": "PRIVATE_TOKEN", "source_root": "private_path", "api_key": "PRIVATE_TOKEN"})
	e.net.body(19811, "/ready", 401, map[string]any{"error": "PRIVATE_TOKEN"})
	e.net.body(19811, "/stats", 200, map[string]any{"total_requests": 91, "key_pool": map[string]any{"api_key": "PRIVATE_TOKEN"}})
	e.net.refuse(19812, "/health")
	r := e.get("/api/status")
	if r.Status != 200 || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("status %d %s", r.Status, r.Header.Get("Content-Type"))
	}
	if strings.Contains(r.text(), "PRIVATE_TOKEN") || strings.Contains(r.text(), "private_path") {
		t.Fatal("secret leaked")
	}
	d := r.json(t)
	beta := findCard(t, d, "beta")
	if beta["status"] != "offline" || beta["reachable"] != false {
		t.Fatalf("offline wrapper card = %v", beta)
	}
	alpha := findCard(t, d, "alpha")
	if alpha["status"] != "online" || alpha["readiness"] != "protected" || alpha["ready"] != nil {
		t.Fatalf("alpha = %v", alpha)
	}
	if c := alpha["counters"].(map[string]any); !reflect.DeepEqual(c, map[string]any{"keys": 3.0, "available": 2.0, "total_requests": 91.0}) {
		t.Fatalf("counters = %v", c)
	}
	// Compact JSON like Starlette's JSONResponse: no spaces after separators, non-ASCII left as UTF-8.
	if bytes.Contains(r.Body, []byte(`": `)) || bytes.Contains(r.Body, []byte(`", "`)) {
		t.Fatalf("not compact: %.200s", r.Body)
	}
	e.net.body(19811, "/v1/models", 200, map[string]any{"data": []any{map[string]any{"id": "modèle-é"}}})
	e.clk.Advance(10 * time.Second)
	if r := e.get("/api/status"); !bytes.Contains(r.Body, []byte("modèle-é")) {
		t.Fatalf("non-ASCII escaped: %.300s", r.Body)
	}
	// Missing or invalid scope is 503 with the detail body.
	writeRaw(t, e.dir, "{")
	if r := e.get("/api/status"); r.Status != 503 || r.text() != scopeUnavailable {
		t.Fatalf("invalid scope: %d %s", r.Status, r.Body)
	}
}
