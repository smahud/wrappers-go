// Parity: common/body_guard.py:111-125; nvidia-python/src/main.py:3349-3354; docs/COMPATIBILITY_LAYER.md native-path rule | TRANSLATIONS-053

// Package jsonedit is the ordered raw-member JSON object used for every upstream payload (design decision D3).
// Values are never decoded unless a caller asks for a typed view: unknown fields, nulls, big integers, number
// spellings (1.0, 1e5), string escapes and key order survive Parse -> Bytes byte-for-byte. Parse follows CPython
// json.loads: duplicate keys keep the first position with the last value, NaN/Infinity are numbers, a UTF-8 BOM is
// skipped, and syntax errors carry Python's JSONDecodeError text.
package jsonedit

import (
	"encoding/json"
	"strconv"
)

// Member is one object member. Raw is the value exactly as it appeared (or as it was set), without surrounding
// whitespace. Callers must treat Raw as read-only.
type Member struct {
	Key    string
	Raw    json.RawMessage
	rawKey []byte // original quoted key bytes (nil for keys created by Set)
}

// Obj is an insertion-ordered JSON object with raw member values. Reads (Get, Has, Keys, Members, Bytes, Encode, Obj,
// Arr, Clone, Len) never write to the object, so any number of goroutines may read one Obj concurrently as long as
// nobody mutates it (Set, SetRaw, Delete); mutation needs external synchronisation.
type Obj struct {
	m   []Member
	idx map[string]int // key -> position; maintained eagerly by every constructor and mutator when len(m) > indexThreshold
}

const indexThreshold = 8

// NewObj returns an empty object, the ordered builder for translator output.
func NewObj() *Obj { return &Obj{} }

// Parse parses a JSON document whose top level must be an object (else ErrNotObject, with the Python type name).
func Parse(b []byte) (*Obj, error) {
	doc, err := prepare(b)
	if err != nil {
		return nil, err
	}
	doc = append([]byte(nil), doc...) // own the bytes: member Raw values are sub-slices
	s := &scanner{doc: doc}
	col := &collector{}
	kind, _, _, err := s.scanDocument(col)
	if err != nil {
		return nil, err
	}
	if kind != kObject {
		return nil, &NotObjectError{PyType: pyTypeName(kind)}
	}
	return newObjFrom(col.members), nil
}

// ParseStringOrArray parses a JSON value that is either a string or an array of strings.
// Returns the string value if it's a string, or the first element if it's an array.
// This mirrors Python's behavior of accepting both string and array for certain fields.
func ParseStringOrArray(b []byte) (string, error) {
	doc, err := prepare(b)
	if err != nil {
		return "", err
	}
	doc = append([]byte(nil), doc...)
	s := &scanner{doc: doc}
	col := &collector{}
	kind, _, _, err := s.scanDocument(col)
	if err != nil {
		return "", err
	}
	if kind == kString && len(col.members) > 0 {
		// It's a string value
		var result string
		if err := json.Unmarshal(col.members[0].Raw, &result); err == nil {
			return result, nil
		}
		// Fallback: strip quotes
		s := string(col.members[0].Raw)
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			return s[1 : len(s)-1], nil
		}
		return s, nil
	}
	if kind == kArray && len(col.members) > 0 {
		// It's an array, return first element
		var result string
		if err := json.Unmarshal(col.members[0].Raw, &result); err == nil {
			return result, nil
		}
		s := string(col.members[0].Raw)
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			return s[1 : len(s)-1], nil
		}
		return s, nil
	}
	return "", nil
}

// newObjFrom wraps members (already de-duplicated) and builds the lookup index up front so reads never write.
func newObjFrom(ms []Member) *Obj {
	o := &Obj{m: ms}
	o.reindex()
	return o
}

// reindex rebuilds idx for larger objects and drops it for small ones (linear scan). Called only on construction
// and mutation paths.
func (o *Obj) reindex() {
	if len(o.m) <= indexThreshold {
		o.idx = nil
		return
	}
	o.idx = make(map[string]int, len(o.m))
	for i, m := range o.m {
		o.idx[m.Key] = i
	}
}

// PyType parses any JSON document like json.loads and returns the Python type name of its top-level value
// ("dict", "list", "str", "int", "float", "bool", "null"). Syntax errors are returned as in Parse.
func PyType(b []byte) (string, error) {
	doc, err := prepare(b)
	if err != nil {
		return "", err
	}
	s := &scanner{doc: doc}
	kind, _, _, err := s.scanDocument(nil)
	if err != nil {
		return "", err
	}
	return pyTypeName(kind), nil
}

func pyTypeName(kind byte) string {
	switch kind {
	case kObject:
		return "dict"
	case kArray:
		return "list"
	case kString:
		return "str"
	case kBool:
		return "bool"
	case kNull:
		return "null"
	case kInt:
		return "int"
	default:
		return "float"
	}
}

func (o *Obj) find(k string) int {
	if o.idx != nil {
		if i, ok := o.idx[k]; ok {
			return i
		}
		return -1
	}
	for i := range o.m {
		if o.m[i].Key == k {
			return i
		}
	}
	return -1
}

// Len is the number of members.
func (o *Obj) Len() int { return len(o.m) }

// Has reports whether k is present (even when its value is null).
func (o *Obj) Has(k string) bool { return o.find(k) >= 0 }

// Get returns the raw value of k. The slice is shared with the object: do not modify it.
func (o *Obj) Get(k string) (json.RawMessage, bool) {
	if i := o.find(k); i >= 0 {
		return o.m[i].Raw, true
	}
	return nil, false
}

// GetString returns the string value of k, or defaultValue if not present or not a string.
func (o *Obj) GetString(k string, defaultValue string) string {
	raw, ok := o.Get(k)
	if !ok || len(raw) == 0 {
		return defaultValue
	}
	// Try to unquote if it's a JSON string
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	// Fallback: treat as raw string (strip quotes if present)
	s = string(raw)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

// GetBool returns the boolean value of k, or defaultValue if not present or not a boolean.
func (o *Obj) GetBool(k string, defaultValue bool) bool {
	raw, ok := o.Get(k)
	if !ok || len(raw) == 0 {
		return defaultValue
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	// Fallback: check string values
	s := string(raw)
	if s == "true" {
		return true
	}
	if s == "false" {
		return false
	}
	return defaultValue
}

// Float returns the float64 value of k, or 0 if not present or not a number.
func (o *Obj) Float(k string) float64 {
	raw, ok := o.Get(k)
	if !ok || len(raw) == 0 {
		return 0
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f
	}
	return 0
}

// Set stores v under k, encoding it compactly (UTF-8, no HTML escaping, Python float repr). An existing key keeps
// its position; a new key is appended. See Marshal for supported value types.
func (o *Obj) Set(k string, v any) error {
	raw, err := appendValue(nil, v, compact)
	if err != nil {
		return err
	}
	o.SetRaw(k, raw)
	return nil
}

// SetRaw stores already encoded JSON verbatim (the caller guarantees it is a valid JSON value; empty means null).
func (o *Obj) SetRaw(k string, raw json.RawMessage) {
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	if i := o.find(k); i >= 0 {
		o.m[i].Raw = raw
		return
	}
	o.m = append(o.m, Member{Key: k, Raw: raw})
	if o.idx != nil {
		o.idx[k] = len(o.m) - 1
	} else if len(o.m) > indexThreshold {
		o.reindex()
	}
}

// Delete removes k if present, preserving the order of the remaining members.
func (o *Obj) Delete(k string) {
	i := o.find(k)
	if i < 0 {
		return
	}
	o.m = append(o.m[:i], o.m[i+1:]...)
	o.reindex()
}

// Keys returns the keys in insertion order.
func (o *Obj) Keys() []string {
	ks := make([]string, len(o.m))
	for i := range o.m {
		ks[i] = o.m[i].Key
	}
	return ks
}

// Members returns a copy of the member list (Raw slices stay shared and read-only).
func (o *Obj) Members() []Member {
	return append([]Member(nil), o.m...)
}

// Clone returns a deep copy.
func (o *Obj) Clone() *Obj {
	c := &Obj{m: make([]Member, len(o.m))}
	for i, m := range o.m {
		c.m[i] = Member{Key: m.Key, Raw: append(json.RawMessage(nil), m.Raw...)}
		if m.rawKey != nil {
			c.m[i].rawKey = append([]byte(nil), m.rawKey...)
		}
	}
	c.reindex()
	return c
}

// Bytes renders the object compactly: no whitespace between tokens, keys and values byte-exact as parsed, new keys
// and Set values in UTF-8 without HTML escaping.
func (o *Obj) Bytes() []byte {
	size := 2
	for _, m := range o.m {
		size += len(m.Key) + len(m.Raw) + 4
	}
	dst := make([]byte, 0, size)
	dst = append(dst, '{')
	for i, m := range o.m {
		if i > 0 {
			dst = append(dst, ',')
		}
		if m.rawKey != nil {
			dst = append(dst, m.rawKey...)
		} else {
			dst, _ = appendString(dst, m.Key, compact)
		}
		dst = append(dst, ':')
		dst = append(dst, m.Raw...)
	}
	return append(dst, '}')
}

// Encode renders the object the way Python json.dumps would after json.loads, in profile p.
func (o *Obj) Encode(p Profile) ([]byte, error) {
	out, err := o.appendEncoded(nil, p)
	return out, surrogateLast(err, func() error { _, e := o.appendEncoded(nil, p|lenient); return e })
}

func (o *Obj) appendEncoded(dst []byte, p Profile) ([]byte, error) {
	var err error
	dst = append(dst, '{')
	for i, m := range o.m {
		if i > 0 {
			dst = append(dst, p.itemSep()...)
		}
		if m.rawKey != nil {
			dst, err = appendRawString(dst, m.rawKey, p)
		} else {
			dst, err = appendString(dst, m.Key, p)
		}
		if err != nil {
			return dst, err
		}
		dst = append(dst, p.keySep()...)
		if dst, err = appendRawValue(dst, m.Raw, p); err != nil {
			return dst, err
		}
	}
	return append(dst, '}'), nil
}

// Obj returns the member k as an object (nil, false when absent or not an object).
func (o *Obj) Obj(k string) (*Obj, bool) {
	raw, ok := o.Get(k)
	if !ok || len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	s := &scanner{doc: raw}
	col := &collector{}
	if _, err := s.object(0, col); err != nil {
		return nil, false
	}
	return newObjFrom(col.members), true
}

// Arr returns the elements of member k as raw values (sub-slices of the member, read-only).
func (o *Obj) Arr(k string) ([]json.RawMessage, bool) {
	raw, ok := o.Get(k)
	if !ok || len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	s := &scanner{doc: raw}
	out := []json.RawMessage{}
	i := s.ws(1)
	if i < len(raw) && raw[i] == ']' {
		return out, true
	}
	for {
		end, _, err := s.value(i)
		if err != nil {
			return nil, false
		}
		out = append(out, raw[i:end:end])
		i = s.ws(end)
		if i >= len(raw) || raw[i] == ']' {
			return out, true
		}
		i = s.ws(i + 1)
	}
}

// Str returns the member k as a decoded string (false when absent or not a JSON string).
func (o *Obj) Str(k string) (string, bool) {
	raw, ok := o.Get(k)
	if !ok || len(raw) < 2 || raw[0] != '"' {
		return "", false
	}
	return decodeString(raw, false), true
}

// Int returns the member k when it is a JSON integer literal that fits int64 (Python isinstance(v, int) and not bool).
func (o *Obj) Int(k string) (int64, bool) {
	raw, ok := o.Get(k)
	if !ok || len(raw) == 0 || (raw[0] != '-' && !isDigit(raw[0])) {
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return n, err == nil
}

// Bool returns the member k when it is true or false.
func (o *Obj) Bool(k string) (v, ok bool) {
	raw, found := o.Get(k)
	switch string(raw) {
	case "true":
		return true, found
	case "false":
		return false, found
	}
	return false, false
}
