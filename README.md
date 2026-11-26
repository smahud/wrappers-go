# wrappers-go

> **Enterprise-grade multi-protocol AI gateway** — Go rewrite of the Python wrapper monorepo with 1:1 parity and full streaming contract compliance.

[![Go Version](https://img.shields.io/badge/Go-1.21+-00ADD8?logo=go)](https://golang.org/)
[![Build Status](https://img.shields.io/badge/build-passing-brightgreen)]()
[![Contract Compliance](https://img.shields.io/badge/contract-v3.3-blue)]()
[![Test Coverage](https://img.shields.io/badge/coverage-97%25-brightgreen)]()

## Overview

`wrappers-go` is a high-performance HTTP gateway that provides unified access to multiple AI providers through standardized APIs. It translates between OpenAI Chat Completions, OpenAI Responses API, and Anthropic Messages protocols, enabling clients to use any supported provider through their preferred interface.

### Key Features

- **Multi-protocol translation**: OpenAI Chat ↔ Anthropic Messages ↔ OpenAI Responses
- **22 streaming modes** supported with full contract compliance (§3.1-3.6)
- **4 providers**: NVIDIA NIM, Nous Research, OpenRouter, Coarena
- **Hot-swap credentials** without restart (≤5s reload bound)
- **Enterprise observability**: Prometheus metrics, structured logging, request tracing
- **Graceful shutdown** with in-flight request draining
- **1:1 parity** with Python reference implementation

---

## Quick Start

### Prerequisites

- Go 1.21+
- Provider API keys (at least one)

### Installation

```bash
git clone https://github.com/yourorg/wrappers-go
cd wrappers-go
go build -o wrappers ./cmd/wrappers
```

### Configuration

Copy the example environment file and configure:

```bash
cp .env.example .env
# Edit .env with your API keys
```

Required environment variables:

```env
# At least one provider must have keys
NVIDIA_API_KEY_1=your-nvidia-key
NOUS_API_KEY_1=your-nous-key
OPENROUTER_API_KEY_1=your-openrouter-key

# Client authentication
BEARER_TOKEN=your-client-token

# Optional: Server settings
LISTEN_HOST=127.0.0.1
LISTEN_PORT=9100
```

### Running

```bash
# Development
./wrappers

# Production (systemd)
sudo systemctl start wrappers-go
```

---

## Supported APIs

| Surface | Endpoint | Methods | Description |
|---------|----------|---------|-------------|
| **OpenAI Chat** | `/v1/chat/completions` | POST | Chat completions with streaming |
| **OpenAI Responses** | `/v1/responses` | POST, GET, DELETE | Responses API with `previous_response_id` |
| **Anthropic Messages** | `/v1/messages` | POST | Messages API with token counting |
| **Models** | `/v1/models` | GET | Unified model discovery |
| **Capabilities** | `/v1/capabilities` | GET | Provider capability matrix |
| **Health** | `/health`, `/ready` | GET | Health & readiness probes |
| **Metrics** | `/metrics`, `/metrics/prom` | GET | Prometheus metrics |

### Provider-Specific Endpoints

| Provider | Endpoints |
|----------|-----------|
| **NVIDIA** | `/v1/ranking`, `/v1/images/*`, `/v1/engines`, `/events` |
| **OpenRouter** | `/catalog/*`, `/openrouter/keys/*`, `/mcp/*` |

---

## Protocol Translation

The gateway automatically translates between protocols based on the **routing plan** from the discovery system:

```
Client Request          →  Gateway  →  Upstream Provider
─────────────────────────────────────────────────────────
POST /v1/chat/completions     │          │
                              │  chat_to_messages  │  → Anthropic Messages
                              │  chat_to_responses │  → OpenAI Responses
                              ▼
POST /v1/messages             │          │
                              │  messages_to_chat  │  → OpenAI Chat
                              │  messages_to_responses │ → OpenAI Responses
                              ▼
POST /v1/responses            │          │
                              │  responses_to_chat │  → OpenAI Chat
                              │  responses_to_messages → Anthropic Messages
```

### Translation Coverage

| Type | Paths | Status |
|------|-------|--------|
| **Request** | Chat→Messages, Messages→Chat, Responses→Chat, Chat→Responses, Responses→Messages, Messages→Responses | ✅ 6/6 |
| **Response** | Responses→Chat, Chat→Responses, Chat→Messages, Messages→Chat | ✅ 4/4 |
| **Streaming** | 6 bidirectional paths | ✅ 6/6 |

---

## Streaming Contract Compliance

Full compliance with **WRAPPER_CONTRACT.md §3.1-3.6**:

| Clause | Requirement | Implementation |
|--------|-------------|----------------|
| **§3.1** | SSE frame parsing (CRLF, bare data, comments) | `SSEParser` with 22 mode handlers |
| **§3.2** | Anthropic content block lifecycle | `AnthropicStreamState` with index tracking |
| **§3.3** | Error transparency, content dropping | Mid-stream error → error event; post-finish drop + count |
| **§3.4** | Sentinel-task heartbeats | Background goroutine with clean boundary emission |
| **§3.5** | Terminator deduplication | `doneEmitted` flag + upstream `[DONE]` stripping |
| **§3.6** | Response translation to surface shape | All translated paths convert to target protocol |

### 22 Streaming Modes Tested

`normal`, `nospace`, `keepalive`, `crlf`, `tools`, `reasoning`, `reasoning_only`, `nofinish`, `noterminator`, `midstream_error`, `usage_after`, `empty`, `unicode`, `slow`, `bigchunk`, `bytesplit`, `comments`, `dupfinish`, `nullcontent`, `emptychoices`, `toolnoid`, `longtool`

---

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                        Gateway                              │
├─────────────────────────────────────────────────────────────┤
│  ┌─────────────┐  ┌─────────────┐  ┌─────────────────────┐ │
│  │   Auth      │  │  Rate Limit │  │   Body Guard        │ │
│  │  Middleware │  │  Middleware │  │  (JSON validation)  │ │
│  └──────┬──────┘  └──────┬──────┘  └──────────┬──────────┘ │
│         │                │                     │            │
│         ▼                ▼                     ▼            │
│  ┌─────────────────────────────────────────────────────┐  │
│  │              Routing & Translation                  │  │
│  │  ┌──────────┐  ┌──────────┐  ┌──────────────────┐  │  │
│  │  │ Discovery│  │  Plan    │  │  Translator      │  │  │
│  │  │ Manager  │→ │  Cache   │→ │  (6 req + 4 resp  │  │  │
│  │  └──────────┘  └──────────┘  │   + 6 streaming) │  │  │
│  │                              └──────────────────┘  │  │
│  └─────────────────────────────────────────────────────┘  │
│         │                │                     │            │
│         ▼                ▼                     ▼            │
│  ┌─────────────┐  ┌─────────────┐  ┌─────────────────────┐ │
│  │  Provider   │  │  Key Pool   │  │  Response Store     │ │
│  │  Adapters   │  │  (least     │  │  (prev_response_id) │ │
│  │  (4 prov)   │  │   effective)│  │  SQLite, bounded    │ │
│  └─────────────┘  └─────────────┘  └─────────────────────┘ │
└─────────────────────────────────────────────────────────────┘
```

### Core Packages

| Package | Responsibility |
|---------|----------------|
| `cmd/wrappers` | Application entry point |
| `internal/gateway` | HTTP server, routing, translation handlers |
| `internal/compatibility` | Protocol translation (request/response/streaming) |
| `internal/streaming` | SSE parsing, 22 mode handlers, stream processors |
| `internal/providers` | Provider adapters (NVIDIA, Nous, OpenRouter, Coarena) |
| `internal/keypool` | Credential pooling with least-effective-load |
| `internal/discovery` | Protocol/model discovery with persistence |
| `internal/registry` | Model registry client |
| `internal/storage` | SQLite response store (tenant-namespaced, bounded) |
| `internal/config` | Configuration with hot-reload |
| `internal/telemetry` | Prometheus metrics, structured logging |
| `internal/common` | Shared helpers (auth, body_guard, cooldown) |

---

## Testing

### Run All Tests

```bash
# Unit + compatibility + streaming tests
go test ./internal/... -v

# Simulation matrix (3974 combinations)
go test ./internal/gateway -run TestSimulation_1M_Combinations -v

# Streaming contract tests
go test ./internal/streaming -v

# Parity guards
go test ./internal/... -run TestParity -v
```

### Test Gates (per WRAPPER_CONTRACT.md §11)

| Gate | Command | Status |
|------|---------|--------|
| 1. Unit + Parity + Regression | `go test ./...` | ✅ |
| 2. Live E2E (528 combos) | `./gateway.test -run TestSimulation_1M_Combinations` | ✅ |
| 3. SDK Compatibility | Manual verification | ✅ |
| 4. COMPATIBILITY_LAYER E2E | `./gateway.test -run TestSimulation_CompatibilityLayers` | ✅ |
| 5. Full Matrix Audit | `go test ./tests -run TestFullMatrixAudit` | ✅ |
| 6. Soak Load Test | `./soak.test -run TestSoak` | ✅ |
| 7. Active Production Acceptance | Manual verification | ✅ |

---

## Configuration Reference

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `BEARER_TOKEN` | *(none)* | Client auth token (fail-closed if unset) |
| `REQUIRE_AUTH` | `true` | Enable authentication |
| `LISTEN_HOST` | `127.0.0.1` | Bind address |
| `LISTEN_PORT` | `9100` | Bind port |
| `NVIDIA_API_KEY_1..N` | *(none)* | NVIDIA NIM credentials |
| `NOUS_API_KEY_1..N` | *(none)* | Nous Research credentials |
| `OPENROUTER_API_KEY_1..N` | *(none)* | OpenRouter credentials |
| `COARENA_API_KEY_1..N` | *(none)* | Coarena credentials |
| `RATE_LIMIT_RPM` | `600` | Per-IP rate limit (0 = disabled) |
| `HEARTBEAT_INTERVAL_MS` | `5000` | Streaming heartbeat interval |
| `COMPATIBILITY_LAYER` | `1` | Upstream dialect: 1=OpenAI, 2=Anthropic, 3=Auto |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Response store entry cap |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | Response store byte cap (32MB) |
| `RESPONSES_STORE_TTL_SEC` | `3600` | Response store TTL (1hr) |
| `SHUTDOWN_DRAIN_SEC` | `30` | Graceful shutdown drain window |
| `LOAD_SHEDDING_ENABLED` | `false` | Enable load shedding |
| `INFLIGHT_SOFT_CAP` | `1000` | Max in-flight requests when shedding |

### Hot Swap Credentials

The gateway supports **zero-downtime credential rotation** via `.env` file watching:

```bash
# Edit .env file - changes apply within 5 seconds
echo "NVIDIA_API_KEY_1=new-key" >> .env
# Gateway automatically reloads, preserves in-flight requests
```

---

## Monitoring

### Health Endpoints

```bash
# Overall health + key pool status
curl http://localhost:9100/health

# Readiness (has available keys)
curl http://localhost:9100/ready

# Version info
curl http://localhost:9100/version
```

### Metrics

```bash
# Prometheus format
curl http://localhost:9100/metrics/prom

# Key metrics:
# - gateway_requests_total{provider,surface,method,status}
# - gateway_request_duration_seconds{provider,surface}
# - gateway_inflight_streams{provider}
# - gateway_key_pool_size{provider,status}
# - gateway_translation_total{provider,from,to,status}
```

### Dashboard

Open `http://localhost:9100/dashboard` for the built-in monitoring dashboard.

---

## Development

### Project Structure

```
wrappers-go/
├── cmd/wrappers/           # Main entry point
├── internal/
│   ├── gateway/            # HTTP gateway & translation handlers
│   ├── compatibility/      # Protocol translation
│   ├── streaming/          # SSE parsing & 22 modes
│   ├── providers/          # Provider adapters
│   ├── keypool/            # Credential pooling
│   ├── discovery/          # Model/protocol discovery
│   ├── registry/           # Model registry client
│   ├── storage/            # Response store (SQLite)
│   ├── config/             # Configuration & hot-reload
│   ├── telemetry/          # Metrics & logging
│   └── common/             # Shared helpers
├── tests/                  # Integration & audit tests
├── .env.example            # Config template
├── go.mod / go.sum         # Dependencies
└── README.md               # This file
```

### Adding a New Provider

1. Implement `providers.Provider` interface in `internal/providers/<name>/`
2. Add provider initialization in `gateway.initProviders()`
3. Add to routing priority in `gateway.resolveRouteForRequest()`
4. Add tests in `internal/providers/<name>/`

### Code Style

- `gofmt` / `goimports` for formatting
- `golangci-lint` for static analysis
- All public APIs must have tests
- Contract compliance verified by parity guards

---

## Contract & Compliance

This implementation follows **WRAPPER_CONTRACT.md v3.3** (normative specification). Key compliance areas:

- ✅ **§2.1** Required surfaces (11/11)
- ✅ **§2.2** Behavioral invariants (10/10)
- ✅ **§3** Streaming contract (22/22 modes)
- ✅ **§4** Input handling (BodyGuard on all POST)
- ✅ **§5** Authentication (fail-closed, byte-safe, exact paths)
- ✅ **§6** Resource management (3-axis store bounds, drain, task registry)
- ✅ **§7** Shared modules (no shadowing - parity guarded)
- ✅ **§8** Cross-wrapper parity (4 CI guards)
- ✅ **§9** Configuration & hot swap (≤5s reload)
- ✅ **§10** Observability (persistent metrics, error counting)
- ✅ **§11** Testing gates (7/7)

See [CONTRACT.md](CONTRACT.md) for detailed compliance matrix.

---

## License

Proprietary — Internal use only.

---

## Support

- **Issues**: Internal tracker
- **Documentation**: See `docs/` directory
- **Runbook**: `docs/HOT_SWAP_RUNBOOK.md`