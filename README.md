# wrappers-go

> Enterprise-grade multi-provider AI gateway with protocol translation, intelligent routing, evidence-based discovery, and production-hardened reliability.

[![Go Version](https://img.shields.io/badge/Go-1.21+-blue.svg)](https://golang.org)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Build Status](https://img.shields.io/badge/Build-Passing-brightgreen.svg)]()

---

## Table of Contents

1. [Project Overview](#1-project-overview)
2. [Architecture](#2-architecture)
3. [Quick Start](#3-quick-start)
4. [Configuration Reference](#4-configuration-reference)
5. [Provider Matrix](#5-provider-matrix)
6. [API Endpoints](#6-api-endpoints)
7. [Deployment](#7-deployment)
8. [Hot-Swap API Key Reload](#8-hot-swap-api-key-reload)
9. [Testing](#9-testing)
10. [Observability](#10-observability)
11. [Development Workflow](#11-development-workflow)
12. [Troubleshooting](#12-troubleshooting)
13. [Reference Documents](#13-reference-documents)

---

## 1. Project Overview

**wrappers-go** is a high-performance HTTP gateway providing unified access to multiple AI providers through standard **OpenAI Chat Completions**, **OpenAI Responses**, and **Anthropic Messages** API interfaces. It serves as the authoritative Go implementation of the Wrapper Monorepo contract, replacing the Python-based wrappers with a single, production-hardened binary.

### Purpose

- **Protocol Unification**: Single endpoint for OpenAI and Anthropic client SDKs
- **Intelligent Routing**: Evidence-based capability discovery with automatic fallback
- **Provider Abstraction**: Unified interface for NVIDIA NIM, Nous Research, OpenRouter, Coarena
- **Enterprise Reliability**: Hot reload, graceful degradation, circuit breaking, load shedding
- **Observability First**: Prometheus metrics, structured logging, health/readiness endpoints

### Scope & Provider Status

| Provider | Status | Protocols | Notes |
|----------|--------|-----------|-------|
| **NVIDIA NIM** | Active | chat, responses, messages, rerank, ranking, embeddings, images, engines, events | Full NIM surface |
| **Nous Research** | Active | chat, responses, messages, embeddings | Requires product/client tags |
| **OpenRouter** | Active | chat, responses, messages, embeddings, key management | Provisioning API included |
| **Coarena** | Active | chat, responses, messages | Full support |
| **Blackbox** | Frozen | Mock only | Do not activate without owner approval |
| **OpenCode** | Frozen | Mock only | Do not activate without owner approval |

> **Frozen providers** (Blackbox, OpenCode) are explicitly excluded from the active production scope per WRAPPER_CONTRACT.md. They remain in the codebase for reference but must not be read, analyzed, tested, probed, or deployed.

### Key Guarantees

| Guarantee | Specification |
|-----------|---------------|
| Gateway overhead latency | <10ms p99 (NFR-01) |
| Concurrent streaming connections | ≥1000 (NFR-02) |
| Hot reload bound | ≤5 seconds (NFR-03) |
| Graceful shutdown drain | ≤30 seconds configurable (NFR-04) |
| Memory usage (idle) | <100MB (NFR-05) |
| Availability | 99.9% single instance (NFR-06) |
| Data persistence | SQLite with atomic writes (NFR-06) |

---

## 2. Architecture

```
┌─────────────────────────────────────────────────────────────────────────────────┐
│                              CLIENTS                                            │
│  ┌─────────────┐  ┌���────────────┐  ┌─────────────┐  ┌─────────────────────┐   │
│  │ OpenAI SDK  │  │ Anthropic   │  │ Codex/      │  │ Custom HTTP         │   │
│  │ (Chat/Resp) │  │ SDK         │  │ Claude Code │  │ Clients             │   │
│  └──────┬──────┘  └──────┬──────┘  └──────┬──────┘  └─────────┬───────────┘   │
└─────────┼────────────────┼────────────────┼───────────────────┼────────────────┘
          │                │                │                   │
          ▼                ▼                ▼                   ▼
┌─────────────────────────────────────────────────────────────────────────────────┐
│                          WRAPPERS-GO GATEWAY                                    │
│                                                                                 │
│  ┌─────────────────────────────────────────────────────────────────────────┐   │
│  │                        HTTP ROUTER (chi)                                │   │
│  │  ┌─────────┐ ┌─────────┐ ┌─────────┐ ┌─────────┐ ┌─────────────────┐  │   │
│  │  │ /v1/    │ │ /v1/    │ │ /v1/    │ │ /admin/ │ │ /openrouter/    │  │   │
│  │  │ chat/   │ │ responses│ │ messages│ │ config  │ │ keys (mgmt)     │  │   │
│  │  │ complet │ │         │ │         │ │ reload  │ │                 │  │   │
│  │  └────┬────┘ └────┬────┘ └────┬────┘ └────┬────┘ └────────┬────────┘  │   │
│  └───────┼───────────┼───────────┼───────────┼────────────────┼───────────┘   │
│          │           │           │           │                │               │
│  ┌───────▼───────────▼───────────▼───────────▼────────────────▼───────────┐   │
│  │                    PROTOCOL TRANSLATION LAYER                          │   │
│  │  ┌──────────────┐  ┌──────────────┐  ┌──────────────┐  ┌──────────┐  │   │
│  │  │ Chat→Chat    │  │ Resp→Chat    │  │ Msg→Chat     │  │ Native   │  │   │
│  │  │ (native)     │  │ (fallback)   │  │ (fallback)   │  │ Passthru │  │   │
│  │  └──────────────┘  └──────────────┘  └──────────────┘  └──────────┘  │   │
│  └───────┬───────────────────────────────────────────────────────────────┘   │
│          │                                                                   │
│  ┌───────▼───────────────────────────────────────────────────────────────┐   │
│  │                      ROUTING & DISCOVERY ENGINE                       │   │
│  │  ┌─────────────────┐  ┌─────────────────┐  ┌─────────────────────┐  │   │
│  │  │ Evidence-Based  │  │ Plan Cache      │  │ Fallback Policy     │  │   │
│  │  │ Capability Disc │  │ (TTL-based)     │  │ 404/405/501→Chat    │  │   │
│  │  └─────────────────┘  └─────────────────┘  └─────────────────────┘  │   │
│  └───────┬───────────────────────────────────────────────────────────────┘   │
│          │                                                                   │
│  ┌───────▼───────────────────────────────────────────────────────────────┐   │
│  │                     PROVIDER ADAPTERS                                 │   │
│  │  ┌─────────┐  ┌─────────┐  ┌──────────┐  ┌─────────┐  ┌──────────┐  │   │
│  │  │ NVIDIA  │  │ NOUS    │  │OPENROUTER│  │COARENA  │  │ FROZEN   │  │   │
│  │  │         │  │         │  │+Key Mgmt │  │         │  │ (mock)   │  │   │
│  │  └────┬────┘  └────┬────┘  └────┬─────┘  └────┬────┘  └────┬─────┘  │   │
│  └───────┼────────────┼────────────┼────────────┼──────────┼──────────┘   │
└──────────┼────────────┼────────────┼────────────┼──────────┼───────────────┘
           │            │            │            │          │
           ▼            ▼            ▼            ▼          ▼
┌─────────────────────────────────────────────────────────────────────────────────┐
│                           UPSTREAM PROVIDERS                                    │
│  NVIDIA NIM        Nous Research        OpenRouter         Coarena              │
│  (integrate.api.   (inference-api.    (openrouter.ai)    (api.coarena.ai)      │
│   nvidia.com)       nousresearch.com)                                            │
└─────────────────────────────────────────────────────────────────────────────────┘

┌─────────────────────────────────────────────────────────────────────────────────┐
│                         SUPPORTING SERVICES                                     │
│  ┌─────────────────┐  ┌─────────────────┐  ┌─────────────────────────────────┐ │
│  │ KEY POOL        │  │ RESPONSE STORE  │  │ TELEMETRY                       │ │
│  │ • Least-Effective│  │ • SQLite        │  │ • Prometheus metrics          │ │
│  │   Load + RR     │  │ • Tenant-ns     │  │ • Persistent snapshots        │ │
│  │ • Cooldown mgr  │  │ • 3-axis bound  │  │ • Structured JSON logging     │ │
│  │ • State machine │  │ • Auto cleanup  │  │ • Health/Readiness            │ │
│  └─────────────────┘  └─────────────────┘  └─────────────────────────────────┘ │
└─────────────────────────────────────────────────────────────────────────────────┘
```

### Core Components

| Package | Responsibility |
|---------|----------------|
| `cmd/wrappers` | Main entry point, CLI flags, lifecycle |
| `internal/config` | Configuration loading, validation, hot-reload watcher |
| `internal/gateway` | HTTP router, request routing, protocol translation |
| `internal/keypool` | API key pool management, selection algorithm, cooldown |
| `internal/discovery` | Evidence-based capability probing, plan caching |
| `internal/storage` | SQLite response store for `previous_response_id` continuity |
| `internal/telemetry` | Prometheus metrics, structured logging, snapshot persistence |
| `internal/providers` | Provider interface + implementations (NVIDIA, Nous, OpenRouter, Coarena) |
| `internal/compatibility` | Protocol translation (OpenAI ↔ Anthropic) |
| `internal/streaming` | SSE parsing, heartbeat injection, frame validation |
| `internal/registry` | Model registry client integration |

---

## 3. Quick Start

### Prerequisites

- **Go 1.21+**
- **SQLite3** (bundled via CGO, or system package `sqlite3-dev`)
- **API keys** for at least one active provider (NVIDIA, Nous, or OpenRouter)

### Build

```bash
# Clone
git clone <repository-url>
cd wrappers-go

# Development build
go build -o wrappers-go ./cmd/wrappers

# Production build with version metadata
go build -ldflags \
  "-X main.version=v1.0.0 \
   -X main.commit=$(git rev-parse HEAD) \
   -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -o wrappers-go ./cmd/wrappers

# Verify
./wrappers-go -version
```

### Configuration

Create `.env` in the working directory (or set `WRAPPER_ENV_FILE`):

```env
# ============================================================
# GLOBAL SETTINGS
# ============================================================
HOST=0.0.0.0
PORT=9900
BEARER_TOKEN=your-secret-token-here           # REQUIRED when REQUIRE_AUTH=true
ADMIN_TOKEN=admin-secret-token                # Optional: admin endpoints
LOG_LEVEL=INFO                                # DEBUG, INFO, WARN, ERROR
DATA_DIR=./data                               # SQLite DB, metrics snapshots

# Auth behavior
REQUIRE_AUTH=true                             # Fail-closed (503 if no token)
DISABLE_AUTH=false                            # Explicit open mode (LAN only)

# Request limits
REQUEST_TIMEOUT_SEC=600
MAX_REQUEST_BYTES=10485760                    # 10MB
RATE_LIMIT_RPM=600                            # Per-IP, 0=disabled
RATE_LIMIT_COOLDOWN_SEC=65                    # Cooldown after 429

# Streaming
HEARTBEAT_INTERVAL_MS=5000                    # Idle heartbeat interval
STREAM_SOCK_READ_TIMEOUT_SEC=300              # Upstream read idle timeout
CONNECT_TIMEOUT_SEC=30                        # Upstream connect timeout

# Discovery intervals
PROTOCOL_DISCOVERY_INTERVAL_SEC=3600
MODEL_DISCOVERY_INTERVAL_SEC=3600

# Response Store (previous_response_id continuity)
RESPONSES_STORE_MAX_ENTRIES=200
RESPONSES_STORE_MAX_BYTES=33554432            # 32MB
RESPONSES_STORE_TTL_SEC=3600                  # 1 hour

# Metrics
METRICS_ENABLED=true
METRICS_PERSIST_SEC=60                        # Snapshot interval

# Load shedding (off by default)
LOAD_SHEDDING_ENABLED=false
INFLIGHT_SOFT_CAP=1000                        # Max concurrent requests

# Compatibility layer (operator-declared upstream dialect)
COMPATIBILITY_LAYER=1                         # 1=OpenAI, 2=Anthropic, 3=Auto
COMPATIBILITY_PROBE_TTL_SEC=300               # Auto-discovery cache TTL

# Hot reload test isolation (production: leave unset)
# WRAPPER_SKIP_DOTENV=false
# WRAPPER_ENV_FILE=/path/to/.env

# ============================================================
# PROVIDER SETTINGS (at least ONE provider must be ENABLED=true with API keys)
# ============================================================

# NVIDIA NIM
NVIDIA_ENABLED=true
NVIDIA_API_KEY=nvapi-xxxxxxxxxxxxxxxxxxxxxxxx
NVIDIA_BASE_URL=https://integrate.api.nvidia.com/v1
NVIDIA_SOFT_LIMIT_RPM=30
NVIDIA_HARD_LIMIT_RPM=60
NVIDIA_KEY_COOLDOWN_MAX_SEC=300
NVIDIA_STREAM_IDLE_TIMEOUT_SEC=30
NVIDIA_STREAM_USAGE_TELEMETRY=false           # Opt-in usage telemetry injection

# Nous Research
NOUS_ENABLED=true
NOUS_API_KEY=nous-xxxxxxxxxxxxxxxxxxxxxxxx
NOUS_BASE_URL=https://inference-api.nousresearch.com/v1
NOUS_SOFT_LIMIT_RPM=30
NOUS_HARD_LIMIT_RPM=40
NOUS_KEY_COOLDOWN_MAX_SEC=300
NOUS_STREAM_IDLE_TIMEOUT_SEC=30

# OpenRouter
OPENROUTER_ENABLED=true
OPENROUTER_API_KEY=sk-or-xxxxxxxxxxxxxxxxxxxxxxxx
OPENROUTER_BASE_URL=https://openrouter.ai/api/v1
OPENROUTER_SOFT_LIMIT_RPM=30
OPENROUTER_HARD_LIMIT_RPM=60
OPENROUTER_KEY_COOLDOWN_MAX_SEC=300
OPENROUTER_STREAM_IDLE_TIMEOUT_SEC=30
OPENROUTER_MANAGEMENT_TOKEN=sk-or-mgmt-xxxxx  # Provisioning API (falls back to BEARER_TOKEN)

# Coarena
COARENA_ENABLED=false                         # Enable when credentials available
COARENA_API_KEY=ca-xxxxxxxxxxxxxxxxxxxxxxxx
COARENA_BASE_URL=https://api.coarena.ai/v1
COARENA_SOFT_LIMIT_RPM=30
COARENA_HARD_LIMIT_RPM=40
COARENA_KEY_COOLDOWN_MAX_SEC=300
COARENA_STREAM_IDLE_TIMEOUT_SEC=30

# Multiple keys per provider (indexed):
# NVIDIA_API_KEY_1=...
# NVIDIA_API_KEY_2=...
# etc. (up to 20 keys per provider)
```

### Run

```bash
# Development
./wrappers-go

# With custom config path
./wrappers-go -config /path/to/.env

# Validate config and exit (dry-run)
./wrappers-go -dry-run

# Production (systemd)
sudo systemctl start wrappers-go

# Docker
docker build -t wrappers-go .
docker run -p 9900:9900 --env-file .env wrappers-go
```

### Verify

```bash
# Health check
curl http://localhost:9900/health

# Readiness (has available keys)
curl http://localhost:9900/ready

# Version
curl http://localhost:9900/version

# List models
curl -H "Authorization: Bearer your-secret-token" http://localhost:9900/v1/models

# Test chat completion
curl -X POST http://localhost:9900/v1/chat/completions \
  -H "Authorization: Bearer your-secret-token" \
  -H "Content-Type: application/json" \
  -d '{"model":"nemotron-3-ultra","messages":[{"role":"user","content":"Hello"}]}'
```

---

## 4. Configuration Reference

All environment variables from **WRAPPER_CONTRACT.md §9.2** and **CONTRACT.md §7.2, §12.2**.

### 4.1 Global Settings

| Variable | Default | Required | Description |
|----------|---------|----------|-------------|
| `HOST` | `127.0.0.1` | No | Bind address |
| `PORT` | `9900` | No | Port number (1-65535) |
| `BEARER_TOKEN` | *(none)* | **Yes**\* | Client authentication token. Required when `REQUIRE_AUTH=true` |
| `ADMIN_TOKEN` | *(none)* | No | Admin endpoint access token |
| `LOG_LEVEL` | `INFO` | No | Log level: `DEBUG`, `INFO`, `WARN`, `ERROR` |
| `DATA_DIR` | `./data` | No | Data directory for SQLite, metrics snapshots |
| `REQUEST_TIMEOUT_SEC` | `600` | No | Total request timeout (non-streaming) |
| `MAX_REQUEST_BYTES` | `10485760` | No | Max request body size (10MB) |
| `RATE_LIMIT_RPM` | `600` | No | Global per-IP rate limit (req/min), 0=disabled |
| `RATE_LIMIT_COOLDOWN_SEC` | `65` | No | Cooldown after 429 response |
| `HEARTBEAT_INTERVAL_MS` | `5000` | No | SSE idle heartbeat interval |
| `STREAM_SOCK_READ_TIMEOUT_SEC` | `300` | No | Upstream streaming read idle timeout |
| `CONNECT_TIMEOUT_SEC` | `30` | No | Upstream connection timeout |
| `SHUTDOWN_DRAIN_SEC` | `30` | No | Graceful shutdown drain window |
| `PROTOCOL_DISCOVERY_INTERVAL_SEC` | `3600` | No | Capability discovery interval |
| `MODEL_DISCOVERY_INTERVAL_SEC` | `3600` | No | Model registry refresh interval |
| `METRICS_ENABLED` | `true` | No | Enable Prometheus metrics |
| `REQUIRE_AUTH` | `true` | No | Fail-closed when no `BEARER_TOKEN` (503) |
| `DISABLE_AUTH` | `false` | No | Explicit open mode (overrides REQUIRE_AUTH) |
| `LOAD_SHEDDING_ENABLED` | `false` | No | Enable load shedding above `INFLIGHT_SOFT_CAP` |
| `INFLIGHT_SOFT_CAP` | `1000` | No | Max concurrent in-flight requests |
| `OPENROUTER_MANAGEMENT_TOKEN` | *(none)* | No | Provisioning API credential (falls back to `BEARER_TOKEN`) |
| `RESPONSES_STORE_MAX_ENTRIES` | `200` | No | Response store max entries per tenant |
| `RESPONSES_STORE_MAX_BYTES` | `33554432` | No | Response store max bytes per tenant (32MB) |
| `RESPONSES_STORE_TTL_SEC` | `3600` | No | Response store entry TTL (1 hour) |
| `METRICS_PERSIST_SEC` | `60` | No | Metrics snapshot interval |
| `COMPATIBILITY_LAYER` | `1` | No | 1=OpenAI Compatible, 2=Anthropic Compatible, 3=Auto Discovery |
| `COMPATIBILITY_PROBE_TTL_SEC` | `300` | No | Auto-discovery probe cache TTL |
| `WRAPPER_ENV_FILE` | *(unset)* | No | Explicit .env path for boot + hot-reload watcher |
| `WRAPPER_SKIP_DOTENV` | *(unset)* | No | Test isolation only — disables dotenv load and watcher |
| `NVIDIA_STREAM_USAGE_TELEMETRY` | *(unset)* | No | Opt-in NVIDIA streaming usage telemetry injection |

\* `BEARER_TOKEN` or `ADMIN_TOKEN` required when `REQUIRE_AUTH=true` and `DISABLE_AUTH=false`.

### 4.2 Provider Settings (Per Provider Prefix)

Each provider uses its prefix: `NVIDIA_`, `NOUS_`, `OPENROUTER_`, `COARENA_`, `BLACKBOX_`, `OPENCODE_`.

| Variable | Default | Description |
|----------|---------|-------------|
| `{PREFIX}_ENABLED` | `false` | Enable this provider |
| `{PREFIX}_API_KEY` | *(none)* | Primary API key (also supports `{PREFIX}_API_KEY_1..20`) |
| `{PREFIX}_BASE_URL` | *(none)* | Upstream base URL |
| `{PREFIX}_SOFT_LIMIT_RPM` | `30` | Per-key soft RPM (pacing) |
| `{PREFIX}_HARD_LIMIT_RPM` | `40-60` | Per-key hard RPM (varies by provider) |
| `{PREFIX}_KEY_COOLDOWN_MAX_SEC` | `300` | Max cooldown ceiling |
| `{PREFIX}_STREAM_IDLE_TIMEOUT_SEC` | `30` | Stream idle timeout |
| `{PREFIX}_FREE_ONLY` | `false` | Restrict to free models only |
| `{PREFIX}_FREE_MODEL_ALLOWLIST` | *(none)* | Comma-separated free model allowlist |
| `{PREFIX}_DYNAMIC_ALIAS_TARGET` | *(none)* | Operator-bound alias target model |
| `{PREFIX}_COMPATIBILITY_LAYER` | global | Provider-specific compatibility layer (1/2/3) |
| `{PREFIX}_COMPATIBILITY_PROBE_TTL_SEC` | global | Provider-specific probe TTL |
| `{PREFIX}_STREAM_BUFFER_SIZE` | `32768` | Streaming read buffer size |
| `{PREFIX}_STREAM_MAX_SIZE` | `10485760` | Max stream size (10MB) |
| `{PREFIX}_LOAD_SHEDDING_ENABLED` | `false` | Provider-specific load shedding |

**Provider-specific extras:**

| Provider | Variable | Default | Description |
|----------|----------|---------|-------------|
| NVIDIA | `NVIDIA_STREAM_USAGE_TELEMETRY` | `false` | Opt-in usage telemetry injection |
| OpenRouter | `{PREFIX}_MANAGEMENT_TOKEN` | global | Provisioning API token |

### 4.3 Configuration Loading Priority

1. **OS Environment Variables** (highest — wins at boot per WRAPPER_CONTRACT.md §9.3)
2. **`WRAPPER_ENV_FILE`** — Explicit .env path (overrides default)
3. **`.env` file** — Via godotenv (no global pollution)
4. **Defaults** (lowest)

> **Important**: OS environment wins at **boot time only**. The hot-reload watcher monitors `WRAPPER_ENV_FILE` or `.env` for runtime changes.

### 4.4 Validation Rules

- `PORT`: 1-65535
- `BEARER_TOKEN`/`ADMIN_TOKEN`: Required when `REQUIRE_AUTH=true` and `DISABLE_AUTH=false`
- `MAX_REQUEST_BYTES`: Must be positive
- `INFLIGHT_SOFT_CAP`: Non-negative
- `RESPONSES_STORE_*`: Non-negative
- `METRICS_PERSIST_SEC`: Non-negative
- `COMPATIBILITY_LAYER`: Must be 1, 2, or 3
- `COMPATIBILITY_PROBE_TTL_SEC`: Must be positive
- Provider `COMPATIBILITY_LAYER`: Must be 1, 2, or 3
- Provider RPM limits: Non-negative

---

## 5. Provider Matrix

### 5.1 Surface Support by Provider

| Surface / Endpoint | NVIDIA | Nous | OpenRouter | Coarena | Blackbox | OpenCode |
|--------------------|:------:|:----:|:----------:|:-------:|:--------:|:--------:|
| **OpenAI Chat Completions** | ✅ | ✅ | ✅ | ✅ | Mock | Mock |
| **OpenAI Responses** | ✅ | ✅ | ✅ | ✅ | Mock | Mock |
| **Anthropic Messages** | ✅ | ✅ | ✅ | ✅ | Mock | Mock |
| **Anthropic Count Tokens** | ✅ | ✅ | ✅ | ✅ | Mock | Mock |
| **Embeddings** | ✅ | ✅ | ✅ | ✅ | 501 | 501 |
| **Rerank** | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Ranking** | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Images (gen/edit/var)** | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Engines** | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Events (SSE)** | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **OpenRouter Key Mgmt** | ❌ | ❌ | ✅ | ❌ | ❌ | ❌ |
| **MCP** | ❌ | ❌ | ✅ | ❌ | ❌ | ❌ |
| **Catalog** | ❌ | ❌ | ✅ | ❌ | ❌ | ❌ |

### 5.2 Protocol Translation Matrix

| Client Protocol → Upstream Protocol | Translation Path | Fallback Trigger |
|-------------------------------------|------------------|------------------|
| Chat Completions → Chat Completions | Native | — |
| Responses → Responses | Native | — |
| Messages → Messages | Native | — |
| Responses → Chat Completions | `responses_to_chat` | 404/405/501 on Responses |
| Messages → Chat Completions | `messages_to_chat` | 404/405/501 on Messages |
| Chat Completions → Responses | `chat_to_responses` | Never (explicit only) |

> **Fallback Rule**: Responses/Messages → Chat **ONLY** for definitive 404, 405, or 501. Never for auth errors, rate limits, or timeouts.

### 5.3 Evidence-Based Discovery Priority

1. **Probe** — Live OPTIONS/HEAD/POST requests (highest confidence)
2. **Catalog** — Provider `/models` endpoint
3. **Config** — Static provider configuration
4. **Cache** — Persisted evidence (survives restart)

**Evidence Grades:**
- `Supported` — Definitive 200 response
- `Unsupported` — Definitive 404/405/501
- `Unavailable` — Auth/rate-limit/timeout
- `Unknown` — No evidence

---

## 6. API Endpoints

All endpoints per **CONTRACT.md §3.2** and **WRAPPER_CONTRACT.md §2.1**.

### 6.1 Public (No Authentication Required)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/health` | Liveness + provider key pool status |
| `GET` | `/ready` | Readiness (has available keys) |
| `GET` | `/version` | Version, commit, build time |
| `GET` | `/v1/models` | List available models (aggregated) |
| `GET` | `/v1/capabilities` | Provider capability matrix |
| `GET` | `/metrics` | Prometheus metrics (text) |
| `GET` | `/metrics/prom` | Prometheus metrics (alt) |
| `GET` | `/metrics/model-status` | Model outcome status |
| `GET` | `/dashboard` | Embedded monitoring dashboard |
| `OPTIONS` | `/*` | CORS preflight (no auth) |

### 6.2 Authenticated (Bearer Token Required)

**Authorization:** `Authorization: Bearer <token>` or `x-api-key: <key>`

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/v1/chat/completions` | OpenAI Chat Completions |
| `POST` | `/v1/responses` | OpenAI Responses (create) |
| `GET` | `/v1/responses/:id` | Get response by ID |
| `DELETE` | `/v1/responses/:id` | Delete response |
| `POST` | `/v1/responses/:id/cancel` | Cancel response |
| `POST` | `/v1/messages` | Anthropic Messages |
| `POST` | `/v1/messages/count_tokens` | Anthropic token counting |
| `POST` | `/v1/embeddings` | Embeddings (NVIDIA, OpenRouter) |
| `POST` | `/v1/rerank` | NVIDIA Rerank |
| `POST` | `/v1/ranking` | NVIDIA Ranking |
| `GET` | `/v1/engines` | NVIDIA Engines |
| `GET` | `/events` | NVIDIA Events SSE stream |
| `POST` | `/v1/images/generations` | Image generation |
| `POST` | `/v1/images/edits` | Image edits |
| `POST` | `/v1/images/variations` | Image variations |

### 6.3 Admin (Admin Token Required)

**Authorization:** `Authorization: Bearer <ADMIN_TOKEN>`

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/admin/config` | View current configuration (sanitized) |
| `POST` | `/admin/config/reload` | Trigger hot reload manually |
| `GET` | `/admin/providers` | Provider status and key pool details |
| `POST` | `/admin/providers/:name/keys` | Add API key to provider pool |
| `DELETE` | `/admin/providers/:name/keys` | Remove API key from provider pool |

### 6.4 OpenRouter Management (Management Token Required)

**Authorization:** `Authorization: Bearer <OPENROUTER_MANAGEMENT_TOKEN>` (falls back to `BEARER_TOKEN`)

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/openrouter/keys` | Create provisioning API key |
| `GET` | `/openrouter/keys` | List provisioning keys |
| `GET` | `/openrouter/keys/:id` | Get key details |
| `PATCH` | `/openrouter/keys/:id` | Update key (limit, rate_limit, models) |
| `DELETE` | `/openrouter/keys/:id` | Delete provisioning key |
| `POST` | `/openrouter/keys/rotate` | Rotate key |
| `GET` | `/openrouter/keys/usage` | Key usage statistics |

### 6.5 Error Format (All Endpoints)

All errors follow RFC 7807-inspired format:

```json
{
  "error": {
    "type": "error_category",
    "message": "Human-readable description",
    "code": "specific_error_code",
    "param": "optional_parameter_name"
  }
}
```

| Error Type | HTTP Status | Description |
|------------|-------------|-------------|
| `invalid_request` | 400 | Malformed request |
| `invalid_json` | 400 | Request body not a JSON object |
| `empty_body` | 400 | Request body is empty |
| `body_too_large` | 413 | Exceeds `MAX_REQUEST_BYTES` |
| `authentication_error` | 401 | Invalid/missing credentials |
| `rate_limit_exceeded` | 429 | Client IP rate limited |
| `upstream_error` | 502 | Provider returned error |
| `model_not_found` | 404 | Requested model unavailable |
| `not_supported` | 501 | Endpoint not implemented |
| `no_keys_available` | 503 | All provider keys exhausted |

**Rate Limit Headers:** `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `Retry-After`

**Correlation Headers:** `X-Request-ID`, `X-Process-Time` on every response

---

## 7. Deployment

### 7.1 Systemd Service

```ini
# /etc/systemd/system/wrappers-go.service
[Unit]
Description=wrappers-go AI Gateway
After=network.target
Wants=network-online.target

[Service]
Type=simple
User=wrappers
Group=wrappers
WorkingDirectory=/opt/wrappers-go
ExecStart=/opt/wrappers-go/wrappers-go
EnvironmentFile=/opt/wrappers-go/.env
Restart=on-failure
RestartSec=5
LimitNOFILE=65536
LimitNPROC=32768
MemoryLimit=512M
CPUQuota=200%
# Security hardening
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/opt/wrappers-go/data

[Install]
WantedBy=multi-user.target
```

**Enable and start:**
```bash
sudo systemctl daemon-reload
sudo systemctl enable wrappers-go
sudo systemctl start wrappers-go
sudo systemctl status wrappers-go
```

### 7.2 Docker

```dockerfile
# Dockerfile
FROM golang:1.21-alpine AS builder
WORKDIR /app
RUN apk add --no-cache gcc musl-dev sqlite-dev
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -ldflags="-s -w" -o wrappers-go ./cmd/wrappers

FROM alpine:3.18
RUN apk add --no-cache sqlite-libs ca-certificates tzdata
WORKDIR /app
COPY --from=builder /app/wrappers-go /usr/local/bin/
COPY --from=builder /app/.env /app/.env
EXPOSE 9900
ENV DATA_DIR=/app/data
RUN mkdir -p /app/data && chown -R nobody:nobody /app
USER nobody
CMD ["wrappers-go"]
```

**Build and run:**
```bash
docker build -t wrappers-go:latest .
docker run -d \
  --name wrappers-go \
  -p 9900:9900 \
  --env-file .env \
  -v wrappers-go-data:/app/data \
  --restart unless-stopped \
  wrappers-go:latest
```

### 7.3 Kubernetes

```yaml
# deployment.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: wrappers-go
  labels:
    app: wrappers-go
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
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        fsGroup: 65532
      containers:
      - name: wrappers-go
        image: your-registry/wrappers-go:latest
        imagePullPolicy: Always
        ports:
        - containerPort: 9900
          name: http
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
          periodSeconds: 10
          timeoutSeconds: 5
          failureThreshold: 3
        readinessProbe:
          httpGet:
            path: /ready
            port: 9900
          initialDelaySeconds: 5
          periodSeconds: 5
          timeoutSeconds: 3
          failureThreshold: 3
        volumeMounts:
        - name: data
          mountPath: /app/data
      volumes:
      - name: data
        persistentVolumeClaim:
          claimName: wrappers-go-pvc
---
apiVersion: v1
kind: Service
metadata:
  name: wrappers-go
spec:
  selector:
    app: wrappers-go
  ports:
  - port: 9900
    targetPort: 9900
    protocol: TCP
  type: ClusterIP
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: wrappers-go-pvc
spec:
  accessModes:
  - ReadWriteOnce
  resources:
    requests:
      storage: 1Gi
```

**Secrets:**
```bash
kubectl create secret generic wrappers-go-secrets \
  --from-literal=BEARER_TOKEN="your-token" \
  --from-literal=ADMIN_TOKEN="admin-token" \
  --from-literal=NVIDIA_API_KEY="nvapi-..." \
  --from-literal=NOUS_API_KEY="nous-..." \
  --from-literal=OPENROUTER_API_KEY="sk-or-..." \
  --from-literal=OPENROUTER_MANAGEMENT_TOKEN="sk-or-mgmt-..."
```

### 7.4 Reverse Proxy (TLS Termination)

**nginx:**
```nginx
server {
    listen 443 ssl http2;
    server_name api.yourdomain.com;

    ssl_certificate /etc/letsencrypt/live/yourdomain.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/yourdomain.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:9900;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        
        # WebSocket/SSE support
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        
        # Buffering off for streaming
        proxy_buffering off;
        proxy_cache off;
    }
}
```

**Traefik (Docker labels):**
```yaml
labels:
  - "traefik.enable=true"
  - "traefik.http.routers.wrappers-go.rule=Host(`api.yourdomain.com`)"
  - "traefik.http.routers.wrappers-go.entrypoints=websecure"
  - "traefik.http.routers.wrappers-go.tls.certresolver=letsencrypt"
  - "traefik.http.services.wrappers-go.loadbalancer.server.port=9900"
  - "traefik.http.services.wrappers-go.loadbalancer.server.scheme=http"
```

### 7.5 Infrastructure Requirements

| Component | Minimum |
|-----------|---------|
| Go Runtime | 1.21+ (build only) |
| SQLite3 | 3.35+ (CGO) |
| File Descriptors | ≥65536 (`LimitNOFILE`) |
| Memory | 256MB (512MB recommended) |
| CPU | 0.5 vCPU (2 vCPU recommended) |
| Disk | 1GB (data + logs) |
| Network | Outbound HTTPS to providers |

---

## 8. Hot-Swap API Key Reload

Per **WRAPPER_CONTRACT.md §9.3** and **CONTRACT.md §7.2**: Add, remove, replace, reorder, or zero credentials **without process restart**.

### 8.1 Mechanism

- **Watcher**: fsnotify on `.env` (or `WRAPPER_ENV_FILE`) — handles Write, Create, Remove, Rename
- **Debounce**: 2 seconds
- **Watchdog**: 30s no events → polling fallback (5s interval)
- **Execution**: Reloads processed on **service event loop** (not watcher thread)
- **Bound**: Measured reload ≤5 seconds (logged)
- **Safety**: Corrupt/unreadable file → last known good config with visible status

### 8.2 Ownership Model

- **File is authoritative** for variables it defines
- **OS environment wins at boot** only
- **Variables never in file** are never touched
- **Zero keys** = valid empty generation (pool empties, requests fail honestly, service stays alive)
- **Re-adding keys** recovers without restart

### 8.3 State Preservation

| State | Preserved? | Mechanism |
|-------|------------|-----------|
| Cooldown timers | ✅ | Matched by `api_key` identity |
| RPM windows | ✅ | Matched by `api_key` identity |
| In-flight reservations | ✅ | Same key object finishes and releases |
| Counters/metrics | ✅ | Independent of key pool |
| Labels | Display only | Not used for matching |

### 8.4 Operator Scenarios

```bash
# Add a key (append to .env)
echo "NVIDIA_API_KEY_3=nvapi-newkey" >> .env

# Remove a key (delete line from .env)
sed -i '/NVIDIA_API_KEY_2/d' .env

# Replace all keys (atomic rename)
cat > .env.new <<'EOF'
NVIDIA_API_KEY_1=nvapi-key1
NVIDIA_API_KEY_2=nvapi-key2
EOF
mv .env.new .env

# Zero keys (valid — pool empties)
> .env  # or delete all NVIDIA_API_KEY_* lines

# Reload triggered automatically within ≤5s
# Verify:
curl http://localhost:9900/admin/providers  # Requires ADMIN_TOKEN
```

### 8.5 Monitoring Reload

```bash
# Check logs for reload confirmation
grep "Configuration reloaded" /var/log/wrappers-go.log

# Metrics
gateway_config_reloads_total  # Counter
gateway_config_reload_duration_seconds  # Histogram

# Health endpoint shows current key counts
curl -H "Authorization: Bearer <ADMIN_TOKEN>" http://localhost:9900/admin/providers
```

---

## 9. Testing

Per **WRAPPER_CONTRACT.md §11**: A wrapper is **not contract-compliant** until it passes all **seven gates**.

### 9.1 Test Gates

| Gate | Command | Purpose |
|------|---------|---------|
| **1. Unit + Parity + Regression** | `go test ./...` | 241 unit tests, 63 streaming regressions, 67 translation-matrix tests, parity guards |
| **2. Live Agent-Traffic E2E** | `go test ./tests/e2e -run TestRuntimeE2E` | Boots real server against mock upstream, drives as Claude Code/Codex/OpenAI SDK |
| **3. SDK Compatibility** | `go test ./tests/e2e -run TestSDKCompat` | Every wrapper's `/v1/responses` output parses with official OpenAI SDK |
| **4. Compatibility Layer E2E** | `go test ./tests/e2e -run TestCompatLayer` | Layer=2 (Anthropic upstream) × 3 surfaces + Layer=3 auto-discovery |
| **5. Full Matrix Audit** | `go test ./tests -run TestFullMatrix` | Every wrapper × upstream dialect × surface × parameter (240 checks) |
| **6. Sustained Load (Soak)** | `go test ./tests/soak -run TestSoak -seconds 120 -concurrency 10` | Leak, pool-starvation, degradation detection |
| **7. Active Production + Hot-Swap** | `go test ./tests -run TestActiveProduction` + `go test ./tests -run TestHotSwap` | Native defaults on all client APIs + live hot-swap table (10 scenarios × providers) |

### 9.2 Running Tests

```bash
# All unit tests
go test ./...

# With custom cache (sandboxed environments)
GOCACHE=.go-cache GOMODCACHE=.gomodcache go test ./...

# Specific package with verbose output
go test ./internal/gateway -v

# Simulation test (1M+ combinations)
go test ./internal/gateway -v -run TestSimulation_1M_Combinations -timeout 30m

# E2E runtime tests (requires mock upstream)
cd tests/e2e_runtime
go test -v -run TestRuntimeE2E

# Soak test (long-running)
go test ./tests/soak -v -run TestSoak -seconds 300 -concurrency 20

# Race detection
go test -race ./...

# Coverage
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out
```

### 9.3 Acceptance Criteria

| Criteria | Target |
|----------|--------|
| Unit tests | 100% pass |
| Integration tests | 100% pass |
| Simulation (1M combinations) | ≥95% pass rate |
| Data races (`go test -race`) | Zero |
| Memory leaks (soak test) | Stable, no growth |
| Streaming E2E (22 modes × 3 surfaces × 5 wrappers) | All pass |
| Hot-swap acceptance (10 scenarios × providers, PID pinned) | All pass |

### 9.4 Streaming Test Modes (22 Modes)

The E2E suite drives these streaming patterns against 3 surfaces on all providers:

`normal`, `nospace`, `keepalive`, `crlf`, `tools`, `reasoning`, `reasoning_only`, `nofinish`, `noterminator`, `midstream_error`, `usage_after`, `empty`, `unicode`, `slow`, `bigchunk`, `bytesplit`, `comments`, `dupfinish`, `nullcontent`, `emptychoices`, `toolnoid`, `longtool`

Plus non-stream modes: `echo`, `error`, `http429once`, `abrupt`, `http500`, `http429`

---

## 10. Observability

### 10.1 Prometheus Metrics

All metrics from **CONTRACT.md §9.1**:

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `gateway_requests_total` | Counter | provider, surface, method, status | Total requests |
| `gateway_request_duration_seconds` | Histogram | provider, surface | Request latency |
| `gateway_inflight_streams` | Gauge | provider | Active streaming connections |
| `gateway_key_pool_size` | Gauge | provider, status | Keys by status (available, in_flight, cooldown, hard_blocked) |
| `gateway_discovery_total` | Counter | provider, result | Discovery operations |
| `gateway_plan_cache_hits_total` | Counter | provider | Route plan cache hits |
| `gateway_plan_cache_misses_total` | Counter | provider | Route plan cache misses |
| `gateway_errors_total` | Counter | provider, surface, type | Error counts |
| `gateway_model_outcomes_total` | Counter | provider, model, credential_hash, outcome | Model outcomes per credential |
| `gateway_streaming_bytes_total` | Counter | provider, path | Streaming bytes transferred |
| `gateway_streaming_duration_seconds` | Histogram | provider, path | Streaming duration |
| `gateway_translation_total` | Counter | provider, from, to, status | Protocol translations |
| `gateway_response_store_ops_total` | Counter | operation, status | Response store operations |

**Persistence:** Counters snapshotted every 60s (`METRICS_PERSIST_SEC`) to `DATA_DIR/metrics.prom.json` via atomic write. Loaded on startup for continuity.

**Scrape:**
```bash
curl http://localhost:9900/metrics/prom
```

### 10.2 Health Endpoints

| Endpoint | Purpose | Response |
|----------|---------|----------|
| `GET /health` | Liveness + key pool status | `{"status":"healthy","providers":{"nvidia":{"keys_available":3,"keys_total":5},...}}` |
| `GET /ready` | Readiness (has available keys) | 200 if keys available, 503 if exhausted |
| `GET /version` | Version info | `{"version":"v1.0.0","commit":"abc123","buildTime":"2026-11-27T00:00:00Z"}` |

### 10.3 Structured Logging

JSON logs with correlation IDs:
```json
{
  "level": "info",
  "ts": 1699999999.123,
  "caller": "gateway/gateway.go:1579",
  "msg": "Chat completions request",
  "provider": "nvidia",
  "model": "nemotron-3-ultra",
  "request_id": "abc-123-def",
  "latency_ms": 45
}
```

**Log Levels:** `DEBUG`, `INFO`, `WARN`, `ERROR` (via `LOG_LEVEL`)

### 10.4 Key Metrics to Alert On

| Alert | Query | Threshold |
|-------|-------|-----------|
| High error rate | `rate(gateway_errors_total[5m]) / rate(gateway_requests_total[5m])` | > 0.05 |
| No available keys | `gateway_key_pool_size{status="available"} == 0` | Any provider |
| High latency p99 | `histogram_quantile(0.99, gateway_request_duration_seconds)` | > 10s |
| Stream starvation | `gateway_inflight_streams > 800` | Sustained |
| Reload failures | `rate(gateway_config_reload_failed_total[5m])` | > 0 |
| Metrics snapshot failures | `rate(gateway_metrics_snapshot_failed_total[5m])` | > 0 |

### 10.5 Dashboard

Embedded dashboard at `GET /dashboard` shows:
- Real-time request rate by provider/surface
- Latency heatmaps (p50, p95, p99)
- Key pool status (available/in-flight/cooldown/blocked)
- Error rates by type
- Streaming connection count
- Model outcome distribution

---

## 11. Development Workflow

### 11.1 Code Structure

```
wrappers-go/
├── cmd/wrappers/           # Main entry point
├── internal/
│   ├── config/             # Configuration management + hot reload
│   ├── gateway/            # HTTP router, routing, translation
│   ├── keypool/            # API key pool, selection, cooldown
│   ├── discovery/          # Capability probing, evidence, plan cache
│   ├── storage/            # SQLite response store
│   ├── telemetry/          # Metrics, logging, snapshots
│   ├── providers/          # Provider implementations
│   │   ├── nvidia/
│   │   ├── nous/
│   │   ├── openrouter/
│   │   ├── coarena/
│   │   └── frozen/         # Blackbox, OpenCode (mock)
│   ├── compatibility/      # Protocol translation
│   ├── streaming/          # SSE handling, heartbeats
│   ├── registry/           # Model registry client
│   └── common/             # Shared utilities
├── tests/
│   ├── e2e/                # End-to-end tests
│   ├── parity/             # Cross-provider parity guards
│   └── soak/               # Sustained load tests
├── .env.example            # Configuration template
├── go.mod / go.sum
├── CONTRACT.md             # Authoritative technical specification
├── WRAPPER_CONTRACT.md     # Monorepo normative contract (Python ref)
└── README.md               # This file
```

### 11.2 Adding a New Provider

1. Implement `Provider` interface in `internal/providers/<name>/`
2. Register in `internal/providers/registry.go`
3. Add provider prefix to `internal/config/config.go` parser
4. Add provider-specific defaults and validation
5. Add unit tests in `internal/providers/<name>/`
6. Add E2E tests in `tests/e2e/`
7. Update `CONTRACT.md` provider matrix
8. Run all 7 test gates

### 11.3 Adding a New Protocol Surface

1. Add types to `internal/providers/interface.go`
2. Implement in all active providers
3. Add translation logic in `internal/compatibility/`
4. Add routing in `internal/gateway/gateway.go`
5. Add metrics labels
6. Add streaming handlers in `internal/streaming/`
7. Run full matrix audit (Gate 5)

### 11.4 Code Standards

- **Go 1.21+** with `gofmt`/`goimports`
- **No shadowing** shared helpers (parity guard enforced)
- **Async locks**: `asyncio.Lock` equivalent → `sync.Mutex`/`sync.RWMutex`
- **Context propagation**: All upstream calls take `context.Context`
- **Error wrapping**: Use `fmt.Errorf("...: %w", err)` for stack traces
- **Structured logging**: `zap` with fields, no `fmt.Printf`
- **Tests**: Table-driven, parallel-safe, deterministic

### 11.5 Git Workflow

```bash
# Feature branch
git checkout -b feature/new-provider

# Develop + test
go test ./...
go test -race ./...

# Commit (conventional commits)
git commit -m "feat(provider): add Coarena provider with full surface support"

# Push and PR
git push origin feature/new-provider
# Open PR → CI runs all 7 gates
```

---

## 12. Troubleshooting

### 12.1 Common Issues

| Symptom | Cause | Solution |
|---------|-------|----------|
| `503 Service Unavailable` | No `BEARER_TOKEN` set | Set `BEARER_TOKEN` in `.env` or env |
| `401 Unauthorized` | Invalid/missing token | Verify token matches `BEARER_TOKEN` or `x-api-key` |
| `429 Too Many Requests` | Rate limit exceeded | Increase `RATE_LIMIT_RPM` or add provider keys |
| `No available keys` | All keys in cooldown/blocked | Check `/health` for key status, wait for cooldown |
| `Discovery failed` | Provider unreachable | Verify `BASE_URL`, network, firewall |
| `Model not found` | Model not in provider catalog | Check `/v1/models`, verify model name |
| `Hot reload not working` | `WRAPPER_SKIP_DOTENV` set or fsnotify fail | Unset `WRAPPER_SKIP_DOTENV`, check logs for watchdog |
| `Streaming hangs` | Upstream idle timeout | Increase `STREAM_SOCK_READ_TIMEOUT_SEC` |
| `High memory` | Response store unbounded | Verify `RESPONSES_STORE_MAX_*` settings |

### 12.2 Debug Mode

```bash
# Enable debug logging
LOG_LEVEL=DEBUG ./wrappers-go

# Or at runtime (requires ADMIN_TOKEN)
curl -X POST -H "Authorization: Bearer <ADMIN_TOKEN>" \
  http://localhost:9900/admin/config/reload \
  -d '{"log_level":"DEBUG"}'
```

### 12.3 Inspecting State

```bash
# Provider key pool status
curl -H "Authorization: Bearer <ADMIN_TOKEN>" http://localhost:9900/admin/providers

# Current configuration (sanitized)
curl -H "Authorization: Bearer <ADMIN_TOKEN>" http://localhost:9900/admin/config

# Metrics snapshot
curl http://localhost:9900/metrics/prom | grep gateway_key_pool_size

# Response store stats
curl http://localhost:9900/metrics/prom | grep gateway_response_store_ops
```

### 12.4 Log Analysis

```bash
# Filter by request ID
grep "request_id=\"abc-123\"" /var/log/wrappers-go.log

# Error summary
grep '"level":"error"' /var/log/wrappers-go.log | jq '.msg' | sort | uniq -c | sort -rn

# Reload events
grep "Configuration reloaded" /var/log/wrappers-go.log
```

### 12.5 Performance Tuning

| Issue | Tuning |
|-------|--------|
| High latency | Increase `INFLIGHT_SOFT_CAP`, add keys, enable `LOAD_SHEDDING_ENABLED` |
| Stream timeouts | Increase `STREAM_SOCK_READ_TIMEOUT_SEC`, `STREAM_IDLE_TIMEOUT_SEC` |
| Key contention | Add more API keys, tune `SOFT_LIMIT_RPM`/`HARD_LIMIT_RPM` |
| Discovery overhead | Increase `PROTOCOL_DISCOVERY_INTERVAL_SEC` |
| Metrics cardinality | Reduce label dimensions if needed |

---

## 13. Reference Documents

| Document | Purpose |
|----------|---------|
| **[CONTRACT.md](CONTRACT.md)** | Authoritative technical specification for wrappers-go (this implementation) |
| **[WRAPPER_CONTRACT.md](../WRAPPER_CONTRACT.md)** | Monorepo normative contract (Python reference, v3.3) — governs all wrappers |

### Key Sections Cross-Reference

| Topic | CONTRACT.md | WRAPPER_CONTRACT.md |
|-------|-------------|---------------------|
| System Requirements | §2 | — |
| API Specification | §3 | §2.1 |
| Provider Integration | §5 | — |
| Key Pool Management | §6 | §6.1 |
| Configuration System | §7 | §9.2 |
| Hot Reload | §7.2 | §9.3 |
| Response Store | §8 | §6.3 |
| Metrics & Observability | §9 | §10 |
| Streaming Protocol | §10 | §3 |
| Security | §11 | §5 |
| Deployment | §12 | §9.1 |
| Testing | §13 | §11 |
| Operational Procedures | §15 | — |

---

## License

MIT License — see [LICENSE](LICENSE) for details.

---

## Support

- **Issues**: GitHub Issues
- **Technical Specification**: [CONTRACT.md](CONTRACT.md)
- **Monorepo Contract**: [WRAPPER_CONTRACT.md](../WRAPPER_CONTRACT.md)
- **Security**: Report vulnerabilities to security@yourorg.com

---

**wrappers-go** — Built for production, designed for scale, verified by 1M+ simulation combinations.