// Parity: dashboard/app.py:139-153,510-526 | DASHBOARD-007, DASHBOARD-008, DASHBOARD-019, DASHBOARD-036

package dashboardd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestC_DASHBOARD_007_wrappers_json_is_the_sole_scope_source(t *testing.T) {
	e := newEnv(t, nil, nil)
	healthyWrapper(e.net, 19811)
	healthyWrapper(e.net, 19812)
	data := e.status()
	names := []string{}
	for _, w := range data["wrappers"].([]any) {
		names = append(names, w.(map[string]any)["name"].(string))
	}
	if !equalStrings(names, []string{"alpha", "beta", "blackbox", "opencode"}) {
		t.Fatalf("order = %v", names)
	}
	// Only wrappers.json was opened, and re-read on every request.
	if len(e.reads) == 0 {
		t.Fatal("wrappers.json was never read through the injected reader")
	}
	for _, p := range e.reads {
		if filepath.Base(p) != "wrappers.json" || filepath.Dir(p) != e.dir {
			t.Fatalf("a path other than <repo>/wrappers.json was opened: %s", p)
		}
	}
	n := len(e.reads)
	e.get("/health")
	if len(e.reads) != n+1 {
		t.Fatalf("each request re-reads wrappers.json: %d -> %d", n, len(e.reads))
	}

	// A status change takes effect on the next request: alpha becomes frozen, is never probed, and is proxied 409.
	w := fixtureWrappers()
	w["alpha"].(map[string]any)["status"] = "pending"
	writeWrappers(t, e.dir, w, nil)
	e.net.reset()
	data = e.status()
	if data["counts"].(map[string]any)["active"] != float64(1) {
		t.Fatalf("counts = %v", data["counts"])
	}
	if e.net.countPort(19811) != 0 {
		t.Fatal("pending alpha was probed")
	}
	if r := e.get("/wrappers/alpha/health"); r.Status != 409 {
		t.Fatalf("proxy of frozen alpha = %d", r.Status)
	}
	// Active entries sort by (port, name): equal ports order by name, a missing port sorts last (invalid -> 503 only
	// for active entries, so use pending entries to see the order of the cards).
	w = map[string]any{
		"zeta":  map[string]any{"status": "production", "port": 19900},
		"alpha": map[string]any{"status": "production", "port": 19900},
		"mid":   map[string]any{"status": "production", "port": 19850},
		"p-b":   map[string]any{"status": "pending"},
		"p-a":   map[string]any{"status": "pending", "port": 19700},
		"p-c":   map[string]any{"status": "pending", "port": 19700},
	}
	writeWrappers(t, e.dir, w, nil)
	data = e.status()
	var got []string
	for _, c := range data["wrappers"].([]any) {
		got = append(got, c.(map[string]any)["name"].(string))
	}
	if !equalStrings(got, []string{"mid", "alpha", "zeta", "p-a", "p-c", "p-b"}) {
		t.Fatalf("(port, name) order = %v", got)
	}
}

func TestC_DASHBOARD_007_invalid_scope_is_503_on_every_endpoint(t *testing.T) {
	bad := map[string]string{
		"not json":             "nope",
		"top level array":      `[1]`,
		"wrappers missing":     `{}`,
		"wrappers empty":       `{"wrappers":{}}`,
		"wrappers list":        `{"wrappers":[{"status":"production"}]}`,
		"invalid name upper":   `{"wrappers":{"Alpha":{"status":"production","port":1}}}`,
		"invalid name leading": `{"wrappers":{"-a":{"status":"production","port":1}}}`,
		"invalid name space":   `{"wrappers":{"a b":{"status":"production","port":1}}}`,
		"entry not a dict":     `{"wrappers":{"a":"production"}}`,
		"status missing":       `{"wrappers":{"a":{"port":1}}}`,
		"status not a string":  `{"wrappers":{"a":{"status":1,"port":1}}}`,
	}
	e := newEnv(t, nil, nil)
	for name, content := range bad {
		writeRaw(t, e.dir, content)
		for _, p := range []string{"/health", "/ready", "/", "/api/status", "/wrappers/a/health"} {
			if r := e.get(p); r.Status != 503 || r.text() != scopeUnavailable {
				t.Errorf("%s %s: %d %s", name, p, r.Status, r.Body)
			}
		}
	}
	if e.net.count() != 0 {
		t.Fatal("an invalid scope caused probes")
	}
}

func TestC_DASHBOARD_008_active_entries_need_a_valid_integer_port(t *testing.T) {
	cases := map[string]string{
		"port 0":        `{"status":"production","port":0}`,
		"port 65536":    `{"status":"production","port":65536}`,
		"port string":   `{"status":"production","port":"9101"}`,
		"port bool":     `{"status":"production","port":true}`,
		"port float":    `{"status":"production","port":9101.0}`,
		"port null":     `{"status":"production","port":null}`,
		"port missing":  `{"status":"production"}`,
		"port negative": `{"status":"production","port":-5}`,
	}
	e := newEnv(t, nil, nil)
	for name, entry := range cases {
		writeRaw(t, e.dir, `{"wrappers":{"alpha":`+entry+`}}`)
		for _, p := range []string{"/health", "/ready", "/", "/api/status", "/wrappers/alpha/health"} {
			r := e.get(p)
			if r.Status != 503 || r.text() != `{"detail":"Invalid port metadata for alpha"}` {
				t.Errorf("%s %s: %d %s", name, p, r.Status, r.Body)
			}
		}
	}
	// Boundaries 1 and 65535 are valid.
	writeRaw(t, e.dir, `{"wrappers":{"a":{"status":"production","port":1},"b":{"status":"production","port":65535}}}`)
	if r := e.get("/health"); r.Status != 200 {
		t.Fatalf("ports 1 and 65535: %d %s", r.Status, r.Body)
	}
	// Pending entries are not port-validated and echo their raw port (even null, string, missing).
	writeRaw(t, e.dir, `{"wrappers":{"ok":{"status":"production","port":19811},`+
		`"p1":{"status":"pending","port":"abc"},"p2":{"status":"pending","port":null},"p3":{"status":"pending"},"p4":{"status":"frozen","port":true}}}`)
	data := e.status()
	want := map[string]any{"p1": "abc", "p2": nil, "p3": nil, "p4": true}
	for name, port := range want {
		c := findCard(t, data, name)
		if c["port"] != port {
			t.Errorf("pending %s port = %#v, want %#v", name, c["port"], port)
		}
	}
	// The pending card order: integers by value, anything else last (65536) then by name; p4's true is a bool ->
	// Python treats it as the int 1.
	var order []string
	for _, c := range data["wrappers"].([]any) {
		order = append(order, c.(map[string]any)["name"].(string))
	}
	if !equalStrings(order, []string{"ok", "p4", "p1", "p2", "p3"}) {
		t.Fatalf("order %v", order)
	}
}

func TestC_DASHBOARD_019_pending_cards_are_metadata_only(t *testing.T) {
	w := fixtureWrappers()
	w["blackbox"] = map[string]any{"status": "pending", "port": 19813, "upstream": "Frozen one", "dashboard_stream": "native_sse", "service_kind": "provider"}
	e := newEnv(t, w, nil)
	healthyWrapper(e.net, 19811)
	data := e.status()
	if e.net.countPort(19813) != 0 || e.net.countPort(19814) != 0 {
		t.Fatalf("pending wrappers were probed: %v", e.net.ports())
	}
	wantKeys := []string{"auth_required", "capabilities_count", "counters", "dashboard_available", "endpoint_status", "free_only",
		"free_policy", "lifecycle", "models_count", "name", "port", "readiness", "ready", "realtime", "reachable", "service_kind",
		"status", "upstream"}
	sort.Strings(wantKeys)
	for _, name := range []string{"blackbox", "opencode"} {
		c := findCard(t, data, name)
		if !equalStrings(sortedKeys(c), wantKeys) {
			t.Fatalf("%s keys = %v", name, sortedKeys(c))
		}
		for _, absent := range []string{"telemetry", "key_summary", "model_policy"} {
			if _, ok := c[absent]; ok {
				t.Errorf("%s has %s", name, absent)
			}
		}
		if c["status"] != "pending" || c["lifecycle"] != "pending" || c["reachable"] != nil || c["ready"] != nil ||
			c["readiness"] != "not_probed" || c["models_count"] != nil || c["capabilities_count"] != nil ||
			c["free_only"] != nil || c["free_policy"] != "not_probed" || c["auth_required"] != false || c["dashboard_available"] != false {
			t.Errorf("%s card = %v", name, c)
		}
		if m, _ := c["counters"].(map[string]any); len(m) != 0 {
			t.Errorf("%s counters = %v", name, c["counters"])
		}
		if m, _ := c["endpoint_status"].(map[string]any); m == nil || len(m) != 0 {
			t.Errorf("%s endpoint_status = %#v", name, c["endpoint_status"])
		}
	}
	b := findCard(t, data, "blackbox")
	if b["realtime"] != "native_sse" || b["service_kind"] != "provider" || b["upstream"] != "Frozen one" || b["port"] != float64(19813) {
		t.Errorf("blackbox echo = %v", b)
	}
	o := findCard(t, data, "opencode")
	if o["realtime"] != "polling" || o["service_kind"] != nil {
		t.Errorf("opencode defaults = %v", o)
	}
	// Active wrappers come first, pending cards after them.
	cards := data["wrappers"].([]any)
	if cards[0].(map[string]any)["name"] != "alpha" || cards[len(cards)-1].(map[string]any)["name"] != "opencode" {
		t.Fatalf("card order: %v", cards)
	}
	// Pending upstream defaults to the name, and a pending entry never opens files: only wrappers.json was read.
	for _, p := range e.reads {
		if filepath.Base(p) != "wrappers.json" {
			t.Fatalf("opened %s", p)
		}
	}
}

// TestC_DASHBOARD_036_active_set_is_driven_by_data_and_has_no_coarena builds the reference's active set from the
// owner-approved Go wrappers.json shape: nvidia-python, nous, openrouter and the internal model-registry are
// active (the registry counted as internal and still probed), blackbox and opencode are pending metadata cards, and
// nothing listens on the removed provider's port 9107.
func TestC_DASHBOARD_036_active_set_has_registry_internal_and_no_coarena(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "tests", "scenarios", "WP14", "wrappers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "coarena") {
		t.Fatal("the scenario wrappers.json must not mention the removed provider")
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, nil, nil)
	if err := os.WriteFile(filepath.Join(e.dir, "wrappers.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []int{9101, 9102, 9103, 9200} {
		healthyWrapper(e.net, p)
	}
	data := e.status()
	var order []string
	for _, c := range data["wrappers"].([]any) {
		order = append(order, c.(map[string]any)["name"].(string))
	}
	if !equalStrings(order, []string{"nvidia-python", "nous", "openrouter", "model-registry", "opencode", "blackbox"}) {
		t.Fatalf("card order = %v", order)
	}
	counts := data["counts"].(map[string]any)
	for k, v := range map[string]float64{"active": 4, "inference_active": 3, "internal_active": 1, "pending": 2,
		"online": 4, "inference_online": 3, "internal_online": 1, "ready": 4, "inference_ready": 3} {
		if counts[k] != v {
			t.Errorf("counts[%s] = %v, want %v", k, counts[k], v)
		}
	}
	reg := findCard(t, data, "model-registry")
	if reg["service_kind"] != "internal" || reg["lifecycle"] != "production" {
		t.Errorf("registry card = %v", reg)
	}
	// The registry is probed with the 8 wrapper probes (plus its plane probes), pending ports never, 9107 never.
	for _, p := range e.net.ports() {
		if p == 9107 || p == 9104 || p == 9105 {
			t.Fatalf("probe to %d", p)
		}
	}
	if n := e.net.countPort(9200); n < 8 {
		t.Fatalf("registry probes = %d", n)
	}
	if r := e.get("/wrappers/coarena/health"); r.Status != 404 || r.text() != `{"detail":"Unknown wrapper"}` {
		t.Fatalf("coarena proxy = %d %s", r.Status, r.Body)
	}
	if strings.Contains(strings.ToLower(string(e.get("/api/status").Body)), "coarena") {
		t.Fatal("status mentions the removed provider")
	}
}
