#!/usr/bin/env bash
# test-services.sh — Test all wrappers-go services health endpoints

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Colors for output
GREEN='\033[0;32m'
RED='\033[0;31m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

test_endpoint() {
    local name="$1"
    local url="$2"
    local auth_header="$3"

    echo -n "Testing ${name}... "

    if [ -n "${auth_header}" ]; then
        response=$(timeout 5 curl -s -H "${auth_header}" "${url}" 2>/dev/null || echo "FAILED")
    else
        response=$(timeout 5 curl -s "${url}" 2>/dev/null || echo "FAILED")
    fi

    if echo "${response}" | grep -q '"status":"ok"'; then
        echo -e "${GREEN}OK${NC}"
        return 0
    elif echo "${response}" | grep -q '"ready":true'; then
        echo -e "${GREEN}OK${NC}"
        return 0
    elif echo "${response}" | grep -q '"status":"ok"'; then
        echo -e "${GREEN}OK${NC}"
        return 0
    elif echo "${response}" | grep -q '"ok":true'; then
        echo -e "${GREEN}OK${NC}"
        return 0
    else
        echo -e "${RED}FAILED${NC}"
        echo "  Response: ${response}"
        return 1
    fi
}

echo "========================================="
echo "Wrappers-Go Service Health Check"
echo "========================================="
echo ""

FAILED=0

# Test NVIDIA (port 9101)
test_endpoint "NVIDIA (9101)" "http://127.0.0.1:9101/health" "Authorization: Bearer test-client-token-123" || FAILED=$((FAILED + 1))

# Test Nous (port 9102)
test_endpoint "Nous (9102)" "http://127.0.0.1:9102/health" "Authorization: Bearer test-client-token-123" || FAILED=$((FAILED + 1))

# Test OpenRouter (port 9103)
test_endpoint "OpenRouter (9103)" "http://127.0.0.1:9103/health" "Authorization: Bearer test-client-token-123" || FAILED=$((FAILED + 1))

# Test Dashboard (port 9106)
test_endpoint "Dashboard (9106)" "http://127.0.0.1:9106/health" "" || FAILED=$((FAILED + 1))

# Test Model Registry (port 9200)
test_endpoint "Model Registry (9200)" "http://127.0.0.1:9200/health" "" || FAILED=$((FAILED + 1))

echo ""
echo "========================================="
if [ ${FAILED} -eq 0 ]; then
    echo -e "${GREEN}All services healthy!${NC}"
    exit 0
else
    echo -e "${RED}${FAILED} service(s) failed${NC}"
    exit 1
fi
