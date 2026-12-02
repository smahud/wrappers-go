// Parity: docs/architecture/CORE_V2_DESIGN.md:295, 541-543 (results.json maps contract IDs to PASS/FAIL) | enabling WP09, owns no contract IDs
package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
)

// Verdict of one scenario.
type Verdict string

// Verdicts. ERROR means the scenario could not be judged (a target did not
// start, a golden was stale); it counts as a failure for every contract it touches.
const (
	Pass  Verdict = "PASS"
	Fail  Verdict = "FAIL"
	Error Verdict = "ERROR"
)

// ScenarioResult is the judged outcome of one scenario.
type ScenarioResult struct {
	ID        string   `json:"id"`
	Contracts []string `json:"contracts,omitempty"`
	// Touched ids are labels only: Summarise never turns them into a verdict.
	Touched []string      `json:"contracts_touched,omitempty"`
	Verdict Verdict       `json:"verdict"`
	Diffs   []Diff        `json:"diffs,omitempty"`
	Allowed []AllowedDiff `json:"allowed,omitempty"`
	Error   string        `json:"error,omitempty"`
	Millis  int64         `json:"ms,omitempty"`
}

// TargetInfo labels one side of the run.
type TargetInfo struct {
	Kind  string `json:"kind"` // pyref, go, golden
	Label string `json:"label,omitempty"`
}

// Results is the content of results.json / summary.json.
type Results struct {
	Kind      string     `json:"kind"` // "differential" (candidate go) or "selftest"
	Run       string     `json:"run"`
	Generated string     `json:"generated"`
	Reference TargetInfo `json:"reference"`
	Candidate TargetInfo `json:"candidate"`
	Totals    Totals     `json:"totals"`
	// Results maps contract id to PASS or FAIL: the format contractcov reads. Only
	// the ASSERTED contracts of a scenario (Scenario.Contracts) enter it; the ids a
	// generated scenario merely touches (Touched) are listed per scenario only.
	Results   map[string]string `json:"results"`
	Scenarios []ScenarioResult  `json:"scenarios"`
}

// Totals counts scenario verdicts.
type Totals struct {
	Scenarios int `json:"scenarios"`
	Pass      int `json:"pass"`
	Fail      int `json:"fail"`
	Error     int `json:"error"`
}

// Summarise builds the Results of a run. A contract is PASS only when every
// scenario that touches it passed; one FAIL or ERROR makes it FAIL.
func Summarise(kind, run string, ref, cand TargetInfo, rs []ScenarioResult, now time.Time) *Results {
	out := &Results{Kind: kind, Run: run, Generated: now.UTC().Format(time.RFC3339), Reference: ref, Candidate: cand,
		Results: map[string]string{}, Scenarios: rs}
	for _, r := range rs {
		out.Totals.Scenarios++
		switch r.Verdict {
		case Pass:
			out.Totals.Pass++
		case Fail:
			out.Totals.Fail++
		default:
			out.Totals.Error++
		}
		for _, id := range r.Contracts {
			if r.Verdict == Pass {
				if _, seen := out.Results[id]; !seen {
					out.Results[id] = string(Pass)
				}
			} else {
				out.Results[id] = string(Fail)
			}
		}
	}
	return out
}

// Kinds of results.
const (
	// KindDifferential compares the Go candidate with the Python reference or a
	// golden recorded from it: the only kind that is parity evidence.
	KindDifferential = "differential"
	// KindOracle judges a Go-only run by invariant and metamorphic oracles.
	KindOracle = "oracle"
	// KindSelftest is a harness self-test (Python against Python, golden round trips).
	KindSelftest = "selftest"
)

// FileName is the name the results are stored under. Only a differential run
// is evidence for contractcov (the Makefile feeds report/evidence/diff/*/results.json
// to it), so only it is called results.json; oracle runs and self-tests are
// stored as oracle.json / summary.json and can never be mistaken for parity evidence.
func (r *Results) FileName() string {
	switch r.Kind {
	case KindDifferential:
		return "results.json"
	case KindOracle:
		return "oracle.json"
	}
	return "summary.json"
}

// Write stores r under dir (created) and returns the path.
func (r *Results) Write(dir string) (string, error) {
	// defence in depth for design 5.3 rule 1: never create or write anything
	// inside the read-only reference tree, whatever the caller checked.
	if err := refcopy.Guard(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return "", err
	}
	p := filepath.Join(dir, r.FileName())
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o644); err != nil {
		return "", err
	}
	return p, os.Rename(tmp, p)
}

// Failed lists the ids of scenarios that did not pass.
func (r *Results) Failed() []string {
	var out []string
	for _, s := range r.Scenarios {
		if s.Verdict != Pass {
			out = append(out, s.ID)
		}
	}
	sort.Strings(out)
	return out
}

// Report renders a short human summary.
func (r *Results) Report() string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s run %s: %d scenarios, %d pass, %d fail, %d error (reference %s, candidate %s)\n",
		r.Kind, r.Run, r.Totals.Scenarios, r.Totals.Pass, r.Totals.Fail, r.Totals.Error, r.Reference.Kind, r.Candidate.Kind)
	for _, s := range r.Scenarios {
		if s.Verdict == Pass {
			continue
		}
		fmt.Fprintf(&b, "  %s %s\n", s.Verdict, s.ID)
		if s.Error != "" {
			fmt.Fprintf(&b, "    error: %s\n", s.Error)
		}
		for i, d := range s.Diffs {
			if i == 6 {
				fmt.Fprintf(&b, "    ... %d more\n", len(s.Diffs)-i)
				break
			}
			fmt.Fprintf(&b, "    %s\n", d)
		}
	}
	return b.String()
}
