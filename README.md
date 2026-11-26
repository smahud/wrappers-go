# wrappers-go

> Enterprise-grade multi-provider AI gateway with protocol translation, intelligent routing, and evidence-based discovery.

[![Go Version](https://img.shields.io/badge/Go-1.21+-blue.svg)](https://golang.org)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Build Status](https://img.shields.io/badge/Build-Passing-brightgreen.svg)]()

## Overview

wrappers-go is a high-performance HTTP gateway that provides unified access to multiple AI providers (NVIDIA, Nous, OpenRouter, Coarena) through standard OpenAI and Anthropic API interfaces. It features intelligent protocol translation, evidence-based capability discovery, and enterprise-grade reliability.

### Key Features

- **Multi-Protocol Support**: OpenAI Chat Completions, OpenAI Responses, Anthropic Messages
- **Intelligent Routing**: Evidence-based capability discovery with automatic fallback
- **Protocol Translation**: Seamless conversion between OpenAI and Anthropic formats
- **Provider Abstraction**: Unified interface for NVIDIA, Nous, OpenRouter, Coarena
- **Enterprise Security**: Constant-time auth, rate limiting, input validation
- **Hot Reload**: Configuration changes apply in <5s without restart
- **Observability**: Prometheus metrics, structured logging, health endpoints
- **Graceful Degradation**: Load shedding, cooldown policies, circuit breaking

## Architecture

```
┌─────────────┐     ┌──────────────┐     ┌─────────────────┐
│   Client    │────▶│  wrappers-go │────▶│  AI Providers   │
│ (OpenAI/    │     │   Gateway    │     │ (NVIDIA, Nous,  │
│  Anthropic) │     │              │     │  OpenRouter,    │
└─────────────┘     └──────────────┘     │  Coarena)       │
       ▲                 ▲               └─────────────────┘
       │                 │
       │         ┌───────┴───────┐
       │         │  Discovery    │
       │         │  & Routing    │
       │         └───────┬───────┘
       │                 │
       ▼                 ▼
┌─────────────┐  ┌──────────────┐
│  Key Pool   │  │ Response     │
│  Manager    │  │ Store        │
└─────────────┘  └──────────────┘
```

## Quick Start

### Prerequisites
- Go 1.21+
- SQLite3 (for response store)
- API keys for desired providers

### Installation

```bash
# Clone and build
git clone https://github.com/yourorg/wrappers-go
cd wrappers-go
go build -o wrappers-go ./cmd/wrappers

# Or use the install script
./install.sh
```

### Configuration

Create a `.env` file:

```env
# Server
HOST=0.0.0.0
PORT=9900
BEARER_TOKEN=your-secret-token-here
ADMIN_TOKEN=admin-secret-token

# Provider API Keys (at least one required)
NVIDIA_ENABLED=true
NVIDIA_API_KEY=nvapi-xxxxx
NVIDIA_BASE_URL=https://integrate.api.nvidia.com/v1

NOUS_ENABLED=true
NOUS_API_KEY=nous-xxxxx
NOUS_BASE_URL=https://inference-api.nousresearch.com/v1

OPENROUTER_ENABLED=true
OPENROUTER_API_KEY=sk-or-xxxxx
OPENROUTER_BASE_URL=https://openrouter.ai/api/v1

# Optional: Response Store
RESPONSES_STORE_MAX_ENTRIES=200
RESPONSES_STORE_MAX_BYTES=33554432
RESPONSES_STORE_TTL_SEC=3600

# Optional: Metrics
METRICS_ENABLED=true
METRICS_PERSIST_SEC=60
```

### Running

```bash
# Development
./wrappers-go

# Production (with systemd)
sudo systemctl start wrappers-go

# Docker
docker build -t wrappers-go .
docker run -p 9900:9900 --env-file .env wrappers-go
```

## API Endpoints

### Public (No Auth Required)
| Method | Path | Description |
|--------|------|-------------|
| GET | `/health` | Health check with provider status |
| GET | `/ready` | Readiness check (has available keys) |
| GET | `/version` | Version information |
| GET | `/v1/models` | List available models |
| GET | `/v1/capabilities` | Provider capabilities |
| GET | `/metrics` | Prometheus metrics |
| GET | `/metrics/prom` | Prometheus metrics (alt) |

### Authenticated (Bearer Token Required)
| Method | Path | Description |
|--------|------|-------------|
| POST | `/v1/chat/completions` | OpenAI Chat Completions |
| POST | `/v1/responses` | OpenAI Responses |
| GET | `/v1/responses/:id` | Get response |
| DELETE | `/v1/responses/:id` | Delete response |
| POST | `/v1/messages` | Anthropic Messages |
| POST | `/v1/embeddings` | Embeddings |
| POST | `/v1/rerank` | NVIDIA Rerank |
| POST | `/v1/images/generations` | Image generation |

### Admin (Admin Token Required)
| Method | Path | Description |
|--------|------|-------------|
| GET | `/admin/config` | View current configuration |
| POST | `/admin/config/reload` | Trigger hot reload |
| GET | `/admin/providers` | Provider status |
| POST | `/admin/providers/:name/keys` | Add API key |
| DELETE | `/admin/providers/:name/keys` | Remove API key |

### OpenRouter Management (Management Token Required)
| Method | Path | Description |
|--------|------|-------------|
| POST | `/openrouter/keys` | Create API key |
| GET | `/openrouter/keys` | List API keys |
| GET | `/openrouter/keys/:id` | Get key details |
| PATCH | `/openrouter/keys/:id` | Update key |
| DELETE | `/openrouter/keys/:id` | Delete key |
| POST | `/openrouter/keys/rotate` | Rotate key |

## Protocol Translation

The gateway automatically translates between protocols:

| Client Protocol | Upstream Protocol | Translation |
|----------------|-------------------|-------------|
| Chat Completions | Chat Completions | Native |
| Responses | Responses | Native |
| Messages | Messages | Native |
| Responses | Chat Completions | responses_to_chat |
| Messages | Chat Completions | messages_to_chat |
| Chat Completions | Responses | chat_to_responses |

**Fallback Logic**: Responses/Messages → Chat ONLY for definitive 404/405/501 errors.

## Configuration Reference

### Global Settings

| Variable | Default | Description |
|----------|---------|-------------|
| `HOST` | `127.0.0.1` | Bind address |
| `PORT` | `9900` | Port number |
| `BEARER_TOKEN` | *required* | Authentication token |
| `ADMIN_TOKEN` | *optional* | Admin endpoint token |
| `LOG_LEVEL` | `INFO` | Log level (DEBUG/INFO/WARN/ERROR) |
| `DATA_DIR` | `./data` | Data directory |
| `REQUEST_TIMEOUT_SEC` | `600` | Request timeout |
| `MAX_REQUEST_BYTES` | `10485760` | Max request body (10MB) |
| `RATE_LIMIT_RPM` | `600` | Global rate limit (req/min) |
| `METRICS_ENABLED` | `true` | Enable Prometheus metrics |
| `LOAD_SHEDDING_ENABLED` | `false` | Enable load shedding |
| `INFLIGHT_SOFT_CAP` | `1000` | Max concurrent requests |
| `COMPATIBILITY_LAYER` | `1` | 1=OpenAI, 2=Anthropic, 3=Auto |

### Provider Settings (per provider)

| Variable | Default | Description |
|----------|---------|-------------|
| `{PREFIX}_ENABLED` | `false` | Enable provider |
| `{PREFIX}_API_KEY` | *required* | API key(s) |
| `{PREFIX}_BASE_URL` | *required* | Provider base URL |
| `{PREFIX}_SOFT_LIMIT_RPM` | `30` | Soft rate limit |
| `{PREFIX}_HARD_LIMIT_RPM` | `40` | Hard rate limit |
| `{PREFIX}_KEY_COOLDOWN_MAX_SEC` | `300` | Max cooldown |
| `{PREFIX}_STREAM_IDLE_TIMEOUT_SEC` | `30` | Stream idle timeout |

## Monitoring

### Health Checks
```bash
# Liveness
curl http://localhost:9900/health

# Readiness
curl http://localhost:9900/ready
```

### Metrics (Prometheus)
```bash
# All metrics
curl http://localhost:9900/metrics/prom

# Key metrics to monitor
gateway_requests_total{provider, surface, method, status}
gateway_request_duration_seconds{provider, surface}
gateway_inflight_streams{provider}
gateway_key_pool_size{provider, status}
gateway_errors_total{provider, surface, type}
gateway_model_outcomes_total{provider, model, credential_hash, outcome}
```

### Logs
Structured JSON logs with correlation IDs:
```json
{
  "level": "info",
  "ts": 1699999999.123,
  "caller": "gateway/gateway.go:1579",
  "msg": "Chat completions request",
  "provider": "nvidia",
  "model": "nemotron-3-ultra",
  "request_id": "abc-123",
  "latency_ms": 45
}
```

## Development

### Running Tests
```bash
# All tests
go test ./...

# Specific package
go test ./internal/gateway -v

# Simulation tests (1M combinations)
go test ./internal/gateway -v -run TestSimulation_1M_Combinations

# With custom cache (for sandboxed environments)
GOCACHE=.go-cache GOMODCACHE=.gomodcache go test ./...
```

### Building
```bash
# Development
go build -o wrappers-go ./cmd/wrappers

# Production (with version info)
go build -ldflags "-X main.version=v1.0.0 -X main.commit=$(git rev-parse HEAD) -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o wrappers-go ./cmd/wrappers
```

### Code Structure
```
├── cmd/wrappers/           # Main entry point
├── internal/
│   ├── config/             # Configuration management
│   ├── gateway/            # HTTP gateway & routing
│   ├── keypool/            # API key pool management
│   ├── discovery/          # Protocol discovery & evidence
│   ├── storage/            # Response store (SQLite)
│   ├── telemetry/          # Metrics & logging
│   ├── providers/          # Provider implementations
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   ├── coarena/
│   │   └── frozen/         # Mock providers
│   ├── compatibility/      # Protocol translation
│   ├── streaming/          # SSE handling
│   ├── registry/           # Model registry
│   └── common/             # Shared utilities
└── tests/                  # Integration & soak tests
```

## Deployment

### Systemd Service
```ini
[Unit]
Description=wrappers-go AI Gateway
After=network.target

[Service]
Type=simple
User=wrappers
WorkingDirectory=/opt/wrappers-go
ExecStart=/opt/wrappers-go/wrappers-go
EnvironmentFile=/opt/wrappers-go/.env
Restart=on-failure
RestartSec=5
LimitNOFILE=65536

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
RUN apk add --no-cache sqlite-libs
COPY --from=builder /app/wrappers-go /usr/local/bin/
COPY --from=builder /app/.env /app/.env
WORKDIR /app
EXPOSE 9900
CMD ["wrappers-go"]
```

### Kubernetes
```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: wrappers-go
spec:
  replicas: 3
  selector:
    matchLabels:
      app: wrappers-go
  template:
    metadata:
      labels:
        app: wrappers-go
    spec:
      containers:
      - name: wrappers-go
        image: your-registry/wrappers-go:latest
        ports:
        - containerPort: 9900
        envFrom:
        - secretRef:
            name: wrappers-go-secrets
        resources:
          requests:
            memory: "256Mi"
            cpu: "250m"
          limits:
            memory: "512Mi"
            cpu: "1000m"
        livenessProbe:
          httpGet:
            path: /health
            port: 9900
          initialDelaySeconds: 10
        readinessProbe:
          httpGet:
            path: /ready
            port: 9900
          initialDelaySeconds: 5
```

## Troubleshooting

### Common Issues

| Issue | Cause | Solution |
|-------|-------|----------|
| `503 Service Unavailable` | No BEARER_TOKEN set | Set `BEARER_TOKEN` in .env |
| `401 Unauthorized` | Invalid token | Check token matches BEARER_TOKEN |
| `429 Too Many Requests` | Rate limit exceeded | Increase `RATE_LIMIT_RPM` or add keys |
| `No available keys` | All keys in cooldown | Check provider status, wait for cooldown |
| `Discovery failed` | Provider unreachable | Check `BASE_URL` and network |

### Debug Mode
```bash
LOG_LEVEL=DEBUG ./wrappers-go
```

## Contributing

1. Fork the repository
2. Create feature branch (`git checkout -b feature/amazing-feature`)
3. Run tests (`go test ./...`)
4. Commit changes (`git commit -m 'Add amazing feature'`)
5. Push to branch (`git push origin feature/amazing-feature`)
6. Open Pull Request

## License

MIT License - see [LICENSE](LICENSE) for details.

## Support

- **Issues**: GitHub Issues
- **Documentation**: See [CONTRACT.md](CONTRACT.md) for detailed specifications
- **Security**: Report vulnerabilities to security@yourorg.com

---

**wrappers-go** - Built for production, designed for scale.