// Parity: nvidia-python/src/main.py:1636-1777; nous/src/main.py:703-770,3109-3115 | MODEL-045, CONTRACT-010
package model

import (
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// DiscoveryPrefix is the NVIDIA discovery alias prefix ("claude-<org>-<name>" -> "<org>/<name>").
const DiscoveryPrefix = "claude-"

// Virtual alias names. They never point to a fixed model: they resolve only to the operator-bound
// DYNAMIC_ALIAS_TARGET and are otherwise passed through unchanged.
var nvidiaAliasNames = []string{
	"haiku", "sonnet", "opus",
	"claude-haiku", "claude-sonnet", "claude-opus",
	"claude-3-5-haiku", "claude-3-5-sonnet", "claude-3-opus",
	"claude-3-haiku", "claude-3-sonnet",
	"claude-3-5-haiku-latest", "claude-3-5-sonnet-latest",
	"claude-3-5-haiku-20241022", "claude-3-5-sonnet-20241022",
	"claude-haiku-4-5", "claude-sonnet-4-5", "claude-opus-4-5",
	"claude-haiku-4-5-latest", "claude-sonnet-4-5-latest", "claude-opus-4-5-latest",
	"claude-sonnet-4", "claude-opus-4", "claude-haiku-4",
	"claude-sonnet-4-6", "claude-opus-4-6", "claude-opus-4-1", "claude-opus-4-8",
	"claude-sonnet-4-20250514", "claude-opus-4-20250514", "claude-haiku-4-20250514",
}

var nousAliasNames = []string{
	"sonnet", "opus", "haiku",
	"claude-sonnet-4-20250514", "claude-opus-4-20250514", "claude-haiku-4-20250514",
	"claude-sonnet-4-6", "claude-opus-4-8", "claude-haiku-4-5",
	"claude-3-5-sonnet-20241022", "claude-3-5-haiku-20241022",
	"claude-sonnet-4", "claude-opus-4", "claude-haiku-4",
	"claude-sonnet", "claude-opus", "claude-haiku",
}

// AliasNames returns the virtual alias names of a provider (sorted). OpenRouter has no alias set (identity only).
func AliasNames(provider string) []string {
	var src []string
	switch provider {
	case "nvidia":
		src = nvidiaAliasNames
	case "nous":
		src = nousAliasNames
	}
	out := append([]string(nil), src...)
	sort.Strings(out)
	return out
}

type aliasState struct {
	target    string
	known     map[string]struct{}
	discovery map[string]string
}

// DynamicAliases is the operator-seeded alias state of one wrapper: a single dynamic target bound only from
// DYNAMIC_ALIAS_TARGET (explicit configuration) and never mutated by a concrete request. No hardcoded fallback
// model exists and "last request wins" does not exist.
type DynamicAliases struct {
	provider string
	names    map[string]struct{}
	mu       sync.Mutex
	st       atomic.Pointer[aliasState]
}

// NewDynamicAliases builds the alias state for provider ("nvidia", "nous"; any other provider has no aliases).
func NewDynamicAliases(provider string) *DynamicAliases {
	d := &DynamicAliases{provider: provider, names: map[string]struct{}{}}
	for _, n := range AliasNames(provider) {
		d.names[n] = struct{}{}
	}
	d.st.Store(&aliasState{known: map[string]struct{}{}, discovery: map[string]string{}})
	return d
}

// Names returns the provider's alias names (sorted).
func (d *DynamicAliases) Names() []string { return AliasNames(d.provider) }

func pyAliasKey(s string) string { return PyStrip(PyLower(s)) }

// IsAliasName reports whether id is a virtual alias name rather than a concrete provider id. NVIDIA additionally
// treats ANY bare "claude-*" lacking "/" as an alias name; Nous is an exact (lowercased, stripped) set match.
func (d *DynamicAliases) IsAliasName(id string) bool {
	if id == "" {
		return false
	}
	key := pyAliasKey(id)
	if _, ok := d.names[key]; ok {
		return true
	}
	if d.provider == "nvidia" && strings.HasPrefix(key, DiscoveryPrefix) && !strings.Contains(key, "/") {
		return true
	}
	return false
}

// Target is the operator-bound dynamic alias target ("" when unbound).
func (d *DynamicAliases) Target() string { return d.st.Load().target }

// Set binds the dynamic target. Empty ids and alias names are ignored; unless force (the explicit environment seed)
// an id outside the known catalog set is ignored. It reports whether the target is now id.
func (d *DynamicAliases) Set(id string, force bool) bool {
	if id == "" || d.IsAliasName(id) {
		return false
	}
	mid := PyStrip(id)
	if mid == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cur := d.st.Load()
	if !force {
		if _, ok := cur.known[mid]; !ok {
			return false
		}
	}
	next := *cur
	next.target = mid
	d.st.Store(&next)
	return true
}

// SetCatalogIDs records the known (non-alias) catalog ids used to validate non-forced targets and, for NVIDIA,
// builds the discovery reverse map "claude-<org>-<name>" -> "<org>/<name>".
func (d *DynamicAliases) SetCatalogIDs(ids []string) {
	known := map[string]struct{}{}
	discovery := map[string]string{}
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)
	for _, id := range sorted {
		if id == "" || d.IsAliasName(id) {
			continue
		}
		known[id] = struct{}{}
		if d.provider == "nvidia" {
			discovery[DiscoveryAlias(id)] = id
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	next := *d.st.Load()
	next.known, next.discovery = known, discovery
	d.st.Store(&next)
}

// DiscoveryAlias is the discovery form of a provider id: "claude-" + id with "/" replaced by "-".
func DiscoveryAlias(id string) string { return DiscoveryPrefix + strings.ReplaceAll(id, "/", "-") }

// Seed reads the operator seed through env (DYNAMIC_ALIAS_TARGET; NVIDIA also accepts ALIAS_DYNAMIC_TARGET) and, when
// it is not itself an alias name, binds it with force. It returns the seed and whether it was bound.
func (d *DynamicAliases) Seed(env func(string) string) (string, bool) {
	seed := PyStrip(env("DYNAMIC_ALIAS_TARGET"))
	if seed == "" && d.provider == "nvidia" {
		seed = PyStrip(env("ALIAS_DYNAMIC_TARGET"))
	}
	if seed == "" || d.IsAliasName(seed) {
		return seed, false
	}
	return seed, d.Set(seed, true)
}

// ApplySeed applies the seed and, when bound, also binds every alias name in the local registry under
// ("wrapper", provider) with revision "env" and source "explicit_config".
func (d *DynamicAliases) ApplySeed(env func(string) string, local *Local) error {
	seed, ok := d.Seed(env)
	if !ok || local == nil {
		return nil
	}
	return local.BindExplicitAliases(seed, d.Names(), "wrapper", d.provider, "env")
}

// ResolveModel is resolve_target_model (NVIDIA) / resolve_model (Nous): an alias name resolves to the bound target
// when one exists, otherwise it passes through UNCHANGED (no invented default); NVIDIA first maps a discovery alias
// back to its concrete id; a concrete id (including a deprecated one) passes through unchanged and never mutates
// alias state. OpenRouter has no aliases: identity.
func (d *DynamicAliases) ResolveModel(requested string) string {
	if requested == "" {
		return requested
	}
	switch d.provider {
	case "nvidia":
		if strings.HasPrefix(requested, DiscoveryPrefix) {
			if concrete, ok := d.st.Load().discovery[requested]; ok && concrete != "" {
				return concrete
			}
		}
		if d.IsAliasName(requested) {
			if t := d.Target(); t != "" {
				return t
			}
		}
		return requested
	case "nous":
		if d.IsAliasName(requested) {
			if t := d.Target(); t != "" {
				return t
			}
		}
		return requested
	}
	return requested
}
