# WRAPPER_CONTRACT.md - Project Contract & Reference

## Overview

This document serves as the authoritative contract for the wrappers-go project. It defines the API surfaces, behavioral invariants, streaming contracts, and operational requirements that all agents must adhere to when patching, fixing, or upgrading this project.

---

## 1. Project Structure (Monorepo Layout)

```
wrappers-go/
├── cmd/
│   ├── wrappers/main.go      # Main gateway entry point
│   └── dashboard/main.go     # Dashboard entry point
├── internal/
│   ├── config/               # Configuration management + hot reload
│   ├── gateway/              # HTTP gateway + routing + translation
│   ├── keypool/              # API key pool management
│   ├── storage/              # Response store (previous_response_id)
│   ├── telemetry/            # Prometheus metrics + persistence
│   ├── common/               # Shared utilities (auth, body_guard, retry, cooldown)
│   ├── discovery/            # Protocol/model discovery + persistence
│   ├── registry/             # Model registry + outcome tracking
│   ├── compatibility/        # Protocol translation layer
│   ├── streaming/            # SSE parsing + native stream processing
│   └── providers/            # Provider implementations
│       ├── nvidia/
│       ├── openrouter/
│       ├── nous/
│       ├── coarena/
│       ├── blackbox/
│       ├── opencode/
│       └── frozen/
├── deploy/
│   └── systemd/              # Systemd unit files
├── docs/
│   └── providers/            # Per-provider documentation
├── tests/                    # Integration + audit tests
└── go.mod / go.sum           # Go module definition
```

---

## 2. Required API Surfaces (§2.1)

All surfaces MUST be implemented and tested:

| Surface | Endpoint | Methods | Auth | Rate Limit |
|---------|----------|---------|------|------------|
| Chat Completions | `/v1/chat/completions` | POST | Required | Yes |
| Responses API | `/v1/responses` | POST | Required | Yes |
| Responses Get | `/v1/responses/:id` | GET | Required | Yes |
| Responses Delete | `/v1/responses/:id` | DELETE | Required | Yes |
| Responses Cancel | `/v1/responses/:id/cancel` | POST | Required | Yes |
| Messages | `/v1/messages` | POST | Required | Yes |
| Token Counting | `/v1/messages/count_tokens` | POST | Required | Yes |
| Models | `/v1/models` | GET | Optional | Yes |
| Capabilities | `/v1/capabilities` | GET | Optional | Yes |
| Health | `/health` | GET | None | Yes |
| Ready | `/ready` | GET | None | Yes |
| Metrics | `/metrics` | GET | Required | Yes |
| Prometheus | `/metrics/prom` | GET | Required | Yes |
| Model Status | `/metrics/model-status` | GET | Required | Yes |
| Embeddings | `/v1/embeddings` | POST | Required | Yes |
| API Tags (Ollama) | `/api/tags` | GET | Optional | Yes |
| Images Generations | `/v1/images/generations` | POST | Required | Yes |
| Images Edits | `/v1/images/edits` | POST | Required | Yes |
| Images Variations | `/v1/images/variations` | POST | Required | Yes |
| Rerank | `/v1/rerank` | POST | Required | Yes |
| Ranking | `/v1/ranking` | POST | Required | Yes |
| Engines | `/v1/engines` | GET | Required | Yes |
| Events | `/events` | GET | Required | Yes |

---

## 3. Behavioral Invariants (§2.2) - NON-NEGOTIABLE

1. **Single failed credential ≠ whole wrapper failure** - All-key retry before client error
2. **All-key retry before client error** - Try every available key
3. **Per-key cooldown from shared helper** - Use `common.ShouldCooldownKey()`
4. **Exactly-once in-flight accounting** - Atomic increment/decrement
5. **Terminally complete translated streams** - Every stream emits [DONE] or error
6. **No unstructured tool leakage** - Tools must be typed, no raw JSON
7. **Conversation continuity** - previous_response_id works across requests
8. **Transparent model choice** - Client specifies model, gateway routes
9. **SDK-shaped errors** - OpenAI/Anthropic format preserved
10. **Provider specifics behind adapter** - Internal details not leaked
11. **Fail closed authentication** - No token = 401, empty token = 401
12. **Byte-safe token comparison** - `hmac.Equal` / `subtle.ConstantTimeCompare`
13. **Public paths exact-matched** - No prefix matching, exact paths only
14. **POST surfaces authenticated + rate-limited** - All mutating endpoints
15. **Privileged APIs separate token** - Admin, OpenRouter management
16. **OPTIONS preflight no auth** - CORS preflight always allowed
17. **Least-effective-load selection** - Min in-flight + round-robin
18. **429 exhaustion not 503** - Key exhaustion returns 429
19. **Load shedding off by default** - Opt-in via LOAD_SHEDDING_ENABLED
20. **Graceful shutdown drain in-flight** - WaitForDrain with timeout

---

## 4. Streaming Contract (§3)

### 22 Streaming Modes × 3 Surfaces = 66 Test Cases

| Mode | Description |
|------|-------------|
| normal | Standard SSE frames |
| nospace | No space after `data:` |
| keepalive | Heartbeat comments |
| crlf | CRLF line endings |
| tools | Tool calls in stream |
| reasoning | Reasoning/thinking content |
| reasoning_only | Only reasoning, no text |
| nofinish | Missing [DONE] |
| noterminator | Missing final newline |
| midstream_error | Error after data starts |
| usage_after | Usage after [DONE] |
| empty | Empty stream |
| unicode | Unicode content |
| slow | Slow upstream (backpressure) |
| bigchunk | Large SSE frames |
| bytesplit | Frame split mid-JSON |
| comments | Comment lines in stream |
| dupfinish | Duplicate [DONE] |
| nullcontent | Null content in delta |
| emptychoices | Empty choices array |
| toolnoid | Tool call missing ID |
| longtool | Large tool call arguments |

### Required Behaviors:
- **Heartbeat**: Every 15s at frame boundary (`: heartbeat\n\n`)
- **Backpressure**: 10MB max buffer, pause read when full
- **Disconnect handling**: Cancel upstream on client disconnect
- **Terminal completion**: ALWAYS emit `[DONE]\n\n` or error event
- **Frame boundary**: Heartbeat only at clean frame boundary

---

## 5. Input Handling (§4)

### R-01: Body Guard
- **Max size**: 10MB default (MAX_REQUEST_BYTES)
- **Content-Type**: Must be `application/json`
- **JSON validation**: Must be OBJECT (not array, string, number, null)
- **Unknown fields**: Preserved (json.RawMessage)
- **Null values**: Preserved in JSON

### Error Responses (Shaped 4xx):
```json
{
  "error": {
    "type": "invalid_json|body_too_large|invalid_content_type",
    "message": "descriptive message"
  }
}
```

---

## 6. Authentication & Rate Limiting

### Authentication (fail-closed):
- **Bearer token**: `Authorization: Bearer <token>`
- **API Key**: `x-api-key: <key>`
- **Comparison**: `subtle.ConstantTimeCompare` (byte-safe)
- **Public paths**: Exact match only (health, ready, version, metrics, dashboard, api/tags)

### Rate Limiting:
- **Algorithm**: Token bucket with cooldown
- **Scope**: Per-client-IP
- **Default**: 600 RPM, 65s cooldown
- **Headers**: `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `Retry-After`

### Privileged Access:
- **Admin**: `ADMIN_TOKEN` → `/admin/*`
- **OpenRouter Management**: `OPENROUTER_MANAGEMENT_TOKEN` → `/openrouter/keys/*`

---

## 7. Key Management (§7)

### Key Pool:
- **Selection**: Least-effective-load + round-robin tie-break
- **RPM Window**: Sliding 1-minute per key
- **Cooldown**: Shared policy via `common.ShouldCooldownKey()`
- **States**: Available → InFlight → (Cooldown|HardBlocked)
- **Hot Swap**: Preserve in-flight, deduplicate by hash

### Cooldown Policy (shared helper):
```go
// Retriable: 401,402,403,408,409,429,500,501,502,503,504
// NOT retriable (no cooldown): model_capacity, quota_exceeded
func ShouldCooldownKey(err error) bool
```

---

## 8. Discovery & Routing

### Protocol Discovery:
- **Interval**: 1hr default (PROTOCOL_DISCOVERY_INTERVAL_SEC)
- **Persistence**: SQLite + file backup (atomic publish)
- **Cache**: PlanCache with TTL (300s default)

### Routing Priority:
1. **Native** (same protocol) if supported
2. **Special fallback**: Responses/Messages → Chat ONLY for definitive 404/405/501
3. **Translation** to another supported protocol

### Compatibility Layers:
- `COMPATIBILITY_LAYER=1`: OpenAI (default)
- `COMPATIBILITY_LAYER=2`: Anthropic
- `COMPATIBILITY_LAYER=3`: Auto-detect

---

## 9. Configuration & Hot Reload

### Hot Reload Contract:
- **Trigger**: fsnotify (Write, Create, Remove, Rename)
- **Debounce**: 2 seconds
- **Watchdog**: 30s → polling fallback (5s interval)
- **Bound**: ≤5 seconds from signal to applied
- **Corrupt file**: Fallback to last known good + visible status
- **Service loop**: Reloads processed on event loop (not watcher thread)

### Config Precedence:
1. OS environment variables (boot only)
2. `.env` file
3. `WRAPPER_ENV_FILE` explicit path

---

## 10. Observability (§10) - CRITICAL

### Metrics (Prometheus + Persisted):

| Metric | Type | Labels | Persisted |
|--------|------|--------|-----------|
| `gateway_requests_total` | Counter | provider, surface, method, status | ✅ |
| `gateway_request_duration_seconds` | Histogram | provider, surface | ❌ |
| `gateway_inflight_streams` | Gauge | provider | ❌ |
| `gateway_key_pool_size` | Gauge | provider, status | ❌ |
| `gateway_errors_total` | Counter | provider, surface, type | ✅ |
| `gateway_model_outcomes_total` | Counter | provider, model, credential_hash, outcome | ✅ |
| `gateway_streaming_bytes_total` | Counter | provider, path | ✅ |
| `gateway_streaming_duration_seconds` | Histogram | provider, path | ❌ |

### Error Counter Requirements:
- **MUST increment for ALL error paths** (streaming + non-streaming)
- **Surface label** required for correlation
- **Type label**: `upstream_error`, `api_error`, `upstream_stream_error`, `upstream_read_error`

### Persistence:
- **Interval**: 60s default (METRICS_PERSIST_SEC)
- **Format**: JSON with atomic write (temp + rename)
- **Recovery**: LoadSnapshot on startup for counter continuity

### Logging:
- **Structured**: Zap JSON
- **Trace IDs**: X-Request-ID propagated
- **No secrets**: Keys hashed (HMAC-SHA256)

---

## 11. Testing Gates

| Gate | Requirement |
|------|-------------|
| 1 | Unit + Parity + Regression |
| 2 | Live Agent-Traffic E2E (528 combos) |
| 3 | SDK Compatibility |
| 4 | COMPATIBILITY_LAYER E2E |
| 5 | Full Matrix Audit (240 checks) |
| 6 | Soak Load Test |
| 7 | Active Production Acceptance |
| CI Guard | Parity CI: R04, R08 |
| Simulation | Pass rate ≥ 98% |

---

## Provider-Specific Notes

### NVIDIA
- Native: chat, responses, messages, embeddings, rerank, images, ranking, engines, events
- Base URLs: LLM (integrate.api.nvidia.com), GenAI (ai.api.nvidia.com), NVCF (api.nvcf.nvidia.com)
- Model-specific routing (rerank, ranking, native contracts)
- Streaming: Native passthrough with heartbeat injection

### OpenRouter
- Native: chat, responses, messages, embeddings, images
- Catalog: `/catalog/*`, Key Management: `/openrouter/keys/*`
- MCP: `/mcp/*`
- Free model filtering: `:free` / `-free` suffix
- Model qualification for Responses API

### Nous
- Native: chat, responses, messages (Ollama-compatible)
- Native model discovery via `/models`
- Dynamic aliases: sonnet/opus/haiku → rooted model

### Coarena
- Native: chat, responses, messages
- Concurrency limit: 2
- Stream heartbeat: 5s interval

---

## Operational Runbook

### Startup:
```bash
# Validate config
./wrappers-go -config .env -dry-run

# Run
./wrappers-go -config .env
```

### Health Checks:
```bash
curl http://localhost:9900/health   # Key availability
curl http://localhost:9900/ready    # At least one key available
curl http://localhost:9900/metrics/prom  # Prometheus metrics
```

### Hot Reload:
```bash
# Edit .env file → auto-reload within 5s
# Or trigger manually:
curl -X POST -H "Authorization: Bearer <admin>" http://localhost:9900/admin/config/reload
```

### Graceful Shutdown:
```bash
# SIGTERM → drain in-flight (SHUTDOWN_DRAIN_SEC default 30s)
# SIGKILL → force after drain timeout
```

---

## For Agent Patching/Fixing/Upgrading

### Before Making Changes:
1. Run full test suite: `go test ./...`
2. Run matrix audit: `go test -run TestFullMatrixAudit ./tests/`
3. Verify error counter increments: Check `gateway_errors_total` in metrics

### After Changes:
1. All existing tests must pass
2. Matrix audit must remain 100%
3. No new syntax errors
4. Error counter verified for both streaming and non-streaming paths

### Common Pitfalls to Avoid:
- ❌ Empty case statements in switch (use `fallthrough`)
- ❌ Missing function closing braces
- ❌ Forgetting surface parameter in `handleProviderError`
- ❌ Using `strings.Contains` for public path matching (use exact match)
- ❌ Skipping `RecordError` in new error paths
- ❌ Credential leakage in logs (always use `config.HashKey()`)
- ❌ Non-constant-time token comparison

---

## Version & Compatibility

- **Go Version**: 1.21+
- **API Version**: v1 (stable)
- **Contract Version**: 1.0
- **Breaking Changes**: Require major version bump

---

*This contract is the single source of truth. All agents MUST comply.*