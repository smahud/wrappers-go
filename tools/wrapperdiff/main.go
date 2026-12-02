// Parity: docs/architecture/CORE_V2_DESIGN.md:283-295 (section 5.3 runner, 5.4 levels), 6.6 WP09 (make diff-ref-selftest, diff-record, diff-go, scen-run) | enabling WP09, owns no contract IDs
// Command wrapperdiff is the differential runner.
//
//	wrapperdiff selftest -scenarios DIR [-source /root/wrapper] [-out DIR]
//	wrapperdiff record   -scenarios PATH... -golden DIR [-source /root/wrapper] [-copy DIR] [-workers N]
//	wrapperdiff run      -scenarios PATH... -bin-dir bin [-ref golden -golden DIR | -ref pyref] [-out DIR] [-run NAME] [-allowed FILE] [-shard i/n] [-workers N] [-shrink DIR]
//	wrapperdiff oracle   -scenarios PATH... -bin-dir bin [-meta] [-out DIR] [-run NAME] [-shard i/n] [-workers N]
//	wrapperdiff check    [-allowed FILE]
//
// The Python reference is only ever run from an isolated allow-list copy under
// the system temp directory (tools/refcopy); nothing is run inside, or written
// to, /root/wrapper. Results go to <out>/<run>/results.json (differential),
// oracle.json or summary.json; only results.json is parity evidence.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
	"github.com/smahud/wrappers-go/tools/scengen/gen"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

const usage = `usage: wrapperdiff <selftest|record|run|oracle|check> [flags]
  selftest  prove the harness: copy hygiene, python-vs-python zero diffs, golden round trip, mutation detected, shrinker
  record    record goldens for scenarios from an isolated copy of the Python reference
  run       compare the Go binaries (candidate) with goldens or a live Python copy (reference); writes results.json
  oracle    judge the Go binaries by invariant and metamorphic oracles only; writes oracle.json
  check     validate tests/diff/allowed_diffs.yaml
`

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	// design 5.3 rule 1: never run from, or with a PYTHONPATH into, the read-only reference tree
	if err := refcopy.GuardProcess(); err != nil {
		fmt.Fprintf(stderr, "wrapperdiff: refusing to run: %v\n", err)
		return 2
	}
	switch cmd {
	case "selftest":
		return cmdSelftest(rest, stdout, stderr)
	case "record":
		return cmdRecord(rest, stdout, stderr)
	case "run":
		return cmdRun(rest, stdout, stderr)
	case "oracle":
		return cmdOracle(rest, stdout, stderr)
	case "check":
		return cmdCheck(rest, stdout, stderr)
	}
	fmt.Fprint(stderr, usage)
	return 2
}

func fail(stderr io.Writer, format string, a ...interface{}) int {
	fmt.Fprintf(stderr, "wrapperdiff: "+format+"\n", a...)
	return 2
}

// guardArgs applies design 5.3 rule 1 to every path argument of a subcommand
// (symlinks resolved): none may resolve under the read-only reference tree,
// whether it is read or written. Empty values are skipped. The -source flag is
// deliberately not guarded: it names the tree that refcopy copies from (read
// only, allow-list, no excluded file opened).
func guardArgs(paths ...string) error { return refcopy.Guard(paths...) }

// loadScenarios loads and shards the scenario set.
func loadScenarios(paths []string, shard string) ([]*scenario.Scenario, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("-scenarios is required")
	}
	ss, err := scenario.LoadPaths(paths...)
	if err != nil {
		return nil, err
	}
	i, n, err := gen.ParseShard(shard)
	if err != nil {
		return nil, err
	}
	if n == 1 {
		return ss, nil
	}
	var out []*scenario.Scenario
	for _, s := range ss {
		if gen.InShard(s.ID, i, n) {
			out = append(out, s)
		}
	}
	return out, nil
}

// pyCopy builds (or validates) the isolated Python copy and returns it with a cleanup.
func pyCopy(source, existing string) (string, func(), error) {
	if existing != "" {
		if err := refcopy.Guard(existing); err != nil {
			return "", nil, err
		}
		return existing, func() {}, nil
	}
	tmp, err := os.MkdirTemp("", "wrapper-ref-")
	if err != nil {
		return "", nil, err
	}
	c, err := refcopy.Build(refcopy.Options{Source: source, Dest: filepath.Join(tmp, "copy")})
	if err != nil {
		os.RemoveAll(tmp)
		return "", nil, err
	}
	return c.Root, func() { os.RemoveAll(tmp) }, nil
}

func pythonVersion() string {
	py, err := exec.LookPath("python3")
	if err != nil {
		return ""
	}
	dir, err := os.MkdirTemp("", "pyver-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command(py, "-I", "-B", "-c", "import sys;print(sys.version.split()[0])")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + dir, "LANG=C.UTF-8"}
	b, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func goBins(dir string) map[string]string {
	bins := map[string]string{}
	for _, s := range scenario.Services {
		p := filepath.Join(dir, s)
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			bins[s] = p
		}
	}
	return bins
}

func runName(n string) string {
	if n != "" {
		return n
	}
	return time.Now().UTC().Format("20060102-150405")
}

func cmdCheck(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("check", stderr)
	allowed := fs.String("allowed", "tests/diff/allowed_diffs.yaml", "allowed diffs file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := guardArgs(*allowed); err != nil {
		return fail(stderr, "%v", err)
	}
	al, err := diff.LoadAllowed(*allowed)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	fmt.Fprintf(stdout, "%s: %d allowed diff entries\n", *allowed, len(al.Entries))
	return 0
}
