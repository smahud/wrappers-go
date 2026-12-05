# CLAUDE.md — Agent Instructions for wrappers-go

## ⚠️ MANDATORY: READ BEFORE ANY WORK

This project **FULLY REPLACES** `/root/wrapper` (legacy Python). The old project is **DECOMMISSIONED** — read-only, no services, no config, no credentials.

### Architecture
- **Single service**: `wrappers-go` on **port 9900** (not 9100)
- **Unified gateway**: All providers (NVIDIA, Nous, OpenRouter) + Dashboard + Model Registry in ONE process
- **Model routing**: First path segment selects provider
  - `nvidia/...` → NVIDIA NIM
  - `nous/...` → Nous Research  
  - `openrouter/...` → OpenRouter
- **Double-prefix format**: `nvidia/nvidia/nemotron-3-ultra-550b-a55b` (upstream sees `nvidia/nemotron-3-ultra-550b-a55b`)
- **Cross-provider**: `openrouter/nvidia/nemotron-3-ultra-550b-a55b:free` (OpenRouter routes to NVIDIA model)

### Configuration
- **ONLY** `.env` in project root (copied from `.env.example`)
- **NEVER** read `/root/wrapper/*/.env`
- Key env vars: `LISTEN_PORT=9900`, `BEARER_TOKEN`, `ADMIN_TOKEN`, provider API keys

### Endpoints (all on 9900)
- `GET /health` — liveness + key availability
- `GET /ready` — readiness + upstream status
- `GET /version` — version, commit, build time
- `POST /v1/chat/completions` — OpenAI chat
- `POST /v1/messages` — Anthropic messages
- `POST /v1/responses` — OpenAI Responses API
- `GET /` — Dashboard UI
- `GET /api/status` — Dashboard JSON status
- `GET /registry/...` — Model registry (internal)

### Before Any Change
1. Read `// Parity:` header on file you're editing
2. Check contract IDs in `CONTRACT.md` and `docs/contract/KEEP_VS_IMPROVE.md`
3. Run `make lint` (includes archlint R1-R17)
4. Run `make race`
5. Run `make test`
5. Run `make contract-report` (must pass: UNCOVERED=0, FAIL=0)

### Forbidden
- ❌ Go ≥1.20 APIs (slog, maps, slices, errors.Join, etc.)
- ❌ Typed structs for upstream JSON (use `jsonedit.Obj`)
- ❌ `sync.RWMutex` (use `sync.Mutex` only)
- ❌ `os.Getenv` outside `envfile`, `app`, `cmd/*/main.go`
- ❌ Import `_legacy`, `blackbox`, `opencode`, `coarena`
- ❌ Start/configure `/root/wrapper` services

### Required Checks Before Commit
```bash
make lint    # gofmt + go.mod freeze + archlint
make race    # race detector
make test    # all tests pass
make contract-report  # UNCOVERED=0, FAIL=0
```

### Testing
- Unit: `go test -count=1 ./internal/...`
- Integration: `go test -count=1 ./tests/...`
- Gateway tests: `go test -count=1 ./internal/gateway/... ./internal/app/...`
- Production gates: `make gates`