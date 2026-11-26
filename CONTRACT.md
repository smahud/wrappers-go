# wrappers-go Contract

This document defines the behavioral contract for wrappers-go, ensuring 1:1 compatibility with the Python wrapper system and enterprise-grade production readiness.

## Normative References

- **Python Wrapper Contract**: `/root/wrapper/WRAPPER_CONTRACT.md` (v3.3)
- **Python Implementation**: `/root/wrapper/` (5 providers: nvidia-python, nous, openrouter, coarena, blackbox, opencode)

## 1. API Surface Compliance

### 1.1 Required Endpoints (All Providers)

| Endpoint | Method | Auth | Surface |
|----------|--------|------|---------|
| `/health` | GET | Public | - |
| `/ready` | GET | Public | - |
| `/version` | GET | Public | - |
| `/v1/models` | GET | Public | - |
| `/v1/models/:model` | GET | Public | - |
| `/api/tags` | GET | Public | Ollama |
| `/v1/capabilities` | GET | Public | - |
| `/metrics/prom` | GET | Public | Prometheus |
| `/v1/chat/completions` | POST | Bearer | OpenAI Chat |
| `/v1/responses` | POST | Bearer | OpenAI Responses |
| `/v1/responses/:id` | GET | Bearer | OpenAI Responses |
| `/v1/responses/:id` | DELETE | Bearer | OpenAI Responses |
| `/v1/responses/:id/cancel` | POST | Bearer | OpenAI Responses |
| `/v1/messages` | POST | Bearer | Anthropic Messages |
| `/v1/messages/count_tokens` | POST | Bearer | Anthropic |
| `/v1/embeddings` | POST | Bearer | OpenAI Embeddings |

### 1.2 Provider-Specific Endpoints

| Endpoint | Method | Auth | Provider |
|----------|--------|------|----------|
| `/v1/rerank` | POST | Bearer | NVIDIA |
| `/v1/ranking` | POST | Bearer | NVIDIA |
| `/v1/images/generations` | POST | Bearer | NVIDIA, OpenRouter |
| `/v1/images/edits` | POST | Bearer | NVIDIA, OpenRouter |
| `/v1/images/variations` | POST | Bearer | NVIDIA, OpenRouter |
| `/v1/engines` | GET | Bearer | NVIDIA |
| `/events` | GET | Bearer | NVIDIA (SSE) |
| `/catalog/*` | GET | Bearer | OpenRouter |
| `/mcp/*` | GET | Bearer | OpenRouter |
| `/openrouter/keys` | POST/GET/DELETE/PATCH | Mgmt | OpenRouter |

### 1.3 Admin Endpoints

| Endpoint | Method | Auth |
|----------|--------|------|
| `/admin/config` | GET | Admin |
| `/admin/config/reload` | POST | Admin |
| `/admin/providers` | GET | Admin |
| `/admin/discovery` | GET | Admin |
| `/admin/discovery/refresh` | POST | Admin |

## 2. Authentication Contract (§5)

### 2.1 Fail-Closed
- Missing `BEARER_TOKEN` + `REQUIRE_AUTH=true` → 503 Service Unavailable
- Invalid token → 401 Unauthorized
- No credentials on protected endpoint → 401 Unauthorized

### 2.2 Token Comparison
- Byte-safe comparison via `hmac.Equal` (constant-time)
- Both `Authorization: Bearer <token>` and `x-api-key` headers accepted

### 2.3 Public Paths (Exact Match Only)
```
/health, /ready, /version, /v1/models, /v1/models/:model,
/api/tags, /v1/capabilities, /metrics, /metrics/prom, /dashboard
```
No prefix matching. Path + method must match exactly.

### 2.4 Management API Separation
- OpenRouter key management requires `OPENROUTER_MANAGEMENT_TOKEN`
- Falls back to `BEARER_TOKEN` if not set
- Distinct from regular Bearer auth

## 3. Streaming Contract (§3)

### 3.1 SSE Format
- `Content-Type: text/event-stream`
- `Cache-Control: no-cache`
- `Connection: keep-alive`
- `X-Accel-Buffering: no`

### 3.2 Block Lifecycle
- Event emission: `event: <type>\ndata: <json>\n\n`
- Heartbeat: `: heartbeat\n\n` (15s default)
- Terminator: `data: [DONE]\n\n`
- Error events: `event: error\ndata: {"type":"error","error":{...}}\n\n`

### 3.3 Tool Call Ordering
- Parallel tool calls emitted in order
- Name emitted once per tool call
- Subsequent fragments: arguments delta only
- `response_function_call_arguments.delta` format

### 3.4 Error Transparency
- Mid-stream upstream errors → SSE error event
- Client disconnect → upstream cancellation
- Generator cleanup on disconnect

### 3.4 Accept Header Negotiation
- Client sends `Accept: text/event-stream` for streaming
- Missing/incorrect Accept → fallback to non-streaming JSON

## 4. Input Handling (§4)

### 4.1 JSON Body Validation
- Reject non-object JSON (arrays, strings, numbers, null) with shaped 400
- Error format: `{"error":{"type":"invalid_json","message":"..."}}`
- Max body size: `MAX_REQUEST_BYTES` (default 10MB)

### 4.2 Content-Type Enforcement
- Must be `application/json`
- Violation → 415 Unsupported Media Type

## 5. Key Pool Contract (§6)

### 5.1 Pool Accounting
- Acquire → increment in-flight, set status=InFlight
- Release → decrement in-flight, record outcome
- RPM sliding window (1min) per key
- Hard limit → cooldown on exceed

### 5.2 Side-Effect-Free Predicates
- `isBlocked(now)` observes only, no mutation
- Cooldown expiry via explicit `ExpireCooldowns(now)` under lock
- Safe for metrics scrape outside lock

### 5.3 Cooldown Policy
- Retriable: 401, 402, 403, 408, 409, 429, 5xx
- NOT retriable: Model capacity errors (quota, capacity_exceeded, etc.)
- Base cooldown: 5s, max: `KEY_COOLDOWN_MAX_SEC`

### 5.4 Selector
- Least-effective-load (min in-flight)
- Round-robin tie-break
- Excludes blocked keys (cooldown, hard-blocked, load-shedding)

### 5.5 Load Shedding
- `LOAD_SHEDDING_ENABLED` + `INFLIGHT_SOFT_CAP`
- Key blocked when in-flight ≥ soft cap
- Per-provider override available

## 6. Configuration Hot Reload (§9.3)

### 6.1 Watcher
- fsnotify: Write, Create, Remove, Rename events
- 2s debounce
- Polling fallback: 5s interval, 30s watchdog

### 6.2 Service Loop Processing
- Reload signaled via channel to service loop
- New config loaded, validated, applied atomically
- Last known good on corrupt/invalid config

### 6.3 Provider Reconciliation
- Add: new enabled provider with keys → create pool + provider
- Remove: disabled provider → remove from active, keep pool for in-flight
- Update: key changes → ownership-based reconciliation by API key hash
- State preserved for existing keys

### 6.4 Reload Bound
- Measured reload ≤ 5s (warn if exceeded)
- PID-pinned (no process restart)

## 7. Observability (§10)

### 7.1 Metrics Persistence
- JSON snapshot every 60s (configurable `METRICS_PERSIST_SEC`)
- Counters survive SIGKILL/OOM
- Gauges: in-flight streams, key pool sizes
- Histograms: request duration, streaming duration

### 7.2 Error Counters
- Streaming requests counted
- Error paths increment `gateway_errors_total`
- `gateway_requests_total` includes all status codes

### 7.3 Request Headers
- Every response: `X-Request-ID`, `X-Process-Time`
- Rate limit: `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `Retry-After`

### 7.4 Model Outcomes
- Per-credential outcome tracking (async, off hot path)
- Persisted to model registry
- Includes: latency, tokens, error message

### 7.5 Prometheus Format
- `/metrics/prom` exposes `text/plain; version=0.0.4`
- All counters, gauges, histograms registered
- Labels: provider, surface, method, status, etc.

## 8. Response Store (§6.3)

### 8.1 Bounds
- Max entries: `RESPONSES_STORE_MAX_ENTRIES` (default 200)
- Max bytes: `RESPONSES_STORE_MAX_BYTES` (default 32MB)
- TTL: `RESPONSES_STORE_TTL_SEC` (default 1h)

### 8.2 Operations
- `Store(tenant, provider, model, responseID, response)` - bounded
- `Get(tenant, responseID)` - TTL-aware
- `Delete(tenant, responseID)` - cleanup bytes
- Tenant isolation via Bearer token HMAC

### 8.3 Previous Response ID
- OpenAI Responses `previous_response_id` supported
- Continuation via response store lookup
- Fallback to provider if not in store

## 9. Discovery Contract

### 9.1 Protocol Discovery
- Per-provider capability probing
- Evidence persistence (SQLite)
- Plan cache with TTL (`COMPATIBILITY_PROBE_TTL_SEC`)

### 9.2 Model Discovery
- Native provider discovery (Nous, Coarena)
- Registry fallback (NVIDIA, OpenRouter)
- Dynamic aliases: sonnet/opus/haiku → rooted model

### 9.3 Invalidation
- Base URL change → full provider invalidation
- API key change → credential-specific invalidation
- Enabled status change → provider invalidation
- Compatibility layer change → provider invalidation

## 10. Compatibility Layer

### 10.1 Operator-Declared Dialect
- `COMPATIBILITY_LAYER=1` → OpenAI upstream
- `COMPATIBILITY_LAYER=2` → Anthropic upstream
- `COMPATIBILITY_LAYER=3` → Auto-discovery (default)

### 10.2 Per-Provider Override
- `NVIDIA_COMPATIBILITY_LAYER` etc.
- Probe TTL: `COMPATIBILITY_PROBE_TTL_SEC` (default 300s)

## 11. Testing Gates (§11)

A wrapper is contract-compliant only when passing all gates:

1. **Unit + Parity + Regression** - `go test ./...`
2. **Live E2E** - Mock upstream, real client SDKs
3. **SDK Compatibility** - OpenAI SDK parses Responses output
4. **Compatibility Layer E2E** - Layer 2 (Anthropic) across surfaces
5. **Full Matrix Audit** - 240 checks (provider × dialect × surface × params)
6. **Soak** - Leak/starvation/degradation detection
7. **Native Acceptance + Hot Swap** - Live key swap table

## 12. Streaming E2E Modes (22 modes)

`normal`, `nospace`, `keepalive`, `crlf`, `tools`, `reasoning`, `reasoning_only`, `nofinish`, `noterminator`, `midstream_error`, `usage_after`, `empty`, `unicode`, `slow`, `bigchunk`, `bytesplit`, `comments`, `dupfinish`, `nullcontent`, `emptychoices`, `toolnoid`, `longtool`

## 13. Non-Goals

- No process restart on config change
- No global interpreter lock (Go native concurrency)
- No silent metric loss (persistence mandatory)
- No authentication bypass

## 14. Version Compatibility

This contract aligns with Python WRAPPER_CONTRACT.md v3.3 (2026-11-15).
Any deviation must be documented and tested.

---

**Verification**: All gates must pass before release.
**Last Updated**: 2026-11-27
**Implementation**: wrappers-go (Go 1.21+)