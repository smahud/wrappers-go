# wrappers-go

> **Enterprise-grade multi-provider LLM gateway** — OpenAI, Anthropic, NVIDIA, Nous, OpenRouter, Coarena, and more through a unified API.

[![Go Version](https://img.shields.io/badge/Go-1.21+-blue.svg)](https://golang.org)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Build Status](https://img.shields.io/badge/build-passing-brightgreen.svg)]()

---

## Overview

`wrappers-go` is a production-ready HTTP gateway that provides a unified OpenAI-compatible API surface for multiple LLM providers. It handles:

- **Multi-provider routing** — NVIDIA, Nous, OpenRouter, Coarena, Blackbox, OpenCode
- **Protocol translation** — Chat Completions ↔ Responses ↔ Messages (Anthropic)
- **Streaming support** — 22 SSE streaming modes with contract compliance
- **Key management** — Per-provider key pools with RPM limits, cooldowns, load shedding
- **Protocol discovery** — Automatic capability detection with evidence persistence
- **Response store** — `previous_response_id` support for OpenAI Responses API
- **Hot config reload** — Zero-downtime `.env` reload with ≤5s bound
- **Graceful shutdown** — In-flight request draining with `SHUTDOWN_DRAIN_SEC`
- **Enterprise observability** — Prometheus metrics, structured logging, health endpoints

---

## Quick Start

```bash
# Clone and configure
git clone https://github.com/yourorg/wrappers-go
cd wrappers-go
cp .env.example .env
# Edit .env with your API keys

# Build and run
go build -o wrappers ./cmd/wrappers
./wrappers
```

Server starts on `http://127.0.0.1:9900` by default.

---

## Configuration

All configuration via environment variables (`.env` file or OS environment):

| Variable | Default | Description |
|----------|---------|-------------|
| `HOST` | `127.0.0.1` | Bind address |
| `PORT` | `9900` | Bind port |
| `BEARER_TOKEN` | *required* | Gateway auth token |
| `ADMIN_TOKEN` | — | Admin API token |
| `SHUTDOWN_DRAIN_SEC` | `30` | Graceful drain timeout |
| `REQUEST_TIMEOUT_SEC` | `600` | Upstream request timeout |
| `DATA_DIR` | `./data` | Persistence directory |
| `LOG_LEVEL` | `INFO` | `DEBUG`, `INFO`, `WARN`, `ERROR` |
| `METRICS_ENABLED` | `true` | Prometheus metrics |
| `REQUIRE_AUTH` | `true` | Require auth on protected endpoints |

### Provider Configuration (per provider)

| Variable | Example (NVIDIA) |
|----------|------------------|
| `NVIDIA_ENABLED` | `true` |
| `NVIDIA_BASE_URL` | `https://integrate.api.nvidia.com/v1` |
| `NVIDIA_API_KEY_1` | `nvapi-xxx` |
| `NVIDIA_API_KEY_2` | `nvapi-yyy` |
| `NVIDIA_HARD_LIMIT_RPM` | `60` |
| `NVIDIA_SOFT_LIMIT_RPM` | `30` |
| `NVIDIA_KEY_COOLDOWN_MAX_SEC` | `300` |

Repeat for `NOUS_*`, `OPENROUTER_*`, `COARENA_*`, `BLACKBOX_*`, `OPENCODE_*`.

### Advanced Features

| Variable | Default | Description |
|----------|---------|-------------|
| `LOAD_SHEDDING_ENABLED` | `false` | Reject when in-flight > soft cap |
| `INFLIGHT_SOFT_CAP` | `1000` | Max concurrent requests per key |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Response store entry limit |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | Response store byte limit (32MB) |
| `RESPONSES_STORE_TTL_SEC` | `3600` | Response TTL (1 hour) |
| `COMPATIBILITY_LAYER` | `1` | `1`=OpenAI, `2`=Anthropic, `3`=Auto |
| `METRICS_PERSIST_SEC` | `60` | Metrics snapshot interval |

---

## API Endpoints

### Public (no auth)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/health` | Health check with provider status |
| `GET` | `/ready` | Readiness check (keys available) |
| `GET` | `/version` | Version info |
| `GET` | `/v1/models` | List all models |
| `GET` | `/v1/models/:model` | Get model details |
| `GET` | `/api/tags` | Ollama-compatible tags |
| `GET` | `/v1/capabilities` | Provider capabilities |
| `GET` | `/metrics` | Prometheus metrics |
| `GET` | `/metrics/prom` | Prometheus metrics (alt) |

### Authenticated (Bearer token)

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/v1/chat/completions` | OpenAI Chat Completions |
| `POST` | `/v1/responses` | OpenAI Responses |
| `GET` | `/v1/responses/:id` | Get response |
| `DELETE` | `/v1/responses/:id` | Delete response |
| `POST` | `/v1/responses/:id/cancel` | Cancel response |
| `POST` | `/v1/messages` | Anthropic Messages |
| `POST` | `/v1/messages/count_tokens` | Count tokens |
| `POST` | `/v1/embeddings` | Embeddings |
| `POST` | `/v1/rerank` | NVIDIA Rerank |
| `POST` | `/v1/images/generations` | Image generation |
| `POST` | `/v1/images/edits` | Image edit |
| `POST` | `/v1/images/variations` | Image variation |
| `POST` | `/v1/ranking` | NVIDIA Ranking |
| `GET` | `/v1/engines` | NVIDIA Engines |
| `GET` | `/events` | NVIDIA Events (SSE) |

### OpenRouter Key Management (Management Token)

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/openrouter/keys` | Create key |
| `GET` | `/openrouter/keys` | List keys |
| `GET` | `/openrouter/keys/:id` | Get key |
| `PATCH` | `/openrouter/keys/:id` | Update key |
| `DELETE` | `/openrouter/keys/:id` | Delete key |
| `POST` | `/openrouter/keys/rotate` | Rotate key |
| `GET` | `/openrouter/keys/usage` | Key usage |

### Admin (Admin Token)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/admin/config` | View config |
| `POST` | `/admin/config/reload` | Trigger reload |
| `GET` | `/admin/providers` | Provider status |
| `POST` | `/admin/providers/:name/keys` | Add key |
| `DELETE` | `/admin/providers/:name/keys` | Remove key |
| `GET` | `/admin/discovery` | Discovery status |
| `POST` | `/admin/discovery/refresh` | Refresh discovery |

---

## Key Features

### Protocol Translation

Automatic translation between OpenAI, Anthropic, and Responses surfaces:

```
Client: POST /v1/messages (Anthropic)
  → Gateway detects provider supports only Chat
  → Translates Messages → Chat Completions
  → Upstream: POST /v1/chat/completions
  → Translates response → Anthropic Messages format
```

### Streaming Contract (22 Modes)

All streaming handlers comply with the [SSE Streaming Contract](CONTRACT.md#streaming-contract):

- `normal`, `nospace`, `keepalive`, `crlf`
- `tools`, `reasoning`, `reasoning_only`
- `nofinish`, `noterminator`, `midstream_error`
- `usage_after`, `empty`, `unicode`, `slow`
- `bigchunk`, `bytesplit`, `comments`, `dupfinish`
- `nullcontent`, `emptychoices`, `toolnoid`, `longtool`

### Key Pool Management

- **Least-effective-load** selection with round-robin tie-break
- **RPM sliding window** per key (hard/soft limits)
- **Cooldown policy** — only retriable errors (401,402,403,408,409,429,5xx)
- **Model capacity errors never cool credentials**
- **Load shedding** — reject at soft cap when enabled

### Protocol Discovery

- Catalog fetch (provider model lists)
- Active probing (chat, responses, messages endpoints)
- Evidence persistence (SQLite, survives restarts)
- Route plan compilation with fallback logic
- Hot reload invalidation on config change

### Response Store

- SQLite-backed `previous_response_id` support
- Bounded by entries (200), bytes (32MB), TTL (1hr)
- Per-tenant isolation
- Async cleanup of expired entries

---

## Graceful Shutdown

```
SIGTERM/SIGINT received
    ↓
Stop accepting new connections (server.Shutdown)
    ↓
Wait for in-flight requests (WaitForDrain)
    ↓
Timeout: SHUTDOWN_DRAIN_SEC (default 30s)
    ↓
Force close remaining
    ↓
Flush metrics, close stores, exit
```

Configure via `SHUTDOWN_DRAIN_SEC` (seconds).

---

## Hot Config Reload

```
.env file modified
    ↓
fsnotify event (or 5s polling fallback)
    ↓
2s debounce
    ↓
Signal service loop via channel
    ↓
Load, validate, apply new config (≤5s bound)
    ↓
Corrupt file → restore last known good
    ↓
Swap atomically
```

Trigger manually: `POST /admin/config/reload` (admin token required).

---

## Monitoring

### Prometheus Metrics

| Metric | Type | Labels |
|--------|------|--------|
| `gateway_requests_total` | Counter | provider, surface, method, status |
| `gateway_request_duration_seconds` | Histogram | provider, surface |
| `gateway_inflight_streams` | Gauge | provider |
| `gateway_key_pool_size` | Gauge | provider, status |
| `gateway_model_outcomes_total` | Counter | provider, model, credential_hash, outcome |
| `gateway_streaming_bytes_total` | Counter | provider, path |
| `gateway_streaming_duration_seconds` | Histogram | provider, path |

### Health Endpoints

```bash
# Liveness
curl http://localhost:9900/health

# Readiness (checks key availability)
curl http://localhost:9900/ready
```

---

## Development

### Run Tests

```bash
# Core simulation tests (50k combinations)
go test -v -run TestSimulation_CoreCombinations ./internal/gateway/

# All streaming modes (22)
go test -v -run TestSimulation_StreamingModes_All22 ./internal/gateway/

# Auth states
go test -v -run TestSimulation_AuthStates ./internal/gateway/

# Error types
go test -v -run TestSimulation_ErrorTypes ./internal/gateway/

# Full matrix (100k combinations)
go test -v -run TestSimulation_1M_Combinations ./internal/gateway/
```

### Benchmark

```bash
go test -bench=BenchmarkSimulation_SingleRequest ./internal/gateway/
go test -bench=BenchmarkSimulation_StreamingRequest ./internal/gateway/
```

### Project Structure

```
wrappers-go/
├── cmd/wrappers/           # Main entry point
├── internal/
│   ├── config/             # Configuration (hot reload, validation)
│   ├── gateway/            # HTTP gateway, handlers, middleware
│   ├── keypool/            # Key pool management
│   ├── providers/          # Provider implementations
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   ├── coarena/
│   │   └── frozen/         # Blackbox, OpenCode (placeholder)
│   ├── discovery/          # Protocol discovery & routing
│   ├── storage/            # Response store (SQLite)
│   ├── telemetry/          # Prometheus metrics, logging
│   ├── compatibility/      # Protocol translation
│   ├── streaming/          # SSE streaming helpers
│   ├── registry/           # Model registry
│   └── common/             # Auth, retry, cooldown, body guard
├── tests/                  # Acceptance, parity, soak tests
└── simulation_main.go      # Simulation test runner
```

---

## Production Checklist

- [ ] Set `BEARER_TOKEN` and `ADMIN_TOKEN`
- [ ] Configure provider API keys (`*_API_KEY_1`, `*_API_KEY_2`, ...)
- [ ] Set `DATA_DIR` to persistent volume
- [ ] Configure `SHUTDOWN_DRAIN_SEC` for your workload (30-120s)
- [ ] Enable `METRICS_ENABLED=true` and scrape `/metrics/prom`
- [ ] Set up log aggregation (JSON output via zap)
- [ ] Configure reverse proxy (nginx, Traefik) with TLS
- [ ] Set resource limits (CPU, memory) in container orchestration
- [ ] Run soak tests: `go test -v ./tests/soak/...`

---

## License

MIT License — see [LICENSE](LICENSE) for details.

---

## References

- [CONTRACT.md](CONTRACT.md) — API contracts, streaming spec, error codes
- [AUDIT_GRACEFUL_SHUTDOWN_REPORT.md](AUDIT_GRACEFUL_SHUTDOWN_REPORT.md) — Shutdown compliance audit
- [WRAPPER_CONTRACT.md](WRAPPER_CONTRACT.md) — Full specification