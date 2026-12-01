package discovery

import (
	"sync"
	"time"

	"go.uber.org/zap"
)

// PlanCache provides thread-safe access to route plans with atomic snapshots
type PlanCache struct {
	logger *zap.Logger
	mu     sync.RWMutex
	plans  map[string]*RoutePlan
	gen    int64
}

// NewPlanCache creates a new plan cache
func NewPlanCache(logger *zap.Logger) *PlanCache {
	return &PlanCache{
		logger: logger.Named("plancache"),
		plans:  make(map[string]*RoutePlan),
	}
}

// Update atomically updates the entire plan set
func (c *PlanCache) Update(plans map[string]*RoutePlan, generation int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.plans = plans
	c.gen = generation
	c.logger.Debug("Plan cache updated", zap.Int("plans", len(plans)), zap.Int64("generation", generation))
}

// Get retrieves a plan by key
func (c *PlanCache) Get(key string) (*RoutePlan, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	plan, ok := c.plans[key]
	if !ok {
		return nil, false
	}
	return plan, true
}

// GetOrDefault retrieves a plan or returns the provider default
func (c *PlanCache) GetOrDefault(provider, clientProtocol, model, credentialHash string) *RoutePlan {
	c.mu.RLock()
	defer c.mu.RUnlock()

	// Try exact match
	key := planKey(provider, clientProtocol, model, credentialHash)
	if plan, ok := c.plans[key]; ok {
		return plan
	}

	// Try model-specific default
	if model != "" {
		key = planKey(provider, clientProtocol, model, "")
		if plan, ok := c.plans[key]; ok {
			return plan
		}
	}

	// Try provider default
	key = planKey(provider, clientProtocol, "", "")
	if plan, ok := c.plans[key]; ok {
		return plan
	}

	return nil
}

// Snapshot returns an immutable snapshot of all plans
func (c *PlanCache) Snapshot() map[string]*RoutePlan {
	c.mu.RLock()
	defer c.mu.RUnlock()

	snapshot := make(map[string]*RoutePlan, len(c.plans))
	for k, v := range c.plans {
		// Deep copy
		planCopy := *v
		snapshot[k] = &planCopy
	}
	return snapshot
}

// Generation returns the current plan generation
func (c *PlanCache) Generation() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.gen
}

// Size returns the number of cached plans
func (c *PlanCache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.plans)
}

// ============================================================
// Stale Detection
// ============================================================

// IsStale checks if a plan is stale based on evidence freshness
func (p *RoutePlan) IsStale(maxAge time.Duration) bool {
	return time.Since(p.EvidenceFreshness) > maxAge
}

// IsValid checks if a plan is valid for the given credential
func (p *RoutePlan) IsValid(credentialHash string) bool {
	if p.CredentialHash == "" {
		return true // Provider-wide plan
	}
	return p.CredentialHash == credentialHash
}