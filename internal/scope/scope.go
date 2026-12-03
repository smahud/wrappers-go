// Parity: common/wrapper_scope.py:19-103 | DEPLOY-001, DEPLOY-002, DEPLOY-003, DEPLOY-004, CONTRACT-001, DASHBOARD-007, DASHBOARD-008, DASHBOARD-036

// Package scope loads wrappers.json, the only authority for which services are active. It is the Go port of
// common/wrapper_scope.py: only "status": "production" enables a provider, every other status is frozen, an
// unreadable or malformed file fails closed, and the loader reads nothing but wrappers.json (provider directories
// are never visited). The dashboard service and the wrapper-scope CLI are its only users.
package scope

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Registry is the name of the model-registry service: always an inference dependency, never an inference wrapper.
const Registry = "model-registry"

// FileName is the only file the loader reads.
const FileName = "wrappers.json"

// Error is the Go form of WrapperScopeError: the requested execution is outside the metadata-approved scope.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

// IsScopeError reports whether err is (or wraps) a scope Error.
func IsScopeError(err error) bool {
	var se *Error
	return errors.As(err, &se)
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Entry is one wrappers.json entry: the name and the ordered, byte-preserving object.
type Entry struct {
	Name string
	Obj  *jsonedit.Obj
}

// Status is the entry's "status" (validated to be a string at load time).
func (e Entry) Status() string {
	s, _ := e.Obj.Str("status")
	return s
}

// Production reports status == "production".
func (e Entry) Production() bool { return e.Status() == "production" }

// ServiceKind is the entry's "service_kind" when it is a string ("" otherwise).
func (e Entry) ServiceKind() string {
	s, _ := e.Obj.Str("service_kind")
	return s
}

// Port returns the entry's port when it is an integer (not bool) in 1..65535.
func (e Entry) Port() (int, bool) {
	n, ok := e.Obj.Int("port")
	if !ok || n < 1 || n > 65535 {
		return 0, false
	}
	return int(n), true
}

// Wrappers is the validated content of the "wrappers" object, in file order.
type Wrappers struct {
	entries []Entry
	byName  map[string]int
	sig     string
	top     *jsonedit.Obj
}

// Names lists the service names in file order.
func (w *Wrappers) Names() []string {
	out := make([]string, len(w.entries))
	for i, e := range w.entries {
		out[i] = e.Name
	}
	return out
}

// Entries returns the entries in file order (the slice is a copy).
func (w *Wrappers) Entries() []Entry { return append([]Entry(nil), w.entries...) }

// Get returns the entry named name.
func (w *Wrappers) Get(name string) (Entry, bool) {
	i, ok := w.byName[name]
	if !ok {
		return Entry{}, false
	}
	return w.entries[i], true
}

// Signature is a compact, whitespace-insensitive rendering of the "wrappers" object. It changes whenever an
// entry changes and is the cache key component of DASHBOARD-024.
func (w *Wrappers) Signature() string { return w.sig }

// Dashboard returns the top-level "dashboard" object (nil when absent or null).
func (w *Wrappers) Dashboard() (*jsonedit.Obj, bool, error) {
	raw, ok := w.top.Get("dashboard")
	if !ok || string(raw) == "null" {
		return nil, false, nil
	}
	if len(raw) > 0 && raw[0] == '{' {
		o, err := jsonedit.Parse(raw)
		if err != nil {
			return nil, true, err
		}
		return o, true, nil
	}
	return nil, true, nil // present but not an object
}

// Source reads wrappers.json from Repo (empty means the current directory). ReadFile defaults to os.ReadFile and
// exists so a test can prove that no other file is ever opened.
type Source struct {
	Repo     string
	ReadFile func(string) ([]byte, error)
}

// New returns a Source for repo.
func New(repo string) *Source { return &Source{Repo: repo} }

// Path is <repo>/wrappers.json.
func (s *Source) Path() string {
	repo := s.Repo
	if repo == "" {
		repo = "."
	}
	return filepath.Join(repo, FileName)
}

func (s *Source) read() ([]byte, error) {
	if s.ReadFile != nil {
		return s.ReadFile(s.Path())
	}
	return os.ReadFile(s.Path())
}

// Load is load_wrappers: any read or decode problem is "cannot load authoritative wrapper status", a missing or
// empty "wrappers" object is "wrapper metadata is missing or empty", and every name and status is validated.
func (s *Source) Load() (*Wrappers, error) {
	path := s.Path()
	raw, err := s.read()
	if err != nil {
		return nil, fail("cannot load authoritative wrapper status: %s", path)
	}
	top, err := jsonedit.Parse(raw)
	if err != nil {
		return nil, fail("cannot load authoritative wrapper status: %s", path)
	}
	entries, ok := top.Obj("wrappers")
	if _, present := top.Get("wrappers"); !present {
		return nil, fail("cannot load authoritative wrapper status: %s", path)
	}
	if !ok || entries.Len() == 0 {
		return nil, fail("wrapper metadata is missing or empty: %s", path)
	}

	// Compute signature with sorted keys to match Python's json.dumps(entries, sort_keys=True).
	// This ensures cache invalidation depends only on content, not on entry order in the file.
	sig := canonicalSignature(entries)

	w := &Wrappers{byName: map[string]int{}, top: top, sig: sig}
	for _, m := range entries.Members() {
		if !nameRE.MatchString(m.Key) {
			return nil, fail("wrapper metadata contains an invalid service name")
		}
		cfg, isObj := entries.Obj(m.Key)
		if !isObj {
			return nil, fail("wrapper metadata has no valid status for %s", m.Key)
		}
		if _, isStr := cfg.Str("status"); !isStr {
			return nil, fail("wrapper metadata has no valid status for %s", m.Key)
		}
		w.byName[m.Key] = len(w.entries)
		w.entries = append(w.entries, Entry{Name: m.Key, Obj: cfg})
	}
	return w, nil
}

// canonicalSignature returns a compact JSON rendering of the wrappers object with keys sorted
// alphabetically at ALL nesting levels, matching Python's json.dumps(obj, sort_keys=True) behavior.
func canonicalSignature(entries *jsonedit.Obj) string {
	members := entries.Members()
	// Sort members by key.
	sort.Slice(members, func(i, j int) bool { return members[i].Key < members[j].Key })
	// Build a new object with sorted keys, recursively sorting nested objects.
	sorted := jsonedit.NewObj()
	for _, m := range members {
		sortedRaw := sortKeysRecursive(m.Raw)
		sorted.SetRaw(m.Key, sortedRaw)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, sorted.Bytes()); err != nil {
		// This should never happen since we're building from valid members.
		return ""
	}
	return compact.String()
}

// sortKeysRecursive recursively sorts all object keys in a JSON value to match
// Python's json.dumps(obj, sort_keys=True) behavior.
func sortKeysRecursive(raw json.RawMessage) json.RawMessage {
	// Try to parse as object first
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err == nil {
		// It's an object, sort its keys recursively
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sortedObj := make(map[string]json.RawMessage, len(obj))
		for _, k := range keys {
			sortedObj[k] = sortKeysRecursive(obj[k])
		}
		result, _ := json.Marshal(sortedObj)
		return result
	}
	// Try to parse as array
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		// It's an array, sort keys in each element
		sortedArr := make([]json.RawMessage, len(arr))
		for i, elem := range arr {
			sortedArr[i] = sortKeysRecursive(elem)
		}
		result, _ := json.Marshal(sortedArr)
		return result
	}
	// Primitive value (string, number, bool, null) - return as-is
	return raw
}

// Production is production_wrappers: the production entries in file order.
func (w *Wrappers) Production(includeRegistry bool) []string {
	var out []string
	for _, e := range w.entries {
		if e.Production() && (includeRegistry || e.Name != Registry) {
			out = append(out, e.Name)
		}
	}
	return out
}

// Frozen is frozen_wrappers: every entry whose status is not "production", in file order.
func (w *Wrappers) Frozen() []string {
	var out []string
	for _, e := range w.entries {
		if !e.Production() {
			out = append(out, e.Name)
		}
	}
	return out
}

// RequireProduction is require_production: "nvidia" is an alias of "nvidia-python"; unknown and frozen names
// raise the documented texts.
func (w *Wrappers) RequireProduction(name string) (string, error) {
	if name == "nvidia" {
		name = "nvidia-python"
	}
	e, ok := w.Get(name)
	if !ok {
		return "", fail("unknown wrapper: %s", name)
	}
	if !e.Production() {
		return "", fail("%s: status=%s; pending wrapper is frozen. "+
			"Do not read, analyze, edit, test, install, deploy, or probe this provider. "+
			"An explicit wrapper flag does not reactivate it.", name, e.Status())
	}
	return name, nil
}

// SelectWrappers is select_wrappers. requested == nil selects every production service (file order);
// otherwise the chosen names (plus the registry when includeRegistry) in file order.
func (w *Wrappers) SelectWrappers(requested []string, includeRegistry bool) ([]string, error) {
	active := w.Production(includeRegistry)
	if includeRegistry {
		if _, err := w.RequireProduction(Registry); err != nil {
			return nil, err
		}
	}
	var selected []string
	if requested == nil {
		selected = active
	} else {
		chosen := map[string]struct{}{}
		for _, name := range requested {
			n, err := w.RequireProduction(name)
			if err != nil {
				return nil, err
			}
			chosen[n] = struct{}{}
		}
		if _, hasReg := chosen[Registry]; !includeRegistry && hasReg {
			return nil, fail("model-registry is a dependency, not an inference wrapper")
		}
		if includeRegistry {
			n, err := w.RequireProduction(Registry)
			if err != nil {
				return nil, err
			}
			chosen[n] = struct{}{}
		}
		for _, name := range active {
			if _, ok := chosen[name]; ok {
				selected = append(selected, name)
			}
		}
	}
	if len(selected) == 0 {
		return nil, fail("no production wrapper is enabled in wrappers.json")
	}
	return selected, nil
}

// Service is one selected deployment service.
type Service struct {
	Name string
	Obj  *jsonedit.Obj
}

// SelectServices is select_services: the providers (plus the registry) and the top-level dashboard object as a
// control service appended last. requested == nil is the default selection; "dashboard" in requested asks for the
// control service explicitly.
func (s *Source) SelectServices(requested []string) ([]Service, error) {
	var providerNames []string
	providerSet := requested == nil // select_wrappers(None) selects all
	if requested != nil {
		for _, n := range requested {
			if n != "dashboard" {
				providerNames = append(providerNames, n)
			}
		}
		providerSet = len(providerNames) > 0
	}
	w, err := s.Load()
	if err != nil {
		return nil, err
	}
	var selected []string
	if providerSet {
		var names []string
		if requested != nil {
			names = providerNames
		}
		selected, err = w.SelectWrappers(names, true)
		if err != nil {
			return nil, err
		}
	}
	var services []Service
	for _, name := range selected {
		e, _ := w.Get(name)
		services = append(services, Service{Name: name, Obj: e.Obj})
	}
	dash, present, derr := w.Dashboard()
	if derr != nil {
		return nil, fail("cannot load dashboard metadata")
	}
	if present {
		if dash == nil {
			return nil, fail("dashboard is not enabled for deployment")
		}
		if st, _ := dash.Str("status"); st != "production" {
			return nil, fail("dashboard is not enabled for deployment")
		}
		port, ok := dash.Int("port")
		if !ok || port < 1 || port > 65535 {
			return nil, fail("invalid dashboard port")
		}
		for _, e := range w.entries {
			if portEquals(e.Obj, port) {
				return nil, fail("dashboard port conflicts with a reserved wrapper port")
			}
		}
		services = append(services, Service{Name: "dashboard", Obj: dash})
	} else if len(requested) > 0 && contains(requested, "dashboard") {
		return nil, fail("dashboard metadata is missing")
	}
	return services, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// portEquals is Python's `port in {config.get('port') ...}`: numeric equality (so 9106.0 and true == 1 collide).
func portEquals(o *jsonedit.Obj, port int64) bool {
	raw, ok := o.Get("port")
	if !ok {
		return false
	}
	switch string(raw) {
	case "true":
		return port == 1
	case "false":
		return port == 0
	}
	if len(raw) == 0 || !(raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9')) {
		return false
	}
	if n, ok := o.Int("port"); ok {
		return n == port
	}
	f, ok := parseFloat(string(raw))
	return ok && f == float64(port)
}

// PortOK is the shared port check of the install format and the dashboard: a JSON integer in 1..65535.
func PortOK(o *jsonedit.Obj) (int, bool) { return Entry{Obj: o}.Port() }

func parseFloat(s string) (float64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}
