// Parity: docs/architecture/CORE_V2_DESIGN.md:283-291 (section 5.3 rules 1 and 3: the isolated Python reads nothing from the reference tree or from host directories outside the copy) | enabling WP09, owns no contract IDs
package runner

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

func TestVerifyImportReport(t *testing.T) {
	copyDir := t.TempDir()
	rep := func(path, files []string) []byte {
		b, _ := json.Marshal(map[string]interface{}{"path": path, "prefixes": []string{"/usr"}, "files": files, "pruned": []string{}, "refused": []string{}})
		return b
	}
	good := rep(
		[]string{filepath.Join(copyDir, "nous"), copyDir, "/usr/lib/python311.zip", "/usr/lib/python3.11", "/usr/lib/python3/dist-packages"},
		[]string{filepath.Join(copyDir, "nous", "src", "main.py"), "/usr/lib/python3.11/json/__init__.py"})
	if err := VerifyImportReport(good, copyDir); err != nil {
		t.Fatalf("a clean report must pass: %v", err)
	}
	for name, raw := range map[string][]byte{
		"model-fetcher-on-path": rep([]string{copyDir, "/root/project/model_fetcher"}, nil),
		"reference-on-path":     rep([]string{copyDir, "/root/wrapper/model_fetcher"}, nil),
		"catalog-module-file":   rep([]string{copyDir}, []string{"/root/project/model_fetcher/catalog_queries.py"}),
		"reference-module-file": rep([]string{copyDir}, []string{"/root/wrapper/common/auth.py"}),
		"relative-entry":        rep([]string{"src"}, nil),
		"empty-entry":           rep([]string{""}, nil),
		"sibling-of-the-copy":   rep([]string{copyDir + "-other"}, nil),
		"traversal-out-of-copy": rep([]string{filepath.Join(copyDir, "..", "elsewhere")}, nil),
		"empty-report":          []byte(`{}`),
		"not-json":              []byte(`nope`),
	} {
		if err := VerifyImportReport(raw, copyDir); err == nil {
			t.Errorf("%s: the report must be refused", name)
		}
	}
	// a symlink inside the copy that points at the reference tree resolves out of it
	link := filepath.Join(copyDir, "linked")
	if err := os.Symlink("/root/wrapper", link); err == nil {
		if err := VerifyImportReport(rep([]string{link}, nil), copyDir); err == nil {
			t.Errorf("a symlink to the reference tree must be refused")
		}
	}
}

// fakeCopy builds a minimal isolated "copy" with a tiny ASGI service at
// nous/src/main.py. At import it behaves like the reference's catalog
// integration (puts CATALOG_REPO on sys.path and imports catalog_queries); on
// every request it answers what it found and runs `git rev-parse HEAD` in a
// real repository the test created.
func fakeCopy(t *testing.T) (copyDir, catalogDir, repo string) {
	t.Helper()
	base := t.TempDir()
	copyDir = filepath.Join(base, "copy")
	catalogDir = filepath.Join(base, "model_fetcher")
	repo = filepath.Join(base, "repo")
	for _, d := range []string{filepath.Join(copyDir, "nous", "src"), catalogDir, repo} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, body string) {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(catalogDir, "catalog_queries.py"), "MARKER = 'host catalog'\n")
	write(filepath.Join(catalogDir, "env_config.py"), "def free_only():\n    return False\n")
	write(filepath.Join(copyDir, "nous", "src", "main.py"), `import json, os, subprocess, sys
repo = os.environ.get("CATALOG_REPO", "")
if repo and repo not in sys.path:
    sys.path.insert(0, repo)
try:
    import catalog_queries
    HAS = True
except ImportError:
    HAS = False

async def app(scope, receive, send):
    if scope["type"] != "http":
        return
    r = subprocess.run(["git", "rev-parse", "HEAD"], cwd=os.environ["PROBE_REPO"], capture_output=True)
    body = json.dumps({"has_catalog": HAS, "git_rc": r.returncode, "git_dir": os.environ.get("GIT_DIR", "")}).encode()
    await send({"type": "http.response.start", "status": 200, "headers": [(b"content-type", b"application/json")]})
    await send({"type": "http.response.body", "body": body})
`)
	return copyDir, catalogDir, repo
}

func needPythonUvicorn(t *testing.T) string {
	t.Helper()
	py, err := pythonExe()
	if err != nil {
		t.Skip("python3 not available")
	}
	if err := exec.Command(py, "-I", "-c", "import uvicorn").Run(); err != nil {
		t.Skip("uvicorn not installed")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	return py
}

func gitInit(t *testing.T, repo string) {
	t.Helper()
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + repo, "GIT_CONFIG_NOSYSTEM=1"}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x"}, {"rev-parse", "HEAD"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("cannot prepare a git repository: git %v: %v %s", args, err, out)
		}
	}
}

type probe struct {
	HasCatalog bool   `json:"has_catalog"`
	GitRC      int    `json:"git_rc"`
	GitDir     string `json:"git_dir"`
}

// startFake launches the launcher over the fake copy with the runner's own
// environment and returns the service answer plus the raw import report.
func startFake(t *testing.T, py, copyDir, repo string, tweak func(envSet func(k, v string))) (probe, []byte, string) {
	t.Helper()
	sc, err := scenario.Parse([]byte(`{"id":"iso","service":"nous","keys":1,"requests":[{"name":"r","path":"/x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := baseEnv(dir, sc, svcTable["nous"], "http://127.0.0.1:1")
	env.Set("PROBE_REPO", repo)
	if tweak != nil {
		tweak(func(k, v string) { env.Set(k, v) })
	}
	launcher, err := writeLauncher(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	wdir := filepath.Join(copyDir, "nous")
	p, err := start(launchSpec{Bin: py, Args: []string{"-I", "-B", launcher, copyDir, wdir, "127.0.0.1"}, Dir: wdir, PortFlag: "--port"}, env)
	if err != nil {
		t.Fatalf("starting the fake service: %v", err)
	}
	defer p.Stop()
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(p.URL + "/probe")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var pr probe
	if err := json.Unmarshal(body, &pr); err != nil {
		t.Fatalf("probe answer %q: %v", body, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ImportReportName))
	if err != nil {
		t.Fatalf("the launcher wrote no import report: %v", err)
	}
	return pr, raw, dir
}

// TestIsolatedPythonNeverUsesHostCatalogCode proves the launcher makes the
// optional catalog packages unimportable whatever CATALOG_REPO says (the
// reference would otherwise load /root/project/model_fetcher on this host and
// register catalog routes), and that the import report proves nothing outside
// the copy was loaded.
func TestIsolatedPythonNeverUsesHostCatalogCode(t *testing.T) {
	py := needPythonUvicorn(t)
	copyDir, catalogDir, repo := fakeCopy(t)
	gitInit(t, repo)

	// the runner's own environment: CATALOG_REPO is pinned to an empty directory
	pr, raw, _ := startFake(t, py, copyDir, repo, nil)
	if pr.HasCatalog {
		t.Fatalf("catalog_queries was importable in the isolated service")
	}
	if err := VerifyImportReport(raw, copyDir); err != nil {
		t.Fatalf("clean launch: %v", err)
	}

	// even when something points CATALOG_REPO at a real host checkout (bypassing
	// the pin) and the application puts it on sys.path, the import guard refuses
	// the module, the polluted entry is pruned, and both are reported
	pr, raw, _ = startFake(t, py, copyDir, repo, func(set func(k, v string)) { set("CATALOG_REPO", catalogDir) })
	if pr.HasCatalog {
		t.Fatalf("catalog_queries was importable although CATALOG_REPO pointed at a host checkout")
	}
	if err := VerifyImportReport(raw, copyDir); err != nil {
		t.Fatalf("after pruning, the report must be clean: %v", err)
	}
	var rep importReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	if !contains(rep.Pruned, catalogDir) || !contains(rep.Refused, "catalog_queries") {
		t.Fatalf("the report must show what was pruned and refused: %s", raw)
	}
	for _, p := range rep.Path {
		if strings.HasPrefix(p, catalogDir) {
			t.Fatalf("the host catalog directory is still on sys.path: %v", rep.Path)
		}
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// TestIsolatedPythonCannotUseGit proves git, which the reference runs for its
// build identity with the reference tree as the fallback cwd, fails at once in
// the isolated environment even inside a real repository, so it can never read
// or touch a repository (and git_commit is the same "unknown" on every host).
func TestIsolatedPythonCannotUseGit(t *testing.T) {
	py := needPythonUvicorn(t)
	copyDir, _, repo := fakeCopy(t)
	gitInit(t, repo)
	pr, _, _ := startFake(t, py, copyDir, repo, nil)
	if pr.GitRC == 0 {
		t.Fatalf("git rev-parse HEAD succeeded inside a real repository: the isolated environment does not neutralise git")
	}
	if pr.GitDir == "" || strings.HasPrefix(pr.GitDir, repo) {
		t.Fatalf("GIT_DIR must name a non-existent run-directory path, got %q", pr.GitDir)
	}
	if _, err := os.Stat(pr.GitDir); err == nil {
		t.Fatalf("GIT_DIR %s must not exist", pr.GitDir)
	}
}

// TestHardenedEnvironmentCannotBeOverriddenByScenarios checks the pins that keep
// git and the catalog away from the host are applied after the scenario's own
// env, and that the launch environment carries them for both sides.
func TestHardenedEnvironmentCannotBeOverriddenByScenarios(t *testing.T) {
	sc, err := scenario.Parse([]byte(`{"id":"iso2","service":"nous","keys":1,"env":{"GIT_DIR":"/somewhere","CATALOG_REPO":"/elsewhere","GIT_OPTIONAL_LOCKS":"1"},"requests":[{"name":"r","path":"/x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := baseEnv(dir, sc, svcTable["nous"], "http://127.0.0.1:1")
	want := map[string]string{
		"GIT_DIR": filepath.Join(dir, "no-such-git-dir"), "GIT_OPTIONAL_LOCKS": "0", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL": "/dev/null", "CATALOG_REPO": filepath.Join(dir, "no-catalog"),
		"WRAPPERDIFF_IMPORT_REPORT": filepath.Join(dir, ImportReportName),
	}
	for k, v := range want {
		if got := env.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if _, err := os.Stat(env.Get("GIT_DIR")); err == nil {
		t.Errorf("GIT_DIR must not exist")
	}
	if st, err := os.Stat(env.Get("CATALOG_REPO")); err != nil || !st.IsDir() {
		t.Errorf("CATALOG_REPO must be an empty directory: %v", err)
	}
}
