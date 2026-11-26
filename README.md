# wrappers-go

> **Production-grade multi-provider LLM gateway in Go**  
> 1:1 compatible with the Python wrapper fleet at `/root/wrapper`

---

## Overview

wrappers-go is a Go reimplementation of the Python wrapper monorepo, providing a unified HTTP gateway for multiple LLM providers with native protocol forwarding, cross-protocol translation, credential management, and enterprise-grade observability.

### Supported Providers

| Provider | Status | Protocols |
|----------|--------|-----------|
| **NVIDIA NIM** | 🟢 Active | Chat, Responses, Messages, Embeddings, Images, Ranking, Engines, Events |
| **Nous Research** | 🟢 Active | Chat, Responses, Messages (native discovery) |
| **OpenRouter** | 🟢 Active | Chat, Responses, Messages, Embeddings, Images, Catalog, Key Management, MCP |
| **Blackbox** | 🔴 Frozen | Stub only |
| **OpenCode** | 🔴 Frozen | Stub only |

> **Frozen providers** (Blackbox, OpenCode) are not maintained. Do not modify, test, or deploy until explicit reactivation.

---

## Quick Start

### Prerequisites
- Go 1.21+
- SQLite3 (for response store)
- Provider API keys

### Configuration

Create `.env` from template:
```bash
cp .env.example .env
# Edit .env with your keys
```

**Required:**
```bash
BEARER_TOKEN=your-inference-token      # For Authorization: Bearer auth
API_KEYS=key1,key2,key3                # For x-api-key auth (comma-separated)

# At least one provider with keys:
NVIDIA_ENABLED=true
NVIDIA_API_KEY=your-nvidia-key
# OR
NOUS_ENABLED=true
NOUS_API_KEY=your-nous-key
# OR
OPENROUTER_ENABLED=true
OPENROUTER_API_KEY=your-openrouter-key
```

### Run

```bash
# Build
go build -o wrappers-go ./cmd/wrappers

# Run
./wrappers-go

# Or with custom config
./wrappers-go -config /path/to/.env

# Dry-run validation
./wrappers-go -dry-run
```

Server starts at `http://127.0.0.1:9900` (configurable via `HOST`/`PORT`).

---

## API Reference

### Authentication

Two methods accepted **independently** (first valid wins):

```bash
# Bearer token
curl -H "Authorization: Bearer YOUR_TOKEN" http://localhost:9900/v1/chat/completions ...

# API Key
curl -H "x-api-key: YOUR_API_KEY" http://localhost:9900/v1/chat/completions ...
```

### Endpoints

| Category | Endpoint | Auth |
|----------|----------|------|
| **Health** | `GET /health`, `GET /ready` | ❌ Public |
| **Version** | `GET /version` | ❌ Public |
| **Models** | `GET /v1/models`, `GET /api/tags` | ❌ Public |
| **Capabilities** | `GET /v1/capabilities` | ❌ Public |
| **Chat** | `POST /v1/chat/completions` | ✅ Required |
| **Responses** | `POST /v1/responses` | ✅ Required |
| **Messages** | `POST /v1/messages` | ✅ Required |
| **Token Count** | `POST /v1/messages/count_tokens` | ✅ Required |
| **Embeddings** | `POST /v1/embeddings` | ✅ Required |
| **Images** | `POST /v1/images/generations` | ✅ Required |
| **Rerank** | `POST /v1/rerank` | ✅ Required |
| **Ranking** | `POST /v1/ranking` | ✅ Required |
| **Engines** | `GET /v1/engines` | ✅ Required |
| **Events** | `GET /events` (SSE) | ✅ Required |
| **OpenRouter Catalog** | `GET /catalog/*` | ✅ Required |
| **OpenRouter Keys** | `POST/GET/PATCH/DELETE /openrouter/keys/*` | 🔐 Management Token |
| **MCP** | `GET /mcp/*` | ✅ Required |
| **Metrics** | `GET /metrics`, `GET /metrics/prom` | ✅ Required |
| **Dashboard** | `GET /dashboard` | ❌ Public |
| **Admin** | `GET /admin/*` | 🔐 Admin Token |

---

## Model Routing

### Canonical Model IDs
Use `wrapper-<provider>/<model>` format for explicit routing:
```json
{
  "model": "wrapper-nvidia/nemotron-3-ultra",
  "messages": [...]
}
```

### Dynamic Aliases (Nous)
Configure `NOUS_DYNAMIC_ALIAS_TARGET=model-id` to enable:
- `sonnet` → rooted model
- `opus` → rooted model  
- `haiku` → rooted model

### Auto-Detection
When no canonical prefix, gateway routes based on:
1. Registry match
2. Provider capability discovery
3. Priority order per surface (NVIDIA → OpenRouter for embeddings/images)

---

## Cross-Protocol Translation

| From \ To | Chat | Responses | Messages |
|-----------|------|-----------|----------|
| **Chat** | Native | ✅ | ✅ |
| **Responses** | ✅ | Native | ✅ |
| **Messages** | ✅ | ✅ | Native |

Set `COMPATIBILITY_LAYER`:
- `1` = OpenAI (default)
- `2` = Anthropic
- `3` = Auto (detect from headers)

---

## Key Pool & Credential Management

### Features
- **Least-effective-load** selection with round-robin tie-break
- **Per-key RPM limits** (sliding 1-minute window)
- **Automatic cooldown** on retriable errors (401,403,429,5xx)
- **Model-capacity protection** — capacity errors NEVER cool credentials
- **Exactly-once accounting** — in-flight tracked across stream lifecycle
- **Hot key swap** — `UpdateKeys()` preserves in-flight state

### Monitoring
```bash
# Key pool stats
curl -H "Authorization: Bearer $TOKEN" http://localhost:9900/health
# Returns per-provider: total, available, blocked, in-flight keys
```

---

## Response Store (`previous_response_id`)

### Bounds (Configurable)
| Limit | Default | Env Var |
|-------|---------|---------|
| Max Entries | 200 | `RESPONSES_STORE_MAX_ENTRIES` |
| Max Bytes | 32MB | `RESPONSES_STORE_MAX_BYTES` |
| TTL | 1 hour | `RESPONSES_STORE_TTL_SEC` |

### Tenant Isolation
All entries scoped by authenticated principal — cross-tenant access impossible.

---

## Hot Configuration Reload

### Features
- **fsnotify** — Write, Create, Remove, Rename (atomic rename support)
- **2s debounce** — Coalesces rapid changes
- **Watchdog** — 30s no events → stat fallback
- **Polling fallback** — 5s interval if fsnotify fails
- **≤5s bound** — Measured reload time (config load + validation + apply)
- **Corrupt file recovery** — Restores last known good with warning log

### Restart-Required Fields
`HOST`, `PORT`, `DATA_DIR`, `LOG_LEVEL`, provider `BASE_URL` changes

---

## Metrics & Observability

### Prometheus Metrics
```bash
# Prometheus format
curl http://localhost:9900/metrics/prom

# Human-readable
curl http://localhost:9900/metrics
```

### Persisted Counters (Survive Restart)
- `gateway_requests_total` — by provider, surface, method, status
- `gateway_errors_total` — by provider, surface, type
- `gateway_model_outcomes_total` — by provider, model, credential_hash, outcome
- `gateway_streaming_bytes_total` — by provider, path

### Key Pool Gauges
- `gateway_key_pool_size` — by provider, status (available/in_flight/cooldown/blocked)
- `gateway_inflight_streams` — by provider

---

## Configuration Reference

See [CONTRACT.md](CONTRACT.md) for complete schema including all provider-specific variables.

### Key Global Variables
```bash
# Auth (REQUIRED)
BEARER_TOKEN=              # Inference token
API_KEYS=key1,key2         # Global API keys for x-api-key

# Server
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=INFO
DATA_DIR=./data

# Timeouts
REQUEST_TIMEOUT_SEC=600
STREAM_SOCK_READ_TIMEOUT_SEC=300
SHUTDOWN_DRAIN_SEC=30

# Rate Limiting
RATE_LIMIT_RPM=600
RATE_LIMIT_COOLDOWN_SEC=65

# Discovery
PROTOCOL_DISCOVERY_INTERVAL_SEC=3600
MODEL_DISCOVERY_INTERVAL_SEC=3600

# Response Store
RESPONSES_STORE_MAX_ENTRIES=200
RESPONSES_STORE_MAX_BYTES=33554432
RESPONSES_STORE_TTL_SEC=3600

# Compatibility
COMPATIBILITY_LAYER=1
COMPATIBILITY_PROBE_TTL_SEC=300

# Metrics
METRICS_ENABLED=true
METRICS_PERSIST_SEC=60

# Load Shedding
LOAD_SHEDDING_ENABLED=false
INFLIGHT_SOFT_CAP=1000
```

---

## Testing

### Unit Tests
```bash
# All packages
go test ./... -count=1

# Specific package
go test ./internal/keypool -v -count=1
go test ./internal/config -v -count=1 -run TestHotReload
```

### Integration Tests
```bash
# Hot-swap acceptance
go test -run TestHotSwap ./tests/

# Active production smoke (requires live keys)
go test -run TestActiveProductionAcceptance ./tests/
```

### Simulation Target
Production deployment requires **1,000,000+ combination simulations** across:
- 5 providers × 3 protocols × 3 auth methods × 2 stream modes × 5 key counts × 8 error types × 4 config states

---

## Development

### Project Structure
```
wrappers-go/
├── cmd/wrappers/main.go          # Entry point
├── internal/
│   ├── config/                   # Config loading, validation, hot reload
│   ├── gateway/                  # HTTP gateway, routing, middleware
│   ├── keypool/                  # Credential pool management
│   ├── storage/                  # Response store (SQLite)
│   ├── telemetry/                # Prometheus metrics + persistence
│   ├── common/                   # Shared: auth, retry, cooldown, body_guard
│   ├── discovery/                # Protocol discovery, evidence, plan cache
│   ├── compatibility/            # Cross-protocol translation
│   ├── streaming/                # SSE parsing/emission
│   ├── providers/                # Provider implementations
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   ├── frozen/               # Blackbox, OpenCode stubs
│   └── registry/                 # Model registry
├── tests/                        # Integration & acceptance tests
├── CONTRACT.md                   # Normative specification
└── AUDIT_REPORT.md              # Production readiness audit
```

### Adding a Provider
1. Implement `providers.Provider` interface in `internal/providers/<name>/`
2. Register in `gateway.initProviders()` switch
3. Add config parsing in `config.Load()`
4. Add tests in `tests/`

---

## Deployment

### Systemd Service
```ini
[Unit]
Description=wrappers-go LLM Gateway
After=network.target

[Service]
Type=simple
User=wrappers
WorkingDirectory=/opt/wrappers-go
Environment=BEARER_TOKEN=...
Environment=API_KEYS=...
Environment=NVIDIA_API_KEY=...
ExecStart=/opt/wrappers-go/wrappers-go
Restart=on-failure
RestartSec=5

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
ENTRYPOINT ["wrappers-go"]
```

### Health Checks
```bash
# Liveness
curl -f http://localhost:9900/health

# Readiness (checks key availability)
curl -f http://localhost:9900/ready
```

---

## Compliance

This implementation follows **WRAPPER_CONTRACT.md v3.2** from `/root/wrapper` with full behavioral parity:

- ✅ §2 Required surfaces
- ✅ §2.2 Behavioral invariants (1-10)
- ✅ §3 Streaming contract
- ✅ §4 Input handling (R-01)
- ⚠️ §5 Authentication — **See AUDIT_REPORT.md for gap**
- ✅ §6 Resource management
- ✅ §9 Hot reload, compatibility, metrics
- ✅ §10 Metrics persistence

---

## License

Internal use only. See `/root/wrapper` for upstream licensing.

---

## Support

- **Contract:** [CONTRACT.md](CONTRACT.md)
- **Audit:** [AUDIT_REPORT.md](AUDIT_REPORT.md)
- **Upstream:** `/root/wrapper/WRAPPER_CONTRACT.md`