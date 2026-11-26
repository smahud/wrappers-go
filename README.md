# wrappers-go

> **Enterprise-grade multi-provider LLM gateway** — Unified API for NVIDIA, Nous, OpenRouter, and more with protocol translation, credential pooling, and hot configuration reload.

## Overview

wrappers-go is a production-ready HTTP gateway that provides a unified OpenAI-compatible API surface over multiple LLM providers. It handles protocol translation (Chat Completions ↔ Responses ↔ Messages), credential pooling with least-effective-load selection, streaming with full contract compliance, and zero-downtime configuration reloads.

### Key Features

| Feature | Description |
|---------|-------------|
| **Multi-Provider** | NVIDIA, Nous, OpenRouter, Blackbox, Opencode (extensible) |
| **Protocol Translation** | Chat ↔ Responses ↔ Messages bidirectional |
| **Credential Pooling** | Least-effective-load + round-robin, per-key RPM/cooldown |
| **Streaming Contract** | 22 streaming modes, heartbeat, backpressure, terminal completion |
| **Hot Reload** | fsnotify + watchdog polling, ≤5s bound, state-preserving |
| **Observability** | Prometheus metrics, structured logging, request tracing |
| **Response Store** | SQLite-backed `previous_response_id` with TTL/bounds |

---

## Quick Start

### Prerequisites
- Go 1.23+
- SQLite3 (CGO enabled)

### Configuration

Create `.env` file:
```bash
# Required
BEARER_TOKEN=your-secure-token
NVIDIA_API_KEY_1=nvapi-xxx
NOUS_API_KEY_1=nous-xxx
OPENROUTER_API_KEY_1=sk-or-xxx

# Optional: Provider enablement
NVIDIA_ENABLED=true
NOUS_ENABLED=true
OPENROUTER_ENABLED=true

# Optional: Tuning
INFLIGHT_SOFT_CAP=1000
LOAD_SHEDDING_ENABLED=false
RATE_LIMIT_RPM=600
```

### Run
```bash
go build -o wrappers-go ./cmd/wrappers
./wrappers-go
```

Server starts at `http://127.0.0.1:9900`

### Health Check
```bash
curl http://127.0.0.1:9900/health
curl http://127.0.0.1:9900/ready
```

---

## API Surfaces

| Surface | Endpoint | Protocol |
|---------|----------|----------|
| Chat Completions | `POST /v1/chat/completions` | OpenAI |
| Responses API | `POST /v1/responses` | OpenAI Responses |
| Messages | `POST /v1/messages` | Anthropic |
| Token Counting | `POST /v1/messages/count_tokens` | Anthropic |
| Embeddings | `POST /v1/embeddings` | OpenAI |
| Models | `GET /v1/models` | OpenAI |
| Capabilities | `GET /v1/capabilities` | Custom |

---

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                      HTTP Gateway                            │
│  ┌──────────┐  ┌──────────┐  ┌──────────┐  ┌──────────┐    │
│  │  Auth    │  │Rate Limit│  │Body Guard│  │ Routing  │    │
│  └──────────┘  └──────────┘  └──────────┘  └──────────┘    │
└─────────────────────────────────────────────────────────────┘
                              │
        ┌─────────────────────┼─────────────────────┐
        ▼                     ▼                     ▼
┌───────────────┐    ┌───────────────┐    ┌───────────────┐
│  NVIDIA       │    │   Nous        │    │  OpenRouter   │
│  Provider     │    │  Provider     │    │  Provider     │
└───────┬───────┘    └───────┬───────┘    └───────┬───────┘
        │                    │                    │
        ▼                    ▼                    ▼
┌─────────────────────────────────────────────────────────────┐
│                    Credential Pool (per provider)            │
│  Least-Effective-Load + RR  │  Per-Key RPM  │  Cooldown     │
└─────────────────────────────────────────────────────────────┘
                              │
        ┌─────────────────────┼─────────────────────┐
        ▼                     ▼                     ▼
┌───────────────┐    ┌───────────────┐    ┌───────────────┐
│  Discovery    │    │  Plan Cache   │    │ Response Store│
│  Manager      │    │  (Route Plans)│    │  (SQLite)     │
└───────────────┘    └───────────────┘    └───────────────┘
```

---

## Configuration Reference

### Global Settings

| Env Var | Default | Description |
|---------|---------|-------------|
| `HOST` | `127.0.0.1` | Bind address |
| `PORT` | `9900` | Bind port |
| `BEARER_TOKEN` | *required* | API bearer token |
| `ADMIN_TOKEN` | - | Admin API token |
| `DATA_DIR` | `./data` | SQLite/db directory |
| `LOG_LEVEL` | `INFO` | Log level |
| `REQUIRE_AUTH` | `true` | Enforce authentication |
| `DISABLE_AUTH` | `false` | Disable auth (testing) |
| `RATE_LIMIT_RPM` | `600` | Per-IP rate limit |
| `MAX_REQUEST_BYTES` | `10485760` | Max request body (10MB) |

### Provider Settings (per provider: NVIDIA, NOUS, OPENROUTER)

| Env Var | Default | Description |
|---------|---------|-------------|
| `{PREFIX}_ENABLED` | `false` | Enable provider |
| `{PREFIX}_BASE_URL` | - | Custom base URL |
| `{PREFIX}_API_KEY` | - | First API key |
| `{PREFIX}_API_KEY_N` | - | Additional keys (1-20) |
| `{PREFIX}_SOFT_LIMIT_RPM` | `30` | Soft RPM limit per key |
| `{PREFIX}_HARD_LIMIT_RPM` | `40/60` | Hard RPM limit per key |
| `{PREFIX}_KEY_COOLDOWN_MAX_SEC` | `300` | Max cooldown duration |

### New in v2 (WRAPPER_CONTRACT.md §9.2, §9.3)

| Env Var | Default | Description |
|---------|---------|-------------|
| `LOAD_SHEDDING_ENABLED` | `false` | Enable in-flight load shedding |
| `INFLIGHT_SOFT_CAP` | `1000` | Soft cap for in-flight requests |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Response store entry limit |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | Response store byte limit (32MB) |
| `RESPONSES_STORE_TTL_SEC` | `3600` | Response TTL (1 hour) |
| `METRICS_PERSIST_SEC` | `60` | Metrics persistence interval |
| `COMPATIBILITY_LAYER` | `1` | 1=OpenAI, 2=Anthropic, 3=Auto |
| `COMPATIBILITY_PROBE_TTL_SEC` | `300` | Probe cache TTL |

---

## Development

### Run Tests
```bash
# All tests
GOCACHE=.go-cache GOMODCACHE=.go-mod-cache go test -mod=mod ./...

# Specific packages
go test -mod=mod ./internal/keypool/...
go test -mod=mod ./internal/gateway -run TestSimulation_StreamingModes_All22

# Short mode (skip integration)
go test -mod=mod -short ./...
```

### Simulation Testing
```bash
# Run full streaming contract simulation (44 combinations)
go test -mod=mod ./internal/gateway -run TestSimulation_StreamingModes_All22 -v
```

### Hot Reload Testing
```bash
# Modify .env file - changes apply within 5 seconds
echo "NVIDIA_ENABLED=false" >> .env
# Watch logs for "Configuration reload completed"
```

---

## Project Structure

```
wrappers-go/
├── cmd/
│   ├── wrappers/          # Main gateway entry point
│   └── model-registry/    # Model registry CLI
├── internal/
│   ├── common/            # Shared: auth, body_guard, cooldown, retry
│   ├── compatibility/     # Protocol translation layer
│   ├── config/            # Configuration + hot reload
│   ├── discovery/         # Protocol/model discovery + persistence
│   ├── gateway/           # HTTP handlers, routing, translation
│   ├── keypool/           # Credential pooling + selection
│   ├── providers/         # Provider implementations
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   ├── frozen/        # Blackbox, Opencode
│   │   └── interface.go   # Provider interface
│   ├── registry/          # Model registry
│   ├── storage/           # Response store (SQLite)
│   ├── streaming/         # SSE parsing + contract compliance
│   └── telemetry/         # Prometheus metrics + logging
├── tests/                 # Acceptance + soak tests
└── AUDIT_REPORT.md        # Production readiness audit
```

---

## Contract Compliance

This implementation follows **WRAPPER_CONTRACT.md** with 240 verification checks across 11 sections:

| Section | Checks | Status |
|---------|--------|--------|
| §1 Structure | 10 | ✅ |
| §2.1 Surfaces | 20 | ✅ |
| §2.2 Invariants | 20 | ⚠️ 3.5 |
| §3 Streaming | 44 | ❌ 90.91% |
| §4 Input | 10 | ✅ |
| §6 Resources | 20 | ✅ |
| §7 Shared | 10 | ✅ |
| §8 Parity | 10 | ✅ |
| §9 Config | 20 | ⚠️ 9.8-9.10 |
| §10 Observability | 20 | ✅ |
| §11 Test Gates | 10 | ❌ Gate 2,5 |

See `AUDIT_REPORT.md` for detailed gap analysis.

---

## Deployment

### Systemd (Production)
```ini
# /etc/systemd/system/wrappers-go.service
[Unit]
Description=wrappers-go LLM Gateway
After=network.target

[Service]
Type=simple
User=wrappers
WorkingDirectory=/opt/wrappers-go
EnvironmentFile=/opt/wrappers-go/.env
ExecStart=/opt/wrappers-go/wrappers-go
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

### Docker
```dockerfile
FROM golang:1.23-alpine AS builder
WORKDIR /app
COPY . .
RUN CGO_ENABLED=1 go build -o wrappers-go ./cmd/wrappers

FROM alpine:3.20
RUN apk add --no-cache sqlite-libs
COPY --from=builder /app/wrappers-go /usr/local/bin/
COPY --from=builder /app/.env /app/.env
WORKDIR /app
EXPOSE 9900
CMD ["wrappers-go"]
```

---

## Monitoring

### Prometheus Metrics
```
GET /metrics/prom
```

Key metrics:
- `gateway_requests_total` - Request counter by provider/surface/status
- `gateway_request_duration_seconds` - Latency histogram
- `gateway_inflight_streams` - Active streaming requests
- `gateway_key_pool_size` - Keys by provider/status
- `gateway_model_outcomes_total` - Per-credential outcomes

### Health Endpoints
```
GET /health    # Detailed provider/key status
GET /ready     # Readiness (has available keys)
GET /version   # Build info
```

---

## Contributing

1. Run full test suite: `go test -mod=mod ./...`
2. Ensure simulation pass rate ≥ 98%
3. Follow `CONTRACT.md` for patch/fix procedures
4. Update `AUDIT_REPORT.md` for significant changes

---

## License

MIT License - See LICENSE file for details.
