// Parity: common/model/validation.py:1-76 | MODEL-028, MODEL-037, MODEL-018
package model

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Boundary limits (validation.py).
const (
	MaxCatalogEntries = 10000
	MaxModelIDChars   = 512
	MaxMetadataBytes  = 65536
	MaxReasonChars    = 4000
)

func pyIsAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

// ValidateProviderName normalizes (strip + lower) and validates a provider name.
func ValidateProviderName(value string) (string, error) {
	provider := PyLower(PyStrip(value))
	if provider == "" {
		return "", valueErr("provider is required")
	}
	stripped := strings.NewReplacer("-", "", "_", "").Replace(provider)
	ok := stripped != ""
	for _, r := range stripped {
		if !pyIsAlnum(r) {
			ok = false
			break
		}
	}
	if runeLen(provider) > 64 || !ok {
		return "", valueErr("provider name contains invalid characters")
	}
	return provider, nil
}

// ValidateModelID validates one model id (<= 512 chars, no control characters, no "." / ".." path segments) and
// returns it stripped.
func ValidateModelID(value string) (string, error) {
	id := PyStrip(value)
	if id == "" {
		return "", valueErr("model id is required")
	}
	if runeLen(id) > MaxModelIDChars {
		return "", valueErr("model id is too long")
	}
	for _, r := range id {
		if r < 32 || r == 127 {
			return "", valueErr("model id contains control characters")
		}
	}
	for _, seg := range strings.Split(id, "/") {
		if seg == "." || seg == ".." {
			return "", valueErr("model id contains invalid path segment")
		}
	}
	return id, nil
}

// EntryKind classifies one element of a catalog list.
type EntryKind int

const (
	// EntryString is a bare model id.
	EntryString EntryKind = iota
	// EntryObject is a model object (dict) with provider metadata.
	EntryObject
	// EntryOther is any other JSON value: validation rejects it, registration skips it.
	EntryOther
)

// CatalogEntry is one catalog element: a model id string or a model object. Object entries keep the provider's
// key order and unknown fields (jsonedit.Obj).
type CatalogEntry struct {
	Kind EntryKind
	ID   string
	Obj  *jsonedit.Obj
}

// StringEntry wraps a bare model id.
func StringEntry(id string) CatalogEntry { return CatalogEntry{Kind: EntryString, ID: id} }

// ObjectEntry wraps a model object.
func ObjectEntry(o *jsonedit.Obj) CatalogEntry { return CatalogEntry{Kind: EntryObject, Obj: o} }

// EntryFromRaw classifies a raw JSON value (string, object, anything else).
func EntryFromRaw(raw json.RawMessage) CatalogEntry {
	if len(raw) > 0 && raw[0] == '"' {
		if s, ok := decodeJSONString(raw); ok {
			return StringEntry(s)
		}
	}
	if len(raw) > 0 && raw[0] == '{' {
		if o, err := jsonedit.Parse(raw); err == nil {
			return ObjectEntry(o)
		}
	}
	return CatalogEntry{Kind: EntryOther}
}

// EntriesFromRaw classifies every element of a raw JSON array.
func EntriesFromRaw(items []json.RawMessage) []CatalogEntry {
	out := make([]CatalogEntry, len(items))
	for i, it := range items {
		out[i] = EntryFromRaw(it)
	}
	return out
}

// entryModelID is str(entry.get("id") or entry.get("model") or "") for an object entry (unstripped).
func entryModelID(o *jsonedit.Obj) string {
	if raw, ok := o.Get("id"); ok && PyTruthy(raw) {
		return PyStr(raw)
	}
	if raw, ok := o.Get("model"); ok && PyTruthy(raw) {
		return PyStr(raw)
	}
	return ""
}

// ValidateCatalogEntries enforces the catalog limits: at most 10000 entries, every entry a model id or an object
// with a valid id, and each object at most 65536 bytes of json.dumps(ensure_ascii=False). The whole batch is
// rejected on the first failure.
func ValidateCatalogEntries(entries []CatalogEntry) error {
	if len(entries) > MaxCatalogEntries {
		return valueErr("catalog contains too many models")
	}
	for _, e := range entries {
		switch e.Kind {
		case EntryString:
			if _, err := ValidateModelID(e.ID); err != nil {
				return err
			}
		case EntryObject:
			if _, err := ValidateModelID(entryModelID(e.Obj)); err != nil {
				return err
			}
			encoded, err := e.Obj.Encode(jsonedit.SSEData)
			if err != nil {
				return valueErr("catalog metadata is not serializable")
			}
			if len(encoded) > MaxMetadataBytes {
				return valueErr("catalog metadata is too large")
			}
		default:
			return valueErr("catalog entry must be a model id or object")
		}
	}
	return nil
}

// ValidatedObservation is the normalized result of ValidateObservation.
type ValidatedObservation struct {
	ModelID      string
	AccountScope string
	State        string
	ReasonCode   string
	ReasonDetail string
	Endpoint     string
}

// ValidateObservation validates and bounds an availability observation: a known state (or "mixed"), a valid model
// id, account scope <= 128, reason code <= 256, detail <= 4000, endpoint <= 512 characters.
func ValidateObservation(modelID, accountScope, state, reasonCode, reasonDetail, endpoint string) (ValidatedObservation, error) {
	st := state
	if st == "" {
		st = StateUnknown
	}
	allowed := st == "mixed"
	for _, s := range ErrorStates {
		if s == st {
			allowed = true
			break
		}
	}
	if !allowed {
		return ValidatedObservation{}, valueErr("unknown model state: " + st)
	}
	id, err := ValidateModelID(modelID)
	if err != nil {
		return ValidatedObservation{}, err
	}
	scope := accountScope
	if scope == "" {
		scope = "unknown"
	}
	scope = truncRunes(PyStrip(scope), 128)
	if scope == "" {
		scope = "unknown"
	}
	return ValidatedObservation{
		ModelID:      id,
		AccountScope: scope,
		State:        st,
		ReasonCode:   truncRunes(reasonCode, 256),
		ReasonDetail: truncRunes(reasonDetail, MaxReasonChars),
		Endpoint:     truncRunes(endpoint, 512),
	}, nil
}
