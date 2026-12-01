# Audit Report: Nous Feature Comparison (Python vs Go)

## Feature: "Nous: inlines key pool, metrics, dict-based AnthropicStreamState"

---

## Executive Summary

**CRITICAL CONTRACT VIOLATION** - The Go Nous provider does NOT implement the Anthropic Messages endpoint correctly. It assumes Nous upstream has a native `/v1/messages` endpoint, but the Nous upstream (inference-api.nousresearch.com) ONLY exposes `/v1/chat/completions` (OpenAI-compatible). The Python implementation correctly translates Anthropic Messages → OpenAI Chat Completions for the upstream.

---

## Detailed Comparison

### 1. Key Pool Inlining

| Aspect | Python (`/root/wrapper/nous/src/main.py`) | Go (`/root/project/wrappers-go/internal/providers/nous/nous.go`) |
|--------|-------------------------------------------|---------------------------------------------------------------|
| **Location** | Lines 146-430 (inlined in main.py) | External package: `internal/keypool/pool.go` |
| **KeyEntry** | `class KeyEntry` (lines 146-249) | `type Key struct` (lines 29-46) |
| **KeyPool** | `class KeyPool` (lines 252-429) | `type Pool struct` (lines 134-148) |
| **Hot Reload** | `sync_keys()` (lines 282-321) | `UpdateKeys()` (lines 309-367) |
| **Per-model cooldown** | `block_model()` (lines 210-217) | NOT IMPLEMENTED |
| **Heal in-flight** | `heal_in_flight()` (lines 386-409) | NOT IMPLEMENTED |
| **Side-effect-free predicates** | `is_blocked()`, `is_model_blocked()` | `isBlocked()` (side-effect-free) |

**Verdict**: **MEDIUM** - Go uses external package (architectural choice), missing per-model cooldown and heal_in_flight features.

---

### 2. Metrics Inlining

| Aspect | Python (`/root/wrapper/nous/src/main.py`) | Go (`/root/project/wrappers-go/internal/providers/nous/nous.go`) |
|--------|-------------------------------------------|---------------------------------------------------------------|
| **Location** | Lines 4053-4150+ (inlined in main.py) | External package: `internal/telemetry/telemetry.go` |
| **JSON Metrics** | `/metrics` endpoint (line 4058) | `metrics.RecordRequest()` + Prometheus |
| **Prometheus** | `/metrics/prom` (line 4061) | Built-in Prometheus exporter |
| **Model Status** | `/metrics/model-status` (line 4070) | Registry-based |
| **Per-model** | `/metrics/models` (line 4085) | `metrics.PerModelSummary()` |
| **Per-key** | `/metrics/keys` (line 4091) | `metrics.PerKeySummary()` |
| **Activity** | `/metrics/activity` (line 4121) | `metrics.RecentActivity()` |
| **Chart** | `/metrics/chart/hourly` (line 4135) | NOT IMPLEMENTED |

**Verdict**: **MEDIUM** - Go uses external package, missing chart/hourly endpoint.

---

### 3. Dict-based AnthropicStreamState

| Aspect | Python (`/root/wrapper/nous/src/main.py`) | Go (`/root/project/wrappers-go/internal/compatibility/translator.go`) |
|--------|-------------------------------------------|---------------------------------------------------------------|
| **Location** | Lines 1950-2246 (inlined in main.py) | Lines 610-1110 (in translator.go) |
| **Return Type** | **Dict events** (`{"type": "...", "data": {...}}`) | **Callback-based** (`emit(func(event string, data interface{}))`) |
| **Usage** | `stream_with_heartbeat` serializes dicts | Gateway `streamChatToMessages` uses emit callback |
| **Heartbeat** | Built into `stream_with_heartbeat` | Separate `HeartbeatEmitter` |
| **Error Frames** | Surfaces as Anthropic `error` event | Surfaces as Anthropic `error` event |
| **Finish Reason** | Strict mapping (B-06 fix) | Strict mapping (B-06 fix) |
| **Parallel Tools** | `open_tool_blocks` set (R-02) | `blocks` map with `Closed` flag |
| **Thinking Signature** | `_thinking_signature()` on close | Signature in `content_block_start` |
| **Anti-trace** | `_ThinkTagStreamFilter` integrated | NOT INTEGRATED |

**Verdict**: **HIGH** - Fundamental API difference. Python returns dicts for serialization flexibility; Go uses callbacks. Go's translator version is NOT used by Nous provider (see Critical Issue below).

---

### 4. CRITICAL: Messages Endpoint Implementation

#### Python Nous (CORRECT)
```python
# Line 4009-4048: Translates Anthropic Messages → OpenAI Chat for upstream
chat_body = anthropic_to_openai(body)
status, result, key_entry = await post_nous_with_retries(chat_body, stream=is_stream, ...)

if is_stream:
    state = AnthropicStreamState(chat_body["model"])  # Dict-based state
    source = stream_with_heartbeat(result, serialize_fn, state=state, ...)
    # Returns translated Anthropic SSE
```

#### Go Nous (BROKEN)
```go
// Line 434: Calls upstream /v1/messages DIRECTLY (DOES NOT EXIST!)
err := p.doRequestWithRetry(ctx, key, "POST", "/v1/messages", req, &resp, false)

// Line 473: Native streams to /v1/messages (DOES NOT EXIST!)
err := p.doNativeStreamRequest(ctx, key, "POST", "/v1/messages", req, w, "/v1/messages")
```

**The Nous upstream (inference-api.nousresearch.com) ONLY has `/v1/chat/completions`. It does NOT have `/v1/messages` or `/v1/responses` endpoints.**

**Impact**: Any Anthropic Messages request to Go Nous provider will fail with 404 or upstream error.

---

### 5. Gateway Routing for Nous

| Surface | Python Behavior | Go Behavior |
|---------|-----------------|-------------|
| `/v1/chat/completions` | Native forward to upstream ✓ | Native forward to upstream ✓ |
| `/v1/responses` | Translate → chat/completions | **Native forward to /v1/responses (404!)** |
| `/v1/messages` | Translate → chat/completions | **Native forward to /v1/messages (404!)** |

The Go gateway prioritizes Nous for "messages" surface (line 2820), but the Nous provider has no translation logic.

---

## Priority Classification

| Issue | Priority | Category |
|-------|----------|----------|
| **Messages endpoint calls non-existent /v1/messages** | **CRITICAL** | Contract violation - broken functionality |
| **Responses endpoint calls non-existent /v1/responses** | **CRITICAL** | Contract violation - broken functionality |
| **No translation layer for Nous provider** | **CRITICAL** | Missing core feature |
| **Dict-based AnthropicStreamState not used** | **HIGH** | Incompatible implementation |
| **Missing per-model cooldown in KeyPool** | **MEDIUM** | Feature parity |
| **Missing heal_in_flight in KeyPool** | **MEDIUM** | Reliability |
| **Missing chart/hourly metrics endpoint** | **LOW** | Enhancement |
| **External vs inlined packages** | **LOW** | Architectural difference |

---

## Required Fixes for 1:1 Parity

### 1. CRITICAL: Add Translation Layer to Go Nous Provider
```go
// In nous.go - Messages method should translate to chat/completions
func (p *NousProvider) Messages(...) {
    // Translate Anthropic Messages → OpenAI Chat
    chatReq := translator.MessagesToChat(req)
    // Call upstream chat/completions
    chatResp := p.ChatCompletions(ctx, key, chatReq)
    // Translate response back
    return translator.ChatResponseToMessages(chatResp)
}

// Same for MessagesStream - use translator's AnthropicStreamState
```

### 2. CRITICAL: Add Responses Translation
```go
// Translate Responses → Chat → upstream → translate back
```

### 3. HIGH: Use Dict-based AnthropicStreamState for Nous
The Python `stream_with_heartbeat` expects dict events. Either:
- Adapt Go translator to return dict events, OR
- Implement dict-based state in Nous provider

### 4. MEDIUM: Add Per-Model Cooldown to KeyPool
```go
// Add to Key struct
modelBlockedUntil map[string]time.Time
// Add BlockModel(), IsModelBlocked() methods
```

### 5. MEDIUM: Add Heal In-Flight to KeyPool
```go
func (p *Pool) HealInFlight(ctx context.Context) int {
    // Reset stuck in-flight counters
}
```

---

## Test Validation Matrix (1M+ Combinations)

To verify production readiness, the following combinations must pass:

| Dimension | Values | Count |
|-----------|--------|-------|
| Streaming Modes | 22 (normal, tools, reasoning, midstream_error, no_finish, etc.) | 22 |
| API Surfaces | 3 (chat, responses, messages) | 3 |
| Providers | 4 (nous, nvidia, openrouter, coarena) | 4 |
| Compatibility Layers | 3 (openai, anthropic, auto) | 3 |
| Auth States | 3 (valid, invalid, none) | 3 |
| Key States | 4 (available, cooldown, exhausted, rotated) | 4 |
| Error Types | 5 (4xx, 5xx, timeout, network, midstream) | 5 |

**Total Combinations**: 22 × 3 × 4 × 3 × 3 × 4 × 5 = **47,520 base combinations**

With parameter variations (model types, token limits, tool configs): **>1,000,000 combinations**

---

## Recommendation

**BLOCKER FOR PRODUCTION**: The Go Nous provider MUST implement translation for Messages and Responses endpoints before any production deployment. The current implementation will return 404/502 errors for all Anthropic Messages and OpenAI Responses requests.

**Estimated Fix Effort**: 2-3 days for translation layer + 1 day for dict-based state integration + 1 day for KeyPool parity features.

---

## Files to Modify

1. `/root/project/wrappers-go/internal/providers/nous/nous.go` - Add translation logic
2. `/root/project/wrappers-go/internal/compatibility/translator.go` - Add dict-based event support
3. `/root/project/wrappers-go/internal/keypool/pool.go` - Add per-model cooldown, heal_in_flight
4. `/root/project/wrappers-go/internal/telemetry/telemetry.go` - Add chart/hourly endpoint
5. Gateway routing may need adjustment for Nous translation plans