#!/usr/bin/env bash
# decommission-old-wrapper.sh — idempotent cleanup of legacy /root/wrapper services.
#
# This script:
#   1. Stops, disables, and masks old system-level wrapper units
#   2. Removes legacy user-level drop-ins pointing to /root/wrapper
#   3. Disables user-level wrapper units
#   4. Removes stale root crontab entry for model_fetcher
#   5. Does NOT modify anything inside /root/wrapper (read-only)
#
# Safe to run multiple times.

set -euo pipefail

log() { printf '[decommission] %s\n' "$*"; }
warn() { printf '[decommission][WARN] %s\n' "$*" >&2; }

# Old system-level units to stop/disable/mask
OLD_SYSTEM_UNITS=(
    "wrapper-gateway.service"
    "wrapper-dashboard.service"
    "wrapper-model-registry.service"
    "wrapper-nous.service"
    "wrapper-nvidia-python.service"
    "wrapper-openrouter.service"
    "wrapper-blackbox.service"
    "wrapper-coarena.service"
    "wrapper-opencode.service"
    "wrapper-model-fetcher-mcp.service"
)

# Old user-level units to disable (if they exist)
OLD_USER_UNITS=(
    "wrapper-gateway.service"
    "wrapper-dashboard.service"
    "wrapper-model-registry.service"
    "wrapper-nous.service"
    "wrapper-nvidia-python.service"
    "wrapper-openrouter.service"
    "openrouter.service"  # legacy standalone
)

# Drop-in files to remove
DROPINS=(
    "/root/.config/systemd/user/wrapper-gateway.service.d/40-local-wrapper-release.conf"
    "/root/.config/systemd/user/wrapper-dashboard.service.d/40-local-wrapper-release.conf"
    "/root/.config/systemd/user/wrapper-model-registry.service.d/40-local-wrapper-release.conf"
    "/root/.config/systemd/user/wrapper-nous.service.d/40-local-wrapper-release.conf"
    "/root/.config/systemd/user/wrapper-nvidia-python.service.d/40-local-wrapper-release.conf"
    "/root/.config/systemd/user/wrapper-openrouter.service.d/40-local-wrapper-release.conf"
)

# Stop and disable system units
for unit in "${OLD_SYSTEM_UNITS[@]}"; do
    if systemctl is-active "$unit" >/dev/null 2>&1; then
        log "stopping $unit"
        systemctl stop "$unit" || warn "failed to stop $unit"
    fi
    if systemctl is-enabled "$unit" >/dev/null 2>&1; then
        log "disabling $unit"
        systemctl disable "$unit" || warn "failed to disable $unit"
    fi
    # Mask to prevent accidental re-enablement
    if systemctl list-unit-files "$unit" | grep -q "^\s*$unit"; then
        log "masking $unit"
        systemctl mask "$unit" 2>/dev/null || warn "failed to mask $unit (may not exist)"
    fi
done

# Remove drop-in files
for dropin in "${DROPINS[@]}"; do
    if [ -f "$dropin" ]; then
        log "removing drop-in $dropin"
        rm -f "$dropin"
        # Remove empty parent directory
        rmdir "$(dirname "$dropin")" 2>/dev/null || true
    fi
done

# Disable user-level units
if [ -n "${XDG_RUNTIME_DIR:-}" ] && [ -S "${XDG_RUNTIME_DIR}/bus" ]; then
    for unit in "${OLD_USER_UNITS[@]}"; do
        if systemctl --user is-enabled "$unit" >/dev/null 2>&1; then
            log "disabling user unit $unit"
            systemctl --user disable "$unit" 2>/dev/null || warn "failed to disable user unit $unit"
        fi
    done
    systemctl --user daemon-reload 2>/dev/null || true
else
    warn "user systemd bus not available (XDG_RUNTIME_DIR=$XDG_RUNTIME_DIR); skipping user units"
fi

# Remove stale root crontab entry for /root/wrapper/model_fetcher/cron_refresh.sh
if crontab -l 2>/dev/null | grep -q '/root/wrapper/model_fetcher/cron_refresh.sh'; then
    log "removing stale crontab entry for model_fetcher cron_refresh.sh"
    crontab -l 2>/dev/null | grep -v '/root/wrapper/model_fetcher/cron_refresh.sh' | crontab -
else
    log "no stale model_fetcher crontab entry found"
fi

# Reload systemd daemon
systemctl daemon-reload
log "systemd daemon-reload OK"

log "decommission complete — old wrapper services disabled/masked"
log "NOTE: /root/wrapper directory is untouched (read-only reference)"