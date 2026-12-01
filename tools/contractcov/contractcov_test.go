// Parity: docs/architecture/CORE_V2_DESIGN.md:326-329 (contractcov unit tests against fixtures), 6.6 | CONTRACT-051
package main

import (
	"bytes"
	"io/ioutil"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var spaceRE = regexp.MustCompile(` +`)

func fixture(t *testing.T) (*Matrix, *Design) {
	t.Helper()
	m, err := loadMatrix("testdata/matrix.json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("testdata/design.md")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := parseDesign(f, m)
	if err != nil {
		t.Fatal(err)
	}
	return m, d
}

func observe(t *testing.T, m *Matrix, withResults bool) *Observed {
	t.Helper()
	o := newObserved()
	f, err := os.Open("testdata/testjson.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := o.readTestJSON(f, m); err != nil {
		t.Fatal(err)
	}
	if withResults {
		b, _ := ioutil.ReadFile("testdata/results.json")
		if err := o.readResults(b, m); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

func statuses(r *Report) map[string]Status {
	out := map[string]Status{}
	for _, wr := range r.WPs {
		for _, row := range wr.Rows {
			out[row.ID] = row.Status
		}
	}
	return out
}

func TestIDsOfTestNames(t *testing.T) {
	p := map[string]bool{"AUTH": true, "HOT": true, "DEPLOY": true}
	cases := map[string]string{
		"TestC_AUTH_001_bearer":                  "AUTH-001",
		"TestC_AUTH_002_AUTH_003_multi":          "AUTH-002,AUTH-003",
		"TestC_HOT_007":                          "HOT-007",
		"TestC_HOT_007/sub":                      "HOT-007",
		"TestMatrix/DEPLOY-007/case":             "DEPLOY-007",
		"TestC_AUTH_001_x/HOT-002":               "AUTH-001,HOT-002",
		"TestC_AUTH_slug_001":                    "",
		"TestC_NOPE_001_x":                       "",
		"TestAuth001":                            "",
		"TestC_AUTH_01_short":                    "",
		"TestC_AUTH_001_HOT_notanumber_DEPLOY_9": "AUTH-001",
	}
	for name, want := range cases {
		if got := strings.Join(idsOfTest(name, p), ","); got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
}

func TestStatusModelAgainstFixtures(t *testing.T) {
	m, d := fixture(t)
	w, err := loadWaivers("testdata/waivers", m, d)
	if err != nil {
		t.Fatal(err)
	}
	r := build(m, d, w, observe(t, m, false), nil)
	got := statuses(r)
	want := map[string]Status{
		"AUTH-001": StPass, "AUTH-002": StPass, "AUTH-003": StPass,
		"HOT-001":    StFail,      // failing subtest named by id
		"HOT-002":    StUncovered, // skipped only
		"HOT-003":    StWaived,    // waiver (tests pass but the owner-approved deviation is the visible status)
		"DEPLOY-007": StPass,
		"AUTH-004":   StExcluded, "DEPLOY-021": StExcluded,
	}
	for id, st := range want {
		if got[id] != st {
			t.Errorf("%s: got %s want %s", id, got[id], st)
		}
	}
	if !r.Failing() {
		t.Error("FAIL and UNCOVERED present, the gate must fail")
	}
	if len(r.Unknown) != 1 || r.Unknown[0] != "AUTH-999" {
		t.Errorf("unknown ids: %v", r.Unknown)
	}
	if len(r.PkgFails) != 1 || r.PkgFails[0] != "x/broken" {
		t.Errorf("package failures (x/a has a failing test, x/broken has none): %v", r.PkgFails)
	}
	if r.Totals[StPass] != 4 || r.Totals[StFail] != 1 || r.Totals[StUncovered] != 1 || r.Totals[StWaived] != 1 || r.Totals[StExcluded] != 2 {
		t.Errorf("totals: %v", r.Totals)
	}
}

func TestScenarioVerdictsJoin(t *testing.T) {
	m, d := fixture(t)
	r := build(m, d, nil, observe(t, m, true), nil)
	if got := statuses(r); got["HOT-002"] != StPass || got["AUTH-001"] != StPass {
		t.Errorf("scenario PASS must cover an ID: %v", got)
	}
	o := newObserved()
	if err := o.readResults([]byte(`[{"id":"AUTH-002","verdict":"FAIL"}]`), m); err != nil {
		t.Fatal(err)
	}
	if got := statuses(build(m, d, nil, o, nil)); got["AUTH-002"] != StFail {
		t.Errorf("scenario FAIL: %v", got["AUTH-002"])
	}
	if err := o.readResults([]byte(`{"AUTH-001":"MAYBE"}`), m); err == nil {
		t.Error("unknown verdict must be rejected")
	}
}

func TestFailBeatsWaiverAndExcluded(t *testing.T) {
	m, d := fixture(t)
	o := newObserved()
	if err := o.readTestJSON(strings.NewReader(
		`{"Action":"fail","Package":"p","Test":"TestC_HOT_003_x"}`+"\n"+`{"Action":"fail","Package":"p","Test":"TestC_AUTH_004_x"}`+"\n"), m); err != nil {
		t.Fatal(err)
	}
	w, _ := loadWaivers("testdata/waivers", m, d)
	got := statuses(build(m, d, w, o, nil))
	if got["HOT-003"] != StFail || got["AUTH-004"] != StFail {
		t.Errorf("a failing test must never be hidden by a waiver or exclusion: %v", got)
	}
}

func TestDesignTableIsValidatedAgainstTheMatrix(t *testing.T) {
	m, _ := fixture(t)
	base, _ := ioutil.ReadFile("testdata/design.md")
	mutate := func(from, to string) string { return strings.Replace(string(base), from, to, 1) }
	bad := map[string]string{
		"count mismatch":    mutate("| WP02 | 1 | DEPLOY", "| WP02 | 3 | DEPLOY"),
		"unknown id":        mutate("AUTH 001-003", "AUTH 001-009"),
		"double assignment": mutate("DEPLOY 007", "DEPLOY 007; HOT 001"),
		"missing owner":     mutate("| AUTH-004 | informational only |\n", ""),
		"excluded+assigned": mutate("| DEPLOY-021 | dev supervisor |", "| DEPLOY-007 | dev supervisor |"),
		"no table":          "# nothing",
	}
	for name, doc := range bad {
		if _, err := parseDesign(strings.NewReader(doc), m); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestWaiverValidation(t *testing.T) {
	m, d := fixture(t)
	dir := t.TempDir()
	put := func(name, body string) {
		if err := ioutil.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"unknown.json":  `{"waivers":[{"id":"AUTH-999","reason":"r","approval":"a"}]}`,
		"noapprov.json": `{"waivers":[{"id":"HOT-001","reason":"r"}]}`,
		"noreason.json": `[{"id":"HOT-001","approval":"a"}]`,
		"excluded.json": `[{"id":"AUTH-004","reason":"r","approval":"a"}]`,
		"typo.json":     `[{"id":"HOT-001","reason":"r","aproval":"x"}]`,
		"broken.json":   `{`,
	} {
		put(name, body)
		if _, err := loadWaivers(dir, m, d); err == nil {
			t.Errorf("%s accepted", name)
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
	put("a.json", `[{"id":"HOT-001","reason":"r","approval":"a"}]`)
	put("b.json", `[{"id":"HOT-001","reason":"r","approval":"a"}]`)
	if _, err := loadWaivers(dir, m, d); err == nil {
		t.Error("a contract waived twice must be rejected")
	}
	_ = os.Remove(filepath.Join(dir, "b.json"))
	w, err := loadWaivers(dir, m, d)
	if err != nil || w["HOT-001"].Reason != "r" {
		t.Errorf("valid waiver: %v %v", w, err)
	}
	put("c.json", `{"waivers":[{"id":"HOT-002","kind":"equivalence","summary":"s","owner_approval":"o","evidence":["x"]}]}`)
	if w, err := loadWaivers(dir, m, d); err != nil || w["HOT-002"].Reason != "s" || w["HOT-002"].Approval != "o" {
		t.Errorf("summary/owner_approval spelling: %v %v", w, err)
	}
	_ = os.Remove(filepath.Join(dir, "c.json"))
	if w, err := loadWaivers(filepath.Join(dir, "missing"), m, d); err != nil || len(w) != 0 {
		t.Errorf("a missing directory is no waivers: %v %v", w, err)
	}
}

func TestCLIGateExitCodesAndOutputs(t *testing.T) {
	args := []string{"-matrix", "testdata/matrix.json", "-design", "testdata/design.md", "-waivers", "testdata/waivers", "-test-json", "testdata/testjson.txt"}
	var out, errb bytes.Buffer
	if code := run(args, nil, &out, &errb); code != 1 {
		t.Fatalf("failing evidence: exit %d (%s)", code, errb.String())
	}
	text := spaceRE.ReplaceAllString(out.String(), " ")
	for _, want := range []string{"== WP06 httpx (6 contracts)", "FAIL HOT-001", "UNCOVERED HOT-002 only skipped tests", "WAIVED HOT-003 partial: equivalence [design section 8 Q5]",
		"EXCLUDED AUTH-004 informational only", "PKGFAIL x/broken", "warning: evidence names unknown contract id AUTH-999", "== TOTAL PASS=4 FAIL=1 UNCOVERED=1 WAIVED=1 EXCLUDED=2"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	// stdin input, WP filter, passing slice of the matrix
	pass := `{"Action":"pass","Package":"p","Test":"TestC_DEPLOY_007_x"}` + "\n"
	out.Reset()
	code := run([]string{"-matrix", "testdata/matrix.json", "-design", "testdata/design.md", "-waivers", "testdata/waivers", "-test-json", "-", "-wp", "wp02"}, strings.NewReader(pass), &out, &errb)
	if code != 0 || !strings.Contains(spaceRE.ReplaceAllString(out.String(), " "), "PASS DEPLOY-007") || strings.Contains(out.String(), "WP06") {
		t.Errorf("WP02 slice: exit %d\n%s", code, out.String())
	}
	out.Reset()
	if code := run([]string{"-matrix", "testdata/matrix.json", "-design", "testdata/design.md", "-waivers", "testdata/waivers", "-json", "-wp", "WP02"}, nil, &out, &errb); code != 1 ||
		!strings.Contains(out.String(), `"status": "UNCOVERED"`) {
		t.Errorf("json: exit %d\n%s", code, out.String())
	}
	out.Reset()
	if code := run(append(append([]string(nil), args...), "-summary"), nil, &out, &errb); code != 1 || strings.Contains(out.String(), "HOT-001") {
		t.Errorf("summary must omit per-ID lines (exit %d)", code)
	}
	// usage / data errors exit 2
	for name, a := range map[string][]string{
		"missing matrix": {"-matrix", "testdata/nope.json"},
		"unknown wp":     {"-matrix", "testdata/matrix.json", "-design", "testdata/design.md", "-wp", "WP77"},
		"bad flag":       {"-bogus"},
		"missing input":  {"-matrix", "testdata/matrix.json", "-design", "testdata/design.md", "-test-json", "testdata/nope.txt"},
	} {
		if code := run(a, nil, &out, &errb); code != 2 {
			t.Errorf("%s: exit %d", name, code)
		}
	}
}

// The real inputs: all 698 contract IDs are partitioned over the WPs and the exclusion list,
// and with no evidence every owned ID is UNCOVERED (the gate fails closed).
func TestRealMatrixAndDesignPartition698(t *testing.T) {
	root := filepath.Join("..", "..")
	m, err := loadMatrix(filepath.Join(root, "report", "evidence", "g1_g2_raw.json"))
	if err != nil {
		t.Skipf("evidence not present: %v", err)
	}
	f, err := os.Open(filepath.Join(root, "docs", "architecture", "CORE_V2_DESIGN.md"))
	if err != nil {
		t.Skipf("design not present: %v", err)
	}
	defer f.Close()
	d, err := parseDesign(f, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Order) != 698 || len(d.Owner) != 689 || len(d.Excluded) != 9 {
		t.Fatalf("matrix %d owners %d excluded %d", len(m.Order), len(d.Owner), len(d.Excluded))
	}
	r := build(m, d, nil, newObserved(), nil)
	if r.Totals[StUncovered] != 689 || r.Totals[StExcluded] != 9 || !r.Failing() {
		t.Errorf("totals %v", r.Totals)
	}
	if d.Owner["DEPLOY-007"] != "WP02" || d.Owner["CONTRACT-051"] != "WP02" {
		t.Errorf("WP02 owns DEPLOY-007 and CONTRACT-051, got %s %s", d.Owner["DEPLOY-007"], d.Owner["CONTRACT-051"])
	}
}

// Go 1.19 prints "FAIL\t<pkg> [build failed]" as a plain line, with no JSON event, when a
// package does not build, vet or set up. It must surface as a package failure even when
// the package's IDs are also covered by a passing test elsewhere.
func TestC_CONTRACT_051_build_failure_without_json_event_is_a_package_failure(t *testing.T) {
	m, _ := fixture(t)
	in := strings.Join([]string{
		`{"Action":"pass","Package":"x/ok","Test":"TestC_DEPLOY_007_guard"}`,
		`{"Action":"pass","Package":"x/ok","Elapsed":0.1}`,
		"FAIL\tx/bf [build failed]",
		"FAIL\tx/su [setup failed]",
		"FAIL\tx/plain\t0.012s", // an ordinary failed run is reported by its JSON events, not by this line
		"ok  \tx/other\t0.1s",
	}, "\n") + "\n"
	o := newObserved()
	if err := o.readTestJSON(strings.NewReader(in), m); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(o.PkgFails, ","); got != "x/bf,x/su" {
		t.Errorf("package failures = %q, want x/bf,x/su", got)
	}
	// through the CLI: the gate fails and the output names the package
	var out, errb bytes.Buffer
	code := run([]string{"-matrix", "testdata/matrix.json", "-design", "testdata/design.md", "-waivers", "testdata/waivers", "-test-json", "-", "-wp", "WP02"},
		strings.NewReader(in), &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "PKGFAIL   x/bf") {
		t.Errorf("exit %d\n%s", code, out.String())
	}
}

// A non-zero go test exit status that nothing else explains (toolchain error, killed
// process) fails the gate; one explained by a failing test or package does not add noise.
func TestC_CONTRACT_051_unexplained_go_test_exit_status_fails_the_gate(t *testing.T) {
	pass := `{"Action":"pass","Package":"p","Test":"TestC_DEPLOY_007_x"}` + "\n"
	base := []string{"-matrix", "testdata/matrix.json", "-design", "testdata/design.md", "-waivers", "testdata/waivers", "-test-json", "-", "-wp", "WP02"}
	stderrFile := filepath.Join(t.TempDir(), "test.stderr")
	if err := ioutil.WriteFile(stderrFile, []byte("\n# x/bf\nbf_test.go:3:2: declared but not used\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run(append(append([]string(nil), base...), "-go-exit", "0"), strings.NewReader(pass), &out, &errb); code != 0 {
		t.Errorf("exit 0 from go test must keep the gate green: %d\n%s", code, out.String())
	}
	out.Reset()
	code := run(append(append([]string(nil), base...), "-go-exit", "2", "-go-stderr", stderrFile), strings.NewReader(pass), &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "PKGFAIL   go test (exit status 2, no failing test or package reported): # x/bf | bf_test.go:3:2: declared but not used") {
		t.Errorf("unexplained exit status: %d\n%s", code, out.String())
	}
	// explained by a failing test: no extra package failure
	failing := `{"Action":"fail","Package":"p","Test":"TestC_DEPLOY_007_x"}` + "\n"
	out.Reset()
	run(append(append([]string(nil), base...), "-go-exit", "1"), strings.NewReader(failing), &out, &errb)
	if strings.Contains(out.String(), "PKGFAIL") {
		t.Errorf("an explained exit status must not add a package failure:\n%s", out.String())
	}
}
