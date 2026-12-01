// Parity: docs/architecture/CORE_V2_DESIGN.md:376-455 (6.1 WP table, 6.2 contract assignment, 6.4 exclusions) | CONTRACT-051
package main

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Design holds the machine-readable parts of the design document.
type Design struct {
	WPOrder  []string
	Title    map[string]string
	Wave     map[string]string
	Owner    map[string]string // contract id -> WP
	WPIDs    map[string][]string
	Excluded map[string]string // contract id -> reason
}

var (
	wpRE   = regexp.MustCompile(`^WP\d{2}$`)
	cellRE = regexp.MustCompile(`\s*\|\s*`)
)

func cells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return nil
	}
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	return cellRE.Split(strings.TrimSpace(line), -1)
}

// parseDesign reads sections 6.1, 6.2 and 6.4 and checks them against the matrix:
// every matrix ID is in exactly one WP or in the exclusion table, the "#" column
// matches the expanded count, and no unknown ID is assigned.
func parseDesign(r io.Reader, m *Matrix) (*Design, error) {
	d := &Design{Title: map[string]string{}, Wave: map[string]string{}, Owner: map[string]string{},
		WPIDs: map[string][]string{}, Excluded: map[string]string{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	section := ""
	declared := map[string]int{}
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ") {
			switch {
			case strings.HasPrefix(line, "### 6.1 "):
				section = "6.1"
			case strings.HasPrefix(line, "### 6.2 "):
				section = "6.2"
			case strings.HasPrefix(line, "### 6.4 "):
				section = "6.4"
			default:
				section = ""
			}
			continue
		}
		switch section {
		case "6.1":
			c := cells(line)
			if len(c) >= 3 && wpRE.MatchString(c[0]) {
				d.WPOrder = append(d.WPOrder, c[0])
				d.Wave[c[0]] = c[1]
				d.Title[c[0]] = c[2]
			}
		case "6.2":
			c := cells(line)
			if len(c) < 3 || !wpRE.MatchString(c[0]) {
				continue
			}
			wp := c[0]
			n, err := strconv.Atoi(c[1])
			if err != nil {
				return nil, fmt.Errorf("design 6.2: %s has a non numeric count %q", wp, c[1])
			}
			declared[wp] = n
			if n == 0 {
				continue
			}
			for _, part := range strings.Split(c[2], ";") {
				fields := strings.Fields(strings.TrimSpace(part))
				if len(fields) < 2 {
					return nil, fmt.Errorf("design 6.2: %s has an unreadable group %q", wp, part)
				}
				ids, err := expandRanges(fields[0], strings.Join(fields[1:], " "))
				if err != nil {
					return nil, fmt.Errorf("design 6.2: %s: %v", wp, err)
				}
				for _, id := range ids {
					if _, ok := m.ByID[id]; !ok {
						return nil, fmt.Errorf("design 6.2: %s assigns unknown contract %s", wp, id)
					}
					if prev, dup := d.Owner[id]; dup {
						return nil, fmt.Errorf("design 6.2: %s assigned to both %s and %s", id, prev, wp)
					}
					d.Owner[id] = wp
					d.WPIDs[wp] = append(d.WPIDs[wp], id)
				}
			}
		case "6.4":
			if strings.HasPrefix(line, "Owner-decision") {
				section = ""
				continue
			}
			c := cells(line)
			if len(c) >= 2 && idRE.MatchString(c[0]) {
				if _, ok := m.ByID[c[0]]; !ok {
					return nil, fmt.Errorf("design 6.4: excludes unknown contract %s", c[0])
				}
				d.Excluded[c[0]] = c[1]
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(declared) == 0 {
		return nil, fmt.Errorf("design: section 6.2 (contract assignment table) not found")
	}
	for wp, n := range declared {
		if len(d.WPIDs[wp]) != n {
			return nil, fmt.Errorf("design 6.2: %s declares %d contracts but its ranges expand to %d", wp, n, len(d.WPIDs[wp]))
		}
		sortIDs(d.WPIDs[wp])
	}
	for id := range d.Excluded {
		if wp, dup := d.Owner[id]; dup {
			return nil, fmt.Errorf("design: %s is both excluded and assigned to %s", id, wp)
		}
	}
	var missing []string
	for _, id := range m.Order {
		if _, ok := d.Owner[id]; ok {
			continue
		}
		if _, ok := d.Excluded[id]; ok {
			continue
		}
		missing = append(missing, id)
	}
	if len(missing) > 0 {
		sortIDs(missing)
		return nil, fmt.Errorf("design: %d contract(s) have no owner and are not excluded: %s", len(missing), strings.Join(firstN(missing, 8), ", "))
	}
	return d, nil
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return append(append([]string(nil), s[:n]...), "...")
	}
	return s
}
