#!/usr/bin/env bash
# stop-all-services.sh — Stop all wrappers-go production services

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOG_DIR="${PROJECT_DIR}/logs"

echo "========================================="
echo "Stopping Wrappers-Go Production Services"
echo "========================================="
echo ""

# Kill processes by PID files
for pid_file in "${LOG_DIR}"/*.pid; do
    if [ -f "${pid_file}" ]; then
        pid=$(cat "${pid_file}" 2>/dev/null || echo "")
        if [ -n "${pid}" ] && kill -0 "${pid}" 2>/dev/null; then
            service=$(basename "${pid_file}" .pid)
            echo "Stopping ${service} (PID: ${pid})..."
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
                echo "  Force killing ${service}..."
                kill -9 "${pid}" 2>/dev/null || true
            fi
        fi
        rm -f "${pid_file}"
    fi
done

# Also kill any remaining wrapper processes
pkill -f "bin/nvidia-python|bin/nous|bin/openrouter|bin/model-registry|bin/dashboard" 2>/dev/null || true

echo ""
echo "✓ All services stopped"
echo ""
