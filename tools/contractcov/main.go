// Parity: docs/architecture/CORE_V2_DESIGN.md:326-329 (contractcov), 6.6 (make contract-report) | CONTRACT-051
// Command contractcov joins the 698 G1 contract IDs with "go test -json" output,
// scenario verdicts and owner waivers and prints PASS / FAIL / UNCOVERED / WAIVED /
// EXCLUDED per ID, grouped by owning work package, with per-WP totals.
//
// Usage: contractcov [-root DIR] [-matrix FILE] [-design FILE] [-waivers DIR]
//
//	[-test-json FILE|-]... [-results FILE]... [-go-exit N] [-go-stderr FILE]
//	[-wp WP03,WP04] [-summary] [-json]
//
// Exit status: 0 gate satisfied, 1 any FAIL or UNCOVERED (or a package that did not
// run), 2 usage or data error (unreadable inputs, inconsistent design table, bad waiver).
package main

import (
	"flag"
	"fmt"
	"io"
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
)

type multi []string

func (l *multi) String() string     { return strings.Join(*l, ",") }
func (l *multi) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("contractcov", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root")
	matrix := fs.String("matrix", "", "G1 raw evidence JSON (default <root>/report/evidence/g1_g2_raw.json)")
	design := fs.String("design", "", "design document with the WP table (default <root>/docs/architecture/CORE_V2_DESIGN.md)")
	waivers := fs.String("waivers", "", "directory of waiver files (default <root>/testdata/waivers)")
	wps := fs.String("wp", "", "comma separated WP ids to report (default all)")
	summary := fs.Bool("summary", false, "print per-WP totals only")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	goExit := fs.Int("go-exit", 0, "exit status of the go test run that produced -test-json; non-zero with no failing test or package is a gate failure")
	goStderr := fs.String("go-stderr", "", "stderr file of that go test run (its first lines explain an unexplained non-zero -go-exit)")
	var tj, results multi
	fs.Var(&tj, "test-json", "go test -json output file, or - for stdin (repeatable)")
	fs.Var(&results, "results", "scenario results.json file (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *matrix == "" {
		*matrix = filepath.Join(*root, "report", "evidence", "g1_g2_raw.json")
	}
	if *design == "" {
		*design = filepath.Join(*root, "docs", "architecture", "CORE_V2_DESIGN.md")
	}
	if *waivers == "" {
		*waivers = filepath.Join(*root, "testdata", "waivers")
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "contractcov: %v\n", err)
		return 2
	}
	m, err := loadMatrix(*matrix)
	if err != nil {
		return fail(err)
	}
	df, err := os.Open(*design)
	if err != nil {
		return fail(err)
	}
	d, err := parseDesign(df, m)
	df.Close()
	if err != nil {
		return fail(err)
	}
	w, err := loadWaivers(*waivers, m, d)
	if err != nil {
		return fail(err)
	}
	o := newObserved()
	stdinUsed := false
	for _, p := range tj {
		var r io.Reader
		if p == "-" {
			if stdinUsed {
				return fail(fmt.Errorf("stdin given twice"))
			}
			stdinUsed = true
			r = stdin
		} else {
			f, err := os.Open(p)
			if err != nil {
				return fail(err)
			}
			defer f.Close()
			r = f
		}
		if err := o.readTestJSON(r, m); err != nil {
			return fail(fmt.Errorf("%s: %v", p, err))
		}
	}
	if *goExit != 0 {
		o.noteGoExit(*goExit, firstLines(*goStderr, 3))
	}
	for _, p := range results {
		b, err := ioutil.ReadFile(p)
		if err != nil {
			return fail(err)
		}
		if err := o.readResults(b, m); err != nil {
			return fail(fmt.Errorf("%s: %v", p, err))
		}
	}
	filter := map[string]bool{}
	for _, wp := range strings.Split(*wps, ",") {
		wp = strings.ToUpper(strings.TrimSpace(wp))
		if wp == "" {
			continue
		}
		if _, ok := d.Title[wp]; !ok && wp != excludedWP {
			return fail(fmt.Errorf("unknown work package %q", wp))
		}
		filter[wp] = true
	}
	rep := build(m, d, w, o, filter)
	if *asJSON {
		if err := rep.writeJSON(stdout); err != nil {
			return fail(err)
		}
	} else {
		rep.writeText(stdout, *summary)
	}
	if rep.Failing() {
		return 1
	}
	return 0
}

// firstLines returns up to n non-empty leading lines of a file, joined by " | " ("" when unreadable).
func firstLines(path string, n int) string {
	if path == "" {
		return ""
	}
	b, err := ioutil.ReadFile(path)
	if err != nil {
		return ""
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
			if len(out) == n {
				break
			}
		}
	}
	return strings.Join(out, " | ")
}
