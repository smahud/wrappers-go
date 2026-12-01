// Parity: docs/architecture/CORE_V2_DESIGN.md:326-329 (TestC_<ID> naming, section 5.8), 5.4 (results.json) | CONTRACT-051
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Evidence is everything observed for one contract ID.
type Evidence struct {
	Pass []string
	Fail []string
	Skip []string
	// Scenario verdicts from results.json files.
	ScenPass int
	ScenFail int
}

// Observed is the join input: evidence per ID plus anything that could not be attributed.
type Observed struct {
	ByID     map[string]*Evidence
	Unknown  map[string]bool // IDs named by tests that are not in the matrix
	PkgFails []string        // packages that failed without a failing test (build error, panic, timeout)
	Tests    int
	anyFail  bool // some test event failed
}

// buildFailRE matches the plain line go test (1.19) prints, without any JSON event,
// for a package that did not build, vet or set up: "FAIL\tpkg [build failed]".
var buildFailRE = regexp.MustCompile(`^FAIL\s+(\S+)\s+\[(build|setup) failed\]\s*$`)

// noteGoExit records the exit status of the "go test" run itself: a non-zero
// status that no failing test event and no failing package explains must not be
// silent (for example a toolchain error or a killed process).
func (o *Observed) noteGoExit(code int, detail string) {
	if code == 0 || o.anyFail || len(o.PkgFails) > 0 {
		return
	}
	msg := fmt.Sprintf("go test (exit status %d, no failing test or package reported)", code)
	if detail != "" {
		msg += ": " + detail
	}
	o.PkgFails = append(o.PkgFails, msg)
}

func newObserved() *Observed {
	return &Observed{ByID: map[string]*Evidence{}, Unknown: map[string]bool{}}
}

func (o *Observed) ev(id string) *Evidence {
	e := o.ByID[id]
	if e == nil {
		e = &Evidence{}
		o.ByID[id] = e
	}
	return e
}

type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
}

var (
	dashSegRE = regexp.MustCompile(`^[A-Z]+-\d{3}$`)
	numTokRE  = regexp.MustCompile(`^\d{3}$`)
)

// idsOfTest extracts contract IDs from a go test name. Rules (section 5.8):
//   - top-level "TestC_<PREFIX>_<NNN>[_<PREFIX>_<NNN>...][_slug]" (non alnum of the ID replaced by "_")
//   - any "/" separated segment that is exactly "<PREFIX>-<NNN>" (subtest form "<ID>/...")
func idsOfTest(name string, prefixes map[string]bool) []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for i, seg := range strings.Split(name, "/") {
		if i == 0 && strings.HasPrefix(seg, "TestC_") {
			toks := strings.Split(strings.TrimPrefix(seg, "TestC_"), "_")
			for j := 0; j+1 < len(toks); {
				if prefixes[toks[j]] && numTokRE.MatchString(toks[j+1]) {
					n, _ := strconv.Atoi(toks[j+1])
					add(fmt.Sprintf("%s-%03d", toks[j], n))
					j += 2
					continue
				}
				break
			}
		}
		if dashSegRE.MatchString(seg) {
			add(seg)
		}
	}
	return ids
}

// readTestJSON consumes "go test -json" output (non JSON lines are ignored, except the
// "FAIL pkg [build failed]" line that go test prints for a package that did not build).
func (o *Observed) readTestJSON(r io.Reader, m *Matrix) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	failedTest := map[string]bool{} // package -> has a failing test
	pkgFail := map[string]bool{}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			if m := buildFailRE.FindStringSubmatch(line); m != nil {
				pkgFail[m[1]] = true
			}
			continue
		}
		var ev testEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
		default:
			continue
		}
		if ev.Test == "" {
			if ev.Action == "fail" {
				pkgFail[ev.Package] = true
			}
			continue
		}
		o.Tests++
		if ev.Action == "fail" {
			failedTest[ev.Package] = true
			o.anyFail = true
		}
		for _, id := range idsOfTest(ev.Test, m.Prefixes) {
			if _, ok := m.ByID[id]; !ok {
				o.Unknown[id] = true
				continue
			}
			e := o.ev(id)
			full := ev.Package + "." + ev.Test
			switch ev.Action {
			case "pass":
				e.Pass = append(e.Pass, full)
			case "fail":
				e.Fail = append(e.Fail, full)
			case "skip":
				e.Skip = append(e.Skip, full)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for pkg := range pkgFail {
		if !failedTest[pkg] {
			o.PkgFails = append(o.PkgFails, pkg)
		}
	}
	sortStrings(o.PkgFails)
	return nil
}

// readResults consumes a scenario results.json: {"AUTH-001": "PASS", ...} or
// {"results": {...}} or a list of {"id": ..., "verdict": ...}.
func (o *Observed) readResults(b []byte, m *Matrix) error {
	var flat map[string]json.RawMessage
	var list []struct {
		ID      string `json:"id"`
		Verdict string `json:"verdict"`
	}
	verdicts := map[string]string{}
	if err := json.Unmarshal(b, &list); err == nil {
		for _, x := range list {
			verdicts[x.ID] = x.Verdict
		}
	} else if err := json.Unmarshal(b, &flat); err == nil {
		if inner, ok := flat["results"]; ok {
			flat = nil
			if err := json.Unmarshal(inner, &flat); err != nil {
				return fmt.Errorf("results: %v", err)
			}
		}
		for k, v := range flat {
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return fmt.Errorf("results: %s: verdict must be a string", k)
			}
			verdicts[k] = s
		}
	} else {
		return fmt.Errorf("results: unsupported shape")
	}
	for id, v := range verdicts {
		if _, ok := m.ByID[id]; !ok {
			o.Unknown[id] = true
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(v)) {
		case "PASS":
			o.ev(id).ScenPass++
		case "FAIL":
			o.ev(id).ScenFail++
		default:
			return fmt.Errorf("results: %s: verdict %q is neither PASS nor FAIL", id, v)
		}
	}
	return nil
}
