// Parity: nous/src/main.py:632-662,810-870,3425-3500; nvidia-python/src/main.py:3249-3274; openrouter/src/main.py:397-422,2235-2352; common/model/metadata.py:83-96 | MODEL-046, MODEL-053, MODEL-056, MODEL-049
package catalog

import (
	"sort"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// FreeOnlyValue is the FREE_ONLY truth of the three wrappers: the stripped, lowercased value is one of
// yes/true/1/on/y. (The catalog-config fallback of OpenRouter is the catalogapi's concern.)
func FreeOnlyValue(v string) bool {
	switch model.PyStrip(model.PyLower(v)) {
	case "yes", "true", "1", "on", "y":
		return true
	}
	return false
}

// IsFreeSuffix is OpenRouter's FREE_ONLY truth: the lowercased, stripped id ends in ":free" or "-free". Pricing is
// never used.
func IsFreeSuffix(id string) bool {
	if id == "" {
		return false
	}
	mid := model.PyStrip(model.PyLower(id))
	return strings.HasSuffix(mid, ":free") || strings.HasSuffix(mid, "-free")
}

// IsFreeModel is Nous' is_free_model: the id or its bare name (after the last "/") ends in ":free" or "-free", or
// is listed in the comma separated allowlist (FREE_MODEL_ALLOWLIST, case-insensitive).
func IsFreeModel(id, allowlist string) bool {
	if id == "" {
		return false
	}
	mid := model.PyStrip(model.PyLower(id))
	bare := mid
	if strings.Contains(mid, "/") {
		parts := strings.Split(mid, "/")
		bare = parts[len(parts)-1]
	}
	if strings.HasSuffix(mid, ":free") || strings.HasSuffix(mid, "-free") ||
		strings.HasSuffix(bare, ":free") || strings.HasSuffix(bare, "-free") {
		return true
	}
	allow := model.PyStrip(allowlist)
	if allow == "" {
		return false
	}
	for _, x := range strings.Split(allow, ",") {
		x = model.PyStrip(model.PyLower(x))
		if x != "" && (x == mid || x == bare) {
			return true
		}
	}
	return false
}

// EntryIsFree evaluates an OpenRouter catalog entry by its id (id, else model, else slug), never by price.
func EntryIsFree(o *jsonedit.Obj) bool {
	if o == nil {
		return false
	}
	for _, k := range []string{"id", "model", "slug"} {
		if raw, ok := o.Get(k); ok && model.PyTruthy(raw) {
			return IsFreeSuffix(model.PyStr(raw))
		}
	}
	return false
}

// FilterEntries keeps the entries for which keep is true (a new slice; the entries are shared).
func FilterEntries(entries []*jsonedit.Obj, keep func(*jsonedit.Obj) bool) []*jsonedit.Obj {
	out := make([]*jsonedit.Obj, 0, len(entries))
	for _, e := range entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// update is dict.update: every member of src overwrites (keeping an existing key's position) or is appended to dst.
func update(dst, src *jsonedit.Obj) {
	if src == nil {
		return
	}
	for _, m := range src.Members() {
		dst.SetRaw(m.Key, m.Raw)
	}
}

func strOr(o *jsonedit.Obj, k, def string) string {
	if o == nil {
		return def
	}
	if raw, ok := o.Get(k); ok && model.PyTruthy(raw) {
		return model.PyStr(raw)
	}
	return def
}

// SetAvailability adds the account-scoped availability fields to a discovery entry: catalog_listed true,
// availability_state (status "state", default "unknown"), availability_scope "account", reason_code (default "")
// and checked_at (null when absent). status is an effective-status object of StateStore (may be nil).
func SetAvailability(entry, status *jsonedit.Obj) {
	_ = entry.Set("catalog_listed", true)
	state := "unknown"
	if status != nil {
		if raw, ok := status.Get("state"); ok {
			entry.SetRaw("availability_state", raw)
		} else {
			_ = entry.Set("availability_state", state)
		}
	} else {
		_ = entry.Set("availability_state", state)
	}
	_ = entry.Set("availability_scope", "account")
	if status != nil {
		if raw, ok := status.Get("reason_code"); ok {
			entry.SetRaw("reason_code", raw)
		} else {
			_ = entry.Set("reason_code", "")
		}
		if raw, ok := status.Get("checked_at"); ok {
			entry.SetRaw("checked_at", raw)
		} else {
			_ = entry.Set("checked_at", nil)
		}
	} else {
		_ = entry.Set("reason_code", "")
		_ = entry.Set("checked_at", nil)
	}
}

// EntryContext is what an OpenAI-style discovery entry needs.
type EntryContext struct {
	Provider string
	BaseURL  string // the configured upstream base (OPENROUTER_BASE_URL / NOUS_BASE_URL)
	Route    Route
	// Observations are the unexpired account-scoped context observations of the model (may be empty).
	Observations []model.ContextObservation
	// Status is the model's effective availability status (may be nil).
	Status *jsonedit.Obj
	// Now is the epoch second used for staleness.
	Now float64
}

// DiscoveryEntry builds one /v1/models row of an OpenAI-style provider catalog (OpenRouter order): the native entry
// keeps EVERY upstream field, account-scoped observations fill unknown context facts only, the wrapper route
// metadata is attached (EnrichOpenAICatalogEntry), the consistent limit aliases are applied (DiscoveryLimits) and
// the account-scoped availability fields are added. The input is never mutated.
func DiscoveryEntry(raw *jsonedit.Obj, c EntryContext) *jsonedit.Obj {
	observed := raw
	if len(c.Observations) > 0 {
		observed = model.MergeObservedContext(raw, c.Observations, c.Now)
	}
	observed = EnrichOpenAICatalogEntry(observed, c.Provider, c.BaseURL, c.Route)
	update(observed, model.DiscoveryLimits(observed, c.Now))
	SetAvailability(observed, c.Status)
	return observed
}

// AppendNvidiaAliases appends the dynamic alias rows of NVIDIA GET /v1/models: when a dynamic target is bound, no
// access filter is active and (visibility is "all" or "catalog", or the target is among the visible rows), the rows
// haiku, sonnet and opus that are not already present are appended as {id, object "model", owned_by "alias",
// rooted_model, dynamic_alias true, availability_state "available", available true}.
func AppendNvidiaAliases(visible []*jsonedit.Obj, target, visibility string, accessFilterActive bool) []*jsonedit.Obj {
	if accessFilterActive || target == "" {
		return visible
	}
	if visibility != "all" && visibility != "catalog" {
		found := false
		for _, e := range visible {
			if id, _ := e.Str("id"); id == target {
				found = true
				break
			}
		}
		if !found {
			return visible
		}
	}
	seen := map[string]struct{}{}
	for _, e := range visible {
		if id, ok := e.Str("id"); ok {
			seen[id] = struct{}{}
		}
	}
	for _, alias := range []string{"haiku", "sonnet", "opus"} {
		if _, ok := seen[alias]; ok {
			continue
		}
		o := jsonedit.NewObj()
		_ = o.Set("id", alias)
		_ = o.Set("object", "model")
		_ = o.Set("owned_by", "alias")
		_ = o.Set("rooted_model", target)
		_ = o.Set("dynamic_alias", true)
		_ = o.Set("availability_state", "available")
		_ = o.Set("available", true)
		visible = append(visible, o)
	}
	return visible
}

// NousDiscovery builds Nous model metadata and lists (get_model_meta, GET /v1/models).
type NousDiscovery struct {
	// BaseURL is NOUS_BASE_URL (default https://inference-api.nousresearch.com).
	BaseURL string
	// Aliases is the dynamic alias state of the wrapper.
	Aliases *model.DynamicAliases
	// CompatibilityLayer is the COMPATIBILITY_LAYER label ("1", "2", "3").
	CompatibilityLayer string
	// Allowlist is FREE_MODEL_ALLOWLIST.
	Allowlist string
	// Observations returns the unexpired context observations of a model id (nil: none).
	Observations func(modelID string) []model.ContextObservation
	// Now is the epoch second used for staleness.
	Now func() float64
}

func (d *NousDiscovery) now() float64 {
	if d.Now != nil {
		return d.Now()
	}
	return 0
}

func (d *NousDiscovery) observations(id string) []model.ContextObservation {
	if d.Observations == nil {
		return nil
	}
	return d.Observations(id)
}

// ModelMeta is get_model_meta(mid, upstream). A native catalog row stays the base object (provider facts are never
// overwritten; compatibility/routing/account observations live under explicit wrapper fields) and gets
// wrapper_metadata{source, metadata_source "provider_catalog", provider_model_id, requested_model_id,
// native_fields_preserved true, compatibility_layer}. A synthetic alias or unknown model gets {id, object "model"}
// (plus dynamic_alias / rooted_model for an alias) and wrapper_metadata{metadata_source "wrapper_alias" or
// "last_resort_manifest", provider_model_id (concrete or null), requested_model_id, native_fields_preserved false,
// is_alias, rooted_model}. No numeric context default is ever invented: an unknown context has no context_window or
// max_context_window. Every row then passes through EnrichOpenAICatalogEntry. snapshot is the cached catalog used
// to find the native row of a concrete id when upstream is nil.
func (d *NousDiscovery) ModelMeta(mid string, upstream *jsonedit.Obj, snapshot []*jsonedit.Obj) *jsonedit.Obj {
	rooted := mid
	if mid != "" {
		rooted = d.Aliases.ResolveModel(mid)
	}
	isAlias := d.Aliases.IsAliasName(mid)
	var native *jsonedit.Obj
	if upstream != nil {
		upID := strOr(upstream, "id", "")
		if !isAlias || upID != mid {
			native = upstream.Clone()
		}
	}
	if native == nil && !isAlias {
		for _, m := range snapshot {
			if id, ok := m.Str("id"); ok && id == rooted {
				native = m.Clone()
				break
			}
		}
	}
	var base *jsonedit.Obj
	wm := jsonedit.NewObj()
	if native != nil {
		base = native
		if !base.Has("id") {
			_ = base.Set("id", mid)
		}
		if isAlias {
			_ = base.Set("id", mid)
		}
		providerID := strOr(native, "id", "")
		if providerID == "" {
			providerID = rooted
		}
		if providerID == "" {
			providerID = mid
		}
		if obs := d.observations(rooted); len(obs) > 0 {
			base = model.MergeObservedContext(base, obs, d.now())
		}
		update(base, model.DiscoveryLimits(base, d.now()))
		_ = wm.Set("source", "wrapper-nous")
		_ = wm.Set("metadata_source", "provider_catalog")
		_ = wm.Set("provider_model_id", providerID)
		_ = wm.Set("requested_model_id", mid)
		_ = wm.Set("native_fields_preserved", true)
		layer := d.CompatibilityLayer
		if layer == "" {
			layer = "1"
		}
		_ = wm.Set("compatibility_layer", layer)
	} else {
		concrete := rooted
		if d.Aliases.IsAliasName(rooted) {
			concrete = d.Aliases.Target()
		}
		base = jsonedit.NewObj()
		_ = base.Set("id", mid)
		_ = base.Set("object", "model")
		_ = wm.Set("source", "wrapper-nous")
		if isAlias {
			_ = wm.Set("metadata_source", "wrapper_alias")
		} else {
			_ = wm.Set("metadata_source", "last_resort_manifest")
		}
		if concrete != "" {
			_ = wm.Set("provider_model_id", concrete)
		} else {
			_ = wm.Set("provider_model_id", nil)
		}
		_ = wm.Set("requested_model_id", mid)
		_ = wm.Set("native_fields_preserved", false)
		_ = wm.Set("is_alias", isAlias)
		if concrete != "" {
			_ = wm.Set("rooted_model", concrete)
		}
		if isAlias {
			_ = base.Set("dynamic_alias", true)
			if concrete != "" {
				_ = base.Set("rooted_model", concrete)
			}
		}
	}
	_ = base.Set("wrapper_metadata", wm)
	return EnrichOpenAICatalogEntry(base, "nous", d.BaseURL, DefaultRoute())
}

// ModelAllowed is model_allowed: without FREE_ONLY everything is allowed; with it only a free id, or an alias that
// resolves to a free id.
func (d *NousDiscovery) ModelAllowed(freeOnly bool, id string) bool {
	if !freeOnly {
		return true
	}
	if id == "" {
		return false
	}
	return IsFreeModel(id, d.Allowlist) || IsFreeModel(d.Aliases.ResolveModel(id), d.Allowlist)
}

// NousListInput is the data of one GET /v1/models response.
type NousListInput struct {
	// Upstream is the cached upstream catalog (MODEL_CATALOG.get).
	Upstream []*jsonedit.Obj
	// Curated is the curated discovery manifest: listed ONLY when the upstream catalog is empty, as discovery, never
	// as an inference fallback.
	Curated []*jsonedit.Obj
	// FreeOnly is FREE_ONLY.
	FreeOnly bool
	// Status is the effective availability map of the state store.
	Status map[string]*jsonedit.Obj
	// CatalogCached is whether the store holds fresh catalog rows.
	CatalogCached bool
	// CatalogState is the catalog status object.
	CatalogState *jsonedit.Obj
}

// KnownIDs is the new set of known model ids of a list response (upstream ids plus curated ids): built first and
// swapped in atomically by the caller, so concurrent requests never see a transient empty set.
func KnownIDs(upstream, curated []*jsonedit.Obj) map[string]struct{} {
	known := map[string]struct{}{}
	for _, list := range [][]*jsonedit.Obj{upstream, curated} {
		for _, m := range list {
			if raw, ok := m.Get("id"); ok && model.PyTruthy(raw) {
				known[model.PyStr(raw)] = struct{}{}
			}
		}
	}
	return known
}

func aliasRow(id, target string) *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("id", id)
	_ = o.Set("object", "model")
	_ = o.Set("created", 0)
	_ = o.Set("owned_by", "alias")
	_ = o.Set("dynamic_alias", true)
	if target != "" {
		_ = o.Set("rooted_model", target)
	}
	return o
}

func listHasID(list []*jsonedit.Obj, id string) bool {
	for _, m := range list {
		if v, ok := m.Str("id"); ok && v == id {
			return true
		}
	}
	return false
}

// List is the body of Nous GET /v1/models: upstream rows, the curated manifest when upstream is empty, the alias
// rows of the operator-bound dynamic target (under FREE_ONLY only when the alias or the target is free), FREE_ONLY
// filtering, de-duplication by id, per-row ModelMeta (native upstream fields preserved) and the account-scoped
// availability fields.
func (d *NousDiscovery) List(in NousListInput) *jsonedit.Obj {
	list := append([]*jsonedit.Obj(nil), in.Upstream...)
	if len(in.Upstream) == 0 {
		for _, m := range in.Curated {
			if id, _ := m.Str("id"); d.ModelAllowed(in.FreeOnly, id) {
				list = append(list, m)
			}
		}
	}
	tgt := d.Aliases.Target()
	for _, alias := range d.Aliases.Names() {
		if in.FreeOnly {
			if tgt == "" || !(IsFreeModel(alias, d.Allowlist) || IsFreeModel(tgt, d.Allowlist)) {
				continue
			}
		}
		if !listHasID(list, alias) {
			list = append(list, aliasRow(alias, tgt))
		}
	}
	if tgt != "" {
		for _, alias := range []string{"sonnet", "opus", "haiku"} {
			if !listHasID(list, alias) {
				list = append(list, aliasRow(alias, tgt))
			}
		}
	}
	if in.FreeOnly {
		list = FilterEntries(list, func(m *jsonedit.Obj) bool {
			id, _ := m.Str("id")
			return d.ModelAllowed(true, id)
		})
	}
	seen := map[string]struct{}{}
	var deduped []*jsonedit.Obj
	for _, m := range list {
		raw, ok := m.Get("id")
		if !ok || !model.PyTruthy(raw) {
			continue
		}
		id := model.PyStr(raw)
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		deduped = append(deduped, m)
	}
	upstreamByID := map[string]*jsonedit.Obj{}
	for _, m := range in.Upstream {
		if raw, ok := m.Get("id"); ok && model.PyTruthy(raw) {
			upstreamByID[model.PyStr(raw)] = m
		}
	}
	enriched := make([]interface{}, 0, len(deduped))
	for _, m := range deduped {
		id := strOr(m, "id", "")
		up, ok := upstreamByID[d.Aliases.ResolveModel(id)]
		if !ok {
			up = m
		}
		meta := d.ModelMeta(id, up, in.Upstream)
		if rawID, ok := m.Get("id"); ok {
			meta.SetRaw("id", rawID)
		}
		SetAvailability(meta, in.Status[id])
		enriched = append(enriched, meta)
	}
	out := jsonedit.NewObj()
	_ = out.Set("object", "list")
	_ = out.Set("data", enriched)
	_ = out.Set("models", enriched)
	_ = out.Set("free_only", in.FreeOnly)
	_ = out.Set("free_policy", "free_suffix_or_allowlist")
	if tgt != "" {
		_ = out.Set("dynamic_alias_target", tgt)
	} else {
		_ = out.Set("dynamic_alias_target", nil)
	}
	_ = out.Set("catalog_cached", in.CatalogCached)
	if in.CatalogState != nil {
		_ = out.Set("catalog_state", in.CatalogState)
	} else {
		_ = out.Set("catalog_state", nil)
	}
	return out
}

// SortedIDs returns the ids of the entries in ascending order (a deterministic helper for list assertions).
func SortedIDs(entries []*jsonedit.Obj) []string {
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if id, ok := e.Str("id"); ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}
