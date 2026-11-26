package keypool

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smahud/wrappers-go/internal/common"
	"github.com/smahud/wrappers-go/internal/config"
	"go.uber.org/zap"
)

// KeyStatus represents the status of a key
type KeyStatus int

const (
	KeyStatusAvailable KeyStatus = iota
	KeyStatusInFlight
	KeyStatusCooldown
	KeyStatusHardBlocked
)

// Key represents a single API key with its state
type Key struct {
	ID            string
	Hash          string // Stable non-secret identifier
	APIKey        string // Actual key (never logged)
	Status        KeyStatus
	RPMWindow     *RPMWindow
	CooldownUntil time.Time
	HardBlocked   bool
	InFlight      atomic.Int32
	TotalRequests atomic.Int64
	TotalErrors   atomic.Int64
	LastUsed      atomic.Int64 // Unix nano
	mu            sync.Mutex

	// Load shedding config (set by pool)
	loadSheddingEnabled bool
	inflightSoftCap     int32
}

// incrementInFlight increments the in-flight counter (called on Acquire)
func (k *Key) incrementInFlight() {
	k.InFlight.Add(1)
	k.LastUsed.Store(time.Now().UnixNano())
}

// decrementInFlight decrements the in-flight counter (called on release)
func (k *Key) decrementInFlight() {
	k.InFlight.Add(-1)
}

// record records the request outcome (called on completion)
func (k *Key) record(err error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.TotalRequests.Add(1)
	if err != nil {
		k.TotalErrors.Add(1)
		// Check if error should trigger cooldown
		if shouldCooldownKey(err) {
			k.Status = KeyStatusCooldown
			// CooldownUntil will be set by pool with proper policy
		} else {
			k.Status = KeyStatusAvailable
		}
	} else {
		k.Status = KeyStatusAvailable
	}
}

// isBlocked returns true if the key is currently blocked (side-effect-free predicate)
// Does NOT mutate state - only observes current status
func (k *Key) isBlocked(now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()

	switch k.Status {
	case KeyStatusHardBlocked:
		return true
	case KeyStatusCooldown:
		return !k.CooldownUntil.IsZero() && now.Before(k.CooldownUntil)
	case KeyStatusInFlight:
		// Check load shedding soft cap
		if k.loadSheddingEnabled && k.InFlight.Load() >= k.inflightSoftCap {
			return true
		}
		return false
	default:
		return false
	}
}

// setLoadSheddingConfig configures load shedding parameters for this key
func (k *Key) setLoadSheddingConfig(enabled bool, softCap int32) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.loadSheddingEnabled = enabled
	k.inflightSoftCap = softCap
}

// RPMWindow tracks requests per minute for a key
type RPMWindow struct {
	mu       sync.Mutex
	requests []time.Time
	limit    int
}

// Stats holds pool statistics
type Stats struct {
	TotalKeys     int
	AvailableKeys int
	BlockedKeys   int
	InFlight      int64
	Keys          []KeyStat
}

type KeyStat struct {
	Hash          string
	Status        string
	InFlight      int32
	TotalRequests int64
	TotalErrors   int64
	RPM           float64
}

// Pool manages a collection of API keys for a provider
type Pool struct {
	name     string
	keys     []*Key
	mu       sync.Mutex
	logger   *zap.Logger
	config   *config.ProviderConfig
	cooldown *CooldownPolicy
	selector *Selector
	closed   atomic.Bool

	// Load shedding
	loadSheddingEnabled bool
	inflightSoftCap     int32
}

// CooldownPolicy handles key cooldown logic
type CooldownPolicy struct {
	maxCooldown  time.Duration
	baseCooldown time.Duration
}

// Selector implements least-effective-load with round-robin tie-break
type Selector struct {
	keys    []*Key
	lastIdx atomic.Int32
	mu      sync.Mutex
}

// New creates a new key pool
func New(name string, cfg *config.ProviderConfig, logger *zap.Logger) *Pool {
	// Load shedding config from provider config
	loadSheddingEnabled := cfg.LoadSheddingEnabled
	inflightSoftCap := int32(cfg.SoftLimitRPM) // Use SoftLimitRPM as soft cap

	p := &Pool{
		name:   name,
		logger: logger.Named("keypool").Named(name),
		config: cfg,
		cooldown: &CooldownPolicy{
			maxCooldown:  time.Duration(cfg.KeyCooldownMaxSec) * time.Second,
			baseCooldown: 5 * time.Second,
		},
		loadSheddingEnabled: loadSheddingEnabled,
		inflightSoftCap:     inflightSoftCap,
	}

	// Initialize keys with deduplication
	seen := make(map[string]bool)
	for i, apiKey := range cfg.APIKeys {
		hash := hashKey(apiKey)
		if seen[hash] {
			continue // Skip duplicate
		}
		seen[hash] = true
		key := &Key{
			ID:        fmt.Sprintf("%s-key-%d", name, i),
			Hash:      hash,
			APIKey:    apiKey,
			Status:    KeyStatusAvailable,
			RPMWindow: &RPMWindow{limit: cfg.HardLimitRPM},
		}
		key.setLoadSheddingConfig(loadSheddingEnabled, inflightSoftCap)
		p.keys = append(p.keys, key)
	}

	p.selector = &Selector{keys: p.keys}
	p.logger.Info("Key pool created", zap.Int("keys", len(p.keys)), zap.Bool("load_shedding", loadSheddingEnabled), zap.Int32("soft_cap", inflightSoftCap))
	return p
}

// Acquire acquires a key for use, returning the key and a release function
// Returns nil if no key is available (exhaustion)
func (p *Pool) Acquire(ctx context.Context) (*Key, func(error), error) {
	if p.closed.Load() {
		return nil, nil, fmt.Errorf("pool closed")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	// Find best available key
	key := p.selector.SelectAvailable()
	if key == nil {
		return nil, nil, fmt.Errorf("no available keys (exhaustion)")
	}

	// Check RPM limit
	if !key.RPMWindow.TryAcquire() {
		key.mu.Lock()
		key.Status = KeyStatusCooldown
		key.CooldownUntil = time.Now().Add(p.cooldown.baseCooldown)
		key.mu.Unlock()
		return nil, nil, fmt.Errorf("key rate limited")
	}

	// Reserve key - use separate incrementInFlight
	key.incrementInFlight()
	key.mu.Lock()
	key.Status = KeyStatusInFlight
	key.mu.Unlock()

	// Create release function
	released := atomic.Bool{}
	release := func(err error) {
		if released.Swap(true) {
			return // Already released
		}

		// Decrement in-flight first
		key.decrementInFlight()

		// Record outcome (success/error tracking)
		key.record(err)

		// Set cooldown if needed (record() sets status but not CooldownUntil)
		if err != nil && shouldCooldownKey(err) {
			key.mu.Lock()
			key.CooldownUntil = time.Now().Add(p.cooldown.baseCooldown)
			key.mu.Unlock()
		}

		// Release RPM slot
		key.RPMWindow.Release()
	}

	return key, release, nil
}

// Stats returns current pool statistics
func (p *Pool) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()

	stats := Stats{
		TotalKeys: len(p.keys),
		Keys:      make([]KeyStat, 0, len(p.keys)),
	}

	for _, k := range p.keys {
		k.mu.Lock()
		statusStr := "available"
		switch k.Status {
		case KeyStatusInFlight:
			statusStr = "in_flight"
		case KeyStatusCooldown:
			statusStr = "cooldown"
		case KeyStatusHardBlocked:
			statusStr = "hard_blocked"
		}

		inFlight := k.InFlight.Load()
		if inFlight > 0 {
			stats.InFlight += int64(inFlight)
		}
		if k.Status == KeyStatusAvailable {
			stats.AvailableKeys++
		} else if k.Status != KeyStatusInFlight {
			stats.BlockedKeys++
		}

		stats.Keys = append(stats.Keys, KeyStat{
			Hash:          k.Hash,
			Status:        statusStr,
			InFlight:      inFlight,
			TotalRequests: k.TotalRequests.Load(),
			TotalErrors:   k.TotalErrors.Load(),
			RPM:           k.RPMWindow.CurrentRPM(),
		})
		k.mu.Unlock()
	}

	return stats
}

// UpdateKeys updates the pool with new keys (hot swap)
func (p *Pool) UpdateKeys(newKeys []string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Build map of existing keys by hash
	existing := make(map[string]*Key)
	for _, k := range p.keys {
		existing[k.Hash] = k
	}

	// Track which hashes we've seen in this update to handle duplicates
	seenInUpdate := make(map[string]*Key)

	// Build new key list
	var newKeyList []*Key
	for i, apiKey := range newKeys {
		hash := hashKey(apiKey)

		// Check if we've already seen this hash in the current update
		if existingKey, ok := seenInUpdate[hash]; ok {
			// Duplicate in new keys - preserve state from first occurrence
			existingKey.mu.Lock()
			existingKey.APIKey = apiKey
			existingKey.mu.Unlock()
			newKeyList = append(newKeyList, existingKey)
			continue
		}

		if oldKey, ok := existing[hash]; ok {
			// Preserve state for existing key
			oldKey.mu.Lock()
			oldKey.APIKey = apiKey
			oldKey.mu.Unlock()
			newKeyList = append(newKeyList, oldKey)
			seenInUpdate[hash] = oldKey
			delete(existing, hash)
		} else {
			// New key
			key := &Key{
				ID:        fmt.Sprintf("%s-key-%d", p.name, i),
				Hash:      hash,
				APIKey:    apiKey,
				Status:    KeyStatusAvailable,
				RPMWindow: &RPMWindow{limit: p.config.HardLimitRPM},
			}
			key.setLoadSheddingConfig(p.loadSheddingEnabled, p.inflightSoftCap)
			newKeyList = append(newKeyList, key)
			seenInUpdate[hash] = key
		}
	}

	// Remaining existing keys are removed - they'll be retired
	// In-flight requests on removed keys will complete and release on their own

	p.keys = newKeyList
	p.selector.keys = newKeyList
	p.logger.Info("Key pool updated", zap.Int("total_keys", len(p.keys)), zap.Int("retired", len(existing)))
}

// Close closes the pool
func (p *Pool) Close() error {
	p.closed.Store(true)
	return nil
}

// ============================================================
// RPMWindow implementation
// ============================================================

func (w *RPMWindow) TryAcquire() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-1 * time.Minute)

	// Remove old requests
	valid := w.requests[:0]
	for _, t := range w.requests {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}
	w.requests = valid

	if len(w.requests) >= w.limit && w.limit > 0 {
		return false
	}

	w.requests = append(w.requests, now)
	return true
}

func (w *RPMWindow) Release() {
	// RPM window uses sliding window, release is implicit
	// The request stays in window for 1 minute
}

func (w *RPMWindow) CurrentRPM() float64 {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-1 * time.Minute)
	count := 0
	for _, t := range w.requests {
		if t.After(cutoff) {
			count++
		}
	}
	return float64(count)
}

// ============================================================
// Selector implementation (least-effective-load + round-robin)
// ============================================================

func (s *Selector) SelectAvailable() *Key {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.keys) == 0 {
		return nil
	}

	now := time.Now()

	// Find available keys with minimum in-flight
	// Use isBlocked predicate (side-effect-free) to check availability
	var candidates []*Key
	minInFlight := int32(^uint32(0) >> 1) // Max int32

	for _, k := range s.keys {
		// Check if blocked using side-effect-free predicate
		if k.isBlocked(now) {
			continue
		}

		// Key is available, check in-flight count
		inFlight := k.InFlight.Load()
		if inFlight < minInFlight {
			minInFlight = inFlight
			candidates = candidates[:0]
			candidates = append(candidates, k)
		} else if inFlight == minInFlight {
			candidates = append(candidates, k)
		}
	}

	if len(candidates) == 0 {
		return nil
	}

	// Round-robin among candidates
	idx := int(s.lastIdx.Add(1)) % len(candidates)
	return candidates[idx]
}

// ExpireCooldowns explicitly expires cooldowns that have passed
// This is a separate mutation operation, distinct from the side-effect-free isBlocked
func (s *Selector) ExpireCooldowns(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, k := range s.keys {
		k.mu.Lock()
		if k.Status == KeyStatusCooldown && !k.CooldownUntil.IsZero() && now.After(k.CooldownUntil) {
			k.Status = KeyStatusAvailable
			k.CooldownUntil = time.Time{}
		}
		k.mu.Unlock()
	}
}

// ============================================================
// Cooldown policy
// ============================================================

// shouldCooldownKey determines if an error should trigger key cooldown
// Per contract: only retriable statuses (401,402,403,408,409,429,5xx)
// Model-capacity errors MUST NOT cool the credential
// Uses shared implementation from internal/common/cooldown
func shouldCooldownKey(err error) bool {
	return common.ShouldCooldownKey(err)
}

// hashKey creates a stable non-secret identifier for a key
func hashKey(key string) string {
	if len(key) <= 8 {
		return "****"
	}
	hash := hmac.New(sha256.New, []byte("wrappers-go-key-hash"))
	hash.Write([]byte(key))
	fullHash := hex.EncodeToString(hash.Sum(nil))
	return fmt.Sprintf("%s...%s (%s)", key[:4], key[len(key)-4:], fullHash[:8])
}
