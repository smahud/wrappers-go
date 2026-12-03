#!/usr/bin/env bash
# hot_swap_keys.sh — safely rotate API keys for a service via atomic .env replace

set -euo pipefail

# Colors
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

log_info() { echo -e "${GREEN}[INFO]${NC} $*"; }
log_warn() { echo -e "${YELLOW}[WARN]${NC} $*"; }
log_error() { echo -e "${RED}[ERROR]${NC} $*"; }

usage() {
    cat <<EOF
Usage: $0 <service> <key_var> <new_key>

Services: nvidia-python, nous, openrouter
Key vars: NVIDIA_API_KEY_1, NOUS_API_KEY_1, OPENROUTER_API_KEY_1 (etc.)

Example:
  $0 nvidia-python NVIDIA_API_KEY_1 nvapi-newkey123
  $0 nous NOUS_API_KEY_1 nous_newkey456
  $0 openrouter OPENROUTER_API_KEY_1 sk-or-v1-newkey789

This script:
1. Reads current .env
2. Updates the specified key variable
3. Atomically replaces .env (triggers hot-swap)
4. Verifies the new key appears in /health live_keys
EOF
    exit 1
}

SERVICE="${1:-}"
KEY_VAR="${2:-}"
NEW_KEY="${3:-}"

if [ -z "$SERVICE" ] || [ -z "$KEY_VAR" ] || [ -z "$NEW_KEY" ]; then
    usage
fi

case "$SERVICE" in
    nvidia-python)
        ENV_FILE="/etc/wrappers-go/nvidia-python/.env"
        HEALTH_URL="http://127.0.0.1:9101/health"
        ;;
    nous)
        ENV_FILE="/etc/wrappers-go/nous/.env"
        HEALTH_URL="http://127.0.0.1:9102/health"
        ;;
    openrouter)
        ENV_FILE="/etc/wrappers-go/openrouter/.env"
        HEALTH_URL="http://127.0.0.1:9103/health"
        ;;
    *)
        log_error "Unknown service: $SERVICE"
        usage
        ;;
esac

if [ ! -f "$ENV_FILE" ]; then
    log_error "Env file not found: $ENV_FILE"
    exit 1
fi

# Check if key var exists in env file
if ! grep -q "^${KEY_VAR}=" "$ENV_FILE"; then
    log_warn "Key variable $KEY_VAR not found in $ENV_FILE, will be added"
fi

# Create new env file
TMP_ENV="$(mktemp)"
trap 'rm -f "$TMP_ENV"' EXIT

if grep -q "^${KEY_VAR}=" "$ENV_FILE"; then
    # Replace existing
    sed "s|^${KEY_VAR}=.*|${KEY_VAR}=${NEW_KEY}|" "$ENV_FILE" > "$TMP_ENV"
else
    # Append new
    cat "$ENV_FILE" > "$TMP_ENV"
    echo "${KEY_VAR}=${NEW_KEY}" >> "$TMP_ENV"
fi

# Atomic replace
log_info "Atomically replacing $ENV_FILE..."
mv "$TMP_ENV" "$ENV_FILE"
chmod 600 "$ENV_FILE"

log_info "Hot-swap triggered. Waiting for reload..."

# Wait for reload to propagate (up to 5s bound)
for i in {1..10}; do
    sleep 0.5
    if curl -sf "$HEALTH_URL" >/dev/null 2>&1; then
        log_info "Service responded, checking live_keys..."
        break
    fi
    if [ "$i" -eq 10 ]; then
        log_warn "Service not responding yet, continuing anyway"
    fi
done

# Verify new key appears (check for prefix in live_keys)
log_info "Verifying key rotation..."
LIVE_KEYS=$(curl -sf "$HEALTH_URL" | jq -r '.live_keys[]?' 2>/dev/null || echo "")

if echo "$LIVE_KEYS" | grep -q "${NEW_KEY:0:6}"; then
    log_info "✅ New key detected in live_keys (prefix: ${NEW_KEY:0:6}...)"
else
    log_warn "New key prefix not yet visible in live_keys (may still be propagating)"
    log_info "Current live_keys: $LIVE_KEYS"
fi

log_info "Hot-swap complete for $SERVICE ($KEY_VAR)"
