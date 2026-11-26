# wrappers-go

Enterprise-grade multi-provider AI gateway with native protocol forwarding, streaming contract compliance, and production-ready observability.

## Overview

wrappers-go is a high-performance HTTP gateway that provides unified access to multiple AI providers (NVIDIA, Nous, OpenRouter, Coarena) through standard API surfaces:

- **OpenAI Chat Completions** (`/v1/chat/completions`)
- **OpenAI Responses API** (`/v1/responses`)
- **Anthropic Messages** (`/v1/messages`)

## Key Features

### Protocol Compliance
- **Streaming Contract (§3.1-3.6)**: Full SSE compliance with 22 streaming test modes
- **Error Transparency**: Preserves upstream status codes (4xx/5xx), Anthropic-shaped errors for Messages surface
- **Contract Enforcement**: Deduplicates `[DONE]`, ensures termination even on `nofinish` upstream
- **Heartbeat Pattern**: Sentinel-task heartbeat (not wait-for) with clean boundary emission

### Multi-Provider Support
| Provider | Chat | Responses | Messages | Streaming | Embeddings | Images | Rerank |
|----------|------|-----------|----------|-----------|------------|------------|--------|--------|
| NVIDIA   | ✅   | ✅        | ✅       | ✅        | ✅         | ✅         | ✅     |
| Nous     | ✅   | ✅*       | ✅       | ✅        | ❌         | ❌         | ❌     |
| OpenRouter| ✅  | ✅        | ✅       | ✅        | ✅         | ✅         | ❌     |
| Coarena  | ✅   | ✅        | ✅       | ✅        | ❌         | ❌         | ❌     |

*Nous Responses requires qualified models (tags)

### Compatibility Layers
- **Layer 1 (OpenAI)**: Native forwarding, no translation
- **Layer 2 (Anthropic)**: Chat↔Messages translation
- **Layer 3 (Auto)**: Automatic protocol detection and translation

### Production Features
- **Hot Reload**: Config/keys/providers without downtime (≤5s bound)
- **Key Pool Management**: Per-key rate limits, cooldowns, all-key retry
- **Response Store**: SQLite-backed `previous_response_id` continuity
- **Observability**: Prometheus metrics, structured logging, health/readiness
- **Load Shedding**: In-flight request caps with graceful degradation

### Streaming Test Coverage (22 Modes)
```
normal, nospace, keepalive, crlf, tools, reasoning, reasoning_only,
nofinish, noterminator, midstream_error, usage_after, empty,
unicode, slow, bigchunk, bytesplit, comments, dupfinish,
nullcontent, emptychoices, toolnoid, longtool
```

Each mode tested across 3 surfaces × 4 providers = 264 combinations per test run.

## Quick Start

```bash
# Build
go build -o wrappers-go ./cmd/wrappers

# Configure (env or config.yaml)
export BEARER_TOKEN="your-token"
export NVIDIA_API_KEYS="key1,key2"
export NOUS_API_KEYS="key1,key2"

# Run
./wrappers-go
```

## Configuration

Key environment variables:
```bash
# Auth
BEARER_TOKEN=              # Required for authenticated endpoints
ADMIN_TOKEN=               # Admin API access

# Providers (comma-separated keys)
NVIDIA_API_KEYS=
NOUS_API_KEYS=
OPENROUTER_API_KEYS=
COARENA_API_KEYS=

# Streaming
STREAM_SOCK_READ_TIMEOUT=300s
HEARTBEAT_INTERVAL_MS=5000
STREAM_IDLE_TIMEOUT=30s

# Reliability
RATE_LIMIT_RPM=10000
RATE_LIMIT_COOLDOWN_SEC=65
SHUTDOWN_DRAIN=10s

# Observability
LOG_LEVEL=INFO
METRICS_ENABLED=true
```

## API Usage

### Chat Completions (OpenAI)
```bash
curl -X POST http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model": "wrapper-nvidia/nemotron-3-ultra", "messages": [{"role": "user", "content": "Hello"}], "stream": true}'
```

### Responses API (OpenAI)
```bash
curl -X POST http://localhost:8080/v1/responses \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model": "wrapper-nvidia/gpt-4", "input": [{"role": "user", "content": "Hello"}], "stream": true}'
```

### Messages (Anthropic)
```bash
curl -X POST http://localhost:8080/v1/messages \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model": "wrapper-nvidia/claude-3-opus", "messages": [{"role": "user", "content": "Hello"}], "max_tokens": 1024, "stream": true}'
```

## Architecture

```
┌─────────────┐     ┌──────────────┐     ┌─────────────┐
│   Client    │────▶│   Gateway    │────▶│  Providers  │
│  (SDK/Curl) │     │  (wrappers)  │     │ (NVIDIA,    │
└─────────────┘     │              │     │  Nous, OR,  │
                    │ • Auth       │     │  Coarena)   │
                    │ • Rate Limit │     └─────────────┘
                    │ • Translation│
                    │ • Streaming  │
                    │ • Discovery  │
                    └──────────────┘
```

## Testing

```bash
# Unit tests
go test ./internal/... -count=1

# Streaming contract tests (22 modes)
go test ./internal/streaming/... -v -count=1

# Simulation tests (full matrix)
go test ./internal/gateway/... -v -run TestSimulation_CoreCombinations -count=1

# Soak test (30s default)
go test ./tests/soak/... -v -run TestDirectSoak -count=1

# Parity guards
go test ./tests/parity/... -v -count=1
```

## Contract Compliance

See [CONTRACT.md](CONTRACT.md) for detailed streaming contract (§3.1-3.6) requirements and implementation status.

## Audit Report

See [AUDIT_REPORT_FINAL.md](AUDIT_REPORT_FINAL.md) for comprehensive 1:1 comparison with Python wrapper and production readiness verification.

## License

MIT License - see LICENSE file for details.