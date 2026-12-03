#!/usr/bin/env bash
# restart_all.sh — restart all wrappers-go services via systemd

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(dirname "$SCRIPT_DIR")"

# Colors
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

log_info() { echo -e "${GREEN}[INFO]${NC} $*"; }
log_warn() { echo -e "${YELLOW}[WARN]${NC} $*"; }
log_error() { echo -e "${RED}[ERROR]${NC} $*"; }

SERVICES=(
    "wrapper-model-registry.service"
    "wrapper-nvidia-python.service"
    "wrapper-nous.service"
    "wrapper-openrouter.service"
    "wrapper-dashboard.service"
)

main() {
    log_info "Restarting all wrappers-go services..."

    # Stop in reverse order (dashboard first, registry last)
    for ((i=${#SERVICES[@]}-1; i>=0; i--)); do
        svc="${SERVICES[i]}"
        log_info "Stopping $svc..."
        systemctl --user stop "$svc" 2>&1 || log_warn "Stop failed for $svc (may not be running)"
    done

    # Start in order (registry first, dashboard last)
    for svc in "${SERVICES[@]}"; do
        log_info "Starting $svc..."
        if systemctl --user start "$svc"; then
            log_info "✅ $svc started"
        else
            log_error "❌ $svc failed to start"
            exit 1
        fi
    done

    # Wait a moment for services to be ready
    log_info "Waiting for services to stabilize..."
    sleep 3

    # Verify
    log_info "Verifying services..."
    if "$PROJECT_DIR/scripts/check_services.sh"; then
        log_info "All services restarted successfully!"
    else
        log_error "Some services failed verification"
        exit 1
    fi
}

main "$@"
