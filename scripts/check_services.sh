#!/usr/bin/env bash
# check_services.sh — verify the unified wrappers-go service is healthy

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(dirname "$SCRIPT_DIR")"

# Colors
RED='\033[0;31m'
GREEN='\033[0;32m'
NC='\033[0m'

log_info() { echo -e "${GREEN}[INFO]${NC} $*"; }
log_error() { echo -e "${RED}[ERROR]${NC} $*"; }

check_service() {
    local name="$1"
    local url="$2"
    local env_file="$3"
    local is_registry="$4"

    log_info "Checking $name at $url..."

    args=("--base-url" "$url" "--env-file" "$env_file")
    if [ "$is_registry" = "true" ]; then
        args+=("--registry")
    fi

    if "$PROJECT_DIR/bin/check-service-ready" "${args[@]}"; then
        log_info "✅ $name: HEALTHY"
        return 0
    else
        log_error "❌ $name: UNHEALTHY"
        return 1
    fi
}

main() {
    local failed=0

    echo "=== wrappers-go Unified Service Health Check ==="
    echo

    # Unified gateway (includes all providers, dashboard, registry)
    if ! check_service "wrappers-go" "http://127.0.0.1:9900" "${PROJECT_DIR}/.env" "false"; then
        failed=1
    fi

    echo
    if [ $failed -eq 0 ]; then
        log_info "Unified service healthy!"
        exit 0
    else
        log_error "Unified service failed health check"
        exit 1
    fi
}

main "$@"