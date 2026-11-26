# wrappers-go

Enterprise-grade AI model gateway providing unified access to multiple LLM providers through standardized APIs.

## Overview

wrappers-go is a high-performance Go gateway that aggregates multiple LLM providers (NVIDIA, Nous Research, OpenRouter, Coarena) behind a unified API compatible with OpenAI Chat Completions, OpenAI Responses API, and Anthropic Messages.

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                      Client Requests                         │
└─────────────────────┬───────────────────────────────────────┘
                      │
                      ▼
┌─────────────────────────────────────────────────────────────┐
│                    Gateway (gin)                             │
│  ┌─────────────┐ ┌─────────────┐ ┌─────────────┐           │
│  │ Auth/RBAC   │ │ Rate Limit  │ │  Routing    │           │
│  └─────────────┘ └─────────────┘ └─────────────┘           │
└─────────────────────┬───────────────────────────────────────┘
                      │
        ┌─────────────┼─────────────┐
        ▼             ▼             ▼
┌───────────────┐ ┌───────────┐ ┌───────────┐
│  NVIDIA       │ │  Nous     │ │ OpenRouter│
│  Provider     │ │  Provider │ │ Provider  │
└───────────────┘ └───────────┘ └───────────┘
        │             │             │
        └─────────────┼─────────────┘
                      ▼
┌─────────────────────────────────────────────────────────────┐
│              Response Store (SQLite)                         │
│         (previous_response_id, caching, streaming)           │
└─────────────────────────────────────────────────────────────┘
```

## Supported Providers

| Provider | Chat | Responses | Messages | Streaming | Models |
|----------|------|-----------|----------|-----------|--------|
| NVIDIA   | ✓    | ✓         | ✓        | ✓         | Nemotron, Llama, etc. |
| Nous     | ✓    | ✓         | ✓        | ✓         | Hermes, Solar, etc. |
| OpenRouter| ✓   | ✓         | ✓        | ✓         | 100+ models |
| Coarena  | ✓    | ✓         | ✓        | ✓         | Custom |

## API Surfaces

- **OpenAI Chat Completions** - `/v1/chat/completions`
- **OpenAI Responses API** - `/v1/responses`
- **Anthropic Messages** - `/v1/messages`
- **Token Counting** - `/v1/messages/count_tokens`
- **Models** - `/v1/models`
- **Health/Metrics** - `/health`, `/ready`, `/metrics`, `/metrics/prom`

## Features

- **Hot Reload** - Zero-downtime configuration updates
- **Key Pool Management** - Least-effective-load with round-robin, cooldown, RPM limits
- **Streaming Support** - SSE with 22 streaming modes (normal, tools, reasoning, etc.)
- **Protocol Translation** - Automatic Chat↔Responses↔Messages conversion
- **Response Caching** - SQLite-backed with TTL, size limits, tenant isolation
- **Observability** - Prometheus metrics, structured logging, health checks
- **Hot Swap** - Add/remove/reorder providers without restart

## Quick Start

```bash
# Build
go build -o wrappers-go ./cmd/wrappers

# Configure
cp .env.example .env
# Edit .env with your API keys

# Run
./wrappers-go
```

## Configuration

Key environment variables:

```env
# Server
WRAPPER_HOST=0.0.0.0
WRAPPER_PORT=8080
WRAPPER_BEARER_TOKEN=your-secret-token

# Provider API Keys
NVIDIA_API_KEY=your-key
NOUS_API_KEY=your-key
OPENROUTER_API_KEY=your-key

# Rate Limits
WRAPPER_RATE_LIMIT_RPM=1000
WRAPPER_KEY_COOLDOWN_SEC=65

# Streaming
WRAPPER_HEARTBEAT_INTERVAL_MS=5000
WRAPPER_STREAM_SOCK_READ_TIMEOUT=300s
```

## Testing

```bash
# Parity tests (static analysis)
go test ./tests/parity/... -v

# Soak tests (load testing)
go test ./tests/soak/... -v -timeout 10m

# Full matrix audit
go test ./tests/... -run TestFullMatrixAudit -v
```

## Project Structure

```
├── cmd/
│   ├── wrappers/          # Main gateway entry point
│   └── dashboard/         # Admin dashboard
├── internal/
│   ├── config/            # Configuration management
│   ├── gateway/           # HTTP gateway (gin)
│   ├── keypool/           # API key pool management
│   ├── providers/         # Provider implementations
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   └── coarena/
│   ├── registry/          # Model registry
│   ├── storage/           # SQLite response store
│   ├── streaming/         # SSE streaming handlers
│   ├── discovery/         # Protocol/model discovery
│   ├── compatibility/     # Protocol translation
│   ├── telemetry/         # Metrics & logging
│   └── common/            # Shared utilities
├── tests/
│   ├── parity/            # Static analysis guards
│   ├── e2e/               # End-to-end tests
│   ├── soak/              # Load/soak tests
│   └── *.go               # Audit & acceptance tests
└── deploy/
    └── systemd/           # Systemd service files
```

## Contract Compliance

See [CONTRACT.md](CONTRACT.md) for detailed contract specifications including:
- Required surfaces and endpoints
- Behavioral invariants
- Streaming contract (22 modes)
- Resource management requirements
- Testing gates (7 gates)

## License

MIT License - see LICENSE file for details.
