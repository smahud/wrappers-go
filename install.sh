#!/bin/bash
# wrappers-go Installation Script
# Installs all services: gateway, dashboard, model-registry

set -euo pipefail

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

# Default installation paths
INSTALL_DIR="${INSTALL_DIR:-/opt/wrappers-go}"
SERVICE_USER="${SERVICE_USER:-wrappers}"
DATA_DIR="${DATA_DIR:-/var/lib/wrappers-go}"
CONFIG_DIR="${CONFIG_DIR:-/etc/wrappers-go}"
LOG_DIR="${LOG_DIR:-/var/log/wrappers-go}"

# Binary names
GATEWAY_BIN="wrappers-go"
DASHBOARD_BIN="wrappers-dashboard"
REGISTRY_BIN="wrappers-model-registry"

# Systemd service files
SERVICES=(
    "wrappers-go.service"
    "wrappers-dashboard.service"
    "wrappers-model-registry.service"
)

log_info() {
    echo -e "${GREEN}[INFO]${NC} $1"
}

log_warn() {
    echo -e "${YELLOW}[WARN]${NC} $1"
}

log_error() {
    echo -e "${RED}[ERROR]${NC} $1"
}

check_root() {
    if [[ $EUID -ne 0 ]]; then
        log_error "This script must be run as root (use sudo)"
        exit 1
    fi
}

create_user() {
    if ! id "$SERVICE_USER" &>/dev/null; then
        log_info "Creating service user: $SERVICE_USER"
        useradd -r -s /bin/false -d "$DATA_DIR" "$SERVICE_USER"
    else
        log_info "Service user $SERVICE_USER already exists"
    fi
}

create_directories() {
    log_info "Creating directories..."
    mkdir -p "$INSTALL_DIR"
    mkdir -p "$DATA_DIR"
    mkdir -p "$CONFIG_DIR"
    mkdir -p "$LOG_DIR"
    mkdir -p /etc/systemd/system

    chown -R "$SERVICE_USER:$SERVICE_USER" "$DATA_DIR"
    chown -R "$SERVICE_USER:$SERVICE_USER" "$LOG_DIR"
    chmod 750 "$DATA_DIR"
    chmod 750 "$LOG_DIR"
}

install_binaries() {
    log_info "Installing binaries to $INSTALL_DIR..."

    # Build if binaries don't exist
    if [[ ! -f "./bin/$GATEWAY_BIN" ]] || [[ ! -f "./bin/$DASHBOARD_BIN" ]] || [[ ! -f "./bin/$REGISTRY_BIN" ]]; then
        log_info "Binaries not found, building..."
        make build-all
    fi

    cp "./bin/$GATEWAY_BIN" "$INSTALL_DIR/"
    cp "./bin/$DASHBOARD_BIN" "$INSTALL_DIR/"
    cp "./bin/$REGISTRY_BIN" "$INSTALL_DIR/"

    chmod 755 "$INSTALL_DIR/$GATEWAY_BIN"
    chmod 755 "$INSTALL_DIR/$DASHBOARD_BIN"
    chmod 755 "$INSTALL_DIR/$REGISTRY_BIN"
}

install_config() {
    log_info "Installing configuration template to $CONFIG_DIR..."
    cp .env.example "$CONFIG_DIR/.env.example"

    # Create production .env if it doesn't exist
    if [[ ! -f "$CONFIG_DIR/.env" ]]; then
        log_warn "Creating $CONFIG_DIR/.env from template - YOU MUST EDIT THIS FILE with your API keys!"
        cp .env.example "$CONFIG_DIR/.env"
        chmod 600 "$CONFIG_DIR/.env"
        chown "$SERVICE_USER:$SERVICE_USER" "$CONFIG_DIR/.env"
    else
        log_info "$CONFIG_DIR/.env already exists, skipping"
    fi
}

install_systemd() {
    log_info "Installing systemd service files..."

    for service in "${SERVICES[@]}"; do
        if [[ -f "deploy/systemd/$service" ]]; then
            cp "deploy/systemd/$service" /etc/systemd/system/
            log_info "Installed $service"
        else
            log_warn "Service file deploy/systemd/$service not found, skipping"
        fi
    done

    systemctl daemon-reload
}

enable_services() {
    log_info "Enabling services..."
    for service in "${SERVICES[@]}"; do
        systemctl enable "$service" 2>/dev/null || log_warn "Failed to enable $service"
    done
}

start_services() {
    log_info "Starting services..."
    for service in "${SERVICES[@]}"; do
        systemctl start "$service" 2>/dev/null || log_warn "Failed to start $service (check config first)"
    done
}

verify_installation() {
    log_info "Verifying installation..."

    # Check binaries
    for bin in "$GATEWAY_BIN" "$DASHBOARD_BIN" "$REGISTRY_BIN"; do
        if [[ -f "$INSTALL_DIR/$bin" ]]; then
            log_info "✓ $bin installed"
        else
            log_error "✗ $bin NOT found"
        fi
    done

    # Check config
    if [[ -f "$CONFIG_DIR/.env" ]]; then
        log_info "✓ Configuration file exists"
    else
        log_warn "⚠ Configuration file not found at $CONFIG_DIR/.env"
    fi

    # Check systemd
    for service in "${SERVICES[@]}"; do
        if systemctl is-enabled "$service" &>/dev/null; then
            log_info "✓ $service enabled"
        else
            log_warn "⚠ $service not enabled"
        fi
    done
}

print_next_steps() {
    echo
    echo "=========================================="
    echo "Installation Complete!"
    echo "=========================================="
    echo
    echo "Next steps:"
    echo "1. Edit $CONFIG_DIR/.env with your API keys:"
    echo "   - BEARER_TOKEN (required)"
    echo "   - NVIDIA_API_KEY_1 (if using NVIDIA)"
    echo "   - NOUS_API_KEY_1 (if using Nous)"
    echo "   - OPENROUTER_API_KEY_1 (if using OpenRouter)"
    echo
    echo "2. Start services:"
    echo "   systemctl start wrappers-go"
    echo "   systemctl start wrappers-dashboard"
    echo "   systemctl start wrappers-model-registry"
    echo
    echo "3. Check status:"
    echo "   systemctl status wrappers-go"
    echo "   curl http://localhost:9900/health"
    echo "   curl http://localhost:9106/health"
    echo "   curl http://localhost:9200/health"
    echo
    echo "4. View logs:"
    echo "   journalctl -u wrappers-go -f"
    echo "   journalctl -u wrappers-dashboard -f"
    echo "   journalctl -u wrappers-model-registry -f"
    echo
    echo "Configuration: $CONFIG_DIR/.env"
    echo "Data directory: $DATA_DIR"
    echo "Logs: $LOG_DIR / journalctl"
    echo "=========================================="
}

main() {
    log_info "Starting wrappers-go installation..."

    check_root
    create_user
    create_directories
    install_binaries
    install_config
    install_systemd
    enable_services

    log_info "Installation completed successfully!"
    verify_installation
    print_next_steps
}

# Run main if script is executed directly
if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "$@"
fi