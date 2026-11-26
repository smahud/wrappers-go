# wrappers-go

Enterprise-grade multi-protocol AI gateway with native support for OpenAI Chat Completions, OpenAI Responses API, and Anthropic Messages API.

## Architecture

```
┌─────────────────────────────────────────────────────────────────┐
│                        wrappers-go Gateway                       │
├─────────────────────────────────────────────────────────────────┤
│  /v1/chat/completions    /v1/responses    /v1/messages          │
│         │                      │                    │           │
│         ▼                      ▼                    ▼           │
│  ┌─────────────────────────────────────────────────────────┐   │
│  │              Protocol Translation Layer                  │   │
│  │  Chat ↔ Responses ↔ Messages (6 translation paths)       │   │
│  └─────────────────────────────────────────────────────────┘   │
│         │                      │                    │           │
│         ▼                      ▼                    ▼           │
│  ┌──────────┐  ┌──────────┐  ┌──────────┐  ┌──────────┐       │
│  │  NVIDIA  │  │   Nous   │  │OpenRouter│  │ Coarena  │       │
│  └──────────┘  └──────────┘  └──────────┘  └──────────┘       │
└─────────────────────────────────────────────────────────────────┘
```

## Supported Protocols

| Client Protocol | Upstream Protocols | Translation |
|-----------------|-------------------|-------------|
| OpenAI Chat Completions | Chat, Responses, Messages | ✅ Full |
| OpenAI Responses API | Chat, Responses, Messages | ✅ Full |
| Anthropic Messages | Chat, Responses, Messages | ✅ Full |

## Streaming Support

All 22 streaming modes tested and compliant:
- Normal, NoSpace, KeepAlive, CRLF, Tools, Reasoning, ReasoningOnly
- NoFinish, NoTerminator, MidstreamError, UsageAfter, Empty
- Unicode, Slow, BigChunk, ByteSplit, Comments, DupFinish
- NullContent, EmptyChoices, ToolNoID, LongTool

## Contract Compliance

Implements WRAPPER_CONTRACT.md (v3.2, 2026-11-15) clauses:
- **§3 Streaming Contract**: B-01 through B-13, R-01 through R-08
- **§4 Input Handling**: Non-object JSON rejection (R-01)
- **§5 Authentication**: Fail-closed, per-request token read, byte-safe compare
- **§6 Resource Management**: Credential pool, connections, response store (3-axis bounds), lifecycle
- **§7 Shared Modules**: Parity mechanism, no shadowing
- **§8 Cross-Wrapper Parity**: Bug fix propagation, CI guards
- **§9 Configuration**: Hot swap (§9.3), compatibility layers, observability
- **§10 Observability**: Metrics persistence, error counters, X-Request-ID
- **§11 Testing**: 7 gates including hot-swap acceptance

## Quick Start

```bash
# Build
go build ./cmd/wrappers

# Run with .env configuration
./wrappers --config .env

# Or use WRAPPER_ENV_FILE for explicit path
WRAPPER_ENV_FILE=/path/to/.env ./wrappers

# Validate config only
./wrappers --dry-run

# Show version
./wrappers --version
```

## Configuration

Key configuration options via `.env` file or environment variables:

```bash
# Global
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=INFO
METRICS_ENABLED=true
DATA_DIR=./data
BEARER_TOKEN=your-client-token
ADMIN_TOKEN=your-admin-token
RATE_LIMIT_RPM=600
RATE_LIMIT_COOLDOWN_SEC=65
MAX_REQUEST_BYTES=10485760
SHUTDOWN_DRAIN_SEC=30

# Provider-specific (prefix: NVIDIA, NOUS, OPENROUTER, COARENA)
NVIDIA_ENABLED=true
NVIDIA_BASE_URL=https://integrate.api.nvidia.com/v1
NVIDIA_API_KEY=your-key-1
NVIDIA_API_KEY_2=your-key-2
NVIDIA_HARD_LIMIT_RPM=60
NVIDIA_SOFT_LIMIT_RPM=30
NVIDIA_KEY_COOLDOWN_MAX_SEC=300
NVIDIA_STREAM_SOCK_READ_TIMEOUT_SEC=600

# Compatibility layer: 1=OpenAI, 2=Anthropic, 3=Auto
COMPATIBILITY_LAYER=1
COMPATIBILITY_PROBE_TTL_SEC=300

# Response store for previous_response_id (3-axis bounds)
RESPONSES_STORE_MAX_ENTRIES=200
RESPONSES_STORE_MAX_BYTES=33554432
RESPONSES_STORE_TTL_SEC=3600

# Load shedding
LOAD_SHEDDING_ENABLED=false
INFLIGHT_SOFT_CAP=1000

# OpenRouter management
OPENROUTER_MANAGEMENT_TOKEN=mgmt-token  # falls back to BEARER_TOKEN

# Hot swap (deterministic watcher path)
WRAPPER_ENV_FILE=/path/to/.env          # boot + runtime watcher
WRAPPER_SKIP_DOTENV=                    # test isolation ONLY (not for production)
```

## API Endpoints

### OpenAI Compatible
- `POST /v1/chat/completions` - Chat completions
- `POST /v1/responses` - Responses API
- `GET /v1/responses/:id` - Get response
- `DELETE /v1/responses/:id` - Delete response
- `POST /v1/responses/:id/cancel` - Cancel response
- `POST /v1/embeddings` - Embeddings

### Anthropic Compatible
- `POST /v1/messages` - Messages API
- `POST /v1/messages/count_tokens` - Token counting

### NVIDIA Specific
- `POST /v1/rerank` - NeMo Retriever rerank
- `POST /v1/ranking` - Ranking
- `GET /v1/engines` - Available engines
- `GET /events` - Server-sent events

### OpenRouter Specific
- `GET /catalog/*` - Model catalog
- `GET /mcp/*` - MCP endpoints
- `POST /openrouter/keys` - Key management (requires management token)

### Public / Health
- `GET /health` - Health check (key pool status)
- `GET /ready` - Readiness (has available keys)
- `GET /version` - Version info
- `GET /v1/models` - List models
- `GET /v1/capabilities` - Provider capabilities
- `GET /metrics` - JSON metrics
- `GET /metrics/prom` - Prometheus metrics
- `GET /metrics/model-status` - Model status

### Admin (requires admin token)
- `GET /admin/config` - View config
- `POST /admin/config/reload` - Trigger hot reload
- `GET /admin/providers` - Provider status
- `POST /admin/providers/:name/keys` - Add key
- `DELETE /admin/providers/:name/keys` - Remove key
- `GET /admin/discovery` - Discovery status
- `POST /admin/discovery/refresh` - Refresh discovery

### Dashboard
- `GET /dashboard` - Web dashboard
- `GET /dashboard/*` - Dashboard assets

## Translation Paths

| From → To | Request | Response | Streaming |
|-----------|---------|----------|-----------|
| Chat → Responses | ChatToResponses | ResponsesToChatResponse | streamChatToResponses |
| Chat → Messages | ChatToMessages | MessagesResponseToChat | streamChatToMessages |
| Responses → Chat | ResponsesToChat | ChatToResponsesResponse | streamResponsesToChat |
| Responses → Messages | ResponsesToMessages | ChatResponseToMessages + MessagesResponseToChat | streamResponsesToMessages |
| Messages → Chat | MessagesToChat | ChatResponseToMessages | streamMessagesToChat |
| Messages → Responses | MessagesToResponses | ResponsesToChatResponse + ChatToResponsesResponse | streamMessagesToResponses |

## Hot Swap (API-Key Reload Without Restart)

Per WRAPPER_CONTRACT.md §9.3 (normative, final audit 2026-11-15):

**Capabilities:**
- Add, remove, replace, reorder, zero credentials without process restart
- State-preserving: retained credentials keep cooldowns, RPM windows, in-flight reservations, counters
- Matched by **api_key identity** (HMAC-SHA256 hash), labels are display-only
- Valid zero-key generation: pool goes empty, requests fail honestly, service stays alive
- Corrupt/unreadable files keep last-known-good snapshot with visible failed status
- Watcher handles: in-place writes, creates, atomic renames, deletion
- 2s debounce, 30s watchdog → 5s polling fallback
- Reloads execute on service event loop (500ms ticker), never on watcher thread
- Measured reload bound: **≤ 5 seconds** on local filesystem

**Operator Scenarios (all tested):**
1. Boot → 1 key → add 2nd → add 3rd/4th (scale up)
2. Remove one key mid-operation
3. Replace/reorder/duplicate keys
4. State retention across reloads (cooldowns, RPM, in-flight)
5. Remove last key → zero providers → re-add key (recovery)
6. Retired key not reselected during retry race
7. Atomic rename (vim/sed -i) applied within bound
8. Corrupt file → last-known-good kept → repair recovers
9. Active stream survives key removal (reservation released exactly once)
10. Shutdown/restart repeatability with clean boot

## Testing

```bash
# Unit tests
go test ./internal/...

# Compatibility tests
go test ./internal/compatibility/...

# Streaming tests (22 modes)
go test ./internal/streaming/...

# Simulation tests (1M combinations)
go test ./internal/gateway/... -run TestSimulation

# Discovery tests
go test ./internal/discovery/...

# Parity tests (CI guards)
go test ./tests/parity/...

# Hot swap acceptance tests
go test ./tests/... -run TestHotSwap

# Soak tests (requires running gateway)
go test ./tests/soak/... -seconds 7200
```

## Simulation Test Matrix (1,000,000+ Combinations)

The simulation test covers the full Cartesian product of:

| Dimension | Values | Count |
|-----------|--------|-------|
| Providers | nvidia, nous, openrouter, coarena | 4 |
| Surfaces | chat, responses, messages | 3 |
| Stream modes | non_stream, stream | 2 |
| Streaming modes | 22 modes (per contract) | 22 |
| Compatibility layers | 1 (OpenAI), 2 (Anthropic), 3 (Auto) | 3 |
| Auth states | valid, invalid, none | 3 |
| Key states | healthy, rate_limited, blocked | 3 |
| Error types | 4xx, 5xx, timeout, mid_stream | 4 |
| Model qualification | qualified, unqualified, unknown | 3 |
| Previous response ID | present, absent | 2 |
| Tool calling | present, absent | 2 |
| **Total** | | **~1,327,104** |

Run with full matrix:
```bash
go test ./internal/gateway -run TestSimulation_1M_Combinations -timeout 30m
```

CI runs 100k combinations (10% sample) for fast feedback.

## Project Structure

```
wrappers-go/
├── cmd/
│   ├── wrappers/          # Main gateway binary
│   ├── model-registry/    # Model catalog service
│   └── dashboard/         # Web dashboard
├── internal/
│   ├── compatibility/     # Protocol translation (6 paths)
│   ├── gateway/           # HTTP gateway & routing
│   ├── discovery/         # Protocol discovery & caching
│   ├── keypool/           # API key management (state-preserving hot swap)
│   ├── registry/          # Model registry client
│   ├── streaming/         # SSE parsing & streaming (22 modes)
│   ├── storage/           # Response store (SQLite, 3-axis bounds)
│   ├── providers/         # Provider implementations
│   │   ├── nvidia/        # NVIDIA NIM (richest surface)
│   │   ├── nous/          # Nous Research
│   │   ├── openrouter/    # OpenRouter
│   │   ├── coarena/       # Coarena
│   │   └── frozen/        # Blackbox, Opencode (frozen)
│   ├── config/            # Configuration + hot reload
│   ├── telemetry/         # Metrics & logging
│   └── common/            # Shared utilities
├── tests/
│   ├── parity/            # Contract parity guards
│   ├── e2e/               # End-to-end tests
│   ├── soak/              # Soak tests
│   └── hot_swap_acceptance_test.go  # Live hot swap verification
└── deploy/                # Deployment configs
```

## Requirements

- Go 1.19+
- SQLite3 (for response store)
- watchdog (optional, for fsnotify hot reload; polling fallback if absent)

## Observability

- **Metrics**: Prometheus format at `/metrics/prom`, JSON at `/metrics`
- **Health**: `/health` (key availability, in-flight), `/ready` (has keys)
- **Request tracing**: `X-Request-ID`, `X-Process-Time` on every response
- **Persistence**: Metrics snapshot every 60s (configurable), survives SIGKILL/OOM
- **Error counters**: Actually increment on streaming and error paths

## Enterprise Features

- ✅ Zero-downtime hot reload (API keys, providers, config)
- ✅ State-preserving credential rotation
- ✅ Graceful shutdown with in-flight drain
- ✅ Background task registry (no GC mid-flight)
- ✅ Three-axis bounded response store
- ✅ Load shedding with soft cap
- ✅ Multi-protocol translation with contract enforcement
- ✅ 22 streaming mode compliance
- ✅ Cross-wrapper parity guards in CI
- ✅ 1M+ combination simulation test matrix
- ✅ Live hot-swap acceptance tests (13 scenarios × providers)
- ✅ SDK compatibility (OpenAI SDK parses all wrapper outputs)
- ✅ Compatibility layer E2E (layer=2, layer=3 auto-discovery)

## License

Enterprise license - see LICENSE file.