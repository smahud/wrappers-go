// Parity: common/model/metadata.py:15-115; common/model_catalog.py:79-81 | MODEL-051, MODEL-052, MODEL-054, RESPONSES-035, RESPONSES-036, RESPONSES-037, RESPONSES-038
package model

import (
	"encoding/json"
	"math"
	"strconv"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// DefaultCatalogTTLSec is the context_metadata lifetime annotate_catalog uses by default (6 hours).
const DefaultCatalogTTLSec = 21600

// ScopeProviderCatalog is the default context_metadata scope.
const ScopeProviderCatalog = "provider_catalog"

// NowSec converts a time to Python time.time() seconds.
func NowSec(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// limitKeys are the three normalized limit fields in extraction order.
var limitKeys = []string{"context_window", "max_input_tokens", "max_output_tokens"}

// limitAliases are the provider-declared field names per limit; the first alias hit wins.
var limitAliases = map[string][]string{
	"context_window":    {"context_length", "context_window", "max_context_length", "max_context_window", "max_model_len", "context"},
	"max_input_tokens":  {"max_input_tokens", "max_prompt_tokens"},
	"max_output_tokens": {"max_output_tokens", "max_completion_tokens", "max-output", "max_output", "maxOutput"},
}

// PositiveInt is metadata.positive_int: an integer literal > 0 or an ASCII-digit string (stripped) > 0. Booleans,
// floats, "1M", zero, negatives and non-ASCII digits yield false. Values beyond int64 are treated as unknown.
func PositiveInt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	switch {
	case raw[0] == '"':
		s, ok := decodeJSONString(raw)
		if !ok {
			return 0, false
		}
		s = PyStrip(s)
		if s == "" || !isASCII(s) {
			return 0, false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 {
			return 0, false
		}
		return n, true
	case raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9'):
		if !isIntLiteral(raw) {
			return 0, false
		}
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || n <= 0 {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func positiveMember(o *jsonedit.Obj, key string) (int64, bool) {
	if o == nil {
		return 0, false
	}
	raw, ok := o.Get(key)
	if !ok {
		return 0, false
	}
	return PositiveInt(raw)
}

// ExtractedLimits is the result of ExtractLimits: only explicit numeric fields. A zero value means "not found".
type ExtractedLimits struct {
	ContextWindow   int64
	MaxInputTokens  int64
	MaxOutputTokens int64
	// Fields maps a found limit to its source field path ("context_length", "top_provider.context_length").
	Fields map[string]string
}

// Get returns the limit for a normalized key.
func (e ExtractedLimits) Get(key string) int64 {
	switch key {
	case "context_window":
		return e.ContextWindow
	case "max_input_tokens":
		return e.MaxInputTokens
	case "max_output_tokens":
		return e.MaxOutputTokens
	}
	return 0
}

func (e *ExtractedLimits) set(key string, v int64) {
	switch key {
	case "context_window":
		e.ContextWindow = v
	case "max_input_tokens":
		e.MaxInputTokens = v
	case "max_output_tokens":
		e.MaxOutputTokens = v
	}
}

// ExtractLimits extracts only explicit numeric limits: containers are searched in the order entry, entry.limits,
// entry.top_provider (top level wins), the first alias hit wins, a bare max_tokens and model names never provide a
// limit.
func ExtractLimits(entry *jsonedit.Obj) ExtractedLimits {
	res := ExtractedLimits{Fields: map[string]string{}}
	if entry == nil {
		return res
	}
	type container struct {
		prefix string
		obj    *jsonedit.Obj
	}
	containers := []container{{"", entry}}
	for _, name := range []string{"limits", "top_provider"} {
		if o, ok := entry.Obj(name); ok {
			containers = append(containers, container{name + ".", o})
		}
	}
	for _, key := range limitKeys {
	found:
		for _, c := range containers {
			for _, alias := range limitAliases[key] {
				if v, ok := positiveMember(c.obj, alias); ok {
					res.set(key, v)
					res.Fields[key] = c.prefix + alias
					break found
				}
			}
		}
	}
	return res
}

// metadataObj builds the context_metadata dict in Python insertion order.
func metadataObj(lim ExtractedLimits, source, scope string, checkedAt, expiresAt *float64) *jsonedit.Obj {
	o := jsonedit.NewObj()
	fields := jsonedit.NewObj()
	for _, k := range limitKeys {
		if v := lim.Get(k); v > 0 {
			_ = o.Set(k, v)
		}
	}
	for _, k := range limitKeys {
		if f, ok := lim.Fields[k]; ok {
			_ = fields.Set(k, f)
		}
	}
	_ = o.Set("fields", fields)
	_ = o.Set("source", source)
	_ = o.Set("scope", scope)
	setFloatPtr(o, "checked_at", checkedAt)
	setFloatPtr(o, "expires_at", expiresAt)
	status := "unknown"
	if lim.ContextWindow > 0 {
		status = "known"
	}
	_ = o.Set("status", status)
	return o
}

func setFloatPtr(o *jsonedit.Obj, k string, v *float64) {
	if v == nil {
		o.SetRaw(k, []byte("null"))
		return
	}
	_ = o.Set(k, *v)
}

// AnnotateCatalog returns a deep copy of entry with context_metadata added: the extracted numeric limits, the
// source field map, source, scope, checked_at, expires_at = checked_at + max(1, ttlSec) and a status that is
// "known" only when a context window exists (an output limit alone leaves it "unknown").
func AnnotateCatalog(entry *jsonedit.Obj, source string, checkedAt, ttlSec float64, scope string) *jsonedit.Obj {
	result := objOrEmpty(entry).Clone()
	lim := ExtractLimits(entry)
	expires := checkedAt + math.Max(1, ttlSec)
	result.SetRaw("context_metadata", metadataObj(lim, source, scope, &checkedAt, &expires).Bytes())
	return result
}

// pyNumber reads a JSON number the way isinstance(v, (int, float)) does; Python booleans count as numbers.
func pyNumber(raw json.RawMessage) (float64, bool) {
	switch string(raw) {
	case "true":
		return 1, true
	case "false":
		return 0, true
	}
	return jsonNumber(raw)
}

// IsStale is stale = (expires_at is not a number) or expires_at <= now.
func isStale(m *jsonedit.Obj, now float64) bool {
	raw, ok := m.Get("expires_at")
	if !ok {
		return true
	}
	f, isNum := pyNumber(raw)
	if !isNum {
		return true
	}
	return f <= now
}

// ContextMetadata returns a deep copy of entry's context_metadata, or, for a legacy entry without one, a metadata
// built from ExtractLimits with source "legacy_provider_catalog" and null checked_at/expires_at. It always sets
// stale. Legacy data is therefore always stale: no fetch time is ever fabricated.
func ContextMetadata(entry *jsonedit.Obj, now float64) *jsonedit.Obj {
	var meta *jsonedit.Obj
	if entry != nil {
		if o, ok := entry.Obj("context_metadata"); ok && o.Len() > 0 {
			meta = o.Clone()
		}
	}
	if meta == nil {
		meta = metadataObj(ExtractLimits(entry), "legacy_provider_catalog", ScopeProviderCatalog, nil, nil)
	}
	_ = meta.Set("stale", isStale(meta, now))
	return meta
}

// DiscoveryLimits is the consistent discovery view: {context_metadata} plus, only when a positive context window
// is known, the identical aliases context_window / context_length / max_context_window, and max_input_tokens /
// max_output_tokens only when known. Unknown capacity omits the numeric fields.
func DiscoveryLimits(entry *jsonedit.Obj, now float64) *jsonedit.Obj {
	meta := ContextMetadata(entry, now)
	res := jsonedit.NewObj()
	_ = res.Set("context_metadata", meta)
	if w, ok := positiveMember(meta, "context_window"); ok {
		_ = res.Set("context_window", w)
		_ = res.Set("context_length", w)
		_ = res.Set("max_context_window", w)
	}
	for _, k := range []string{"max_input_tokens", "max_output_tokens"} {
		if v, ok := positiveMember(meta, k); ok {
			_ = res.Set(k, v)
		}
	}
	return res
}

var provenanceNames = []string{"source", "scope", "checked_at", "expires_at", "stale"}

// MergeContextMetadata merges live endpoint metadata (primary) with published metadata (fallback): the endpoint
// wins per field, the published catalog only fills missing fields, field_provenance records the origin of each
// field and status is recomputed ("known" iff a positive context_window).
func MergeContextMetadata(primary, fallback *jsonedit.Obj, now float64) *jsonedit.Obj {
	first, second := ContextMetadata(primary, now), ContextMetadata(fallback, now)
	_, firstWindow := positiveMember(first, "context_window")
	_, secondWindow := positiveMember(second, "context_window")
	selected := second
	if firstWindow || !secondWindow {
		selected = first
	}
	result := selected.Clone()
	prov := jsonedit.NewObj()
	result.SetRaw("field_provenance", prov.Bytes())
	for _, key := range limitKeys {
		src := second
		if _, ok := positiveMember(first, key); ok {
			src = first
		}
		v, ok := positiveMember(src, key)
		if !ok {
			continue
		}
		_ = result.Set(key, v)
		one := jsonedit.NewObj()
		for _, name := range provenanceNames {
			if raw, has := src.Get(name); has {
				one.SetRaw(name, raw)
			} else {
				one.SetRaw(name, []byte("null"))
			}
		}
		prov.SetRaw(key, one.Bytes())
	}
	result.SetRaw("field_provenance", prov.Bytes())
	status := "unknown"
	if _, ok := positiveMember(result, "context_window"); ok {
		status = "known"
	}
	_ = result.Set("status", status)
	return result
}

// EnrichmentApplies reports whether published NVIDIA context enrichment may be applied to a model: only for the
// hosted endpoint https://integrate.api.nvidia.com and only on an exact model-id match (custom NIM endpoints get no
// hosted-publication context).
func EnrichmentApplies(baseURL, modelID, publishedID string) bool {
	return baseURL == "https://integrate.api.nvidia.com" && modelID != "" && modelID == publishedID
}
