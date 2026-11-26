# WRAPPER_CONTRACT.md - Enterprise Compliance Contract

This document defines the behavioral contract for wrappers-go. All implementations MUST comply.

## Version
1.0.0

## Scope
Applies to all protocol translation, streaming, discovery, and gateway components.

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
- Max request size: 10MB default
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
- Interval: 15s default, configurable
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

---

## §7 - Response Store Contract

### 7.1 previous_response_id
- Store response on creation (async, off hot path)
- Retrieve by ID for continuation
- TTL: 1 hour default
- Max entries: 200 default
- Max bytes: 32MB default

### 7.2 Persistence
- SQLite with WAL mode
- Atomic writes
- LRU eviction on limits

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

## §9 - Metrics Contract

### 9.1 Required Metrics
| Metric | Type | Labels |
|--------|------|--------|
| gateway_requests_total | Counter | provider, surface, method, status |
| gateway_request_duration_seconds | Histogram | provider, surface |
| gateway_inflight_streams | Gauge | provider |
| gateway_key_pool_size | Gauge | provider, status |
| gateway_translation_total | Counter | provider, from, to, status |
| gateway_discovery_total | Counter | provider, result |
| gateway_plan_cache_hits_total | Counter | provider |
| gateway_plan_cache_misses_total | Counter | provider |

### 9.2 Persistence
- Interval: 60s default
- Survives restart

---

## §10 - Test Requirements

### 10.1 Unit Tests
- All translation functions: 100% coverage
- Streaming state machines: all 22 modes
- Error paths: mid-stream, timeout, 4xx, 5xx

### 10.2 Simulation Tests
- 1M combination matrix (default)
- All providers × surfaces × stream modes × streaming modes × compat layers × auth × key states × error types × qualifications × prev_resp_id × tool_calling

### 10.3 Streaming Tests
- All 22 modes validated
- Contract compliance checker
- Frame validator

### 10.4 Parity Tests (CI Guards)
- R-04: No loop variable shadowing
- R-06: No unguarded choices indexing
- Sentinel heartbeat (not wait-for)
- Shared cooldown helper

### 10.5 Soak Tests
- 24h continuous traffic
- Key rotation
- Config reload under load

---

## §11 - Error Codes

| Code | HTTP | Meaning |
|------|------|---------|
| invalid_request | 400 | Malformed request |
| authentication_failed | 401 | Invalid/missing token |
| rate_limit_exceeded | 429 | RPM exceeded |
| model_not_found | 404 | Model unavailable |
| upstream_error | 502 | Provider failure |
| gateway_timeout | 504 | Upstream timeout |
| service_unavailable | 503 | Load shedding / no keys |

---

## §12 - Compatibility Layers

| Layer | Value | Behavior |
|-------|-------|----------|
| OpenAI | 1 | Native OpenAI formats |
| Anthropic | 2 | Native Anthropic formats |
| Auto | 3 | Detect from Accept header |

---

## Compliance Checklist for Changes

Before merging any change, verify:

- [ ] All unit tests pass (`go test ./internal/...`)
- [ ] Streaming tests pass (`go test ./internal/streaming/...`)
- [ ] Simulation tests pass (`go test ./internal/gateway/... -run TestSimulation`)
- [ ] Discovery tests pass (`go test ./internal/discovery/...`)
- [ ] Parity tests pass (`go test ./tests/parity/...`)
- [ ] Build succeeds (`go build ./...`)
- [ ] No new parity violations introduced
- [ ] Contract clauses referenced in PR description
- [ ] Test coverage maintained for modified translation paths

---

## Appendix: Streaming Mode Definitions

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