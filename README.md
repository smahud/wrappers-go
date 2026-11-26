# wrappers-go

A high-performance Go rewrite of the Python AI Gateway wrapper system, providing unified access to multiple LLM providers (NVIDIA, Nous, OpenRouter, Coarena, Blackbox, Opencode) through OpenAI, Anthropic, and Responses API surfaces.

## Features

- **Multi-provider support**: NVIDIA, Nous, OpenRouter, Coarena, Blackbox, Opencode
- **Multiple API surfaces**: OpenAI Chat Completions, OpenAI Responses, Anthropic Messages, Embeddings, Images, Rerank, Ranking
- **Protocol translation**: Automatic translation between API surfaces (Chat ↔ Responses ↔ Messages)
- **Streaming support**: Full SSE streaming with heartbeat, error transparency, and tool call support
- **Key management**: Per-provider key pools with RPM limiting, cooldown, and load shedding
- **Hot reload**: Configuration reload without restart (≤5s bound, PID-pinned)
- **Observability**: Prometheus metrics (`/metrics/prom`), request tracing, model outcome tracking
- **Persistence**: Metrics and discovery data survive restarts (JSON snapshot + SQLite)
- **Authentication**: Fail-closed auth with Bearer token, exact public-path matching
- **Rate limiting**: Per-IP RPM limiting with cooldown

## Quick Start

```bash
# Build
go build -o wrappers-go ./cmd/wrappers

# Create config
cat > .env << 'EOF'
HOST=127.0.0.1
PORT=9900
BEARER_TOKEN=your-secret-token
ADMIN_TOKEN=admin-secret-token
LOG_LEVEL=INFO
DATA_DIR=./data
METRICS_ENABLED=true
REQUIRE_AUTH=true

# Provider configuration (at least one required)
NVIDIA_ENABLED=true
NVIDIA_API_KEY=your-nvidia-key
NVIDIA_BASE_URL=https://integrate.api.nvidia.com/v1

NOUS_ENABLED=true
NOUS_API_KEY=your-nous-key
NOUS_BASE_URL=https://inference-api.nousresearch.com/v1

OPENROUTER_ENABLED=true
OPENROUTER_API_KEY=your-openrouter-key
OPENROUTER_BASE_URL=https://openrouter.ai/api/v1
EOF

# Run
./wrappers-go --config .env
```

## API Endpoints

### Public (no auth)
- `GET /health` - Health check with key pool status
- `GET /ready` - Readiness check (has available keys)
- `GET /version` - Version info
- `GET /v1/models` - List available models
- `GET /v1/models/:model` - Get model details
- `GET /api/tags` - Ollama-compatible tags
- `GET /v1/capabilities` - Provider capabilities
- `GET /metrics/prom` - Prometheus metrics

### Authenticated (Bearer token required)
- `POST /v1/chat/completions` - OpenAI Chat Completions
- `POST /v1/responses` - OpenAI Responses
- `GET /v1/responses/:id` - Get response
- `DELETE /v1/responses/:id` - Delete response
- `POST /v1/responses/:id/cancel` - Cancel response
- `POST /v1/messages` - Anthropic Messages
- `POST /v1/messages/count_tokens` - Count tokens
- `POST /v1/embeddings` - Embeddings
- `POST /v1/rerank` - Rerank (NVIDIA)
- `POST /v1/ranking` - Ranking (NVIDIA)
- `POST /v1/images/generations` - Image generation
- `POST /v1/images/edits` - Image edits
- `POST /v1/images/variations` - Image variations
- `GET /v1/engines` - NVIDIA engines
- `GET /events` - NVIDIA events stream

### Admin (Admin token required)
- `GET /admin/config` - View configuration
- `POST /admin/config/reload` - Trigger reload
- `GET /admin/providers` - Provider status
- `GET /admin/discovery` - Discovery status
- `POST /admin/discovery/refresh` - Refresh discovery

### OpenRouter Key Management (Management token required)
- `POST /openrouter/keys` - Create key
- `GET /openrouter/keys` - List keys
- `GET /openrouter/keys/:id` - Get key
- `PATCH /openrouter/keys/:id` - Update key
- `DELETE /openrouter/keys/:id` - Delete key
- `POST /openrouter/keys/rotate` - Rotate key
- `GET /openrouter/keys/usage` - Key usage

## Configuration

All configuration via environment variables or `.env` file. See `.env.example` for all options.

Key settings:
- `HOST` / `PORT` - Server bind address
- `BEARER_TOKEN` - API authentication token (required if `REQUIRE_AUTH=true`)
- `ADMIN_TOKEN` - Admin API token
- `LOG_LEVEL` - DEBUG, INFO, WARN, ERROR
- `DATA_DIR` - Data directory for persistence
- `METRICS_ENABLED` - Enable Prometheus metrics
- `REQUIRE_AUTH` - Require authentication (default: true)
- `DISABLE_AUTH` - Disable auth entirely (default: false)

Provider settings (per provider):
- `NVIDIA_ENABLED` / `NOUS_ENABLED` / `OPENROUTER_ENABLED` / `COARENA_ENABLED` / `BLACKBOX_ENABLED` / `OPENCODE_ENABLED`
- `NVIDIA_API_KEY` / `NOUS_API_KEY` / etc. - API keys (supports multiple via `NVIDIA_API_KEY_1`, `NVIDIA_API_KEY_2`, ...)
- `NVIDIA_BASE_URL` - Upstream base URL
- `NVIDIA_SOFT_LIMIT_RPM` / `NVIDIA_HARD_LIMIT_RPM` - Rate limits
- `NVIDIA_KEY_COOLDOWN_MAX_SEC` - Max cooldown on error

## Prometheus Metrics

The `/metrics/prom` endpoint exposes metrics in Prometheus format:

```
# Gateway request counters
gateway_requests_total{provider="nvidia",surface="chat",method="POST",status="200"}
gateway_request_duration_seconds{provider="nvidia",surface="chat"}

# Key pool gauges
gateway_key_pool_size{provider="nvidia",status="available"}
gateway_key_pool_size{provider="nvidia",status="blocked"}
gateway_key_pool_size{provider="nvidia",status="in_flight"}
gateway_key_pool_size{provider="nvidia",status="total"}

# Streaming gauges
gateway_inflight_streams{provider="nvidia"}

# Discovery counters
gateway_discovery_total{provider="nvidia",result="success"}

# Plan cache
gateway_plan_cache_hits_total{provider="nvidia"}
gateway_plan_cache_misses_total{provider="nvidia"}

# Translation counters
gateway_translation_total{provider="nvidia",from="chat",to="responses",status="success"}

# Response store
gateway_response_store_ops_total{operation="store",status="success"}

# Model outcomes
gateway_model_outcomes_total{provider="nvidia",model="...",credential_hash="...",outcome="success"}

# Streaming metrics
gateway_streaming_bytes_total{provider="nvidia",path="/v1/chat/completions"}
gateway_streaming_duration_seconds{provider="nvidia",path="/v1/chat/completions"}
```

## Protocol Translation

The gateway automatically translates between API surfaces based on provider capabilities:

- **Chat → Responses**: For providers supporting Responses but not Chat
- **Chat → Messages**: For providers supporting Messages but not Chat
- **Responses → Chat**: For providers supporting Chat but not Responses
- **Responses → Messages**: For providers supporting Messages but not Responses
- **Messages → Chat**: For providers supporting Chat but not Messages
- **Messages → Responses**: For providers supporting Responses but not Messages

Translation is configured per-provider via `COMPATIBILITY_LAYER` (1=OpenAI, 2=Anthropic, 3=Auto-discovery).

## Streaming Contract

Full streaming support per WRAPPER_CONTRACT.md §3:
- SSE parsing with block lifecycle management
- Parallel tool calls with proper ordering
- Heartbeat emission (15s default)
- Error transparency (mid-stream errors → SSE error events)
- Proper terminator handling (`data: [DONE]\n\n`)
- Generator cleanup on client disconnect

## Hot Reload

Configuration reload without restart (WRAPPER_CONTRACT.md §9.3):
- File watcher with 2s debounce (fsnotify + polling fallback)
- Service event loop processing (not watcher thread)
- Ownership-based key pool reconciliation
- State-preserving pool sync by API key identity
- Valid zero-key generations
- Corrupt file → last known good with visible status
- ≤5s measured reload bound
- PID-pinned (no process restart)

## Persistence

- **Metrics**: JSON snapshot every 60s (configurable), survives SIGKILL/OOM
- **Discovery**: SQLite with evidence store and plan cache
- **Response store**: SQLite with TTL, bounded by entries/bytes
- **Key pools**: In-memory with hot-reload state preservation

## Testing

```bash
# Unit tests
go test ./...

# Integration tests
go test ./tests/...

# Full matrix audit
go test ./tests/full_matrix_audit_test.go

# Soak test
go test ./tests/soak/... -soak.duration=300s
```

## Architecture

```
cmd/wrappers/main.go          # Entry point, config, server
internal/
  config/                     # Configuration loading & hot reload
  gateway/                    # HTTP gateway, routing, middleware
  keypool/                    # Key pool management
  telemetry/                  # Prometheus metrics & persistence
  storage/                    # Response store (SQLite)
  discovery/                  # Protocol/model discovery
  registry/                   # Model registry & outcome tracking
  compatibility/              # Protocol translation
  streaming/                  # SSE parsing & streaming state
  providers/                  # Provider implementations
    nvidia/                   # NVIDIA provider
    nous/                     # Nous provider
    openrouter/               # OpenRouter provider
    coarena/                  # Coarena provider
    frozen/                   # Blackbox, Opencode (frozen)
  common/                     # Shared utilities (auth, body guard, retry, cooldown)
```

## Requirements

- Go 1.21+
- SQLite3 (CGO enabled)

## License

Enterprise-grade AI Gateway implementation.