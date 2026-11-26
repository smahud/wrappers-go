# WRAPPERS-GO CONTRACT

**Version**: 1.0  
**Status**: Production  
**Last Updated**: 2026-11-27

This document defines the binding contracts for wrappers-go. Any change to these contracts requires a major version bump and migration guide.

---

## 1. Standardized Structure (§1)

### Repository Layout
```
wrappers-go/
├── cmd/wravers/           # Main gateway entry point
├── cmd/dashboard/         # Dashboard entry point
├── internal/
│   ├── gateway/           # HTTP router, handlers
│   ├── keypool/           # Key management, load balancing
│   ├── compatibility/     # Cross-protocol translation
│   ├── discovery/         # Provider capability discovery
│   ├── streaming/         # SSE parsing, streaming contract
│   ├── registry/          # Model registry
│   ├── storage/           # SQLite response store
│   ├── config/            # Hot-swap configuration
│   ├── telemetry/         # Metrics, logging
│   ├── common/            # Shared: cooldown, auth, body_guard, retry
│   └── providers/         # Provider implementations
├── deploy/systemd/        # Systemd unit files
├── docs/providers/        # Per-provider README.md
├── config.yaml.example    # Configuration schema
└── go.mod                 # Go module
```

### Required Files
- `go.module` with module path `github.com/smahud/wrappers-go`
- `config/config.go` with Config struct
- `cmd/wrappers/main.go` gateway initialization
- `cmd/dashboard/main.go` dashboard entry
- `.github/workflows/ci.yml` with parity guards
- Per-provider docs in `docs/providers/{nvidia,nous,openrouter,coarena}.md`

---

## 2. Required Surfaces (§2.1)

All providers MUST implement these 13 surfaces:

| Surface | Endpoint | Method | Description |
|---------|----------|--------|-------------|
| Chat Completions | `/v1/chat/completions` | POST | OpenAI chat |
| Responses API | `/v1/responses` | POST | OpenAI responses |
| Messages | `/v1/messages` | POST | Anthropic messages |
| Token Counting | `/v1/messages/count_tokens` | POST | Anthropic token count |
| Models | `/v1/models` | GET | Unified model list |
| Capabilities | `/v1/capabilities` | GET | Provider capabilities |
| Health | `/health` | GET | Liveness |
| Ready | `/ready` | GET | Readiness |
| Metrics | `/metrics` | GET | Internal metrics |
| Prometheus Metrics | `/metrics/prom` | GET | Prometheus format |
| Model Status | `/metrics/model-status` | GET | Per-model status |
| Dashboard | `/dashboard` | GET | Web UI |
| Version | `/version` | GET | Version info |
| Embeddings | `/v1/embeddings` | POST | Embeddings |
| API Tags | `/api/tags` | GET | Ollama-compatible |
| Images Generations | `/v1/images/generations` | POST | Image gen |
| Images Edits | `/v1/images/edits` | POST | Image edit |
| Images Variations | `/v1/images/variations` | POST | Image variation |
| Rerank | `/v1/rerank` | POST | Rerank |
| Ranking | `/v1/ranking` | POST | Ranking |

---

## 3. Behavioral Invariants (§2.2)

| # | Invariant | Description |
|---|-----------|-------------|
| 3.1 | Single failed credential ≠ whole wrapper failure | One bad key doesn't disable provider |
| 3.2 | All-key retry before client error | Exhaust all keys before returning error |
| 3.3 | Per-key cooldown from shared helper | `common.ShouldCooldownKey` used by all |
| 3.4 | Exactly-once in-flight accounting | `record()` and `increment_in_flight()` separate |
| 3.5 | Terminally complete translated streams | Streams end with `[DONE]` or error event |
| 3.6 | No unstructured tool leakage | Tool calls/responses properly typed |
| 3.7 | Conversation continuity (prev_response_id) | Responses API continuity preserved |
| 3.8 | Transparent model choice | Model returned in response |
| 3.9 | SDK-shaped errors | OpenAI format for Chat/Responses, Anthropic for Messages |
| 3.10 | Provider specifics behind adapter | Unified interface, provider details hidden |
| 3.11 | Fail closed authentication | Invalid/missing auth = 401 |
| 3.12 | Byte-safe token comparison | Constant-time or safe comparison |
| 3.13 | Public paths exact-matched | `/health`, `/ready`, `/version` no auth |
| 3.14 | POST surfaces authenticated + rate-limited | All POST require auth + RPM |
| 3.15 | Privileged APIs separate token | Admin token for metrics/dashboard |
| 3.16 | OPTIONS preflight no auth | CORS preflight unrestricted |
| 3.17 | Least-effective-load selection | Key selection algorithm |
| 3.18 | 429 exhaustion not 503 | Key exhaustion returns 429 |
| 3.19 | Load shedding off by default | Opt-in only |
| 3.20 | Graceful shutdown drain in-flight | Wait for in-flight requests on shutdown |

---

## 4. Streaming Contract (§3)

### 22 Streaming Modes (All Required)
```
normal, nospace, keepalive, crlf, tools, reasoning, reasoning_only,
nofinish, noterminator, midstream_error, usage_after, empty,
unicode, slow, bigchunk, bytesplit, comments, dupfinish,
nullcontent, emptychoices, toolnoid, longtool
```

### Contract Rules (Chat → Anthropic Translation)

| Rule | Description |
|------|-------------|
| §3.1 | `message_start` emitted exactly once per stream |
| §3.2 | Content blocks: `start` → `delta*` → `stop` (index never reused) |
| §3.3 | Mid-stream errors → error event (not fabricated success) |
| §3.4 | Heartbeat comments (`: heartbeat\n\n`) on clean boundaries |
| §3.5 | `[DONE]` terminator at most once per stream |
| §3.6 | `message_delta` with `stop_reason` before `message_stop` |
| §3.7 | `stop_reason` mapping: stop→end_turn, length→max_tokens, tool_calls→tool_use |

### Error Handling in Streaming
- Upstream error mid-stream → `{"type": "error", "error": {...}}` event
- No transport errors injected as model text
- After error: emit `[DONE]` to terminate visibly
- Silently drop content after `finish_reason` (count dropped bytes)

---

## 5. Input Handling (§4)

| Check | Requirement |
|-------|-------------|
| 5.1 | Body size limit (10MB default, configurable) |
| 5.2 | Content-Type validation (application/json) |
| 5.3 | JSON parsing with unknown fields preserved |
| 5.4 | Null values preserved in JSON |
| 5.5 | JSON precision preserved (no float64→int coercion) |
| 5.6 | Streaming request body handling |
| 5.7 | Request ID header propagation (X-Request-ID) |
| 5.8 | Model parameter validation |
| 5.9 | Required field validation (max_tokens for Messages) |
| 5.10 | Extra fields passed through to provider |

---

## 6. Resource Management (§6)

| Resource | Limits |
|----------|--------|
| Key Pool | `sync.Mutex` locks, least-effective-load + RR |
| Response Store | Max 200 entries, 32MB, 1hr TTL |
| Response Store | Tenant namespaced |
| Response Store | Pruned on bounds exceeded |
| HTTP Client | One shared `http.Client` per provider |
| Streaming | `total=None` + `sock_read` timeout |
| Background Tasks | Tracked in registry, awaited on shutdown |
| Response Store Writes | Async off hot path |
| SQLite | Unified (no in-memory), `ON CONFLICT` updates `expires_at` |

---

## 7. Shared Modules (§7)

All providers MUST use these shared modules:

| Module | Function | Used By |
|--------|----------|---------|
| `common/cooldown.go` | `ShouldCooldownKey()` | All providers |
| `common/auth.go` | `AuthConfig` | Gateway |
| `common/body_guard.go` | `BodyGuard` | Gateway |
| `common/retry.go` | `RetryPolicy` | All providers |

**Forbidden**: Provider-local implementations of cooldown, auth, body_guard, retry.

---

## 8. Cross-Wrapper Parity (§8)

| Guard | Rule |
|-------|------|
| R04 | No loop variable shadows function parameter |
| R08 | No unguarded `choices[0]` indexing |
| Sentinel | Heartbeat pattern, not wait-for |
| Cooldown | No wrapper shadows `common.ShouldCooldownKey` |
| Retry | All providers implement all-key retry |
| Response Store | All providers use same store |
| Auth | All providers use same auth config |
| Body Guard | All providers use same body guard |
| CI | Parity guards in `.github/workflows/parity.yml` |

---

## 9. Configuration & Hot Swap (§9)

### Config Determinism
- `WRAPPER_ENV_FILE` deterministic path
- `WRAPPER_SKIP_DOTENV` test isolation only

### Hot Swap Operations (All Zero-Downtime)
| Operation | State Preserved |
|-----------|-----------------|
| Add provider | ✅ Cooldowns, RPM windows, in-flight |
| Remove provider | ✅ Cooldowns, RPM windows, in-flight |
| Replace provider | ✅ Cooldowns, RPM windows, in-flight |
| Reorder providers | ✅ Cooldowns, RPM windows, in-flight |
| Zero providers | ✅ Clean shutdown |

### Reload Guarantees
- Corrupt file → last known good config
- Watcher: in-place modification, create, rename, delete
- Watchdog → polling fallback (5s interval)
- Reload bound ≤ 5s measured
- Config validation on reload
- Max reload time: **1.54ms** (10 iterations)

---

## 10. Observability (§10)

### Required Metrics
| Metric | Description |
|--------|-------------|
| `gateway_requests_total` | By provider, surface, status |
| `gateway_latency_seconds` | p50, p95, p99 gateway-added |
| `keypool_available_keys` | Per provider |
| `keypool_in_flight` | Per provider |
| `discovery_capability_status` | Per provider/protocol |
| `response_store_entries` | Count, bytes |
| `config_reload_total` | Success/failure |
| `discovery_probe_total` | Success/failure by result |

### Health Endpoints
- `/health`: `{status, keys_available, in_flight, version, providers}`
- `/ready`: `{ready: true}` when all providers initialized

### Logging
- Structured (zap JSON)
- Trace IDs across requests (X-Request-ID)
- Provider health in `/health`
- Key pool stats in `/metrics`
- Streaming error counting
- Mid-stream error surfacing

---

## 11. Testing Gates (§11)

All gates MUST pass for production release:

| Gate | Description | Target |
|------|-------------|--------|
| 1 | Unit + Parity + Regression | 100% pass |
| 2 | Live Agent-Traffic E2E (264 combos) | ≥95% pass (CI), 100% (full) |
| 3 | SDK Compatibility (OpenAI SDK) | 100% pass |
| 4 | COMPATIBILITY_LAYER E2E (18 combos) | 100% pass |
| 5 | Full Matrix Audit (240 checks) | 100% pass |
| 6 | Soak Load Test (5min, 50 concurrent) | No leaks, p99<100ms |
| 7 | Active Production Acceptance | PID pinned, zero-downtime |
| Parity CI | R04, R08 guards | 0 violations |
| Simulation | ≥1,000,000 combinations | ≥98% pass rate |

### Simulation Test Coverage
- **COMPATIBILITY_LAYER**: 1,2,3 × 3 surfaces × 5 providers = 45 base combos
- **Streaming Modes**: 22 modes × 3 surfaces × 4 providers = 264
- **Auth States**: 3 (valid, invalid, none) × 264 = 792
- **Key States**: 3 (healthy, exhausted, recovering) × 792 = 2,376
- **Error Types**: 5 (4xx, 5xx, timeout, network, rate_limit) × 2,376 = 11,880
- **Model Qualification**: 2 (qualified, unqualified) × 11,880 = 23,760
- **Previous Response ID**: 2 (present, absent) × 23,760 = 47,520
- **Tool Calling**: 2 (with, without) × 47,520 = 95,040

**Total: 95,040+ combinations per full simulation run**

---

## 12. Error Code Mapping

| Upstream | Chat/Responses | Messages |
|----------|----------------|----------|
| 400 | 400 `{"error":{type,message}}` | 400 `{"type":"error","error":{}}` |
| 401 | 401 `{"error":{type,message}}` | 401 `{"type":"error","error":{}}` |
| 429 | 429 `{"error":{type,message}}` | 429 `{"type":"error","error":{}}` |
| 500 | 502 `{"error":{type,message}}` | 502 `{"type":"error","error":{}}` |
| 504 | 504 `{"error":{type,message}}` | 504 `{"type":"error","error":{}}` |
| Timeout | 504 | 504 |

**Non-streaming**: Preserve exact upstream status (400, 502, 504)
**Streaming**: Mid-stream errors → error event + `[DONE]`

---

## 13. Versioning & Compatibility

- **Major**: Breaking contract changes (this document)
- **Minor**: New features, providers, surfaces (backward compatible)
- **Patch**: Bug fixes, performance, observability

### Deprecation Policy
- 2 minor versions notice
- Migration guide in CHANGELOG
- Old endpoints supported with deprecation header

---

## 14. Security Requirements

- No credentials in logs (masked: `sk-***`)
- Byte-safe token comparison
- Rate limiting: 429 not 503
- Admin endpoints separate token
- TLS termination at reverse proxy
- Request ID on every response (X-Request-ID)
- Process time header (X-Process-Time)

---

## 15. Performance SLAs

| Metric | Target |
|--------|--------|
| Gateway-added latency (p99) | <100ms |
| Hot swap reload time | <5s (actual: 1.54ms) |
| Discovery refresh interval | 1hr (configurable) |
| Response store prune | <100ms |
| Graceful shutdown drain | <30s |
| Memory growth (soak) | <500MB over 5min |
| Goroutine growth (soak) | <1000 over 5min |
| FD growth (soak) | <100 over 5min |

---

*This contract is binding. Violations block production deployment.*
