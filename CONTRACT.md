# wrappers-go CONTRACT.md

> **Implementation Contract** — Authoritative specification for API behavior, streaming protocol, error handling, and operational guarantees.

**Version:** 1.0  
**Status:** Production Ready (with documented gaps)  
**Last Updated:** 2026-11-27

---

## Table of Contents

1. [Architecture Overview](#architecture-overview)
2. [API Surface Contracts](#api-surface-contracts)
3. [Streaming Contract (SSE)](#streaming-contract-sse)
4. [Error Code Taxonomy](#error-code-taxonomy)
5. [Authentication & Authorization](#authentication--authorization)
6. [Rate Limiting](#rate-limiting)
7. [Key Pool Guarantees](#key-pool-guarantees)
8. [Protocol Discovery](#protocol-discovery)
9. [Response Store](#response-store)
10. [Hot Reload](#hot-reload)
11. [Graceful Shutdown](#graceful-shutdown)
12. [Observability](#observability)
13. [Compatibility Layer](#compatibility-layer)
14. [Known Gaps & Deviations](#known-gaps--deviations)

---

## Architecture Overview

```
┌─────────────┐     ┌──────────────────┐     ┌─────────────────┐
│   Client    │────▶│  wrappers-go     │────▶│  Upstream       │
│             │     │  Gateway         │     │  Providers      │
└─────────────┘     └──────────────────┘     └─────────────────┘
                           │
                    ┌──────┴──────┐
                    ▼             ▼
              ┌───────────┐ ┌───────────┐
              │ Key Pool  │ │ Discovery │
              │ Manager   │ │ Manager   │
              └───────────┘ └───────────┘
                    │             │
                    ▼             ▼
              ┌───────────┐ ┌───────────┐
              │  Response │ │  Metrics  │
              │   Store   │ │ Persistence│
              └───────────┘ └───────────┘
```

**Core Principles:**
- **Fail closed** — No auth config = service unavailable
- **Explicit over implicit** — No wildcard path matching
- **Observe don't mutate** — Side-effect-free predicates for selection
- **Bounded resources** — All stores have max entries/bytes/TTL
- **Enterprise observability** — Structured logs, Prometheus, health endpoints

---

## API Surface Contracts

### Chat Completions (`/v1/chat/completions`)

**Request:**
```json
{
  "model": "wrapper-nvidia/nemotron-3-ultra",
  "messages": [{"role": "user", "content": "Hello"}],
  "temperature": 0.7,
  "max_tokens": 1024,
  "stream": false,
  "tools": [{"type": "function", "function": {"name": "tool", "arguments": "{}"}}],
  "tool_choice": "auto"
}
```

**Response (non-streaming):**
```json
{
  "id": "chatcmpl-abc123",
  "object": "chat.completion",
  "created": 1699999999,
  "model": "nemotron-3-ultra",
  "choices": [{
    "index": 0,
    "message": {"role": "assistant", "content": "Hi there!"},
    "finish_reason": "stop"
  }],
  "usage": {"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30}
}
```

**Response (streaming):** See [Streaming Contract](#streaming-contract-sse)

**Model Format:** `wrapper-<provider>/<model-id>` (e.g., `wrapper-nvidia/nemotron-3-ultra`)

### Responses (`/v1/responses`)

**Request:**
```json
{
  "model": "wrapper-nous/hermes-3-llama-3.1-405b",
  "input": [{"type": "message", "role": "user", "content": "Hello"}],
  "instructions": "Be helpful",
  "temperature": 0.7,
  "max_output_tokens": 1024,
  "stream": false,
  "previous_response_id": "resp-xyz789",
  "tools": [{"type": "function", "function": {"name": "tool"}}]
}
```

**Response:**
```json
{
  "id": "resp-abc123",
  "object": "response",
  "created_at": 1699999999,
  "model": "hermes-3-llama-3.1-405b",
  "output": [{"type": "message", "role": "assistant", "content": "Hi!"}],
  "usage": {"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30},
  "status": "completed"
}
```

**Previous Response ID:** Stored in Response Store (SQLite), per-tenant, bounded (200 entries, 32MB, 1hr TTL)

### Messages (`/v1/messages`)

**Request:**
```json
{
  "model": "wrapper-openrouter/claude-3-5-sonnet",
  "messages": [{"role": "user", "content": "Hello"}],
  "system": "You are helpful",
  "max_tokens": 1024,
  "temperature": 0.7,
  "stream": false,
  "tools": [{"name": "tool", "description": "Tool", "input_schema": {"type": "object"}}]
}
```

**Response:**
```json
{
  "id": "msg-abc123",
  "type": "message",
  "role": "assistant",
  "content": [{"type": "text", "text": "Hi there!"}],
  "model": "claude-3-5-sonnet",
  "stop_reason": "end_turn",
  "usage": {"input_tokens": 10, "output_tokens": 20}
}
```

### Embeddings (`/v1/embeddings`)

NVIDIA and OpenRouter only.

### Rerank (`/v1/rerank`)

NVIDIA NeMo Retriever only.

### Images (`/v1/images/*`)

NVIDIA and OpenRouter only.

---

## Streaming Contract (SSE)

### General Rules

1. **Content-Type:** `text/event-stream`
2. **Headers:** `Cache-Control: no-cache`, `Connection: keep-alive`, `X-Accel-Buffering: no`
3. **Frame Format:** `data: <json>\n\n` (double newline terminates frame)
4. **Termination:** `data: [DONE]\n\n` (required for normal completion)
5. **Error in Stream:** 200 OK with error frame: `data: {"error": {"type": "...", "message": "..."}}\n\n`

### 22 Streaming Modes (All Must Pass)

| Mode | Description | Contract Requirement |
|------|-------------|---------------------|
| `normal` | Standard frames | Emit `[DONE]` |
| `nospace` | `data:{...}` no space | Parse without space after colon |
| `keepalive` | Empty `data:\n\n` frames | Ignore keepalive frames |
| `crlf` | `\r\n\r\n` line endings | Parse CRLF as frame delimiter |
| `tools` | Tool call streaming | Emit tool call deltas |
| `reasoning` | Reasoning content blocks | Parse `reasoning` type in delta |
| `reasoning_only` | Only reasoning, no text | Handle reasoning-only streams |
| `nofinish` | Missing finish_reason | Still emit `[DONE]` |
| `noterminator` | Missing trailing newline | Parse without final `\n\n` |
| `midstream_error` | Error after data frames | Surface error, no fabricated success |
| `usage_after` | Usage in final frame | Parse usage after `[DONE]` |
| `empty` | Only `[DONE]` | Handle empty response |
| `unicode` | Unicode/emoji content | Preserve UTF-8 |
| `slow` | 50ms between frames | Handle slow streams |
| `bigchunk` | 100KB single frame | Handle large frames |
| `bytesplit` | Byte-by-byte delivery | Reassemble fragmented frames |
| `comments` | `: comment\n\n` frames | Ignore comment lines |
| `dupfinish` | Multiple `[DONE]` | Emit only first `[DONE]` |
| `nullcontent` | `content: null` in delta | Treat as empty string |
| `emptychoices` | Empty choices array | Handle without IndexError |
| `toolnoid` | Tool calls without ID | Generate ID if missing |
| `longtool` | 5000+ char tool args | Handle chunked tool arguments |

### Streaming Error Handling

| Upstream Error | Gateway Behavior |
|----------------|------------------|
| 4xx during stream | 200 OK + error frame in stream |
| 5xx during stream | 200 OK + error frame in stream |
| Timeout during stream | 200 OK + error frame in stream |
| Mid-stream error | 200 OK + error frame in stream |
| Connection reset | Close stream, no `[DONE]` |

**Never:**
- Fabricate success after error
- Return 5xx for upstream stream errors
- Omit `[DONE]` for normal completion (except `noterminator` mode)

---

## Error Code Taxonomy

### Standard HTTP Status Codes

| Code | Meaning | When Returned |
|------|---------|---------------|
| 200 | OK | Successful request |
| 400 | Bad Request | Invalid JSON, non-object body, missing fields |
| 401 | Unauthorized | Missing/invalid Bearer token |
| 403 | Forbidden | Admin/Management token required |
| 404 | Not Found | Model not found, response not found |
| 413 | Payload Too Large | Request > `MAX_REQUEST_BYTES` (default 10MB) |
| 415 | Unsupported Media Type | Content-Type not `application/json` |
| 422 | Unprocessable Entity | Validation error (model qualification) |
| 429 | Too Many Requests | Rate limit exceeded (gateway or key pool) |
| 500 | Internal Server Error | Unexpected gateway error |
| 502 | Bad Gateway | Upstream 5xx (non-streaming) |
| 503 | Service Unavailable | No keys available, auth not configured |
| 504 | Gateway Timeout | Upstream timeout (non-streaming) |

### Error Response Shape

All errors return:
```json
{
  "error": {
    "type": "error_type",
    "message": "Human-readable message"
  }
}
```

### Error Types

| Type | HTTP Status | Description |
|------|-------------|-------------|
| `invalid_request` | 400 | Malformed request |
| `invalid_json` | 400 | JSON parse error or not an object |
| `invalid_content_type` | 415 | Content-Type not application/json |
| `body_too_large` | 413 | Request exceeds MAX_REQUEST_BYTES |
| `missing_credentials` | 401 | No Authorization or x-api-key header |
| `invalid_token` | 401 | Bearer token mismatch |
| `invalid_api_key` | 401 | x-api-key not in allowed list |
| `rate_limit_exceeded` | 429 | Gateway RPM limit |
| `no_keys_available` | 503 | Key pool exhausted |
| `key_rate_limited` | 429 | Individual key RPM limit |
| `model_not_found` | 404 | Model not in registry/discovery |
| `model_not_qualified` | 422 | Model doesn't support requested surface |
| `not_supported` | 501 | Provider doesn't support operation |
| `upstream_error` | 502/504 | Upstream 5xx/timeout (non-stream) |
| `api_error` | 200 (stream) | Upstream error in stream |
| `timeout_error` | 200 (stream) | Upstream timeout in stream |

---

## Authentication & Authorization

### Fail-Closed Policy

- No `BEARER_TOKEN` + `REQUIRE_AUTH=true` → **503 Service Unavailable**
- Empty token → **401 Unauthorized**
- Invalid token → **401 Unauthorized**

### Token Sources (Priority)

1. `Authorization: Bearer <token>`
2. `x-api-key: <token>`

### Token Validation

- **Constant-time comparison** via `hmac.Equal` (timing attack resistant)
- **Tenant extraction:** HMAC-SHA256(token, "wrappers-go-tenant-salt")[:16]

### Public Paths (Exact Match Only)

| Method | Paths |
|--------|-------|
| GET | `/health`, `/ready`, `/version`, `/v1/models`, `/api/tags`, `/v1/capabilities`, `/metrics`, `/metrics/prom` |
| OPTIONS | `/*` (CORS preflight) |

### Admin Token

- Separate `ADMIN_TOKEN` for `/admin/*` endpoints
- Constant-time comparison
- Required for config reload, key management, discovery refresh

### OpenRouter Management Token

- `OPENROUTER_MANAGEMENT_TOKEN` (falls back to `BEARER_TOKEN`)
- Required for `/openrouter/keys/*` endpoints

---

## Rate Limiting

### Gateway-Level (Per IP)

- **Algorithm:** Token bucket with cooldown
- **Config:** `RATE_LIMIT_RPM` (default 600), `RATE_LIMIT_COOLDOWN_SEC` (default 65)
- **Headers:** `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `Retry-After`
- **Scope:** Per client IP, all authenticated endpoints

### Key Pool-Level (Per Key)

- **Hard Limit:** `*_HARD_LIMIT_RPM` — hard RPM ceiling
- **Soft Limit:** `*_SOFT_LIMIT_RPM` — load shedding threshold
- **Window:** Sliding 1-minute window
- **Cooldown:** Base 5s, exponential on retriable errors

### Load Shedding

- **Enabled:** `LOAD_SHEDDING_ENABLED=true` + `INFLIGHT_SOFT_CAP`
- **Behavior:** Reject new requests when in-flight > soft cap
- **Response:** 503 with `error.type: "load_shedding"`

---

## Key Pool Guarantees

### Selection Algorithm

1. **Filter:** Available keys (not blocked, not cooling, not over soft cap)
2. **Score:** Minimum in-flight requests
3. **Tie-break:** Round-robin among minimum

### State Machine

```
Available → InFlight → Available (success)
                    → Cooldown (retriable error)
                    → HardBlocked (non-retriable auth error)
```

### Cooldown Policy

**Retriable Errors (trigger cooldown):**
- 401, 402, 403, 408, 409, 429
- 500, 501, 502, 503, 504

**NEVER Cooldown (model capacity):**
- `model_capacity`, `capacity_exceeded`, `model_overloaded`
- `insufficient_capacity`, `model_unavailable`, `no_capacity`
- `quota_exceeded`, `rate_limit_exceeded`, `too_many_requests`

### Deduplication

- Keys deduplicated by HMAC hash on pool creation and hot reload
- State preserved for existing keys on reload

---

## Protocol Discovery

### Evidence Sources (Priority)

1. **Probe** (definitive) — Active HTTP request to endpoint
2. **Catalog** (0.85 confidence) — Provider model list
3. **Config** (0.70 confidence) — Static provider config
4. **Cache** (varies) — Persisted evidence

### Evidence TTL

- Default: 2 hours (`EvidenceTTL`)
- Expired evidence → `CapabilityUnknown`

### Route Plan Compilation

**Priority:**
1. Native (same protocol) if supported
2. Special fallback: Responses→Chat ONLY for 404/405/501
3. Special fallback: Messages→Chat ONLY for 404/405/501
4. Translation to any supported upstream protocol

### Invalidation Triggers

| Config Change | Invalidation Scope |
|---------------|-------------------|
| Provider BaseURL | All capabilities + plans for provider |
| API Keys | Credential-specific capabilities |
| Enabled status | All capabilities + plans for provider |
| CompatibilityLayer | All capabilities + plans for provider |
| CompatibilityProbeTTLSec | All capabilities + plans for provider |

### Persistence

- SQLite: `data/discovery.db`
- Evidence records with generation numbers
- Plan cache with atomic generation publish
- Survives restarts, loads on startup

---

## Response Store

### Schema

```sql
CREATE TABLE responses (
  id TEXT PRIMARY KEY,
  tenant TEXT NOT NULL,
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  response TEXT NOT NULL,  -- JSON
  created_at INTEGER NOT NULL,  -- Unix timestamp
  expires_at INTEGER NOT NULL,
  size_bytes INTEGER NOT NULL
);
```

### Bounds (Configurable)

| Limit | Default | Config |
|-------|---------|--------|
| Max Entries | 200 | `RESPONSES_STORE_MAX_ENTRIES` |
| Max Bytes | 32MB | `RESPONSES_STORE_MAX_BYTES` |
| TTL | 1 hour | `RESPONSES_STORE_TTL_SEC` |

### Operations

| Operation | Behavior |
|-----------|----------|
| `Store` | Upsert (ON CONFLICT), checks bounds first |
| `Get` | Returns nil if expired or not found |
| `Delete` | Removes entry, decrements counters |
| `Cleanup` | Hourly, removes expired entries |

### Concurrency

- Max 5 open connections (`SetMaxOpenConns(5)`)
- Mutex-protected counters
- Context-aware operations

---

## Hot Reload

### Trigger

- `.env` file modification (fsnotify: Write, Create, Remove, Rename)
- 2s debounce
- 30s watchdog → 5s polling fallback

### Process

```
Event → Debounce → Signal Channel → Service Loop (500ms tick)
    → Load new config
    → Validate
    → OnConfigReloadSignal (non-blocking)
    → ProcessPendingReload
    → Apply: providers, key pools, discovery, response store
    → Atomic swap (≤5s bound measured)
```

### Guarantees

- **Measured reload bound:** ≤5s (logged if exceeded)
- **Corrupt file:** Restore last known good, visible warning
- **Atomic swap:** All config fields swapped under single mutex
- **State preservation:** Logger, reload channel, last known good

### Manual Trigger

```bash
curl -X POST http://localhost:9900/admin/config/reload \
  -H "Authorization: Bearer <ADMIN_TOKEN>"
```

---

## Graceful Shutdown

### Specification (§6.4, B-34)

> "Graceful shutdown drains in-flight requests (SHUTDOWN_DRAIN_SEC)"

### Implementation

```go
// Config
SHUTDOWN_DRAIN_SEC=30  // Default 30 seconds

// Signal handling
signal.Notify(sigCh, SIGINT, SIGTERM)

// Shutdown sequence
1. logger.Info("Shutdown signal received, draining...")
2. cancel()  // Cancel background tasks (discovery, etc.)
3. shutdownCtx, _ := context.WithTimeout(context.Background(), cfg.ShutdownDrain)
4. server.Shutdown(shutdownCtx)  // Stop accepting, wait for active
5. gw.WaitForDrain(shutdownCtx)  // Wait for in-flight + background
6. logger.Info("Graceful shutdown complete")
```

### WaitForDrain Contract

```go
func (g *Gateway) WaitForDrain(ctx context.Context) error {
    // 1. Signal background tasks to stop (taskCancel)
    // 2. Wait for drainWG (all in-flight request handlers)
    // 3. Wait for taskRegistry (background goroutines)
    // 4. Return nil if done, ctx.Err() if timeout
}
```

### Current Gaps (See Audit Report)

| Gap | Severity | Impact |
|-----|----------|--------|
| New requests accepted during drain | HIGH | Requests start after SIGTERM |
| No upstream cancellation | HIGH | Upstream requests continue |
| Streaming not aborted | HIGH | SSE streams run to completion |
| Shared timeout (shutdown + drain) | MEDIUM | Server shutdown eats drain budget |
| No draining health state | MEDIUM | `/ready` doesn't indicate draining |

### Recommended Fixes

See [AUDIT_GRACEFUL_SHUTDOWN_REPORT.md](AUDIT_GRACEFUL_SHUTDOWN_REPORT.md#recommended-fixes-priority-order)

---

## Observability

### Structured Logging (zap)

- **Level:** `LOG_LEVEL` (DEBUG/INFO/WARN/ERROR)
- **Format:** JSON
- **Fields:** request_id, provider, surface, model, latency_ms, status, in_flight

### Prometheus Metrics

| Metric | Type | Description |
|--------|------|-------------|
| `gateway_requests_total` | Counter | By provider, surface, method, status |
| `gateway_request_duration_seconds` | Histogram | By provider, surface |
| `gateway_inflight_streams` | Gauge | Active streaming requests |
| `gateway_key_pool_size` | Gauge | Keys by provider, status |
| `gateway_model_outcomes_total` | Counter | By provider, model, credential_hash, outcome |
| `gateway_streaming_bytes_total` | Counter | Streaming bytes transferred |
| `gateway_streaming_duration_seconds` | Histogram | Streaming duration |

### Metrics Persistence

- **Interval:** `METRICS_PERSIST_SEC` (default 60s)
- **File:** `data/metrics.prom.json`
- **Atomic write:** Temp file + rename
- **Snapshot on shutdown:** Final persist before exit
- **Load on startup:** Restore counter bases for continuity

### Health Endpoints

| Endpoint | Purpose | Response |
|----------|---------|----------|
| `/health` | Liveness | `{status: "healthy", providers: {...}, in_flight: N}` |
| `/ready` | Readiness | `{status: "ready"}` or 503 `{status: "not ready", reason: "no available keys"}` |

---

## Compatibility Layer

### Modes

| Value | Constant | Behavior |
|-------|----------|----------|
| `1` | `CompatLayerOpenAI` | OpenAI format (default) |
| `2` | `CompatLayerAnthropic` | Anthropic format |
| `3` | `CompatLayerAuto` | Auto-detect from request |

### Translation Matrix

| Client Surface | Provider Native | Translation |
|----------------|-----------------|-------------|
| Chat | Chat | Native |
| Chat | Responses | Chat→Responses |
| Chat | Messages | Chat→Messages |
| Responses | Responses | Native |
| Responses | Chat | Responses→Chat* |
| Responses | Messages | Responses→Messages |
| Messages | Messages | Native |
| Messages | Chat | Messages→Chat* |
| Messages | Responses | Messages→Responses |

*\* Special fallback ONLY for definitive 404/405/501 from probe evidence*

### Probe TTL

- **Config:** `COMPATIBILITY_PROBE_TTL_SEC` (default 300s)
- Caches negative probe results to avoid hammering providers

---

## Known Gaps & Deviations

### Critical (Must Fix for Enterprise)

1. **No upstream request cancellation on shutdown** — Provider contexts not cancelled
2. **Streaming not aborted on shutdown** — `ctx.Done()` not checked in all write loops
3. **New requests accepted during drain** — No `draining` flag checked in `Acquire()`
4. **Provider interface lacks `Shutdown(ctx)`** — No standard cleanup hook

### High Priority

5. **Shared shutdown/drain timeout** — Single context for both phases
6. **No draining health state** — `/ready` should return "draining"
7. **Key pool has no drain wait** — Can't wait for key-specific in-flight

### Medium Priority

8. **Discovery probes not cancelled** — In-progress probes continue
9. **Metrics not flushed on shutdown** — `StopPersistence()` not called
10. **Response store cleanup ticker not stopped** — No stop signal

### Low Priority

11. **Discovery stop not awaited with timeout** — Uses unbounded `wg.Wait()`
12. **Cooldown expiration continues during drain** — Minor resource leak

### Deviations from Ideal Contract

| Area | Current | Ideal |
|------|---------|-------|
| Streaming error codes | 200 OK + error frame | Per SSE spec (correct) |
| Model qualification errors | 400/422 | 422 preferred |
| Rate limit headers | X-RateLimit-* | Standard (correct) |
| Auth fail-closed | 503 if no config | 503 correct |
| Path matching | Exact only | Exact correct (no wildcard) |

---

## Testing Requirements

### Simulation Matrix (1M+ Combinations)

| Dimension | Values |
|-----------|--------|
| Providers | 4 (NVIDIA, Nous, OpenRouter, Coarena) |
| Surfaces | 3 (Chat, Responses, Messages) |
| Stream Modes | 2 (Non-stream, Stream) |
| Streaming Modes | 22 (All contract modes) |
| Auth States | 3 (Valid, Invalid, None) |
| Error Types | 4 (4xx, 5xx, Timeout, Mid-stream) |
| Model Qualification | 3 (Qualified, Unqualified, Unknown) |
| Prev Response ID | 2 (Present, Absent) |
| Tool Calling | 2 (With, Without) |

**Total Theoretical:** 4×3×2×22×3×4×3×2×2 = 12,672 base × sampling

### Pass Rate Thresholds

| Test Suite | Minimum Pass Rate |
|------------|-------------------|
| Core Combinations | 98% |
| Streaming Modes (22) | 100% |
| Auth States | 100% |
| Error Types | 95% |
| Full Matrix (100k+) | 95% |

---

## Operational Runbooks

### Config Reload Failed

```bash
# Check logs for "Config reload failed"
# Verify .env syntax
# Manual reload:
curl -X POST /admin/config/reload -H "Authorization: Bearer <ADMIN_TOKEN>"
```

### No Available Keys

```bash
# Check /health for provider status
# Check /admin/providers for key pool stats
# Add keys via /admin/providers/:name/keys (admin token)
```

### High Latency / Timeouts

```bash
# Check /metrics for gateway_request_duration_seconds
# Check upstream provider status pages
# Increase REQUEST_TIMEOUT_SEC if needed
```

### Graceful Shutdown Timeout

```bash
# Check logs for "Drain timeout exceeded"
# Increase SHUTDOWN_DRAIN_SEC
# Investigate stuck upstream requests
```

---

## Versioning & Compatibility

- **API Version:** v1 (path prefix `/v1/`)
- **Config Schema:** Additive only (new fields with defaults)
- **Provider Interface:** Additive only (new methods optional)
- **Metrics:** New metrics added, never removed
- **Streaming Contract:** Frozen — 22 modes immutable

---

## References

- [README.md](README.md) — Quick start, configuration, endpoints
- [AUDIT_GRACEFUL_SHUTDOWN_REPORT.md](AUDIT_GRACEFUL_SHUTDOWN_REPORT.md) — Shutdown compliance audit
- [WRAPPER_CONTRACT.md](WRAPPER_CONTRACT.md) — Full specification (authoritative)
- [simulation_test.go](internal/gateway/simulation_test.go) — Test matrix implementation

---

*This contract is the single source of truth for implementation behavior. All code must comply. Deviations documented above are tracked for remediation.*