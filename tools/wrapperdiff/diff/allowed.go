// Parity: docs/architecture/CORE_V2_DESIGN.md:295 (section 5.4 allowed diffs), 6.6 WP09 (tests/diff/allowed_diffs.yaml) | enabling WP09, owns no contract IDs
package diff

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// Allowed is one documented, owner-approved difference.
type Allowed struct {
	ID            string // contract id the difference belongs to (required)
	Scenario      string // glob over scenario ids ("" = every scenario touching ID)
	Level         string // "" = any level
	Field         string // glob over Diff.Field (required)
	Justification string
	Approval      string // owner-approved reference (PR, resolution id)
}

// AllowList is the parsed tests/diff/allowed_diffs.yaml.
type AllowList struct{ Entries []Allowed }

var allowedIDRE = regexp.MustCompile(`^[A-Z]+-[0-9]{3}$`)

// ParseAllowed reads the restricted YAML of allowed_diffs.yaml:
//
//	allowed:
//	  - id: AUTH-006
//	    scenario: "auth-*"
//	    level: L0
//	    field: "header:x-request-id"
//	    justification: "why"
//	    approval: "owner-approved: reference"
//
// "allowed: []" and comments are accepted. Every entry needs id, field,
// justification and approval (an entry may never allow every difference of a
// contract); anything else in the file is an error with its line number.
func ParseAllowed(r io.Reader) (*AllowList, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	al := &AllowList{}
	var cur *Allowed
	seenTop := false
	line := 0
	flush := func() error {
		if cur == nil {
			return nil
		}
		if !allowedIDRE.MatchString(cur.ID) {
			return fmt.Errorf("entry %q: id must look like AUTH-006", cur.ID)
		}
		if strings.TrimSpace(cur.Field) == "" {
			return fmt.Errorf("entry %s: field is required (an entry may not allow every difference of a contract)", cur.ID)
		}
		if strings.TrimSpace(cur.Justification) == "" || strings.TrimSpace(cur.Approval) == "" {
			return fmt.Errorf("entry %s: justification and approval are required", cur.ID)
		}
		switch cur.Level {
		case "", "L0", "L1", "L2", "L3", "L4", "O2":
		default:
			return fmt.Errorf("entry %s: unknown level %q", cur.ID, cur.Level)
		}
		al.Entries = append(al.Entries, *cur)
		cur = nil
		return nil
	}
	for sc.Scan() {
		line++
		raw := sc.Text()
		t := strings.TrimSpace(stripComment(raw))
		if t == "" {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))
		if strings.ContainsRune(raw[:indent], '\t') {
			return nil, fmt.Errorf("line %d: tabs are not allowed", line)
		}
		if indent == 0 {
			if seenTop {
				return nil, fmt.Errorf("line %d: unexpected top-level content %q", line, t)
			}
			if t == "allowed: []" || t == "allowed:[]" {
				seenTop = true
				continue
			}
			if t != "allowed:" {
				return nil, fmt.Errorf("line %d: the file must start with \"allowed:\"", line)
			}
			seenTop = true
			continue
		}
		if !seenTop {
			return nil, fmt.Errorf("line %d: content before \"allowed:\"", line)
		}
		if strings.HasPrefix(t, "- ") || t == "-" {
			if err := flush(); err != nil {
				return nil, fmt.Errorf("line %d: %v", line, err)
			}
			cur = &Allowed{}
			t = strings.TrimSpace(strings.TrimPrefix(t, "-"))
			if t == "" {
				continue
			}
		}
		if cur == nil {
			return nil, fmt.Errorf("line %d: key outside a list entry", line)
		}
		i := strings.Index(t, ":")
		if i <= 0 {
			return nil, fmt.Errorf("line %d: expected key: value, got %q", line, t)
		}
		key, val := strings.TrimSpace(t[:i]), strings.TrimSpace(t[i+1:])
		v, err := scalar(val)
		if err != nil {
			return nil, fmt.Errorf("line %d: %v", line, err)
		}
		switch key {
		case "id":
			cur.ID = v
		case "scenario":
			cur.Scenario = v
		case "level":
			cur.Level = v
		case "field":
			cur.Field = v
		case "justification":
			cur.Justification = v
		case "approval":
			cur.Approval = v
		default:
			return nil, fmt.Errorf("line %d: unknown key %q", line, key)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !seenTop {
		return nil, fmt.Errorf("empty file: expected \"allowed:\"")
	}
	if err := flush(); err != nil {
		return nil, fmt.Errorf("end of file: %v", err)
	}
	return al, nil
}

// LoadAllowed reads path; a missing file is an empty list.
func LoadAllowed(p string) (*AllowList, error) {
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return &AllowList{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	al, err := ParseAllowed(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", p, err)
	}
	return al, nil
}

// stripComment removes a trailing " # comment" that is outside quotes.
func stripComment(s string) string {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inD {
				inS = !inS
			}
		case '"':
			if !inS {
				inD = !inD
			}
		case '#':
			if !inS && !inD && (i == 0 || s[i-1] == ' ') {
				return s[:i]
			}
		}
	}
	return s
}

func scalar(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	if v[0] == '"' {
		if len(v) < 2 || v[len(v)-1] != '"' {
			return "", fmt.Errorf("unterminated double quoted string")
		}
		body := v[1 : len(v)-1]
		body = strings.ReplaceAll(body, `\"`, `"`)
		body = strings.ReplaceAll(body, `\\`, `\`)
		return body, nil
	}
	if v[0] == '\'' {
		if len(v) < 2 || v[len(v)-1] != '\'' {
			return "", fmt.Errorf("unterminated single quoted string")
		}
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'"), nil
	}
	if strings.ContainsAny(v[:1], "[{|>&*!") {
		return "", fmt.Errorf("unsupported YAML construct %q (only plain and quoted scalars)", v)
	}
	return v, nil
}

// Match returns the entry that allows d for scenario sc, or nil.
func (al *AllowList) Match(sc *scenario.Scenario, d Diff) *Allowed {
	if al == nil {
		return nil
	}
	for i := range al.Entries {
		e := &al.Entries[i]
		if !hasContract(sc.Contracts, e.ID) && !hasContract(sc.Touched, e.ID) {
			continue
		}
		if e.Scenario != "" {
			if ok, _ := path.Match(e.Scenario, sc.ID); !ok {
				continue
			}
		}
		if e.Level != "" && e.Level != d.Level {
			continue
		}
		if e.Field != "" {
			if ok, _ := path.Match(e.Field, d.Field); !ok {
				continue
			}
		}
		return e
	}
	return nil
}

func hasContract(l []string, id string) bool {
	for _, c := range l {
		if c == id {
			return true
		}
	}
	return false
}

// Split separates the diffs that fail the run from the ones an entry allows.
func (al *AllowList) Split(sc *scenario.Scenario, ds []Diff) (failing []Diff, allowed []AllowedDiff) {
	for _, d := range ds {
		if e := al.Match(sc, d); e != nil {
			allowed = append(allowed, AllowedDiff{Diff: d, ID: e.ID, Justification: e.Justification, Approval: e.Approval})
			continue
		}
		failing = append(failing, d)
	}
	return failing, allowed
}

// AllowedDiff is a diff that an allowed_diffs.yaml entry covers.
type AllowedDiff struct {
	Diff          Diff   `json:"diff"`
	ID            string `json:"id"`
	Justification string `json:"justification"`
	Approval      string `json:"approval"`
}
