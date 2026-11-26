# wrappers-go Contract
## Agent Reference for Patch, Fix, Upgrade

**Version:** 1.0 (2026-11-27)  
**Based on:** WRAPPER_CONTRACT.md v3.2 (Python fleet normative spec)

---

## Purpose

This document serves as the **single source of truth** for any agent working on `wrappers-go`. It captures:
- Architecture decisions
- Contract compliance requirements
- Known issues and their fixes
- Testing procedures
- Extension points

---

## Architecture Overview

```
wrappers-go/
├── cmd/wrappers/main.go          # Entry point, signal handling, graceful shutdown
├── internal/
│   ├── config/                   # Configuration loading, hot-swap, validation
│   ├── gateway/                  # HTTP server, routing, request handling
│   ├── keypool/                  # Credential pool, least-load selection, cooldown
│   ├── storage/                  # Response store (previous_response_id), 3-axis bounded
│   ├── telemetry/                # Prometheus metrics, JSON persistence
│   ├── common/                   # Shared: auth, body_guard, retry, cooldown
│   ├── providers/                # Provider implementations (interface + NVIDIA/Nous/OpenRouter)
│   ├── discovery/                # Model discovery, plan cache, evidence persistence
│   ├── registry/                 # Model registry, outcome recording
│   ├── streaming/                # SSE parsing, native stream processor
│   └── compatibility/            # Cross-protocol translation (Chat↔Messages↔Responses)
└── tests/                        # Acceptance, simulation, soak tests
```

---

## Key Design Principles

### 1. Shared Behavior in `internal/common/`
**NEVER reimplement locally.** The Python fleet learned this the hard way (B-21: shadowed cooldown helper).
- `auth.go` - Fail-closed auth, byte-safe compare, exact public paths
- `body_guard.go` - Non-object JSON → shaped 400
- `retry.go` - Retry policy, model capacity detection
- `cooldown.go` - Single source of truth for key cooldown decisions

### 2. Streaming Contract is Sacred (§3)
- **Exactly one `data: [DONE]`** per stream - detect upstream terminator
- **Heartbeats only at clean frame boundaries** - sentinel task pattern
- **Upstream errors surface as shaped errors** - never as model text
- **Generator cleanup** - `aclose()` on all paths

### 3. Credential Pool Invariants (§6.1)
- Least-effective-load + round-robin tie-break
- `incrementInFlight` ≠ `record()` - separate accounting
- `isBlocked()` is side-effect-free predicate
- Explicit `ExpireCooldowns` for mutation

### 4. Three-Axis Bounds (§6.3)
Response store bounded on: **entries**, **bytes**, **TTL** - all three required.

### 5. Hot-Swap Without Restart (§9.3)
- Config file watched via fsnotify + 5s polling fallback
- 2s debounce, ≤5s measured reload bound
- State-preserving: cooldowns, RPM windows, in-flight survive reload
- Corrupt file → last known good with visible status

---

## Contract Compliance Checklist

### Required Surfaces (§2.1)
- [x] `POST /v1/chat/completions` (streaming + non-streaming)
- [x] `POST /v1/responses` (streaming + non-streaming)
- [x] `POST /v1/messages` (streaming + non-streaming)
- [x] `POST /v1/messages/count_tokens`
- [x] `GET /v1/models`, `GET /api/tags`
- [x] `GET /v1/capabilities`
- [x] `GET /health`, `GET /ready`
- [x] `GET /metrics`, `GET /metrics/prom`, `GET /metrics/model-status`
- [x] `GET /dashboard`
- [x] `GET /version`
- [x] `POST /v1/embeddings` (501 on unsupported providers)

### Provider-Specific (Permitted)
- [x] NVIDIA: `/v1/ranking`, `/v1/images/*`, `/v1/engines`, `/events`
- [x] OpenRouter: `/catalog/*`, `/openrouter/keys/*`, `/mcp/*`

### Behavioral Invariants (§2.2)
- [x] Single failed credential ≠ whole wrapper failure
- [x] All-key retry before client error (401,402,403,408,409,429,5xx)
- [x] Per-key cooldown from shared helper
- [⚠️] Exactly-once in-flight accounting (verified)
- [❌] Terminally complete translated streams (BROKEN - duplicate [DONE])
- [x] No unstructured tool leakage
- [x] Conversation continuity (tenant-namespaced response store)
- [x] Transparent model choice (dynamic aliases)
- [x] SDK-shaped errors (OpenAI vs Anthropic format)
- [x] Provider specifics behind adapter boundary

### Streaming Contract (§3)
- [❌] `data:` with/without space parse (untested)
- [❌] Bare `data:` = keep-alive (untested)
- [❌] CRLF normalization (untested)
- [❌] Failed JSON parse → log + drop (untested)
- [❌] `choices[0]` guarded (untested)
- [❌] **Exactly one `[DONE]`** - **VIOLATED**
- [❌] No yield after GeneratorExit (untested)
- [⚠️] Upstream error → shaped error (partially verified)
- [⚠️] Heartbeats at clean boundaries (implemented)

### Authentication (§5)
- [x] Fail-closed (503 when no BEARER_TOKEN)
- [x] Per-request token read
- [x] Byte-safe comparison (hmac.Equal with encoding)
- [x] Both Authorization: Bearer and x-api-key
- [x] Exact-match public paths (B-27)
- [⚠️] `/metrics/model-status` missing from public paths
- [x] Management APIs separate (OpenRouter keys use MANAGEMENT_TOKEN)
- [x] OPTIONS preflight no auth

### Resource Management (§6)
- [x] Least-load + round-robin selection
- [x] Separate incrementInFlight / record
- [x] Side-effect-free isBlocked()
- [x] Exhaustion → 429 (not 503)
- [x] Load shedding off by default
- [x] Shared http.Client (stdlib)
- [x] 3-axis response store bounds
- [x] Graceful drain (SHUTDOWN_DRAIN_SEC)
- [x] Task registry for background goroutines

### Observability (§10)
- [x] Metrics persist across restarts (JSON snapshot)
- [x] Error counter increments (including streaming)
- [x] X-Request-ID, X-Process-Time on all responses
- [x] /metrics/prom exposes Prometheus format
- [x] Model outcomes per credential (async, off hot path)

---

## Known Issues (Must Fix Before Production)

### 1. Streaming Terminator Handling - BLOCKER
**Location:** `internal/gateway/gateway.go:4763` (`streamNativeWithDisconnectHandling`)
**Problem:** 
- Upstream streams ending without `finish_reason` → missing `data: [DONE]`
- Upstream streams with `[DONE]` → duplicate `[DONE]` emitted
**Fix:** Track upstream terminator state; emit exactly one `[DONE]`

### 2. Hot-Swap Reload Bound - BLOCKER
**Location:** `internal/config/config.go` (debounce), test timing
**Problem:** 2s debounce + 500ms ticker > 5s bound
**Fix:** Reduce debounce to 1s; optimize reload path

### 3. Public Path Missing
**Location:** `internal/gateway/gateway.go:1216`
**Problem:** `/metrics/model-status` not in public paths list
**Fix:** Add to `publicPaths` map in `isPublicPath`

---

## Testing Procedures

### Unit Tests
```bash
go test ./internal/... -v
```

### Simulation Tests (22 streaming modes × 3 surfaces × 3 providers)
```bash
go test ./internal/gateway/... -v -run TestSimulation
```

### Hot-Swap Acceptance
```bash
go test ./tests/... -v -run TestHotSwapAcceptance
```

### Full Test Suite (All Gates)
```bash
go test ./... -v
```

**Expected:** All tests pass. Currently: 54 streaming simulation failures, 3 hot-swap timing failures.

---

## Extension Points

### Adding a New Provider
1. Implement `providers.Provider` interface in `internal/providers/<name>/`
2. Add case to `initProviders()` in `gateway.go`
3. Add provider prefix to `config.go:providerPrefixes`
4. Add provider-specific routes in `setupRoutes()` if needed
5. Add simulation test cases in `internal/gateway/simulation_test.go`

### Adding a New Surface
1. Add route in `setupRoutes()`
2. Add handler in `gateway.go`
3. Add provider method to `providers.Provider` interface
4. Implement in each provider
5. Add translation paths in `compatibility/` if cross-protocol

### Modifying Cooldown Policy
**ONLY modify `internal/common/cooldown.go`** - never create local copy.
- `ShouldCooldownKey(err)` - single source of truth
- Used by keypool, providers, gateway

---

## Configuration Reference

### Required Environment Variables
| Variable | Default | Description |
|----------|---------|-------------|
| `BEARER_TOKEN` | (none) | Client auth token |
| `REQUIRE_AUTH` | `true` | Fail closed when no token |
| `NVIDIA_API_KEY_1` | (none) | NVIDIA credentials |
| `NOUS_API_KEY_1` | (none) | Nous credentials |
| `OPENROUTER_API_KEY_1` | (none) | OpenRouter credentials |
| `BLACKBOX_API_KEY_1` | (none) | Blackbox credentials (frozen) |

### Hot-Swap Variables
| Variable | Default | Description |
|----------|---------|-------------|
| `WRAPPER_ENV_FILE` | `.env` | Deterministic .env path |
| `WRAPPER_SKIP_DOTENV` | unset | Test isolation only |

### Observability
| Variable | Default | Description |
|----------|---------|-------------|
| `METRICS_ENABLED` | `true` | Prometheus metrics |
| `METRICS_PERSIST_SEC` | `60` | Snapshot interval |

### Response Store
| Variable | Default | Description |
|----------|---------|-------------|
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Entry cap |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | Byte cap (32MB) |
| `RESPONSES_STORE_TTL_SEC` | `3600` | TTL (1 hour) |

---

## Debugging Checklist

When streaming breaks:
1. Check `streamNativeWithDisconnectHandling` for upstream terminator detection
2. Verify `NativeStreamProcessor` heartbeat injection at frame boundaries
3. Check `handleProviderError` for correct error shape per surface
4. Verify `inFlightStreams` gauge increments/decrements correctly

When hot-swap fails:
1. Check fsnotify events (Write, Create, Remove, Rename)
2. Verify 2s debounce not causing double-reload
3. Check last-known-good restoration on corrupt file
4. Verify state preservation: cooldowns, RPM, in-flight

When auth fails:
1. Check `BEARER_TOKEN` is set (or `REQUIRE_AUTH=false`)
2. Verify `constantTimeCompare` with encoding
3. Check exact public path matching (no prefix matching)

---

## Git Workflow

```bash
# Before committing
go build ./...
go test ./internal/... -short

# For production release
go test ./... -v  # Full suite including simulation
```

---

## References

- **Normative Spec:** `/root/wrapper/WRAPPER_CONTRACT.md` (v3.2)
- **Python Reference:** `/root/wrapper/` (5 wrapper implementations)
- **Shared Modules:** `/root/wrapper/common/`
- **Test Gates:** §11 of WRAPPER_CONTRACT.md (7 gates)

---

## Sign-off

This contract is the **authoritative reference** for all work on `wrappers-go`. 
Any deviation from WRAPPER_CONTRACT.md must be documented here with rationale.

**Last Updated:** 2026-11-27  
**Audited Against:** WRAPPER_CONTRACT.md v3.2 (2026-11-15 final audit)  
**Next Review:** After streaming terminator fix deployed