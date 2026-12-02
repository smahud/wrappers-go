// Parity: common/model/registry.py:31-81,187-266 | MODEL-025, MODEL-029, MODEL-030, MODEL-031
package model

import (
	"sort"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

var knownModalities = map[string]bool{"text": true, "image": true, "audio": true, "video": true}

// modalityList reads a raw JSON array of modalities and keeps only the known ones (string-compared), de-duplicated
// and sorted. ok is false when the member is not an array.
func modalityList(o *jsonedit.Obj, key string) (set map[string]bool, isList bool) {
	elems, ok := o.Arr(key)
	if !ok {
		return nil, false
	}
	set = map[string]bool{}
	for _, e := range elems {
		if s, ok := decodeJSONString(e); ok && knownModalities[s] {
			set[s] = true
		}
	}
	return set, true
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// DeclaredCapabilities maps provider-declared modality facts onto a capability profile: OpenRouter/Nous
// architecture.input_modalities / output_modalities, NVIDIA input / output arrays, the NVIDIA streaming flag (bool
// only), "tools" in supported_parameters and "embeddings" in the NVIDIA capabilities list. Everything else stays
// unknown (nil / empty): nothing is inferred from a model name and text-only is never assumed.
func DeclaredCapabilities(entry *jsonedit.Obj) CapabilityProfile {
	var c CapabilityProfile
	if entry == nil {
		return c
	}
	var inSet, outSet map[string]bool
	var inOK, outOK bool
	if arch, ok := entry.Obj("architecture"); ok {
		inSet, inOK = modalityList(arch, "input_modalities")
		outSet, outOK = modalityList(arch, "output_modalities")
	}
	if !inOK {
		inSet, _ = modalityList(entry, "input")
	}
	if !outOK {
		outSet, _ = modalityList(entry, "output")
	}
	if len(inSet) > 0 {
		c.InputModalities = sortedKeys(inSet)
	}
	if len(outSet) > 0 {
		c.OutputModalities = sortedKeys(outSet)
	}
	if len(inSet) > 0 || len(outSet) > 0 {
		if inSet["image"] {
			c.Vision = BoolPtr(true)
		}
		if inSet["audio"] {
			c.AudioInput = BoolPtr(true)
		}
		if outSet["audio"] {
			c.AudioOutput = BoolPtr(true)
		}
		if outSet["image"] {
			c.ImageGeneration = BoolPtr(true)
		}
	}
	if v, ok := entry.Bool("streaming"); ok {
		c.Streaming = BoolPtr(v)
	}
	if elems, ok := entry.Arr("supported_parameters"); ok {
		for _, e := range elems {
			if strInRaw(e, "tools") {
				c.Tools = BoolPtr(true)
				break
			}
		}
	}
	if elems, ok := entry.Arr("capabilities"); ok {
		for _, e := range elems {
			if strInRaw(e, "embeddings") {
				c.Embeddings = BoolPtr(true)
				break
			}
		}
	}
	return c
}

func strInRaw(raw []byte, want string) bool {
	s, ok := decodeJSONString(raw)
	return ok && s == want
}

// fillTrue sets *dst to src only when the profile does not know the value yet; an explicit false or true is never
// overwritten and a declared false/unknown never fills.
func fillTrue(dst **bool, src *bool) {
	if src != nil && *src && *dst == nil {
		*dst = BoolPtr(true)
	}
}

// mergeDeclared fills only unknown capability fields from declared facts (MODEL-030).
func mergeDeclared(cur CapabilityProfile, declared CapabilityProfile) CapabilityProfile {
	if len(declared.InputModalities) > 0 && len(cur.InputModalities) == 0 {
		cur.InputModalities = declared.InputModalities
	}
	if len(declared.OutputModalities) > 0 && len(cur.OutputModalities) == 0 {
		cur.OutputModalities = declared.OutputModalities
	}
	fillTrue(&cur.Streaming, declared.Streaming)
	fillTrue(&cur.OpenAIChat, declared.OpenAIChat)
	fillTrue(&cur.OpenAIResponses, declared.OpenAIResponses)
	fillTrue(&cur.Embeddings, declared.Embeddings)
	fillTrue(&cur.Vision, declared.Vision)
	fillTrue(&cur.AudioInput, declared.AudioInput)
	fillTrue(&cur.AudioOutput, declared.AudioOutput)
	fillTrue(&cur.ImageGeneration, declared.ImageGeneration)
	fillTrue(&cur.Tools, declared.Tools)
	fillTrue(&cur.ParallelTools, declared.ParallelTools)
	fillTrue(&cur.StructuredOutput, declared.StructuredOutput)
	fillTrue(&cur.Reasoning, declared.Reasoning)
	fillTrue(&cur.Thinking, declared.Thinking)
	return cur
}

// observedLimits are the positive-int limits of a context_metadata dict (ints only, no bool, no strings).
func observedLimits(meta *jsonedit.Obj) []string {
	var keys []string
	for _, k := range limitKeys {
		if n, ok := meta.Int(k); ok && n > 0 {
			keys = append(keys, k)
		}
	}
	return keys
}

// RegisterCatalog registers catalog identities and returns the sorted unique canonical ids. Capabilities and
// limits come only from provider-declared facts.
//
// A new id gets a profile with lifecycle "active", profile and catalog revision = revision, declared capabilities,
// positive-int observed limits, the manifest default protocols, the default transparent policy and provenance
// {source: "provider_catalog", metadata: <entry>, catalog_limits: {<key>: <observed context_metadata>}}.
//
// An existing profile (persisted, manual or authoritative) keeps its protocols, request rules, policy and
// profile_revision. Only catalog_revision, provenance.catalog, catalog-owned limits and still-unknown capability
// fields change: a limit is set when it is currently null or already catalog-owned (listed in
// provenance.catalog_limits); an absent limit never erases one; an explicit true/false capability is never
// overwritten.
//
// The batch is published as one snapshot, then persisted. Entries that are neither a model id nor an object are
// skipped. Validation of the batch (ValidateCatalogEntries) is the caller's boundary, as in Python.
func (l *Local) RegisterCatalog(entries []CatalogEntry, revision string) ([]string, error) {
	nowSec := NowSec(l.now())
	l.mu.Lock()
	defer l.mu.Unlock()
	cur := l.snap.Load()
	next := cur.cloneForWrite()
	var ids []string
	var toPersist []ModelProfile
	var regErr error
	prefix := l.provider + "/"
	for _, e := range entries {
		var pmid string
		var metadata *jsonedit.Obj
		switch e.Kind {
		case EntryString:
			pmid = PyStrip(e.ID)
			metadata = jsonedit.NewObj()
		case EntryObject:
			pmid = PyStrip(entryModelID(e.Obj))
			metadata = e.Obj
		default:
			continue
		}
		if pmid == "" {
			continue
		}
		canonical := prefix + pmid
		raw := pmid
		if strings.HasPrefix(pmid, prefix) {
			canonical = pmid
			raw = pmid[len(prefix):]
		}
		observed := ContextMetadata(metadata, nowSec)
		obsKeys := observedLimits(observed)
		var profile ModelProfile
		if existing, ok := next.profiles[canonical]; ok {
			prov := objOrEmpty(existing.Provenance).Clone()
			catalog := jsonedit.NewObj()
			_ = catalog.Set("source", "provider_catalog")
			_ = catalog.Set("metadata", metadata)
			_ = prov.Set("catalog", catalog)
			limits := existing.Limits
			previous := jsonedit.NewObj()
			if p, ok := prov.Obj("catalog_limits"); ok {
				previous = p.Clone()
			}
			for _, key := range obsKeys {
				field := limits.limitField(key)
				if *field == nil || previous.Has(key) {
					v, _ := observed.Int(key)
					*field = I64(v)
					_ = previous.Set(key, observed.Clone())
				}
			}
			_ = prov.Set("catalog_limits", previous)
			profile = existing
			profile.CatalogRevision = revision
			profile.Provenance = prov
			profile.Capabilities = mergeDeclared(existing.Capabilities, DeclaredCapabilities(metadata))
			profile.Limits = limits
		} else {
			profile = NewModelProfile(canonical, l.provider, raw)
			profile.ProfileRevision = revision
			profile.CatalogRevision = revision
			profile.Capabilities = DeclaredCapabilities(metadata)
			for _, key := range obsKeys {
				v, _ := observed.Int(key)
				*profile.Limits.limitField(key) = I64(v)
			}
			profile.Protocols = l.protocols
			prov := jsonedit.NewObj()
			_ = prov.Set("source", "provider_catalog")
			_ = prov.Set("metadata", metadata)
			cl := jsonedit.NewObj()
			for _, key := range obsKeys {
				_ = cl.Set(key, observed.Clone())
			}
			_ = prov.Set("catalog_limits", cl)
			profile.Provenance = prov
		}
		if err := l.checkRegisterable(profile); err != nil {
			regErr = err
			break
		}
		next.profiles[canonical] = profile
		toPersist = append(toPersist, profile)
		ids = append(ids, canonical)
	}
	l.snap.Store(next)
	if regErr != nil {
		return nil, regErr
	}
	if l.persister != nil && len(toPersist) > 0 {
		if err := l.persister.SaveProfiles(l.provider, toPersist); err != nil {
			return uniqueSorted(ids), err
		}
	}
	return uniqueSorted(ids), nil
}

func uniqueSorted(ids []string) []string {
	if len(ids) == 0 {
		return []string{}
	}
	sort.Strings(ids)
	out := ids[:1]
	for _, id := range ids[1:] {
		if id != out[len(out)-1] {
			out = append(out, id)
		}
	}
	return out
}

// IngestCatalog is the registry-service boundary: ValidateCatalogEntries first (the whole batch is rejected on the
// first failure and nothing is registered), then RegisterCatalog.
func (l *Local) IngestCatalog(entries []CatalogEntry, revision string) ([]string, error) {
	if err := ValidateCatalogEntries(entries); err != nil {
		return nil, err
	}
	return l.RegisterCatalog(entries, revision)
}
