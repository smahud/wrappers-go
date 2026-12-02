// Parity: docs/architecture/CORE_V2_DESIGN.md:283-293, 491 (section 5.3 rules 1-2, 6.6 WP09 required tests) | enabling WP09, owns no contract IDs
package refcopy

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// removed is the removed provider name, built in two pieces (archlint R10 allows
// it in tests, the pieces keep this file greppable-clean as well).
const removed = "coar" + "ena"

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeSource builds a synthetic reference tree that holds every kind of denied
// file next to allowed ones.
func fakeSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	for _, f := range []string{
		"common/auth.py", "common/model/identity.py", "common/dashboard_template.html",
		"nvidia-python/__init__.py", "nvidia-python/src/main.py", "nvidia-python/src/key_pool.py",
		"nous/__init__.py", "nous/src/main.py", "openrouter/__init__.py", "openrouter/src/main.py",
		"dashboard/__init__.py", "dashboard/app.py", "dashboard/index.html", "model-registry/service.py", "model-registry/manifests/a.json",
	} {
		write(t, filepath.Join(src, f), "# "+f+"\n")
	}
	// denied names, inside the allowed directories and outside of them
	for _, f := range []string{
		"common/.env", "common/.env.local", "common/cred/token.txt", "common/state.db", "common/state.db-wal", "common/run.log", "common/run.log.1",
		"common/" + removed + "/x.py", "common/blackbox/x.py", "common/opencode/x.py", "common/runtime/x", "common/__pycache__/a.pyc",
		"common/auth.py.bak-20261014", "common/.git/config", "nvidia-python/src/main.py.bak-1", "nvidia-python/src/metrics.db",
		"nvidia-python/src/__pycache__/m.pyc", "model-registry/manifests/providers/" + removed + "/x",
		"model-registry/registry-state.db", "model-registry/registry.log",
		"nvidia-python/metrics.db", "nvidia-python/nvidia_py.log", ".env", "cred/k.db", removed + "/x.py",
	} {
		write(t, filepath.Join(src, f), "SECRET=do-not-copy\n")
	}
	// a symlink must never be followed
	if err := os.Symlink("/etc/hostname", filepath.Join(src, "common", "link.txt")); err != nil {
		t.Fatal(err)
	}
	return src
}

func relFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			r, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(r))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func TestBuildCopiesOnlyAllowListedAndNothingDenied(t *testing.T) {
	src := fakeSource(t)
	dst := filepath.Join(t.TempDir(), "copy")
	c, err := Build(Options{Source: src, Dest: dst})
	if err != nil {
		t.Fatal(err)
	}
	got := relFiles(t, dst)
	want := []string{
		"common/auth.py", "common/dashboard_template.html", "common/model/identity.py",
		"dashboard/__init__.py", "dashboard/app.py", "dashboard/index.html",
		"model-registry/manifests/a.json", "model-registry/service.py",
		"nous/__init__.py", "nous/src/main.py",
		"nvidia-python/__init__.py", "nvidia-python/src/key_pool.py", "nvidia-python/src/main.py",
		"openrouter/__init__.py", "openrouter/src/main.py", "wrappers.json",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("copied files differ:\n got %v\nwant %v", got, want)
	}
	for _, f := range got {
		b, _ := os.ReadFile(filepath.Join(dst, f))
		if strings.Contains(string(b), "do-not-copy") {
			t.Fatalf("%s holds content of a denied file", f)
		}
	}
	if len(c.Skipped) < 15 {
		t.Fatalf("expected the denied names to be reported as skipped, got %v", c.Skipped)
	}
	if bad, err := Scan(dst); err != nil || len(bad) != 0 {
		t.Fatalf("fresh copy must scan clean: %v %v", bad, err)
	}
}

func TestPostCopyScanFailsOnPlantedDeniedFiles(t *testing.T) {
	src := fakeSource(t)
	for _, planted := range []string{".env", "x.db", "x.log", removed + "/x.py", ".env.production", "cred/k", "blackbox/a", "m.db-wal", "notes.bak-1"} {
		dst := filepath.Join(t.TempDir(), "copy")
		if _, err := Build(Options{Source: src, Dest: dst}); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dst, "common", planted), "x")
		bad, err := Scan(dst)
		if err != nil {
			t.Fatal(err)
		}
		if len(bad) != 1 || !strings.Contains(bad[0], strings.SplitN(planted, "/", 2)[0]) {
			t.Fatalf("planted %q: scan reported %v", planted, bad)
		}
	}
}

func TestScanFindsSymlinksAndNeverOpensFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.py"), "ok")
	// an unreadable denied file must still be reported by name only
	p := filepath.Join(dir, "secret.db")
	write(t, p, "x")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.py", filepath.Join(dir, "link.py")); err != nil {
		t.Fatal(err)
	}
	bad, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) != 2 {
		t.Fatalf("want the database and the symlink, got %v", bad)
	}
}

func TestBuildRefusesDestinationUnderTheReferenceAndOverlaps(t *testing.T) {
	src := fakeSource(t)
	for _, dst := range []string{Reference + "/copy", Reference, Reference + "/../wrapper/x"} {
		if _, err := Build(Options{Source: src, Dest: dst}); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Fatalf("dest %s must be refused, got %v", dst, err)
		}
	}
	if _, err := Build(Options{Source: src, Dest: filepath.Join(src, "inside")}); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("a destination inside the source must be refused, got %v", err)
	}
	full := t.TempDir()
	write(t, filepath.Join(full, "x"), "x")
	if _, err := Build(Options{Source: src, Dest: full}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("a non-empty destination must be refused, got %v", err)
	}
}

func TestGuardResolvesSymlinksIntoTheReference(t *testing.T) {
	if _, err := os.Stat(Reference); err != nil {
		t.Skip("reference tree absent")
	}
	link := filepath.Join(t.TempDir(), "to-ref")
	if err := os.Symlink(Reference, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{Reference, Reference + "/common", link, filepath.Join(link, "common", "auth.py"), filepath.Join(link, "not-yet", "created")} {
		if err := Guard(p); err == nil {
			t.Fatalf("Guard(%s) must refuse", p)
		}
	}
	if err := GuardList("/tmp:" + link); err == nil {
		t.Fatal("GuardList must refuse a PYTHONPATH entry resolving under the reference")
	}
	if err := Guard(t.TempDir(), ""); err != nil {
		t.Fatalf("a temp dir is fine: %v", err)
	}
}

func TestDenyReasonTable(t *testing.T) {
	denied := []string{".env", ".ENV", ".env.local", "cred", "x.db", "x.db-shm", "x.db-wal", "a.log", "a.log.1", "blackbox", "OpenCode", removed, "runtime",
		"__pycache__", "m.pyc", "main.py.bak-20261014", "main.bak", ".git", ".gitignore", "k.pem", "k.key", "x.sqlite", "x.sqlite3"}
	for _, n := range denied {
		if DenyReason(n) == "" {
			t.Errorf("%q must be denied", n)
		}
	}
	for _, n := range []string{"main.py", "env.py", "environment.py", "catalog.json", "index.html", "logging_utils.py", "dblib.py", "keypool.py", ".env_example_not", "model.py"} {
		// ".env_example_not" is not ".env" nor ".env." prefixed
		if r := DenyReason(n); r != "" {
			t.Errorf("%q must be allowed, denied as %q", n, r)
		}
	}
	if r, bad := DeniedPath("common/a/.env.x/b.py"); !bad || r == "" {
		t.Fatal("a denied directory component must deny the path")
	}
}

func TestMutateAppliesExactlyOnceInsideTheCopy(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "copy")
	if _, err := Build(Options{Source: fakeSource(t), Dest: dst}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dst, "common", "auth.py"), "a = 'Unauthorized'\nb = 'x'\n")
	if err := Mutate(dst, Mutation{File: "common/auth.py", Old: "'Unauthorized'", New: "'nope'"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dst, "common", "auth.py"))
	if !strings.Contains(string(b), "'nope'") || strings.Contains(string(b), "Unauthorized") {
		t.Fatalf("mutation not applied: %s", b)
	}
	for _, m := range []Mutation{
		{File: "common/auth.py", Old: "'missing'", New: "x"},      // zero occurrences
		{File: "../outside.py", Old: "a", New: "b"},               // escapes the copy
		{File: "/etc/passwd", Old: "a", New: "b"},                 // absolute
		{File: "common/.env", Old: "a", New: "b"},                 // denied name
		{File: "common/auth.py", Old: "'nope'", New: "'nope'"},    // no change
		{File: Reference + "/common/auth.py", Old: "a", New: "b"}, // reference tree
	} {
		if err := Mutate(dst, m); err == nil {
			t.Errorf("mutation %+v must fail", m)
		}
	}
	if err := Mutate(Reference, Mutation{File: "common/auth.py", Old: "a", New: "b"}); err == nil {
		t.Fatal("Mutate must refuse the reference tree itself")
	}
}

func TestWrappersJSONListsOnlyFakePorts(t *testing.T) {
	b, err := WrappersJSON(ProductionServices, DefaultPorts)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, bad := range []string{removed, "blackbox", "opencode", "pending"} {
		if strings.Contains(s, bad) {
			t.Errorf("generated wrappers.json must not contain %q", bad)
		}
	}
	if m := regexp.MustCompile(`"port": 9[12][0-9][0-9]\b`).FindString(s); m != "" {
		t.Errorf("generated wrappers.json holds a production port: %s", m)
	}
	for _, want := range []string{`"nvidia-python"`, `"nous"`, `"openrouter"`, "19101", `"status": "production"`} {
		if !strings.Contains(s, want) {
			t.Errorf("generated wrappers.json lacks %q:\n%s", want, s)
		}
	}
	if _, err := WrappersJSON([]string{"nous"}, map[string]int{"nous": 9102}); err == nil {
		t.Fatal("a production port must be refused")
	}
	if _, err := WrappersJSON([]string{"nous"}, map[string]int{}); err == nil {
		t.Fatal("a missing port must be refused")
	}
}

// TestBuildFromTheRealReference copies the real tree (read only) and checks the
// result is clean and complete enough to start the services.
func TestBuildFromTheRealReference(t *testing.T) {
	if _, err := os.Stat(filepath.Join(Reference, "common")); err != nil {
		t.Skip("reference tree absent")
	}
	dst := filepath.Join(t.TempDir(), "copy")
	c, err := Build(Options{Dest: dst})
	if err != nil {
		t.Fatal(err)
	}
	if c.Files < 40 || len(c.Skipped) == 0 {
		t.Fatalf("suspicious copy: %d files, %d skipped", c.Files, len(c.Skipped))
	}
	for _, must := range []string{"common/auth.py", "nvidia-python/src/main.py", "nous/src/main.py", "openrouter/src/main.py", "wrappers.json"} {
		if _, err := os.Stat(filepath.Join(dst, must)); err != nil {
			t.Errorf("%s missing from the copy", must)
		}
	}
	if bad, err := Scan(dst); err != nil || len(bad) != 0 {
		t.Fatalf("real copy must scan clean: %v %v", bad, err)
	}
	// nothing was written into the reference tree by this test
	if _, err := os.Stat(filepath.Join(Reference, "common", "_launch.py")); err == nil {
		t.Fatal("a launcher appeared inside the reference tree")
	}
}

func TestGuardProcessRefusesPythonPathIntoTheReference(t *testing.T) {
	t.Setenv("PYTHONPATH", "")
	if err := GuardProcess(); err != nil {
		t.Fatalf("a clean process must pass: %v", err)
	}
	t.Setenv("PYTHONPATH", t.TempDir()+string(os.PathListSeparator)+filepath.Join(Reference, "common"))
	err := GuardProcess()
	if err == nil || !strings.Contains(err.Error(), "PYTHONPATH") || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("a PYTHONPATH entry under the reference must be refused, got %v", err)
	}
}
