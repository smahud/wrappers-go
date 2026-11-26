# Python vs Go Wrapper Implementation Audit Report

**Date**: 2026-11-26  
**Scope**: Shared modules comparison - auth, sse, body_guard, translations, middleware, model_state, base_wrapper  
**Python Source**: `/root/wrapper`  
**Go Source**: `/root/project/wrappers-go`

---

## Executive Summary

| Module | Go Equivalent? | Behavior 1:1? | Priority | Status |
|--------|----------------|---------------|----------|--------|
| **auth** | ✅ Yes | ❌ Partial | **CRITICAL** | Major gaps in token rotation, multi-token extraction, public path logic |
| **sse** | ✅ Yes | ❌ Partial | **HIGH** | Different architecture (parser vs iterator), missing sentinel-task idle pattern |
| **body_guard** | ✅ Yes | ✅ Mostly | **MEDIUM** | Different middleware style (ASGI vs Gin), missing exact path allowlist |
| **translations** | ✅ Yes | ❌ Partial | **HIGH** | Missing DSML parsing, thinking signatures, streaming state machines |
| **middleware** | ✅ Yes | ❌ Partial | **HIGH** | Different framework (ASGI vs Gin), missing graceful shutdown, header sanitization |
| **model_state** | ⚠️ Partial | ❌ No | **CRITICAL** | Completely different architecture (SQLite store vs registry+discovery) |
| **base_wrapper** | ⚠️ Partial | ❌ No | **CRITICAL** | Different architecture (class-based vs gateway), missing key pool, rate limiting |

---

## Detailed Module Comparison

### 1. AUTH MODULE

#### Python (`/root/wrapper/common/auth.py`)
- **Key Features**:
  - `bearer_token(env_var)` - reads from os.environ on EVERY call (B-29 fix: hot-reload support)
  - `auth_disabled()` / `require_auth()` - explicit DISABLE_AUTH and REQUIRE_AUTH flags
  - `extract_client_tokens(headers)` - extracts BOTH `Authorization: Bearer` AND `x-api-key`
  - `tokens_match()` - constant-time comparison with UTF-8 encoding (B-30 fix: non-ASCII safe)
  - `check_auth(headers, env_var, surface)` - canonical auth decision returning `AuthResult`
  - `is_public_path(path, method, public_any, public_get, get_prefixes)` - EXACT match + method gating (B-27 fix)
  - `response_store_principal()` - SHA-256 of token for response store namespace (H-14)
  - Fail-closed by default when BEARER_TOKEN unset (B-28 fix)

#### Go (`/root/project/wrappers-go/internal/common/auth.go`)
- **Key Features**:
  - `AuthConfig` struct with `BearerToken`, `APIKeys`, `PublicPaths`
  - `NewAuthConfig()` - reads from env once at startup (NO hot-reload)
  - `Authenticate(r *http.Request)` - returns (principal, error), checks Bearer then x-api-key
  - `VerifyToken()` / `VerifyAPIKey()` - uses `subtle.ConstantTimeCompare` (good)
  - `IsPublicPath(path, method)` - exact match but NO method-gating for GET prefixes
  - `HashToken()` - HMAC-SHA256 with fixed salt
  - No `require_auth()` equivalent (fail-open by default if no token)
  - No `response_store_principal()` equivalent
  - No `DISABLE_AUTH` / `REQUIRE_AUTH` env var support

#### GAPS (CRITICAL)
| Feature | Python | Go | Impact |
|---------|--------|-----|--------|
| Hot-reload token rotation (B-29) | ✅ Reads env on every call | ❌ Reads once at startup | Revoked tokens stay valid until restart |
| Fail-closed default (B-28) | ✅ REQUIRE_AUTH=true default | ❌ No REQUIRE_AUTH support | Unconfigured auth = open relay |
| Dual credential extraction | ✅ Both headers independently | ✅ Both checked | - |
| Non-ASCII safe compare (B-30) | ✅ UTF-8 encode + hmac | ✅ subtle.ConstantTimeCompare | - |
| Public path method gating (B-27) | ✅ Exact + method + GET prefixes | ❌ Exact only, no GET prefix | POST to `/v1/models` bypasses auth |
| Response store principal (H-14) | ✅ SHA-256 token namespace | ❌ Missing | Cross-wrapper continuity broken |
| DISABLE_AUTH flag | ✅ Supported | ❌ Missing | Cannot run open LAN mode |

---

### 2. SSE MODULE

#### Python (`/root/wrapper/common/sse.py`)
- **Architecture**: Async iterator wrapper with sentinel-task pattern
- **Key Features**:
  - `iter_chunks_with_idle(resp, idle_sec)` - yields `IDLE` sentinel during silence
  - `ClosingStreamingResponse` - proper cleanup on transport failure/cancellation
  - `normalize_sse_newlines()` - CRLF → LF normalization (nous N-08 fix)
  - **B-08 Fix**: Uses retained task + `asyncio.wait()` NOT `asyncio.wait_for()` - distinguishes idle from dead upstream
  - ContextVar `_response_reads` for read task ownership tracking

#### Go (`/root/project/wrappers-go/internal/streaming/sse.go`)
- **Architecture**: Full SSE parser with 22 streaming mode handlers
- **Key Features**:
  - `SSEParser` - streaming parser with buffer, frame channels, idle timer
  - `StreamProcessor` - mode-aware processing with callbacks
  - `NativeStreamProcessor` - passthrough mode preserving raw bytes
  - `StreamingModeHandler` - 22 mode-specific handlers (tools, reasoning, keepalive, etc.)
  - `BoundedReader` - bounded buffering with backpressure
  - `SSEEventBuilder` - event construction helpers
  - Heartbeat via timer callback `emitHeartbeat()`
  - CRLF normalization in parser

#### GAPS (HIGH)
| Feature | Python | Go | Impact |
|---------|--------|-----|--------|
| Sentinel-task idle detection (B-08) | ✅ Retained task + wait | ❌ Timer-based heartbeat | Cannot distinguish idle vs dead upstream |
| ContextVar read ownership | ✅ `_response_reads` | ❌ No equivalent | Resource leaks on cancellation |
| ClosingStreamingResponse | ✅ Proper aclose cleanup | ❌ Different pattern | Transport failure handling differs |
| Streaming mode coverage | ❌ Basic only | ✅ 22 modes comprehensive | Go exceeds Python here |
| Parser vs Iterator | Iterator wrapper | Full parser | Different integration points |

---

### 3. BODY_GUARD MODULE

#### Python (`/root/wrapper/common/body_guard.py`)
- **Architecture**: Pure ASGI middleware
- **Key Features**:
  - `JSONBodyGuard` - buffers request, validates JSON is object (R-01 fix)
  - `_ALLOW_NON_OBJECT_PATHS` - opt-out for future batch endpoints
  - `_JSON_INFERENCE_PATHS` - known inference routes that ALWAYS consume JSON
  - Content-Type check with inference path override
  - Rejects non-object JSON with provider-shaped 400 (Anthropic vs OpenAI)
  - Proper body replay (single chunk, no synthetic disconnect)

#### Go (`/root/project/wrappers-go/internal/common/body_guard.go`)
- **Architecture**: Gin middleware + stdlib http.Handler
- **Key Features**:
  - `BodyGuardMiddleware(cfg)` - Gin middleware for content-type + size limit
  - `BodyGuard(cfg, next)` - stdlib http.Handler wrapper
  - `ParseJSONBody(r, target)` - validates JSON is object (R-01)
  - `ParseJSONBodyMax(r, target, maxSize)` - with size limit
  - `BodyGuardConfig` - MaxBodySize, AllowedTypes, RequireJSON, PreserveRawBody
  - Raw body preservation via context

#### GAPS (MEDIUM)
| Feature | Python | Go | Impact |
|---------|--------|-----|--------|
| Inference path Content-Type override | ✅ `_JSON_INFERENCE_PATHS` | ❌ Missing | Non-JSON Content-Type on `/v1/chat/completions` bypasses guard |
| Allow non-object paths opt-out | ✅ `_ALLOW_NON_OBJECT_PATHS` | ❌ Missing | Cannot add batch endpoints later |
| Provider-shaped error envelopes | ✅ Anthropic vs OpenAI | ❌ Generic 400 | SDK compatibility |
| Single-chunk replay (no double-request) | ✅ Careful implementation | ❌ Different approach | Potential middleware conflicts |
| ASGI vs Gin | ASGI native | Gin middleware | Framework lock-in |

---

### 4. TRANSLATIONS MODULE

#### Python (`/root/wrapper/common/translations/shared.py`)
- **Scope**: Comprehensive cross-protocol translation
- **Key Features**:
  - **Request Translation**: `openai_chat_to_anthropic_request()`, `anthropic_to_openai_response()`, `openai_to_anthropic_response()`
  - **Response Translation**: Full response conversion with tool calls, reasoning, thinking
  - **Streaming Translation**: `stream_anthropic_to_openai()` - async generator
  - **DSML Parsing**: `parse_dsml_from_text()` - MiniMax tool markup extraction
  - **Thinking Tags**: `extract_inline_thinking()`, `strip_trailing_think_tags()`, `thinking_signature()`
  - **Orphan Tool Repair**: `repair_orphan_tool_messages()`
  - **Responses API**: `responses_output_to_assistant_message()`, `remember_responses_stream()`
  - **Cache Control Strip**: `strip_cache_control()`
  - **Error Normalization**: `normalize_upstream_error()` - unwraps nested JSON
  - **Retry-After Parsing**: `parse_retry_after()` - header + body + RFC1123 date
  - **Retriable Status**: `is_retriable_status()` - 429, 5xx, 408, 409
  - **Model Capacity Detection**: `looks_model_capacity_error()`, `looks_model_scoped_forbidden()`
  - **Cooldown Policy**: `should_cooldown_key()` - unified across wrappers (B-21 fix)
  - **Header Forwarding**: `build_forward_headers()` - transparent proxy, hop-by-hop filtering
  - **Header Sanitization**: `sanitize_header_value()` - CRLF injection prevention

#### Go (`/root/project/wrappers-go/internal/compatibility/translator.go`)
- **Scope**: Request/Response + Streaming translation
- **Key Features**:
  - **Request Translation**: `ChatToMessages()`, `MessagesToChat()`, `ResponsesToChat()`, `ChatToResponses()`, `ResponsesToMessages()`, `MessagesToResponses()`
  - **Response Translation**: `ResponsesToChatResponse()`, `ChatToResponsesResponse()`, `ChatResponseToMessages()`, `MessagesResponseToChat()`
  - **Streaming State Machines**: `AnthropicStreamState` (Chat→Anthropic), `ResponsesStreamState` (Responses streaming)
  - **Streaming Translation**: `ProcessChatChunk()`, `ProcessResponsesEvent()` with emit callbacks
  - **Heartbeat**: `HeartbeatEmitter`, `startHeartbeat()` sentinel pattern
  - **SSE Writing**: `WriteSSE()` helper
  - **Content Block State**: `ContentBlockState` tracking (index, type, started, closed)
  - **Thinking/Reasoning**: Basic thinking delta handling
  - **Tool Calls**: Streaming tool call assembly with `input_json_delta`

#### GAPS (HIGH)
| Feature | Python | Go | Impact |
|---------|--------|-----|--------|
| DSML parsing (MiniMax) | ✅ `parse_dsml_from_text()` | ❌ Missing | Tool calls leaked as text |
| Thinking tags extraction | ✅ `extract_inline_thinking()` | ❌ Missing | Inline thinking not extracted |
| Thinking signature | ✅ `thinking_signature()` | ❌ Missing | Anthropic thinking blocks invalid |
| Orphan tool repair | ✅ `repair_orphan_tool_messages()` | ❌ Missing | Broken history crashes upstream |
| Responses stream persistence | ✅ `remember_responses_stream()` | ❌ Missing | Response store continuity broken |
| Cache control stripping | ✅ `strip_cache_control()` | ❌ Missing | NVIDIA NIM validation errors |
| Error normalization | ✅ `normalize_upstream_error()` | ❌ Missing | Double-encoded errors leak |
| Retry-After parsing | ✅ Full (header+body+date) | ❌ Missing | Incorrect cooldown durations |
| Model capacity detection | ✅ `looks_model_capacity_error()` | ❌ Only string matching | Keys cooled for model issues |
| Model-scoped 403 detection | ✅ `looks_model_scoped_forbidden()` | ❌ Missing | Keys cooled for harness-gated models |
| Header forwarding | ✅ `build_forward_headers()` | ❌ Missing | Protocol extensions dropped |
| Header sanitization | ✅ `sanitize_header_value()` | ❌ Partial in body_guard | CRLF injection risk |
| Anthropic→OpenAI streaming | ✅ `stream_anthropic_to_openai()` | ❌ Missing | Protocol translation incomplete |
| Streaming error frames (B-07) | ✅ Proper error event emission | ✅ Has error handling | - |
| Duplicate [DONE] prevention (R-06) | ✅ `saw_done` tracking | ❌ Missing | Corrupt terminal frames |

---

### 5. MIDDLEWARE MODULE

#### Python (`/root/wrapper/common/middleware.py`)
- **Architecture**: Pure ASGI middleware classes
- **Key Features**:
  - `RequestSizeLimiter` - ASGI middleware, buffers at most limit, checks Content-Length + actual bytes
  - `setup_graceful_shutdown()` - SIGTERM/SIGINT handlers with callback
  - `sanitize_header_value()` - CRLF + control char removal (BUG-SEC2)

#### Go (`/root/project/wrappers-go/internal/gateway/gateway.go` - middleware functions)
- **Architecture**: Gin middleware functions
- **Key Features**:
  - `requestIDMiddleware()` - X-Request-ID generation/propagation
  - `processTimeMiddleware()` - X-Process-Time header
  - `metricsMiddleware()` - Prometheus metrics recording
  - `bodyGuardMiddleware()` - wraps `common.BodyGuardMiddleware`
  - `rateLimitMiddleware()` - per-IP token bucket with cooldown
  - `optionalAuth()` / `requireAuth()` / `requireAdminAuth()` - auth middleware chain
  - CORS via `gin-contrib/cors`
  - Recovery via `gin.Recovery()`

#### GAPS (HIGH)
| Feature | Python | Go | Impact |
|---------|--------|-----|--------|
| Graceful shutdown handlers | ✅ `setup_graceful_shutdown()` | ❌ Missing | Kubernetes SIGTERM not handled |
| Request size limiting | ✅ ASGI `RequestSizeLimiter` | ✅ Via BodyGuard | - |
| Header sanitization | ✅ `sanitize_header_value()` | ❌ Missing | Header injection risk |
| ASGI middleware chain | Native | Gin middleware | Framework lock-in |
| Per-request latency tracking | ✅ In middleware | ✅ In middleware | - |
| Request ID propagation | Manual | Middleware | Different approach |

---

### 6. MODEL_STATE MODULE

#### Python (`/root/wrapper/common/model_state.py`)
- **Architecture**: Single `ModelStateStore` class with SQLite
- **Key Features**:
  - **Catalog Persistence**: `upsert_catalog()`, `get_catalog()`, `get_ids()` with TTL
  - **Account-Scoped Status**: `record_status()`, `status_map()`, `effective_status_map()`
  - **Mixed State Handling**: Returns "mixed" when accounts differ, `effective_status_for()` picks available
  - **Context Observations**: `record_context_limit()`, `context_observations()` - numeric rejection evidence
  - **Hard Negative Fast-Fail**: `recent_negative_scopes()` - 404/410 per account scope (R-DEAD1)
  - **Error Classification**: `record_error()` with `classify_provider_error()`
  - **Schema Migration**: Version 4 with migration framework
  - **Event Log**: `model_state_events` table with pruning
  - **Catalog Envelopes**: Raw provider response caching
  - **Async Wrappers**: `record_status_async()`, `upsert_catalog_async()`
  - **Credential Fingerprinting**: SHA-256 for account scope

#### Go (`/root/project/wrappers-go/internal/registry/registry.go` + `internal/discovery/discovery.go`)
- **Architecture**: Split into `Registry` (model metadata) + `Discovery Manager` (capabilities/evidence)
- **Registry Features**:
  - `Model` struct with canonical_id, provider, upstream_id, metadata, capabilities, protocols
  - `AddOrUpdateModel()`, `GetModel()`, `ListModels()`
  - `RecordOutcome()` - latency, tokens, error tracking
  - SQLite with WAL mode, connection pooling
  - Migration from Python SQLite (`MigrateFromPython()`)
- **Discovery Features**:
  - `ProtocolCapability` - provider/model/credential scoped with evidence
  - `RoutePlan` - compiled routing with mode (native/translate/unavailable)
  - Evidence-based with `Evidence` struct (source, scope, timestamp, result, confidence)
  - Persistence layer with `CapabilityEvidenceRecord`
  - Probing with `Prober` (provider-level + model-level)
  - Catalog fetching with `CatalogFetcher`
  - Plan compilation with fallback logic (Responses→Chat only on 404/405/501)
  - Invalidation on config change (provider/model/credential)

#### GAPS (CRITICAL)
| Feature | Python | Go | Impact |
|---------|--------|-----|--------|
| Unified model state store | ✅ Single `ModelStateStore` | ❌ Split Registry+Discovery | Inconsistent state view |
| Account-scoped availability | ✅ `status_map()` per account | ❌ Credential-hash scoped only | Multi-tenant isolation weaker |
| Mixed state resolution | ✅ "mixed" + `effective_status_for()` | ❌ No equivalent | Cannot resolve conflicts |
| Context limit observations | ✅ `record_context_limit()` | ❌ Missing | No numeric rejection evidence |
| Hard negative fast-fail | ✅ `recent_negative_scopes()` | ❌ Missing | No per-account 404 fast-path |
| Error classification | ✅ `classify_provider_error()` | ❌ Missing | Generic error handling |
| Catalog TTL + expiry | ✅ `expires_at`, `is_listed` | ❌ Different model | Stale catalog behavior differs |
| Schema migration framework | ✅ Versioned migrations | ❌ No migrations | Schema evolution blocked |
| Event log + pruning | ✅ `model_state_events` + prune | ❌ Only persistence stats | No audit trail |
| Catalog envelopes | ✅ Raw response caching | ❌ Missing | Cannot replay catalog |
| Credential fingerprinting | ✅ `credential_fingerprint()` | ⚠️ `HashCredential()` | Different hash format |

---

### 7. BASE_WRAPPER MODULE

#### Python (`/root/wrapper/common/base_wrapper.py`)
- **Architecture**: `BaseWrapper` class - subclass per provider (~100 lines)
- **Key Features**:
  - **KeyPool**: Multi-key rotation with per-key RPM, 429 cooldown, model-scoped blocks
  - **RateLimiter**: Per-IP RPM limiting (thread-safe)
  - **Standard Routes**: `/health`, `/ready`, `/version`, `/metrics`, `/metrics/prom`, `/dashboard`, `/api/tags`, `/v1/models`
  - **Auth Middleware**: Dual Authorization + x-api-key via shared auth
  - **Proxy Loop**: `proxy_request_with_pool()` - multi-key retry with Retry-After parsing
  - **Stream Passthrough**: Heartbeat-aware SSE via shared sse module
  - **Transparent Headers**: `build_forward_headers()` - swap Authorization, forward rest
  - **Anti-Rate-Limit**: 429 → rotate key, client never sees 429 unless all exhausted
  - **Anti-4xx/5xx**: Retry retriable across all keys
  - **SDK Compatibility**: OpenAI + Anthropic + Ollama + Responses
  - **Dashboard Public**: No auth on `/dashboard`, `/metrics`
  - **Hot Reload**: .env watcher re-syncs key pool

#### Go (`/root/project/wrappers-go/internal/gateway/gateway.go`)
- **Architecture**: `Gateway` struct - single instance manages all providers
- **Key Features**:
  - **Provider Management**: Multiple providers in one gateway
  - **KeyPool**: `internal/keypool/pool.go` - least-effective-load + round-robin, RPM window, cooldown
  - **Discovery**: `internal/discovery/` - protocol/model discovery with evidence
  - **Registry**: `internal/registry/` - model metadata persistence
  - **Translator**: `internal/compatibility/` - cross-protocol translation
  - **Response Store**: `internal/storage/` - previous_response_id continuity
  - **Routes**: All Python routes + Responses API, Images, Rerank, Embeddings, OpenRouter catalog
  - **Middleware Chain**: CORS, Recovery, RequestID, ProcessTime, Metrics, Auth, RateLimit, BodyGuard
  - **Hot Reload**: Config watcher with `ProcessPendingReload()` ≤5s bound
  - **Load Shedding**: Configurable in-flight soft cap
  - **Graceful Drain**: `WaitForDrain()` with context timeout
  - **Background Tasks**: `StartBackgroundTask()` with task registry
  - **Prometheus Metrics**: Comprehensive counters/histograms

#### GAPS (CRITICAL)
| Feature | Python | Go | Impact |
|---------|--------|-----|--------|
| Per-wrapper subclassing | ✅ ~100 lines per wrapper | ❌ Single gateway | Different deployment model |
| KeyPool model-scoped blocks | ✅ `block_model()` per model | ❌ Only key-level cooldown | 429 on model A blocks model B |
| Transparent header forwarding | ✅ `build_forward_headers()` | ❌ Missing in proxy path | Protocol extensions dropped |
| Heartbeat-aware streaming | ✅ Shared SSE sentinel-task | ⚠️ Timer-based in streaming | Idle vs dead distinction lost |
| Retry-After parsing | ✅ Shared `parse_retry_after()` | ❌ Missing in keypool | Incorrect cooldown on 429 |
| Public dashboard/metrics | ✅ No auth required | ✅ Via optionalAuth | - |
| Hot reload key pool | ✅ .env watcher | ✅ Config watcher | - |
| Multi-provider routing | ❌ Single provider per wrapper | ✅ Unified gateway | Go exceeds Python |
| Response store (H-14) | ❌ Partial in nous only | ✅ Full implementation | Go exceeds Python |
| Previous_response_id | ❌ Nous only | ✅ All providers | Go exceeds Python |

---

## Priority Classification

### CRITICAL (Contract Violations - Must Fix Before Production)

1. **Auth Module**
   - Fail-open when BEARER_TOKEN unset (B-28) - Go has no REQUIRE_AUTH
   - No hot-reload token rotation (B-29) - Go reads once at startup
   - Public path method gating missing (B-27) - POST to `/v1/models` bypasses auth
   - No response store principal (H-14) - Cross-wrapper continuity broken

2. **Model State Module**
   - Completely different architecture - no unified store
   - No account-scoped availability resolution
   - No hard negative fast-fail (R-DEAD1)
   - No context limit observations
   - No error classification

3. **Base Wrapper / KeyPool**
   - No model-scoped key blocks - 429 on one model blocks all models
   - No transparent header forwarding
   - No shared Retry-After parsing
   - Different deployment model (subclass vs single gateway)

### HIGH (Major Feature Gaps)

4. **Translations Module**
   - Missing DSML parsing, thinking tags, thinking signatures
   - No orphan tool repair
   - No cache control stripping
   - No retry-after parsing
   - No model capacity/scoped 403 detection
   - No header forwarding/sanitization
   - No Anthropic→OpenAI streaming translation
   - No duplicate [DONE] prevention (R-06)

5. **SSE Module**
   - No sentinel-task idle detection (B-08) - timer-based only
   - No ContextVar read ownership tracking
   - Different architecture prevents drop-in replacement

6. **Middleware Module**
   - No graceful shutdown handlers
   - No header sanitization (BUG-SEC2)

### MEDIUM (Minor Differences)

7. **Body Guard Module**
   - Missing inference path Content-Type override
   - Missing allow non-object paths opt-out
   - Generic error envelopes vs provider-shaped
   - Framework difference (ASGI vs Gin)

### LOW (Enhancements - Go Exceeds Python)

8. **SSE Streaming Modes** - Go has 22 mode handlers vs Python basic
9. **Multi-provider Gateway** - Go unified vs Python single-wrapper
10. **Response Store** - Go full implementation vs Python partial
11. **Discovery/Registry** - Go evidence-based with persistence vs Python basic
12. **Prometheus Metrics** - Go comprehensive vs Python basic
13. **Hot Reload Bound** - Go ≤5s bound vs Python unbounded

---

## Recommendations

### Immediate (Block Production)

1. **Port Python auth.py to Go** - Exact behavioral parity for B-27, B-28, B-29, B-30, H-14
2. **Implement model-scoped key blocks** in keypool - Critical for multi-model providers
3. **Add transparent header forwarding** to proxy path - Protocol compliance
4. **Implement Retry-After parsing** in common - Correct cooldown behavior
5. **Port thinking tags + DSML parsing** - Required for reasoning models

### Short-term (v1.0)

6. **Unify model state** - Either port ModelStateStore or enhance Registry+Discovery to match
7. **Add sentinel-task SSE idle detection** - Fix B-08 parity
8. **Implement graceful shutdown** - Kubernetes compliance
9. **Add header sanitization middleware** - Security fix
10. **Port orphan tool repair + cache control strip** - Upstream compatibility

### Medium-term (v1.1)

11. **Add Anthropic→OpenAI streaming translation** - Full protocol coverage
12. **Implement duplicate [DONE] prevention** - R-06 compliance
13. **Add model capacity detection to cooldown** - B-21 parity
14. **Migrate Python model-state.db** - Use Go migration tool

### Long-term (v2.0)

15. **Consider unified architecture** - Single gateway vs per-wrapper deployment
16. **Comprehensive test parity** - 1M+ combination simulation

---

## Test Simulation Requirements

To verify 1:1 parity, the following test matrix must pass (1M+ combinations):

| Dimension | Values | Combinations |
|-----------|--------|--------------|
| Providers | nvidia, nous, openrouter, coarena, blackbox, opencode | 6 |
| Protocols | chat, responses, messages | 3 |
| Auth Modes | Bearer, x-api-key, none (DISABLE_AUTH), missing (REQUIRE_AUTH) | 4 |
| Streaming | true, false | 2 |
| Models | 50+ per provider | 50 |
| Key States | available, cooldown, hard_blocked, model_blocked | 4 |
| Error Types | 401, 403, 429, 500, 503, model_capacity, model_scoped_403 | 7 |
| SSE Modes | 22 streaming modes | 22 |
| Translations | 6 directions × streaming/non-streaming | 12 |
| Rate Limits | 0, 10, 100, 1000 RPM | 4 |
| **Total** | | **~1,267,200** |

---

## Files to Create/Modify for Parity

### New Files Needed
```
/root/project/wrappers-go/internal/common/auth.go          # Full port of Python auth.py
/root/project/wrappers-go/internal/common/sse.go           # Sentinel-task idle detection
/root/project/wrappers-go/internal/common/translations.go  # DSML, thinking, retry-after, etc.
/root/project/wrappers-go/internal/common/middleware.go    # Graceful shutdown, header sanitization
/root/project/wrappers-go/internal/model_state/            # New package for unified ModelStateStore
/root/project/wrappers-go/internal/keypool/cooldown.go     # Retry-After parsing, model capacity detection
```

### Files to Modify
```
/root/project/wrappers-go/internal/keypool/pool.go         # Add model-scoped blocks
/root/project/wrappers-go/internal/gateway/gateway.go      # Use shared auth, header forwarding
/root/project/wrappers-go/internal/streaming/sse.go        # Add sentinel-task pattern
/root/project/wrappers-go/internal/compatibility/translator.go # Add missing translations
```

---

## Conclusion

The Go implementation is **NOT production-ready as a drop-in replacement** for the Python wrappers. While it exceeds Python in several areas (multi-provider gateway, comprehensive streaming modes, response store, discovery), it has **critical contract violations** in authentication, key pool behavior, and model state management that would cause production incidents identical to the original B-27 through B-31 findings.

**Estimated effort to achieve 1:1 parity**: 3-4 weeks of focused development on the CRITICAL and HIGH priority gaps.

**Recommendation**: Do NOT deploy Go version to replace Python until all CRITICAL gaps are resolved and the 1M+ combination test matrix passes.