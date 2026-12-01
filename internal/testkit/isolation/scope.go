// Parity: conftest.py:1-125, common/wrapper_scope.py:1-150, tests/test_wrapper_scope.py:62-108 | DEPLOY-007
package isolation

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SkipReason is the reference skip message for tests that reference a frozen provider.
const SkipReason = "Pending provider wrapper is frozen by wrappers.json; source access and testing are excluded. " +
	"Existing mixed-provider checks are deferred as a whole."

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Scope is the lifecycle metadata of wrappers.json: only status "production"
// enables a provider; every other status is frozen.
type Scope struct {
	Repo   string
	order  []string
	status map[string]string
}

// ScopeError is a fail-closed scope failure (exit code 2 for CLIs).
type ScopeError struct{ Msg string }

func (e *ScopeError) Error() string { return e.Msg }

// LoadScope reads repo/wrappers.json. Missing, malformed or empty metadata
// fails closed ("cannot load authoritative wrapper status").
func LoadScope(repo string) (*Scope, error) {
	// The reference always works from an absolute ROOT (Path(__file__).resolve());
	// resolve once so a relative repo can never make the frozen-dir guard fail open.
	abs, err := filepath.Abs(repo)
	if err != nil {
		return nil, &ScopeError{"cannot load authoritative wrapper status: " + repo}
	}
	repo = abs
	path := filepath.Join(repo, "wrappers.json")
	fail := &ScopeError{"cannot load authoritative wrapper status: " + path}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fail
	}
	var doc struct {
		Wrappers json.RawMessage `json:"wrappers"`
	}
	if json.Unmarshal(data, &doc) != nil || len(doc.Wrappers) == 0 {
		return nil, fail
	}
	// Keep the file order of the entries.
	dec := json.NewDecoder(strings.NewReader(string(doc.Wrappers)))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, &ScopeError{"wrapper metadata is missing or empty: " + path}
	}
	s := &Scope{Repo: repo, status: map[string]string{}}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, fail
		}
		name := kt.(string)
		var entry map[string]json.RawMessage
		if err := dec.Decode(&entry); err != nil {
			return nil, &ScopeError{"wrapper metadata has no valid status for " + name}
		}
		if !nameRE.MatchString(name) {
			return nil, &ScopeError{"wrapper metadata contains an invalid service name"}
		}
		var st string
		if json.Unmarshal(entry["status"], &st) != nil {
			return nil, &ScopeError{"wrapper metadata has no valid status for " + name}
		}
		s.order = append(s.order, name)
		s.status[name] = st
	}
	if len(s.order) == 0 {
		return nil, &ScopeError{"wrapper metadata is missing or empty: " + path}
	}
	return s, nil
}

// Production lists the production wrappers in file order.
func (s *Scope) Production() []string {
	return s.filter(func(st string) bool { return st == "production" })
}

// Frozen lists the pending/frozen wrappers in file order.
func (s *Scope) Frozen() []string {
	return s.filter(func(st string) bool { return st != "production" })
}

func (s *Scope) filter(f func(string) bool) []string {
	var out []string
	for _, n := range s.order {
		if f(s.status[n]) {
			out = append(out, n)
		}
	}
	return out
}

// RequireProduction rejects unknown and frozen wrappers; an explicit flag never
// reactivates a pending wrapper. "nvidia" is the alias of nvidia-python.
func (s *Scope) RequireProduction(name string) (string, error) {
	if name == "nvidia" {
		name = "nvidia-python"
	}
	st, ok := s.status[name]
	if !ok {
		return "", &ScopeError{"unknown wrapper: " + name}
	}
	if st != "production" {
		return "", &ScopeError{fmt.Sprintf("%s: status=%s; pending wrapper is frozen. "+
			"Do not read, analyze, edit, test, install, deploy, or probe this provider. "+
			"An explicit wrapper flag does not reactivate it.", name, st)}
	}
	return name, nil
}

// Registry is the model-registry dependency every deployment selection carries.
const Registry = "model-registry"

// Select validates requested wrappers (all production wrappers when none are
// requested) and returns them in file order. Like the reference
// select_wrappers(include_registry=True) it requires model-registry to be
// production and adds it to every explicit selection; a frozen registry
// fails closed even when it was not requested.
func (s *Scope) Select(requested []string) ([]string, error) {
	return s.selectWrappers(requested, true)
}

// SelectInference is the --inference-only variant: model-registry is a
// dependency, not an inference wrapper, so it is excluded from the default
// selection and an explicit request for it is rejected.
func (s *Scope) SelectInference(requested []string) ([]string, error) {
	return s.selectWrappers(requested, false)
}

func (s *Scope) selectWrappers(requested []string, includeRegistry bool) ([]string, error) {
	var active []string
	for _, n := range s.Production() {
		if includeRegistry || n != Registry {
			active = append(active, n)
		}
	}
	if includeRegistry {
		if _, err := s.RequireProduction(Registry); err != nil {
			return nil, err
		}
	}
	var sel []string
	if len(requested) == 0 {
		sel = active
	} else {
		chosen := map[string]bool{}
		for _, r := range requested {
			n, err := s.RequireProduction(r)
			if err != nil {
				return nil, err
			}
			chosen[n] = true
		}
		if !includeRegistry && chosen[Registry] {
			return nil, &ScopeError{"model-registry is a dependency, not an inference wrapper"}
		}
		if includeRegistry {
			chosen[Registry] = true
		}
		for _, n := range active {
			if chosen[n] {
				sel = append(sel, n)
			}
		}
	}
	if len(sel) == 0 {
		return nil, &ScopeError{"no production wrapper is enabled in wrappers.json"}
	}
	return sel, nil
}

// frozenDir returns the frozen wrapper whose directory contains path, or "".
func (s *Scope) frozenDir(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(s.Repo, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	first := strings.Split(rel, string(filepath.Separator))[0]
	for _, n := range s.Frozen() {
		if first == n {
			return n
		}
	}
	return ""
}

// CheckOpen is the Go form of the sys.audit "open" hook: it errors, before any
// file I/O, for a path under a frozen provider directory. A bare relative
// single name is ignored (it carries no parent).
func (s *Scope) CheckOpen(path string) error {
	if !filepath.IsAbs(path) && len(strings.Split(filepath.Clean(path), string(filepath.Separator))) == 1 {
		return nil
	}
	if n := s.frozenDir(path); n != "" {
		return fmt.Errorf("%s: frozen provider file access blocked before read by wrappers.json", n)
	}
	return nil
}

// ReadFile reads a file through CheckOpen.
func (s *Scope) ReadFile(path string) ([]byte, error) {
	if err := s.CheckOpen(path); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// CheckArgs rejects command line paths that point into a frozen provider
// ("<name>: pending provider wrapper is frozen by wrappers.json; collection is excluded").
// An argument may carry a "::" suffix (a test selector).
func (s *Scope) CheckArgs(args []string) error {
	for _, a := range args {
		if n := s.frozenDir(strings.SplitN(a, "::", 2)[0]); n != "" {
			return fmt.Errorf("%s: pending provider wrapper is frozen by wrappers.json; collection is excluded", n)
		}
	}
	return nil
}

// IgnoreDir reports whether a directory is excluded from collection and walks.
func (s *Scope) IgnoreDir(path string) bool { return s.frozenDir(path) != "" }

// SkipT is the part of *testing.T that SkipIfFrozen needs.
type SkipT interface {
	Helper()
	Skipf(format string, args ...interface{})
}

// SkipIfFrozen skips the test when it references a frozen provider.
func (s *Scope) SkipIfFrozen(t SkipT, providers ...string) {
	t.Helper()
	for _, p := range providers {
		if st, ok := s.status[p]; ok && st != "production" {
			t.Skipf("%s", SkipReason)
		}
	}
}

// GuardCLI is the shared pre-flight of operator tools that accept --wrapper:
// it returns exit code 2 (and writes the reason to stderr) before the tool
// starts any process, directory check or report write, and 0 otherwise.
func GuardCLI(repo string, wrappers []string, stderr io.Writer) int {
	return guardCLI(repo, wrappers, true, stderr)
}

// GuardCLIInference is GuardCLI for tools run with --inference-only.
func GuardCLIInference(repo string, wrappers []string, stderr io.Writer) int {
	return guardCLI(repo, wrappers, false, stderr)
}

func guardCLI(repo string, wrappers []string, includeRegistry bool, stderr io.Writer) int {
	s, err := LoadScope(repo)
	if err == nil {
		_, err = s.selectWrappers(wrappers, includeRegistry)
	}
	if err != nil {
		fmt.Fprintf(stderr, "[wrapper-scope][ERROR] %s\n", err)
		return 2
	}
	return 0
}

// Names returns every wrapper name known to the metadata, sorted.
func (s *Scope) Names() []string {
	out := append([]string(nil), s.order...)
	sort.Strings(out)
	return out
}
