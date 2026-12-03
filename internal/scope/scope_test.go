// Parity: common/wrapper_scope.py:19-141 | DEPLOY-001, DEPLOY-002, DEPLOY-003, DEPLOY-004, DEPLOY-005, CONTRACT-001

package scope

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// repoWith writes content as wrappers.json into a fresh temp repo and returns the repo directory.
func repoWith(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// stdDoc is the reference layout without the excluded provider.
const stdDoc = `{
  "wrappers": {
    "nvidia-python": {"port": 9101, "upstream": "NVIDIA NIM", "status": "production", "module": "cmd/nvidia-python"},
    "nous": {"port": 9102, "upstream": "Nous Research", "status": "production", "module": "cmd/nous"},
    "openrouter": {"port": 9103, "upstream": "OpenRouter", "status": "production", "module": "cmd/openrouter"},
    "opencode": {"port": 9104, "upstream": "OpenCode", "status": "pending", "module": "src.main"},
    "blackbox": {"port": 9105, "upstream": "BLACKBOX AI", "status": "pending", "module": "src.main"},
    "model-registry": {"port": 9200, "upstream": "internal", "status": "production", "service_kind": "internal", "module": "cmd/model-registry"}
  },
  "dashboard": {"port": 9106, "status": "production", "module": "cmd/dashboard"}
}`

func mustLoad(t *testing.T, content string) *Wrappers {
	t.Helper()
	w, err := New(repoWith(t, content)).Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return w
}

func errText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func TestC_DEPLOY_001_loader_reads_only_wrappers_json_and_fails_closed(t *testing.T) {
	dir := repoWith(t, stdDoc)
	// A provider directory with a trap file next to wrappers.json: it must never be opened.
	if err := os.MkdirAll(filepath.Join(dir, "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var opened []string
	src := &Source{Repo: dir, ReadFile: func(p string) ([]byte, error) {
		mu.Lock()
		opened = append(opened, p)
		mu.Unlock()
		return os.ReadFile(p)
	}}
	w, err := src.Load()
	if err != nil {
		t.Fatal(err)
	}
	w.Production(true)
	w.Frozen()
	_, _ = w.SelectWrappers(nil, true)
	if _, err := src.SelectServices(nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range opened {
		if p != filepath.Join(dir, "wrappers.json") {
			t.Fatalf("the loader opened %s", p)
		}
	}
	if !reflect.DeepEqual(w.Names(), []string{"nvidia-python", "nous", "openrouter", "opencode", "blackbox", "model-registry"}) {
		t.Fatalf("names (file order): %v", w.Names())
	}
	// Only status == "production" is enabled; any other string is frozen.
	if !reflect.DeepEqual(w.Production(true), []string{"nvidia-python", "nous", "openrouter", "model-registry"}) ||
		!reflect.DeepEqual(w.Frozen(), []string{"opencode", "blackbox"}) ||
		!reflect.DeepEqual(w.Production(false), []string{"nvidia-python", "nous", "openrouter"}) {
		t.Fatalf("production=%v frozen=%v", w.Production(true), w.Frozen())
	}

	path := func(d string) string { return filepath.Join(d, "wrappers.json") }
	missing := t.TempDir()
	cannot := func(d string) string { return "cannot load authoritative wrapper status: " + path(d) }
	empty := func(d string) string { return "wrapper metadata is missing or empty: " + path(d) }
	cases := []struct {
		name, doc string
		want      func(dir string) string
		noFile    bool
	}{
		{name: "missing file", noFile: true, want: cannot},
		{name: "invalid JSON", doc: `{"wrappers": {`, want: cannot},
		{name: "empty file", doc: ``, want: cannot},
		{name: "top level array", doc: `[1,2]`, want: cannot},
		{name: "top level string", doc: `"x"`, want: cannot},
		{name: "no wrappers key", doc: `{"other": {}}`, want: cannot},
		{name: "empty wrappers", doc: `{"wrappers": {}}`, want: empty},
		{name: "wrappers is a list", doc: `{"wrappers": []}`, want: empty},
		{name: "wrappers is null", doc: `{"wrappers": null}`, want: empty},
		{name: "wrappers is a string", doc: `{"wrappers": "x"}`, want: empty},
		{name: "uppercase name", doc: `{"wrappers": {"Alpha": {"status": "production"}}}`, want: func(string) string { return "wrapper metadata contains an invalid service name" }},
		{name: "leading dash", doc: `{"wrappers": {"-a": {"status": "production"}}}`, want: func(string) string { return "wrapper metadata contains an invalid service name" }},
		{name: "underscore", doc: `{"wrappers": {"a_b": {"status": "production"}}}`, want: func(string) string { return "wrapper metadata contains an invalid service name" }},
		{name: "empty name", doc: `{"wrappers": {"": {"status": "production"}}}`, want: func(string) string { return "wrapper metadata contains an invalid service name" }},
		{name: "trailing newline in name", doc: `{"wrappers": {"a\n": {"status": "production"}}}`, want: func(string) string { return "wrapper metadata contains an invalid service name" }},
		{name: "config not a dict", doc: `{"wrappers": {"a": "production"}}`, want: func(string) string { return "wrapper metadata has no valid status for a" }},
		{name: "config is a list", doc: `{"wrappers": {"a": []}}`, want: func(string) string { return "wrapper metadata has no valid status for a" }},
		{name: "no status", doc: `{"wrappers": {"a": {"port": 1}}}`, want: func(string) string { return "wrapper metadata has no valid status for a" }},
		{name: "status not a string", doc: `{"wrappers": {"ok": {"status": "production"}, "b": {"status": true}}}`, want: func(string) string { return "wrapper metadata has no valid status for b" }},
		{name: "status null", doc: `{"wrappers": {"b": {"status": null}}}`, want: func(string) string { return "wrapper metadata has no valid status for b" }},
	}
	for _, c := range cases {
		d := missing
		if !c.noFile {
			d = repoWith(t, c.doc)
		}
		_, err := New(d).Load()
		if !IsScopeError(err) || err.Error() != c.want(d) {
			t.Errorf("%s: %q, want %q", c.name, errText(err), c.want(d))
		}
	}
	// Digits and dashes are valid name characters.
	if _, err := New(repoWith(t, `{"wrappers": {"a1-b2": {"status": "pending"}, "9x": {"status": "production"}}}`)).Load(); err != nil {
		t.Fatalf("valid names rejected: %v", err)
	}
	// An unreadable path (a directory) fails closed as well.
	d := t.TempDir()
	if err := os.Mkdir(filepath.Join(d, "wrappers.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(d).Load(); err == nil || err.Error() != cannot(d) {
		t.Fatalf("directory as wrappers.json: %v", err)
	}
	// IsScopeError sees through wrapping and rejects foreign errors.
	if IsScopeError(errors.New("x")) || !IsScopeError(&Error{Msg: "x"}) {
		t.Fatal("IsScopeError")
	}
	// Entries keep the file's bytes and order for the dashboard's echo of metadata.
	if e, ok := w.Get("nous"); !ok || e.Status() != "production" || !e.Production() {
		t.Fatal("Get(nous)")
	}
	if e, _ := w.Get("model-registry"); e.ServiceKind() != "internal" {
		t.Fatal("service_kind")
	}
	if p, ok := w.entries[0].Port(); !ok || p != 9101 {
		t.Fatalf("port = %d %v", p, ok)
	}
	if _, ok := w.Get("ghost"); ok {
		t.Fatal("Get(ghost)")
	}
	if w.Signature() == "" {
		t.Fatal("empty signature")
	}
	w2 := mustLoad(t, strings.Replace(stdDoc, `"nous", `, `"nous", `, 1))
	if w2.Signature() != w.Signature() {
		t.Fatal("identical content must have an identical signature")
	}
	w3 := mustLoad(t, strings.Replace(stdDoc, `"port": 9102`, `"port": 9112`, 1))
	if w3.Signature() == w.Signature() {
		t.Fatal("a changed entry must change the signature")
	}
	// Whitespace is not part of the signature.
	w4 := mustLoad(t, strings.ReplaceAll(stdDoc, ": ", ":"))
	if w4.Signature() != w.Signature() {
		t.Fatal("formatting must not change the signature")
	}
}

func TestC_DEPLOY_001_port_check_accepts_only_integers_in_range(t *testing.T) {
	w := mustLoad(t, `{"wrappers": {
	  "ok": {"status": "production", "port": 9101},
	  "zero": {"status": "production", "port": 0},
	  "high": {"status": "production", "port": 65536},
	  "max": {"status": "production", "port": 65535},
	  "str": {"status": "production", "port": "9101"},
	  "bool": {"status": "production", "port": true},
	  "float": {"status": "production", "port": 9101.0},
	  "null": {"status": "production", "port": null},
	  "neg": {"status": "production", "port": -1},
	  "none": {"status": "production"}}}`)
	want := map[string]bool{"ok": true, "max": true}
	for _, e := range w.Entries() {
		_, ok := e.Port()
		if ok != want[e.Name] {
			t.Errorf("port of %q accepted=%v", e.Name, ok)
		}
	}
}

func TestC_DEPLOY_002_require_production_alias_unknown_and_frozen(t *testing.T) {
	w := mustLoad(t, stdDoc)
	if n, err := w.RequireProduction("nvidia"); err != nil || n != "nvidia-python" {
		t.Fatalf("alias: %q %v", n, err)
	}
	if n, err := w.RequireProduction("nvidia-python"); err != nil || n != "nvidia-python" {
		t.Fatalf("name: %q %v", n, err)
	}
	if _, err := w.RequireProduction("ghost"); !IsScopeError(err) || err.Error() != "unknown wrapper: ghost" {
		t.Fatalf("unknown: %v", err)
	}
	// The alias applies only to the exact name "nvidia".
	if _, err := w.RequireProduction("Nvidia"); err == nil || err.Error() != "unknown wrapper: Nvidia" {
		t.Fatalf("case: %v", err)
	}
	want := "blackbox: status=pending; pending wrapper is frozen. Do not read, analyze, edit, test, install, deploy, or probe this provider. An explicit wrapper flag does not reactivate it."
	if _, err := w.RequireProduction("blackbox"); !IsScopeError(err) || err.Error() != want {
		t.Fatalf("frozen:\n got %q\nwant %q", errText(err), want)
	}
	// Any non-"production" status string is frozen and is echoed.
	w2 := mustLoad(t, `{"wrappers": {"a": {"status": "maintenance"}, "model-registry": {"status": "production"}}}`)
	if _, err := w2.RequireProduction("a"); err == nil || !strings.HasPrefix(err.Error(), "a: status=maintenance; pending wrapper is frozen.") {
		t.Fatalf("custom status: %v", err)
	}
	if _, err := w2.RequireProduction("nvidia"); err == nil || err.Error() != "unknown wrapper: nvidia-python" {
		t.Fatalf("alias of an absent wrapper: %v", err)
	}
}

func TestC_DEPLOY_003_select_wrappers_ordering_registry_and_inference_only(t *testing.T) {
	w := mustLoad(t, stdDoc)
	got := func(req []string, reg bool) string {
		sel, err := w.SelectWrappers(req, reg)
		if err != nil {
			return "ERR " + err.Error()
		}
		return strings.Join(sel, ",")
	}
	if g := got(nil, true); g != "nvidia-python,nous,openrouter,model-registry" {
		t.Fatalf("default selection: %s", g)
	}
	if g := got(nil, false); g != "nvidia-python,nous,openrouter" {
		t.Fatalf("inference only: %s", g)
	}
	// An explicit request always adds the registry and is ordered by wrappers.json.
	if g := got([]string{"nous"}, true); g != "nous,model-registry" {
		t.Fatalf("select(nous): %s", g)
	}
	if g := got([]string{"openrouter", "nvidia"}, true); g != "nvidia-python,openrouter,model-registry" {
		t.Fatalf("request order must not matter: %s", g)
	}
	if g := got([]string{"nous", "nous"}, false); g != "nous" {
		t.Fatalf("duplicates: %s", g)
	}
	if g := got([]string{"model-registry"}, true); g != "model-registry" {
		t.Fatalf("registry alone: %s", g)
	}
	// Frozen providers fail, named or not.
	if g := got([]string{"blackbox"}, true); !strings.HasPrefix(g, "ERR blackbox: status=pending; pending wrapper is frozen.") {
		t.Fatalf("frozen: %s", g)
	}
	if g := got([]string{"nous", "opencode"}, false); !strings.Contains(g, "opencode: status=pending; pending wrapper is frozen.") {
		t.Fatalf("frozen among others: %s", g)
	}
	if g := got([]string{"ghost"}, true); g != "ERR unknown wrapper: ghost" {
		t.Fatalf("unknown: %s", g)
	}
	// The registry is a dependency, not an inference wrapper.
	if g := got([]string{"model-registry"}, false); g != "ERR model-registry is a dependency, not an inference wrapper" {
		t.Fatalf("inference-only registry: %s", g)
	}
	if g := got([]string{"nous", "model-registry"}, false); g != "ERR model-registry is a dependency, not an inference wrapper" {
		t.Fatalf("inference-only registry among others: %s", g)
	}

	// The registry must itself be production when it is included, but not for inference-only selections.
	frozenReg := mustLoad(t, strings.Replace(stdDoc, `"upstream": "internal", "status": "production"`, `"upstream": "internal", "status": "pending"`, 1))
	_, err := frozenReg.SelectWrappers(nil, true)
	if err == nil || !strings.Contains(err.Error(), "model-registry") || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("frozen registry: %v", err)
	}
	if sel, err := frozenReg.SelectWrappers(nil, false); err != nil || strings.Join(sel, ",") != "nvidia-python,nous,openrouter" {
		t.Fatalf("frozen registry, inference only: %v %v", sel, err)
	}
	noReg := mustLoad(t, `{"wrappers": {"nous": {"status": "production"}}}`)
	if _, err := noReg.SelectWrappers(nil, true); err == nil || err.Error() != "unknown wrapper: model-registry" {
		t.Fatalf("absent registry: %v", err)
	}
	// Nothing production: the error text; flipping one entry in the metadata alone changes the selection.
	none := mustLoad(t, `{"wrappers": {"nous": {"status": "pending"}, "model-registry": {"status": "production"}}}`)
	if _, err := none.SelectWrappers(nil, false); err == nil || err.Error() != "no production wrapper is enabled in wrappers.json" {
		t.Fatalf("empty: %v", err)
	}
	flipped := mustLoad(t, strings.Replace(stdDoc, `"upstream": "Nous Research", "status": "production"`, `"upstream": "Nous Research", "status": "pending"`, 1))
	if sel, err := flipped.SelectWrappers(nil, true); err != nil || strings.Join(sel, ",") != "nvidia-python,openrouter,model-registry" {
		t.Fatalf("flipped nous: %v %v", sel, err)
	}
	if _, err := flipped.SelectWrappers([]string{"nous"}, true); err == nil || !strings.Contains(err.Error(), "nous: status=pending") {
		t.Fatalf("flipped nous requested: %v", err)
	}
}

func TestC_DEPLOY_004_select_services_adds_the_dashboard_with_port_validation(t *testing.T) {
	names := func(s []Service) string {
		var n []string
		for _, x := range s {
			n = append(n, x.Name)
		}
		return strings.Join(n, ",")
	}
	run := func(doc string, req []string) (string, string) {
		s, err := New(repoWith(t, doc)).SelectServices(req)
		if err != nil {
			return "", err.Error()
		}
		return names(s), ""
	}
	// Default: providers + registry, dashboard last.
	if g, e := run(stdDoc, nil); g != "nvidia-python,nous,openrouter,model-registry,dashboard" || e != "" {
		t.Fatalf("default: %q %q", g, e)
	}
	// An explicit provider adds the registry and the dashboard (present in metadata, not requested).
	if g, e := run(stdDoc, []string{"nous"}); g != "nous,model-registry,dashboard" || e != "" {
		t.Fatalf("nous: %q %q", g, e)
	}
	// ['dashboard'] alone returns only the dashboard, with no registry.
	if g, e := run(stdDoc, []string{"dashboard"}); g != "dashboard" || e != "" {
		t.Fatalf("dashboard only: %q %q", g, e)
	}
	if g, e := run(stdDoc, []string{"dashboard", "nous"}); g != "nous,model-registry,dashboard" || e != "" {
		t.Fatalf("dashboard + nous: %q %q", g, e)
	}
	// A frozen provider among the requested names raises the frozen error.
	if _, e := run(stdDoc, []string{"dashboard", "blackbox"}); !strings.HasPrefix(e, "blackbox: status=pending; pending wrapper is frozen.") {
		t.Fatalf("dashboard + frozen: %q", e)
	}
	// Absent dashboard: silently omitted unless it was asked for.
	noDash := `{"wrappers": {"nous": {"status": "production", "port": 9102}, "model-registry": {"status": "production", "port": 9200}}}`
	if g, e := run(noDash, nil); g != "nous,model-registry" || e != "" {
		t.Fatalf("absent dashboard: %q %q", g, e)
	}
	if _, e := run(noDash, []string{"dashboard"}); e != "dashboard metadata is missing" {
		t.Fatalf("absent but requested: %q", e)
	}
	if _, e := run(noDash, []string{"nous", "dashboard"}); e != "dashboard metadata is missing" {
		t.Fatalf("absent but requested with nous: %q", e)
	}
	nullDash := strings.Replace(noDash, `}}}`, `}}, "dashboard": null}`, 1)
	if g, e := run(nullDash, nil); g != "nous,model-registry" || e != "" {
		t.Fatalf("null dashboard: %q %q", g, e)
	}

	withDash := func(dash string) string {
		return `{"wrappers": {"nous": {"status": "production", "port": 9102}, "frozen": {"status": "pending", "port": 9150}, "model-registry": {"status": "production", "port": 9200}}, "dashboard": ` + dash + `}`
	}
	bad := map[string]string{
		`{"status": "pending", "port": 9106}`:      "dashboard is not enabled for deployment",
		`{"port": 9106}`:                           "dashboard is not enabled for deployment",
		`"production"`:                             "dashboard is not enabled for deployment",
		`["production"]`:                           "dashboard is not enabled for deployment",
		`{"status": "production"}`:                 "invalid dashboard port",
		`{"status": "production", "port": true}`:   "invalid dashboard port",
		`{"status": "production", "port": "9106"}`: "invalid dashboard port",
		`{"status": "production", "port": 9106.5}`: "invalid dashboard port",
		`{"status": "production", "port": 0}`:      "invalid dashboard port",
		`{"status": "production", "port": 65536}`:  "invalid dashboard port",
		`{"status": "production", "port": -5}`:     "invalid dashboard port",
		// conflicts with an active, a frozen reserved and the registry port
		`{"status": "production", "port": 9102}`: "dashboard port conflicts with a reserved wrapper port",
		`{"status": "production", "port": 9150}`: "dashboard port conflicts with a reserved wrapper port",
		`{"status": "production", "port": 9200}`: "dashboard port conflicts with a reserved wrapper port",
	}
	for dash, want := range bad {
		if _, e := run(withDash(dash), nil); e != want {
			t.Errorf("dashboard %s: %q, want %q", dash, e, want)
		}
	}
	if g, e := run(withDash(`{"status": "production", "port": 65535}`), nil); g != "nous,model-registry,dashboard" || e != "" {
		t.Fatalf("max port: %q %q", g, e)
	}
	// A port compared numerically: 9102.0 in a wrapper entry still collides.
	floatPort := `{"wrappers": {"nous": {"status": "production", "port": 9102.0}, "model-registry": {"status": "production", "port": 9200}}, "dashboard": {"status": "production", "port": 9102}}`
	if _, e := run(floatPort, nil); e != "dashboard port conflicts with a reserved wrapper port" {
		t.Fatalf("float collision: %q", e)
	}
	// The selected dashboard service carries its metadata object.
	s, err := New(repoWith(t, stdDoc)).SelectServices([]string{"dashboard"})
	if err != nil || len(s) != 1 || s[0].Name != "dashboard" {
		t.Fatalf("%v %v", s, err)
	}
	if mod, _ := s[0].Obj.Str("module"); mod != "cmd/dashboard" {
		t.Fatalf("dashboard metadata lost: %v", s[0].Obj.Keys())
	}
	// Scope errors of the wrappers map win over the dashboard checks.
	if _, e := run(`{"dashboard": {"status": "production", "port": 9106}}`, nil); !strings.HasPrefix(e, "cannot load authoritative wrapper status") {
		t.Fatalf("missing wrappers key: %q", e)
	}
}

// cli runs the command in repo and returns stdout, stderr and the exit code.
func cli(repo string, args ...string) (string, string, int) {
	var out, errb bytes.Buffer
	code := Main(args, repo, &out, &errb)
	return out.String(), errb.String(), code
}

const frozenLines = "[wrapper-scope] opencode: pending/frozen; excluded without accessing provider files\n" +
	"[wrapper-scope] blackbox: pending/frozen; excluded without accessing provider files\n"

func TestC_DEPLOY_005_cli_names_install_and_json_formats(t *testing.T) {
	repo := repoWith(t, stdDoc)
	cases := []struct {
		name   string
		args   []string
		stdout string
		stderr string
		code   int
	}{
		{"default names", nil, "nvidia-python\nnous\nopenrouter\nmodel-registry\n", frozenLines, 0},
		{"explicit wrapper", []string{"--wrapper", "nous"}, "nous\nmodel-registry\n", frozenLines, 0},
		{"repeatable wrapper and alias", []string{"--wrapper", "openrouter", "--wrapper", "nvidia"}, "nvidia-python\nopenrouter\nmodel-registry\n", frozenLines, 0},
		{"equals syntax", []string{"--wrapper=nous", "--format=names"}, "nous\nmodel-registry\n", frozenLines, 0},
		{"inference only", []string{"--inference-only"}, "nvidia-python\nnous\nopenrouter\n", frozenLines, 0},
		{"abbreviated option", []string{"--inference", "--form", "names"}, "nvidia-python\nnous\nopenrouter\n", frozenLines, 0},
		{"install: registry first", []string{"--format", "install"},
			"model-registry|cmd/model-registry|wrapper-model-registry.service|http://127.0.0.1:9200/health\n" +
				"nvidia-python|cmd/nvidia-python|wrapper-nvidia-python.service|http://127.0.0.1:9101/health\n" +
				"nous|cmd/nous|wrapper-nous.service|http://127.0.0.1:9102/health\n" +
				"openrouter|cmd/openrouter|wrapper-openrouter.service|http://127.0.0.1:9103/health\n", frozenLines, 0},
		{"install with dashboard last", []string{"--format", "install", "--include-dashboard", "--wrapper", "nous"},
			"model-registry|cmd/model-registry|wrapper-model-registry.service|http://127.0.0.1:9200/health\n" +
				"nous|cmd/nous|wrapper-nous.service|http://127.0.0.1:9102/health\n" +
				"dashboard|cmd/dashboard|wrapper-dashboard.service|http://127.0.0.1:9106/health\n", frozenLines, 0},
		{"names with dashboard", []string{"--include-dashboard"}, "nvidia-python\nnous\nopenrouter\nmodel-registry\ndashboard\n", frozenLines, 0},
		{"dashboard only", []string{"--include-dashboard", "--wrapper", "dashboard"}, "dashboard\n", frozenLines, 0},
		{"json", []string{"--format", "json", "--wrapper", "nous"},
			`{"nous": {"port": 9102, "upstream": "Nous Research", "status": "production", "module": "cmd/nous"}, "model-registry": {"port": 9200, "upstream": "internal", "status": "production", "service_kind": "internal", "module": "cmd/model-registry"}}` + "\n",
			frozenLines, 0},
		{"json with dashboard", []string{"--format", "json", "--include-dashboard", "--wrapper", "dashboard"},
			`{"dashboard": {"port": 9106, "status": "production", "module": "cmd/dashboard"}}` + "\n", frozenLines, 0},
		// errors: exit 2, "[wrapper-scope][ERROR] <msg>", no frozen lines because the selection failed first
		{"frozen explicit", []string{"--wrapper", "blackbox"}, "",
			"[wrapper-scope][ERROR] blackbox: status=pending; pending wrapper is frozen. Do not read, analyze, edit, test, install, deploy, or probe this provider. An explicit wrapper flag does not reactivate it.\n", 2},
		{"unknown", []string{"--wrapper", "ghost"}, "", "[wrapper-scope][ERROR] unknown wrapper: ghost\n", 2},
		{"dashboard with inference-only", []string{"--include-dashboard", "--inference-only"}, "",
			"[wrapper-scope][ERROR] dashboard is a control service, not an inference wrapper\n", 2},
		{"registry with inference-only", []string{"--inference-only", "--wrapper", "model-registry"}, "",
			"[wrapper-scope][ERROR] model-registry is a dependency, not an inference wrapper\n", 2},
	}
	for _, c := range cases {
		out, errs, code := cli(repo, c.args...)
		if out != c.stdout || errs != c.stderr || code != c.code {
			t.Errorf("%s %v:\n stdout %q (want %q)\n stderr %q (want %q)\n code %d (want %d)", c.name, c.args, out, c.stdout, errs, c.stderr, code, c.code)
		}
	}
	// --repo-dir overrides the default repository.
	other := repoWith(t, `{"wrappers": {"only": {"status": "production"}, "model-registry": {"status": "production"}}}`)
	if out, errs, code := cli(repo, "--repo-dir", other); out != "only\nmodel-registry\n" || errs != "" || code != 0 {
		t.Fatalf("--repo-dir: %q %q %d", out, errs, code)
	}
	if out, _, code := cli(repo, "--repo-dir="+other, "--inference-only"); out != "only\n" || code != 0 {
		t.Fatalf("--repo-dir=: %q %d", out, code)
	}
}

func TestC_DEPLOY_005_cli_install_port_errors_json_encoding_and_argument_errors(t *testing.T) {
	// install: a bad port aborts with the documented text; lines already printed stay printed (Python prints one
	// line at a time) and the exit code is 2.
	bad := `{"wrappers": {"nous": {"status": "production", "port": 9102, "module": "cmd/nous"}, "alpha": {"status": "production", "port": true, "module": "cmd/alpha"},
	  "beta": {"status": "production", "port": 70000, "module": "cmd/beta"}, "model-registry": {"status": "production", "port": 9200, "module": "cmd/model-registry"}}}`
	out, errs, code := cli(repoWith(t, bad), "--format", "install", "--wrapper", "nous")
	if out != "model-registry|cmd/model-registry|wrapper-model-registry.service|http://127.0.0.1:9200/health\n"+
		"nous|cmd/nous|wrapper-nous.service|http://127.0.0.1:9102/health\n" || errs != "" || code != 0 {
		t.Fatalf("good subset: %q %q %d", out, errs, code)
	}
	out, errs, code = cli(repoWith(t, bad), "--format", "install", "--wrapper", "nous", "--wrapper", "alpha")
	if out != "model-registry|cmd/model-registry|wrapper-model-registry.service|http://127.0.0.1:9200/health\n"+
		"nous|cmd/nous|wrapper-nous.service|http://127.0.0.1:9102/health\n" ||
		errs != "[wrapper-scope][ERROR] invalid service port for alpha\n" || code != 2 {
		t.Fatalf("bool port: %q %q %d", out, errs, code)
	}
	if _, errs, code = cli(repoWith(t, bad), "--format", "install", "--wrapper", "beta"); errs != "[wrapper-scope][ERROR] invalid service port for beta\n" || code != 2 {
		t.Fatalf("range: %q %d", errs, code)
	}
	// names and json formats do not validate ports.
	if out, _, code = cli(repoWith(t, bad), "--wrapper", "alpha"); out != "alpha\nmodel-registry\n" || code != 0 {
		t.Fatalf("names ignores ports: %q %d", out, code)
	}

	// json.dumps defaults: ", " and ": " separators, ensure_ascii, floats repr, key order preserved.
	doc := `{"wrappers": {"nous": {"z": 1, "a": [1, 2.5, "é", null, true], "n": {"k": "v\n"}, "f": 1e2, "u": "\u2603", "status": "production"},
	  "model-registry": {"status": "production"}}}`
	out, _, code = cli(repoWith(t, doc), "--format", "json")
	want := `{"nous": {"z": 1, "a": [1, 2.5, "\u00e9", null, true], "n": {"k": "v\n"}, "f": 100.0, "u": "\u2603", "status": "production"}, "model-registry": {"status": "production"}}` + "\n"
	if out != want || code != 0 {
		t.Fatalf("json encoding:\n got %q\nwant %q", out, want)
	}

	// Fail-closed errors surface as exit 2 with the error line.
	missing := t.TempDir()
	if out, errs, code := cli(missing); out != "" || code != 2 || errs != "[wrapper-scope][ERROR] cannot load authoritative wrapper status: "+filepath.Join(missing, "wrappers.json")+"\n" {
		t.Fatalf("missing file: %q %q %d", out, errs, code)
	}
	if _, errs, code := cli(repoWith(t, `{"wrappers": {}}`)); code != 2 || !strings.HasPrefix(errs, "[wrapper-scope][ERROR] wrapper metadata is missing or empty: ") {
		t.Fatalf("empty: %q %d", errs, code)
	}

	// Argument errors are usage errors with exit 2 (argparse) and print nothing to stdout.
	repo := repoWith(t, stdDoc)
	for _, args := range [][]string{{"--format", "yaml"}, {"--bogus"}, {"extra"}, {"--wrapper"}, {"--format"}, {"--repo-dir"}, {"--inference-only=1"}} {
		out, errs, code := cli(repo, args...)
		if out != "" || code != 2 || !strings.Contains(errs, "wrapper-scope: error:") {
			t.Errorf("%v: %q %q %d", args, out, errs, code)
		}
	}
	if out, _, code := cli(repo, "--help"); code != 0 || !strings.HasPrefix(out, "usage: wrapper-scope") {
		t.Fatalf("help: %q %d", out, code)
	}
}

func TestC_CONTRACT_001_active_scope_is_wrappers_json_status_and_coarena_is_absent(t *testing.T) {
	// The reference-shaped fixture (tests/scenarios/WP14/wrappers.json): the owner-excluded provider is not listed.
	raw, err := os.ReadFile(filepath.Join("..", "..", "tests", "scenarios", "WP14", "wrappers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "coarena") {
		t.Fatal("the fixture must not mention the excluded provider")
	}
	repo := repoWith(t, string(raw))
	w, err := New(repo).Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Production(true); !reflect.DeepEqual(got, []string{"nvidia-python", "nous", "openrouter", "model-registry"}) {
		t.Fatalf("active set: %v", got)
	}
	if got := w.Frozen(); !reflect.DeepEqual(got, []string{"opencode", "blackbox"}) {
		t.Fatalf("frozen set: %v", got)
	}
	// Pending providers are frozen even when named explicitly: exit 2 and "pending wrapper is frozen" on stderr.
	for _, name := range []string{"opencode", "blackbox"} {
		out, errs, code := cli(repo, "--wrapper", name)
		if code != 2 || out != "" || !strings.Contains(errs, "pending wrapper is frozen") || !strings.Contains(errs, name+": status=pending") {
			t.Errorf("%s: %q %q %d", name, out, errs, code)
		}
		if _, errs, code := cli(repo, "--wrapper", name, "--include-dashboard"); code != 2 || !strings.Contains(errs, "pending wrapper is frozen") {
			t.Errorf("%s with dashboard: %q %d", name, errs, code)
		}
	}
	// Active names come out in wrappers.json order; the dependency registry sorts first only in the install format.
	if out, errs, code := cli(repo); out != "nvidia-python\nnous\nopenrouter\nmodel-registry\n" || code != 0 || errs != frozenLines {
		t.Fatalf("names: %q %q %d", out, errs, code)
	}
	if out, _, _ := cli(repo, "--format", "install"); !strings.HasPrefix(out, "model-registry|") {
		t.Fatalf("install order: %q", out)
	}
	// The dashboard control service is separate from the wrappers map and its port does not collide.
	if out, _, code := cli(repo, "--include-dashboard", "--wrapper", "dashboard", "--format", "install"); out != "dashboard|cmd/dashboard|wrapper-dashboard.service|http://127.0.0.1:9106/health\n" || code != 0 {
		t.Fatalf("dashboard service: %q %d", out, code)
	}
	// Invalid or empty wrappers.json fails closed with the documented text.
	for _, doc := range []string{`{`, `{"wrappers": {}}`, ``} {
		_, errs, code := cli(repoWith(t, doc))
		if code != 2 || !(strings.Contains(errs, "cannot load authoritative wrapper status") || strings.Contains(errs, "wrapper metadata is missing or empty")) {
			t.Errorf("%q: %q %d", doc, errs, code)
		}
	}
	// A provider flipped to production in metadata alone becomes eligible (and no other source matters).
	flipped := strings.Replace(string(raw), `"status": "pending",
      "maintenance": "frozen"
    },
    "blackbox"`, `"status": "production",
      "maintenance": "frozen"
    },
    "blackbox"`, 1)
	if flipped == string(raw) {
		t.Fatal("fixture shape changed; update the flip")
	}
	if out, _, code := cli(repoWith(t, flipped), "--wrapper", "opencode"); code != 0 || out != "opencode\nmodel-registry\n" {
		t.Fatalf("flipped opencode: %q %d", out, code)
	}
}
