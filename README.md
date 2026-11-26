# wrappers-go

> Enterprise-grade multi-provider LLM gateway with native protocol forwarding, intelligent routing, and comprehensive observability.

## Overview

wrappers-go is a high-performance HTTP gateway that provides unified access to multiple LLM providers (NVIDIA, OpenRouter, Nous, Coarena) through standard API surfaces (OpenAI Chat Completions, OpenAI Responses, Anthropic Messages, Embeddings, Images, Rerank/Ranking).

## Features

- **6 Standard API Surfaces**: Chat Completions, Responses, Messages, Embeddings, Images, Rerank/Ranking/Engines/Events
- **Native Protocol Forwarding**: Zero-translation passthrough for maximum fidelity
- **Intelligent Routing**: Protocol discovery → native → special fallback → translation
- **All-Key Retry**: Automatic failover across all configured API keys
- **Per-Key Cooldown**: Shared policy excludes model capacity errors
- **Hot Reload**: Config changes applied within 5s without restart
- **Comprehensive Observability**: Prometheus metrics with persistence, structured logging
- **Graceful Shutdown**: In-flight request drain with configurable timeout
- **Enterprise Security**: Fail-closed auth, constant-time comparison, tenant isolation

## Quick Start

### Prerequisites
- Go 1.21+
- API keys for one or more providers

### Configuration

Create a `.env` file:

```bash
# Server
HOST=127.0.0.1
PORT=9900
BEARER_TOKEN=your-secure-token
ADMIN_TOKEN=your-admin-token

# Data & Metrics
DATA_DIR=./data
METRICS_ENABLED=true
LOG_LEVEL=INFO

# Provider: NVIDIA
NVIDIA_ENABLED=true
NVIDIA_API_KEY_1=nvapi-xxx
NVIDIA_API_KEY_2=nvapi-yyy
NVIDIA_BASE_URL=https://integrate.api.nvidia.com/v1

# Provider: OpenRouter
OPENROUTER_ENABLED=true
OPENROUTER_API_KEY_1=sk-or-xxx
OPENROUTER_BASE_URL=https://openrouter.ai/api/v1

# Provider: Nous
NOUS_ENABLED=true
NOUS_API_KEY_1=nous-xxx
NOUS_BASE_URL=https://inference.nousresearch.com/v1

# Optional: Hot reload tuning
PROTOCOL_DISCOVERY_INTERVAL_SEC=3600
MODEL_DISCOVERY_INTERVAL_SEC=3600
```

### Run

```bash
# Validate config
go run ./cmd/wrappers -config .env -dry-run

# Start server
go run ./cmd/wrappers -config .env
```

### Health Checks

```bash
# Liveness
curl http://localhost:9900/health

# Readiness (has available keys)
curl http://localhost:9900/ready

# Prometheus metrics
curl http://localhost:9900/metrics/prom
```

## API Surfaces

| Surface | Endpoint | Description |
|---------|----------|-------------|
| **Chat Completions** | `POST /v1/chat/completions` | OpenAI-compatible chat |
| **Responses** | `POST /v1/responses` | OpenAI Responses API |
| **Messages** | `POST /v1/messages` | Anthropic Messages API |
| **Embeddings** | `POST /v1/embeddings` | OpenAI-compatible embeddings |
| **Images** | `POST /v1/images/generations` | Image generation |
| **Rerank/Ranking** | `POST /v1/rerank` / `POST /v1/ranking` | NVIDIA NeMo Retriever |
| **Engines** | `GET /v1/engines` | NVIDIA engine list |
| **Events** | `GET /events` | NVIDIA SSE events |

## Request Examples

### Chat Completions (OpenAI)
```bash
curl -X POST http://localhost:9900/v1/chat/completions \
  -H "Authorization: Bearer your-token" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "nvidia/llama-3.1-nemotron-70b-instruct",
    "messages": [{"role": "user", "content": "Hello!"}],
    "stream": true
  }'
```

### Responses (OpenAI)
```bash
curl -X POST http://localhost:9900/v1/responses \
  -H "Authorization: Bearer your-token" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "nvidia/llama-3.1-nemotron-70b-instruct",
    "input": "Hello!",
    "stream": true
  }'
```

### Messages (Anthropic)
```bash
curl -X POST http://localhost:9900/v1/messages \
  -H "Authorization: Bearer your-token" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "nvidia/llama-3.1-nemotron-70b-instruct",
    "messages": [{"role": "user", "content": "Hello!"}],
    "max_tokens": 100,
    "stream": true
  }'
```

### Canonical Model IDs
Use `wrapper-<provider>/<model>` for explicit routing:
- `wrapper-nvidia/nvidia/llama-3.1-nemotron-70b-instruct`
- `wrapper-openrouter/anthropic/claude-3.5-sonnet`
- `wrapper-nous/hermes-3-llama-3.1-70b`

## Architecture

```
┌─────────────┐     ┌──────────────┐     ┌─────────────────┐
│   Client    │────▶│  Gateway     │────▶│  Key Pool       │
│  (Any SDK)  │     │  (Router)    │     │  (Least Load)   │
└─────────────┘     └──────┬───────┘     └────────┬────────┘
                           │                      │
                    ┌──────▼──────┐     ┌─────────▼────────┐
                    │ Discovery   │     │  Provider      │
                    │ (Protocol   │     │  (Native       │
                    │  + Model)   │     │   Forwarding)  │
                    └─────────────┘     └────────────────┘
                           │
                    ┌──────▼──────┐
                    │ Translation │
                    │ (6 converters)│
                    └─────────────┘
```

### Core Components

| Component | Responsibility |
|-----------|----------------|
| `internal/config` | Config loading, validation, hot reload (≤5s) |
| `internal/gateway` | HTTP routing, translation, streaming |
| `internal/keypool` | Key lifecycle, RPM, cooldown, selection |
| `internal/storage` | Response store (previous_response_id) |
| `internal/telemetry` | Prometheus metrics + persistence |
| `internal/discovery` | Protocol/model discovery + plan cache |
| `internal/compatibility` | Protocol translation (6 converters) |
| `internal/streaming` | SSE parsing, native stream processing |
| `internal/providers/*` | Provider implementations |

## Configuration Reference

### Global Settings
| Variable | Default | Description |
|----------|---------|-------------|
| `HOST` | `127.0.0.1` | Bind address |
| `PORT` | `9900` | Listen port |
| `BEARER_TOKEN` | required* | Client auth token |
| `ADMIN_TOKEN` | optional | Admin API token |
| `LOG_LEVEL` | `INFO` | Log level |
| `DATA_DIR` | `./data` | Data directory |
| `METRICS_ENABLED` | `true` | Enable Prometheus |
| `METRICS_PERSIST_SEC` | `60` | Snapshot interval |
| `REQUIRE_AUTH` | `true` | Require authentication |
| `DISABLE_AUTH` | `false` | Disable auth (testing) |
| `RATE_LIMIT_RPM` | `600` | Global rate limit |
| `MAX_REQUEST_BYTES` | `10485760` | 10MB body limit |

### Provider Settings (per provider: NVIDIA, NOUS, OPENROUTER, COARENA)
| Variable | Default | Description |
|----------|---------|-------------|
| `<PROVIDER>_ENABLED` | `false` | Enable provider |
| `<PROVIDER>_BASE_URL` | provider default | API base URL |
| `<PROVIDER>_API_KEY_N` | required | API keys (1-20) |
| `<PROVIDER>_SOFT_LIMIT_RPM` | `30` | Soft RPM limit |
| `<PROVIDER>_HARD_LIMIT_RPM` | `40` | Hard RPM limit |
| `<PROVIDER>_KEY_COOLDOWN_MAX_SEC` | `300` | Max cooldown |
| `<PROVIDER>_LOAD_SHEDDING_ENABLED` | `false` | Enable load shedding |

### New Features (v1.0+)
| Variable | Default | Description |
|----------|---------|-------------|
| `LOAD_SHEDDING_ENABLED` | `false` | Global load shedding |
| `INFLIGHT_SOFT_CAP` | `1000` | Max in-flight requests |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | Response store capacity |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | 32MB response store |
| `RESPONSES_STORE_TTL_SEC` | `3600` | Response TTL |
| `COMPATIBILITY_LAYER` | `1` | 1=OpenAI, 2=Anthropic, 3=Auto |
| `COMPATIBILITY_PROBE_TTL_SEC` | `300` | Probe cache TTL |

## Observability

### Metrics (Prometheus)

Key metrics exposed at `/metrics/prom`:

```prometheus
# Request counters (persisted)
gateway_requests_total{provider="nvidia",surface="chat",method="POST",status="200"}

# Error counters (persisted) - CRITICAL: increments for ALL error paths
gateway_errors_total{provider="nvidia",surface="chat",type="upstream_error"}

# Model outcomes per credential (persisted)
gateway_model_outcomes_total{provider="nvidia",model="llama-3.1",credential_hash="abc...",outcome="success"}

# Streaming metrics
gateway_streaming_bytes_total{provider="nvidia",path="/chat/completions"}
gateway_streaming_duration_seconds{provider="nvidia",path="/chat/completions"}

# Key pool
gateway_key_pool_size{provider="nvidia",status="available"}
gateway_inflight_streams{provider="nvidia"}
```

### Structured Logging
- JSON format via Zap
- Trace IDs: `X-Request-ID` header propagated
- No secrets: Keys hashed via HMAC-SHA256

## Development

### Run Tests
```bash
# Unit tests
go test ./internal/...

# Full matrix audit (240 checks)
go test -run TestFullMatrixAudit ./tests/

# Simulation test (3974 combinations)
go test -run TestSimulation ./internal/gateway/
```

### Build
```bash
go build -o wrappers-go ./cmd/wrappers
```

### Hot Reload Testing
```bash
# Terminal 1: Start server
go run ./cmd/wrappers

# Terminal 2: Modify .env
echo "NVIDIA_API_KEY_1=new-key" >> .env

# Terminal 3: Watch logs for reload (≤5s)
```

## Deployment

### Systemd Service
```ini
# /etc/systemd/system/wrappers-go.service
[Unit]
Description=wrappers-go LLM Gateway
After=network.target

[Service]
Type=simple
User=wrappers
WorkingDirectory=/opt/wrappers-go
ExecStart=/opt/wrappers-go/wrappers-go -config /opt/wrappers-go/.env
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

### Docker
```dockerfile
FROM golang:1.21-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o wrappers-go ./cmd/wrappers

FROM alpine:3.18
RUN apk add --no-cache ca-certificates sqlite-libs
COPY --from=builder /app/wrappers-go /usr/local/bin/
COPY --from=builder /app/.env /etc/wrappers-go/.env
EXPOSE 9900
ENTRYPOINT ["wrappers-go", "-config", "/etc/wrappers-go/.env"]
```

## Troubleshooting

### Common Issues

| Symptom | Cause | Solution |
|---------|-------|----------|
| 401 Unauthorized | Missing/invalid BEARER_TOKEN | Check `BEARER_TOKEN` in .env |
| 429 Rate Limited | All keys exhausted | Add more API keys |
| 503 No Provider | No keys available | Verify provider config |
| 502 Bad Gateway | Upstream error | Check provider status |
| Config not reloading | fsnotify not working | Check file permissions, use polling fallback |

### Debug Commands
```bash
# Check key pool status
curl -H "Authorization: Bearer <admin>" http://localhost:9900/admin/providers

# View discovery state
curl -H "Authorization: Bearer <admin>" http://localhost:9900/admin/discovery

# Force config reload
curl -X POST -H "Authorization: Bearer <admin>" http://localhost:9900/admin/config/reload
```

## License

MIT License - See LICENSE file for details.

## Contributing

See CONTRACT.md for the project contract and contribution guidelines.

---

**Status**: Production Ready ✅
**Contract**: See CONTRACT.md
**Audit**: See AUDIT_REPORT.md