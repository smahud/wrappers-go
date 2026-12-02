// Parity: nvidia-python/src/responses_compat.py:56-158; nous/src/main.py:1286-1370; openrouter/src/main.py:2572-2640 | RESPONSES-001, RESPONSES-002, RESPONSES-003, RESPONSES-004, RESPONSES-005, RESPONSES-007, RESPONSES-012, TRANSLATIONS-036, CONTRACT-035
//
// Package respstore is the process-global, in-memory history store behind previous_response_id for the Responses ->
// Chat adapter (decision D14). An entry is the complete chat message list of one completed turn, kept as a JSON
// round-trip snapshot, bounded by entry count, UTF-8 bytes of json.dumps(ensure_ascii=False) and a TTL, evicted
// FIFO, and namespaced by tenant principal so another tenant's id is indistinguishable from an unknown one.
// All state sits behind one sync.Mutex; there is no SQLite and nothing survives a restart.
package respstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Defaults of RESPONSES_STORE_MAX_ENTRIES, RESPONSES_STORE_MAX_BYTES and RESPONSES_STORE_TTL_SEC.
const (
	DefaultMaxEntries       = 200
	DefaultMaxBytes   int64 = 32 * 1024 * 1024
	DefaultTTLSec           = 3600.0
)

// Variant selects the per-wrapper quirks of the three reference stores, which share bounds and eviction but not every
// edge.
type Variant int

const (
	// VariantNvidia: key principal NUL id; an empty id is a no-op; a replaced key is removed before the size check, so
	// an oversized replacement also deletes the previous entry; TTL is a float.
	VariantNvidia Variant = iota
	// VariantNous: as VariantNvidia, but an empty id is stored like any other and TTL is an integer.
	VariantNous
	// VariantOpenRouter: key sha256("<principal>|<id>"); an empty id or principal is a no-op; an oversized entry is
	// rejected BEFORE the previous entry is touched (and reported through Config.OnOversize); TTL is an integer.
	VariantOpenRouter
)

// Config is the immutable configuration of a Store.
type Config struct {
	// MaxEntries, MaxBytes: eviction thresholds (an entry count above MaxEntries or a total above MaxBytes evicts the
	// oldest entry). Zero or negative values are taken literally, as in the reference (0 entries keeps nothing).
	MaxEntries int
	MaxBytes   int64
	// TTLSec: an entry is expired when its age is strictly greater than TTLSec; <= 0 disables expiry.
	TTLSec  float64
	Variant Variant
	// Now is the clock (time.Now when nil).
	Now func() time.Time
	// OnOversize is called (outside the store lock) when a single history larger than MaxBytes is rejected; the
	// OpenRouter reference logs a warning here, NVIDIA and Nous stay silent.
	OnOversize func(id string, size int64)
}

// DefaultConfig is the configuration of an unset environment for the given variant.
func DefaultConfig(v Variant) Config {
	return Config{MaxEntries: DefaultMaxEntries, MaxBytes: DefaultMaxBytes, TTLSec: DefaultTTLSec, Variant: v}
}

// ConfigFromEnv reads the three RESPONSES_STORE_* variables once, at boot, with Python int()/float() semantics: an
// unset variable takes its default, a set one (even empty) must parse or the error is returned so that startup fails
// (the reference raises at import). Nous and OpenRouter read the TTL with int(), NVIDIA with float().
func ConfigFromEnv(v *envfile.View, variant Variant) (Config, error) {
	cfg := DefaultConfig(variant)
	n, err := v.Int("RESPONSES_STORE_MAX_ENTRIES", DefaultMaxEntries)
	if err != nil {
		return Config{}, err
	}
	cfg.MaxEntries = clampInt(n)
	if cfg.MaxBytes, err = v.Int("RESPONSES_STORE_MAX_BYTES", DefaultMaxBytes); err != nil {
		return Config{}, err
	}
	if variant == VariantNvidia {
		if cfg.TTLSec, err = v.Float("RESPONSES_STORE_TTL_SEC", DefaultTTLSec); err != nil {
			return Config{}, err
		}
		return cfg, nil
	}
	ttl, err := v.Int("RESPONSES_STORE_TTL_SEC", int64(DefaultTTLSec))
	if err != nil {
		return Config{}, err
	}
	cfg.TTLSec = float64(ttl)
	return cfg, nil
}

func clampInt(n int64) int {
	const max = int64(1<<31 - 1)
	if n > max {
		return int(max)
	}
	if n < -max {
		return -int(max)
	}
	return int(n)
}

type entry struct {
	key  string
	at   time.Time
	size int64
	msgs [][]byte // each element: one message, serialised once (the snapshot)
	prev *entry
	next *entry
}

// Store is safe for concurrent use.
type Store struct {
	cfg Config

	mu    sync.Mutex
	items map[string]*entry
	head  *entry // oldest
	tail  *entry // newest
	total int64
}

// New returns an empty Store.
func New(cfg Config) *Store {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Store{cfg: cfg, items: map[string]*entry{}}
}

// Key is the storage key of (principal, id): principal + NUL + id, or sha256("<principal>|<id>") for OpenRouter.
func (s *Store) Key(principal, id string) string {
	if s.cfg.Variant == VariantOpenRouter {
		sum := sha256.Sum256([]byte(principal + "|" + id))
		return hex.EncodeToString(sum[:])
	}
	return principal + "\x00" + id
}

// snapshot serialises messages the way json.dumps(messages, ensure_ascii=False) does and returns the per-message
// snapshot plus the UTF-8 size of the whole list. ok is false when a message is not valid JSON or cannot be encoded
// (the Python TypeError/ValueError/UnicodeError cases): nothing is stored then.
func snapshot(messages []json.RawMessage) (parts [][]byte, size int64, ok bool) {
	parts = make([][]byte, 0, len(messages))
	size = 2
	for i, m := range messages {
		b, err := jsonedit.Reformat(m, jsonedit.SSEData)
		if err != nil {
			return nil, 0, false
		}
		if i > 0 {
			size += 2 // ", "
		}
		size += int64(len(b))
		parts = append(parts, b)
	}
	return parts, size, true
}

// Put stores a snapshot of messages under (principal, id) and reports whether it was stored. Each message must be one
// JSON value; the list is stored as the JSON round trip, so later mutation of the caller's slices cannot change it.
// A replaced key becomes the newest entry. A history larger than MaxBytes is not stored. An un-serialisable history
// is not stored and leaves any existing entry untouched. Eviction and expiry run afterwards.
func (s *Store) Put(principal, id string, messages []json.RawMessage) bool {
	if id == "" && s.cfg.Variant != VariantNous {
		return false
	}
	if s.cfg.Variant == VariantOpenRouter && principal == "" {
		return false
	}
	parts, size, ok := snapshot(messages)
	if !ok {
		return false
	}
	key := s.Key(principal, id)
	oversize := size > s.cfg.MaxBytes
	if oversize && s.cfg.Variant == VariantOpenRouter {
		if s.cfg.OnOversize != nil {
			s.cfg.OnOversize(id, size)
		}
		return false
	}
	s.mu.Lock()
	s.remove(key)
	if !oversize {
		e := &entry{key: key, at: s.cfg.Now(), size: size, msgs: parts}
		s.items[key] = e
		s.pushBack(e)
		s.total += size
	}
	s.prune()
	_, stored := s.items[key] // the pruning may already have evicted the new entry under a tiny bound
	s.mu.Unlock()
	return stored
}

// Get returns a deep copy of the stored history of (principal, id) after pruning; ok is false for a missing, expired
// or foreign-tenant id. A stored empty history is returned as a non-nil empty slice with ok true. Reads neither
// refresh recency nor extend the TTL.
func (s *Store) Get(principal, id string) ([]json.RawMessage, bool) {
	key := s.Key(principal, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	e, ok := s.items[key]
	if !ok {
		return nil, false
	}
	out := make([]json.RawMessage, len(e.msgs))
	for i, m := range e.msgs {
		out[i] = append(json.RawMessage(nil), m...)
	}
	return out, true
}

// Has reports whether an unexpired entry exists for (principal, id), pruning first (the fallback guard of the three
// wrappers). It copies nothing.
func (s *Store) Has(principal, id string) bool {
	key := s.Key(principal, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	_, ok := s.items[key]
	return ok
}

// Len is the number of live entries after pruning.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	return len(s.items)
}

// Bytes is the sum of the stored sizes after pruning.
func (s *Store) Bytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	return s.total
}

// Keys lists the live keys oldest first (diagnostics and tests).
func (s *Store) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	out := make([]string, 0, len(s.items))
	for e := s.head; e != nil; e = e.next {
		out = append(out, e.key)
	}
	return out
}

// prune is _prune_response_store: expire by TTL (age strictly greater than TTL), then evict the oldest entries while
// the count or the byte total is over its bound. Global across tenants. Caller holds mu.
func (s *Store) prune() {
	if s.cfg.TTLSec > 0 {
		now := s.cfg.Now()
		for e := s.head; e != nil; {
			next := e.next
			if now.Sub(e.at).Seconds() > s.cfg.TTLSec {
				s.remove(e.key)
			}
			e = next
		}
	}
	for s.head != nil && (len(s.items) > s.cfg.MaxEntries || s.total > s.cfg.MaxBytes) {
		s.remove(s.head.key)
	}
}

func (s *Store) pushBack(e *entry) {
	e.prev, e.next = s.tail, nil
	if s.tail != nil {
		s.tail.next = e
	} else {
		s.head = e
	}
	s.tail = e
}

func (s *Store) remove(key string) {
	e, ok := s.items[key]
	if !ok {
		return
	}
	delete(s.items, key)
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		s.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		s.tail = e.prev
	}
	s.total -= e.size
}
