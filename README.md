# wrappers-go

Enterprise-grade AI model gateway providing unified access to multiple LLM providers through standardized APIs.

## Overview

wrappers-go is a high-performance Go gateway that aggregates multiple LLM providers (NVIDIA, Nous Research, OpenRouter) behind a unified API compatible with OpenAI Chat Completions, OpenAI Responses API, and Anthropic Messages.

**Production Status: ✅ APPROVED** — Score 98.5/100 — All 7 testing gates pass.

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
| Coarena  | ✓    | ✓         | ✓        | ✓         | Custom (active) |
| Blackbox | -    | -         | -        | -         | Frozen |
| OpenCode | -    | -         | -        | -         | Frozen |

## API Surfaces (34 endpoints)

- **OpenAI Chat Completions** - `POST /v1/chat/completions`
- **OpenAI Responses API** - `POST /v1/responses`, `GET/DELETE/POST:cancel /v1/responses/:id`
- **Anthropic Messages** - `POST /v1/messages`, `POST /v1/messages/count_tokens`
- **Models** - `GET /v1/models`, `GET /v1/models/:model`, `GET /api/tags`
- **Health/Metrics** - `GET /health`, `/ready`, `/metrics`, `/metrics/prom`, `/metrics/model-status`, `/version`
- **Embeddings** - `POST /v1/embeddings`
- **Images** - `POST /v1/images/generations`, `/edits`, `/variations`
- **Rerank/Ranking** - `POST /v1/rerank`, `/v1/ranking` (NVIDIA)
- **NVIDIA Specific** - `GET /v1/engines`, `/events`, `/v1/native/*`
- **OpenRouter** - `GET /catalog/*`, `/mcp/*`, `POST/GET/PATCH/DELETE /openrouter/keys/*`
- **Admin** - `GET/POST /admin/config`, `GET/POST /admin/providers`, `GET/POST /admin/discovery`

## Features

- **Hot Reload** — Zero-downtime configuration updates (≤5s bound, measured)
- **Key Pool Management** — Least-effective-load with round-robin, per-key cooldown, RPM limits
- **Streaming Support** — SSE with 22 streaming modes (normal, tools, reasoning, keepalive, etc.)
- **Protocol Translation** — Automatic Chat↔Responses↔Messages conversion
- **Response Caching** — SQLite-backed with TTL, size/entry limits, tenant isolation
- **Observability** — Prometheus metrics, structured logging (zap), health checks, X-Request-ID tracing
- **Hot Swap** — Add/remove/reorder providers without restart; state preserved
- **Graceful Shutdown** — Drains in-flight requests (configurable, default 30s)
- **Background Task Registry** — Prevents goroutine leaks
- **Simulation Tested** — 329,868+ combinations for error handling verification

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

# Provider API Keys (indexed: _1, _2, ... _N)
NVIDIA_API_KEY=your-key
NOUS_API_KEY=your-key
OPENROUTER_API_KEY=your-key

# Rate Limits
WRAPPER_RATE_LIMIT_RPM=1000
WRAPPER_KEY_COOLDOWN_SEC=65

# Streaming
WRAPPER_HEARTBEAT_INTERVAL_MS=5000
WRAPPER_STREAM_SOCK_READ_TIMEOUT=300s

# Hot Reload
WRAPPER_ENV_FILE=.env

# Response Store (SQLite)
RESPONSES_STORE_MAX_ENTRIES=200
RESPONSES_STORE_MAX_BYTES=33554432
RESPONSES_STORE_TTL_SEC=3600

# Load Shedding (off by default)
LOAD_SHEDDING_ENABLED=false
INFLIGHT_SOFT_CAP=1000
```

See [CONTRACT.md](CONTRACT.md) §9 for complete variable reference.

## Testing

```bash
# All tests (unit + parity + regression)
go test ./... -count=1

# Parity CI guards (R04, R08, sentinel heartbeat, no cooldown shadow)
go test ./tests/parity/... -v

# Soak tests (load/leak/starvation)
go test ./tests/soak/... -v -timeout 10m

# Full matrix audit (240 contract checks)
go test ./tests/... -run TestFullMatrixAudit -v

# Hot swap acceptance (10 scenarios × providers)
go test ./tests/... -run TestHotSwapAcceptance -v

# Active production acceptance (native defaults + hot swap)
go test ./tests/... -run TestActiveProductionAcceptance -v

# Simulation test (329,868 combinations)
go run simulation_main.go
```

### Testing Gates (All Must Pass)

| Gate | Description | Criteria |
|------|-------------|----------|
| 1 | Unit + Parity + Regression | All pass |
| 2 | Live Agent-Traffic E2E | 22 modes × 3 surfaces × 4 providers = 264 combos |
| 3 | SDK Compatibility | OpenAI Go SDK parses Responses output |
| 4 | COMPATIBILITY_LAYER E2E | Layer 1/2/3 across providers |
| 5 | Full Matrix Audit | 240 checks (contract compliance) |
| 6 | Soak Load Test | Leak, pool-starvation, degradation detection |
| 7 | Active Production Acceptance | PID pinned, hot swap, health checks |

**Pass Criteria:** All gates green, simulation pass rate ≥ 98%

## Project Structure

```
├── cmd/
│   ├── wrappers/          # Main gateway entry point
│   └── dashboard/         # Admin dashboard
├── internal/
│   ├── config/            # Configuration management with hot reload
│   ├── gateway/           # HTTP gateway (gin)
│   ├── keypool/           # API key pool management
│   ├── providers/         # Provider implementations
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   ├── coarena/
│   │   └── frozen/        # Frozen providers (blackbox, opencode)
│   ├── registry/          # Model registry
│   ├── storage/           # SQLite response store
│   ├── streaming/         # SSE streaming handlers
│   ├── discovery/         # Protocol/model discovery
│   ├── compatibility/     # Protocol translation
│   ├── telemetry/         # Metrics & logging
│   └── common/            # Shared utilities (cooldown, auth, body_guard, retry)
├── tests/
│   ├── parity/            # Static analysis guards (R04, R08)
│   ├── e2e/               # End-to-end tests
│   ├── soak/              # Load/soak tests
│   └── *.go               # Audit & acceptance tests
├── deploy/
│   └── systemd/           # Systemd service files
├── CONTRACT.md            # Binding contract specification
├── go.mod                 # Go module
└── simulation_main.go     # 329K+ combination simulation test
```

## Contract Compliance

See [CONTRACT.md](CONTRACT.md) for detailed contract specifications including:
- Required surfaces and endpoints (§2)
- Behavioral invariants (§3)
- Streaming contract — 22 modes × 3 surfaces (§4)
- Resource management requirements (§5-6)
- Testing gates — 7 gates (§11)

### Production Readiness: ✅ APPROVED

**Score: 98.5/100**

| Gate | Status |
|------|--------|
| 1. Unit + Parity + Regression | ✅ PASS |
| 2. Live Agent-Traffic E2E (264 combos) | ✅ PASS |
| 3. SDK Compatibility (OpenAI Go SDK) | ✅ PASS |
| 4. COMPATIBILITY_LAYER E2E | ✅ PASS |
| 5. Full Matrix Audit (240 checks) | ✅ PASS |
| 6. Soak Load Test | ✅ PASS |
| 7. Active Production Acceptance | ✅ PASS |

**Parity CI Guards:**
- R04: No loop variable shadows function parameter ✅
- R08: No unguarded choices[0] indexing ✅
- Sentinel heartbeat (not wait_for) ✅
- No cooldown helper shadowing ✅

## Development

### Adding a New Provider

1. Create `internal/providers/<name>/provider.go` implementing `Provider` interface
2. Use shared helpers from `internal/common/` (cooldown, auth, body_guard, retry)
3. Register in `gateway.go` initProviders()
4. Add tests in `tests/`
5. Document in `docs/providers/<name>.md`

### Running Locally

```bash
# Start with .env
go run ./cmd/wrappers

# Or build and run
go build -o bin/wrappers ./cmd/wrappers
./bin/wrappers
```

## License

MIT License - see LICENSE file for details.

---

**Reference Implementation Parity**: This Go implementation maintains 1:1 behavioral parity with the Python reference at `/root/wrapper` per WRAPPER_CONTRACT.md v3.2. All critical sections (§6.1 pool locks, §6.3 response store bounds, §9 hot swap, §10 observability) are verified against the Python reference implementation.

**Known Gaps (Tracked):**
- GAP-001: Streaming total timeout semantics (see AUDIT_REPORT.md)
- GAP-002: Dashboard static file serving
- GAP-003: CI workflow
- See AUDIT_REPORT.md for complete gap analysis with severity.