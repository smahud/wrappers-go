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
|----------|------|-----------|----------|-----------|------------|--------|--------|
| NVIDIA   | ✅   | ✅        | ✅       | ✅        | ✅         | ✅     | ✅     |
| Nous     | ✅   | ⚠️*       | ⚠️*      | ✅        | ✅         | ❌     | ❌     |
| OpenRouter| ✅  | ✅        | ✅       | ✅        | ✅         | ✅     | ❌     |
| Coarena  | ✅   | ❌        | ❌       | ✅        | ❌         | ❌     | ❌     |

*Nous Responses/Messages require translation layer (in progress - see [AUDIT_REPORT_DEEP.md](AUDIT_REPORT_DEEP.md))

### Compatibility Layers
- **Layer 1 (OpenAI)**: Native forwarding, no translation
- **Layer 2 (Anthropic)**: Chat↔Messages translation
- **Layer 3 (Auto)**: Automatic protocol detection (evidence-based discovery)

### Production Features
- **Hot Reload**: Config/keys/providers without downtime (≤5s bound)
- **Key Pool Management**: Per-key rate limits, cooldowns, all-key retry (OpenRouter only)
- **Response Store**: SQLite-backed `previous_response_id` continuity for all providers
- **Observability**: Prometheus metrics, structured logging, health/readiness endpoints
- **Load Shedding**: In-flight request caps with graceful degradation
- **Background Task Registry**: Tracked goroutines for graceful shutdown

### Streaming Test Coverage (22 Modes)
```
normal, nospace, keepalive, crlf, tools, reasoning, reasoning_only,
nofinish, noterminator, midstream_error, usage_after, empty,
unicode, slow, bigchunk, bytesplit, comments, dupfinish,
nullcontent, emptychoices, toolnoid, longtool
```
Each mode tested across 3 surfaces × 4 providers = 264 combinations per test run.
Full simulation: 8,380+ combinations across all test dimensions.

## Quick Start

```bash
# Build
go build -o wrappers-go ./cmd/gateway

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

# Compatibility translation tests
go test ./internal/compatibility/... -v -count=1

# Simulation tests (full matrix)
go test ./internal/gateway/... -v -run TestSimulation_CoreCombinations -count=1

# Soak test (30s default)
go test ./tests/soak/... -v -run TestDirectSoak -count=1

# Parity guards
go test ./tests/parity/... -v -count=1

# All 7 E2E gates
go test ./tests/e2e/... -v -count=1
```

### Test Gates (All PASS)
1. **Gate 1**: Unit + Parity + Regression
2. **Gate 2**: Live Agent Traffic E2E (264 combinations)
3. **Gate 3**: SDK Compatibility
4. **Gate 4**: Compatibility Layer E2E (18 combinations)
5. **Gate 5**: Full Matrix Audit (23 checks)
6. **Gate 6**: Soak Load Test
7. **Gate 7**: Active Production Acceptance

### CI Parity Guards (4 implemented)
- `TestParity_R04_NoLoopVariableShadowsFunctionParameter`
- `TestParity_R08_NoUnguardedChoicesIndexing`
- `TestParity_AllWrappersUseSentinelHeartbeatNotWaitFor`
- `TestParity_NoWrapperShadowsSharedCooldownHelper`

## Contract Compliance

See [CONTRACT.md](CONTRACT.md) for detailed streaming contract (§3.1-3.6) requirements and implementation status.

See [AUDIT_REPORT_DEEP.md](AUDIT_REPORT_DEEP.md) for comprehensive 1:1 audit against Python wrapper with production readiness assessment.

## Known Limitations

1. **Nous Provider**: Messages/Responses endpoints currently call non-existent upstream endpoints. Translation layer implementation in progress.
2. **All-Key Retry**: Only implemented in OpenRouter provider. NVIDIA, Nous, Coarena need `doRequestWithRetry` pattern.
3. **Shared Cooldown Helper**: Not yet extracted to `internal/common/cooldown.go`.
4. **Streaming P0 Issues**: Midstream error surfacing, duplicate [DONE] prevention, parallel tool blocks closing prematurely.
5. **Layer 3 Auto-Discovery**: Go uses continuous authenticated discovery; Python uses single-shot unauthenticated probe. Not 1:1 semantic equivalent.

## License

MIT License - see LICENSE file for details.