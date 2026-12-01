// Parity: nvidia-python/src/key_pool.py:681-729,757-790; openrouter/src/key_pool.py:224-235,275-317; nous/src/main.py:282-321,386-418 | KEYPOOL-005, KEYPOOL-014, KEYPOOL-049, HOT-019, HOT-020, HOT-021, HOT-042, CONTRACT-014
package keypool

import (
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

type variant int

const (
	variantNvidia variant = iota
	variantOpenRouter
	variantNous
)

// KeyDef is one credential of a snapshot handed to Sync.
type KeyDef struct {
	APIKey Secret
}

// Keys builds KeyDefs from raw credential strings (tests and the env scanner).
func Keys(raw ...string) []KeyDef {
	out := make([]KeyDef, 0, len(raw))
	for _, k := range raw {
		out = append(out, KeyDef{APIKey: Secret(k)})
	}
	return out
}

// core is the one mutex-guarded structure shared by the three pool variants
// (D6/D12): entries, round-robin counter and the OpenRouter in-flight total all
// live under mu. No lock is ever held across a wait.
type core struct {
	mu      sync.Mutex
	cfg     Config
	variant variant
	keys    []*entry
	rr      int
	// inFlightTotal is the OpenRouter pool-level counter (retained keys only).
	inFlightTotal int
	// failFn applies a Failure to an entry (variant specific, takes mu itself).
	failFn func(e *entry, f errclass.Failure)
}

func (c *core) newEntryLocked(label, apiKey string) *entry {
	e := newEntry(label, apiKey)
	switch c.variant {
	case variantNvidia:
		if v, ok := errclass.EnvIntChain(c.cfg.LookupEnv, 30, "NVIDIA_SOFT_LIMIT_RPM", "SOFT_LIMIT_RPM"); ok {
			e.softRPM = v
		} else {
			e.softRPM = 30
		}
		if v, ok := errclass.EnvIntChain(c.cfg.LookupEnv, 40, "NVIDIA_HARD_LIMIT_RPM", "HARD_LIMIT_RPM"); ok {
			e.hardRPM = v
		} else {
			e.hardRPM = 40
		}
	case variantOpenRouter:
		if v, ok := errclass.EnvIntChain(c.cfg.LookupEnv, 30, "OPENROUTER_SOFT_LIMIT_RPM", "SOFT_LIMIT_RPM"); ok {
			e.softRPM = v
		} else {
			e.softRPM = 30
		}
		if v, ok := errclass.EnvIntChain(c.cfg.LookupEnv, 60, "OPENROUTER_HARD_LIMIT_RPM", "HARD_LIMIT_RPM"); ok {
			e.hardRPM = v
		} else {
			e.hardRPM = 60
		}
	}
	return e
}

// fill installs the boot key list (labels key1..keyN, by position).
func (c *core) fill(keys []KeyDef) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys = nil
	for i, k := range keys {
		c.keys = append(c.keys, c.newEntryLocked("key"+itoa(i+1), k.APIKey.Reveal()))
	}
}

// Sync reconciles the pool with an authoritative key list (state-preserving,
// identity by api_key). Falsy entries are dropped, duplicates removed keeping
// the first position. It reports false (a no-op) iff the ordered key set is
// identical. A retained key keeps the SAME entry (cooldowns, model blocks, RPM
// window, in_flight, counters) and is relabelled key{i+1}; removed keys are
// retired but stay valid for their lease holders. An empty list is a valid
// zero-key generation.
func (c *core) Sync(keys []KeyDef) (changed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	newList := make([]string, 0, len(keys))
	seen := map[string]struct{}{}
	for _, k := range keys {
		raw := k.APIKey.Reveal()
		if raw == "" {
			continue
		}
		if _, dup := seen[raw]; dup {
			continue
		}
		seen[raw] = struct{}{}
		newList = append(newList, raw)
	}

	same := len(c.keys) == len(newList)
	if same {
		for i, raw := range newList {
			if c.keys[i].apiKey != raw {
				same = false
				break
			}
		}
	}
	if same {
		return false
	}

	byAPI := make(map[string]*entry, len(c.keys))
	oldSet := make(map[string]struct{}, len(c.keys))
	for _, e := range c.keys {
		byAPI[e.apiKey] = e
		oldSet[e.apiKey] = struct{}{}
	}
	next := make([]*entry, 0, len(newList))
	added := 0
	for i, raw := range newList {
		label := "key" + itoa(i+1)
		if e, ok := byAPI[raw]; ok {
			e.label = label
			next = append(next, e)
			continue
		}
		added++
		next = append(next, c.newEntryLocked(label, raw))
	}
	removed := 0
	for k := range oldSet {
		if _, ok := seen[k]; !ok {
			removed++
		}
	}
	c.keys = next

	switch c.variant {
	case variantOpenRouter:
		// Retired credentials keep their own object; the pool counter tracks retained reservations only.
		total := 0
		for _, e := range c.keys {
			total += e.inFlight
		}
		c.inFlightTotal = total
		c.rr = 0
		c.cfg.log("info", fmt.Sprintf("[openrouter] key pool synced: %d key(s) (+%d/-%d)", len(c.keys), added, removed))
	case variantNous:
		c.rr = 0
		c.cfg.log("info", fmt.Sprintf("[key_pool] Nous key pool synced: %d key(s) (+%d/-%d)", len(c.keys), added, removed))
	default:
		// NVIDIA keeps its round-robin index and touches no pool-level counter.
		c.cfg.log("info", fmt.Sprintf("[wrapper-nvidia] Key pool synced: +%d / -%d -> %d total key(s)", added, removed, len(c.keys)))
	}
	return true
}

// TotalKeys is the number of credentials in the pool.
func (c *core) TotalKeys() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.keys)
}

// InFlight returns the sum of per-key in-flight reservations.
func (c *core) InFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, e := range c.keys {
		n += e.inFlight
	}
	return n
}

// release decrements the entry (floor 0). The OpenRouter pool-level counter is
// decremented only while the entry is still in the pool by identity (HOT-021).
func (c *core) release(e *entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.decInFlight()
	if c.variant == variantOpenRouter {
		for _, k := range c.keys {
			if k == e {
				if c.inFlightTotal > 0 {
					c.inFlightTotal--
				}
				break
			}
		}
	}
}

// HealInFlight resets in_flight counters stuck by leaked release paths: a key
// with in_flight > 0 unused for HEAL_INFLIGHT_THRESHOLD_SEC (600), or never
// used, is reset to 0. It returns the number of keys corrected.
func (c *core) HealInFlight() int {
	threshold := errclass.EnvInt(c.cfg.LookupEnv, "HEAL_INFLIGHT_THRESHOLD_SEC", 600)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.cfg.now()
	fixed := 0
	for _, e := range c.keys {
		switch {
		case e.inFlight > 0 && !e.lastUsed.IsZero() && now.Sub(e.lastUsed) > time.Duration(threshold)*time.Second:
			e.inFlight = 0
			fixed++
		case e.inFlight > 0 && e.lastUsed.IsZero():
			e.inFlight = 0
			fixed++
		}
	}
	if c.variant == variantOpenRouter && fixed > 0 {
		total := 0
		for _, e := range c.keys {
			total += e.inFlight
		}
		c.inFlightTotal = total
	}
	return fixed
}

func (c *core) newLease(e *entry) *Lease {
	return &Lease{c: c, e: e, key: Secret(e.apiKey)}
}

// Lease is one reserved credential. Its only constructors are the pools'
// Acquire methods, so there is no release func to discard (D5). Release is
// idempotent and floors in_flight at 0.
type Lease struct {
	c    *core
	e    *entry
	key  Secret
	once sync.Once
}

// Key returns the credential as a Secret (Reveal only in proxy request building).
func (l *Lease) Key() Secret { return l.key }

// Label returns the display label (renumbered key{i+1} by Sync).
func (l *Lease) Label() string {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	return l.e.label
}

// Release gives the reservation back exactly once; later calls are no-ops.
func (l *Lease) Release() { l.releaseOnce() }

func (l *Lease) releaseOnce() bool {
	first := false
	l.once.Do(func() {
		first = true
		l.c.release(l.e)
	})
	return first
}

// Fail applies the provider's cooldown policy for a failed attempt. It does
// not release the lease.
func (l *Lease) Fail(f errclass.Failure) { l.c.failFn(l.e, f) }

// Format renders the lease without any key material.
func (l *Lease) Format(f fmt.State, verb rune) {
	if l == nil {
		_, _ = io.WriteString(f, "<nil>")
		return
	}
	_, _ = io.WriteString(f, "keypool.Lease{key:"+l.key.Prefix()+"}")
}

// leaseLeaks counts leases the request Scope had to release (wrapper_lease_leaks_total).
var leaseLeaks int64

// LeaseLeaks returns the process-wide count of leaked leases recovered by Scope.ReleaseAll.
func LeaseLeaks() int64 { return atomic.LoadInt64(&leaseLeaks) }
