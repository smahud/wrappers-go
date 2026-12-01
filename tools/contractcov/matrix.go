// Parity: report/G1_ORIGINAL_CONTRACT_MATRIX.md, report/evidence/g1_g2_raw.json (698 contract IDs) | CONTRACT-051
package main

import (
	"encoding/json"
	"fmt"
	"io/ioutil"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var idRE = regexp.MustCompile(`^([A-Z]+)-(\d{3})$`)

// Contract is one G1 matrix row (only the fields the report needs).
type Contract struct {
	ID       string
	Area     string
	Title    string
	Severity string
}

// Matrix is the ordered set of contracts.
type Matrix struct {
	Order    []string // matrix order
	ByID     map[string]*Contract
	Prefixes map[string]bool
}

type rawArea struct {
	Area      string `json:"area"`
	Contracts []struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Severity string `json:"severity"`
	} `json:"contracts"`
}

// loadMatrix reads the raw evidence JSON (a list of areas, each with contracts).
func loadMatrix(path string) (*Matrix, error) {
	b, err := ioutil.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseMatrix(b)
}

func parseMatrix(b []byte) (*Matrix, error) {
	var areas []rawArea
	if err := json.Unmarshal(b, &areas); err != nil {
		return nil, fmt.Errorf("matrix: %v", err)
	}
	m := &Matrix{ByID: map[string]*Contract{}, Prefixes: map[string]bool{}}
	for _, a := range areas {
		for _, c := range a.Contracts {
			mm := idRE.FindStringSubmatch(c.ID)
			if mm == nil {
				return nil, fmt.Errorf("matrix: malformed contract id %q", c.ID)
			}
			if _, dup := m.ByID[c.ID]; dup {
				return nil, fmt.Errorf("matrix: duplicate contract id %s", c.ID)
			}
			m.ByID[c.ID] = &Contract{ID: c.ID, Area: a.Area, Title: c.Title, Severity: c.Severity}
			m.Order = append(m.Order, c.ID)
			m.Prefixes[mm[1]] = true
		}
	}
	if len(m.Order) == 0 {
		return nil, fmt.Errorf("matrix: no contracts found")
	}
	return m, nil
}

// idLess orders IDs by prefix then number.
func idLess(a, b string) bool {
	ma, mb := idRE.FindStringSubmatch(a), idRE.FindStringSubmatch(b)
	if ma == nil || mb == nil {
		return a < b
	}
	if ma[1] != mb[1] {
		return ma[1] < mb[1]
	}
	na, _ := strconv.Atoi(ma[2])
	nb, _ := strconv.Atoi(mb[2])
	return na < nb
}

func sortIDs(ids []string) { sort.Slice(ids, func(i, j int) bool { return idLess(ids[i], ids[j]) }) }

// expandRanges turns "001-009, 012, 023-025" into zero padded IDs of one prefix.
func expandRanges(prefix, spec string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi := part, part
		if i := strings.Index(part, "-"); i >= 0 {
			lo, hi = strings.TrimSpace(part[:i]), strings.TrimSpace(part[i+1:])
		}
		a, err1 := strconv.Atoi(lo)
		z, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || z < a {
			return nil, fmt.Errorf("bad id range %q for %s", part, prefix)
		}
		for n := a; n <= z; n++ {
			out = append(out, fmt.Sprintf("%s-%03d", prefix, n))
		}
	}
	return out, nil
}
