// Parity: dashboard/app.py:19-60,272-345,520-711; dashboard/index.html (embedded) | DEPLOY-055, DASHBOARD-005, DASHBOARD-036, DASHBOARD-001

package dashboardd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
	webdash "github.com/smahud/wrappers-go/web/dashboard"
)

// indexSHA256 is the sha256 of the reference dashboard/index.html: the page is embedded byte for byte (nothing had
// to be removed for the excluded provider because the reference page never mentions it).
const indexSHA256 = "6257d219773f914192ebc23ef78d8b0103d7aa4ce3a010e2021de1c9030555bb"

func TestC_DASHBOARD_005_embedded_page_is_the_reference_and_not_the_placeholder(t *testing.T) {
	sum := sha256.Sum256(webdash.IndexHTML)
	if got := hex.EncodeToString(sum[:]); got != indexSHA256 {
		t.Fatalf("embedded index.html sha256 = %s, want the reference page %s", got, indexSHA256)
	}
	// The earlier placeholder was a few hundred lines of stub markup; the reference control room is 1999 lines.
	if n := bytes.Count(webdash.IndexHTML, []byte("\n")); n < 1990 || len(webdash.IndexHTML) < 90_000 {
		t.Fatalf("embedded page is too small to be the reference: %d lines, %d bytes", n, len(webdash.IndexHTML))
	}
	for _, want := range []string{"<title>Unified wrapper control room</title>", `id="wrapper-select"`, "/api/status/stream", "model_planes"} {
		if !bytes.Contains(webdash.IndexHTML, []byte(want)) {
			t.Errorf("page lacks %q", want)
		}
	}
	// DASHBOARD-036: no card or entry for the excluded provider.
	if bytes.Contains(bytes.ToLower(webdash.IndexHTML), []byte("coarena")) {
		t.Fatal("the page must not mention the excluded provider")
	}
	// The served page is the embedded bytes (served from memory, no file dependency).
	e := newEnv(t, nil, nil)
	if r := e.get("/"); !bytes.Equal(r.Body, webdash.IndexHTML) {
		t.Fatal("served page differs from the embedded page")
	}
}

// TestC_DASHBOARD_001_imports_no_inference_package guards the isolation rule: the dashboard reads wrappers.json and
// talks HTTP to loopback; it never links an inference, key, model or translation package.
func TestC_DASHBOARD_001_imports_no_inference_package(t *testing.T) {
	allowed := map[string]bool{
		"github.com/smahud/wrappers-go/internal/app":      true,
		"github.com/smahud/wrappers-go/internal/httpx":    true,
		"github.com/smahud/wrappers-go/internal/jsonedit": true,
		"github.com/smahud/wrappers-go/internal/logx":     true,
		"github.com/smahud/wrappers-go/internal/scope":    true,
		"github.com/smahud/wrappers-go/web/dashboard":     true,
	}
	for _, dir := range []string{".", filepath.Join("..", "..", "scope"), filepath.Join("..", "..", "..", "cmd", "dashboard"), filepath.Join("..", "..", "..", "cmd", "wrapper-scope")} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %v %v", dir, files, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range af.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if strings.HasPrefix(path, "github.com/smahud/wrappers-go/") && !allowed[path] && !strings.HasSuffix(path, "/internal/svc/dashboardd") {
					t.Errorf("%s imports %s", f, path)
				}
				for _, bad := range []string{"coarena", "blackbox", "opencode", "_legacy"} {
					if strings.Contains(strings.ToLower(path), bad) {
						t.Errorf("%s imports %s", f, path)
					}
				}
			}
		}
	}
}

// TestC_DEPLOY_055_unified_dashboard_service_over_the_reference_layout runs the whole service against the
// reference-shaped wrappers.json (tests/scenarios/WP14/wrappers.json) and checks the deploy-visible contract.
func TestC_DEPLOY_055_unified_dashboard_service_over_the_reference_layout(t *testing.T) {
	chk := inv.Start()
	fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "tests", "scenarios", "WP14", "wrappers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(fixture)), "coarena") {
		t.Fatal("fixture mentions the excluded provider")
	}
	e := newEnv(t, nil, nil)
	writeRaw(t, e.dir, string(fixture))
	for _, p := range []int{9101, 9102, 9103, 9200} {
		healthyWrapper(e.net, p)
	}

	// Self routes and the page.
	if r := e.get("/health"); r.Status != 200 || r.text() != `{"status":"ok","service":"wrapper-dashboard","read_only":true}` {
		t.Fatalf("/health: %d %s", r.Status, r.Body)
	}
	if r := e.get("/ready"); r.Status != 200 || r.text() != `{"ready":true,"service":"wrapper-dashboard","scope":"dashboard_service"}` {
		t.Fatalf("/ready: %d %s", r.Status, r.Body)
	}
	for _, p := range []string{"/", "/dashboard"} {
		if r := e.get(p); r.Status != 200 || !bytes.Equal(r.Body, webdash.IndexHTML) || r.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("%s: %d %q", p, r.Status, r.Header.Get("Content-Type"))
		}
	}
	if e.net.count() != 0 {
		t.Fatalf("self routes made %d upstream calls", e.net.count())
	}

	// The status snapshot: per-service probe set, model planes, counts, pending cards.
	r := e.get("/api/status")
	if r.Status != 200 || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("/api/status: %d %s", r.Status, r.Header.Get("Content-Type"))
	}
	type probeKey struct {
		port        int
		path, query string
	}
	seen := map[probeKey]int{}
	for _, c := range e.net.snapshot() {
		seen[probeKey{c.Port, c.Path, c.Query}]++
		if c.Header.Get("X-Wrapper-Dashboard") != "1" || c.Header.Get("Accept") != "application/json" {
			t.Fatalf("probe %d %s lacks the dashboard headers: %v", c.Port, c.Path, c.Header)
		}
	}
	for _, port := range []int{9101, 9102, 9103, 9200} {
		for _, p := range []probeKey{
			{port, "/health", ""}, {port, "/ready", ""}, {port, "/stats", ""},
			{port, "/v1/models", "availability=all"}, {port, "/v1/capabilities", "availability=all"},
			{port, "/metrics/models", ""}, {port, "/metrics/activity", "limit=50"}, {port, "/metrics/chart/hourly", "hours=24"},
		} {
			want := 1
			if port == 9200 && (p.path == "/health" || p.path == "/ready" || p.path == "/stats") && p.query == "" {
				want = 2 // the registry is a wrapper probe target and a model-plane target
			}
			if seen[p] != want {
				t.Errorf("probe %+v seen %d times, want %d", p, seen[p], want)
			}
			delete(seen, p)
		}
	}
	for _, p := range []probeKey{
		{8787, "/health", ""}, {8787, "/ready", ""}, {8787, "/stats", ""}, {8787, "/providers", ""}, {8787, "/models", "limit=250"},
		{9100, "/health", ""}, {9100, "/ready", ""}, {9100, "/mcp", ""},
	} {
		if seen[p] != 1 {
			t.Errorf("model-plane probe %+v seen %d times", p, seen[p])
		}
		delete(seen, p)
	}
	if len(seen) != 0 {
		t.Errorf("unexpected probes: %v", seen) // 9104/9105 (frozen), 9106 (dashboard) and 9107 must never appear
	}

	st := r.json(t)
	counts := st["counts"].(map[string]any)
	for k, want := range map[string]float64{"active": 4, "inference_active": 3, "internal_active": 1, "online": 4, "ready": 4,
		"inference_online": 3, "inference_ready": 3, "internal_online": 1, "pending": 2} {
		if counts[k] != want {
			t.Errorf("counts.%s = %v, want %v", k, counts[k], want)
		}
	}
	var order []string
	for _, w := range st["wrappers"].([]any) {
		order = append(order, w.(map[string]any)["name"].(string))
	}
	if strings.Join(order, ",") != "nvidia-python,nous,openrouter,model-registry,opencode,blackbox" {
		t.Fatalf("card order = %v (active by port, then pending by port)", order)
	}
	if c := findCard(t, st, "model-registry"); c["service_kind"] != "internal" || c["status"] != "online" {
		t.Fatalf("registry card: %v", c)
	}
	for _, n := range []string{"opencode", "blackbox"} {
		c := findCard(t, st, n)
		if c["status"] != "pending" || c["readiness"] != "not_probed" || c["reachable"] != nil {
			t.Fatalf("%s card: %v", n, c)
		}
	}
	if c := findCard(t, st, "nvidia-python"); c["free_only"] != true || c["free_policy"] != "provider_inherent_free" {
		t.Fatalf("nvidia policy: %v", c["model_policy"])
	}
	if c := findCard(t, st, "nvidia-python"); c["verified_model"] != "fake-model-a" || c["realtime"] != "polling" {
		t.Fatalf("metadata echo: %v %v", c["verified_model"], c["realtime"])
	}
	for _, w := range st["wrappers"].([]any) {
		if strings.EqualFold(w.(map[string]any)["name"].(string), "coarena") {
			t.Fatal("coarena card present")
		}
	}

	// The sanitizer's redaction set is the documented one.
	want := []string{"token", "tokens", "live_keys", "api_key", "api_keys", "key_pool", "authorization", "credentials", "password", "secret",
		"source_root", "prompt", "messages", "request_headers", "response_headers", "error", "errors", "detail", "message", "last_error", "reason_detail"}
	var got []string
	for k := range sensitiveFields {
		got = append(got, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("redaction set = %v", got)
	}

	// Proxy and stream limits and messages (details asserted in the DASHBOARD-027..033 tests).
	if r := e.get("/wrappers/opencode/health"); r.Status != 409 || r.text() != detailFrozen {
		t.Fatalf("frozen proxy: %d %s", r.Status, r.Body)
	}
	if r := e.get("/wrappers/nous/health?token=x"); r.Status != 200 {
		t.Fatalf("proxy: %d", r.Status)
	}
	if r := e.get("/wrappers/nous/v1/chat/completions"); r.Status != 404 || r.text() != detailNotAllow {
		t.Fatalf("not allow-listed: %d %s", r.Status, r.Body)
	}
	if r := e.get("/wrappers/ghost/health"); r.Status != 404 || r.text() != detailUnknown {
		t.Fatalf("unknown: %d %s", r.Status, r.Body)
	}
	if p, x, s := e.srv.SlotsFree(); p != 8 || x != 8 || s != 8 {
		t.Fatalf("slots %d %d %d", p, x, s)
	}

	// Scope unavailable: every route that reads metadata answers 503 with the fixed message.
	writeRaw(t, e.dir, `{"wrappers": {}}`)
	for _, p := range []string{"/health", "/ready", "/", "/dashboard", "/api/status", "/wrappers/nous/health"} {
		if r := e.get(p); r.Status != 503 || r.text() != scopeUnavailable {
			t.Errorf("%s with empty scope: %d %s", p, r.Status, r.Body)
		}
	}
	chk.AssertQuiescent(t)
}
