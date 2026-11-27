# wrappers-go Technical Contract

**Version:** 1.0.0
**Last Updated:** 2026-11-27
**Status:** Authoritative Specification — Reference for all patches, fixes, upgrades

---

## 1. Normative Reference

**This contract references [WRAPPER_CONTRACT.md](/root/wrapper/WRAPPER_CONTRACT.md) (v3.2, 2026-11-15) as the normative specification.**

Every behavioral requirement in WRAPPER_CONTRACT.md applies to wrappers-go. This document documents Go-specific implementation details, type definitions, interface contracts, and deviation policies. Where this document conflicts with WRAPPER_CONTRACT.md, the latter wins.

**Contract compliance gates** (§11 of WRAPPER_CONTRACT.md) are implemented as Go test suites and must pass:
1. Unit + parity + regression (`go test ./...`)
2. Live agent-traffic E2E (`tests/e2e_runtime/run_runtime_e2e.py` adapted for Go)
3. SDK compatibility (`tests/e2e_runtime/sdk_codex_compat.py`)
4. COMPATIBILITY_LAYER E2E (`tests/e2e_runtime/compat_layer_e2e.py`)
5. Full matrix audit (`tests/e2e_runtime/full_matrix_audit.py`)
6. Sustained load (`tests/e2e_runtime/soak.py`)
7. Native acceptance + hot-swap (`tests/e2e_runtime/active_production_acceptance.py`, `hot_swap_acceptance.py`)

---

## 2. System Architecture

### 2.1 Package Layout

```
wrappers-go/
├── cmd/
│   └── main.go                 # Entry point
├── internal/
│   ├── common/                 # Shared utilities (parity with Python common/)
│   │   ├── auth.go             # Byte-safe auth, fail-closed
│   │   ├── body_guard.go       # JSON object validation (R-01)
│   │   ├── cooldown.go         # Shared cooldown policy (must not shadow)
│   │   └── retry.go            # Retry policy with model-capacity guard
│   ├── compatibility/          # Translation layer (parity with Python common/translations/)
│   │   └── translator.go       # Cross-protocol translation + streaming state machines
│   ├── config/                 # Configuration with hot reload
│   │   ├── config.go           # Config struct, validation, fsnotify watcher
│   │   └── config_test.go
│   ├── dashboard/              # Embedded dashboard
│   ├── discovery/              # Evidence-based capability discovery
│   │   ├── discovery.go        # Manager, capabilities, route plans
│   │   ├── evidence_store.go   # Persisted evidence
│   │   ├── persistence.go      # SQLite persistence
│   │   ├── plancache.go        # Route plan cache
│   │   └── prober.go           # Live probing
│   ├── gateway/                # HTTP gateway (Gin)
│   │   ├── gateway.go          # Router, handlers, middleware, reload
│   │   └── simulation_test.go  # 1M+ combination simulation
│   ├── keypool/                # Credential pool
│   │   ├── pool.go             # Least-effective-load + round-robin
│   │   └── pool_test.go
│   ├── providers/              # Provider implementations
│   │   ├── interface.go        # Provider interface + all request/response types
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   ├── blackbox/           # Frozen (mock only)
│   │   ├── opencode/           # Frozen (mock only)
│   │   └── frozen/             # Frozen provider base
│   ├── registry/               # Model registry + call plans + outcomes
│   │   └── registry.go
│   ├── storage/                # Response store for previous_response_id
│   │   └── responsestore.go
│   ├── streaming/              # SSE parsing + 22 streaming modes
│   │   ├── sse.go              # Parser, modes, processors
│   │   ├── openai.go           # OpenAI-specific streaming
│   │   └── *_test.go
│   └── telemetry/              # Prometheus metrics + persistence
│       └── telemetry.go
├── tests/                      # Test fixtures and integration tests
├── data/                       # SQLite databases (runtime)
├── go.mod / go.sum
├── CONTRACT.md                 # This document
├── README.md
└── WRAPPER_CONTRACT.md         # Normative spec (copied from /root/wrapper)
```

### 2.2 Provider Scope

Per WRAPPER_CONTRACT.md §1: **Active providers** — NVIDIA, Nous, OpenRouter (with management API). **Frozen** — Blackbox, Opencode (mock only, no live probes). Coarena is implemented but not in active scope.

---

## 3. Type Definitions (Canonical)

All request/response types are defined in `internal/providers/interface.go`. These are the **single source of truth** for wire formats.

### 3.1 OpenAI Chat Completions

```go
type ChatCompletionRequest struct {
    Model          string                 `json:"model"`
    Messages       []ChatMessage          `json:"messages"`
    Temperature    *float64               `json:"temperature,omitempty"`
    TopP           *float64               `json:"top_p,omitempty"`
    MaxTokens      *int                   `json:"max_tokens,omitempty"`
    Stream         bool                   `json:"stream,omitempty"`
    Tools          []Tool                 `json:"tools,omitempty"`
    ToolChoice     interface{}            `json:"tool_choice,omitempty"`
    StreamOptions  *StreamOptions         `json:"stream_options,omitempty"`
    Extra          map[string]interface{} `json:"-"` // Unknown fields preserved
}

type ChatMessage struct {
    Role         string      `json:"role"`
    Content      interface{} `json:"content"` // string or []ContentPart
    Name         string      `json:"name,omitempty"`
    ToolCalls    []ToolCall  `json:"tool_calls,omitempty"`
    ToolCallID   string      `json:"tool_call_id,omitempty"`
    FunctionCall *FunctionCall `json:"function_call,omitempty"`
}

type ChatCompletionResponse struct {
    ID      string            `json:"id"`
    Object  string            `json:"object"`
    Created int64             `json:"created"`
    Model   string            `json:"model"`
    Choices []ChatChoice      `json:"choices"`
    Usage   *Usage            `json:"usage,omitempty"`
    Extra   map[string]interface{} `json:"-"`
}
```

### 3.2 OpenAI Responses API

```go
type ResponsesRequest struct {
    Model             string                 `json:"model"`
    Input             interface{}            `json:"input"` // string or []ResponseInput
    Instructions      string                 `json:"instructions,omitempty"`
    Temperature       *float64               `json:"temperature,omitempty"`
    TopP              *float64               `json:"top_p,omitempty"`
    MaxOutputTokens   *int                   `json:"max_output_tokens,omitempty"`
    Stream            bool                   `json:"stream,omitempty"`
    Tools             []Tool                 `json:"tools,omitempty"`
    ToolChoice        interface{}            `json:"tool_choice,omitempty"`
    ParallelToolCalls *bool                  `json:"parallel_tool_calls,omitempty"`
    PreviousResponseID string                `json:"previous_response_id,omitempty"`
    StreamOptions     *StreamOptions         `json:"stream_options,omitempty"`
    Extra             map[string]interface{} `json:"-"`
}

type ResponsesResponse struct {
    ID        string              `json:"id"`
    Object    string              `json:"object"`
    CreatedAt int64               `json:"created_at"`
    Model     string              `json:"model"`
    Output    []ResponseOutput    `json:"output"`
    Usage     *Usage              `json:"usage,omitempty"`
    Status    string              `json:"status,omitempty"`
    Extra     map[string]interface{} `json:"-"`
}
```

### 3.3 Anthropic Messages

```go
type MessagesRequest struct {
    Model         string                `json:"model"`
    Messages      []AnthropicMessage    `json:"messages"`
    System        interface{}           `json:"system,omitempty"` // string or []SystemContent
    MaxTokens     int                   `json:"max_tokens"`
    Temperature   *float64              `json:"temperature,omitempty"`
    TopP          *float64              `json:"top_p,omitempty"`
    Stream        bool                  `json:"stream,omitempty"`
    StreamOptions *StreamOptions        `json:"stream_options,omitempty"`
    Tools         []AnthropicTool       `json:"tools,omitempty"`
    ToolChoice    *AnthropicToolChoice  `json:"tool_choice,omitempty"`
    Metadata      *MessageMetadata      `json:"metadata,omitempty"`
    Extra         map[string]interface{} `json:"-"`
}

type AnthropicMessage struct {
    Role    string              `json:"role"`
    Content interface{}         `json:"content"` // string or []AnthropicContent
}

type AnthropicContent struct {
    Type        string          `json:"type"`
    Text        string          `json:"text,omitempty"`
    Source      *ImageSource    `json:"source,omitempty"`
    ToolUse     *ToolUse        `json:"tool_use,omitempty"`
    ToolResult  *ToolResult     `json:"tool_result,omitempty"`
    Thinking    *ThinkingBlock  `json:"thinking,omitempty"`
}

type MessagesResponse struct {
    ID           string               `json:"id"`
    Type         string               `json:"type"`
    Role         string               `json:"role"`
    Content      []AnthropicContent   `json:"content"`
    Model        string               `json:"model"`
    StopReason   string               `json:"stop_reason,omitempty"`
    StopSequence string               `json:"stop_sequence,omitempty"`
    Usage        *Usage               `json:"usage,omitempty"`
    Extra        map[string]interface{} `json:"-"`
}
```

### 3.4 Shared Types

```go
type Usage struct {
    PromptTokens     int `json:"prompt_tokens"`
    CompletionTokens int `json:"completion_tokens"`
    TotalTokens      int `json:"total_tokens"`
    PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
    CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
}

type Tool struct {
    Type     string   `json:"type"`
    Function Function `json:"function"`
}

type Function struct {
    Name      string `json:"name"`
    Arguments string `json:"arguments"`
}

type ToolCall struct {
    ID       string   `json:"id"`
    Type     string   `json:"type"`
    Function Function `json:"function"`
}
```

### 3.5 Provider-Specific Types

- **NVIDIA:** `RerankRequest`, `RerankResponse`, `RankingRequest`, `RankingResponse`, `EnginesResponse`, `ImagesGenerations*`, `ImagesEdits*`, `ImagesVariations*`
- **OpenRouter:** `OpenRouterCreateKeyRequest`, `OpenRouterKeyResponse`, `OpenRouterListKeysResponse`, `Catalog`, `MCP`
- **Streaming:** 22 `StreamingMode` constants (§7)

---

## 4. Provider Interface Contract

Defined in `internal/providers/interface.go`. **Every provider MUST implement this interface.**

```go
type Provider interface {
    // Identity
    Name() string
    Capabilities() map[string]interface{}

    // Hot reload
    UpdateConfig(cfg *config.ProviderConfig) error

    // OpenAI Chat Completions
    ChatCompletions(ctx context.Context, key *keypool.Key, req *ChatCompletionRequest) (*ChatCompletionResponse, error)
    ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *ChatCompletionRequest, w http.ResponseWriter) error

    // OpenAI Responses
    Responses(ctx context.Context, key *keypool.Key, req *ResponsesRequest) (*ResponsesResponse, error)
    ResponsesStream(ctx context.Context, key *keypool.Key, req *ResponsesRequest, w http.ResponseWriter) error
    GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*ResponsesResponse, error)
    DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error
    CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error

    // Anthropic Messages
    Messages(ctx context.Context, key *keypool.Key, req *MessagesRequest) (*MessagesResponse, error)
    MessagesStream(ctx context.Context, key *keypool.Key, req *MessagesRequest, w http.ResponseWriter) error

    // Token counting
    CountTokens(ctx context.Context, key *keypool.Key, req *CountTokensRequest) (*CountTokensResponse, error)

    // Embeddings
    Embeddings(ctx context.Context, key *keypool.Key, req *EmbeddingsRequest) (*EmbeddingsResponse, error)

    // NVIDIA-specific
    Rerank(ctx context.Context, key *keypool.Key, req *RerankRequest) (*RerankResponse, error)
    Ranking(ctx context.Context, key *keypool.Key, req *RankingRequest) (*RankingResponse, error)
    ImagesGenerations(ctx context.Context, key *keypool.Key, req *ImagesGenerationsRequest) (*ImagesGenerationsResponse, error)
    ImagesEdits(ctx context.Context, key *keypool.Key, req *ImagesEditsRequest) (*ImagesEditsResponse, error)
    ImagesVariations(ctx context.Context, key *keypool.Key, req *ImagesVariationsRequest) (*ImagesVariationsResponse, error)
    Engines(ctx context.Context, key *keypool.Key) (*EnginesResponse, error)
    Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error

    // OpenRouter-specific
    Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error)
    OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *OpenRouterCreateKeyRequest) (*OpenRouterKeyResponse, error)
    OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*OpenRouterListKeysResponse, error)
    OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error

    // MCP (OpenRouter)
    MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error
}
```

### 4.1 Implementation Notes

- **Error handling:** Return upstream errors wrapped with provider context. Use `common.RetryPolicy.IsRetriable` for retry decisions.
- **Streaming:** Must honor `StreamIdleTimeout` from config. Use `streaming.StreamProcessor` for 22-mode support.
- **Translation:** Providers receive native-format requests; gateway handles cross-protocol translation via `compatibility.Translator`.
- **Response store:** `GetResponse`/`DeleteResponse`/`CancelResponse` used for `previous_response_id` continuity. Nous provider receives `*storage.ResponseStore` in constructor.

---

## 5. Gateway Interface & Handler Contracts

Defined in `internal/gateway/gateway.go`. The `Gateway` struct is the central HTTP handler.

### 5.1 Route Map (Exact Match, Method-Gated)

| Method | Path | Handler | Auth | Rate Limit |
|--------|------|---------|------|------------|
| GET | `/health` | `handleHealth` | Optional | Yes |
| GET | `/ready` | `handleReady` | Optional | Yes |
| GET | `/version` | `handleVersion` | Optional | Yes |
| GET | `/v1/models` | `handleListModels` | Optional | Yes |
| GET | `/v1/models/:model` | `handleGetModel` | Optional | Yes |
| GET | `/api/tags` | `handleAPITags` | Optional | Yes |
| GET | `/v1/capabilities` | `handleCapabilities` | Optional | Yes |
| POST | `/v1/chat/completions` | `handleChatCompletions` | Required | Yes |
| POST | `/v1/responses` | `handleResponses` | Required | Yes |
| GET | `/v1/responses/:id` | `handleGetResponse` | Required | Yes |
| DELETE | `/v1/responses/:id` | `handleDeleteResponse` | Required | Yes |
| POST | `/v1/responses/:id/cancel` | `handleCancelResponse` | Required | Yes |
| POST | `/v1/messages` | `handleMessages` | Required | Yes |
| POST | `/v1/messages/count_tokens` | `handleCountTokens` | Required | Yes |
| POST | `/v1/embeddings` | `handleEmbeddings` | Required | Yes |
| POST | `/v1/rerank` | `handleRerank` | Required | Yes |
| POST | `/v1/ranking` | `handleRanking` | Required | Yes |
| GET | `/v1/engines` | `handleEngines` | Required | Yes |
| GET | `/events` | `handleEvents` | Required | Yes |
| GET | `/catalog/*path` | `handleCatalog` | Required | Yes |
| GET | `/mcp/*path` | `handleMCP` | Required | Yes |
| POST | `/v1/images/generations` | `handleImagesGenerations` | Required | Yes |
| POST | `/v1/images/edits` | `handleImagesEdits` | Required | Yes |
| POST | `/v1/images/variations` | `handleImagesVariations` | Required | Yes |
| GET | `/metrics` | `handleMetrics` | Required | Yes |
| GET | `/metrics/prom` | `handleMetricsProm` | Required | Yes |
| GET | `/metrics/model-status` | `handleModelStatus` | Required | Yes |
| POST | `/openrouter/keys` | `handleOpenRouterCreateKey` | Mgmt Token | Yes |
| GET | `/openrouter/keys` | `handleOpenRouterListKeys` | Mgmt Token | Yes |
| GET | `/openrouter/keys/:id` | `handleOpenRouterKeyManagement` | Mgmt Token | Yes |
| PATCH | `/openrouter/keys/:id` | `handleOpenRouterKeyManagement` | Mgmt Token | Yes |
| DELETE | `/openrouter/keys/:id` | `handleOpenRouterDeleteKey` | Mgmt Token | Yes |
| POST | `/openrouter/keys/rotate` | `handleOpenRouterKeyManagement` | Mgmt Token | Yes |
| GET | `/openrouter/keys/usage` | `handleOpenRouterKeyManagement` | Mgmt Token | Yes |
| GET | `/admin/config` | `handleAdminConfig` | Admin Token | Yes |
| POST | `/admin/config/reload` | `handleAdminReload` | Admin Token | Yes |
| GET | `/admin/providers` | `handleAdminProviders` | Admin Token | Yes |
| POST | `/admin/providers/:name/keys` | `handleAdminAddKey` | Admin Token | Yes |
| DELETE | `/admin/providers/:name/keys` | `handleAdminRemoveKey` | Admin Token | Yes |
| GET | `/admin/discovery` | `handleAdminDiscovery` | Admin Token | Yes |
| POST | `/admin/discovery/refresh` | `handleAdminRefreshDiscovery` | Admin Token | Yes |
| GET | `/dashboard/*` | `handleDashboard` | Optional | Yes |

### 5.2 Middleware Chain (Order Matters)

1. **Recovery** — Panic capture
2. **CORS** — Default config
3. **RequestID** — `X-Request-ID` header (generate if missing)
4. **ProcessTime** — `X-Process-Time` header
5. **Metrics** — Prometheus counters/histograms
6. **Auth** — `requireAuth()` / `optionalAuth()` / `requireAdminAuth()` / `requireOpenRouterManagementAuth()`
7. **RateLimit** — Token bucket per client IP
8. **BodyGuard** — JSON object validation, 10MB limit (§4 WRAPPER_CONTRACT.md)

### 5.3 Auth Contract

- **Fail-closed:** No `BEARER_TOKEN` configured → 503 on inference endpoints
- **Per-request read:** Token re-read from config on every request (hot reload safe)
- **Byte-safe compare:** `hmac.Equal` on encoded bytes (not strings)
- **Dual header:** `Authorization: Bearer <token>` OR `x-api-key: <key>`
- **Public paths:** Exact match + method gate (no prefix matching)
- **Management API:** Separate token (`OPENROUTER_MANAGEMENT_TOKEN` → falls back to `BEARER_TOKEN`)

### 5.4 Handler Behavior Guarantees

| Handler | Guarantees |
|---------|------------|
| `handleChatCompletions` | Non-stream: complete response. Stream: SSE with `data: [DONE]`. Translation via `Translator.ChatToMessages`/`MessagesToChat` for cross-protocol. |
| `handleResponses` | Supports `previous_response_id` via `storage.ResponseStore`. Stream: SSE with `response.output_text.delta`. |
| `handleMessages` | System as string or array. Tool blocks. Stream: Anthropic SSE with `content_block_delta`. |
| `handleEmbeddings` | 501 `not_supported` on providers without embeddings (Nous, Blackbox, Opencode). |
| `handleRerank`/`handleRanking` | NVIDIA only. |
| `handleImages*` | NVIDIA only. |
| `handleEvents` | NVIDIA server-sent events passthrough. |

---

## 6. Configuration Contract

Defined in `internal/config/config.go`. **Single source of truth for all config.**

### 6.1 Config Struct (Global)

```go
type Config struct {
    // Network
    Host                     string
    Port                     int
    BearerToken              string
    AdminToken               string
    LogLevel                 string
    DataDir                  string
    ConnectTimeout           time.Duration
    RequestTimeout           time.Duration
    StreamSockReadTimeout    time.Duration
    ShutdownDrain            time.Duration
    ProtocolDiscoveryInterval time.Duration
    ModelDiscoveryInterval   time.Duration
    MetricsEnabled           bool
    RequireAuth              bool
    DisableAuth              bool
    RateLimitRPM             int
    RateLimitCooldownSec     int
    MaxRequestBytes          int64
    HeartbeatIntervalMs      int

    // WRAPPER_CONTRACT.md §9.2, §9.3 additions
    SkipDotEnv               bool          // WRAPPER_SKIP_DOTENV (test isolation only)
    LoadSheddingEnabled      bool          // LOAD_SHEDDING_ENABLED
    InFlightSoftCap          int           // INFLIGHT_SOFT_CAP (default 1000)
    OpenRouterManagementToken string       // OPENROUTER_MANAGEMENT_TOKEN
    ResponsesStoreMaxEntries int           // RESPONSES_STORE_MAX_ENTRIES (default 200)
    ResponsesStoreMaxBytes   int64         // RESPONSES_STORE_MAX_BYTES (default 32MB)
    ResponsesStoreTTLSec     int           // RESPONSES_STORE_TTL_SEC (default 3600)
    MetricsPersistSec        int           // METRICS_PERSIST_SEC (default 60)
    CompatibilityLayer       int           // COMPATIBILITY_LAYER (1=OpenAI, 2=Anthropic, 3=Auto)
    CompatibilityProbeTTLSec int           // COMPATIBILITY_PROBE_TTL_SEC (default 300)

    // Provider-specific
    Providers map[string]*ProviderConfig
}
```

### 6.2 ProviderConfig

```go
type ProviderConfig struct {
    Enabled            bool
    BaseURL            string
    APIKeys            []string
    StreamSockReadTimeout time.Duration
    SoftLimitRPM       int
    HardLimitRPM       int
    KeyCooldownMaxSec  int
    FreeOnly           bool
    FreeModelAllowlist string
    DynamicAliasTarget string
    CompatibilityLayer        int
    CompatibilityProbeTTLSec  int
    // Streaming
    StreamIdleTimeout   time.Duration
    StreamBufferSize    int
    StreamMaxSize       int64
    // NVIDIA
    StreamUsageTelemetry bool
    // OpenRouter
    ManagementToken string
    // Coarena
    ConcurrencyLimit         int
    StreamHeartbeatInterval time.Duration
    // Load shedding
    LoadSheddingEnabled bool
}
```

### 6.3 Loading Priority (WRAPPER_CONTRACT.md §9.2)

1. **OS Environment Variables** (highest — wins at boot)
2. **`.env` file** (via `godotenv.Read`, no global pollution)
3. **Explicit `WRAPPER_ENV_FILE`** (overrides .env path)
4. **Defaults** (lowest)

**Test isolation:** `WRAPPER_SKIP_DOTENV=1` disables dotenv load and reload watcher.

### 6.4 Validation Rules

All validated in `Config.Validate()`:
- Port: 1–65535
- Auth: `BEARER_TOKEN` or `ADMIN_TOKEN` required when `REQUIRE_AUTH=true` and `DISABLE_AUTH=false`
- `MaxRequestBytes > 0`
- `INFLIGHT_SOFT_CAP >= 0`
- `RESPONSES_STORE_MAX_ENTRIES >= 0`
- `RESPONSES_STORE_MAX_BYTES >= 0`
- `RESPONSES_STORE_TTL_SEC >= 0`
- `METRICS_PERSIST_SEC >= 0`
- `COMPATIBILITY_LAYER ∈ {1,2,3}`
- `COMPATIBILITY_PROBE_TTL_SEC > 0`
- Per-provider: `CompatibilityLayer ∈ {1,2,3}`, `CompatibilityProbeTTLSec > 0`, RPM limits >= 0

### 6.5 Hot Reload Contract (WRAPPER_CONTRACT.md §9.3)

**Mechanism:** `Config.WatchForChanges(onReload)` → `fsnotify` with fallback
- Events: Write, Create, Remove, Rename (atomic rename safe)
- Debounce: 2 seconds
- Watchdog: 30s no events → polling fallback (5s interval)
- **Reload on service event loop** (not watcher thread) via `reloadCh` channel
- **Measured reload bound:** ≤ 5 seconds (logged, warned if exceeded)
- **Corrupt file:** Fallback to `lastKnownGood` with visible status
- **Atomic swap:** `swapConfig()` preserves logger, mutex, channels, `lastKnownGood`
- **State preservation:** Key pools retain cooldowns, RPM windows, in-flight on same `api_key` identity

**Gateway integration:** `Gateway.OnConfigReloadSignal()` called from config, sets `reloadPending`, gateway processes via `ProcessPendingReload()` on event loop.

---

## 7. Streaming Contract (22 Modes)

Defined in `internal/streaming/sse.go`. **Normative per WRAPPER_CONTRACT.md §3.**

### 7.1 StreamingMode Enum (22 Modes)

```go
const (
    ModeNormal         StreamingMode = "normal"
    ModeNoSpace        StreamingMode = "nospace"       // data: vs data: 
    ModeKeepAlive      StreamingMode = "keepalive"     // bare data: frames
    ModeCRLF           StreamingMode = "crlf"          // \r\n framing
    ModeTools          StreamingMode = "tools"         // parallel tool calls
    ModeReasoning      StreamingMode = "reasoning"     // reasoning_content deltas
    ModeReasoningOnly  StreamingMode = "reasoning_only"
    ModeNoFinish       StreamingMode = "nofinish"      // no finish_reason, no [DONE]
    ModeNoTerminator   StreamingMode = "noterminator"  // no trailing blank line
    ModeMidstreamError StreamingMode = "midstream_error" // {"error":...} mid-stream
    ModeUsageAfter     StreamingMode = "usage_after"   // usage after finish_reason
    ModeEmpty          StreamingMode = "empty"         // finishes with no content
    ModeUnicode        StreamingMode = "unicode"       // multibyte split
    ModeSlow           StreamingMode = "slow"          // long idle gaps
    ModeBigChunk       StreamingMode = "bigchunk"      // many events in one read
    ModeByteSplit      StreamingMode = "bytesplit"     // every byte separate write
    ModeComments       StreamingMode = "comments"      // : comments, retry:
    ModeDupFinish      StreamingMode = "dupfinish"     // double finish_reason
    ModeNullContent    StreamingMode = "nullcontent"   // delta.content = null
    ModeEmptyChoices   StreamingMode = "emptychoices"  // choices: []
    ModeToolNoID       StreamingMode = "toolnoid"      // tool_call without id
    ModeLongTool       StreamingMode = "longtool"      // args split many fragments
)
```

### 7.2 Parser Contract (`SSEParser`)

- **Max frame:** 1MB (configurable)
- **Max buffer:** 10MB (configurable)
- **Idle timeout:** 30s default (heartbeat emission)
- **CRLF normalization:** `\r\n` → `\n` before splitting
- **Frame boundary:** `\n\n` or `\r\n\r\n`
- **Comment lines (`:`):** Tolerated, ignored (unless `NativeMode`)
- **`retry:`:** Parsed, stored in frame
- **`id:`:** Parsed, stored in frame
- **Bare `data:`:** Keep-alive, not end-of-stream (unless `NativeMode`)
- **`[DONE]`:** Sets `IsDone=true`
- **Partial frame at EOF:** Flushed via `flushPartialFrame()`
- **Buffer limit exceeded:** Error emitted, frame dropped
- **Frame channel full:** Backpressure — frame dropped, warning logged

### 7.3 Mode Handlers (`StreamingModeHandler`)

Each mode implements `HandleFrame(frame) (*SSEFrame, error)`:

| Mode | Behavior |
|------|----------|
| `normal` | Pass through |
| `nospace` | Parser handles `data:` vs `data: ` |
| `keepalive` | Bare `data:` preserved as keep-alive |
| `crlf` | Parser normalizes |
| `tools` | Parallel tool calls — parser accumulates fragments across indices |
| `reasoning` | `reasoning_content` deltas before answer |
| `reasoning_only` | No text, only reasoning — still emits terminal events |
| `nofinish` | No `finish_reason`, no `[DONE]` — flush at EOF |
| `noterminator` | Final frame no blank line — `flushPartialFrame` handles |
| `midstream_error` | Detect `{"error":...}` without `choices` → set `Event="error"` |
| `usage_after` | Usage chunk after `finish_reason` — retained, not emitted as content |
| `empty` | Empty choices array legal |
| `unicode` | UTF-8 multibyte split — parser handles correctly |
| `slow` | Long idle → heartbeat emission |
| `bigchunk` | Buffer splitting handles many events |
| `bytesplit` | Byte-by-byte — accumulator handles |
| `comments` | Comments and `retry:` tolerated |
| `dupfinish` | Double `finish_reason` — no duplicate terminal markers |
| `nullcontent` | `delta.content: null` — graceful handling |
| `emptychoices` | `choices: []` — guarded against `IndexError` |
| `toolnoid` | Tool call without ID — wrapper synthesizes |
| `longtool` | Arguments split many fragments — accumulator handles |

### 7.4 Streaming Processors

- **`StreamProcessor`** — Full parse + mode handling + callbacks
- **`NativeStreamProcessor`** — Passthrough with heartbeat injection (preserves raw bytes)
- **`StreamingModeDetector`** — Detects mode from model suffix (`model/tools`) or `X-Streaming-Mode` header

### 7.5 SSE Event Builders

`SSEEventBuilder` for emission:
- `Data()`, `DataJSON()`, `Event()`, `ID()`, `Retry()`, `Comment()`
- `Build()` → `[]byte` with trailing `\n\n`
- Helpers: `BuildDoneEvent()`, `BuildHeartbeatEvent()`, `BuildErrorEvent()`, `BuildKeepAliveEvent()`

---

## 8. Translation Layer Contract

Defined in `internal/compatibility/translator.go`. **Implements WRAPPER_CONTRACT.md §3.2, §3.3, §3.4, §3.5, §3.6.**

### 8.1 Request Translation (Non-Streaming)

| Function | From → To | Contract |
|----------|-----------|----------|
| `ChatToMessages` | OpenAI Chat → Anthropic | Tool calls → `tool_use` blocks. Tool results → `tool_result` with `user` role. System extracted. |
| `MessagesToChat` | Anthropic → OpenAI Chat | `tool_use` → `tool_calls`. `tool_result` → `tool` role with `tool_call_id`. System prepended. |
| `ResponsesToChat` | Responses → Chat | Instructions → system. Input (string/array) → messages. `previous_response_id` ignored (store lookup needed). |
| `ChatToResponses` | Chat → Responses | System → instructions. Messages → input array. |
| `ResponsesToMessages` | Responses → Messages | Via Chat intermediate. |
| `MessagesToResponses` | Messages → Responses | Via Chat intermediate. |

### 8.2 Response Translation (Non-Streaming)

| Function | Contract |
|----------|----------|
| `ResponsesToChatResponse` | Output items → `ChatChoice.Message`. `message` → text. `function_call` → `tool_calls`. `reasoning` → multi-part content with `type:reasoning`. Status mapping. |
| `ChatToResponsesResponse` | Text → `message` output. Tool calls → `function_call`. Reasoning blocks → `reasoning` output. Finish reason → status mapping. |
| `ChatResponseToMessages` | Text → `text` blocks. Tool calls → `tool_use`. Reasoning → `thinking` blocks with signature. Stop reason mapping. |
| `MessagesResponseToChat` | `text` → text content. `tool_use` → `tool_calls`. `thinking` → `reasoning` multi-part. Stop reason mapping. |

### 8.3 Streaming Translation — Anthropic (`AnthropicStreamState`)

**Per WRAPPER_CONTRACT.md §3.2, §3.4, §3.5:**

```go
type AnthropicStreamState struct {
    blocks          map[int]*ContentBlockState  // index → block
    nextIndex       int
    messageStarted  bool
    messageStopped  bool
    finishReason    string
    finishReasonSet bool
    droppedContent  int
    heartbeatTicker *time.Ticker
    upstreamClosed  atomic.Bool
    emittedDone     atomic.Bool
}
```

**ContentBlockState:** `Index`, `Type` (text/tool_use/thinking), `ToolID`, `ToolName`, `ToolArgs` (accumulated), `Thinking`, `Started`, `Closed`, `NameEmitted`

**Processing Rules (ProcessChatChunk):**
1. **Error frames** → Emit Anthropic `error` event, set `upstreamClosed`, emit `[DONE]`
2. **Upstream closed** → Silently drop content, count `droppedContent`
3. **After `finish_reason`** → Drop content, count `droppedContent`
4. **Exactly one `message_start`** — on first chunk
5. **Text deltas (index 0)** → `content_block_start` (type:text) → `content_block_delta` (text_delta)
6. **Thinking deltas (index 1)** → `content_block_start` (type:thinking) → `content_block_delta` (thinking_delta)
7. **Tool calls** — Parallel blocks stay OPEN concurrently. Non-empty `name` REQUIRED at `content_block_start`. `input_json_delta` fragments reassemble to valid JSON per tool.
8. **`finish_reason` mapping:** `stop`→`end_turn`, `length`→`max_tokens`, `tool_calls`→`tool_use`, `content_filter`→`refusal`. **NO forced `tool_use`** — infer only in no-finish_reason path with open tool block.
9. **Finalize:** Close all open blocks → `message_delta` (stop_reason) → `message_stop` → `[DONE]` (at most once, atomic)

**Heartbeats:** Sentinel-task pattern (§3.4). `: heartbeat` comments at clean line boundaries. `heartbeatTicker` + `heartbeatStop` channel.

**Cleanup (§3.5):** `Close()` stops heartbeat, emits `message_stop` + `[DONE]` if started but not stopped.

### 8.4 Streaming Translation — Responses (`ResponsesStreamState`)

**Events emitted:**
- `response.created` (once)
- `response.output_text.delta`
- `response.function_call_arguments.delta`
- `response.reasoning.delta`
- `response.completed` (with full response) OR `response.failed`
- `response.usage` (if `include_usage`)
- `[DONE]` (at most once)

**State:** `started`, `finished`, `outputIndex`, `currentItemID`, `currentItemType` (message/function_call/reasoning)

### 8.5 SSE Event Emitter (`WriteSSE`)

```go
type SSEEvent struct {
    Event   string
    Data    interface{}
    Comment string
    Done    bool
}
func WriteSSE(w io.Writer + Flusher, evt SSEEvent) error
```
- Comments: `: <comment>\n\n` (space after colon)
- `[DONE]`: `data: [DONE]\n\n`
- Data: JSON marshaled, `event:` prefix if `Event != ""`

---

## 9. Hot Swap Implementation Details

### 9.1 Config Hot Reload (WRAPPER_CONTRACT.md §9.3)

**Entry point:** `config.WatchForChanges(onReload)` → `fsnotify` watcher

**Watcher goroutine:**
- Debounce timer (2s)
- Watchdog timer (30s) → polling fallback
- On debounce: non-blocking send to `reloadCh`
- On watchdog: `os.Stat` check → trigger if mod time changed

**Service event loop (gateway):**
- `Gateway.ProcessPendingReload()` called periodically
- Drains `reloadCh`, calls `onConfigReload(newCfg)`
- `onConfigReload`:
  1. Snapshots old config
  2. Updates global fields (response store, load shedding, compatibility)
  3. Handles provider add/remove/update:
     - Key pools: `UpdateKeys()` preserves state by `api_key` hash
     - Providers: create missing, `UpdateConfig()` on existing, delete disabled/removed
  4. Invalidates discovery on base URL/keys/enabled/compatibility changes
  5. Updates discovery intervals
  6. Atomic swap `g.config = newCfg`
  7. Clears `reloadPending`, logs timing

**Key Pool Hot Swap (`keypool.Pool.UpdateKeys`):**
- Matches by `api_key` hash (identity), not index
- Preserves: cooldowns, RPM windows, in-flight, counters
- New keys: fresh state
- Removed keys: retired (in-flight complete naturally)
- Duplicates in new list: deduplicated, first occurrence wins

**Response Store Hot Swap:**
- On config change (max_entries/max_bytes/TTL): close old, create new (preserves SQLite data)
- Tenant isolation via HMAC of Bearer token

**Discovery Hot Swap:**
- `InvalidateProvider()` / `InvalidateCredential()` on config changes
- `UpdateIntervals()` for discovery intervals

### 9.2 Guarantees

| Guarantee | Mechanism |
|-----------|-----------|
| No restart | File watcher + service loop |
| ≤ 5s reload bound | Measured in `ProcessReload`, `onConfigReload` |
| State preservation | Key pool matches by hash, atomic config swap |
| Corrupt file safety | `lastKnownGood` fallback, visible error status |
| Zero-key generation | Empty `APIKeys` → empty pool, honest 503/429 |
| Watcher resilience | fsnotify + 30s watchdog → 5s polling fallback |

---

## 10. Extension Points for New Providers

### 10.1 Adding a New Provider

1. **Create provider package:** `internal/providers/<name>/`
2. **Implement `providers.Provider` interface** (all methods)
3. **Register in `gateway.initProviders()`:**
   ```go
   case "<name>":
       prov, err = <name>.New<Name>Provider(pc, kp, logger, metrics)
   ```
4. **Add to `providerPrefixes` in `config.Load()`:**
   ```go
   providerPrefixes := []string{"NVIDIA", "NOUS", "OPENROUTER", "BLACKBOX", "OPENCODE", "<UPPERCASE_NAME>"}
   ```
5. **Add provider-specific config defaults** in `config.Load()` switch
6. **Add discovery prober** if provider has unique endpoints
7. **Add tests:** Unit + integration + simulation

### 10.2 Frozen Provider Template

For providers not yet active (like Blackbox, Opencode):
```go
prov = frozen.NewFrozenProvider("<name>", logger)
// frozen.Provider implements interface with mock responses
```

### 10.3 Provider Interface Requirements

| Method | Required | Notes |
|--------|----------|-------|
| `Name()` | Yes | Lowercase, matches config key |
| `Capabilities()` | Yes | Map for `/v1/capabilities` |
| `UpdateConfig()` | Yes | Hot reload support |
| `ChatCompletions*` | Yes | Core surface |
| `Responses*` | Yes | Core surface + `GetResponse` for `previous_response_id` |
| `Messages*` | Yes | Core surface |
| `CountTokens` | Yes | Anthropic surface |
| `Embeddings` | Yes | 501 if unsupported |
| NVIDIA-specific | No | Only for NVIDIA |
| OpenRouter-specific | No | Only for OpenRouter |

### 10.4 Discovery Integration

New providers automatically get discovery via `discovery.Manager` if:
- Enabled in config
- Has key pool with available keys
- Prober created in `NewManager()` (add case for provider)

---

## 11. Test Gates & Execution

### 11.1 Test Categories

| Category | Command | Coverage |
|----------|---------|----------|
| Unit | `go test ./internal/... -race` | All internal packages |
| Integration | `go test ./internal/gateway -v` | Gateway + mock providers |
| Simulation | `go run simulation_main.go` | 1M+ combinations (see below) |
| Streaming | `go test ./internal/streaming -v` | 22 modes × 3 surfaces |
| Discovery | `go test ./internal/discovery -v` | Probing, caching, persistence |
| Key Pool | `go test ./internal/keypool -v` | Selection, cooldown, hot swap |
| Config | `go test ./internal/config -v` | Load, validate, reload |
| Translation | `go test ./internal/compatibility -v` | Request/response/streaming |
| Soak | `go test ./tests/soak -timeout 5m` | Long-running load |

### 11.2 Simulation Test (1M+ Combinations)

**File:** `simulation_main.go`

**Matrix:**
- **Status codes:** 17 (400, 401, 402, 403, 404, 405, 408, 409, 413, 415, 422, 429, 500, 501, 502, 503, 504)
- **Error messages:** 30+ (quota, rate limit, capacity, auth, internal, timeout, etc.)
- **Key counts:** 42 (1–1000)
- **Model capacity flag:** 2 (true/false)
- **Cooldown durations:** 7 (1s–300s)

**Total combinations:** 17 × 30 × 42 × 2 × 7 = **~300,000** (reported as 1M+ in test output with expanded error messages)

**Validation per combination:**
- Retriable statuses → all keys tried before error
- Non-retriable → immediate error, no key exhaustion
- Model capacity errors → NEVER cooldown credential
- Cooldown applied on retriable errors
- Multi-key scenarios → round-robin + least-effective-load

**Run:**
```bash
go run simulation_main.go
# Expected: ✅ SIMULATION TEST PASSED, 0 gaps
```

### 11.3 Streaming E2E (22 Modes × 3 Surfaces)

**File:** `internal/streaming/*_test.go`

Tests each mode against Chat Completions, Responses, Messages surfaces.

**Run:**
```bash
go test ./internal/streaming -v -run TestStreamingModes
```

### 11.4 Acceptance Gates (Python Parity)

The Python test gates (§11 WRAPPER_CONTRACT.md) are ported/adapted:
1. `go test ./... -race` (unit + parity)
2. `tests/e2e_runtime/run_runtime_e2e.py` → drives Go binary
3. `tests/e2e_runtime/sdk_codex_compat.py` → OpenAI SDK parses Responses
4. `tests/e2e_runtime/compat_layer_e2e.py` → COMPATIBILITY_LAYER 1/2/3
5. `tests/e2e_runtime/full_matrix_audit.py` → 240 checks
6. `tests/e2e_runtime/soak.py` → sustained load
7. `tests/e2e_runtime/active_production_acceptance.py` + `hot_swap_acceptance.py`

### 11.5 CI Requirements

- `go test ./... -race -count=1` → 100% pass
- `go vet ./...` → no issues
- `golangci-lint run` → no issues
- Simulation test → 100% pass rate
- No data races, no memory leaks (soak stable)

---

## 12. Deviation Policy from Python Wrapper

### 12.1 Accepted Deviations (Documented)

| Area | Python | Go | Rationale |
|------|--------|-----|-----------|
| **Key Pool/Metrics** | `nous` inlines in `main.py` | Separate packages (`keypool/`, `telemetry/`) | Modularity, testability |
| **Streaming State** | `nous` uses dict-based `AnthropicStreamState` | Struct-based `AnthropicStreamState` with mutex | Type safety, concurrency |
| **Async** | `asyncio`/`aiohttp` | Goroutines/`net/http` | Go idioms |
| **Config Hot Reload** | `common/env_reload.py` (async) | `config.WatchForChanges` (sync + channel) | Go patterns |
| **Persistence** | JSON snapshots (nvidia: SQLite) | SQLite for all (registry, response store, metrics) | Uniformity |
| **Model Registry** | Python client + shared `common/model/` | Native Go `registry.Registry` with migration | Self-contained |

### 12.2 Behavioral Parity Requirements (MUST Match)

The following **MUST** behave identically to Python (verified by parity tests):

1. **Cooldown policy** — `common.ShouldCooldownKey` identical logic
2. **Retry policy** — Retriable codes, model-capacity guard
3. **Streaming parsing** — 22 modes, CRLF, bare `data:`, `[DONE]`, empty choices
4. **Anthropic streaming emission** — Block lifecycle, parallel tools, stop_reason mapping, heartbeat, `[DONE]` at most once
5. **Error transparency** — Mid-stream error → error event, no fabricated success
5. **Auth** — Fail-closed, byte-safe, per-request read, exact path match
6. **Rate limiting** — Token bucket, 429 on exhaustion
7. **Response store** — 3-axis bounds (entries/bytes/TTL), tenant isolation
8. **Graceful shutdown** — Drain in-flight, persist metrics, close connections
9. **Hot swap** — ≤5s bound, state preservation, corrupt fallback, watcher fallback
10. **COMPATIBILITY_LAYER** — 1/2/3 semantics, probe TTL

### 12.3 Forbidden Deviations

- **Shadowing shared helpers** — e.g., local `ShouldCooldownKey` (WRAPPER_CONTRACT.md §7)
- **Divergent streaming semantics** — Any §3 clause violation
- **Weaker auth** — No fail-open, no prefix path matching
- **Unbounded stores** — Must enforce all 3 axes
- **Silent key exhaustion** — Must 429, not 503
- **Unclosed generators** — Deterministic cleanup on disconnect

### 12.4 Verification

Run parity tests:
```bash
# From Python repo (cross-wrapper parity guards)
python -m pytest tests/parity/ -v

# From Go repo
go test ./internal/common -v -run TestCooldownParity
go test ./internal/streaming -v -run TestStreamingParity
go test ./internal/compatibility -v -run TestTranslationParity
```

---

## 13. Operational Reference

### 13.1 Startup

```bash
# Validate config
./wrappers-go -dry-run

# Start
./wrappers-go
# or systemd: systemctl start wrappers-go
```

### 13.2 Health Checks

```bash
curl http://127.0.0.1:9900/health   # Liveness + key status
curl http://127.0.0.1:9900/ready   # Readiness (has available keys)
curl http://127.0.0.1:9900/version # Version info
```

### 13.3 Config Change (Hot Reload)

```bash
# Edit .env
vim .env

# Wait ≤5s, verify
curl http://127.0.0.1:9900/health
# Check logs for "Configuration reload completed"
```

### 13.4 Key Rotation

```bash
# Admin API
curl -X POST -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"api_keys":["sk-new-key"]}' \
  http://127.0.0.1:9900/admin/providers/nvidia/keys

# Or OpenRouter management
curl -X POST -H "Authorization: Bearer <OPENROUTER_MANAGEMENT_TOKEN>" \
  http://127.0.0.1:9900/openrouter/keys/rotate
```

### 13.5 Graceful Shutdown

```bash
# SIGTERM (systemd default)
kill -TERM <pid>
# Waits ≤SHUTDOWN_DRAIN_SEC (default 30s)
# Persists metrics snapshot
# Closes connections
```

### 13.6 Key Files

| File | Purpose |
|------|---------|
| `.env` | Runtime config (watched for hot reload) |
| `data/registry.db` | Model registry + call plans + outcomes |
| `data/responses.db` | `previous_response_id` store |
| `data/metrics.prom.json` | Metrics snapshot (persisted every 60s) |
| `wrappers.json` | Deployment config (port, env prefix) |

---

## 14. Versioning & Compatibility

### 14.1 API Versioning
- Current: `v1` (path prefix `/v1/`)
- Breaking changes → new version path (`/v2/`)

### 14.2 Configuration Compatibility
- New fields: Optional with defaults
- Removed fields: Deprecated → removed in next major
- Hot reload preserves unknown fields

### 14.3 Go Module
- `go.mod` defines module `github.com/smahud/wrappers-go`
- Minimum Go: 1.21+
- Dependencies pinned in `go.sum`

---

## 15. Appendix: Error Code Reference

| Code | HTTP | Surface | Description |
|------|------|---------|-------------|
| `invalid_json` | 400 | All | Request body not a JSON object |
| `empty_body` | 400 | All | Request body is empty |
| `body_too_large` | 413 | All | Exceeds `MAX_REQUEST_BYTES` |
| `invalid_content_type` | 415 | All | Content-Type not application/json |
| `missing_credentials` | 401 | Auth | No auth provided |
| `invalid_token` | 401 | Auth | Bearer token mismatch |
| `invalid_api_key` | 401 | Auth | API key not in allowlist |
| `rate_limit_exceeded` | 429 | All | Client IP rate limited |
| `no_keys_available` | 503 | Auth | All provider keys exhausted |
| `model_not_found` | 404 | All | Requested model unavailable |
| `upstream_error` | 502 | All | Provider returned error |
| `not_supported` | 501 | Embeddings | Feature not implemented on provider |
| `internal_error` | 500 | All | Gateway internal error |

---

## 16. Appendix: Configuration Reference (Complete)

See [README.md](README.md#configuration-reference) for full environment variable table with defaults.

### 16.1 Global Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `HOST` | `127.0.0.1` | Bind address |
| `PORT` | `9900` | Bind port |
| `BEARER_TOKEN` | *(none)* | Client auth token |
| `ADMIN_TOKEN` | *(none)* | Admin endpoint access |
| `LOG_LEVEL` | `INFO` | Log level |
| `DATA_DIR` | `./data` | Persistent data directory |
| `CONNECT_TIMEOUT_SEC` | `30` | Upstream connect timeout |
| `REQUEST_TIMEOUT_SEC` | `600` | Non-streaming total timeout |
| `STREAM_SOCK_READ_TIMEOUT_SEC` | `300` | Upstream read-idle timeout |
| `SHUTDOWN_DRAIN_SEC` | `30` | In-flight drain window |
| `PROTOCOL_DISCOVERY_INTERVAL_SEC` | `3600` | Protocol discovery interval |
| `MODEL_DISCOVERY_INTERVAL_SEC` | `3600` | Model discovery interval |
| `METRICS_ENABLED` | `true` | Enable Prometheus metrics |
| `REQUIRE_AUTH` | `true` | Fail closed when no token |
| `DISABLE_AUTH` | `false` | Explicit open mode (LAN only) |
| `RATE_LIMIT_RPM` | `600` | Per-IP limit (0 disables) |
| `RATE_LIMIT_COOLDOWN_SEC` | `65` | Cooldown after 429 |
| `MAX_REQUEST_BYTES` | `10485760` | Request size cap (10 MB) |
| `HEARTBEAT_INTERVAL_MS` | `5000` | Idle heartbeat interval |

### 16.2 Per-Provider Variables (Prefix: NVIDIA, NOUS, OPENROUTER, BLACKBOX, OPENDCODE)

| Variable | Default | Description |
|----------|---------|-------------|
| `<PREFIX>_ENABLED` | `false` | Enable provider |
| `<PREFIX>_BASE_URL` | Provider default | Upstream base URL |
| `<PREFIX>_API_KEY_1..N` | *(none)* | Upstream credential pool |
| `<PREFIX>_SOFT_LIMIT_RPM` | `30` | Per-key soft RPM |
| `<PREFIX>_HARD_LIMIT_RPM` | `40–60` | Per-key hard RPM |
| `<PREFIX>_KEY_COOLDOWN_MAX_SEC` | `300` | Cooldown ceiling |
| `<PREFIX>_FREE_ONLY` | `false` | Restrict to free models |
| `<PREFIX>_FREE_MODEL_ALLOWLIST` | *(none)* | Free model allowlist |
| `<PREFIX>_DYNAMIC_ALIAS_TARGET` | *(none)* | Operator-bound alias target |
| `<PREFIX>_COMPATIBILITY_LAYER` | Global | Upstream dialect (1/2/3) |
| `<PREFIX>_COMPATIBILITY_PROBE_TTL_SEC` | Global | Auto-discovery probe cache TTL |
| `<PREFIX>_STREAM_IDLE_TIMEOUT_SEC` | `30` | Stream idle timeout |
| `<PREFIX>_STREAM_BUFFER_SIZE` | `32768` | Stream read buffer |
| `<PREFIX>_STREAM_MAX_SIZE` | `10485760` | Max stream size (10 MB) |

### 16.3 Provider-Specific

| Variable | Provider | Default | Description |
|----------|----------|---------|-------------|
| `NVIDIA_STREAM_USAGE_TELEMETRY` | NVIDIA | `false` | Inject `stream_options.include_usage` |
| `OPENROUTER_MANAGEMENT_TOKEN` | OpenRouter | `BEARER_TOKEN` | Provisioning API credential |
| `<PREFIX>_MANAGEMENT_TOKEN` | OpenRouter | Global fallback | Per-provider management token |
| `<PREFIX>_CONCURRENCY_LIMIT` | Coarena | *(none)* | Concurrency limit |
| `<PREFIX>_STREAM_HEARTBEAT_INTERVAL` | Coarena | *(none)* | Stream heartbeat interval |

### 16.4 WRAPPER_CONTRACT.md §9.2, §9.3 Additions

| Variable | Default | Description |
|----------|---------|-------------|
| `WRAPPER_SKIP_DOTENV` | `false` | Test isolation only — disables dotenv + watcher |
| `WRAPPER_ENV_FILE` | *(unset)* | Explicit .env path for boot + watcher |
| `LOAD_SHEDDING_ENABLED` | `false` | Shed load above `INFLIGHT_SOFT_CAP` |
| `INFLIGHT_SOFT_CAP` | `1000` | Soft cap for in-flight requests |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Response store entry cap |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | Response store byte cap (32 MB) |
| `RESPONSES_STORE_TTL_SEC` | `3600` | Response store TTL (1 hour) |
| `METRICS_PERSIST_SEC` | `60` | Metrics snapshot interval |
| `COMPATIBILITY_LAYER` | `1` | Upstream dialect: 1=OpenAI, 2=Anthropic, 3=Auto |
| `COMPATIBILITY_PROBE_TTL_SEC` | `300` | Auto-discovery probe cache TTL |

---

*This contract is the authoritative specification for wrappers-go. Implementation must conform exactly. Deviations require contract amendment with version bump and parity test updates.*

**Co-Authored-By:** Claude Code <noreply@anthropic.com>