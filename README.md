# Wrappers-Go

**High-performance Go implementation of the Wrapper monorepo contract — API backends for OpenAI and Anthropic compatible clients including Claude Code, Codex, and OpenCode.**

## Overview

Wrappers-Go is a production-grade protocol proxy that provides:
- **Multi-provider support**: NVIDIA NIM, Nous Research, OpenRouter (Coarena frozen)
- **Native protocol forwarding**: OpenAI Chat ↔ OpenAI Chat, OpenAI Responses ↔ OpenAI Responses, Anthropic Messages ↔ Anthropic Messages
- **Cross-protocol translation**: OpenAI ↔ Anthropic with validated feature coverage
- **Multi-key rotation**: Least-effective-load selection with per-key cooldown and RPM pacing
- **Streaming with heartbeats**: Sentinel-task pattern for idle detection, CRLF normalization, 22 streaming mode support
- **Conversation continuity**: Tenant-namespaced `previous_response_id` store bounded on entries, bytes, and TTL
- **Hot-swap credentials**: Add/remove/replace/reorder/zero keys without restart (≤5s reload bound)
- **Observability**: Prometheus metrics with persistence across restarts, structured logging, request correlation
- **Enterprise features**: Graceful shutdown, rate limiting, authentication, request size limits, config validation

## Quick Start

```bash
# Build
go build -o wrappers-go ./cmd/wrappers/

# Configure
cp .env.example .env
# Edit .env with your API keys

# Run
./wrappers-go
```

## Configuration

All configuration via environment variables (`.env` file or OS environment):

| Variable | Default | Description |
|---|---|---|
| `HOST` | `127.0.0.1` | Bind address |
| `PORT` | `9900` | Bind port |
| `BEARER_TOKEN` | *(required)* | Client authentication token |
| `REQUIRE_AUTH` | `true` | Fail closed when no token |
| `NVIDIA_API_KEY_1..N` | *(none)* | NVIDIA NIM credentials |
| `NOUS_API_KEY_1..N` | *(none)* | Nous Research credentials |
| `OPENROUTER_API_KEY_1..N` | *(none)* | OpenRouter credentials |
| `NVIDIA_BASE_URL` | `https://integrate.api.nvidia.com/v1` | NVIDIA upstream |
| `NOUS_BASE_URL` | `https://inference-api.nousresearch.com` | Nous upstream |
| `OPENROUTER_BASE_URL` | `https://openrouter.ai/api/v1` | OpenRouter upstream |
| `RATE_LIMIT_RPM` | `600` | Per-IP rate limit (0=disabled) |
| `SHUTDOWN_DRAIN_SEC` | `30` | Graceful drain window |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Response store entry cap |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | Response store byte cap (32MB) |
| `RESPONSES_STORE_TTL_SEC` | `3600` | Response store TTL |
| `COMPATIBILITY_LAYER` | `1` | Upstream dialect: 1=OpenAI, 2=Anthropic, 3=Auto |
| `LOAD_SHEDDING_ENABLED` | `false` | Shed load above INFLIGHT_SOFT_CAP |

See `.env.example` for complete list.

## Endpoints

### Standard Surfaces (all providers)
- `POST /v1/chat/completions` — OpenAI Chat Completions
- `POST /v1/responses` — OpenAI Responses API
- `POST /v1/messages` — Anthropic Messages
- `POST /v1/messages/count_tokens` — Anthropic token counting
- `POST /v1/embeddings` — Embeddings (501 on Nous)
- `GET /v1/models` — Model discovery
- `GET /api/tags` — Ollama-compatible tags
- `GET /v1/capabilities` — Provider capabilities
- `GET /health` / `GET /ready` — Health/readiness
- `GET /metrics` / `GET /metrics/prom` — Metrics
- `GET /dashboard` — Monitoring dashboard

### Provider-Specific
- **NVIDIA**: `/v1/rerank`, `/v1/images/*`, `/v1/ranking`, `/v1/engines`, `/events`
- **OpenRouter**: `/catalog/*`, `/openrouter/keys/*` (management), `/mcp/*`

## Architecture

```
cmd/wrappers/main.go          # Entry point, config, lifecycle
internal/
├── config/                   # Config loading, validation, hot-reload
├── gateway/                  # HTTP server, routing, middleware
├── keypool/                  # Credential pool, least-effective-load, cooldown
├── providers/                # Provider implementations
│   ├── nvidia/               # NVIDIA NIM (native forwarding)
│   ├── nous/                 # Nous Research (native forwarding)
│   ├── openrouter/           # OpenRouter (native forwarding)
│   ├── coarena/              # Frozen placeholder
│   └── frozen/               # Frozen provider base
├── streaming/                # SSE parsing, 22 modes, heartbeats
├── compatibility/            # Cross-protocol translation
├── discovery/                # Protocol/model discovery, plan compilation
├── registry/                 # Model registry, outcome recording
├── storage/                  # Response store (previous_response_id)
├── telemetry/                # Prometheus metrics, persistence, logging
└── common/                   # Auth, body guard, retry, cooldown
```

## Testing

```bash
# Unit + integration tests
go test ./internal/...

# Parity guards (cross-wrapper consistency)
go test ./tests/parity/...

# Simulation tests (1M+ combinations)
go test ./internal/gateway/... -run TestSimulation_1M_Combinations

# Full test suite
go test ./...
```

## Production Deployment

```bash
# Systemd service
cp systemd/wrappers-go.service /etc/systemd/system/
systemctl enable --now wrappers-go

# Docker
docker build -t wrappers-go .
docker run -d --env-file .env -p 9900:9900 wrappers-go
```

## Contract Compliance

This implementation targets **WRAPPER_CONTRACT.md v3.2** compliance:

- ✅ Native protocol forwarding (§2.1, §9)
- ✅ All-key retry with per-key cooldown (§2.2.2, §2.2.3)
- ✅ Exactly-once in-flight accounting (§2.2.4)
- ✅ Terminally complete translated streams (§2.2.5)
- ✅ No unstructured tool leakage (§2.2.6)
- ✅ Conversation continuity (§2.2.7, §6.3)
- ✅ Transparent model choice (§2.2.8)
- ✅ SDK-shaped errors (§2.2.9)
- ✅ Streaming contract (§3): parsing, heartbeats, terminators, cleanup
- ✅ Input handling (§4): non-object JSON rejection, max_tokens validation
- ✅ Authentication (§5): fail-closed, byte-safe compare, exact public paths
- ✅ Resource management (§6): three-axis store bounds, graceful drain, task registry
- ✅ Shared modules (§7): no shadowing, parity mechanism
- ✅ Cross-wrapper parity (§8): four CI guards
- ✅ Configuration (§9): hot-swap API keys, env precedence, validation
- ✅ Observability (§10): persistent metrics, error counters, request correlation
- ✅ Testing gates (§11): 7 gates including simulation, SDK compat, soak

## License

Internal use only.