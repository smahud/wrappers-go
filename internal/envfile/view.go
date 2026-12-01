// Parity: n/a (design D7: immutable env View replaces os.environ mutation; observable behaviour of HOT-007/HOT-033 is kept) | HOT-033, HOT-034, HOT-035, CONTRACT-037
package envfile

import (
	"os"
	"sort"
	"strings"
	"sync/atomic"
)

// View is an immutable copy of the effective environment of the process: the OS environment at boot
// plus the file overlay applied by hot reloads. The process environment itself is never mutated
// (design D7); request code reads call-time variables through Current().Get.
// A nil *View behaves like an empty environment.
type View struct {
	vars map[string]string
}

// NewView copies vars into a new View.
func NewView(vars map[string]string) *View {
	m := make(map[string]string, len(vars))
	for k, v := range vars {
		m[k] = v
	}
	return &View{vars: m}
}

// FromEnviron builds a View from "NAME=value" entries (os.Environ format). The first '=' separates
// name from value; entries without a name are ignored; later duplicates win like a lookup would not
// (the OS never reports duplicates, so this is only deterministic behaviour for synthetic input).
func FromEnviron(environ []string) *View {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		m[kv[:i]] = kv[i+1:]
	}
	return &View{vars: m}
}

// ProcessEnviron returns the current process environment in os.Environ format. It exists so that the
// boot path (package app) and tests do not need to import os for this single purpose (archlint R6).
func ProcessEnviron() []string { return os.Environ() }

// Lookup is os.environ.get with presence: ok is false when the variable is absent. A variable that is
// set to the empty string is present.
func (v *View) Lookup(name string) (string, bool) {
	if v == nil {
		return "", false
	}
	s, ok := v.vars[name]
	return s, ok
}

// Get is os.environ.get(name, ""): the value, or "" when absent.
func (v *View) Get(name string) string {
	s, _ := v.Lookup(name)
	return s
}

// Len is the number of variables.
func (v *View) Len() int {
	if v == nil {
		return 0
	}
	return len(v.vars)
}

// Names returns the variable names in sorted order.
func (v *View) Names() []string {
	if v == nil {
		return nil
	}
	out := make([]string, 0, len(v.vars))
	for k := range v.vars {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Map returns a copy of the variables.
func (v *View) Map() map[string]string {
	m := make(map[string]string, v.Len())
	if v != nil {
		for k, val := range v.vars {
			m[k] = val
		}
	}
	return m
}

// String never prints values.
func (v *View) String() string { return "envfile.View" }

// Store publishes the current View atomically. Readers never see a torn view (design D7).
type Store struct {
	p atomic.Pointer[View]
}

// NewStore returns a Store holding v (an empty view when v is nil).
func NewStore(v *View) *Store {
	s := &Store{}
	if v == nil {
		v = &View{vars: map[string]string{}}
	}
	s.p.Store(v)
	return s
}

// Load returns the current View; never nil.
func (s *Store) Load() *View {
	if v := s.p.Load(); v != nil {
		return v
	}
	return &View{vars: map[string]string{}}
}

// Publish replaces the current View.
func (s *Store) Publish(v *View) {
	if v == nil {
		v = &View{vars: map[string]string{}}
	}
	s.p.Store(v)
}

var defaultStore Store

// Default is the process-wide Store behind Current().
func Default() *Store { return &defaultStore }

// Current returns the process-wide View. Before the boot path published one, the first call captures
// the OS environment (so unit tests and tools that never call app.Run still work).
func Current() *View {
	if v := defaultStore.p.Load(); v != nil {
		return v
	}
	defaultStore.p.CompareAndSwap(nil, FromEnviron(os.Environ()))
	return defaultStore.p.Load()
}

// Publish replaces the process-wide View (boot path and tests).
func Publish(v *View) { defaultStore.Publish(v) }
