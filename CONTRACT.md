# WRAPPERS-GO CONTRACT

**Version:** 1.0 (2026-11-27)  
**Based on:** WRAPPER_CONTRACT.md v3.2 from `/root/wrapper`  
**Status:** Normative specification for wrappers-go Go implementation

---

## 1. Architecture Overview

wrappers-go is a Go reimplementation of the Python wrapper fleet (`/root/wrapper`), providing a unified HTTP gateway for multiple LLM providers with:

- **Protocol Translation:** OpenAI Chat ↔ Anthropic Messages ↔ OpenAI Responses
- **Multi-Provider Support:** NVIDIA NIM, Nous Research, OpenRouter, Blackbox (frozen), OpenCode (frozen)
- **Credential Management:** Per-provider key pools with cooldown, RPM limits, least-effective-load selection
- **Hot Configuration Reload:** ≤5s bound, fsnotify + polling fallback, corrupt-file recovery
- **Observability:** Prometheus metrics with disk persistence, structured logging

### Provider Status
| Provider | Status | Protocols |
|----------|--------|-----------|
| NVIDIA | Active | chat, responses, messages, embeddings, images, ranking, engines, events |
| Nous | Active | chat, responses, messages (native discovery) |
| OpenRouter | Active | chat, responses, messages, embeddings, images, catalog, keys, MCP |
| Blackbox | Frozen | chat, responses, messages (stub) |
| OpenCode | Frozen | chat, responses, messages (stub) |

**Frozen providers:** Do not modify, test, or deploy until explicit reactivation.

---

## 2. Required Surfaces (Per §2.1)

Every deployment MUST expose:

| Surface | Endpoint | Auth | Rate-Limited |
|---------|----------|------|--------------|
| OpenAI Chat Completions | `POST /v1/chat/completions` | ✅ | ✅ |
| OpenAI Responses | `POST /v1/responses` | ✅ | ✅ |
| Anthropic Messages | `POST /v1/messages` | ✅ | ✅ |
| Anthropic Token Counting | `POST /v1/messages/count_tokens` | ✅ | ✅ |
| Model Discovery | `GET /v1/models`, `GET /api/tags` | ❌ (public) | ✅ |
| Capabilities | `GET /v1/capabilities` | ❌ (public) | ✅ |
| Health / Readiness | `GET /health`, `GET /ready` | ❌ (public) | ✅ |
| Metrics | `GET /metrics`, `GET /metrics/prom`, `GET /metrics/model-status` | ✅ | ✅ |
| Dashboard | `GET /dashboard` | ❌ (public) | ✅ |
| Version | `GET /version` | ❌ (public) | ✅ |
| Embeddings | `POST /v1/embeddings` | ✅ | ✅ |

### Provider-Specific Extras (Permitted per §2.1)
- NVIDIA: `/v1/ranking`, `/v1/images/*`, `/v1/engines`, `/events`
- OpenRouter: `/catalog/*`, `/openrouter/keys/*`, `/mcp/*`

---

## 3. Authentication Contract (Per §5)

### 3.1 Dual-Credential Acceptance (MANDATORY)
```
✅ Authorization: Bearer <token>     → validated against BEARER_TOKEN
✅ x-api-key: <key>                  → validated against APIKeys list
```
Both evaluated **independently** — first valid credential wins.

### 3.2 Fail-Closed Default
- `REQUIRE_AUTH=true` (default) + no `BEARER_TOKEN` → **503 Service Unavailable**
- Opt-out: `REQUIRE_AUTH=false` or `DISABLE_AUTH=true`

### 3.3 Per-Request Token Re-Read
- Token read from `os.Getenv()` / config snapshot on **every request**
- Hot-reload and revocation take effect without restart

### 3.4 Constant-Time Comparison
- All token comparisons use `crypto/subtle.ConstantTimeCompare`
- Both operands encoded to bytes (UTF-8) before comparison

### 3.5 Public Paths (Exact Match + Method Gate)
| Path | Methods |
|------|---------|
| `/health` | GET |
| `/ready` | GET |
| `/version` | GET |
| `/metrics` | GET |
| `/metrics/prom` | GET |
| `/dashboard` | GET |
| `/api/tags` | GET |
| `/v1/models` | GET |
| `/v1/capabilities` | GET |
| `/*` | OPTIONS |

**No prefix matching** — `/v1/models` does NOT match `/v1/models-internal`

### 3.6 Privileged APIs
- `/admin/*` → requires `ADMIN_TOKEN`
- `/openrouter/keys/*` → requires `OPENROUTER_MANAGEMENT_TOKEN`
- **Never** share inference bypass

---

## 4. Configuration Schema

### Global Environment Variables
```bash
# Required
BEARER_TOKEN=              # Inference auth token
API_KEYS=                  # Comma-separated global API keys (x-api-key)

# Optional - Auth
REQUIRE_AUTH=true          # Fail-closed when true (default)
DISABLE_AUTH=false         # Explicit open mode
ADMIN_TOKEN=               # Admin API token
OPENROUTER_MANAGEMENT_TOKEN=  # OpenRouter key management

# Optional - Server
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=INFO             # DEBUG, INFO, WARN, ERROR
DATA_DIR=./data            # Persistence directory

# Optional - Timeouts
CONNECT_TIMEOUT_SEC=30
REQUEST_TIMEOUT_SEC=600
STREAM_SOCK_READ_TIMEOUT_SEC=300
SHUTDOWN_DRAIN_SEC=30

# Optional - Discovery
PROTOCOL_DISCOVERY_INTERVAL_SEC=3600
MODEL_DISCOVERY_INTERVAL_SEC=3600

# Optional - Rate Limiting
RATE_LIMIT_RPM=600
RATE_LIMIT_COOLDOWN_SEC=65

# Optional - Limits
MAX_REQUEST_BYTES=10485760    # 10MB
HEARTBEAT_INTERVAL_MS=5000

# Optional - Metrics
METRICS_ENABLED=true
METRICS_PERSIST_SEC=60

# Optional - Response Store
RESPONSES_STORE_MAX_ENTRIES=200
RESPONSES_STORE_MAX_BYTES=33554432
RESPONSES_STORE_TTL_SEC=3600

# Optional - Compatibility
COMPATIBILITY_LAYER=1        # 1=OpenAI, 2=Anthropic, 3=Auto
COMPATIBILITY_PROBE_TTL_SEC=300

# Optional - Load Shedding
LOAD_SHEDDING_ENABLED=false
INFLIGHT_SOFT_CAP=1000

# Optional - Hot Reload
WRAPPER_SKIP_DOTENV=false    # Test isolation only
WRAPPER_ENV_FILE=            # Explicit .env path
```

### Provider-Specific (Prefix: NVIDIA_, NOUS_, OPENROUTER_, COARENA_, BLACKBOX_, OPENCODE_)
```bash
{PREFIX}_ENABLED=false
{PREFIX}_BASE_URL=
{PREFIX}_API_KEY=            # Base key
{PREFIX}_API_KEY_1=          # Additional keys (up to 20)
{PREFIX}_SOFT_LIMIT_RPM=30
{PREFIX}_HARD_LIMIT_RPM=40
{PREFIX}_KEY_COOLDOWN_MAX_SEC=300
{PREFIX}_FREE_ONLY=false
{PREFIX}_FREE_MODEL_ALLOWLIST=
{PREFIX}_DYNAMIC_ALIAS_TARGET=
{PREFIX}_COMPATIBILITY_LAYER=1
{PREFIX}_COMPATIBILITY_PROBE_TTL_SEC=300
{PREFIX}_STREAM_IDLE_TIMEOUT_SEC=30
{PREFIX}_STREAM_BUFFER_SIZE=32768
{PREFIX}_STREAM_MAX_SIZE=10485760
{PREFIX}_LOAD_SHEDDING_ENABLED=false
```

**Provider-Specific:**
- NVIDIA: `NVIDIA_STREAM_USAGE_TELEMETRY`, `NVIDIA_STREAM_SOCK_READ_TIMEOUT_SEC=600`
- OpenRouter: `OPENROUTER_MANAGEMENT_TOKEN` (falls back to global)
- Coarena: `COARENA_CONCURRENCY_LIMIT=2`, `COARENA_STREAM_HEARTBEAT_INTERVAL`

---

## 5. Behavioral Invariants (Per §2.2)

1. **Single failed credential ≠ whole-wrapper failure** — Key pool tries all available keys
2. **All-key retry before client error** — Retriable: 401,402,403,408,409,429,5xx
3. **Per-key cooldown** — Only for retriable errors; **model-capacity errors MUST NOT cool credential**
4. **Exactly-once in-flight accounting** — Reserved on acquire, released on completion/exception/disconnect
5. **Terminally complete translated streams** — One `[DONE]` / `message_stop` / `response.completed`
6. **No unstructured tool leakage** — Structured tool calls only
7. **Conversation continuity** — `previous_response_id` preserves tool_calls context, tenant-namespaced
8. **Transparent model choice** — No silent substitution; aliases are operator-bound
9. **SDK-shaped errors** — OpenAI format on OpenAI surfaces, Anthropic on Messages
10. **Provider specifics behind adapter boundary** — Internal details never leak

---

## 6. Streaming Contract (Per §3)

### 6.1 Upstream SSE Parsing
- `data:` with/without space both parse
- Bare `data:` = keep-alive, NOT end-of-stream
- CRLF (`\r\n`) normalized before splitting
- `id:`, `retry:`, `:` (comments) tolerated
- Failed JSON parse → logged + dropped, never synthesized
- `"choices": []` handled without `IndexError`
- Trailing partial frame flushed

### 6.2 Anthropic SSE Emission
- Exactly one `message_start` + `message_stop`
- Every `content_block_start` matched by `content_block_stop` same index
- Parallel tool blocks stay open concurrently
- `tool_use` blocks carry non-empty `name`
- Reassembled `input_json_delta` = valid JSON per tool
- `stop_reason` maps strictly: `stop→end_turn`, `length→max_tokens`, `tool_calls→tool_use`, `content_filter→refusal`

### 6.3 Error Transparency
- Upstream failure → Anthropic `error` event / Responses `response.failed`
- Transport errors never injected as model text
- Content after `finish_reason` dropped and counted

### 6.4 Heartbeats
- `: heartbeat` comments during upstream idle gaps
- Sentinel-task pattern for idle detection (no `asyncio.wait_for`)
- Injected only at clean line boundary
- Real upstream errors terminate visibly

### 6.5 Terminators & Cleanup
- `data: [DONE]` emitted at most once
- No yields after `GeneratorExit`/`CancelledError`
- Upstream generators closed deterministically (`aclose()`)

---

## 7. Key Pool Contract

### Selection Algorithm: Least-Effective-Load + Round-Robin Tie-Break
```go
// 1. Filter available keys (not blocked, not cooling, not over soft cap)
// 2. Select key with minimum in-flight count
// 3. Round-robin among equal-minimum candidates
```

### Key States
| State | Transitions |
|-------|-------------|
| `Available` | → `InFlight` on acquire |
| `InFlight` | → `Available` on success; → `Cooldown` on retriable error |
| `Cooldown` | → `Available` after cooldown expires |
| `HardBlocked` | Terminal (manual intervention) |

### RPM Enforcement
- Sliding 1-minute window per key
- `HardLimitRPM` enforced per credential
- Soft limit (`SoftLimitRPM`) used for load shedding

### Cooldown Policy (Per `common/cooldown.go`)
```go
Retriable: 401,402,403,408,409,429,500,501,502,503,504
Non-Retriable: 400,404,405,413,415,422
Model-Capacity (NO COOLDOWN): model_capacity, capacity_exceeded, model_overloaded, quota_exceeded, rate_limit_exceeded, too_many_requests
```

---

## 8. Response Store Contract (previous_response_id)

### Bounds (Per §6.3)
| Limit | Default | Config |
|-------|---------|--------|
| Max Entries | 200 | `RESPONSES_STORE_MAX_ENTRIES` |
| Max Bytes | 32MB | `RESPONSES_STORE_MAX_BYTES` |
| TTL | 1 hour | `RESPONSES_STORE_TTL_SEC` |

### Tenant Isolation
- All entries scoped by `tenant` (derived from auth principal)
- Cross-tenant access impossible

### Operations
- `Store(tenant, provider, model, responseID, response)` — async off hot path
- `Get(tenant, responseID)` → response or nil
- `Delete(tenant, responseID)` — cleanup
- Hourly cleanup of expired entries

---

## 9. Hot Reload Contract (Per §9.3)

### Trigger Mechanisms
1. **fsnotify** — Write, Create, Remove, Rename (atomic rename support)
2. **Watchdog** — 30s no events → stat-based polling check
3. **Fallback** — 5s interval polling if fsnotify fails

### Debounce & Bound
- 2s debounce on file events
- **Measured reload bound ≤ 5s** (config load + validation + gateway apply)
- Service event loop processes (not watcher thread)

### Corrupt File Handling
- Validation failure → restore last known good config
- Visible warning log: "Restoring last known good configuration"

### Restart-Only Fields (Require Full Restart)
- `HOST`, `PORT`, `DATA_DIR`, `LOG_LEVEL`
- Provider `BASE_URL` changes invalidate discovery cache

---

## 10. Metrics Contract (Per §10)

### Persisted Counters (Survive Restart)
- `gateway_requests_total` — by provider, surface, method, status
- `gateway_errors_total` — by provider, surface, type
- `gateway_model_outcomes_total` — by provider, model, credential_hash, outcome
- `gateway_streaming_bytes_total` — by provider, path

### Gauges (Point-in-Time)
- `gateway_inflight_streams` — by provider
- `gateway_key_pool_size` — by provider, status

### Histograms
- `gateway_request_duration_seconds` — by provider, surface
- `gateway_streaming_duration_seconds` — by provider, path

### Persistence
- Interval: `METRICS_PERSIST_SEC` (default 60s)
- Atomic write: temp file + rename
- Startup: load snapshot → continue counters from persisted values

---

## 11. Compatibility Layer (Per §9.2)

| Layer | Value | Behavior |
|-------|-------|----------|
| OpenAI | 1 | Native OpenAI Chat/Responses |
| Anthropic | 2 | Native Anthropic Messages |
| Auto | 3 | Auto-detect from client headers |

### Translation Matrix
| From \ To | Chat | Responses | Messages |
|-----------|------|-----------|----------|
| **Chat** | Native | chat_to_responses | chat_to_messages |
| **Responses** | responses_to_chat | Native | responses_to_messages |
| **Messages** | messages_to_chat | messages_to_responses | Native |

### Probe & Cache
- Per-credential capability probing
- `COMPATIBILITY_PROBE_TTL_SEC` (default 300s) cache TTL
- Plan cache keyed by provider, clientProtocol, model, credentialHash
- Config change → targeted invalidation

---

## 12. Error Envelope Shapes

### OpenAI Surfaces (Chat, Responses, Embeddings, Images, Models)
```json
{
  "error": {
    "type": "upstream_error|rate_limit_exceeded|invalid_request|...",
    "message": "Human-readable description"
  }
}
```

### Anthropic Surfaces (Messages, Count Tokens)
```json
{
  "type": "error",
  "error": {
    "type": "api_error|rate_limit_error|invalid_request_error|...",
    "message": "Human-readable description"
  }
}
```

### Status Code Preservation
Upstream status codes mapped faithfully:
- 400→400, 401→401, 403→403, 404→404, 408→408, 429→429
- 500→502, 502→502, 503→503, 504→504
- Model capacity → 503

---

## 13. Testing Requirements

### Unit Tests (Per Package)
- `config` — Load, validate, hot reload, corrupt file, env precedence
- `keypool` — Acquire/release, cooldown, RPM, selector, hot swap
- `storage` — CRUD, bounds, TTL, tenant isolation, concurrency
- `compatibility` — All translation pairs, streaming state machines
- `discovery` — Plan compilation, evidence persistence, cache invalidation

### Integration Tests
- Active production acceptance (live upstream smoke)
- Hot-swap acceptance (config reload under load)
- Parity tests (Python vs Go behavior match)

### Simulation Target
- **1,000,000+ combinations** across providers, protocols, auth, stream modes, key counts, error types, config states

---

## 14. Deployment Checklist

- [ ] `BEARER_TOKEN` configured (or `REQUIRE_AUTH=false`)
- [ ] `API_KEYS` configured for x-api-key clients
- [ ] Provider `API_KEY`/`API_KEY_N` populated for enabled providers
- [ ] `DATA_DIR` writable, SQLite compatible
- [ ] `METRICS_ENABLED=true` with persistent volume for `metrics.prom.json`
- [ ] `ADMIN_TOKEN` set if admin endpoints needed
- [ ] `OPENROUTER_MANAGEMENT_TOKEN` set if key management needed
- [ ] Health/readiness endpoints accessible to orchestrator
- [ ] Rate limits (`RATE_LIMIT_RPM`, provider `*_RPM`) tuned for traffic
- [ ] Log level appropriate for environment

---

## 15. Patch / Fix / Upgrade Guidelines

### For Contributors
1. **Read this CONTRACT.md first** — All changes must satisfy these requirements
2. **Run full test suite:** `go test ./... -count=1`
3. **Verify auth compliance:** Any middleware change must pass dual-credential test
4. **Check streaming:** SSE parsing/emission must follow §3 exactly
5. **Update docs:** README.md and this CONTRACT.md for behavioral changes

### Versioning
- Contract version in header
- Breaking changes require contract version bump
- Python wrapper fleet parity maintained via `/root/wrapper/WRAPPER_CONTRACT.md`

### Common Pitfalls to Avoid
| Pitfall | Contract Reference |
|---------|-------------------|
| Prefix-matching public paths | §5.5 — Use exact match only |
| Forgetting to re-read token per request | §5.2 — Use `config.Snapshot()` |
| String comparison without encoding | §5.3 — `ConstantTimeCompare` encodes to bytes |
| Cooling key on model capacity error | §2.2.3 — `common/cooldown.go` excludes capacity |
| Synthesizing `[DONE]` unconditionally | §3.5 — Emit at most once |
| Not closing upstream generators | §3.5 — Deterministic `aclose()` |
| Mixing error envelope shapes | §12 — Per-surface format |

---

## 16. Reference Implementations

| Component | Go File | Python Reference |
|-----------|---------|------------------|
| Auth | `internal/common/auth.go` | `common/auth.py` |
| Key Pool | `internal/keypool/pool.go` | `common/key_pool.py` |
| Response Store | `internal/storage/responsestore.go` | `common/response_store.py` |
| Metrics | `internal/telemetry/telemetry.go` | `common/metrics.py` |
| Body Guard | `internal/common/body_guard.go` | `common/body_guard.py` |
| Retry/Cooldown | `internal/common/retry.go`, `cooldown.go` | `common/translations.py` |
| Streaming | `internal/streaming/*.go` | `common/sse.py` |
| Translation | `internal/compatibility/translator.go` | `src/translator.py` |

---

**End of Contract**