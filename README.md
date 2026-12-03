# wrappers-go Core V2

> Byte-faithful behavioural replacement of the Python reference at `/root/wrapper` for three inference wrappers (NVIDIA, Nous, OpenRouter), the unified dashboard, and the internal model-registry.

**Go Toolchain**: 1.19.8 only (no Go ≥1.20 stdlib APIs).
**Dependencies**: stdlib + `github.com/fsnotify/fsnotify v1.7.0` + `github.com/mattn/go-sqlite3 v1.14.22` (+ indirect `golang.org/x/sys`).
**Contract Matrix**: 698 IDs across 13 areas (`report/G1_ORIGINAL_CONTRACT_MATRIX.md`).

---

## 1. Services

Five independent processes, five thin binaries:

| Service | Binary | Port | Env File | Description |
|---|---|---|---|---|
| NVIDIA Python | `nvidia-python` | 9101 | `<project-dir>/nvidia-python/.env` | NVIDIA NIM FastAPI proxy (chat, responses, messages, embeddings, rerank, ranking, images, engines, events) |
| Nous | `nous` | 9102 | `<project-dir>/nous/.env` | Nous Research proxy (chat, responses, messages, embeddings native) |
| OpenRouter | `openrouter` | 9103 | `<project-dir>/openrouter/.env` | OpenRouter API proxy (chat, responses, messages, embeddings, images, catalog, key management) |
| Dashboard | `dashboard` | 9106 | (none in base unit) | Unified read-only dashboard |
| Model Registry | `model-registry` | 9200 | `<project-dir>/model-registry/.env` | Internal model registry (call plans, catalog sync) |

Operator tools: `wrapper-scope` (scope CLI), `alert-history` (alert processor), `loki-push` (Loki log shipper).

**Frozen providers** (metadata only in `wrappers.json`): `blackbox` (port 9104), `opencode` (port 9105).
**Excluded**: `coarena` (removed entirely per owner decision).

---

## 2. Quick Start

### Prerequisites

- Go 1.19.8
- `gcc` (for CGO sqlite3)
- `git` (for commit markers in `ExecStartPre`)

### Build

```bash
cd /root/project/wrappers-go
make build
```

Binaries are placed in `./bin/`:
- `bin/nvidia-python`
- `bin/nous`
- `bin/openrouter`
- `bin/dashboard`
- `bin/model-registry`
- `bin/wrapper-scope`
- `bin/alert-history`
- `bin/loki-push`
- `bin/check-service-ready`

### Install (Production)

```bash
# As root (installs systemd user units, renders paths, bootstraps .env)
sudo ./install.sh

# Install specific wrapper + dependencies
sudo ./install.sh --wrapper openrouter

# Check status of all services
./install.sh --status
```

### Run Manually (Development)

```bash
# Terminal 1: Model registry (required dependency)
./bin/model-registry

# Terminal 2: NVIDIA
./bin/nvidia-python

# Terminal 3: Nous
./bin/nous

# Terminal 4: OpenRouter
./bin/openrouter

# Terminal 5: Dashboard
./bin/dashboard
```

Each service reads its own `.env` from working directory (or `WRAPPER_ENV_FILE`).

---

## 3. Configuration

### Global Settings (all services)

| Variable | Default | Description |
|---|---|---|
| `LISTEN_HOST` | `127.0.0.1` | Bind address |
| `LISTEN_PORT` | per-service | Listen port (9101/9102/9103/9106/9200) |
| `BEARER_TOKEN` | *required* | Client auth token (fail-closed when `REQUIRE_AUTH=true`) |
| `ADMIN_TOKEN` | *required* | Admin endpoint token |
| `REQUIRE_AUTH` | `true` | Fail-closed auth |
| `DISABLE_AUTH` | `false` | Test isolation only |
| `RATE_LIMIT_RPM` | `600` | Per-IP rate limit |
| `RATE_LIMIT_COOLDOWN_SEC` | `65` | Cooldown after rate limit |
| `MAX_REQUEST_BYTES` | `10485760` | 10MB request body limit |
| `CONNECT_TIMEOUT_SEC` | `30` | Upstream connect timeout |
| `REQUEST_TIMEOUT_SEC` | `600` | Upstream request timeout |
| `STREAM_SOCK_READ_TIMEOUT_SEC` | `300` | Per-read timeout for streams |
| `SHUTDOWN_DRAIN_SEC` | `30` | Graceful shutdown timeout (Nous hard-coded) |
| `LOG_LEVEL` | `INFO` | `DEBUG`, `INFO`, `WARN`, `ERROR` |
| `DATA_DIR` | `/var/lib/wrappers-go` | SQLite DBs, metrics snapshots |

### Provider-Specific

**NVIDIA** (`nvidia-python`):
- `NVIDIA_BASE_URL` — `https://integrate.api.nvidia.com/v1`
- `NVIDIA_API_KEY_1`..`NVIDIA_API_KEY_20` — API keys
- `NVIDIA_HARD_LIMIT_RPM` / `NVIDIA_SOFT_LIMIT_RPM` — pacing limits
- `NVIDIA_STREAM_IDLE_TIMEOUT_SEC` / `NVIDIA_STREAM_BUFFER_SIZE`

**Nous** (`nous`):
- `NOUS_BASE_URL` — `https://inference-api.nousresearch.com`
- `NOUS_API_KEY_1`..`NOUS_API_KEY_N` — API keys
- `NOUS_FREE_ONLY` — restrict to free models
- `NOUS_DYNAMIC_ALIAS_TARGET` — e.g. `anthropic/claude-3-opus`

**OpenRouter** (`openrouter`):
- `OPENROUTER_BASE_URL` — `https://openrouter.ai/api/v1`
- `OPENROUTER_API_KEY_1`..`OPENROUTER_API_KEY_N` — API keys
- `OPENROUTER_MANAGEMENT_TOKEN` — for `/openrouter/keys/*` endpoints (loopback-only)
- `OPENROUTER_FREE_ONLY` — restrict to free models

**Model Registry** (`model-registry`):
- `MODEL_REGISTRY_ADMIN_TOKEN` — admin auth for internal endpoints
- `MODEL_REGISTRY_DB` — `/var/lib/wrappers-go/registry-state.db`

### Hot Reload

| Variable | Default | Description |
|---|---|---|
| `WRAPPER_SKIP_DOTENV` | `false` | Test isolation only (disables dotenv + watcher) |
| `WRAPPER_ENV_FILE` | `<service>/.env` | Explicit env file path |

**Reloadable**: API keys, rate limits, timeouts, base URLs, provider enable/disable.
**Requires restart**: `FREE_ONLY`, `COMPATIBILITY_LAYER`, `RESPONSES_UPSTREAM_MODE`.

Template: `cp .env.example .env` (all secrets intentionally empty).

---

## 4. API Endpoints

### Public (No Auth)

| Method | Endpoint | Services |
|---|---|---|
| `GET` | `/health` | All — liveness, key availability, version, git identity |
| `GET` | `/ready` | All except dashboard — readiness (`ready: true/false`) |
| `GET` | `/version` | All — version, commit, build time |
| `GET` | `/v1/models` | Inference — list models |
| `GET` | `/v1/models/{id}` | Inference — model metadata |
| `GET` | `/v1/capabilities` | Inference — provider capabilities |
| `GET` | `/metrics` | All — JSON metrics |
| `GET` | `/metrics/prom` | All — Prometheus text format |

### Authenticated (Bearer Token)

#### OpenAI Chat Completions
- `POST /v1/chat/completions` — non-streaming & streaming (`stream: true`)

#### OpenAI Responses API
- `POST /v1/responses` — create/stream response
- `GET /v1/responses/{id}` — get response
- `DELETE /v1/responses/{id}` — delete response
- `POST /v1/responses/{id}/cancel` — cancel response

#### Anthropic Messages
- `POST /v1/messages` — non-streaming & streaming
- `POST /v1/messages/count_tokens` — token counting

#### NVIDIA-Specific
- `POST /v1/rerank` — NeMo Retriever rerank
- `POST /v1/ranking` — NeMo Retriever ranking
- `GET /v1/engines` — list engines
- `GET /events` — SSE events stream
- `POST /v1/images/generations|edits|variations` — image endpoints

#### OpenRouter-Specific
- `GET /catalog/*` — catalog proxy
- `GET /mcp/*` — MCP SSE transport
- `POST /openrouter/keys` — key management (loopback + management token)

### Admin (Admin Token)

- `GET /admin/config` — view config
- `POST /admin/config/reload` — trigger hot reload
- `GET /admin/heal-in-flight` — heal in-flight requests
- `GET /admin/metrics/reset` — reset metrics

### Dashboard
- `GET /` — dashboard UI (embedded original `index.html` minus Coarena)
- `GET /api/status` — JSON status for all services
- `GET /api/status/stream` — SSE status stream

---

## 5. Deployment

### Systemd Units

Five units in `deploy/systemd/` (installed to `${HOME}/.config/systemd/user/` by `install.sh`):

| Unit | TimeoutStopSec | Restart | Notes |
|---|---|---|---|
| `wrapper-nvidia-python.service` | 120 | always | `EnvironmentFile=-/opt/wrappers-go/nvidia-python/.env`, `PYTHONPATH=/opt/wrappers-go/nvidia-python` |
| `wrapper-nous.service` | 120 | always | `EnvironmentFile=-/opt/wrappers-go/nous/.env`, `PYTHONPATH=/opt/wrappers-go/nous` |
| `wrapper-openrouter.service` | 120 | always | `EnvironmentFile=-/opt/wrappers-go/openrouter/.env`, `PYTHONPATH=/opt/wrappers-go/openrouter` |
| `wrapper-model-registry.service` | 120 | always | `WorkingDirectory=/opt/wrappers-go`, `PYTHONPATH=/opt/wrappers-go`, `MODEL_REGISTRY_DB` |
| `wrapper-dashboard.service` | 15 | on-failure | No `EnvironmentFile` in base unit, `PYTHONPATH=/opt/wrappers-go` |

All units include `ExecStartPre` commit marker:
```bash
ExecStartPre=/bin/bash -c 'mkdir -p /opt/wrappers-go/runtime && git -C /opt/wrappers-go rev-parse HEAD > /opt/wrappers-go/runtime/<name>.commit 2>/dev/null || true'
```

### Docker

```bash
# Build
docker build -t wrappers-go:latest .

# Run (starts dashboard; other services via process manager)
docker run -d \
  -p 9101:9101 -p 9102:9102 -p 9103:9103 -p 9106:9106 -p 9200:9200 \
  -v <project-dir>:/opt/wrappers-go:ro \
  -v /var/lib/wrappers-go:/opt/wrappers-go/data \
  wrappers-go:latest
```

### Port Allocation

| Port | Service |
|---|---|
| 9100 | model-fetcher MCP (unrelated, read-only by dashboard) |
| 9101 | NVIDIA |
| 9102 | Nous |
| 9103 | OpenRouter |
| 9104-9105 | Reserved (frozen: blackbox, opencode) |
| 9106 | Dashboard |
| 9200 | Model Registry |
| 8787 | model-fetcher catalog API |

---

## 6. Hot-Swap (Zero-Downtime Config Reload)

### Triggering

```bash
# Edit .env (auto-detected via fsnotify + 250ms debounce)
sudo vim /opt/wrappers-go/nvidia-python/.env

# Atomic replace (recommended)
cat > /tmp/nvidia-python.env.new <<'EOF'
NVIDIA_API_KEY_1=new-key-1
...
EOF
sudo mv /tmp/nvidia-python.env.new /opt/wrappers-go/nvidia-python/.env
sudo chmod 600 /opt/wrappers-go/nvidia-python/.env
```

### What Reloads

- API keys (pool re-synced, retired keys finish in-flight)
- Rate limits, timeouts, base URLs
- Provider enable/disable
- `BEARER_TOKEN` (effective next request)

### Verification

```bash
# Watch logs
journalctl -u wrapper-nvidia-python -f | grep -i reload

# Check live keys
curl -H "Authorization: Bearer $BEARER_TOKEN" http://127.0.0.1:9101/health | jq '.live_keys'

# Check log file directly
tail -f /opt/wrappers-go/nvidia-python/nvidia_py.log | grep -i reload
```

See `docs/runbook/HOT_SWAP.md` for full runbook and 11 acceptance scenarios.

---

## 7. Testing

### Make Targets

```bash
make build          # build all packages + binaries
make vet            # go vet ./...
make test           # go test -count=1 ./...
make race           # go test -race -count=1 ./...
make lint           # gofmt + go.mod freeze + archlint (R1-R12)
make clean          # remove bin/

# Deploy targets (WP25)
make deploy-lint    # systemd-analyze verify, shellcheck, go vet deploy bins
make deploy-build   # build check-service-ready
make deploy-test    # deploy unit tests

# Gates (WP25)
make gates          # all 9 gates fail-fast
make gates-soak     # Gate 6 only
make gates-runtime-e2e  # Gate 1
# ... other gate targets
```

### Contract Tests

Every owned contract ID has a `TestC_<ID>_<slug>` test:
```bash
# Run tests for a specific contract
go test -race -count=1 -run TestC_DEPLOY_008 ./tests/deploy/...
```

### Differential Runner (WP09)

```bash
# Self-test harness (Python-vs-Python = 0 diffs)
make diff-ref-selftest

# Record goldens from isolated Python copy
make diff-record

# Replay against Go binaries
make diff-go BIN_DIR=./bin

# Generate 1M scenarios
make scen-gen SEED=1 N=1000000

# Run stratified 20k subset differentially
make scen-stratified SEED=1 K=3
make scen-diff SHARD=1/8
```

---

## 8. Production Gates (`make gates`)

Nine gates in fixed order, fail-fast:

1. **Runtime E2E** — boot each binary vs mock upstream, exercise 22 streaming modes × 3 surfaces
2. **SDK Parse** — OpenAI SDK stream parser on `/v1/responses`
3/4. **Compatibility Layers** — COMPATIBILITY_LAYER 2 & 3 e2e on all wrappers × 3 surfaces
5. **Full Matrix** — wrapper × dialect × surface × parameter
5b. **Hot-swap Acceptance** — 11 scenarios per provider
6. **Soak (NFR)** — 15s, concurrency 6, 9 payload modes, thresholds
7. **Transparency** — no DSML leak, tool calls structured, streams close
8. **Unit Suite** — `go test -race -count=1 ./...`
9. **Production Audit** — preflight/smoke/load checks

Evidence written to `report/evidence/gates/<UTC>/`.

---

## 9. Observability

### Metrics (Prometheus)

| Metric | Type | Labels |
|---|---|---|
| `gateway_requests_total` | Counter | provider, surface, method, status |
| `gateway_request_duration_seconds` | Histogram | provider, surface |
| `gateway_inflight_streams` | Gauge | provider |
| `gateway_key_pool_size` | Gauge | provider, status |
| `gateway_discovery_total` | Counter | provider, result |
| `gateway_plan_cache_hits_total` | Counter | provider |
| `gateway_translation_total` | Counter | provider, from, to, status |
| `gateway_response_store_ops_total` | Counter | operation, status |
| `gateway_model_outcomes_total` | Counter | provider, model, credential_hash, outcome |

NVIDIA also uses SQLite (`metrics.db`), Nous/OpenRouter use JSON snapshot (`metrics-snapshot.json`).

### Logging

Plain/JSON structured logs via `internal/logx`. Key fields: `request_id`, `provider`, `surface`, `status`, `duration_ms`. Rotation supported.

### Health/Readiness Shapes

**NVIDIA `/health`**:
```json
{
  "status": "ok",
  "version": "2.0.0",
  "git_commit": "abc123",
  "git_dirty": false,
  "source_root": "/opt/wrappers-go",
  "pid": 12345,
  "keys": 5,
  "available": 3,
  "live_keys": ["key1...", "key2...", "key3..."],
  "models_cached": 168,
  "free_only": true,
  "model_registry": "connected",
  "uptime": 3600
}
```

**NVIDIA `/ready`**:
```json
{
  "ready": true,
  "upstream_ok": true,
  "keys": 5,
  "available": 3,
  "models_cached": 168
}
```

---

## 10. Reference Documents

| Document | Purpose |
|---|---|
| `docs/architecture/CORE_V2_DESIGN.md` | Final design spec (this project's constitution) |
| `report/G1_ORIGINAL_CONTRACT_MATRIX.md` | 698 contract IDs, 13 areas |
| `report/G2_GO_AUDIT_GAP_TRACKER.md` | Gap tracker (updated from contractcov in WP25) |
| `report/evidence/g1_g2_raw.json` | Raw contract evidence |
| `CONTRACT.md` | This project's technical contract |
| `docs/contract/KEEP_VS_IMPROVE.md` | Quirks register (must reproduce exactly) |
| `docs/runbook/DEPLOYMENT.md` | Deployment procedures |
| `docs/runbook/HOT_SWAP.md` | Hot-swap procedures |
| `wrappers.json` | Authoritative scope source (production/pending status) |
| `deploy/systemd/*.service` | systemd unit files |
| `install.sh` | Canonical installer |
| `cmd/check-service-ready/` | Readiness probe binary |

---

## 11. Key Guarantees (NFR)

| NFR | Requirement | Verification |
|---|---|---|
| NFR-01 | Gateway overhead <10ms p99 | Gate 6 soak |
| NFR-02 | Concurrent streams ≥1000 | Gate 6 soak |
| NFR-03 | Hot reload ≤5s | Gate 5b scenario 8 |
| NFR-04 | Graceful shutdown ≤30s | `app.Run` drain test |
| NFR-05 | Memory <100MB idle | Gate 6 RSS growth |
| NFR-06 | 99.9% availability | Circuit breaker in regclient |
| NFR-07 | Single http.Client/provider | Code review |
| NFR-08 | Connection pooling | `MaxIdleConns=100-200` |
| NFR-09 | Load shedding off by default | Verified |
| NFR-10 | Streaming per-read timeout | Pump reader 32KB buffer + idle timer |

---

## 12. Security

1. **Fail-closed auth**: `REQUIRE_AUTH=true` + no `BEARER_TOKEN` → 503
2. **Byte-safe compare**: `subtle.ConstantTimeCompare` for all tokens
3. **Header sanitization**: `sanitize_header_value` on forwarded headers
4. **Admin separation**: `ADMIN_TOKEN` distinct from `BEARER_TOKEN`
5. **OpenRouter management**: Loopback-only + separate `OPENROUTER_MANAGEMENT_TOKEN`
6. **Public paths exact-matched**: No prefix matching
7. **Request body limits**: `MAX_REQUEST_BYTES` (default 10MB)
8. **SQL injection prevention**: Parameterized queries only
9. **No secrets in logs**: Keys shown as 6-char prefix only (`keypool.Secret`)
10. **Never read**: `.env*`, `cred/`, `*.db`, `*.log`, `blackbox/`, `opencode/`, `coarena/`

---

## 13. Versioning & Compatibility

- **Go version**: 1.19.8 (frozen)
- **Dependencies**: stdlib + fsnotify v1.7.0 + go-sqlite3 v1.14.22
- **Contract version**: 2.0.0 (Core V2)
- **Release criteria**: `make gates` green, `report/evidence/diff/<run>/results.json` zero unexplained diffs, `G2_GO_AUDIT_GAP_TRACKER.md` updated from contractcov
- **Coarena**: Excluded forever (removed entirely)
- **Blackbox/OpenCode**: Frozen metadata only in `wrappers.json`

---

*Generated as part of WP25 final qualification. See `docs/architecture/CORE_V2_DESIGN.md` for the authoritative design.*