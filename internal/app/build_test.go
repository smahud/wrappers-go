// Parity: tests/test_health_git_identity.py | METRICS-003, DEPLOY-036
package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.email=test@example.com", "-c", "user.name=test", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func cleanRepo(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(base))
	repo := filepath.Join(base, "wrapper")
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	writeFile(t, filepath.Join(repo, "src", "main.txt"), "v1\n")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "v1")
	return repo
}

func writeFile(t *testing.T, p, c string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
		t.Fatal(err)
	}
}

func boolStr(b *bool) string {
	if b == nil {
		return "nil"
	}
	if *b {
		return "true"
	}
	return "false"
}

func TestC_DEPLOY_036_build_identity_git_resolvers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	timeout := 3 * time.Second
	repo := cleanRepo(t)
	src := filepath.Join(repo, "src")

	// Clean tree: commit == HEAD, dirty == false, root resolved from a sub directory.
	head := git(t, repo, "rev-parse", "HEAD")
	if root := ResolveGitRoot(src, nil, timeout); !samePath(root, repo) {
		t.Fatalf("git root = %q, want %q", root, repo)
	}
	if got := ResolveGitCommit(repo, nil, timeout); got != head {
		t.Fatalf("commit = %q, want %q", got, head)
	}
	if d := ResolveGitDirty(repo, nil, timeout); boolStr(d) != "false" {
		t.Fatalf("clean tree dirty = %s", boolStr(d))
	}
	info := ResolveBuild(BuildOptions{Name: "nvidia-python", Dir: src})
	if info.GitCommit != head || boolStr(info.GitDirty) != "false" || info.SourceRoot != src {
		t.Fatalf("ResolveBuild = %+v", info)
	}

	// Untracked file outside runtime/ and a modified tracked file both flip it to true.
	writeFile(t, filepath.Join(repo, "src", "new.txt"), "x\n")
	if d := ResolveGitDirty(repo, nil, timeout); boolStr(d) != "true" {
		t.Fatalf("untracked source file dirty = %s", boolStr(d))
	}
	if err := os.Remove(filepath.Join(repo, "src", "new.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "src", "main.txt"), "v2-uncommitted\n")
	if d := ResolveGitDirty(repo, nil, timeout); boolStr(d) != "true" {
		t.Fatalf("modified tracked file dirty = %s", boolStr(d))
	}
	git(t, repo, "checkout", "--", "src/main.txt")

	// runtime/ deployment markers rewritten on every start must not flip dirty (tracked change).
	writeFile(t, filepath.Join(repo, "runtime", "nvidia-python.commit"), "deadbeef\n")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "markers")
	writeFile(t, filepath.Join(repo, "runtime", "nvidia-python.commit"), "cafebabe\n")
	if d := ResolveGitDirty(repo, nil, timeout); boolStr(d) != "false" {
		t.Fatalf("runtime marker change flipped dirty: %s", boolStr(d))
	}
	// ... nor an untracked file under runtime/.
	writeFile(t, filepath.Join(repo, "runtime", "untracked-state.json"), "{\"x\": 1}\n")
	if d := ResolveGitDirty(repo, nil, timeout); boolStr(d) != "false" {
		t.Fatalf("untracked runtime file flipped dirty: %s", boolStr(d))
	}

	// Outside git: never raises; commit "unknown" and dirty null.
	plain := filepath.Join(t.TempDir(), "plain", "src")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(filepath.Dir(plain)))
	out := ResolveBuild(BuildOptions{Name: "nvidia-python", Dir: plain})
	if out.GitCommit != "unknown" || out.GitDirty != nil || out.SourceRoot != plain {
		t.Fatalf("outside git: %+v", out)
	}
	if root := ResolveGitRoot(plain, nil, timeout); !samePath(root, plain) {
		t.Fatalf("fallback root should be the directory itself, got %q", root)
	}

	// git binary failures: unknown / null, and the .git walk-up fallback finds the root.
	failing := func(context.Context, string, ...string) (string, error) { return "", errors.New("git missing") }
	if got := ResolveGitCommit(repo, failing, timeout); got != "unknown" {
		t.Fatalf("failing git commit = %q", got)
	}
	if d := ResolveGitDirty(repo, failing, timeout); d != nil {
		t.Fatal("failing git must give null dirty")
	}
	if root := ResolveGitRoot(src, failing, timeout); !samePath(root, repo) {
		t.Fatalf("walk-up fallback root = %q, want %q", root, repo)
	}

	// Every git invocation is bounded (3 s in production; injected here).
	hang := func(ctx context.Context, _ string, _ ...string) (string, error) { <-ctx.Done(); return "", ctx.Err() }
	t0 := time.Now()
	info = ResolveBuild(BuildOptions{Dir: src, Git: hang, GitTimeout: 60 * time.Millisecond})
	if time.Since(t0) > 5*time.Second || info.GitCommit != "unknown" || info.GitDirty != nil {
		t.Fatalf("hanging git must time out: %+v in %v", info, time.Since(t0))
	}
}

func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

func TestC_METRICS_003_build_identity_precedence_and_schema(t *testing.T) {
	noGit := func(context.Context, string, ...string) (string, error) { return "", errors.New("no git") }
	dir := t.TempDir()

	// Linker values win and make dirty a build-time fact.
	got := ResolveBuild(BuildOptions{Name: "nous", Dir: dir, LDCommit: "abc123", LDDirty: "true", Git: noGit, SourceRoot: "/srv/nous/src"})
	if got.GitCommit != "abc123" || boolStr(got.GitDirty) != "true" || got.SourceRoot != "/srv/nous/src" {
		t.Fatalf("ldflags: %+v", got)
	}
	got = ResolveBuild(BuildOptions{LDCommit: "abc123", LDDirty: "false", Git: noGit})
	if boolStr(got.GitDirty) != "false" {
		t.Fatalf("ld dirty false: %+v", got)
	}
	// Unknown dirty with a linker commit stays null (git state cannot be determined).
	got = ResolveBuild(BuildOptions{LDCommit: "abc123", LDDirty: "", Git: noGit})
	if got.GitCommit != "abc123" || got.GitDirty != nil {
		t.Fatalf("ld commit only: %+v", got)
	}
	// Module VCS stamps come next.
	got = ResolveBuild(BuildOptions{VCSRevision: "feedface", VCSModified: "true", Git: noGit})
	if got.GitCommit != "feedface" || boolStr(got.GitDirty) != "true" {
		t.Fatalf("vcs: %+v", got)
	}
	// Without git the runtime/<name>.commit marker (written by the unit's ExecStartPre) supplies the commit.
	writeFile(t, filepath.Join(dir, "runtime", "nous.commit"), "0123456789abcdef\nignored second line\n")
	got = ResolveBuild(BuildOptions{Name: "nous", Dir: dir, Git: noGit})
	if got.GitCommit != "0123456789abcdef" || got.GitDirty != nil {
		t.Fatalf("marker: %+v", got)
	}
	got = ResolveBuild(BuildOptions{Name: "openrouter", Dir: dir, Git: noGit})
	if got.GitCommit != "unknown" {
		t.Fatalf("no marker for this service: %+v", got)
	}
	// source_root defaults to the directory git runs in.
	if got.SourceRoot != dir {
		t.Fatalf("source root = %q", got.SourceRoot)
	}

	// JSON shape shared by /health and /version: git_commit, git_dirty (null allowed), source_root.
	b, err := json.Marshal(BuildInfo{GitCommit: "unknown", SourceRoot: "/x"})
	if err != nil || string(b) != `{"git_commit":"unknown","git_dirty":null,"source_root":"/x"}` {
		t.Fatalf("json = %s %v", b, err)
	}
	tr := true
	b, _ = json.Marshal(BuildInfo{GitCommit: "c", GitDirty: &tr, SourceRoot: "/x"})
	if string(b) != `{"git_commit":"c","git_dirty":true,"source_root":"/x"}` {
		t.Fatalf("json = %s", b)
	}

	// Build() is captured once and stable for the life of the process.
	SetBuildName("nous")
	first := Build()
	if second := Build(); second.GitCommit != first.GitCommit || second.SourceRoot != first.SourceRoot || first.GitCommit == "" {
		t.Fatalf("Build() must be stable: %+v vs %+v", first, second)
	}

	// The doc comment must justify the dirty flag (the original regression test greps for it).
	_, thisFile, _, _ := runtime.Caller(0)
	src, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "build.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "git_commit alone is misleading") {
		t.Fatal("build.go must document why git_dirty exists: 'git_commit alone is misleading'")
	}
}
