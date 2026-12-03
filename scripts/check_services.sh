#!/usr/bin/env bash
# check_services.sh — verify all wrappers-go services are healthy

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

    echo "=== wrappers-go Service Health Check ==="
    echo

    # Model registry (check first as dependency)
    if ! check_service "model-registry" "http://127.0.0.1:9200" "/etc/wrappers-go/model-registry/.env" "true"; then
        failed=1
    fi

    # NVIDIA
    if ! check_service "nvidia-python" "http://127.0.0.1:9101" "/etc/wrappers-go/nvidia-python/.env" "false"; then
        failed=1
    fi

    # Nous
    if ! check_service "nous" "http://127.0.0.1:9102" "/etc/wrappers-go/nous/.env" "false"; then
        failed=1
    fi

    # OpenRouter
    if ! check_service "openrouter" "http://127.0.0.1:9103" "/etc/wrappers-go/openrouter/.env" "false"; then
        failed=1
    fi

    # Dashboard
    if ! check_service "dashboard" "http://127.0.0.1:9106" "/etc/wrappers-go/dashboard/.env" "false"; then
        failed=1
    fi

    echo
    if [ $failed -eq 0 ]; then
        log_info "All services healthy!"
        exit 0
    else
        log_error "Some services failed health check"
        exit 1
    fi
}

main "$@"
