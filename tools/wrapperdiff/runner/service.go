// Parity: tests/e2e_runtime/run_runtime_e2e.py:731-780 (start_wrapper), tests/e2e_runtime/process_isolation.py:1-72 | enabling WP09, owns no contract IDs
// Package runner starts the two sides of a differential run (the Python
// reference from an isolated copy, a Go binary, or recorded goldens), drives
// scenarios against them through a controlled mock upstream and records
// Observations.
package runner

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/isolation"
	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// svcInfo describes how a service is started and configured.
type svcInfo struct {
	Dir      string // directory inside the reference copy
	Prefix   string // env prefix of keys and base URL
	Provider string // fake key provider name
	BasePath string // appended to the mock URL for <PREFIX>_BASE_URL
}

var svcTable = map[string]svcInfo{
	"nvidia-python": {Dir: "nvidia-python", Prefix: "NVIDIA", Provider: "nvidia"},
	"nous":          {Dir: "nous", Prefix: "NOUS", Provider: "nous"},
	"openrouter":    {Dir: "openrouter", Prefix: "OPENROUTER", Provider: "openrouter", BasePath: "/v1"},
}

// launcherPy starts uvicorn with the copy on sys.path. It is used with
// "python3 -I -B", which ignores PYTHONPATH and the current directory, so the
// paths are inserted explicitly and only ever point into the isolated copy.
//
// The reference probes fixed host locations for an optional catalog package
// (common/catalog_integration.py and openrouter/src/main.py look for
// model_fetcher/catalog_queries.py in CATALOG_REPO, /root/wrapper/model_fetcher,
// /root/project/model_fetcher, ... and put the first hit on sys.path, then
// import catalog_queries, env_config and provider_management from it). A host
// that has such a checkout would register catalog and MCP routes, a host without
// it would not, which would make goldens differ between hosts. So the launcher
// installs an import guard in front of every other finder: a module that would
// be loaded from a directory outside the isolated copy and the interpreter's own
// installation is refused with ImportError, whatever sys.path says. After the
// application is imported, sys.path entries outside those roots (inserted by the
// reference's probing, harmless now) are pruned, and the launcher writes the
// interpreter prefixes, the pruned and refused names, sys.path and the file of
// every loaded module to the file named by WRAPPERDIFF_IMPORT_REPORT; the runner
// refuses a service that loaded code from outside the copy (VerifyImportReport).
const launcherPy = `import importlib.machinery, json, os, sys
root, wdir, host = sys.argv[1:4]
port = int(sys.argv[sys.argv.index("--port") + 1])
sys.path[:0] = [wdir, root]
_copy = os.path.realpath(root)
_prefixes = sorted({os.path.normpath(p) for p in (sys.prefix, sys.base_prefix, sys.exec_prefix, sys.base_exec_prefix) if p})
_refused = []
def _under(p, r):
    return p == r or p.startswith(r.rstrip(os.sep) + os.sep)
def _allowed(p):
    n = os.path.normpath(os.path.abspath(p))
    if any(_under(n, r) for r in _prefixes):
        return True
    return _under(os.path.realpath(n), _copy)
class _Guard:
    @staticmethod
    def find_spec(name, path=None, target=None):
        spec = importlib.machinery.PathFinder.find_spec(name, path)
        if spec is None:
            return None
        places = list(spec.submodule_search_locations or [])
        if spec.origin and spec.has_location:
            places.append(spec.origin)
        for p in places:
            if not _allowed(p):
                _refused.append(name)
                raise ModuleNotFoundError("import of " + name + " refused: it would load from outside the isolated copy", name=name)
        return None
sys.meta_path.insert(0, _Guard)
import uvicorn
import src.main
_pruned = [p for p in sys.path if not _allowed(p)]
sys.path[:] = [p for p in sys.path if _allowed(p)]
_report = os.environ.get("WRAPPERDIFF_IMPORT_REPORT")
if _report:
    _files = set()
    for _m in list(sys.modules.values()):
        try:
            _f = getattr(_m, "__file__", None)
        except Exception:
            _f = None
        if isinstance(_f, str) and _f:
            _files.add(_f)
    with open(_report, "w") as _fh:
        json.dump({"path": [str(p) for p in sys.path], "prefixes": _prefixes, "files": sorted(_files),
                   "pruned": _pruned, "refused": sorted(set(_refused))}, _fh)
uvicorn.run("src.main:app", host=host, port=port, log_level="warning")
`

// ImportReportName is the file (inside the service state directory) the Python
// launcher writes its import report to.
const ImportReportName = "import-report.json"

// importReport is the launcher's report.
type importReport struct {
	Path     []string `json:"path"`
	Prefixes []string `json:"prefixes"`
	Files    []string `json:"files"`
	Pruned   []string `json:"pruned"`
	Refused  []string `json:"refused"`
}

// VerifyImportReport checks the launcher's import report of a Python service
// started from the isolated copy at copyDir (design 5.3 rules 1 and 3): every
// sys.path entry and every loaded module file must live inside the copy (after
// symlink resolution) or inside the interpreter's own installation prefixes (as spelled, since distributions
// symlink files such as sitecustomize.py into /etc). Nothing may come from the
// reference tree or from any other host directory (a model_fetcher checkout, a
// user site).
func VerifyImportReport(raw []byte, copyDir string) error {
	var rep importReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return fmt.Errorf("runner: unreadable import report: %v", err)
	}
	if len(rep.Path) == 0 || len(rep.Prefixes) == 0 {
		return fmt.Errorf("runner: the import report is empty")
	}
	under := func(p, root string) bool {
		root = strings.TrimRight(root, string(filepath.Separator))
		return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
	}
	var resolvedRoots, prefixRoots []string
	{
		res, err := refcopy.Resolve(copyDir)
		if err != nil {
			return err
		}
		resolvedRoots = append(resolvedRoots, res)
	}
	for _, r := range rep.Prefixes {
		if r == "" {
			continue
		}
		prefixRoots = append(prefixRoots, filepath.Clean(r))
		res, err := refcopy.Resolve(r)
		if err != nil {
			return err
		}
		resolvedRoots = append(resolvedRoots, res)
	}
	inside := func(p string) (bool, error) {
		clean := filepath.Clean(p)
		for _, r := range prefixRoots {
			if under(clean, r) {
				return true, nil
			}
		}
		res, err := refcopy.Resolve(p)
		if err != nil {
			return false, err
		}
		for _, r := range resolvedRoots {
			if under(res, r) {
				return true, nil
			}
		}
		return false, nil
	}
	var bad []string
	for _, group := range []struct {
		what  string
		paths []string
	}{{"sys.path entry", rep.Path}, {"module file", rep.Files}} {
		for _, p := range group.paths {
			if p == "" || !filepath.IsAbs(p) {
				bad = append(bad, fmt.Sprintf("%s %q is not an absolute path", group.what, p))
				continue
			}
			ok, err := inside(p)
			if err != nil {
				return err
			}
			if !ok {
				bad = append(bad, fmt.Sprintf("%s %s is outside the isolated copy and the interpreter prefixes", group.what, p))
			}
		}
	}
	if len(bad) > 0 {
		if len(bad) > 5 {
			bad = append(bad[:5], fmt.Sprintf("... %d more", len(bad)-5))
		}
		return fmt.Errorf("runner: the Python service loaded code from outside the isolated copy: %s", strings.Join(bad, "; "))
	}
	return nil
}

// hardenEnv pins the variables that would otherwise let the isolated Python
// reach host state outside the copy; it is applied after the scenario's own env
// so no scenario can undo it.
//
//   - GIT_DIR names a directory that does not exist, so every git command the
//     reference runs for its build identity (git rev-parse / git status, with
//     the fallback cwd /root/wrapper) fails at once, never reads the reference
//     repository and can never rewrite its index; git_commit is "unknown" and
//     git_dirty is null on every host. GIT_OPTIONAL_LOCKS=0, GIT_CONFIG_NOSYSTEM
//     and an empty global config close the remaining side doors.
//   - CATALOG_REPO points at an empty directory inside the run directory.
func hardenEnv(env *isolation.Env, dir string) {
	empty := filepath.Join(dir, "no-catalog")
	_ = os.MkdirAll(empty, 0o700)
	env.SetAll(map[string]string{
		"GIT_DIR":                   filepath.Join(dir, "no-such-git-dir"),
		"GIT_OPTIONAL_LOCKS":        "0",
		"GIT_CONFIG_NOSYSTEM":       "1",
		"GIT_CONFIG_GLOBAL":         "/dev/null",
		"GIT_TERMINAL_PROMPT":       "0",
		"CATALOG_REPO":              empty,
		"WRAPPERDIFF_IMPORT_REPORT": filepath.Join(dir, ImportReportName),
	})
}

// baseEnv builds the isolated environment shared by both sides. Nothing is
// inherited from the parent; every credential is fake; every state file lives
// in dir; every network setting points at the loopback mock or at nothing.
func baseEnv(dir string, s *scenario.Scenario, info svcInfo, mockURL string) *isolation.Env {
	p := func(n string) string { return filepath.Join(dir, n) }
	env := isolation.NewEnvDir(dir)
	env.SetAll(map[string]string{
		"RATE_LIMIT_RPM": "0", "SOFT_LIMIT_RPM": "100000", "HARD_LIMIT_RPM": "100000",
		"NVIDIA_SOFT_LIMIT_RPM": "100000", "NVIDIA_HARD_LIMIT_RPM": "100000",
		"NOUS_HARD_LIMIT_RPM": "100000", "OPENROUTER_HARD_LIMIT_RPM": "100000",
		// no outbound traffic besides the mock: catalogs and metadata are disabled
		"CONTEXT_PROBE_ENABLED": "false", "NVIDIA_NIM_METADATA_ENABLED": "false", "NVIDIA_BUILD_WEB_CATALOG_ENABLED": "false",
		"NVIDIA_NIM_METADATA_CACHE_FILE": p("nim-metadata-cache.json"), "NVIDIA_BUILD_WEB_CATALOG_CACHE_FILE": p("build-web-catalog-cache.json"),
		"LISTEN_HOST": "127.0.0.1", "PYTHONDONTWRITEBYTECODE": "1", "PYTHONUNBUFFERED": "1",
	})
	if tok := s.TokenValue(); tok != "" {
		env.Set("BEARER_TOKEN", tok)
	}
	env.Set(info.Prefix+"_BASE_URL", mockURL+info.BasePath)
	for i, k := range isolation.FakeKeys(info.Provider, s.Keys) {
		env.Set(fmt.Sprintf("%s_API_KEY_%d", info.Prefix, i+1), k)
	}
	if s.EnvFile != nil {
		env.Set("WRAPPER_ENV_FILE", p("service.env"))
		env.Set("WRAPPER_SKIP_DOTENV", "false")
	}
	env.SetAll(s.Env)
	hardenEnv(env, dir)
	return env
}

// renderEnvFile renders KEY=VALUE lines in key order.
func renderEnvFile(m map[string]string) []byte {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + m[k] + "\n")
	}
	return []byte(b.String())
}

// launchSpec is how one side starts a service process.
type launchSpec struct {
	Bin      string
	Args     []string
	Dir      string
	PortFlag string
}

// start launches the process and waits until it answers HTTP.
func start(ls launchSpec, env *isolation.Env) (*isolation.Proc, error) {
	p, err := isolation.Start(isolation.Spec{Bin: ls.Bin, Args: ls.Args, Env: env, Dir: ls.Dir, PortFlag: ls.PortFlag, StopTimeout: 10 * time.Second})
	if err != nil {
		return nil, err
	}
	if err := waitUp(p, 90*time.Second); err != nil {
		p.Stop()
		return nil, err
	}
	return p, nil
}

// waitUp polls /health until the service answers any HTTP status (a booting
// service may answer 503 before it is ready, which still proves the listener).
func waitUp(p *isolation.Proc, timeout time.Duration) error {
	c := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(timeout)
	for {
		if code, err := p.Wait(time.Millisecond); err == nil {
			return fmt.Errorf("service exited with code %d before listening: %s", code, tail(p.Log(), 1500))
		}
		resp, err := c.Get(p.URL + "/health")
		if err == nil {
			resp.Body.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("service did not listen within %s: %s", timeout, tail(p.Log(), 1500))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// pythonExe resolves python3 to an absolute path outside the reference tree.
func pythonExe() (string, error) {
	p, err := exec.LookPath("python3")
	if err != nil {
		return "", fmt.Errorf("python3 not found: %v", err)
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if err := refcopy.Guard(p); err != nil {
		return "", err
	}
	return p, nil
}

// launcherMu serialises the launcher write with the deny-list scan of the copy
// (the scan walks the directory the temporary launcher file lives in).
var launcherMu sync.Mutex

// writeLauncher stores the uvicorn launcher inside the copy (never in the
// reference). Several workers share one copy and call it for every group they
// start, while another worker's python may be reading the file: an existing
// file with the right content is left alone, and a missing or different one is
// replaced by an atomic rename, so a reader sees the old or the new script and
// never an empty or partial one (os.WriteFile truncates first).
func writeLauncher(copyDir string) (string, error) {
	if err := refcopy.Guard(copyDir); err != nil {
		return "", err
	}
	launcherMu.Lock()
	defer launcherMu.Unlock()
	p := filepath.Join(copyDir, "_launch.py")
	if cur, err := os.ReadFile(p); err == nil && string(cur) == launcherPy {
		return p, nil
	}
	tmp, err := os.CreateTemp(copyDir, "_launch-*.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	_, werr := tmp.WriteString(launcherPy)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, 0o600)
	}
	if werr == nil {
		werr = os.Rename(name, p)
	}
	if werr != nil {
		_ = os.Remove(name)
		return "", werr
	}
	return p, nil
}

func itoa(n int) string { return strconv.Itoa(n) }
