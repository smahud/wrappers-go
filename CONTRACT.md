# WRAPPER_CONTRACT.md

## Contract Specification for wrappers-go

This document defines the binding contract that all provider implementations and the gateway must satisfy. Any deviation is a breaking change.

---

## §1 Standardized Structure

### 1.1 Monorepo Layout
All providers MUST reside in `internal/providers/<name>/` with:
- `provider.go` - Main implementation
- `types.go` - Provider-specific types (if any)
- `discovery.go` - Model/catalog discovery (optional)

### 1.2 Shared Modules (`internal/common/`)
MUST exist and be used by all providers:
- `cooldown.go` - `ShouldCooldownKey(key, err)` 
- `auth.go` - `AuthConfig`, `ValidateBearer()`
- `body_guard.go` - `BodyGuard{MaxBytes, AllowedContentTypes}`
- `retry.go` - `RetryPolicy{MaxAttempts, Backoff}`

### 1.3 Systemd Units (`deploy/systemd/`)
- `wrappers-go.service` - Main gateway
- `wrappers-go-dashboard.service` - Admin dashboard

### 1.4 Documentation
Per-provider README in `docs/providers/<name>.md`

### 1.5 Dashboard
Static HTML in `internal/dashboard/dashboard.html`

### 1.6 Config Schema
`internal/config/config.go` with `Config` struct and validation

### 1.7 Entry Points
- `cmd/wrappers/main.go` - Gateway
- `cmd/dashboard/main.go` - Dashboard

### 1.8 Go Module
`go.mod` with `github.com/smahud/wrappers-go`

### 1.9 CI Workflow
`.github/workflows/ci.yml` with parity guards

---

## §2 Required Surfaces (§2.1)

All providers MUST implement these HTTP endpoints:

| Surface | Endpoint | Method | Description |
|---------|----------|--------|-------------|
| Chat Completions | `/v1/chat/completions` | POST | OpenAI-compatible chat |
| Responses API | `/v1/responses` | POST | OpenAI Responses |
| Messages | `/v1/messages` | POST | Anthropic-compatible |
| Token Counting | `/v1/messages/count_tokens` | POST | Anthropic token counting |
| Models | `/v1/models` | GET | List available models |
| Capabilities | `/v1/capabilities` | GET | Provider capabilities |
| Health | `/health` | GET | Liveness probe |
| Ready | `/ready` | GET | Readiness probe |
| Metrics | `/metrics` | GET | Internal metrics |
| Prometheus | `/metrics/prom` | GET | Prometheus format |
| Model Status | `/metrics/model-status` | GET | Per-model health |
| Dashboard | `/dashboard` | GET | Admin UI |
| Version | `/version` | GET | Build info |
| Embeddings | `/v1/embeddings` | POST | Embeddings |
| API Tags | `/api/tags` | GET | Ollama-compatible |
| Images Gen | `/v1/images/generations` | POST | Image generation |
| Images Edit | `/v1/images/edits` | POST | Image editing |
| Images Var | `/v1/images/variations` | POST | Image variations |
| Rerank | `/v1/rerank` | POST | Reranking (NVIDIA) |
| Ranking | `/v1/ranking` | POST | Ranking (NVIDIA) |

---

## §3 Behavioral Invariants (§2.2)

### 3.1 Key Management
- **3.1.1** Single failed credential ≠ whole wrapper failure
- **3.1.2** All-key retry before returning client error
- **3.1.3** Per-key cooldown from shared `ShouldCooldownKey` helper
- **3.1.4** Exactly-once in-flight accounting (atomic counters)
- **3.1.5** Terminally complete translated streams (no partial)
- **3.1.6** No unstructured tool leakage in translations
- **3.1.7** Conversation continuity via `prev_response_id`
- **3.1.8** Transparent model choice (client sees wrapper model IDs)
- **3.1.9** SDK-shaped errors (OpenAI/Anthropic format)
- **3.1.10** Provider specifics behind adapter interface
- **3.1.11** Fail-closed authentication (invalid = 401)
- **3.1.12** Byte-safe token comparison (constant-time)
- **3.1.13** Public paths exact-matched (no prefix matching)
- **3.1.14** POST surfaces authenticated + rate-limited
- **3.1.15** Privileged APIs separate token (admin)
- **3.1.16** OPTIONS preflight no auth required
- **3.1.17** Least-effective-load key selection
- **3.1.18** 429 on exhaustion, not 503
- **3.1.19** Load shedding off by default
- **3.1.20** Graceful shutdown drains in-flight requests

---

## §4 Streaming Contract (§3)

### 4.1 Streaming Modes (22 modes × 3 surfaces = 66 combinations)

| Mode | Description | Chat | Responses | Messages |
|------|-------------|------|-----------|----------|
| normal | Standard streaming | ✓ | ✓ | ✓ |
| nospace | No space in JSON | ✓ | ✓ | ✓ |
| keepalive | Heartbeat comments | ✓ | ✓ | ✓ |
| crlf | CRLF line endings | ✓ | ✓ | ✓ |
| tools | Tool calls streaming | ✓ | ✓ | ✓ |
| reasoning | Reasoning tokens | ✓ | ✓ | ✓ |
| reasoning_only | Only reasoning | ✓ | ✓ | ✓ |
| nofinish | Missing finish_reason | ✓ | ✓ | ✓ |
| noterminator | Missing [DONE] | ✓ | ✓ | ✓ |
| midstream_error | Error mid-stream | ✓ | ✓ | ✓ |
| usage_after | Usage after [DONE] | ✓ | ✓ | ✓ |
| empty | Empty stream | ✓ | ✓ | ✓ |
| unicode | Unicode content | ✓ | ✓ | ✓ |
| slow | Slow streaming | ✓ | ✓ | ✓ |
| bigchunk | Large chunks | ✓ | ✓ | ✓ |
| bytesplit | Split in middle of char | ✓ | ✓ | ✓ |
| comments | SSE comments | ✓ | ✓ | ✓ |
| dupfinish | Duplicate [DONE] | ✓ | ✓ | ✓ |
| nullcontent | null content field | ✓ | ✓ | ✓ |
| emptychoices | Empty choices array | ✓ | ✓ | ✓ |
| toolnoid | Tool call without ID | ✓ | ✓ | ✓ |
| longtool | Very long tool call | ✓ | ✓ | ✓ |

### 4.2 Streaming Requirements
- **4.2.1** `[DONE]` terminator on normal streams
- **4.2.2** Heartbeat every 5s (configurable) on idle
- **4.2.3** Mid-stream errors surface as error frames, not fabricated success
- **4.2.4** No duplicate `[DONE]` frames
- **4.2.5** Byte-safe SSE parsing (no UTF-8 corruption)
- **4.2.6** Socket read timeout (default 300s)
- **4.2.7** Total timeout = none, per-read timeout enforced

---

## §4 Input Handling (§4)

| Check | Requirement |
|-------|-------------|
| 4.1 | Body size limit (10MB default) |
| 4.2 | Content-Type validation (application/json) |
| 4.3 | JSON parsing preserves unknown fields |
| 4.4 | Null values preserved in JSON |
| 4.5 | JSON precision preserved (no float64 loss) |
| 4.6 | Streaming request body handling |
| 4.7 | Request ID header propagation (X-Request-ID) |
| 4.8 | Model parameter validation |
| 4.9 | Required field validation (max_tokens for Messages) |
| 4.10 | Extra fields passed through to provider |

---

## §5 Resource Management (§6)

### 6.1 Credential Pool
- **6.1.1** Least-effective-load + round-robin selection
- **6.1.2** `record()` and `increment_in_flight()` separate
- **6.1.3** `is_blocked()` side-effect-free
- **6.1.4** Pool locks = `sync.Mutex` (no RWMutex)
- **6.1.5** Exhaustion → 429 not 503
- **6.1.6** Load shedding off by default
- **6.1.7** One shared `http.Client` per provider
- **6.1.8** Streaming: total timeout=none + socket read timeout

### 6.2 Response Store
- **6.2.1** Bounded entries (200 max)
- **6.2.2** Bounded bytes (32MB max)
- **6.2.3** Bounded TTL (1 hour max)
- **6.2.4** Tenant namespaced
- **6.2.5** Graceful shutdown drains in-flight
- **6.2.6** Background tasks in registry
- **6.2.7** Background tasks awaited on shutdown
- **6.2.8** Async off hot path
- **6.2.9** Unified SQLite (no in-memory fallback)
- **6.2.10** `ON CONFLICT` updates `expires_at`
- **6.2.11** `previous_response_id` tenant lookup
- **6.2.12** Prune on bounds exceeded

---

## §7 Shared Modules (§7)

All providers MUST use:
- `internal/common/cooldown.go` - `ShouldCooldownKey`
- `internal/common/auth.go` - `AuthConfig`
- `internal/common/body_guard.go` - `BodyGuard`
- `internal/common/retry.go` - `RetryPolicy`

No provider may shadow these helpers.

---

## §8 Cross-Wrapper Parity (§8)

### 8.1 Code Quality Guards (CI)
- **R04** No loop variable shadows function parameter
- **R08** No unguarded `choices[0]` indexing
- Sentinel heartbeat, not wait-for
- No wrapper shadows shared cooldown helper
- All providers use common `ShouldCooldownKey`
- All providers implement all-key retry
- All providers use same response store
- All providers use same auth config
- All providers use same body guard
- Parity CI guards in `.github/workflows/parity.yml`

---

## §9 Configuration & Hot Swap (§9)

### 9.1 Config Loading
- **9.1.1** `WRAPPER_ENV_FILE` deterministic path
- **9.1.2** `WRAPPER_SKIP_DOTENV` test isolation only

### 9.2 Hot Swap Operations
- **9.2.1** Add provider (zero downtime)
- **9.2.2** Remove provider (drain in-flight)
- **9.2.3** Replace provider (atomic swap)
- **9.2.4** Reorder providers
- **9.2.5** Zero providers (graceful degradation)

### 9.3 State Preservation
- **9.3.1** Cooldowns preserved across reload
- **9.3.2** RPM windows preserved
- **9.3.3** In-flight requests preserved

### 9.4 Robustness
- **9.4.1** Corrupt file → last known good
- **9.4.2** Watcher: in-place modification
- **9.4.3** Watcher: file create
- **9.4.4** Watcher: file rename
- **9.4.5** Watcher: file delete
- **9.4.6** Watchdog → polling fallback (5s)
- **9.4.7** Reload on service event loop
- **9.4.8** Reload bound ≤ 5s measured
- **9.4.9** Config validation on reload
- **9.4.10** Hot swap acceptance tests pass

---

## §10 Observability (§10)

| Metric | Requirement |
|--------|-------------|
| 10.1 | Metrics persist across restarts |
| 10.2 | Error counter increments (streaming too) |
| 10.3 | X-Request-ID on every response |
| 10.4 | X-Process-Time on every response |
| 10.5 | `/health`: key availability |
| 10.6 | `/health`: in-flight count |
| 10.7 | `/health`: version |
| 10.8 | `/metrics/prom` Prometheus format |
| 10.9 | Model outcomes per credential |
| 10.10 | Model outcomes off hot path |
| 10.11 | Structured logging (zap) |
| 10.12 | Trace IDs across requests |
| 10.13 | Provider health in `/health` |
| 10.14 | Key pool stats in `/metrics` |
| 10.15 | Streaming error counting |
| 10.16 | Midstream error surfacing |
| 10.17 | Response store metrics |
| 10.18 | Discovery metrics |
| 10.19 | Config reload metrics |
| 10.20 | Dashboard renders metrics |

---

## §11 Testing Gates (§11)

All changes MUST pass these gates:

| Gate | Description | Criteria |
|------|-------------|----------|
| 1 | Unit + Parity + Regression | All pass |
| 2 | Live Agent-Traffic E2E | 22 modes × 3 surfaces × 4 providers = 264 combos |
| 3 | SDK Compatibility | OpenAI SDK parses Responses output |
| 4 | COMPATIBILITY_LAYER E2E | Layer 1/2/3 across providers |
| 5 | Full Matrix Audit | 240 checks (contract compliance) |
| 6 | Soak Load Test | Leak, pool-starvation, degradation |
| 7 | Active Production Acceptance | PID pinned, hot swap, health checks |

### 11.1 Parity CI Guards
- **R04** No loop variable shadow
- **R08** No unguarded choices indexing

### 11.2 Simulation Test Pass Rate
- Minimum 98% pass rate across all combinations

---

## §12 Provider Implementation Checklist

Each provider MUST:

- [ ] Implement `Provider` interface fully
- [ ] Use `internal/common` helpers (cooldown, auth, body_guard, retry)
- [ ] Implement all 22 streaming modes
- [ ] Support all 3 surfaces (chat, responses, messages)
- [ ] Hot reload config without restart
- [ ] Preserve state on reload (cooldowns, RPM, in-flight)
- [ ] Export Prometheus metrics
- [ ] Pass all 7 testing gates
- [ ] Document in `docs/providers/<name>.md`
- [ ] Add parity CI guards

---

## §13 Versioning & Compatibility

- **Semantic Versioning** - MAJOR.MINOR.PATCH
- **Breaking Changes** - Require MAJOR bump
- **Contract Changes** - Require CONTRACT.md update
- **Backward Compatibility** - 1 minor version minimum

---

## §14 Compliance Verification

Run full compliance check:

```bash
# All tests
go test ./... -count=1

# Parity guards
go test ./tests/parity/... -v

# Full matrix audit (240 checks)
go test ./tests/... -run TestFullMatrixAudit -v

# Live E2E (264 combinations)
go test ./tests/e2e/... -v

# Soak test (5 min)
go test ./tests/soak/... -v -timeout 10m

# Production acceptance
go test ./tests/... -run TestActiveProductionAcceptance -v
```

**Pass Criteria**: All gates green, simulation pass rate ≥ 98%

---

*This contract is binding. All provider implementations and gateway changes MUST comply.*
