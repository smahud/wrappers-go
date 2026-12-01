// Parity: nvidia-python/src/main.py:1312-1364; nous/src/main.py:582-629; openrouter/src/main.py:345-394; tests/test_health_git_identity.py | METRICS-003, DEPLOY-036
package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Linker-injected build identity: -ldflags "-X github.com/smahud/wrappers-go/internal/app.ldCommit=<sha>
// -X ...ldDirty=true|false -X ...ldSourceRoot=<dir>".
var (
	ldCommit     string
	ldDirty      string
	ldSourceRoot string
)

// BuildInfo is the build identity exposed by /health and /version of every active wrapper: git_commit
// ("unknown" when it cannot be determined), git_dirty (null when git state cannot be determined) and
// source_root. git_commit alone is misleading: code is routinely edited, restarted and verified live
// before the fix is committed, so the commit resolved at process start lags the code that is actually
// running; git_dirty is the honest signal that the running code differs from the reported commit.
// The values are captured once at process start.
type BuildInfo struct {
	GitCommit  string `json:"git_commit"`
	GitDirty   *bool  `json:"git_dirty"`
	SourceRoot string `json:"source_root"`
}

// BuildOptions parameterises ResolveBuild (tests inject every input).
type BuildOptions struct {
	// Name is the service name; its deployment marker is <RuntimeDir>/<Name>.commit.
	Name string
	// Dir is where git runs (default: the executable's directory); the source root defaults to it.
	Dir string
	// SourceRoot overrides the reported source_root (ldflags).
	SourceRoot string
	// LDCommit and LDDirty are the linker-injected commit and "true"/"false" dirty flag.
	LDCommit, LDDirty string
	// VCSRevision and VCSModified come from debug.ReadBuildInfo (vcs.revision, vcs.modified).
	VCSRevision, VCSModified string
	// RuntimeDir holds the runtime/<name>.commit markers written by the unit's ExecStartPre
	// (default Dir/runtime).
	RuntimeDir string
	// GitTimeout bounds every git invocation (default 3 s).
	GitTimeout time.Duration
	// Git runs `git args...` in dir and returns stdout; nil uses the git binary.
	Git func(ctx context.Context, dir string, args ...string) (string, error)
}

// ResolveBuild resolves the identity. Precedence for the commit: linker values, VCS build info, git at
// run time, the runtime/<name>.commit marker, "unknown". git_dirty comes from the linker flag, the VCS
// flag or `git status`, otherwise it is null.
func ResolveBuild(o BuildOptions) BuildInfo {
	dir := o.Dir
	if dir == "" {
		if exe, err := os.Executable(); err == nil {
			dir = filepath.Dir(exe)
		} else {
			dir = "."
		}
	}
	info := BuildInfo{GitCommit: "unknown", SourceRoot: dir}
	if o.SourceRoot != "" {
		info.SourceRoot = o.SourceRoot
	}
	switch {
	case o.LDCommit != "":
		info.GitCommit = o.LDCommit
		info.GitDirty = parseBoolPtr(o.LDDirty)
		return info
	case o.VCSRevision != "":
		info.GitCommit = o.VCSRevision
		info.GitDirty = parseBoolPtr(o.VCSModified)
		return info
	}
	timeout := o.GitTimeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	run := o.Git
	if run == nil {
		run = runGit
	}
	root := ResolveGitRoot(dir, run, timeout)
	info.GitCommit = ResolveGitCommit(root, run, timeout)
	info.GitDirty = ResolveGitDirty(root, run, timeout)
	if info.GitCommit == "unknown" && o.Name != "" {
		rt := o.RuntimeDir
		if rt == "" {
			rt = filepath.Join(dir, "runtime")
		}
		if b, err := os.ReadFile(filepath.Join(rt, o.Name+".commit")); err == nil {
			if c := firstLine(string(b)); c != "" {
				info.GitCommit = c
			}
		}
	}
	return info
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

func parseBoolPtr(v string) *bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true":
		t := true
		return &t
	case "false":
		f := false
		return &f
	}
	return nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Stderr = nil
	out, err := cmd.Output()
	return string(out), err
}

// ResolveGitRoot is `git rev-parse --show-toplevel` run in dir; on failure it walks up looking for a
// .git entry; the final fallback is dir itself (the original falls back to its hard-coded checkout path).
func ResolveGitRoot(dir string, run func(context.Context, string, ...string) (string, error), timeout time.Duration) string {
	if run == nil {
		run = runGit
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if out, err := run(ctx, dir, "rev-parse", "--show-toplevel"); err == nil {
		if r := strings.TrimSpace(out); r != "" {
			return r
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	for p := abs; p != "" && p != filepath.Dir(p); p = filepath.Dir(p) {
		if st, err := os.Stat(filepath.Join(p, ".git")); err == nil && st.IsDir() {
			return p
		}
	}
	return abs
}

// ResolveGitCommit is `git rev-parse HEAD` in root, "unknown" on any failure.
func ResolveGitCommit(root string, run func(context.Context, string, ...string) (string, error), timeout time.Duration) string {
	if run == nil {
		run = runGit
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := run(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(out)
}

// ResolveGitDirty is bool(`git status --porcelain -- . ':(exclude)runtime'` output) in root: false for a
// clean tree, true for tracked or untracked changes outside runtime/, nil when git state cannot be
// determined. Changes under runtime/ (deployment markers rewritten on every start) never flip it.
func ResolveGitDirty(root string, run func(context.Context, string, ...string) (string, error), timeout time.Duration) *bool {
	if run == nil {
		run = runGit
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := run(ctx, root, "status", "--porcelain", "--", ".", ":(exclude)runtime")
	if err != nil {
		return nil
	}
	d := strings.TrimSpace(out) != ""
	return &d
}

var (
	buildOnce sync.Once
	buildInfo BuildInfo
	buildName atomic.Value // string
)

// SetBuildName records the service name for the runtime/<name>.commit marker. Run calls it before the
// first Build().
func SetBuildName(name string) { buildName.Store(name) }

// Build returns the process build identity, captured once at first use.
func Build() BuildInfo {
	buildOnce.Do(func() {
		name, _ := buildName.Load().(string)
		o := BuildOptions{Name: name, LDCommit: ldCommit, LDDirty: ldDirty, SourceRoot: ldSourceRoot}
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				switch s.Key {
				case "vcs.revision":
					o.VCSRevision = s.Value
				case "vcs.modified":
					o.VCSModified = s.Value
				}
			}
		}
		buildInfo = ResolveBuild(o)
	})
	return buildInfo
}
