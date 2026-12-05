#!/usr/bin/env bash
# stop-all-services.sh — Stop the unified wrappers-go service

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOG_DIR="${PROJECT_DIR}/logs"

echo "========================================="
echo "Stopping Wrappers-Go Unified Service"
echo "========================================="
echo ""

# Kill process by PID file
pid_file="${LOG_DIR}/wrappers-go.pid"
if [ -f "${pid_file}" ]; then
    pid=$(cat "${pid_file}" 2>/dev/null || echo "")
    if [ -n "${pid}" ] && kill -0 "${pid}" 2>/dev/null; then
        echo "Stopping wrappers-go (PID: ${pid})..."
        kill "${pid}" 2>/dev/null || true
        # Wait for graceful shutdown
        for i in {1..10}; do
            if ! kill -0 "${pid}" 2>/dev/null; then
                break
            fi
            sleep 1
        done
        # Force kill if still running
        if kill -0 "${pid}" 2>/dev/null; then
            echo "  Force killing wrappers-go..."
            kill -9 "${pid}" 2>/dev/null || true
        fi
    fi
    rm -f "${pid_file}"
fi

# Also kill any remaining wrappers-go processes
pkill -f "bin/wrappers-go" 2>/dev/null || true

echo ""
echo "✓ Unified service stopped"
echo ""