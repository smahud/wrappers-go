#!/usr/bin/env bash
# start-all-services.sh — Start all wrappers-go production services
# This script starts all 5 production services with proper environment configuration

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOG_DIR="${PROJECT_DIR}/logs"
DATA_DIR="${PROJECT_DIR}/data"

# Create directories
mkdir -p "${LOG_DIR}" "${DATA_DIR}/model-registry" "${DATA_DIR}/nous" "${DATA_DIR}/openrouter"

# Load common environment from .env file
if [ -f "${PROJECT_DIR}/.env" ]; then
    set -a
    source "${PROJECT_DIR}/.env"
    set +a
fi

# Override with test values if not set (for development/testing)
export BEARER_TOKEN="${BEARER_TOKEN:-test-client-token-123}"
export ADMIN_TOKEN="${ADMIN_TOKEN:-admin-token-456}"
export OPENROUTER_MANAGEMENT_TOKEN="${OPENROUTER_MANAGEMENT_TOKEN:-mgmt-token-789}"
export MODEL_REGISTRY_ADMIN_TOKEN="${MODEL_REGISTRY_ADMIN_TOKEN:-${ADMIN_TOKEN}}"
export LISTEN_HOST="${LISTEN_HOST:-127.0.0.1}"

# Model state databases
export MODEL_STATE_DB="${MODEL_STATE_DB:-${DATA_DIR}/nous/model-state.db}"
export CATALOG_DB="${CATALOG_DB:-${DATA_DIR}/catalog.db}"
export METRICS_SNAPSHOT_FILE="${METRICS_SNAPSHOT_FILE:-${DATA_DIR}/metrics-snapshot.json}"
export MODEL_REGISTRY_DB="${MODEL_REGISTRY_DB:-${DATA_DIR}/model-registry/registry-state.db}"

echo "========================================="
echo "Starting Wrappers-Go Production Services"
echo "========================================="
echo "Project: ${PROJECT_DIR}"
echo "Logs: ${LOG_DIR}"
echo "Data: ${DATA_DIR}"
echo ""

# Function to start a service with inline environment variables
start_service() {
    local name="$1"
    local binary="$2"
    local port="$3"
    local log_file="${LOG_DIR}/${name}.log"
    local env_vars="$4"

    echo "Starting ${name} on port ${port}..."
    cd "${PROJECT_DIR}"
    if [ -n "${env_vars}" ]; then
        eval "${env_vars} ${binary} > \"${log_file}\" 2>&1 &"
    else
        eval "${binary} > \"${log_file}\" 2>&1 &"
    fi
    local pid=$!
    echo "  PID: ${pid}"
    echo "${pid}" > "${LOG_DIR}/${name}.pid"
    sleep 2
}

# Start Model Registry first (dependency for other services)
start_service "model-registry" "./bin/model-registry" "9200" \
    "MODEL_REGISTRY_DB=${MODEL_REGISTRY_DB} BEARER_TOKEN=${BEARER_TOKEN} ADMIN_TOKEN=${ADMIN_TOKEN} MODEL_REGISTRY_ADMIN_TOKEN=${MODEL_REGISTRY_ADMIN_TOKEN} LISTEN_PORT=9200"

# Start NVIDIA
start_service "nvidia" "./bin/nvidia-python" "9101" \
    "NVIDIA_API_KEY_1=${NVIDIA_API_KEY_1:-nvapi-test} NVIDIA_API_KEY_2=${NVIDIA_API_KEY_2:-} NVIDIA_API_KEY_3=${NVIDIA_API_KEY_3:-} NVIDIA_API_KEY_4=${NVIDIA_API_KEY_4:-} NVIDIA_API_KEY_5=${NVIDIA_API_KEY_5:-} BEARER_TOKEN=${BEARER_TOKEN} ADMIN_TOKEN=${ADMIN_TOKEN} LISTEN_PORT=9101"

# Start Nous
start_service "nous" "./bin/nous" "9102" \
    "NOUS_API_KEY_1=${NOUS_API_KEY_1:-sk-nous-test} NOUS_API_KEY_2=${NOUS_API_KEY_2:-} NOUS_API_KEY_3=${NOUS_API_KEY_3:-} NOUS_API_KEY_4=${NOUS_API_KEY_4:-} NOUS_API_KEY_5=${NOUS_API_KEY_5:-} MODEL_STATE_DB=${MODEL_STATE_DB} BEARER_TOKEN=${BEARER_TOKEN} ADMIN_TOKEN=${ADMIN_TOKEN} LISTEN_PORT=9102"

# Start OpenRouter
start_service "openrouter" "./bin/openrouter" "9103" \
    "OPENROUTER_API_KEY_1=${OPENROUTER_API_KEY_1:-sk-or-test} OPENROUTER_API_KEY_2=${OPENROUTER_API_KEY_2:-} OPENROUTER_API_KEY_3=${OPENROUTER_API_KEY_3:-} MODEL_STATE_DB=${MODEL_STATE_DB} BEARER_TOKEN=${BEARER_TOKEN} ADMIN_TOKEN=${ADMIN_TOKEN} OPENROUTER_MANAGEMENT_TOKEN=${OPENROUTER_MANAGEMENT_TOKEN} LISTEN_PORT=9103"

# Start Dashboard last (aggregates status from all services)
# Dashboard should not load any .env file (uses os.DevNull)
start_service "dashboard" "./bin/dashboard" "9106" \
    "WRAPPER_ENV_FILE=\"\" BEARER_TOKEN=${BEARER_TOKEN} ADMIN_TOKEN=${ADMIN_TOKEN} LISTEN_PORT=9106"

echo ""
echo "Waiting for services to be ready..."
sleep 5

# Test health endpoints
echo ""
echo "Testing service health..."
echo ""

test_health() {
    local name="$1"
    local url="$2"
    local auth="${3:-}"

    echo -n "  ${name}: "
    if [ -n "${auth}" ]; then
        response=$(timeout 5 curl -s -H "${auth}" "${url}" 2>/dev/null || echo "FAILED")
    else
        response=$(timeout 5 curl -s "${url}" 2>/dev/null || echo "FAILED")
    fi

    if echo "${response}" | grep -q '"status":"ok"'; then
        echo "✓ HEALTHY"
        return 0
    elif echo "${response}" | grep -q '"ready":true'; then
        echo "✓ HEALTHY"
        return 0
    elif echo "${response}" | grep -q '"ok":true'; then
        echo "✓ HEALTHY"
        return 0
    else
        echo "✗ FAILED"
        return 1
    fi
}

FAILED=0
test_health "NVIDIA (9101)" "http://127.0.0.1:9101/health" "Authorization: Bearer ${BEARER_TOKEN}" || FAILED=$((FAILED + 1))
test_health "Nous (9102)" "http://127.0.0.1:9102/health" "Authorization: Bearer ${BEARER_TOKEN}" || FAILED=$((FAILED + 1))
test_health "OpenRouter (9103)" "http://127.0.0.1:9103/health" "Authorization: Bearer ${BEARER_TOKEN}" || FAILED=$((FAILED + 1))
test_health "Dashboard (9106)" "http://127.0.0.1:9106/health" "" || FAILED=$((FAILED + 1))
test_health "Model Registry (9200)" "http://127.0.0.1:9200/health" "" || FAILED=$((FAILED + 1))

echo ""
if [ ${FAILED} -eq 0 ]; then
    echo "========================================="
    echo "✓ All services started successfully!"
    echo "========================================="
    echo ""
    echo "Service URLs:"
    echo "  NVIDIA:        http://127.0.0.1:9101"
    echo "  Nous:          http://127.0.0.1:9102"
    echo "  OpenRouter:    http://127.0.0.1:9103"
    echo "  Dashboard:     http://127.0.0.1:9106"
    echo "  Model Registry: http://127.0.0.1:9200"
    echo ""
    echo "Dashboard API Status: http://127.0.0.1:9106/api/status"
    echo "Dashboard UI:         http://127.0.0.1:9106/"
    echo ""
    echo "Logs: ${LOG_DIR}/"
    echo "PIDs: ${LOG_DIR}/*.pid"
    echo ""
    echo "To stop all services: ./stop-all-services.sh"
    echo ""
    echo "Services are running in the background. Press Ctrl+C to stop all services and exit."
    echo ""

    # Wait for signals to keep services running
    trap './stop-all-services.sh; exit 0' INT TERM
    wait
else
    echo "========================================="
    echo "✗ ${FAILED} service(s) failed to start"
    echo "========================================="
    echo "Check logs in ${LOG_DIR}/"
    exit 1
fi
