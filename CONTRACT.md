# wrappers-go Technical Contract

**Version:** 1.0.0
**Last Updated:** 2026-11-30
**Status:** Spesifikasi teknis + status implementasi terverifikasi (lihat §12 dan README "Audit Status")

> Dokumen ini membedakan secara tegas antara **kontrak yang diharapkan** dan **keadaan yang terverifikasi di repo**. Klaim lama "PRODUCTION READY" pada laporan audit historis tidak lagi dipakai sebagai acuan.

---

## 1. Normative Reference

**Kontrak ini merujuk `WRAPPER_CONTRACT.md` (v3.2, 2026-11-15) sebagai spesifikasi normatif.** File tersebut **tidak ada di repo ini**; referensi implementasinya ada di `/root/wrapper`. Semua referensi ke sana bersifat eksternal dan tidak bisa dijadikan tautan lokal.

Setiap requirement di WRAPPER_CONTRACT.md tetap berlaku bagi wrappers-go. Dokumen ini mencatat detail implementasi Go, definisi tipe, kontrak antarmuka, dan kebijakan deviasi. Jika dokumen ini bertentangan dengan WRAPPER_CONTRACT.md, yang terakhir menang secara normatif — tetapi status kepatuhan aktual harus dibaca dari hasil verifikasi di §12.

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
│   ├── wrappers/          # Main gateway entry point
│   └── model-registry/    # Model registry CLI
├── internal/
│   ├── common/            # Shared utilities (parity with Python common/)
│   │   ├── auth.go        # Byte-safe auth, fail-closed
│   │   ├── body_guard.go  # JSON object validation (R-01)
│   │   ├── cooldown.go    # Shared cooldown policy (must not shadow)
│   │   └── retry.go       # Retry policy with model-capacity guard
│   ├── compatibility/     # Translation layer (parity with Python common/translations/)
│   │   └── translator.go  # Cross-protocol translation + streaming state machines
│   ├── config/            # Configuration with hot reload
│   │   ├── config.go      # Config struct, validation, fsnotify watcher
│   │   └── config_test.go
│   ├── discovery/         # Evidence-based capability discovery
│   │   ├── discovery.go   # Manager, capabilities, route plans
│   │   ├── evidence_store.go # Persisted evidence
│   │   ├── persistence.go # SQLite persistence
│   │   ├── plancache.go   # Route plan cache
│   │   └── prober.go      # Live probing
│   ├── gateway/           # HTTP gateway (Gin)
│   │   ├── gateway.go     # Router, handlers, middleware, reload
│   │   └── simulation_test.go # 1M+ combination simulation
│   ├── keypool/           # Credential pool
│   │   ├── pool.go        # Least-effective-load + round-robin
│   │   └── pool_test.go
│   ├── providers/         # Provider implementations
│   │   ├── interface.go   # Provider interface + all request/response types
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   └── frozen/        # Basis bersama (mock)
│   ├── registry/          # Model registry + call plans + outcomes
│   │   └── registry.go
│   ├── storage/           # Response store for previous_response_id
│   │   └── responsestore.go
│   ├── streaming/         # SSE parsing + 22 streaming modes
│   │   ├── sse.go         # Parser, modes, processors
│   │   ├── openai.go      # OpenAI-specific streaming
│   │   └── *_test.go
│   └── telemetry/         # Prometheus metrics + persistence
│       └── telemetry.go
├── tests/                 # Test fixtures and integration tests
├── data/                  # SQLite databases (runtime, diabaikan git)
├── go.mod / go.sum
├── .env.example           # Template konfigurasi tanpa rahasia
├── .gitignore             # File yang tidak boleh di-commit
├── CONTRACT.md            # Dokumen ini
└── README.md
```

> Paket `dashboard/`, `blackbox/`, `opencode/`, dan `coarena/` **tidak ada** di source yang di-commit. `frozen/` hanya berisi basis mock.

### 2.2 Provider Scope

Berdasarkan WRAPPER_CONTRACT.md §1 dan keadaan source yang di-commit:

| Provider | Status aktual | Keterangan |
|----------|---------------|------------|
| NVIDIA, Nous, OpenRouter | **Active** | Terdaftar di `config.go` provider prefixes |
| Coarena | **Tidak ada di source** | Referensi Python ada di `/root/wrapper`; untuk mengaktifkan harus membuat `internal/providers/coarena/` dan menambah prefix di `config.go` |
| Blackbox, OpenCode | **Tidak dikompilasi** | Hanya konsep "frozen" dalam kontrak; paketnya tidak ada di repo |

Tidak ada probe live terhadap provider frozen.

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

---

## 4. Provider Interface Contract

Defined in `internal/providers/interface.go`. All providers MUST implement all methods.

```go
type Provider interface {
    // Identity
    Name() string
    Capabilities() map[string]interface{}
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
    CountTokens(ctx context.Context, key *keypool.Key, req *CountTokensRequest) (*CountTokensResponse, error)

    // Embeddings
    Embeddings(ctx context.Context, key *keypool.Key, req *EmbeddingsRequest) (*EmbeddingsResponse, error)

    // NVIDIA Specific
    Rerank(ctx context.Context, key *keypool.Key, req *RerankRequest) (*RerankResponse, error)
    ImagesGenerations(ctx context.Context, key *keypool.Key, req *ImagesGenerationsRequest) (*ImagesGenerationsResponse, error)
    ImagesEdits(ctx context.Context, key *keypool.Key, req *ImagesEditsRequest) (*ImagesEditsResponse, error)
    ImagesVariations(ctx context.Context, key *keypool.Key, req *ImagesVariationsRequest) (*ImagesVariationsResponse, error)
    Ranking(ctx context.Context, key *keypool.Key, req *RankingRequest) (*RankingResponse, error)
    Engines(ctx context.Context, key *keypool.Key) (*EnginesResponse, error)
    Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error

    // OpenRouter Specific
    Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error)
    OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *OpenRouterCreateKeyRequest) (*OpenRouterKeyResponse, error)
    OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*OpenRouterListKeysResponse, error)
    OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error
    OpenRouterUpdateKey(ctx context.Context, key *keypool.Key, keyID string, req *OpenRouterCreateKeyRequest) (*OpenRouterKeyResponse, error)
    OpenRouterGetKey(ctx context.Context, key *keypool.Key, keyID string) (*OpenRouterKeyResponse, error)
    OpenRouterRotateKey(ctx context.Context, key *keypool.Key, oldKeyHash, newName string, newLimit *int) (*OpenRouterKeyResponse, error)
    OpenRouterKeyUsage(ctx context.Context, key *keypool.Key) (interface{}, error)

    // MCP
    MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error
}
```

### 4.1 Provider Implementations

| Provider | File | Status |
|----------|------|--------|
| NVIDIA | `internal/providers/nvidia/nvidia.go` | ✅ Active |
| Nous | `internal/providers/nous/nous.go` | ✅ Active |
| OpenRouter | `internal/providers/openrouter/openrouter.go` | ✅ Active |
| Coarena | `internal/providers/coarena/` | ❌ **TIDAK ADA** di source yang di-commit |
| Blackbox | `internal/providers/blackbox/` | ❌ Tidak ada (konsep frozen) |
| OpenCode | `internal/providers/opencode/` | ❌ Tidak ada (konsep frozen) |

### 4.2 Capability Matrix

```go
// NVIDIA
Capabilities() map[string]interface{}{
    "chat": true, "responses": true, "messages": true,
    "embeddings": true, "rerank": true, "images": true,
    "ranking": true, "engines": true, "events": true,
    "model_discovery": true, "capabilities": true, "native_forward": true,
}

// Nous
Capabilities() map[string]interface{}{
    "chat": true, "responses": true, "messages": true,
    "embeddings": false, // Returns 501
    "model_discovery": true, "capabilities": true, "native_forward": true,
    "streaming": true, "dynamic_aliases": true, "free_only": config.FreeOnly,
}

// OpenRouter
Capabilities() map[string]interface{}{
    "chat": true, "responses": true, "messages": true,
    "embeddings": true, "images": true,
    "catalog": true, "key_management": true, "mcp": true,
    "model_discovery": true, "streaming": true, "function_calling": true,
    "reasoning": true, "structured_output": true,
}
```

---

## 5. Gateway Behavior Contract

### 5.1 Request Routing

```
Client Request → Auth → Rate Limit → Body Guard → Route Resolution → Provider → Response
                      ↓              ↓
                 Key Pool      Translation
```

### 5.2 Canonical Model IDs

Format: `wrapper-<provider>/<upstream-model-id>`

Examples:
- `wrapper-nvidia/gpt-4`
- `wrapper-nous/anthropic/claude-3-opus`
- `wrapper-openrouter/openai/gpt-4`

### 5.3 Translation Paths

| Client Protocol | Upstream Protocol | Mode | Converter |
|-----------------|-------------------|------|-----------|
| Chat | Chat | native | - |
| Responses | Responses | native | - |
| Messages | Messages | native | - |
| Responses | Chat | translate | `responses_to_chat` |
| Messages | Chat | translate | `messages_to_chat` |
| Chat | Responses | translate | `chat_to_responses` |
| Chat | Messages | translate | `chat_to_messages` |
| Messages | Responses | translate | `messages_to_responses` |
| Responses | Messages | translate | `responses_to_messages` |

### 5.4 Fallback Policy

Per WRAPPER_CONTRACT.md §2.3: Translation fallback **ONLY** for definitive 404/405/501 from upstream probe evidence.

```go
// Special case: Responses -> Chat fallback ONLY for 404/405/501
if clientProtocol == "responses" {
    cap := getCapability("responses")
    if cap.Status == Unsupported && cap.Evidence.Source == "probe" {
        if cap.Evidence.Result == "not_found" || cap.Evidence.Result == "method_not_allowed" || cap.Evidence.Result == "not_implemented" {
            // Fallback to Chat
        }
    }
}
```

---

## 6. Key Pool Contract

### 6.1 Selection Algorithm

**Least-Effective-Load + Round-Robin Tie-Break**

```go
// Effective load = current_rpm + in_flight
// Select minimum effective_load, round-robin among ties
```

### 6.2 Key State Machine

```
Available → (Acquire) → InFlight → (Release/Success) → Available
                    → (Release/Error+Retriable) → Cooldown → (Expire) → Available
                    → (Release/Error+NonRetriable) → Available
                    → (HardBlock) → HardBlocked
```

### 6.3 Contracts

- **isBlocked()**: Side-effect-free predicate (reads only)
- **ExpireCooldowns()**: Separate mutation operation
- **record()**: Telemetry only; in-flight accounting explicit
- **Exactly-once**: `incrementInFlight()` / `decrementInFlight()` with atomic guard

### 6.4 Cooldown Policy

Shared implementation: `internal/common/cooldown.go:ShouldCooldownKey()`

**Retriable (triggers cooldown)**: 401, 402, 403, 408, 409, 429, 5xx
**NOT Retriable (no cooldown)**: Model capacity errors (model_capacity, capacity_exceeded, quota_exceeded, etc.)

---

## 7. Discovery Contract

### 7.1 Evidence Sources

| Source | Confidence | Scope |
|--------|------------|-------|
| Catalog | 0.85 | Provider/Model |
| Probe | 0.90-1.0 | Provider/Model/Credential |
| Metadata | 0.70 | Provider |
| Config | 0.70 | Provider |
| Cache | 0.60 | Provider |

### 7.2 Capability Status

```go
type CapabilityStatus string
const (
    CapabilitySupported   = "supported"
    CapabilityUnsupported = "unsupported"
    CapabilityUnknown     = "unknown"
    CapabilityUnavailable = "unavailable"
)
```

### 7.3 Route Plan

```go
type RoutePlan struct {
    Provider          string
    ClientProtocol    string
    UpstreamProtocol  string
    Path              string
    Mode              string // native, translate, unavailable, optimistic
    Converter         string
    EvidenceFreshness time.Time
    Generation        int64
}
```

### 7.4 Invalidation Triggers

- Config change (base URL, keys, enabled, compatibility layer, probe TTL)
- Provider added/removed
- Hot reload signal

---

## 8. Streaming Contract (22 Modes)

Defined in `internal/streaming/sse.go:AllStreamingModes()`

| Mode | Description |
|------|-------------|
| normal | Standard SSE frames |
| nospace | No space after colon |
| keepalive | Heartbeat comments |
| crlf | CRLF line endings |
| tools | Tool call fragments |
| reasoning | Reasoning content |
| reasoning_only | Only reasoning, no text |
| nofinish | Missing finish_reason |
| noterminator | Missing [DONE] |
| midstream_error | Error frame mid-stream |
| usage_after | Usage after completion |
| empty | Empty frames |
| unicode | Multibyte split across chunks |
| slow | Slow trickle |
| bigchunk | Large frames |
| bytesplit | UTF-8 split across chunks |
| comments | SSE comments |
| dupfinish | Duplicate finish_reason |
| nullcontent | Null content values |
| emptychoices | Empty choices array |
| toolnoid | Tool calls without ID |
| longtool | Long tool arguments |

### 8.1 Anthropic Streaming (Messages)

State machine in `internal/compatibility/translator.go:AnthropicStreamState`

**Contract §3.2-3.5**:
1. `message_start` emitted exactly once
2. `content_block_start`/`delta`/`stop` per block
3. `message_delta` with `stop_reason`
4. `message_stop` exactly once
5. `[DONE]` terminator exactly once
6. Heartbeat at clean boundaries
7. Content dropped after `finish_reason` (counted, not returned)
8. Mid-stream error → proper error event, then `[DONE]`

### 8.2 Responses Streaming

State machine in `internal/compatibility/translator.go:ResponsesStreamState`

**Events**: `response.created`, `response.output_text.delta`, `response.function_call_arguments.delta`, `response.reasoning.delta`, `response.completed`, `response.failed`, `response.usage`, `[DONE]`

### 8.3 Native Passthrough

`internal/streaming/openai.go:NativeStreamProcessor` preserves raw bytes, injects heartbeats at frame boundaries.

---

## 9. Configuration Contract

### 9.1 Environment Variable Precedence (WRAPPER_CONTRACT.md §9.3)

1. **OS Environment** (paling tinggi — diset saat proses start)
2. **Explicit `WRAPPER_ENV_FILE`** (jika diset)
3. **File `.env`** (default)
4. **Default di `config.go`** (paling rendah)

Template resmi adalah [`.env.example`](.env.example): semua kunci/token sengaja dikosongkan. Salin ke `.env` dan isi sendiri. `.env` dan `.env.*` sudah dikecualikan oleh [`.gitignore`](.gitignore), kecuali `.env.example`.

### 9.2 Global Configuration

```go
type Config struct {
    Host                     string
    Port                     int
    BearerToken              string        // REQUIRED when REQUIRE_AUTH=true
    AdminToken               string
    LogLevel                 string
    DataDir                  string
    ConnectTimeout           time.Duration
    RequestTimeout           time.Duration
    StreamSockReadTimeout    time.Duration // Per-read timeout for streaming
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

    // WRAPPER_CONTRACT.md §9.2, §9.3
    SkipDotEnv               bool   // WRAPPER_SKIP_DOTENV (test isolation only)
    LoadSheddingEnabled      bool   // LOAD_SHEDDING_ENABLED (default false)
    InFlightSoftCap          int    // INFLIGHT_SOFT_CAP (default 1000)
    OpenRouterManagementToken string
    ResponsesStoreMaxEntries int
    ResponsesStoreMaxBytes   int64
    ResponsesStoreTTLSec     int
    MetricsPersistSec        int
    CompatibilityLayer       int    // 1=OpenAI, 2=Anthropic, 3=Auto
    CompatibilityProbeTTLSec int
}
```

### 9.3 Provider Configuration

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
    StreamIdleTimeout   time.Duration
    StreamBufferSize    int
    StreamMaxSize       int64
    StreamUsageTelemetry bool   // NVIDIA
    ManagementToken    string    // OpenRouter
    LoadSheddingEnabled bool
}
```

### 9.4 OpenRouter ManagementToken Fallback

Per WRAPPER_CONTRACT.md:
1. `OPENROUTER_MANAGEMENT_TOKEN` (provider-specific)
2. Global `OPENROUTER_MANAGEMENT_TOKEN`
3. `BEARER_TOKEN` (last resort)

---

## 10. Hot Reload Contract (WRAPPER_CONTRACT.md §9.3)

### 10.1 Watcher Behavior

- **Events handled**: Write, Create, Rename, Delete (fsnotify)
- **Debounce**: 2 seconds
- **Watchdog**: 30 seconds → polling fallback (5s interval)
- **Directory watch fallback** if file missing

### 10.2 Reload Processing

- **On service event loop** (not watcher thread)
- **Measured bound**: ≤5 seconds (logged, warned if exceeded)
- **Validation before apply**: Corrupt/invalid → last known good
- **State preservation**: Key cooldowns, RPM windows, in-flight preserved

### 10.3 Reload API

```go
// Gateway methods
OnConfigReloadSignal(newCfg *Config) error  // Called from config.ProcessReload
ProcessPendingReload()                       // Called from service loop
ReloadPending() bool                         // Check if reload pending
```

---

## 11. Observability Contract

### 11.1 Metrics (Prometheus)

| Metric | Type | Labels |
|--------|------|--------|
| `gateway_requests_total` | Counter | provider, surface, method, status |
| `gateway_request_duration_seconds` | Histogram | provider, surface |
| `gateway_inflight_streams` | Gauge | provider |
| `gateway_key_pool_size` | Gauge | provider, status |
| `gateway_discovery_total` | Counter | provider, result |
| `gateway_plan_cache_hits_total` | Counter | provider |
| `gateway_plan_cache_misses_total` | Counter | provider |
| `gateway_translation_total` | Counter | provider, from, to, status |
| `gateway_response_store_ops_total` | Counter | operation, status |
| `gateway_model_outcomes_total` | Counter | provider, model, credential_hash, outcome |

### 11.2 Persistence

- **Snapshot interval**: `METRICS_PERSIST_SEC` (default 60s)
- **File**: `$DATA_DIR/metrics.prom.json`
- **Atomic write**: Temp file + rename
- **Restore on startup**: `LoadSnapshotFromFile()`

### 11.3 Structured Logging

- **Library**: zap (JSON output)
- **Fields**: request_id, provider, surface, status, duration_ms, error
- **Trace ID**: `X-Request-ID` header propagated through context

### 11.4 Health Endpoints

| Endpoint | Auth | Response |
|----------|------|----------|
| `/health` | Optional | status, version, providers{keys_total, keys_available, keys_blocked, in_flight}, in_flight |
| `/ready` | Optional | status: ready/not ready, reason |
| `/version` | Optional | version, commit, buildTime |

---

## 12. Testing Contract (WRAPPER_CONTRACT.md §11)

### 12.1 Seven Gates

Verifikasi langsung 2026-11-30: `go build ./...` exit 0; `go test -timeout 90s ./...` tidak hijau.

| Gate | Test | Pass Criteria | Status terverifikasi |
|------|------|---------------|----------------------|
| 1 | Unit + Parity + Regression | `go test ./...` semua lulus | ❌ FAIL — 3 paket timeout: `internal/gateway`, `tests`, `tests/soak` |
| 2 | Live Agent-Traffic E2E | 528 combinations pass | ❌ TIDAK ADA — script `tests/e2e_runtime/*.py` tidak ada di repo |
| 3 | SDK Compatibility | OpenAI/Anthropic/Codex SDKs work | ⚠️ BELUM DIVERIFIKASI ULANG (klaim lama 5/5) |
| 4 | COMPATIBILITY_LAYER E2E | All 3 modes (1,2,3) verified | ⚠️ BELUM DIVERIFIKASI ULANG (klaim lama 18/18) |
| 5 | Full Matrix Audit | 240 checks pass | ⚠️ BELUM DIVERIFIKASI ULANG — paket `tests` timeout |
| 6 | Soak Load Test | Sustained load, no leaks | ❌ TIMEOUT (90s) |
| 7 | Active Production Acceptance | Hot swap, error handling, continuity | ❌ TIMEOUT (90s) |

> **Tidak ada `.github/workflows`, Dockerfile, Makefile, atau LICENSE.** Gate 1 tidak bisa dinyatakan PASS tanpa pipeline CI yang menjalankannya secara konsisten. Paket lulus pada verifikasi ini: `internal/compatibility`, `internal/config`, `internal/discovery`, `internal/keypool`, `internal/registry`, `internal/storage`, `internal/streaming`, `tests/e2e`, `tests/parity`.

### 12.2 Parity CI Guards

| Guard | Check | File | Status |
|-------|-------|------|--------|
| R04 | No loop variable shadows function parameter | `tests/parity/parity_test.go` | ✅ PASS |
| R08 | No unguarded choices[N] indexing | `tests/parity/parity_test.go` | ✅ PASS |
| Heartbeat | Sentinel heartbeat, not wait-for | `tests/parity/parity_test.go` | ✅ PASS |
| Cooldown | No local cooldown, use shared | `tests/parity/parity_test.go` | ✅ PASS |

### 12.3 Simulation Test — **CONTRACT REQUIREMENT: ≥98% PASS RATE**

`internal/gateway/simulation_test.go` — 1M+ combinations:
- 22 streaming modes × 3 surfaces = 66 base combinations
- × translation paths (native, translate, unavailable)
- × error injection scenarios
- × key pool states

**Hasil historis (2026-11-28, sudah usang):**

| Test Suite | Passed | Total | Rate | Contract |
|------------|--------|-------|------|----------|
| Core Combinations | 4,320 | 4,320 | 100.00% | ✅ |
| Streaming Modes (All 22) | 40 | 44 | 90.91% | ❌ |
| 1M+ Combinations | 3,860 | 3,974 | 97.13% | ❌ di bawah 98% |

Kegagalan historis: mode `nofinish` (tanpa `[DONE]`) dan `dupfinish` (`[DONE]` ganda), masing-masing 12 kasus. Perbaikan normalisasi streaming masuk commit `d5bc8f3`.

> **Status 2026-11-30: BELUM TERVERIFIKASI ULANG.** `internal/gateway` timeout pada batas 90s sehingga angka ≥98% **tidak boleh diklaim**. Untuk menutup gate ini, jalankan simulasi dengan batas waktu memadai dan simpan hasilnya di repo, misalnya `go test ./internal/gateway/... -run TestSimulation -timeout 30m`.
>
> Kewajiban kontrak tetap berlaku: `[DONE]` tepat satu kali per stream, deduplikasi frame upstream, dan error di tengah stream harus menghasilkan event error + `[DONE]`.

---

## 13. NFR Specifications

| NFR | Requirement | Current Status |
|-----|-------------|----------------|
| NFR-01 | Gateway overhead <10ms p99 | ❌ No automated verification |
| NFR-02 | Concurrent streams ≥1000 | ❌ Belum diverifikasi; load shedding default off |
| NFR-03 | Hot reload ≤5s | ⚠️ Pernah diukur, tanpa enforcement runtime |
| NFR-04 | Graceful shutdown ≤30s | ✅ Diimplementasikan |
| NFR-05 | Memory <100MB idle | ❌ Tidak ada batas memori aktif; `GOMEMLIMIT` tidak dibaca kode |
| NFR-06 | 99.9% availability | ❌ Tidak ada circuit breaker dan tidak ada konfigurasi HA di repo |
| NFR-07 | Single http.Client per provider | ✅ Verified |
| NFR-08 | Connection pooling configured | ✅ MaxIdleConns=100-200 |
| NFR-09 | Load shedding off by default | ✅ Verified |
| NFR-10 | Streaming per-read timeout | ❌ Uses total timeout (300s) |

---

## 14. Deviation Policy

Where Go implementation differs from Python reference:

| Area | Python | Go | Rationale |
|------|--------|-----|-----------|
| Config | `python-dotenv` global | `godotenv.Read` map + os.Getenv | Test isolation, deterministic |
| Key Pool | asyncio.Lock | sync.Mutex + atomic | Go concurrency model |
| Hot Reload | watchdog + polling | fsnotify + watchdog + polling | Better event handling |
| Metrics | JSON file | Prometheus + snapshot | Industry standard |
| Discovery | In-memory | SQLite persistence | Survivability |
| Response Store | In-memory | SQLite tenant-namespaced | Correctness |
| Streaming | Custom | 22-mode SSE parser | Contract compliance |
| Translation | common/translations | internal/compatibility | Type-safe, compiled |

---

## 15. Error Handling

### 15.1 SDK-Shaped Errors

**OpenAI format** (Chat, Responses, Embeddings, Images):
```json
{"error": {"type": "error_type", "message": "description"}}
```

**Anthropic format** (Messages):
```json
{"type": "error", "error": {"type": "error_type", "message": "description"}}
```

### 15.2 Status Code Mapping

| Upstream | Gateway |
|----------|---------|
| 400 | 400 |
| 401, 403 | 401 |
| 404 | 404 |
| 429 | 429 |
| 500, 502, 503, 504 | 502 |
| Model capacity | 503 (no key cooldown) |

### 15.3 Streaming Errors

- Mid-stream error → proper error event per protocol
- `[DONE]` always emitted after error
- No transport errors injected as model text

---

## 16. Security Requirements

1. **Fail-closed auth**: `REQUIRE_AUTH=true` + missing `BEARER_TOKEN` → 503
2. **Byte-safe comparison**: `subtle.ConstantTimeCompare()` untuk semua pemeriksaan token (`internal/common/auth.go`)
3. **Header sanitization**: `sanitize_header_value()` on all forwarded headers
4. **Admin separation**: `ADMIN_TOKEN` distinct from `BEARER_TOKEN`
5. **OpenRouter management**: Separate `MANAGEMENT_TOKEN`
6. **Public paths exact-matched**: No prefix matching
7. **Request body limits**: `MAX_REQUEST_BYTES` (default 10MB)
8. **SQL injection prevention**: Parameterized queries only
9. **No secrets in logs**: Keys hashed for display (`key[:4]...key[-4:]`)

---

## 17. Versioning & Compatibility

- **Go version**: 1.19+ (sesuai `go.mod`; diverifikasi dengan Go 1.19.8)
- **Contract version**: 1.0.0
- **Normative spec**: WRAPPER_CONTRACT.md v3.2 (eksternal, tidak ada di repo)
- **Release artefacts**: belum ada CI, Dockerfile, Makefile, atau LICENSE
- **Breaking changes**: Require major version bump
- **Deprecation**: 2 minor versions notice

---

## Appendix: Quick Reference

### Key Files

| Purpose | File |
|---------|------|
| Provider interface | `internal/providers/interface.go` |
| NVIDIA provider | `internal/providers/nvidia/nvidia.go` |
| Nous provider | `internal/providers/nous/nous.go` |
| OpenRouter provider | `internal/providers/openrouter/openrouter.go` |
| Gateway | `internal/gateway/gateway.go` |
| Config | `internal/config/config.go` |
| Key Pool | `internal/keypool/pool.go` |
| Discovery | `internal/discovery/discovery.go` |
| Translation | `internal/compatibility/translator.go` |
| Streaming | `internal/streaming/sse.go`, `openai.go` |
| Response Store | `internal/storage/responsestore.go` |
| Telemetry | `internal/telemetry/telemetry.go` |
| Registry | `internal/registry/registry.go` |
| Template konfigurasi | `.env.example` |
| Daftar file yang diabaikan | `.gitignore` |

> `WRAPPER_CONTRACT.md`, dashboard, Coarena, Blackbox, dan OpenCode tidak tersedia di repo ini; lihat §1 dan §2.2.

### Environment Variables Quick Reference

```bash
# Salin template lengkapnya: cp .env.example .env
# Semua kunci/token di .env.example sengaja dikosongkan.
BEARER_TOKEN=          # wajib bila REQUIRE_AUTH=true
NVIDIA_API_KEY_1=      # bila NVIDIA_ENABLED=true
NOUS_API_KEY_1=        # bila NOUS_ENABLED=true
OPENROUTER_API_KEY_1=  # bila OPENROUTER_ENABLED=true

# Opsional
ADMIN_TOKEN=
OPENROUTER_MANAGEMENT_TOKEN=
WRAPPER_ENV_FILE=/path/.env
DATA_DIR=./data
LOG_LEVEL=INFO
```

`.env` dan `.env.*` dikecualikan git, kecuali `.env.example`.

---

*End of CONTRACT.md — This document is the authoritative technical reference for wrappers-go. All patches, fixes, and upgrades must reference this contract.*