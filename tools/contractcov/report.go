// Parity: docs/architecture/CORE_V2_DESIGN.md:326-329 (contractcov status model, section 5.8) | CONTRACT-051
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Status of one contract.
type Status string

const (
	StPass      Status = "PASS"
	StFail      Status = "FAIL"
	StUncovered Status = "UNCOVERED"
	StWaived    Status = "WAIVED"
	StExcluded  Status = "EXCLUDED"
)

var statusOrder = []Status{StPass, StFail, StUncovered, StWaived, StExcluded}

// Row is one report line.
type Row struct {
	ID       string   `json:"id"`
	WP       string   `json:"wp"`
	Status   Status   `json:"status"`
	Tests    []string `json:"tests,omitempty"`
	Failed   []string `json:"failed_tests,omitempty"`
	Skipped  []string `json:"skipped_tests,omitempty"`
	Scenario string   `json:"scenario,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// WPReport is the per-WP section.
type WPReport struct {
	WP     string         `json:"wp"`
	Title  string         `json:"title,omitempty"`
	Total  int            `json:"total"`
	Counts map[Status]int `json:"counts"`
	Rows   []Row          `json:"ids"`
}

// Report is the whole output.
type Report struct {
	WPs      []WPReport     `json:"wps"`
	Totals   map[Status]int `json:"totals"`
	Unknown  []string       `json:"unknown_ids,omitempty"`
	PkgFails []string       `json:"package_failures,omitempty"`
	Tests    int            `json:"tests_seen"`
}

const excludedWP = "-"

// build joins matrix, design, waivers and observations. wpFilter (may be empty) restricts the report.
func build(m *Matrix, d *Design, w map[string]Waiver, o *Observed, wpFilter map[string]bool) *Report {
	rep := &Report{Totals: map[Status]int{}, Tests: o.Tests, PkgFails: o.PkgFails}
	groups := append(append([]string(nil), d.WPOrder...), excludedWP)
	byWP := map[string][]string{}
	for _, id := range m.Order {
		wp := d.Owner[id]
		if _, ex := d.Excluded[id]; ex {
			wp = excludedWP
		}
		byWP[wp] = append(byWP[wp], id)
	}
	for _, wp := range groups {
		ids := byWP[wp]
		if len(ids) == 0 || (len(wpFilter) > 0 && !wpFilter[wp]) {
			continue
		}
		sortIDs(ids)
		wr := WPReport{WP: wp, Title: d.Title[wp], Total: len(ids), Counts: map[Status]int{}}
		if wp == excludedWP {
			wr.Title = "explicitly excluded (design 6.4)"
		}
		for _, id := range ids {
			row := rowFor(id, wp, d, w, o)
			wr.Rows = append(wr.Rows, row)
			wr.Counts[row.Status]++
			rep.Totals[row.Status]++
		}
		rep.WPs = append(rep.WPs, wr)
	}
	for id := range o.Unknown {
		rep.Unknown = append(rep.Unknown, id)
	}
	sortIDs(rep.Unknown)
	return rep
}

func rowFor(id, wp string, d *Design, w map[string]Waiver, o *Observed) Row {
	row := Row{ID: id, WP: wp}
	e := o.ByID[id]
	if e == nil {
		e = &Evidence{}
	}
	row.Tests = e.Pass
	row.Failed = e.Fail
	row.Skipped = e.Skip
	switch {
	case e.ScenFail > 0:
		row.Scenario = "FAIL"
	case e.ScenPass > 0:
		row.Scenario = "PASS"
	}
	waiver, waived := w[id]
	reason, excluded := d.Excluded[id]
	switch {
	case len(e.Fail) > 0 || e.ScenFail > 0:
		row.Status = StFail
	case excluded:
		row.Status = StExcluded
		row.Note = reason
	case waived:
		row.Status = StWaived
		row.Note = waiver.Reason + " [" + waiver.Approval + "]"
		if waiver.Partial {
			row.Note = "partial: " + row.Note
		}
	case len(e.Pass) > 0 || e.ScenPass > 0:
		row.Status = StPass
	default:
		row.Status = StUncovered
		if len(e.Skip) > 0 {
			row.Note = "only skipped tests"
		}
	}
	return row
}

// Failing reports whether the gate fails: any FAIL or UNCOVERED, or a package that failed to run.
func (r *Report) Failing() bool {
	return r.Totals[StFail] > 0 || r.Totals[StUncovered] > 0 || len(r.PkgFails) > 0
}

func counts(c map[Status]int) string {
	var parts []string
	for _, s := range statusOrder {
		parts = append(parts, fmt.Sprintf("%s=%d", s, c[s]))
	}
	return strings.Join(parts, " ")
}

// writeText prints per-ID status per WP and per-WP totals. summary prints totals only.
func (r *Report) writeText(out io.Writer, summary bool) {
	for _, wr := range r.WPs {
		fmt.Fprintf(out, "== %s %s (%d contracts)\n", wr.WP, short(wr.Title, 72), wr.Total)
		if !summary {
			for _, row := range wr.Rows {
				line := fmt.Sprintf("  %-9s %-14s", row.Status, row.ID)
				switch {
				case row.Status == StFail:
					line += " " + strings.Join(append(append([]string(nil), row.Failed...), scenFail(row)...), "; ")
				case row.Status == StPass:
					line += fmt.Sprintf(" %d test(s)", len(row.Tests))
					if row.Scenario == "PASS" {
						line += " + scenario"
					}
				case row.Note != "":
					line += " " + row.Note
				}
				fmt.Fprintln(out, line)
			}
		}
		fmt.Fprintf(out, "   %s total=%d\n", counts(wr.Counts), wr.Total)
	}
	fmt.Fprintf(out, "== TOTAL %s tests_seen=%d\n", counts(r.Totals), r.Tests)
	for _, id := range r.Unknown {
		fmt.Fprintf(out, "warning: evidence names unknown contract id %s\n", id)
	}
	for _, p := range r.PkgFails {
		fmt.Fprintf(out, "PKGFAIL   %s (failed without a failing test: build/vet/setup error, panic, timeout or toolchain failure)\n", p)
	}
}

func scenFail(row Row) []string {
	if row.Scenario == "FAIL" {
		return []string{"scenario verdict FAIL"}
	}
	return nil
}

func (r *Report) writeJSON(out io.Writer) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func sortStrings(s []string) { sort.Strings(s) }

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}
