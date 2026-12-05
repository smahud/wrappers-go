#!/usr/bin/env bash
# restart_all.sh — restart the unified wrappers-go service via systemd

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

SERVICE="wrappers-go.service"

main() {
    log_info "Restarting unified wrappers-go service..."

    log_info "Stopping $SERVICE..."
    systemctl stop "$SERVICE" 2>&1 || log_warn "Stop failed for $SERVICE (may not be running)"

    log_info "Starting $SERVICE..."
    if systemctl start "$SERVICE"; then
        log_info "✅ $SERVICE started"
    else
        log_error "❌ $SERVICE failed to start"
        exit 1
    fi

    # Wait a moment for service to be ready
    log_info "Waiting for service to stabilize..."
    sleep 3

    # Verify
    log_info "Verifying service..."
    if "$PROJECT_DIR/scripts/check_services.sh"; then
        log_info "Unified service restarted successfully!"
    else
        log_error "Service failed verification"
        exit 1
    fi
}

main "$@"