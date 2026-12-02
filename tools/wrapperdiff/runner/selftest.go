// Parity: docs/architecture/CORE_V2_DESIGN.md:294, 491 (section 5.3 rule 4: self-test before use; section 6.6 WP09 required tests) | enabling WP09, owns no contract IDs
package runner

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// SelfTestMutation is the deliberate source edit applied to the third copy: the
// shared 401 message of common/auth.py. A runner that cannot see this change is
// not trusted.
var SelfTestMutation = refcopy.Mutation{
	File: "common/auth.py",
	Old:  `return AuthResult(False, 401, 'Unauthorized')`,
	New:  `return AuthResult(False, 401, 'Not authorized')`,
}

// SelfTestOptions configures SelfTest.
type SelfTestOptions struct {
	// Source is the reference tree to copy (default refcopy.Reference).
	Source string
	// WorkDir holds the three copies and the temporary goldens (default: a new temp dir, removed at the end).
	WorkDir string
	// Scenarios is the selftest scenario set; the one tagged "selftest:bloat" is
	// the shrink target and must fail against the mutated copy.
	Scenarios []*scenario.Scenario
	Progress  io.Writer
}

// Check is one self-test assertion.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// SelfTestReport is the outcome of SelfTest.
type SelfTestReport struct {
	Checks      []Check
	Shrunk      *scenario.Scenario
	ShrinkStats diff.ShrinkStats
	Mutated     []diff.ScenarioResult
}

// OK reports whether every check passed.
func (r *SelfTestReport) OK() bool {
	for _, c := range r.Checks {
		if !c.OK {
			return false
		}
	}
	return len(r.Checks) > 0
}

// String renders the checks.
func (r *SelfTestReport) String() string {
	var b strings.Builder
	for _, c := range r.Checks {
		st := "PASS"
		if !c.OK {
			st = "FAIL"
		}
		fmt.Fprintf(&b, "%s %s", st, c.Name)
		if c.Detail != "" {
			fmt.Fprintf(&b, ": %s", c.Detail)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (r *SelfTestReport) add(name string, ok bool, format string, a ...interface{}) {
	r.Checks = append(r.Checks, Check{Name: name, OK: ok, Detail: fmt.Sprintf(format, a...)})
}

// SelfTest proves the harness before anyone trusts it (design 5.3 rule 4):
// copy hygiene, the reference guard, Python-versus-Python with zero diffs, the
// golden record/replay round trip, detection of a mutated copy and shrinking of
// the failing scenario.
func SelfTest(o SelfTestOptions) (*SelfTestReport, error) {
	rep := &SelfTestReport{}
	src := o.Source
	if src == "" {
		src = refcopy.Reference
	}
	work := o.WorkDir
	if work == "" {
		d, err := os.MkdirTemp("", "wrapperdiff-selftest-")
		if err != nil {
			return nil, err
		}
		work = d
		defer os.RemoveAll(d)
	}
	if err := refcopy.Guard(work); err != nil {
		return nil, err
	}
	var bloat *scenario.Scenario
	var normal []*scenario.Scenario
	for _, s := range o.Scenarios {
		isBloat := false
		for _, t := range s.Tags {
			if t == "selftest:bloat" {
				isBloat = true
			}
		}
		if isBloat {
			bloat = s
		} else {
			normal = append(normal, s)
		}
	}
	if bloat == nil || len(normal) == 0 {
		return nil, fmt.Errorf("selftest scenarios need a tag selftest:bloat scenario and at least one other")
	}

	// 1. refcopy hygiene
	var copies [3]*refcopy.Copy
	for i, name := range []string{"a", "b", "mutated"} {
		c, err := refcopy.Build(refcopy.Options{Source: src, Dest: filepath.Join(work, "copy-"+name)})
		if err != nil {
			return nil, err
		}
		copies[i] = c
	}
	rep.add("refcopy-allow-list", copies[0].Files > 0, "%d files, %d bytes, %d denied names skipped", copies[0].Files, copies[0].Bytes, len(copies[0].Skipped))
	bad, err := refcopy.Scan(copies[0].Root)
	rep.add("refcopy-scan-clean", err == nil && len(bad) == 0, "%v", bad)
	planted := filepath.Join(copies[0].Root, "common", ".env")
	if err := os.WriteFile(planted, []byte("X=1\n"), 0o600); err != nil {
		return nil, err
	}
	bad, _ = refcopy.Scan(copies[0].Root)
	_ = os.Remove(planted)
	rep.add("refcopy-scan-detects-planted-env", len(bad) == 1, "%v", bad)
	_, gerr := NewServiceTarget(ServiceConfig{Kind: KindPyRef, CopyDir: refcopy.Reference})
	rep.add("runner-refuses-reference-tree", gerr != nil, "%v", gerr)
	if err := refcopy.Mutate(copies[2].Root, SelfTestMutation); err != nil {
		return nil, fmt.Errorf("selftest mutation does not apply to this reference: %v", err)
	}

	mk := func(c *refcopy.Copy, label string) (*ServiceTarget, error) {
		return NewServiceTarget(ServiceConfig{Kind: KindPyRef, Label: label, CopyDir: c.Root, StateDir: mkdir(filepath.Join(work, "state-"+label))})
	}
	ta, err := mk(copies[0], "py-a")
	if err != nil {
		return nil, err
	}
	defer ta.Close()
	tb, err := mk(copies[1], "py-b")
	if err != nil {
		return nil, err
	}
	defer tb.Close()
	tm, err := mk(copies[2], "py-mutated")
	if err != nil {
		return nil, err
	}
	defer tm.Close()
	progress := func(s string) {
		if o.Progress != nil {
			fmt.Fprintln(o.Progress, s)
		}
	}

	// 2. Python against Python: zero diffs
	progress("selftest: python vs python")
	allow := &diff.AllowList{}
	same := runSerial(ta, tb, normal, allow)
	nonPass := 0
	var first string
	for _, r := range same {
		if r.Verdict != diff.Pass {
			nonPass++
			if first == "" {
				first = fmt.Sprintf("%s: %v %s", r.ID, r.Diffs, r.Error)
			}
		}
	}
	rep.add("python-vs-python-zero-diffs", nonPass == 0 && len(same) == len(normal), "%d scenarios, %d not passing %s", len(same), nonPass, first)

	// design 5.3 rules 1 and 3: every Python service started above proved, from
	// the launcher's import report, that no code came from outside the copy
	// (no host model_fetcher checkout, nothing from the reference tree) and ran
	// with git and the catalog neutralised.
	rep.add("python-imports-stay-inside-copy", ta.ImportsVerified() > 0 && tb.ImportsVerified() > 0, "%d + %d services verified", ta.ImportsVerified(), tb.ImportsVerified())

	// 3. golden record / replay round trip
	progress("selftest: golden round trip")
	store := GoldenStore{Dir: filepath.Join(work, "golden")}
	recErr := error(nil)
	for _, s := range normal {
		obs, err := ta.Observe(s)
		if err == nil {
			err = store.Save(s, GoldenProvenance{Kind: KindPyRef, Label: "py-a"}, obs)
		}
		if err != nil {
			recErr = err
			break
		}
	}
	gt := &GoldenTarget{Store: store}
	replay := runSerial(gt, tb, normal, allow)
	np := 0
	for _, r := range replay {
		if r.Verdict != diff.Pass {
			np++
		}
	}
	rep.add("golden-round-trip", recErr == nil && np == 0 && len(replay) == len(normal), "record error %v; %d of %d replays not passing", recErr, np, len(replay))
	changed := normal[0].Clone()
	changed.Title += " (edited)"
	_, serr := store.Load(changed)
	rep.add("golden-stale-detected", serr != nil && strings.Contains(serr.Error(), "stale"), "%v", serr)

	// 4. a mutated copy is detected
	progress("selftest: mutated copy")
	mut := runSerial(ta, tm, append(append([]*scenario.Scenario{}, normal...), bloat), allow)
	rep.Mutated = mut
	failed, passed := 0, 0
	var failedIDs []string
	for _, r := range mut {
		if r.Verdict == diff.Fail {
			failed++
			failedIDs = append(failedIDs, r.ID)
		} else if r.Verdict == diff.Pass {
			passed++
		} else {
			failedIDs = append(failedIDs, r.ID+" ("+string(r.Verdict)+": "+r.Error+")")
		}
	}
	bloatFails := false
	for _, r := range mut {
		if r.ID == bloat.ID && r.Verdict == diff.Fail {
			bloatFails = true
		}
	}
	rep.add("mutation-detected", failed > 0 && bloatFails, "%d scenarios fail and %d pass against the mutated copy; not passing: %s", failed, passed, strings.Join(failedIDs, "; "))

	// 5. the shrinker minimises the failing scenario
	progress("selftest: shrink")
	fails := func(s *scenario.Scenario) (bool, error) {
		a, err := ta.Observe(s)
		if err != nil {
			return false, err
		}
		b, err := tm.Observe(s)
		if err != nil {
			return false, err
		}
		return len(diff.Compare(s, a, b)) > 0, nil
	}
	if bloatFails {
		min, st := diff.Shrink(bloat, fails, 200)
		rep.Shrunk, rep.ShrinkStats = min, st
		stillFails, _ := fails(min)
		small := len(min.Requests) == 1 && len(min.Env) == 0 && len(min.Requests[0].Headers) == 0 && bodyBytes(min) < bodyBytes(bloat)/4
		rep.add("shrinker-minimises", stillFails && len(min.Requests) < len(bloat.Requests) && small,
			"%s -> %s (%d tries, %d accepted)", diff.Describe(bloat), diff.Describe(min), st.Tried, st.Accepted)
	} else {
		rep.add("shrinker-minimises", false, "the bloated scenario did not fail against the mutated copy")
	}
	return rep, nil
}

func mkdir(p string) string {
	_ = os.MkdirAll(p, 0o700)
	return p
}

// runSerial judges scenarios one after the other on two existing targets.
func runSerial(ref, cand Target, ss []*scenario.Scenario, al *diff.AllowList) []diff.ScenarioResult {
	out := make([]diff.ScenarioResult, 0, len(ss))
	for _, s := range ss {
		out = append(out, judgeOn(ref, cand, s, al))
	}
	return out
}

func bodyBytes(s *scenario.Scenario) int {
	n := 0
	for _, r := range s.Requests {
		n += len(r.JSON) + len(r.Body)
	}
	return n
}
