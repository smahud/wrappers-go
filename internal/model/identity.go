// Parity: common/model/identity.py:12-113; common/model/call_plan.py:1-37 | MODEL-018, MODEL-019, MODEL-020, MODEL-026, CONTRACT-010
package model

import (
	"strings"
	"sync"
	"sync/atomic"
)

// ValueError is a Python ValueError of the model plane. The registry service maps it to HTTP 400 and the wrappers
// map it to MODEL_CALL_PLAN_INVALID.
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

// CallPlanError is the Python CallPlanError (a ValueError subclass).
type CallPlanError struct{ Msg string }

func (e *CallPlanError) Error() string { return e.Msg }

// IsValueError reports whether err is a ValueError or a CallPlanError (both are ValueError in Python).
func IsValueError(err error) bool {
	switch err.(type) {
	case *ValueError, *CallPlanError:
		return true
	}
	return false
}

func valueErr(msg string) error { return &ValueError{Msg: msg} }

// NormalizeModelSyntax normalizes transport syntax only: URL decoding and whitespace trimming. Provider-specific
// annotations ("[128k]"), case and namespaces are never touched (MODEL-018).
func NormalizeModelSyntax(requested string) string {
	return PyStrip(PyUnquote(requested))
}

// SameProviderModelID compares raw provider IDs without confusing the canonical "<provider>/" namespace prefix.
func SameProviderModelID(provider, left, right string) bool {
	prefix := provider + "/"
	l := PyStrip(left)
	r := PyStrip(right)
	l = strings.TrimPrefix(l, prefix)
	r = strings.TrimPrefix(r, prefix)
	return l == r
}

type aliasKey struct{ scopeType, scopeID, alias string }

// aliasTable is an immutable-after-publication alias map; writers clone it (copy-on-write).
type aliasTable map[aliasKey]AliasBinding

func (t aliasTable) clone() aliasTable {
	c := make(aliasTable, len(t)+1)
	for k, v := range t {
		c[k] = v
	}
	return c
}

// bind mutates t (callers pass a private clone). The key is (scope_type, scope_id, lower-cased normalized alias);
// the same key rebinds (last write wins) and the stored binding keeps the caller's alias spelling.
func (t aliasTable) bind(b AliasBinding) error {
	alias := PyLower(NormalizeModelSyntax(b.Alias))
	if alias == "" || b.CanonicalTarget == "" {
		return valueErr("alias and canonical target are required")
	}
	t[aliasKey{b.ScopeType, b.ScopeID, alias}] = b
	return nil
}

// lookupScopes is the caller chain in the given order (deduplicated) followed by ("global", "*").
func lookupScopes(chain []Scope) []Scope {
	seen := make(map[Scope]struct{}, len(chain)+1)
	out := make([]Scope, 0, len(chain)+1)
	for _, s := range append(append([]Scope(nil), chain...), Scope{"global", "*"}) {
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// resolve implements AliasResolver.resolve: first scope holding a binding wins (scopes without one are skipped);
// a concrete name is never rejected for being absent from a catalog and only receives the wrapper namespace.
func (t aliasTable) resolve(requested, provider string, chain []Scope, revision string) (ModelRef, error) {
	normalized := NormalizeModelSyntax(requested)
	if normalized == "" {
		return ModelRef{}, valueErr("model name is empty")
	}
	alias := PyLower(normalized)
	for _, sc := range lookupScopes(chain) {
		b, ok := t[aliasKey{sc.Type, sc.ID, alias}]
		if !ok {
			continue
		}
		canonical := b.CanonicalTarget
		slash := strings.IndexByte(canonical, '/')
		if slash < 0 {
			return ModelRef{}, valueErr("alias target is not canonical: " + canonical)
		}
		targetProvider, rest := canonical[:slash], canonical[slash+1:]
		if targetProvider != provider {
			return ModelRef{}, valueErr("alias target provider " + PyReprStr(targetProvider) +
				" does not match wrapper provider " + PyReprStr(provider))
		}
		rev := b.Revision
		if rev == "" {
			rev = revision
		}
		return ModelRef{
			RequestedName: normalized, CanonicalID: canonical, Provider: targetProvider, ProviderModelID: rest,
			IsAlias: true, ResolutionRevision: rev,
		}, nil
	}
	prefix := provider + "/"
	canonical := prefix + normalized
	pmid := normalized
	if strings.HasPrefix(normalized, prefix) {
		canonical = normalized
		pmid = normalized[len(prefix):]
	}
	return ModelRef{
		RequestedName: normalized, CanonicalID: canonical, Provider: provider, ProviderModelID: pmid,
		IsAlias: false, ResolutionRevision: revision,
	}, nil
}

// AliasResolver is the standalone scoped alias map (Python AliasResolver). There is intentionally no "last model
// wins" behaviour. Reads are lock-free over an atomic snapshot; Bind serialises writers.
type AliasResolver struct {
	mu  sync.Mutex
	tab atomic.Pointer[aliasTable]
}

// NewAliasResolver returns an empty resolver.
func NewAliasResolver() *AliasResolver {
	r := &AliasResolver{}
	t := aliasTable{}
	r.tab.Store(&t)
	return r
}

// Bind stores a binding (same key = last write wins).
func (r *AliasResolver) Bind(b AliasBinding) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := (*r.tab.Load()).clone()
	if err := next.bind(b); err != nil {
		return err
	}
	r.tab.Store(&next)
	return nil
}

// Resolve resolves requested for provider using scopeChain (most specific first; ("global","*") is appended).
func (r *AliasResolver) Resolve(requested, provider string, scopeChain []Scope, revision string) (ModelRef, error) {
	return (*r.tab.Load()).resolve(requested, provider, scopeChain, revision)
}
