# Deployment Runbook

This runbook covers the deployment procedures for the wrappers-go services.

## Services Overview

| Service | Port | Binary | Config | systemd Unit |
|---|---|---|---|---|
| nvidia-python | 9101 | `nvidia-python` | `<project-dir>/nvidia-python/.env` | `wrapper-nvidia-python.service` |
| nous | 9102 | `nous` | `<project-dir>/nous/.env` | `wrapper-nous.service` |
| openrouter | 9103 | `openrouter` | `<project-dir>/openrouter/.env` | `wrapper-openrouter.service` |
| model-registry | 9200 | `model-registry` | `<project-dir>/model-registry/.env` | `wrapper-model-registry.service` |
| dashboard | 9106 | `dashboard` | (none in base unit) | `wrapper-dashboard.service` |

## Installation

### Prerequisites

- Linux with systemd (user-level)
- Go 1.19.8+ (for building from source)
- `git` (for commit markers)

### Quick Install

```bash
# As root or with sudo
sudo ./install.sh

# Or install a specific wrapper
sudo ./install.sh --wrapper openrouter

# Check status without installing
./install.sh --status
```

### Manual Steps

1. **Build binaries**:
   ```bash
   make build
   ```

2. **Install systemd units** (user-level):
   ```bash
   mkdir -p ~/.config/systemd/user
   # Render unit files with correct project directory paths
   PROJECT_DIR="$(pwd)"
   for unit in deploy/systemd/*.service; do
     sed "s#/opt/wrappers-go#${PROJECT_DIR}#g" "$unit" > ~/.config/systemd/user/$(basename "$unit")
   done
   systemctl --user daemon-reload
   systemctl --user enable wrapper-nvidia-python wrapper-nous wrapper-openrouter wrapper-model-registry wrapper-dashboard
   ```

3. **Configure environment files**:
   ```bash
   # Services read .env from their working directory (or WRAPPER_ENV_FILE)
   # install.sh bootstraps these from .env.example automatically
   # For manual setup:
   cp cmd/nvidia-python/.env.example cmd/nvidia-python/.env
   cp cmd/nous/.env.example cmd/nous/.env
   cp cmd/openrouter/.env.example cmd/openrouter/.env
   cp cmd/model-registry/.env.example cmd/model-registry/.env
   chmod 600 cmd/*/.env
   # Edit each .env with your API keys
   ```

4. **Start services**:
   ```bash
   systemctl --user start wrapper-nvidia-python wrapper-nous wrapper-openrouter wrapper-model-registry wrapper-dashboard
   ```

## Health & Readiness Checks

Each service exposes:

- `GET /health` — Liveness (public, unauthenticated)
- `GET /ready` — Readiness (requires auth, returns `ready: true/false`)
- `GET /version` — Version info

### Check Script

```bash
# Check a single service (project-dir is /opt/wrappers-go after install.sh substitution)
./bin/check_service_ready --base-url http://127.0.0.1:9101 --env-file /opt/wrappers-go/nvidia-python/.env

# Check model-registry (health only)
./bin/check_service_ready --base-url http://127.0.0.1:9200 --env-file /opt/wrappers-go/model-registry/.env --registry
```

### Expected Responses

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

## Logs

Logs are written to the service working directory (e.g., `/opt/wrappers-go/nvidia-python/`) and also to the systemd journal.

```bash
# Follow logs for a service
journalctl -u wrapper-nvidia-python -f

# View log file (per-service directory)
tail -f /opt/wrappers-go/nvidia-python/nvidia_py.log
```

## Upgrade Procedure

1. Build new binaries:
   ```bash
   make build
   ```

2. Run preflight checks:
   ```bash
   make gates
   ```

3. Deploy with install.sh (attempts all restarts, then reports):
   ```bash
   sudo ./install.sh
   ```

4. Verify all services healthy:
   ```bash
   ./install.sh --status
   ```

## Rollback

No automated rollback exists. Manual rollback procedure:

1. Stop services:
   ```bash
   systemctl --user stop wrapper-nvidia-python wrapper-nous wrapper-openrouter wrapper-model-registry wrapper-dashboard
   ```

2. Restore previous binaries from backup.

3. Restore `.env` files from backup (runtime/rollouts/<ts>/private/).

4. Start services:
   ```bash
   systemctl --user start wrapper-nvidia-python wrapper-nous wrapper-openrouter wrapper-model-registry wrapper-dashboard
   ```

5. Verify state databases are readable by both versions.

## Port Allocation

| Port | Service | Notes |
|---|---|---|
| 9100 | model-fetcher MCP | Unrelated, must not be touched |
| 9101 | nvidia-python | |
| 9102 | nous | |
| 9103 | openrouter | |
| 9104-9105 | Reserved (frozen) | blackbox, opencode |
| 9106 | dashboard | |
| 9200 | model-registry | Internal |

## Troubleshooting

### Service fails to start

1. Check logs: `journalctl -u wrapper-<name> -n 50`
2. Verify `.env` file exists and has correct permissions (600)
3. Check for port conflicts: `ss -ltnp | grep :9101`

### Health check returns "degraded"

- NVIDIA: No available keys (`available == 0`)
- Nous: No pool keys and OAuth token file not readable
- OpenRouter: No available keys

### Readiness check returns `ready: false`

- Service is healthy but not ready to serve traffic (e.g., no keys loaded)
- This is NORMAL — a healthy process with no keys is not ready

## Security

- All `.env` files must be mode 0600
- Services run as non-root user (the deploying user)
- systemd units use user-level systemd (no root required for runtime)
- API keys never logged (only 6-char prefix in metrics)

## Production Gates

Before any production deployment, run:

```bash
make gates
```

This executes 9 gates in order (fail-fast):

1. Runtime E2E
2. SDK Parse
3/4. Compatibility Layers
5. Full Matrix
5b. Hot-swap Acceptance
6. Soak (NFR)
7. Transparency
8. Unit Suite
9. Production Audit