# AGENTS.md — Agent Rules for wrappers-go

## 🔴 CRITICAL: WRAPPERS-GO IS THE SOLE AUTHORITY

**This project REPLACES `/root/wrapper` completely.** The legacy Python project is:
- **Read-only** — historical reference only
- **No running services** — all disabled
- **No config/credentials** — never read from it
- **No runtime dependency** — wrappers-go is independent

### Service Architecture
- **One binary**: `bin/wrappers-go`
- **One port**: `9900` (from `LISTEN_PORT` in `.env`)
- **One systemd unit**: `wrappers-go.service` (autostart on boot)
- **All providers in-process**: NVIDIA, Nous, OpenRouter + Dashboard + Registry

### Model Naming Convention
Requests MUST use provider prefix:
| Format | Example | Routes To |
|--------|---------|-----------|
| `nvidia/model` | `nvidia/nemotron-3-ultra` | NVIDIA NIM |
| `nous/model` | `nous/poolside/laguna-xs-2.1:free` | Nous Research |
| `openrouter/model` | `openrouter/anthropic/claude-3-opus` | OpenRouter |
| `openrouter/upstream:tags` | `openrouter/nvidia/nemotron-3-ultra-550b-a55b:free` | OpenRouter → NVIDIA model |

### Agent Endpoint Configuration
Point your client at: `http://127.0.0.1:9900`
- Bearer token from `.env` (`BEARER_TOKEN`)
- No separate provider ports (9101/9102/9103/9106/9200 are RETIRED)

### Mandatory Compliance
- ✅ Config ONLY from project `.env` (matching `.env.example`)
- ✅ Never reference `/root/wrapper` for runtime
- ✅ Run `make lint && make race && make test && make contract-report` before commit
- ✅ Contract coverage must be UNCOVERED=0, FAIL=0 (698 IDs)

### Prohibited Actions
- ❌ Start/enable any `/root/wrapper` systemd units
- ❌ Read `.env` from `/root/wrapper/*/`
- ❌ Use per-provider ports (9101, 9102, 9103, 9106, 9200)
- ❌ Modify `/root/wrapper` (read-only archive)
- ❌ Commit without passing all quality gates