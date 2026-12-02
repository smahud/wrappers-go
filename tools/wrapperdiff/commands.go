// Parity: docs/architecture/CORE_V2_DESIGN.md:283-295 (sections 5.3-5.4), 6.6 WP09 | enabling WP09, owns no contract IDs
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/runner"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

type flagValue = flag.Value

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("wrapperdiff "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func cmdSelftest(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("selftest", stderr)
	var scen multi
	fs.Var(&scen, "scenarios", "selftest scenario file or directory (repeatable)")
	source := fs.String("source", refcopy.Reference, "reference tree to copy (read only)")
	out := fs.String("out", "", "directory for summary.json (default: not written)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := guardArgs(append([]string(scen), *out)...); err != nil {
		return fail(stderr, "%v", err)
	}
	ss, err := loadScenarios(scen, "")
	if err != nil {
		return fail(stderr, "%v", err)
	}
	rep, err := runner.SelfTest(runner.SelfTestOptions{Source: *source, Scenarios: ss, Progress: stderr})
	if err != nil {
		return fail(stderr, "%v", err)
	}
	fmt.Fprint(stdout, rep.String())
	if *out != "" {
		var rs []diff.ScenarioResult
		for _, c := range rep.Checks {
			v := diff.Pass
			if !c.OK {
				v = diff.Fail
			}
			rs = append(rs, diff.ScenarioResult{ID: "selftest/" + c.Name, Verdict: v, Error: c.Detail})
		}
		res := diff.Summarise(diff.KindSelftest, "selftest", diff.TargetInfo{Kind: "pyref"}, diff.TargetInfo{Kind: "pyref"}, rs, time.Now())
		if p, err := res.Write(*out); err != nil {
			return fail(stderr, "%v", err)
		} else {
			fmt.Fprintln(stdout, "wrote", p)
		}
	}
	if !rep.OK() {
		return 1
	}
	return 0
}

func cmdRecord(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("record", stderr)
	var scen multi
	fs.Var(&scen, "scenarios", "scenario file or directory (repeatable)")
	golden := fs.String("golden", "tests/golden/default", "golden directory")
	source := fs.String("source", refcopy.Reference, "reference tree to copy (read only)")
	copyDir := fs.String("copy", "", "existing isolated copy (default: build one under the temp dir)")
	workers := fs.Int("workers", 1, "parallel workers")
	shard := fs.String("shard", "", "record only shard i/n")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := guardArgs(append([]string(scen), *golden, *copyDir)...); err != nil {
		return fail(stderr, "%v", err)
	}
	ss, err := loadScenarios(scen, *shard)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	dir, cleanup, err := pyCopy(*source, *copyDir)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	defer cleanup()
	mk := func() (runner.Target, error) {
		return runner.NewServiceTarget(runner.ServiceConfig{Kind: runner.KindPyRef, Label: "python-ref", CopyDir: dir})
	}
	prov := runner.GoldenProvenance{Kind: runner.KindPyRef, Label: "python-ref", Python: pythonVersion()}
	n, err := runner.Record(mk, ss, runner.GoldenStore{Dir: *golden}, prov, *workers, stderr)
	fmt.Fprintf(stdout, "recorded %d of %d goldens in %s\n", n, len(ss), *golden)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	return 0
}

func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("run", stderr)
	var scen multi
	fs.Var(&scen, "scenarios", "scenario file or directory (repeatable)")
	ref := fs.String("ref", "golden", "reference side: golden or pyref")
	golden := fs.String("golden", "tests/golden/default", "golden directory (ref golden)")
	binDir := fs.String("bin-dir", "bin", "directory with the Go binaries nvidia-python, nous, openrouter")
	out := fs.String("out", "report/evidence/diff", "results directory")
	name := fs.String("run", "", "run name (default: UTC timestamp)")
	allowed := fs.String("allowed", "tests/diff/allowed_diffs.yaml", "allowed diffs file")
	source := fs.String("source", refcopy.Reference, "reference tree to copy (ref pyref)")
	copyDir := fs.String("copy", "", "existing isolated copy (ref pyref)")
	workers := fs.Int("workers", 1, "parallel workers")
	shard := fs.String("shard", "", "run only shard i/n")
	shrinkDir := fs.String("shrink", "", "write minimised failing scenarios to DIR (needs -ref pyref)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := guardArgs(append([]string(scen), *golden, *binDir, *out, filepath.Join(*out, *name), *allowed, *copyDir, *shrinkDir)...); err != nil {
		return fail(stderr, "%v", err)
	}
	ss, err := loadScenarios(scen, *shard)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	al, err := diff.LoadAllowed(*allowed)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	bins := goBins(*binDir)
	if len(bins) == 0 {
		return fail(stderr, "no Go binaries (nvidia-python, nous, openrouter) in %s: build them first (make build)", *binDir)
	}
	candidate := func() (runner.Target, error) {
		return runner.NewServiceTarget(runner.ServiceConfig{Kind: runner.KindGo, Label: "go", Bins: bins})
	}
	var reference runner.Factory
	var copyRoot string
	switch *ref {
	case "golden":
		reference = func() (runner.Target, error) {
			return &runner.GoldenTarget{Store: runner.GoldenStore{Dir: *golden}, Label: *golden}, nil
		}
	case "pyref":
		dir, cleanup, err := pyCopy(*source, *copyDir)
		if err != nil {
			return fail(stderr, "%v", err)
		}
		defer cleanup()
		copyRoot = dir
		reference = func() (runner.Target, error) {
			return runner.NewServiceTarget(runner.ServiceConfig{Kind: runner.KindPyRef, Label: "python-ref", CopyDir: dir})
		}
	default:
		return fail(stderr, "-ref must be golden or pyref")
	}
	rs, refInfo, candInfo, err := runner.Run(runner.Options{Ref: reference, Cand: candidate, Scenarios: ss, Allowed: al, Workers: *workers, Progress: stderr})
	if err != nil {
		return fail(stderr, "%v", err)
	}
	res := diff.Summarise(diff.KindDifferential, runName(*name), refInfo, candInfo, rs, time.Now())
	p, err := res.Write(filepath.Join(*out, res.Run))
	if err != nil {
		return fail(stderr, "%v", err)
	}
	fmt.Fprint(stdout, res.Report())
	fmt.Fprintln(stdout, "wrote", p)
	if *shrinkDir != "" && copyRoot != "" {
		if err := shrinkFailures(ss, rs, reference, candidate, al, *shrinkDir, stdout); err != nil {
			return fail(stderr, "%v", err)
		}
	}
	if res.Totals.Fail+res.Totals.Error > 0 {
		return 1
	}
	return 0
}

func shrinkFailures(ss []*scenario.Scenario, rs []diff.ScenarioResult, ref, cand runner.Factory, al *diff.AllowList, dir string, stdout io.Writer) error {
	a, err := ref()
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := cand()
	if err != nil {
		return err
	}
	defer b.Close()
	if err := refcopy.Guard(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for i, r := range rs {
		if r.Verdict != diff.Fail {
			continue
		}
		fails := func(s *scenario.Scenario) (bool, error) {
			x, err := a.Observe(s)
			if err != nil {
				return false, err
			}
			y, err := b.Observe(s)
			if err != nil {
				return false, err
			}
			failing, _ := al.Split(s, diff.Compare(s, x, y))
			return len(failing) > 0, nil
		}
		min, st := diff.Shrink(ss[i], fails, 300)
		line, err := scenario.MarshalLine(min)
		if err != nil {
			return err
		}
		p := filepath.Join(dir, min.ID+scenario.ScenarioExt)
		if err := os.WriteFile(p, append(line, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "shrunk %s -> %s (%d tries, %d accepted): %s\n", ss[i].ID, p, st.Tried, st.Accepted, diff.Describe(min))
	}
	return nil
}

func cmdOracle(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("oracle", stderr)
	var scen multi
	fs.Var(&scen, "scenarios", "scenario file or directory (repeatable)")
	binDir := fs.String("bin-dir", "bin", "directory with the Go binaries")
	out := fs.String("out", "report/evidence/diff", "results directory")
	name := fs.String("run", "", "run name (default: UTC timestamp)")
	allowed := fs.String("allowed", "tests/diff/allowed_diffs.yaml", "allowed diffs file")
	workers := fs.Int("workers", 1, "parallel workers")
	shard := fs.String("shard", "", "run only shard i/n")
	meta := fs.Bool("meta", false, "also run the metamorphic oracles (replay determinism, re-chunking)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := guardArgs(append([]string(scen), *binDir, *out, filepath.Join(*out, *name), *allowed)...); err != nil {
		return fail(stderr, "%v", err)
	}
	ss, err := loadScenarios(scen, *shard)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	al, err := diff.LoadAllowed(*allowed)
	if err != nil {
		return fail(stderr, "%v", err)
	}
	bins := goBins(*binDir)
	if len(bins) == 0 {
		return fail(stderr, "no Go binaries (nvidia-python, nous, openrouter) in %s: build them first (make build)", *binDir)
	}
	rs, info, err := runner.RunOracle(runner.OracleOptions{
		Target: func() (runner.Target, error) {
			return runner.NewServiceTarget(runner.ServiceConfig{Kind: runner.KindGo, Label: "go", Bins: bins})
		},
		Scenarios: ss, Allowed: al, Workers: *workers, Meta: *meta, Progress: stderr})
	if err != nil {
		return fail(stderr, "%v", err)
	}
	res := diff.Summarise(diff.KindOracle, runName(*name), diff.TargetInfo{Kind: "oracle"}, info, rs, time.Now())
	p, err := res.Write(filepath.Join(*out, res.Run))
	if err != nil {
		return fail(stderr, "%v", err)
	}
	fmt.Fprint(stdout, res.Report())
	fmt.Fprintln(stdout, "wrote", p)
	if res.Totals.Fail+res.Totals.Error > 0 {
		return 1
	}
	return 0
}
