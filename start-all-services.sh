#!/usr/bin/env bash
# start-all-services.sh — Start the unified wrappers-go service
# This script starts the single unified service on port 9900

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOG_DIR="${PROJECT_DIR}/logs"
DATA_DIR="${PROJECT_DIR}/data"

# Create directories
mkdir -p "${LOG_DIR}" "${DATA_DIR}"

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
export LISTEN_PORT="${LISTEN_PORT:-9900}"

# Model state databases
export MODEL_STATE_DB="${MODEL_STATE_DB:-${DATA_DIR}/model-state.db}"
export CATALOG_DB="${CATALOG_DB:-${DATA_DIR}/catalog.db}"
export METRICS_SNAPSHOT_FILE="${METRICS_SNAPSHOT_FILE:-${DATA_DIR}/metrics-snapshot.json}"
export MODEL_REGISTRY_DB="${MODEL_REGISTRY_DB:-${DATA_DIR}/registry-state.db}"

echo "========================================="
echo "Starting Wrappers-Go Unified Service"
echo "========================================="
echo "Project: ${PROJECT_DIR}"
echo "Logs: ${LOG_DIR}"
echo "Data: ${DATA_DIR}"
echo "Port: ${LISTEN_PORT}"
echo ""

# Start unified service
echo "Starting wrappers-go on port ${LISTEN_PORT}..."
cd "${PROJECT_DIR}"
nohup ./bin/wrappers-go > "${LOG_DIR}/wrappers-go.log" 2>&1 &
pid=$!
echo "  PID: ${pid}"
echo "${pid}" > "${LOG_DIR}/wrappers-go.pid"
sleep 3

echo ""
echo "Waiting for service to be ready..."
sleep 3

# Test health endpoint
echo ""
echo "Testing service health..."
echo ""

response=$(timeout 5 curl -s "http://127.0.0.1:${LISTEN_PORT}/health" 2>/dev/null || echo "FAILED")

if echo "${response}" | grep -q '"status":"ok"'; then
    echo "  wrappers-go: ✓ HEALTHY"
    echo ""
    echo "========================================="
    echo "✓ Unified service started successfully!"
    echo "========================================="
    echo ""
    echo "Service URL: http://127.0.0.1:${LISTEN_PORT}"
    echo ""
    echo "Endpoints:"
    echo "  Health:       http://127.0.0.1:${LISTEN_PORT}/health"
    echo "  Ready:        http://127.0.0.1:${LISTEN_PORT}/ready"
    echo "  Version:      http://127.0.0.1:${LISTEN_PORT}/version"
    echo "  Models:       http://127.0.0.1:${LISTEN_PORT}/v1/models"
    echo "  Dashboard:    http://127.0.0.1:${LISTEN_PORT}/"
    echo "  Dashboard API: http://127.0.0.1:${LISTEN_PORT}/api/status"
    echo "  Registry:     http://127.0.0.1:${LISTEN_PORT}/registry/"
    echo "  Metrics:      http://127.0.0.1:${LISTEN_PORT}/metrics"
    echo ""
    echo "Logs: ${LOG_DIR}/wrappers-go.log"
    echo "PID:  ${LOG_DIR}/wrappers-go.pid"
    echo ""
    echo "To stop the service: ./stop-all-services.sh"
    echo ""
else
    echo "  wrappers-go: ✗ FAILED"
    echo ""
    echo "========================================="
    echo "✗ Service failed to start"
    echo "========================================="
    echo "Check logs in ${LOG_DIR}/wrappers-go.log"
    exit 1
fi