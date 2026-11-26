# wrappers-go

Enterprise-grade multi-provider LLM gateway with unified API surfaces, hot-swap configuration, and comprehensive streaming contract compliance.

## Overview

wrappers-go is a high-performance Go gateway that provides unified access to multiple LLM providers (NVIDIA, Nous, OpenRouter, Coarena) through standard API surfaces:
- **OpenAI Chat Completions** (`/v1/chat/completions`)
- **OpenAI Responses API** (`/v1/responses`)
- **Anthropic Messages** (`/v1/messages`)

## Features

- **Multi-Provider Support**: NVIDIA, Nous Research, OpenRouter, Coarena
- **Three API Surfaces**: Chat Completions, Responses, Messages with full translation
- **Three Compatibility Layers**: 
  - Layer 1: OpenAI-native
  - Layer 2: Anthropic-native  
  - Layer 3: Auto-detect
- **22 Streaming Modes**: Complete streaming contract compliance (§3)
- **Hot-Swap Configuration**: Zero-downtime config reload (<2ms)
- **Key Pool Management**: Least-effective-load + round-robin with cooldown
- **Response Store**: SQLite-backed with TTL, bounds, tenant isolation
- **Observability**: Prometheus metrics, structured logging, health checks
- **Production Hardening**: Graceful shutdown, rate limiting (429), error transparency

## Quick Start

```bash
# Build
go build -o wrappers-go ./cmd/wrappers

# Run with config
./wrappers-go -config config.yaml
```

## Configuration

See `config.yaml.example` for full configuration options.

Key settings:
```yaml
host: "0.0.0.0"
port: 8080
bearer_token: "your-token"
providers:
  nvidia:
    enabled: true
    base_url: "https://integrate.api.nvidia.com/v1"
    api_keys: ["key1", "key2"]
  nous:
    enabled: true
    base_url: "https://inference-api.nousresearch.com"
    api_keys: ["key1"]
  openrouter:
    enabled: true
    base_url: "https://openrouter.ai/api/v1"
    api_keys: ["key1"]
  coarena:
    enabled: true
    base_url: "https://coarena.ai/api/v1"
    api_keys: ["key1"]
compatibility_layer: 3  # 1=OpenAI, 2=Anthropic, 3=Auto
```

## API Endpoints

| Endpoint | Surface | Description |
|----------|---------|-------------|
| `POST /v1/chat/completions` | OpenAI | Chat completions (streaming + non-streaming) |
| `POST /v1/responses` | OpenAI | Responses API |
| `POST /v1/messages` | Anthropic | Messages API |
| `POST /v1/messages/count_tokens` | Anthropic | Token counting |
| `GET /v1/models` | Unified | List available models |
| `GET /v1/capabilities` | Unified | Provider capabilities |
| `GET /health` | Health | Liveness probe |
| `GET /ready` | Health | Readiness probe |
| `GET /metrics/prom` | Metrics | Prometheus format |
| `GET /dashboard` | UI | Web dashboard |
| `GET /version` | Info | Version info |

## Compatibility Layers

| Layer | Request Format | Response Format | Use Case |
|-------|---------------|----------------|----------|
| 1 (OpenAI) | Chat/Responses | Chat/Responses | OpenAI SDK compatible |
| 2 (Anthropic) | Messages | Messages | Anthropic SDK compatible |
| 3 (Auto) | Any | Based on Accept header | Universal clients |

## Streaming Contract Compliance (§3)

All 22 streaming modes tested and compliant:
- `normal`, `nospace`, `keepalive`, `crlf`, `tools`, `reasoning`, `reasoning_only`
- `nofinish`, `noterminator`, `midstream_error`, `usage_after`, `empty`
- `unicode`, `slow`, `bigchunk`, `bytesplit`, `comments`, `dupfinish`
- `nullcontent`, `emptychoices`, `toolnoid`, `longtool`

Key guarantees:
- ✅ Exactly one `message_start` per stream
- ✅ Content blocks: start → delta* → stop (index never reused)
- ✅ `message_delta` with `stop_reason` before `message_stop`
- ✅ `[DONE]` terminator at most once
- ✅ Mid-stream errors → error event (not fabricated success)
- ✅ Heartbeat comments (`: heartbeat\n\n`) on clean boundaries

## Testing

```bash
# Run all test gates
go test ./tests/... -v -count=1

# Run specific gates
go test ./tests/e2e/... -run TestGate2 -v  # 264 combinations
go test ./tests/... -run TestFullMatrixAudit -v  # 240 checks

# Run simulation tests (8000+ combinations)
go test ./internal/gateway/... -run TestSimulation -v
```

## Architecture

```
┌─────────────┐     ┌──────────────────┐     ┌─────────────────┐
│   Client    │────▶│  wrappers-go     │────▶│  Providers      │
│  (SDK/HTTP) │     │  Gateway         │     │  (NVIDIA, Nous, │
└─────────────┘     │  - Router        │     │   OpenRouter,   │
                    │  - Key Pool      │     │   Coarena)      │
                    │  - Translator    │     └─────────────────┘
                    │  - Discovery     │
                    │  - Response Store│
                    └──────────────────┘
```

### Core Packages

| Package | Responsibility |
|---------|---------------|
| `cmd/wrappers` | Main entry point |
| `internal/gateway` | HTTP router, request handling |
| `internal/keypool` | Key management, load balancing |
| `internal/compatibility` | Cross-protocol translation |
| `internal/discovery` | Provider capability discovery |
| `internal/streaming` | SSE parsing, streaming contract |
| `internal/registry` | Model registry |
| `internal/storage` | SQLite response store |
| `internal/config` | Hot-swap configuration |
| `internal/telemetry` | Metrics, logging |
| `internal/providers/*` | Provider implementations |

## Hot-Swap Operations

```bash
# Add provider (zero downtime)
echo 'providers:
  newprovider:
    enabled: true
    base_url: "..."
    api_keys: ["key"]' > /etc/wrappers-go/providers.d/newprovider.yaml

# Remove provider
rm /etc/wrappers-go/providers.d/oldprovider.yaml

# Reload triggered automatically (fsnotify) or via SIGHUP
# Fallback polling: 5s interval
```

Max reload time: **1.54ms** (measured over 10 iterations)

## Deployment

### Systemd
```ini
# /etc/systemd/system/wrappers-go.service
[Unit]
Description=wrappers-go LLM Gateway
After=network.target

[Service]
Type=simple
ExecStart=/usr/local/bin/wrappers-go -config /etc/wrappers-go/config.yaml
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
```

### Docker
```dockerfile
FROM golang:1.21-alpine AS builder
WORKDIR /app
COPY . .
RUN go build -o wrappers-go ./cmd/wrappers

FROM alpine:3.18
COPY --from=builder /app/wrappers-go /usr/local/bin/
COPY config.yaml /etc/wrappers-go/
EXPOSE 8080
CMD ["wrappers-go", "-config", "/etc/wrappers-go/config.yaml"]
```

## Monitoring

### Key Metrics
- `gateway_requests_total` - Request count by provider/surface/status
- `gateway_latency_seconds` - Gateway-added latency (p50, p95, p99)
- `keypool_available_keys` - Available keys per provider
- `keypool_in_flight` - In-flight requests per provider
- `discovery_capability_status` - Provider capability status
- `response_store_entries` - Response store entry count

### Health Checks
- `/health` - Returns `healthy`/`degraded` with key availability
- `/ready` - Returns `ready: true` when all providers initialized

## Security

- Bearer token authentication on all POST endpoints
- Admin token for `/metrics`, `/dashboard`, config reload
- Rate limiting per provider (RPM) with 429 on exhaustion
- No credentials in logs (masked)
- TLS termination at reverse proxy recommended

## License

Proprietary - Enterprise use only.

## Support

See `CONTRACT.md` for API contracts and compatibility guarantees.
