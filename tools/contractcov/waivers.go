// Parity: docs/architecture/CORE_V2_DESIGN.md:326-329,443-454 (waiver rules, section 5.8 and 6.4) | CONTRACT-051
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"path/filepath"
	"sort"
	"strings"
)

// Waiver is an owner-approved deviation on a contract that stays in scope.
// Files may spell the explanation "reason" or "summary" and the owner-approval
// reference "approval" or "owner_approval"; any further descriptive fields
// (kind, observable_difference, evidence, ...) are kept in the file for readers
// and ignored here.
type Waiver struct {
	ID            string `json:"id"`
	Reason        string `json:"reason"`
	Summary       string `json:"summary"`
	Approval      string `json:"approval"`
	OwnerApproval string `json:"owner_approval"`
	Partial       bool   `json:"partial,omitempty"`
	File          string `json:"-"`
}

func (w *Waiver) normalise() {
	if strings.TrimSpace(w.Reason) == "" {
		w.Reason = w.Summary
	}
	if strings.TrimSpace(w.Approval) == "" {
		w.Approval = w.OwnerApproval
	}
}

type waiverFile struct {
	WP      string   `json:"wp,omitempty"`
	Waivers []Waiver `json:"waivers"`
}

// parseWaivers accepts {"wp": "...", "waivers": [...]} or a bare array.
func parseWaivers(b []byte, name string) ([]Waiver, error) {
	b = bytes.TrimSpace(b)
	var list []Waiver
	dec := json.NewDecoder(bytes.NewReader(b))
	if len(b) > 0 && b[0] == '[' {
		if err := dec.Decode(&list); err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
	} else {
		var wf waiverFile
		if err := dec.Decode(&wf); err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		list = wf.Waivers
	}
	for i := range list {
		list[i].File = name
		list[i].normalise()
	}
	return list, nil
}

// loadWaivers reads every *.json file of a directory (a missing directory is no waivers).
func loadWaivers(dir string, m *Matrix, d *Design) (map[string]Waiver, error) {
	out := map[string]Waiver{}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	for _, f := range files {
		b, err := ioutil.ReadFile(f)
		if err != nil {
			return nil, err
		}
		list, err := parseWaivers(b, filepath.Base(f))
		if err != nil {
			return nil, err
		}
		for _, w := range list {
			if _, ok := m.ByID[w.ID]; !ok {
				return nil, fmt.Errorf("%s: waiver for unknown contract %q", w.File, w.ID)
			}
			if strings.TrimSpace(w.Reason) == "" || strings.TrimSpace(w.Approval) == "" {
				return nil, fmt.Errorf("%s: waiver %s needs a reason and an owner-approval reference", w.File, w.ID)
			}
			if _, ex := d.Excluded[w.ID]; ex {
				return nil, fmt.Errorf("%s: %s is excluded and cannot be waived", w.File, w.ID)
			}
			if prev, dup := out[w.ID]; dup {
				return nil, fmt.Errorf("%s: %s is already waived in %s", w.File, w.ID, prev.File)
			}
			out[w.ID] = w
		}
	}
	return out, nil
}
