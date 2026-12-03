// Parity: common/model/registry.py:84-299; common/model/profile_store.py:12-115 | MODEL-018, MODEL-019, MODEL-023, MODEL-025, MODEL-026, MODEL-040, CONTRACT-010
package model

import (
	"io/fs"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Persister is the only interface of the model plane: durable storage of profiles and alias bindings (the
// wrapper's own MODEL_STATE_DB, implemented by modelstore). Loads happen once, in NewLocal; saves happen after the
// in-memory snapshot is published. A failing Persister never affects Resolve/CallPlan.
type Persister interface {
	LoadProfiles(provider string) ([]ModelProfile, error)
	LoadAliases(provider string) ([]AliasBinding, error)
	SaveProfiles(provider string, profiles []ModelProfile) error
	SaveAlias(provider string, binding AliasBinding) error
	RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string) error
	GetModelStatus(modelID, accountScope, endpoint string) (*jsonedit.Obj, bool, error)
	GetRecentNegativeScopes(model string, ttlSec float64) map[string]float64
	GetEffectiveStatus(modelID, accountScope string) (*jsonedit.Obj, bool, error)
	EffectiveStatusMap(accountScope, endpoint string) (map[string]*jsonedit.Obj, error)
	ContextObservationsMap() (map[string][]ContextObservation, error)
}

// Options configures a Local registry. The zero value uses the embedded manifests, no persistence and the wall
// clock.
type Options struct {
	// Manifests overrides the manifest tree ("manifests/providers/<provider>.json"); nil means the embedded one.
	Manifests fs.FS
	// Persister is optional; nil keeps everything in memory.
	Persister Persister
	// Now is the clock for context_metadata staleness; nil means time.Now.
	Now func() time.Time
	// Logf receives the "provider manifest missing/empty" error (optional).
	Logf func(format string, args ...interface{})
}

// Snapshot is an immutable view of the registry. A reader that holds one keeps seeing exactly this state while
// catalog refreshes publish newer snapshots.
type Snapshot struct {
	provider  string
	profiles  map[string]ModelProfile
	aliases   aliasTable
	protocols []ProtocolProfile
}

// Local is the in-process model knowledge registry of one wrapper (LocalModelRegistry). It is exact-model only: it
// describes an unknown explicit model and produces a call plan without rejecting or replacing it. State is
// copy-on-write behind an atomic pointer; every write runs under one mutex.
type Local struct {
	provider  string
	manifest  Manifest
	protocols []ProtocolProfile
	persister Persister
	now       func() time.Time

	mu   sync.Mutex
	snap atomic.Pointer[Snapshot]
}

// NewLocal builds the registry for provider (validated), loading the provider manifest and, when a Persister is
// given, the stored profiles and alias bindings.
func NewLocal(provider string, opts Options) (*Local, error) {
	name, err := ValidateProviderName(provider)
	if err != nil {
		return nil, err
	}
	fsys := opts.Manifests
	if fsys == nil {
		fsys = EmbeddedManifests()
	}
	l := &Local{provider: name, persister: opts.Persister, now: opts.Now}
	if l.now == nil {
		l.now = time.Now
	}
	l.manifest = LoadManifest(fsys, name)
	if l.manifest.Fallback && opts.Logf != nil {
		opts.Logf("provider manifest missing/empty for %q (manifests/providers/%s.json); falling back to openai_chat passthrough adapters", name, name)
	}
	l.protocols = l.manifest.DefaultProtocols()
	s := &Snapshot{provider: name, profiles: map[string]ModelProfile{}, aliases: aliasTable{}, protocols: l.protocols}
	if l.persister != nil {
		profiles, err := l.persister.LoadProfiles(name)
		if err != nil {
			return nil, err
		}
		for _, p := range profiles {
			s.profiles[p.CanonicalID] = p
		}
		bindings, err := l.persister.LoadAliases(name)
		if err != nil {
			return nil, err
		}
		for _, b := range bindings {
			if err := s.aliases.bind(b); err != nil {
				return nil, err
			}
		}
	}
	l.snap.Store(s)
	return l, nil
}

// Provider is the validated provider name.
func (l *Local) Provider() string { return l.provider }

// Manifest is the provider manifest in use (after fallback).
func (l *Local) Manifest() Manifest { return l.manifest }

// DefaultProtocols returns the protocol profiles new catalog profiles and unknown models receive.
func (l *Local) DefaultProtocols() []ProtocolProfile {
	return append([]ProtocolProfile(nil), l.protocols...)
}

// Snapshot returns the current immutable view.
func (l *Local) Snapshot() *Snapshot { return l.snap.Load() }

// Profile returns the stored profile for a canonical id.
func (l *Local) Profile(canonicalID string) (ModelProfile, bool) {
	return l.snap.Load().Profile(canonicalID)
}

// Profiles returns every stored profile sorted by canonical id.
func (l *Local) Profiles() []ModelProfile { return l.snap.Load().Profiles() }

// Aliases returns every alias binding sorted by (scope_type, scope_id, alias key).
func (l *Local) Aliases() []AliasBinding { return l.snap.Load().Aliases() }

// Resolve resolves a requested model name (see Snapshot.Resolve).
func (l *Local) Resolve(requested string, scopeChain []Scope) (ModelRef, error) {
	return l.snap.Load().Resolve(requested, scopeChain)
}

// CallPlan resolves requested and builds the call plan for clientSurface (see Snapshot.CallPlan).
func (l *Local) CallPlan(requested, clientSurface string, scopeChain []Scope) (CallPlan, error) {
	return l.snap.Load().CallPlan(requested, clientSurface, scopeChain)
}

// Profile returns the stored profile for a canonical id.
func (s *Snapshot) Profile(canonicalID string) (ModelProfile, bool) {
	p, ok := s.profiles[canonicalID]
	return p, ok
}

// Profiles returns every profile sorted by canonical id.
func (s *Snapshot) Profiles() []ModelProfile {
	out := make([]ModelProfile, 0, len(s.profiles))
	for _, p := range s.profiles {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CanonicalID < out[j].CanonicalID })
	return out
}

// Aliases returns the alias bindings sorted by scope and lower-cased alias key.
func (s *Snapshot) Aliases() []AliasBinding {
	keys := make([]aliasKey, 0, len(s.aliases))
	for k := range s.aliases {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.scopeType != b.scopeType {
			return a.scopeType < b.scopeType
		}
		if a.scopeID != b.scopeID {
			return a.scopeID < b.scopeID
		}
		return a.alias < b.alias
	})
	out := make([]AliasBinding, len(keys))
	for i, k := range keys {
		out[i] = s.aliases[k]
	}
	return out
}

// Resolve resolves a requested name for the snapshot's provider. The caller's scope chain keeps its order; the
// ("wrapper", provider) scope is appended when absent and ("global", "*") is searched last, so a binding made under
// the wrapper scope is always reachable. The first scope that holds a binding wins; a concrete name is never
// rejected for being absent from the catalog, and the revision of a concrete or unrevised result is "local".
func (s *Snapshot) Resolve(requested string, scopeChain []Scope) (ModelRef, error) {
	chain := append([]Scope(nil), scopeChain...)
	wrapper := Scope{"wrapper", s.provider}
	found := false
	for _, sc := range chain {
		if sc == wrapper {
			found = true
			break
		}
	}
	if !found {
		chain = append(chain, wrapper)
	}
	return s.aliases.resolve(requested, s.provider, chain, "local")
}

// CallPlan resolves requested and builds the call plan. A model without a stored profile gets a transient profile
// (manifest default protocols, revision "unknown", transparent default policy, empty request rules) that is NOT
// stored, so any model name produces a plan as long as the surface is supported.
func (s *Snapshot) CallPlan(requested, clientSurface string, scopeChain []Scope) (CallPlan, error) {
	ref, err := s.Resolve(requested, scopeChain)
	if err != nil {
		return CallPlan{}, err
	}
	profile, ok := s.profiles[ref.CanonicalID]
	if !ok {
		profile = NewModelProfile(ref.CanonicalID, s.provider, ref.ProviderModelID)
		profile.Protocols = s.protocols
		profile.ProfileRevision = "unknown"
	}
	return BuildCallPlan(profile, ref, clientSurface)
}

func (s *Snapshot) cloneForWrite() *Snapshot {
	c := &Snapshot{provider: s.provider, protocols: s.protocols, aliases: s.aliases}
	c.profiles = make(map[string]ModelProfile, len(s.profiles)+1)
	for k, v := range s.profiles {
		c.profiles[k] = v
	}
	return c
}

// checkRegisterable is register_profile's validation.
func (l *Local) checkRegisterable(p ModelProfile) error {
	if p.Provider != l.provider {
		return valueErr("profile provider " + PyReprStr(p.Provider) + " != registry " + PyReprStr(l.provider))
	}
	policy := objOrEmpty(p.Policy)
	ms, _ := policy.Get("model_substitution")
	ps, _ := policy.Get("provider_substitution")
	if PyTruthy(ms) || PyTruthy(ps) {
		return valueErr("transparent registry cannot register substitution-enabled profile")
	}
	return nil
}

// RegisterProfile stores a profile (authoritative or manual). Substitution-enabled policies and foreign providers
// are rejected. With persist the profile is also saved; the in-memory snapshot is published first, like Python.
func (l *Local) RegisterProfile(p ModelProfile, persist bool) error {
	if err := l.checkRegisterable(p); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.snap.Load().cloneForWrite()
	next.profiles[p.CanonicalID] = p
	l.snap.Store(next)
	if persist && l.persister != nil {
		return l.persister.SaveProfiles(l.provider, []ModelProfile{p})
	}
	return nil
}

// BindAlias binds one alias; the target must belong to this registry's provider. The binding is published, then
// persisted.
func (l *Local) BindAlias(b AliasBinding) error {
	return l.bindMany([]AliasBinding{b})
}

// BindMany binds multiple aliases atomically; all succeed or none are persisted.
func (l *Local) BindMany(bs []AliasBinding) error {
	return l.bindMany(bs)
}

// BindExplicitAliases binds every alias in aliases to target (canonicalised with the provider prefix) under
// (scopeType, scopeID) with source "explicit_config". An empty scopeID means the provider; an empty scopeType
// means "wrapper"; an empty revision means "env".
func (l *Local) BindExplicitAliases(target string, aliases []string, scopeType, scopeID, revision string) error {
	t := PyStrip(target)
	canonical := l.provider + "/" + t
	if len(t) >= len(l.provider)+1 && t[:len(l.provider)+1] == l.provider+"/" {
		canonical = t
	}
	if scopeType == "" {
		scopeType = "wrapper"
	}
	if scopeID == "" {
		scopeID = l.provider
	}
	if revision == "" {
		revision = "env"
	}
	bs := make([]AliasBinding, len(aliases))
	for i, a := range aliases {
		bs[i] = AliasBinding{ScopeType: scopeType, ScopeID: scopeID, Alias: a, CanonicalTarget: canonical,
			Revision: revision, Source: "explicit_config"}
	}
	return l.bindMany(bs)
}

func (l *Local) bindMany(bs []AliasBinding) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur := l.snap.Load()
	tab := cur.aliases.clone()
	var applied []AliasBinding
	var firstErr error
	for _, b := range bs {
		if len(b.CanonicalTarget) < len(l.provider)+1 || b.CanonicalTarget[:len(l.provider)+1] != l.provider+"/" {
			firstErr = valueErr("alias target must belong to the registry provider")
			break
		}
		if b.Source == "" {
			b.Source = DefaultAliasSource
		}
		if err := tab.bind(b); err != nil {
			firstErr = err
			break
		}
		applied = append(applied, b)
	}
	if len(applied) > 0 {
		next := &Snapshot{provider: cur.provider, profiles: cur.profiles, aliases: tab, protocols: cur.protocols}
		l.snap.Store(next)
		if l.persister != nil {
			for _, b := range applied {
				if err := l.persister.SaveAlias(l.provider, b); err != nil && firstErr == nil {
					firstErr = err
					break
				}
			}
		}
	}
	return firstErr
}
