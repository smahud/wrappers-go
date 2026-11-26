# WRAPPER_CONTRACT.md - Enterprise Compliance Contract (wrappers-go)

This document defines the behavioral contract for wrappers-go. All implementations MUST comply.
Based on WRAPPER_CONTRACT.md v3.2 (2026-11-15) from the reference Python implementation.

## Version
1.0.0 (aligned with WRAPPER_CONTRACT.md v3.2)

## Scope
Applies to all protocol translation, streaming, discovery, gateway, key management, config reload, and observability components.

---

## §1 - Protocol Support Matrix

### 1.1 Required Protocols
| Surface | Protocols | Status |
|---------|-----------|--------|
| OpenAI Chat Completions | chat | REQUIRED |
| OpenAI Responses API | responses | REQUIRED |
| Anthropic Messages | messages | REQUIRED |

### 1.2 Translation Requirements
All 6 translation paths MUST be implemented:

| Path | Request Fn | Response Fn | Stream Fn |
|------|------------|-------------|-----------|
| chat → responses | ChatToResponses | ResponsesToChatResponse | streamChatToResponses |
| chat → messages | ChatToMessages | MessagesResponseToChat | streamChatToMessages |
| responses → chat | ResponsesToChat | ChatToResponsesResponse | streamResponsesToChat |
| responses → messages | ResponsesToMessages | ChatResponseToMessages + MessagesResponseToChat | streamResponsesToMessages |
| messages → chat | MessagesToChat | ChatResponseToMessages | streamMessagesToChat |
| messages → responses | MessagesToResponses | ResponsesToChatResponse + ChatToResponsesResponse | streamMessagesToResponses |

---

## §2 - Request Translation Correctness

### 2.1 Field Mapping
- Model IDs preserved exactly
- System/instructions mapped bidirectionally
- Temperature, top_p, max_tokens/max_output_tokens preserved
- Tools/functions mapped with schema conversion
- Tool choice preserved

### 2.2 Message Format
| From | To | Transformation |
|------|-----|----------------|
| Chat system | Messages system | Direct copy |
| Chat tool_calls | Messages tool_use | ID, name, input JSON |
| Chat tool result | Messages tool_result | tool_use_id, content |
| Messages tool_use | Chat tool_calls | ID, function name, arguments JSON |
| Messages tool_result | Chat tool | role=tool, tool_call_id, content |

### 2.3 Validation
- Reject non-object JSON bodies (R-01)
- Max request size: 10MB default (MAX_REQUEST_BYTES)
- Required fields validated per protocol

---

## §3 - Streaming Contract (§3.1-3.6)

### 3.1 Event Sequence (Anthropic Messages)
```
message_start → content_block_start* → content_block_delta* → content_block_stop* → message_delta → message_stop → [DONE]
```

### 3.2 Content Block Rules
- Index 0: text content (always)
- Index 1+: tool_use, thinking blocks
- Index never reused after close
- tool_use MUST carry non-empty name at start
- input_json_delta fragments reassemble to valid JSON per tool

### 3.3 Error Handling
- Upstream failure → Anthropic error event (not fabricated success)
- Mid-stream {"error":...} frame → proper error event
- No transport errors injected as model text
- Drop content silently after finish_reason per §3.3

### 3.4 Heartbeat Contract
- Sentinel-task pattern: emit `: heartbeat\n\n` at clean boundaries
- Interval: 15s default, configurable (HEARTBEAT_INTERVAL_MS)
- Only emit between events, never mid-frame
- Must not interfere with event parsing

### 3.5 Terminator Contract
- `[DONE]` emitted AT MOST ONCE per stream
- Must emit `[DONE]` even if upstream omits (nofinish mode)
- Duplicate `[DONE]` stripped by gateway

### 3.6 Streaming Translation
All 6 streaming translations MUST:
- Preserve event sequence per target protocol
- Handle tool_use/input_json_delta correctly
- Map finish_reason ↔ stop_reason per spec
- Emit heartbeats per §3.4
- Enforce `[DONE]` deduplication per §3.5

---

## §4 - Request/Response Validation (R-01 through R-06)

### R-01: Body Guard
- Reject non-object JSON (arrays, strings, numbers, null)
- Return shaped 4xx with error type/message
- Max body size configurable (default 10MB)

### R-02: Request Validation
- Required fields present per protocol
- Model ID format validated
- Tool schemas validated

### R-03: Response Shaping
- OpenAI format for chat/completions, responses
- Anthropic format for messages
- Error format per target protocol

### R-04: No Loop Variable Shadowing
- Parity test enforced

### R-05: Error Transparency
- Upstream errors propagated with correct status codes
- No error swallowing

### R-06: Choices Indexing Guard
- Length check before choices[0] access
- Parity test enforced

---

## §5 - Discovery Contract

### 5.1 Protocol Discovery
- Probe OPTIONS/HEAD → authenticated POST
- Cache capabilities with TTL (default 300s)
- Atomic plan snapshots on config change
- Generation counter for cache invalidation

### 5.2 Capability States
| State | Meaning |
|-------|---------|
| Supported | 200 on OPTIONS/HEAD/POST |
| Unsupported | 404/405/501 definitive |
| Unavailable | 401/403/429/5xx (retryable) |
| Unknown | No probe data yet |

### 5.3 Routing Plans
- Native preferred over translation
- Responses→Chat fallback ONLY for 404/405/501
- Messages→Chat fallback ONLY for 404/405/501
- Plan includes: provider, upstream_protocol, mode, converter, path

---

## §6 - Key Management Contract

### 6.1 Key Pool
- Per-provider key pools with health tracking
- Round-robin with cooldown on 429/5xx
- Hard/soft RPM limits enforced
- Blocked key quarantine

### 6.2 Load Shedding
- In-flight soft cap (default 1000)
- 503 when exceeded
- Graceful drain on shutdown (default 10s)

### 6.3 State-Preserving Hot Swap (per §9.3)
- UpdateKeys matches by **api_key identity** (HMAC-SHA256 hash)
- Preserved on same Key object: CooldownUntil, Status, RPMWindow, InFlight, TotalRequests, TotalErrors
- Retired keys excluded from new acquisitions; in-flight requests finish on own object
- Duplicate keys in new list deduped, first occurrence preserves state
- Zero-key generation valid (empty slice applies)

---

## §7 - Response Store Contract

### 7.1 previous_response_id
- Store response on creation (async, off hot path)
- Retrieve by ID for continuation
- TTL: 1 hour default (RESPONSES_STORE_TTL_SEC)
- Max entries: 200 default (RESPONSES_STORE_MAX_ENTRIES)
- Max bytes: 32MB default (RESPONSES_STORE_MAX_BYTES)

### 7.2 Persistence
- SQLite with WAL mode
- Atomic writes
- LRU eviction on limits
- Tenant-namespaced keys

---

## §8 - Hot Reload Contract

### 8.1 Reload Bound
- Config reload signal → applied within 5 seconds
- Generation-based invalidation
- Zero-downtime for in-flight requests

### 8.2 Watched Config
- Provider enable/disable
- API key changes
- Base URL changes
- Compatibility layer changes
- Discovery intervals

---

## §9 - Configuration & Hot Swap (Normative per WRAPPER_CONTRACT.md §9.2-9.3)

### 9.1 Shared Environment Variables
| Variable | Default | Meaning |
|---|---|---|
| `BEARER_TOKEN` | *(none)* | Client auth token. Unset ⇒ 503 unless `REQUIRE_AUTH=false`. |
| `REQUIRE_AUTH` | `true` | Fail closed when no token is configured. |
| `DISABLE_AUTH` | *(unset)* | Explicit open mode (LAN only). |
| `HOST` / `PORT` | `127.0.0.1` / `9900` | Bind address. |
| `<PREFIX>_API_KEY_1..N` | *(none)* | Upstream credential pool. |
| `<PREFIX>_BASE_URL` | provider default | Upstream base URL. |
| `<PREFIX>_SOFT_LIMIT_RPM` / `SOFT_LIMIT_RPM` | `30` | Per-key soft RPM (pacing). |
| `<PREFIX>_HARD_LIMIT_RPM` / `HARD_LIMIT_RPM` | `40`–`60` | Per-key hard RPM. |
| `RATE_LIMIT_RPM` | `600` | Per-IP limit; `0` disables. |
| `RATE_LIMIT_COOLDOWN_SEC` | `65` | Cooldown after a 429. |
| `KEY_COOLDOWN_MAX_SEC` | `300` | Cooldown ceiling. |
| `HEARTBEAT_INTERVAL_MS` | `5000` | Idle heartbeat interval. |
| `STREAM_SOCK_READ_TIMEOUT_SEC` | `300` | Upstream read-idle timeout. |
| `CONNECT_TIMEOUT_SEC` | `30` | Upstream connect timeout. |
| `REQUEST_TIMEOUT_SEC` | `600` | Non-streaming total timeout. |
| `MAX_REQUEST_BYTES` | `10485760` | Request size cap (10 MB). |
| `SHUTDOWN_DRAIN_SEC` | `30` | In-flight drain window. |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Response-store entry cap. |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | Response-store byte cap (32 MB). |
| `RESPONSES_STORE_TTL_SEC` | `3600` | Response-store TTL. |
| `METRICS_PERSIST_SEC` | `60` | Metrics snapshot interval. |
| `FREE_ONLY` / `FREE_MODEL_ALLOWLIST` | `no` | Restrict to free models. |
| `DYNAMIC_ALIAS_TARGET` | *(none)* | Operator-bound alias target. |
| `COMPATIBILITY_LAYER` | `1` | Upstream dialect: `1` OpenAI, `2` Anthropic, `3` Auto Discovery. |
| `COMPATIBILITY_PROBE_TTL_SEC` | `300` | Cache TTL for auto-discovery probes (layer 3). |
| `LOAD_SHEDDING_ENABLED` | `false` | Shed load above `INFLIGHT_SOFT_CAP`. |
| `OPENROUTER_MANAGEMENT_TOKEN` | falls back to `BEARER_TOKEN` | Provisioning-API credential (openrouter). |
| `WRAPPER_ENV_FILE` | *(unset → `<provider>/.env`)* | Deterministic .env path for boot **and** runtime hot-reload watcher. |
| `WRAPPER_SKIP_DOTENV` | *(unset)* | Truthy disables dotenv load and reload watcher — **test isolation only**. |
| `NVIDIA_STREAM_USAGE_TELEMETRY` | *(unset)* | `1` opts NVIDIA streaming into `stream_options.include_usage`. Default off. |

### 9.2 Ownership Model
- **At boot**: OS environment wins over .env file
- **After startup**: Watched .env file is authoritative for variables it defines
- Variables never in any file snapshot are never touched (foreign ownership)
- Missing/valid-empty file = legitimate zero-variable generation
- Unreadable/corrupt file = keep last-known-good, visible failed status

### 9.3 API-Key Hot Swap (Normative — Final Audit 2026-11-15)

**Every active gateway MUST add, remove, replace, reorder and zero its upstream credentials WITHOUT a process restart.**

#### Watcher Requirements
- **Events handled**: in-place writes (`Write`), creates (`Create`), atomic renames (`Rename` with destination check), deletion (`Remove`)
- **Debounce**: 2 seconds (coalesces editor event bursts)
- **Watchdog**: 30 seconds without events → verify via stat, then trigger polling
- **Polling fallback**: 5 second interval, mtime-based (content-hash preferred)
- **Thread model**: Watcher thread ONLY signals via channel; reload executes on service event loop captured at startup — NEVER `get_event_loop()` from foreign thread

#### Reconciliation
- File-owned variables set/removed in `os.environ` per ownership model
- Foreign variables never modified
- Provider config rebuilt from authoritative .env snapshot

#### Key Pool Sync (`UpdateKeys`)
- **Identity**: HMAC-SHA256 hash of `api_key` (labels display-only)
- **State preserved**: CooldownUntil, Status, RPMWindow timestamps, InFlight counter, TotalRequests/TotalErrors
- **Retired keys**: Removed from acquisition; in-flight completes on own object
- **Duplicates in new list**: Deduped, first occurrence preserves state
- **Zero keys**: Valid generation, pool empty, requests fail honestly

#### Error Handling
- Corrupt/unreadable file → keep last-known-good config reference
- Validation failure → keep last-known-good
- Callback failure → keep last-known-good
- **Nothing partial ever applied**

#### Measured Reload Bound
- **≤ 5 seconds** on supported local filesystem
- Includes: debounce (2s) + service loop wake (≤500ms) + processing (<100ms)
- Logged with timing on every reload

#### Status Introspection
- Generation counter (monotonic)
- Last result: "ok" | "failed"
- Last error (if failed)
- Watcher mode: "watchdog" | "polling" | "stopped" | "disabled"
- Owned variable count

---

## §10 - Metrics Contract

### 10.1 Required Metrics
| Metric | Type | Labels |
|--------|------|--------|
| `gateway_requests_total` | Counter | provider, surface, method, status |
| `gateway_request_duration_seconds` | Histogram | provider, surface |
| `gateway_inflight_streams` | Gauge | provider |
| `gateway_key_pool_size` | Gauge | provider, status |
| `gateway_translation_total` | Counter | provider, from, to, status |
| `gateway_discovery_total` | Counter | provider, result |
| `gateway_plan_cache_hits_total` | Counter | provider |
| `gateway_plan_cache_misses_total` | Counter | provider |

### 10.2 Persistence
- Interval: 60s default (`METRICS_PERSIST_SEC`)
- Survives restart (JSON snapshot or SQLite)
- Written periodically, not only on graceful shutdown

---

## §11 - Error Codes

| Code | HTTP | Meaning |
|------|------|---------|
| `invalid_request` | 400 | Malformed request |
| `authentication_failed` | 401 | Invalid/missing token |
| `rate_limit_exceeded` | 429 | RPM exceeded |
| `model_not_found` | 404 | Model unavailable |
| `upstream_error` | 502 | Provider failure |
| `gateway_timeout` | 504 | Upstream timeout |
| `service_unavailable` | 503 | Load shedding / no keys |

---

## §12 - Compatibility Layers

| Layer | Value | Behavior |
|-------|-------|----------|
| OpenAI | 1 | Native OpenAI formats |
| Anthropic | 2 | Native Anthropic formats |
| Auto | 3 | Detect from Accept header |

---

## §13 - Hot Swap Acceptance Scenarios (Live Verification)

The following scenarios MUST pass for production readiness (per `tests/hot_swap_acceptance_test.go`):

| # | Scenario | Verification |
|---|----------|--------------|
| 1 | Add provider at runtime | New provider appears in `/health` |
| 2 | Remove provider at runtime | Provider removed, key pool cleaned |
| 3 | Replace key at runtime | Key updated, state preserved |
| 4 | Reorder providers | All providers present, order irrelevant |
| 5 | Zero providers (disable all) | 0 providers, service stays alive |
| 6 | Corrupt config → last known good | Providers unchanged, error logged |
| 7 | Watcher events (create, rename, delete) | All events trigger reload |
| 8 | State preservation (cooldown, RPM, in-flight) | Counters/blocks retained after reload |
| 9 | Reload bound ≤5s measured | Timing logged, all iterations pass |

Additional live scenarios (Python reference `hot_swap_acceptance.py`):
| # | Scenario | Status |
|---|----------|--------|
| 10 | Stream survives key removal | ⚠️ Not yet in Go tests |
| 11 | Retired key not reselected during retry | ⚠️ Not yet in Go tests |
| 12 | Concurrent retry during reload | ⚠️ Not yet in Go tests |
| 13 | Shutdown/restart clean boot | ✅ Verified |

---

## Compliance Checklist for Changes

Before merging any change, verify:

- [ ] All unit tests pass (`go test ./internal/...`)
- [ ] Streaming tests pass (`go test ./internal/streaming/...`)
- [ ] Simulation tests pass (`go test ./internal/gateway/... -run TestSimulation`)
- [ ] Discovery tests pass (`go test ./internal/discovery/...`)
- [ ] Parity tests pass (`go test ./tests/parity/...`)
- [ ] Hot swap tests pass (`go test ./tests/... -run TestHotSwap`)
- [ ] Build succeeds (`go build ./...`)
- [ ] No new parity violations introduced
- [ ] Contract clauses referenced in PR description
- [ ] Test coverage maintained for modified translation paths

---

## Appendix: Streaming Mode Definitions (22 Modes)

| Mode | Description | Contract Focus |
|------|-------------|----------------|
| normal | Standard SSE | Basic compliance |
| nospace | `data:value` no space | Parser tolerance |
| keepalive | Bare `data:\n\n` | Heartbeat handling |
| crlf | `\r\n\r\n` delimiters | CRLF normalization |
| tools | Parallel tool calls | Tool fragment reassembly |
| reasoning | reasoning_content before answer | Reasoning delta handling |
| reasoning_only | No text, only reasoning | Terminal events required |
| nofinish | No finish_reason | Implicit stop |
| noterminator | No trailing blank line | flushPartialFrame |
| midstream_error | {"error":...} mid-stream | Error surfacing |
| usage_after | Usage after finish | Retain for observability |
| empty | No content at all | [DONE] still emitted |
| unicode | Multibyte split | UTF-8 correctness |
| slow | Long idle gaps | Heartbeat emission |
| bigchunk | Many events/read | Buffer splitting |
| bytesplit | Byte-per-write | Harsh framing |
| comments | SSE comments + retry | Comment tolerance |
| dupfinish | Double finish_reason | No duplicate terminals |
| nullcontent | delta.content=null | Null handling |
| emptychoices | choices: [] | No IndexError |
| toolnoid | Tool without ID | Synthesize ID |
| longtool | Many arg fragments | JSON reassembly |

---

## Appendix: Hot Swap Timing Budget

| Phase | Budget | Notes |
|-------|--------|-------|
| File event → debounce start | ~0ms | Immediate |
| Debounce wait | **2000ms** | Fixed per §9.3 |
| Channel signal → service loop | ≤500ms | 500ms ticker interval |
| Config Load + Validate | <10ms | godotenv + validation |
| swapConfig + onConfigReload | <50ms | Mutex + provider updates |
| **Total worst-case** | **~2560ms** | **Within 5000ms bound** |
| Typical (measured) | <100ms | After debounce + ticker |

---

## Appendix: Provider-Specific Notes

### NVIDIA
- Richest surface: Chat, Responses, Messages, Rerank, Ranking, Images, Engines, Events
- Streaming: `stream_options.include_usage` opt-in via `NVIDIA_STREAM_USAGE_TELEMETRY`
- Defaults: HardLimitRPM=60, StreamSockReadTimeout=600s

### Nous
- Native discovery, curated models, dynamic aliases
- Ollama-compatible `/api/tags`
- Inline key pool in reference (Go uses shared keypool)

### OpenRouter
- Catalog API (`/catalog/*`), MCP (`/mcp/*`)
- Key management API (`/openrouter/keys/*`) requires management token
- Management token falls back to `OPENROUTER_MANAGEMENT_TOKEN` → `BEARER_TOKEN`

### Coarena
- Native discovery, dynamic aliases
- Concurrency limit (default 2)
- Stream heartbeat interval

### Frozen (Blackbox, Opencode)
- No key pool, no upstream calls
- Return 501 for unsupported surfaces