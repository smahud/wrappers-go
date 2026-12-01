// Parity: conftest.py:1-125, common/wrapper_scope.py:1-150, tests/test_wrapper_scope.py:62-208 | DEPLOY-007
package isolation

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const metadata = `{"wrappers": {
  "nvidia-python": {"status": "production", "port": 9101},
  "nous": {"status": "production", "port": 9102},
  "openrouter": {"status": "production", "port": 9103},
  "blackbox": {"status": "pending", "port": 9104},
  "opencode": {"status": "pending", "port": 9105},
  "model-registry": {"status": "production", "port": 9200}
}, "dashboard": {"status": "production", "port": 9106}}`

func metaRepo(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "wrappers.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// DEPLOY-007 (b)/(c)/(d) and the status-only selection rules of wrapper_scope.
func TestC_DEPLOY_007_scope_status_controls_selection(t *testing.T) {
	repo := metaRepo(t, metadata)
	s, err := LoadScope(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.Production(), ","); got != "nvidia-python,nous,openrouter,model-registry" {
		t.Errorf("production = %s", got)
	}
	if got := strings.Join(s.Frozen(), ","); got != "blackbox,opencode" {
		t.Errorf("frozen = %s", got)
	}
	sel, err := s.Select([]string{"nous", "nvidia"})
	if err != nil || strings.Join(sel, ",") != "nvidia-python,nous,model-registry" {
		t.Errorf("select = %v %v", sel, err)
	}
	// inference-only: the registry is a dependency, not an inference wrapper
	if sel, err := s.SelectInference(nil); err != nil || strings.Join(sel, ",") != "nvidia-python,nous,openrouter" {
		t.Errorf("inference default = %v %v", sel, err)
	}
	if sel, err := s.SelectInference([]string{"nous"}); err != nil || strings.Join(sel, ",") != "nous" {
		t.Errorf("inference nous = %v %v", sel, err)
	}
	if _, err := s.SelectInference([]string{"nous", "model-registry"}); err == nil ||
		err.Error() != "model-registry is a dependency, not an inference wrapper" {
		t.Errorf("inference registry request: %v", err)
	}
	for _, name := range []string{"blackbox", "opencode"} {
		_, err := s.Select([]string{name})
		if err == nil || !strings.Contains(err.Error(), "pending wrapper is frozen") || !strings.Contains(err.Error(), name+": status=pending") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := s.Select([]string{"nous", name}); err == nil {
			t.Errorf("%s slipped through a mixed selection", name)
		}
	}
	if _, err := s.RequireProduction("nope"); err == nil || !strings.Contains(err.Error(), "unknown wrapper") {
		t.Errorf("unknown: %v", err)
	}
	// changing the metadata status alone changes the scope
	repo2 := metaRepo(t, strings.Replace(metadata, `"nous": {"status": "production"`, `"nous": {"status": "pending"`, 1))
	s2, _ := LoadScope(repo2)
	if got := strings.Join(s2.Production(), ","); got != "nvidia-python,openrouter,model-registry" {
		t.Errorf("after status change: %s", got)
	}
	if _, err := s2.RequireProduction("nous"); err == nil || !strings.Contains(err.Error(), "nous: status=pending") {
		t.Errorf("nous still enabled: %v", err)
	}
	// fail closed on invalid metadata
	for name, bad := range map[string]string{"empty-object": "{}", "not-json": "nope", "no-status": `{"wrappers": {"a": {}}}`,
		"bad-name": `{"wrappers": {"A_b": {"status": "production"}}}`, "empty-wrappers": `{"wrappers": {}}`, "array": `{"wrappers": []}`} {
		if _, err := LoadScope(metaRepo(t, bad)); err == nil {
			t.Errorf("%s: invalid metadata accepted", name)
		}
	}
	if _, err := LoadScope(t.TempDir()); err == nil || !strings.Contains(err.Error(), "cannot load authoritative wrapper status") {
		t.Errorf("missing file: %v", err)
	}
	if _, err := (&Scope{status: map[string]string{"a": "pending"}, order: []string{"a"}}).SelectInference(nil); err == nil || !strings.Contains(err.Error(), "no production wrapper") {
		t.Errorf("empty scope: %v", err)
	}
}

// DEPLOY-007 (a): the open guard raises before any file I/O.
func TestC_DEPLOY_007_open_guard_blocks_before_read(t *testing.T) {
	repo := metaRepo(t, metadata)
	s, _ := LoadScope(repo)
	for _, name := range []string{"blackbox", "opencode"} {
		// the file does not exist: a block (not ENOENT) proves nothing was opened
		path := filepath.Join(repo, name, "src", "main.py")
		err := s.CheckOpen(path)
		want := name + ": frozen provider file access blocked before read by wrappers.json"
		if err == nil || err.Error() != want {
			t.Errorf("CheckOpen(%s) = %v, want %q", path, err, want)
		}
		if _, err := s.ReadFile(path); err == nil || err.Error() != want {
			t.Errorf("ReadFile(%s) = %v", path, err)
		}
	}
	// production providers and unrelated paths pass the guard (then fail only on I/O)
	if err := s.CheckOpen(filepath.Join(repo, "nous", "src", "main.py")); err != nil {
		t.Errorf("production path blocked: %v", err)
	}
	if err := s.CheckOpen("/etc/hostname"); err != nil {
		t.Errorf("outside path blocked: %v", err)
	}
	// a bare relative single name has no parent and is ignored (fixture cleanup)
	if err := s.CheckOpen("blackbox"); err != nil {
		t.Errorf("single relative name blocked: %v", err)
	}
	if _, err := s.ReadFile(filepath.Join(repo, "wrappers.json")); err != nil {
		t.Errorf("metadata read blocked: %v", err)
	}
}

// DEPLOY-007 (b)/(c): collection arguments and directories.
func TestC_DEPLOY_007_collection_excludes_frozen_dirs(t *testing.T) {
	repo := metaRepo(t, metadata)
	s, _ := LoadScope(repo)
	err := s.CheckArgs([]string{filepath.Join(repo, "nous"), filepath.Join(repo, "opencode", "tests") + "::TestX"})
	want := "opencode: pending provider wrapper is frozen by wrappers.json; collection is excluded"
	if err == nil || err.Error() != want {
		t.Errorf("CheckArgs = %v, want %q", err, want)
	}
	if err := s.CheckArgs([]string{filepath.Join(repo, "nous"), "internal/..."}); err != nil {
		t.Errorf("production args refused: %v", err)
	}
	if !s.IgnoreDir(filepath.Join(repo, "blackbox")) || !s.IgnoreDir(filepath.Join(repo, "blackbox", "sub")) {
		t.Error("frozen dir not ignored")
	}
	if s.IgnoreDir(filepath.Join(repo, "nous")) || s.IgnoreDir("/tmp") {
		t.Error("production dir ignored")
	}
}

type skipRecorder struct{ msg string }

func (s *skipRecorder) Helper() {}
func (s *skipRecorder) Skipf(f string, a ...interface{}) {
	s.msg = f + "|" + strings.Join(toStrings(a), ",")
}
func toStrings(a []interface{}) []string {
	var o []string
	for _, x := range a {
		o = append(o, x.(string))
	}
	return o
}

// DEPLOY-007 (d): tests that reference a frozen provider are skipped with the reference reason.
func TestC_DEPLOY_007_frozen_provider_tests_are_skipped(t *testing.T) {
	s, _ := LoadScope(metaRepo(t, metadata))
	r := &skipRecorder{}
	s.SkipIfFrozen(r, "nous", "blackbox")
	if !strings.HasSuffix(r.msg, SkipReason) {
		t.Errorf("skip message %q", r.msg)
	}
	if !strings.Contains(SkipReason, "Pending provider wrapper is frozen by wrappers.json; source access and testing are excluded.") ||
		!strings.Contains(SkipReason, "Existing mixed-provider checks are deferred as a whole.") {
		t.Errorf("reason text drifted: %q", SkipReason)
	}
	r = &skipRecorder{}
	s.SkipIfFrozen(r, "nous", "openrouter")
	if r.msg != "" {
		t.Error("production-only test skipped")
	}
}

// DEPLOY-007: explicit --wrapper flags exit 2 before any work.
func TestC_DEPLOY_007_cli_guard_exits_2_before_any_work(t *testing.T) {
	repo := metaRepo(t, metadata)
	for _, name := range []string{"blackbox", "opencode"} {
		var stderr bytes.Buffer
		if code := GuardCLI(repo, []string{name}, &stderr); code != 2 {
			t.Errorf("%s: exit %d", name, code)
		}
		if !strings.Contains(stderr.String(), "pending wrapper is frozen") || !strings.HasPrefix(stderr.String(), "[wrapper-scope][ERROR] ") {
			t.Errorf("%s: stderr %q", name, stderr.String())
		}
	}
	var stderr bytes.Buffer
	if code := GuardCLI(repo, []string{"nous"}, &stderr); code != 0 || stderr.Len() != 0 {
		t.Errorf("production wrapper: %d %q", code, stderr.String())
	}
	if code := GuardCLI(repo, nil, &stderr); code != 0 {
		t.Errorf("default selection: %d", code)
	}
	if code := GuardCLI(t.TempDir(), []string{"nous"}, &stderr); code != 2 {
		t.Errorf("missing metadata must fail closed, got %d", code)
	}
	// the guard writes nothing into the repo
	ents, _ := os.ReadDir(repo)
	if len(ents) != 1 {
		t.Errorf("guard created files: %v", ents)
	}
}

// DEPLOY-007: METRICS_SNAPSHOT_FILE is isolated to a temp dir for tests.
func TestC_DEPLOY_007_metrics_snapshot_is_isolated(t *testing.T) {
	e := NewEnv(t)
	got := e.Get("METRICS_SNAPSHOT_FILE")
	if got == "" || !strings.HasPrefix(got, e.Dir) || strings.Contains(got, "/root/") {
		t.Errorf("METRICS_SNAPSHOT_FILE = %q", got)
	}
}

// DEPLOY-007: the registry dependency cannot be silently omitted (reference
// test_registry_dependency_cannot_be_silently_omitted).
func TestC_DEPLOY_007_registry_dependency_cannot_be_silently_omitted(t *testing.T) {
	frozenReg := strings.Replace(metadata, `"model-registry": {"status": "production"`, `"model-registry": {"status": "pending"`, 1)
	s, err := LoadScope(metaRepo(t, frozenReg))
	if err != nil {
		t.Fatal(err)
	}
	for name, sel := range map[string][]string{"default": nil, "explicit": {"nous", "nvidia"}} {
		_, err := s.Select(sel)
		if err == nil || !strings.Contains(err.Error(), "model-registry: status=pending; pending wrapper is frozen") {
			t.Errorf("%s: frozen registry accepted: %v", name, err)
		}
	}
	var stderr bytes.Buffer
	if code := GuardCLI(metaRepo(t, frozenReg), []string{"nous"}, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "model-registry") {
		t.Errorf("GuardCLI with frozen registry: %d %q", code, stderr.String())
	}
	// the inference-only variant does not depend on the registry
	if sel, err := s.SelectInference([]string{"nous"}); err != nil || strings.Join(sel, ",") != "nous" {
		t.Errorf("inference-only with frozen registry = %v %v", sel, err)
	}
	var stderr2 bytes.Buffer
	if code := GuardCLIInference(metaRepo(t, frozenReg), []string{"nous"}, &stderr2); code != 0 {
		t.Errorf("GuardCLIInference: %d %q", code, stderr2.String())
	}
	var stderr3 bytes.Buffer
	if code := GuardCLIInference(metaRepo(t, metadata), []string{"model-registry"}, &stderr3); code != 2 ||
		!strings.Contains(stderr3.String(), "dependency, not an inference wrapper") {
		t.Errorf("GuardCLIInference registry: %d %q", code, stderr3.String())
	}
}

// A relative repo must resolve to an absolute ROOT (the reference uses Path(__file__).resolve()),
// otherwise the open hook, the collection-arg check and ignore-collect would all fail open.
func TestC_DEPLOY_007_relative_repo_still_blocks_frozen_providers(t *testing.T) {
	repo := metaRepo(t, metadata)
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	for _, rel := range []string{".", "./", "."} {
		s, err := LoadScope(rel)
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(s.Repo) {
			t.Errorf("Repo %q is not absolute", s.Repo)
		}
		for _, frozen := range []string{"blackbox", "opencode"} {
			rp := filepath.Join(frozen, "src", "main.py")
			if s.CheckOpen(rp) == nil || s.CheckOpen(filepath.Join(repo, rp)) == nil {
				t.Errorf("CheckOpen let %s through for LoadScope(%q)", frozen, rel)
			}
			if s.CheckArgs([]string{frozen + "/x"}) == nil || s.CheckArgs([]string{rp + "::test_a"}) == nil {
				t.Errorf("CheckArgs let %s through for LoadScope(%q)", frozen, rel)
			}
			if !s.IgnoreDir(frozen) {
				t.Errorf("IgnoreDir(%s) = false for LoadScope(%q)", frozen, rel)
			}
		}
		if s.IgnoreDir("nous") || s.CheckOpen(filepath.Join("nous", "src", "main.py")) != nil || s.CheckArgs([]string{"nous/x"}) != nil {
			t.Errorf("production provider blocked for LoadScope(%q)", rel)
		}
	}
}
