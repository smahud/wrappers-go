#!/usr/bin/env bash
# install.sh — canonical installer for the wrappers-go unified service.
#
# Installs the single unified wrappers-go service (port 9900) which replaces
# all previous per-provider services (nvidia-python, nous, openrouter),
# the dashboard (port 9106), and the model-registry (port 9200).
#
# Usage:
#   sudo ./install.sh              # install the unified service
#   sudo ./install.sh --status     # show service status
#   sudo ./install.sh --no-restart # copy units/install deps only
#   sudo ./install.sh --skip-deps  # skip go mod download

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MODE="install"
SKIP_DEPS=false

while [ $# -gt 0 ]; do
  case "$1" in
    --status|status) MODE="status"; shift ;;
    --no-restart) MODE="no-restart"; shift ;;
    --skip-deps) SKIP_DEPS=true; shift ;;
    *) echo "[install][ERROR] unknown argument: $1" >&2; exit 1 ;;
  esac
done

log() { printf '[install] %s\n' "$*"; }
fail() { printf '[install][ERROR] %s\n' "$*" >&2; exit 1; }

# Validate scope via wrapper-scope before any systemd action
WRAPPER_SCOPE_BIN="${PROJECT_DIR}/bin/wrapper-scope"
if [ ! -x "$WRAPPER_SCOPE_BIN" ]; then
    log "Building wrapper-scope binary..."
    (cd "$PROJECT_DIR" && GOCACHE=$TMPDIR/gocache go build -o "$WRAPPER_SCOPE_BIN" ./cmd/wrapper-scope) || fail "failed to build wrapper-scope"
fi

# Check that only the unified service is in production scope
SCOPE_OUTPUT="$("$WRAPPER_SCOPE_BIN" --repo-dir "$PROJECT_DIR" --format install)" || fail "wrapper-scope validation failed"
log "Scope validation: $SCOPE_OUTPUT"

if [ "$MODE" = "status" ]; then
    log "status wrappers-go.service"
    systemctl is-active wrappers-go.service 2>&1 || true
    systemctl is-enabled wrappers-go.service 2>&1 || true
    systemctl show wrappers-go.service -p MainPID,NRestarts,ActiveState,SubState --no-pager 2>&1 || true
    exit 0
fi

# System-level systemd (not user-level) for the unified service
UNIT_SRC="${PROJECT_DIR}/deploy/systemd/wrappers-go.service"
UNIT_DST="/etc/systemd/system/wrappers-go.service"
[ -f "$UNIT_SRC" ] || fail "missing systemd unit: $UNIT_SRC"

# Download Go module dependencies
if [ "$SKIP_DEPS" = false ]; then
    log "Downloading Go module dependencies..."
    (cd "${PROJECT_DIR}" && GOCACHE=${TMPDIR:-/tmp}/gocache go mod download) || fail "go mod download failed"
    log "Go module dependencies downloaded"
fi

# Build all binaries
log "Building binaries..."
(cd "${PROJECT_DIR}" && GOCACHE=${TMPDIR:-/tmp}/gocache make build) || fail "make build failed"
log "Binaries built"

# Render and install systemd unit
rendered_unit="$(mktemp)"
case "$PROJECT_DIR" in
  *'#'*) fail "PROJECT_DIR must not contain '#': $PROJECT_DIR" ;;
esac
escaped_project="${PROJECT_DIR//&/\\&}"
sed "s#/opt/wrappers-go#${escaped_project}#g" "$UNIT_SRC" > "$rendered_unit"
install -m 0644 "$rendered_unit" "$UNIT_DST"
rm -f "$rendered_unit"
log "installed ${UNIT_SRC} -> ${UNIT_DST} (${PROJECT_DIR})"

# Bootstrap .env from .env.example if missing
if [ ! -f "${PROJECT_DIR}/.env" ]; then
    if [ -f "${PROJECT_DIR}/.env.example" ]; then
        log "WARN: .env missing — copying from .env.example (edit credentials before runtime)"
        cp "${PROJECT_DIR}/.env.example" "${PROJECT_DIR}/.env"
        chmod 600 "${PROJECT_DIR}/.env"
    else
        log "WARN: .env missing and no .env.example available — service may fail to boot"
    fi
fi

if [ -f "${PROJECT_DIR}/.env" ]; then
    chmod 600 "${PROJECT_DIR}/.env"
fi

systemctl daemon-reload
log "systemd daemon-reload OK"

if [ "$MODE" = "no-restart" ]; then
    log "skipping restart (--no-restart)"
    exit 0
fi

# Enable and start the unified service
log "enabling wrappers-go.service"
systemctl enable wrappers-go.service 2>&1 || fail "enable failed"

log "restarting wrappers-go.service"
systemctl reset-failed wrappers-go.service 2>&1 || true
if ! systemctl restart wrappers-go.service; then
    fail "wrappers-go restart failed"
fi

# Wait for service to be ready
sleep 3
PROBE_ARGS=(--base-url "http://127.0.0.1:9900" --env-file "${PROJECT_DIR}/.env")
if "${PROJECT_DIR}/bin/check-service-ready" "${PROBE_ARGS[@]}"; then
    log "✅ wrappers-go ready"
else
    fail "❌ wrappers-go health/readiness failed — unhealthy after restart"
fi

log "install complete"