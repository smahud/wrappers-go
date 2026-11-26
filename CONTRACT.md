# wrappers-go Technical Contract

**Version:** 1.0.0
**Last Updated:** 2026-11-27
**Status:** Authoritative Specification

---

## 1. Purpose & Scope

This document defines the technical contract for wrappers-go, an enterprise-grade AI gateway providing unified access to multiple LLM providers through standard OpenAI and Anthropic API interfaces.

**Scope:** Complete system specification including APIs, behavior guarantees, error handling, performance requirements, and operational procedures.

---

## 2. System Requirements

### 2.1 Functional Requirements

| ID | Requirement | Priority |
|----|-------------|----------|
| FR-01 | Accept OpenAI Chat Completions API requests | P0 |
| FR-02 | Accept OpenAI Responses API requests | P0 |
| FR-03 | Accept Anthropic Messages API requests | P0 |
| FR-04 | Route requests to appropriate provider based on model | P0 |
| FR-05 | Translate between OpenAI and Anthropic protocols | P0 |
| FR-06 | Discover provider capabilities via evidence-based probing | P0 |
| FR-07 | Manage API key pools with least-effective-load selection | P0 |
| FR-08 | Enforce rate limits with cooldown policies | P0 |
| FR-09 | Store response history for `previous_response_id` continuity | P0 |
| FR-10 | Support hot configuration reload without restart | P0 |
| FR-11 | Expose Prometheus metrics and health endpoints | P0 |
| FR-12 | Graceful shutdown with request draining | P0 |

### 2.2 Non-Functional Requirements

| ID | Requirement | Target |
|----|-------------|--------|
| NFR-01 | Request latency (gateway overhead) | <10ms p99 |
| NFR-02 | Concurrent streaming connections | ≥1000 |
| NFR-03 | Hot reload bound | ≤5 seconds |
| NFR-04 | Graceful shutdown drain | ≤30 seconds (configurable) |
| NFR-05 | Memory usage (idle) | <100MB |
| NFR-06 | Availability | 99.9% (single instance) |
| NFR-06 | Data persistence | SQLite with atomic writes |

---

## 3. API Specification

### 3.1 Authentication

**Bearer Token (Primary):**
```
Authorization: Bearer <token>
```

**API Key (Alternative):**
```
x-api-key: <key>
```

**Validation Rules:**
- Constant-time comparison using `hmac.Equal`
- Fail-closed: missing/invalid token → 401
- No token configured → 503 Service Unavailable

### 3.2 Endpoints

#### 3.2.1 OpenAI Chat Completions
```
POST /v1/chat/completions
Content-Type: application/json
```

**Request:** `ChatCompletionRequest` (see Types)
**Response:** `ChatCompletionResponse` or SSE stream

**Behavior:**
- Non-streaming: Returns complete response
- Streaming: SSE with `data: ` frames, terminates with `data: [DONE]`
- Invalid JSON object → 400 `invalid_json`
- Rate limited → 429 `rate_limit_exceeded`

#### 3.2.2 OpenAI Responses
```
POST /v1/responses
GET /v1/responses/:id
DELETE /v1/responses/:id
POST /v1/responses/:id/cancel
```

**Behavior:**
- Supports `previous_response_id` for conversation continuity
- Response store: SQLite, bounded by entries/bytes/TTL
- Streaming: SSE with `response.output_text.delta` events

#### 3.2.3 Anthropic Messages
```
POST /v1/messages
POST /v1/messages/count_tokens
```

**Behavior:**
- System prompt as string or array
- Tool use/result blocks supported
- Streaming: SSE with `content_block_delta` events
- Token counting: Returns `input_tokens` only

#### 3.2.4 Embeddings
```
POST /v1/embeddings
```

**Providers:** NVIDIA, OpenRouter

#### 3.2.5 NVIDIA Specific
```
POST /v1/rerank
POST /v1/ranking
GET /v1/engines
GET /events
```

#### 3.2.6 OpenRouter Management
```
POST   /openrouter/keys
GET    /openrouter/keys
GET    /openrouter/keys/:id
PATCH  /openrouter/keys/:id
DELETE /openrouter/keys/:id
POST   /openrouter/keys/rotate
GET    /openrouter/keys/usage
```

**Auth:** Requires `OPENROUTER_MANAGEMENT_TOKEN` (falls back to `BEARER_TOKEN`)

### 3.3 Error Format

All errors follow RFC 7807-inspired format:

```json
{
  "error": {
    "type": "error_category",
    "message": "Human-readable description",
    "code": "specific_error_code",
    "param": "optional_parameter_name"
  }
}
```

**Error Categories:**
| Type | HTTP Status | Description |
|------|-------------|-------------|
| `invalid_request` | 400 | Malformed request |
| `invalid_json` | 400 | Non-object JSON body |
| `authentication_error` | 401 | Invalid/missing credentials |
| `rate_limit_exceeded` | 429 | Rate limit hit |
| `upstream_error` | 502 | Provider error |
| `model_not_found` | 404 | Model unavailable |
| `not_supported` | 501 | Feature not implemented |

---

## 4. Type Definitions

### 4.1 Chat Completions

```go
type ChatCompletionRequest struct {
    Model          string        `json:"model"`
    Messages       []ChatMessage `json:"messages"`
    Temperature    *float64      `json:"temperature,omitempty"`
    TopP           *float64      `json:"top_p,omitempty"`
    MaxTokens      *int          `json:"max_tokens,omitempty"`
    Stream         bool          `json:"stream,omitempty"`
    Tools          []Tool        `json:"tools,omitempty"`
    ToolChoice     interface{}   `json:"tool_choice,omitempty"`
}

type ChatMessage struct {
    Role       string      `json:"role"`        // system, user, assistant, tool
    Content    interface{} `json:"content"`     // string or []ContentPart
    Name       string      `json:"name,omitempty"`
    ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
}
```

### 4.2 Responses API

```go
type ResponsesRequest struct {
    Model             string      `json:"model"`
    Input             interface{} `json:"input"`              // string or []ResponseInput
    Instructions      string      `json:"instructions,omitempty"`
    PreviousResponseID string     `json:"previous_response_id,omitempty"`
    Stream            bool        `json:"stream,omitempty"`
    Tools             []Tool      `json:"tools,omitempty"`
}
```

### 4.3 Anthropic Messages

```go
type MessagesRequest struct {
    Model       string           `json:"model"`
    Messages    []AnthropicMessage `json:"messages"`
    System      interface{}      `json:"system,omitempty"` // string or []SystemContent
    MaxTokens   int              `json:"max_tokens"`
    Temperature *float64         `json:"temperature,omitempty"`
    Stream      bool             `json:"stream,omitempty"`
    Tools       []AnthropicTool  `json:"tools,omitempty"`
}
```

---

## 5. Provider Integration

### 5.1 Supported Providers

| Provider | Protocols | Features |
|----------|-----------|----------|
| NVIDIA | chat, responses, messages, rerank, ranking, embeddings, images | Full |
| Nous | chat, responses, messages, embeddings | Full |
| OpenRouter | chat, responses, messages, embeddings, key mgmt | Full |
| Coarena | chat, responses, messages | Full |
| Blackbox | (frozen) | Mock only |
| Opencode | (frozen) | Mock only |

### 5.2 Provider Interface

```go
type Provider interface {
    Name() string
    Capabilities() map[string]interface{}
    UpdateConfig(cfg *config.ProviderConfig) error
    
    ChatCompletions(ctx, key, req) (*ChatCompletionResponse, error)
    ChatCompletionsStream(ctx, key, req, http.ResponseWriter) error
    
    Responses(ctx, key, req) (*ResponsesResponse, error)
    ResponsesStream(ctx, key, req, http.ResponseWriter) error
    GetResponse(ctx, key, id) (*ResponsesResponse, error)
    
    Messages(ctx, key, req) (*MessagesResponse, error)
    MessagesStream(ctx, key, req, http.ResponseWriter) error
    
    Embeddings(ctx, key, req) (*EmbeddingsResponse, error)
    // ... other methods
}
```

### 5.3 Capability Discovery

**Evidence Sources (priority order):**
1. **Probe** - Live OPTIONS/HEAD/POST requests
2. **Catalog** - Provider `/models` endpoint
3. **Config** - Static provider configuration
4. **Cache** - Persisted evidence

**Evidence Grading:**
| Status | Meaning |
|--------|---------|
| `Supported` | Definitive 200 response |
| `Unsupported` | Definitive 404/405/501 |
| `Unavailable` | Auth/rate-limit/timeout |
| `Unknown` | No evidence |

**Fallback Rules:**
- Responses → Chat: ONLY for 404/405/501 on Responses
- Messages → Chat: ONLY for 404/405/501 on Messages
- Translation to any supported upstream protocol

---

## 6. Key Pool Management

### 6.1 Selection Algorithm

**Least-Effective-Load + Round-Robin Tie-Break:**
1. Filter available keys (not in cooldown, not blocked, under soft cap)
2. Select key with minimum in-flight requests
3. Round-robin among tied keys

### 6.2 Key States

| State | Transitions |
|-------|-------------|
| `Available` | → `InFlight` on acquire |
| `InFlight` | → `Available` on success, → `Cooldown` on retriable error |
| `Cooldown` | → `Available` after cooldown expires |
| `HardBlocked` | Manual/admin action only |

### 6.3 Cooldown Policy

**Triggers (retriable errors):**
- 401 Unauthorized
- 402 Payment Required
- 403 Forbidden
- 408 Request Timeout
- 409 Conflict
- 429 Too Many Requests
- 5xx Server Errors

**Non-Triggers (MUST NOT cooldown):**
- 400 Bad Request
- 404 Not Found
- 405 Method Not Allowed
- 413 Payload Too Large
- 415 Unsupported Media Type
- 422 Unprocessable Entity
- Model capacity errors (quota, overload, etc.)

**Cooldown Duration:**
- Base: 5 seconds
- Max: Configurable per provider (`KEY_COOLDOWN_MAX_SEC`, default 300s)
- Exponential backoff on repeated failures

---

## 7. Configuration System

### 7.1 Loading Priority

1. **OS Environment Variables** (highest)
2. **`.env` file** (via godotenv, no global pollution)
3. **Explicit `WRAPPER_ENV_FILE`** (overrides .env path)
4. **Defaults** (lowest)

### 7.2 Hot Reload

**Mechanism:**
- fsnotify for file events (Write, Create, Remove, Rename)
- 2-second debounce
- Watchdog: 30s no events → polling fallback (5s interval)
- Service event loop processes reloads (not watcher thread)

**Guarantees:**
- Reload bound ≤5 seconds (measured and logged)
- Corrupt config → fallback to last known good
- Atomic swap with preserved internal state

### 7.3 Validation

All configs validated on load and reload:
- Port range (1-65535)
- Auth tokens when required
- Positive timeouts and limits
- Provider-specific constraints

---

## 8. Response Store

### 8.1 Specification

| Parameter | Default | Description |
|-----------|---------|-------------|
| Max Entries | 200 | Per-tenant limit |
| Max Bytes | 32MB | Per-tenant limit |
| TTL | 1 hour | Entry expiration |

### 8.2 Behavior

- **Tenant Isolation:** Keys prefixed with HMAC of Bearer token
- **Atomic Updates:** `ON CONFLICT(id, tenant) DO UPDATE`
- **Background Cleanup:** Hourly expired entry removal
- **Stats Endpoint:** `/metrics` includes store stats

---

## 9. Metrics & Observability

### 9.1 Prometheus Metrics

| Metric | Type | Labels |
|--------|------|--------|
| `gateway_requests_total` | Counter | provider, surface, method, status |
| `gateway_request_duration_seconds` | Histogram | provider, surface |
| `gateway_inflight_streams` | Gauge | provider |
| `gateway_key_pool_size` | Gauge | provider, status |
| `gateway_discovery_total` | Counter | provider, result |
| `gateway_plan_cache_hits_total` | Counter | provider |
| `gateway_errors_total` | Counter | provider, surface, type |
| `gateway_model_outcomes_total` | Counter | provider, model, credential_hash, outcome |
| `gateway_streaming_bytes_total` | Counter | provider, path |
| `gateway_streaming_duration_seconds` | Histogram | provider, path |

### 9.2 Persistence

- Counters persisted every 60s (configurable)
- Atomic write via temp file + rename
- Loaded on startup for continuity

### 9.3 Health Endpoints

| Endpoint | Purpose |
|----------|---------|
| `GET /health` | Liveness + provider key status |
| `GET /ready` | Readiness (has available keys) |
| `GET /version` | Version info |

---

## 10. Streaming Protocol

### 10.1 SSE Format

```
data: {"event": "type", "data": {...}}
data: [DONE]
```

### 10.2 Disconnect Handling

- Client disconnect → cancel upstream request
- Upstream error → send error frame, close stream
- Timeout → `StreamIdleTimeout` (default 30s)

### 10.3 Frame Validation

- Each frame: `data: <json>\n\n`
- Final frame: `data: [DONE]\n\n`
- Duplicate/missing `[DONE]` → client-side handling

---

## 11. Security

### 11.1 Authentication
- Constant-time token comparison
- Fail-closed: no config → 503
- Tenant isolation via HMAC token hash

### 11.2 Input Validation
- Max body size: 10MB (configurable)
- JSON-only content type
- Non-object JSON → 400 `invalid_json`

### 11.3 Rate Limiting
- Token bucket per client IP
- Configurable RPM and cooldown
- Headers: `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `Retry-After`

### 11.4 Secrets Management
- API keys never logged (hashed display only)
- SQLite response store: no encryption at rest
- TLS termination at reverse proxy (recommended)

---

## 12. Deployment Requirements

### 12.1 Infrastructure

| Component | Requirement |
|-----------|-------------|
| Go Runtime | 1.21+ |
| SQLite3 | 3.35+ (bundled) |
| Reverse Proxy | nginx/Traefik for TLS |
| File Descriptors | ≥65536 |
| Memory | 256MB minimum |

### 12.2 Environment Variables

**Required:**
- `BEARER_TOKEN` - Authentication secret
- At least one provider with `ENABLED=true` and `API_KEY`

**Recommended:**
- `ADMIN_TOKEN` - Admin endpoint access
- `OPENROUTER_MANAGEMENT_TOKEN` - Key management
- `DATA_DIR` - Persistent volume path

---

## 13. Testing Requirements

### 13.1 Test Categories

| Category | Coverage | Tool |
|----------|----------|------|
| Unit | All internal packages | `go test` |
| Integration | Gateway + mock providers | `go test ./internal/gateway` |
| Simulation | 1M+ combinations | `TestSimulation_1M_Combinations` |
| Soak | Long-running load | `tests/soak` |

### 13.2 Acceptance Criteria

- Unit tests: 100% pass
- Integration tests: 100% pass
- Simulation: ≥95% pass rate
- No data races (`go test -race`)
- No memory leaks (soak test stable)

---

## 14. Versioning & Compatibility

### 13.1 API Versioning
- Current: v1 (path prefix `/v1/`)
- Breaking changes require new version path

### 13.2 Configuration Compatibility
- New fields: optional with defaults
- Removed fields: deprecated → removed in next major
- Hot reload preserves unknown fields

---

## 15. Operational Procedures

### 15.1 Startup
1. Validate config (`wrappers-go -dry-run`)
2. Start service
3. Verify `/health` and `/ready`
4. Check provider status in `/health`

### 15.2 Configuration Change
1. Edit `.env` file
2. Wait ≤5s for reload
3. Verify `/health` shows new config
4. Check logs for reload confirmation

### 15.3 Key Rotation
1. Admin: `POST /admin/providers/:name/keys`
2. Or OpenRouter: `POST /openrouter/keys/rotate`
3. Old keys auto-cooldown, new keys active immediately

### 15.4 Graceful Shutdown
1. Send SIGTERM
2. Stop accepting new requests
3. Drain in-flight (≤30s configurable)
4. Persist metrics snapshot
5. Close connections

---

## 16. Change Log

| Version | Date | Changes |
|---------|------|---------|
| 1.0.0 | 2026-11-27 | Initial production release |

---

## Appendix A: Error Code Reference

| Code | HTTP | Description |
|------|------|-------------|
| `invalid_json` | 400 | Request body not a JSON object |
| `empty_body` | 400 | Request body is empty |
| `body_too_large` | 413 | Exceeds `MAX_REQUEST_BYTES` |
| `missing_credentials` | 401 | No auth provided |
| `invalid_token` | 401 | Bearer token mismatch |
| `invalid_api_key` | 401 | API key not in allowlist |
| `rate_limit_exceeded` | 429 | Client IP rate limited |
| `no_keys_available` | 503 | All provider keys exhausted |
| `model_not_found` | 404 | Requested model unavailable |
| `upstream_error` | 502 | Provider returned error |
| `not_supported` | 501 | Endpoint not implemented |

---

## Appendix B: Configuration Reference

See [README.md](README.md#configuration-reference) for complete environment variable reference.

---

*This contract is the authoritative specification. Implementation must conform exactly. Deviations require contract amendment.*