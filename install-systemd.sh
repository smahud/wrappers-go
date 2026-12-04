#!/usr/bin/env bash
# install-systemd.sh — Install wrappers-go services as systemd user services
# Run as the user who will run the services (not root)

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
USER_UNIT_DIR="${HOME}/.config/systemd/user"

echo "[install] Installing wrappers-go systemd user services..."
echo "[install] Project directory: ${PROJECT_DIR}"
echo "[install] User unit directory: ${USER_UNIT_DIR}"

mkdir -p "${USER_UNIT_DIR}"
mkdir -p "${PROJECT_DIR}/logs"
mkdir -p "${PROJECT_DIR}/data/model-registry"
mkdir -p "${PROJECT_DIR}/runtime"

# Copy and render service files
for unit in wrapper-nvidia-python.service wrapper-nous.service wrapper-openrouter.service wrapper-model-registry.service wrapper-dashboard.service wrappers-go.target; do
    src="${PROJECT_DIR}/deploy/systemd/${unit}"
    dst="${USER_UNIT_DIR}/${unit}"
    if [ -f "${src}" ]; then
        # Replace /opt/wrappers-go with actual project directory
        sed "s#/opt/wrappers-go#${PROJECT_DIR}#g" "${src}" > "${dst}"
        echo "[install] Installed ${unit}"
    else
        echo "[install] WARNING: ${src} not found"
    fi
done

# Reload systemd user daemon
systemctl --user daemon-reload
echo "[install] systemd user daemon reloaded"

# Enable all services
for unit in wrapper-nvidia-python.service wrapper-nous.service wrapper-openrouter.service wrapper-model-registry.service wrapper-dashboard.service; do
    systemctl --user enable "${unit}" 2>&1 || echo "[install] WARNING: failed to enable ${unit}"
done

# Enable the target
systemctl --user enable wrappers-go.target 2>&1 || echo "[install] WARNING: failed to enable wrappers-go.target"

echo "[install] All services enabled. To start them now, run:"
echo "  systemctl --user start wrappers-go.target"
echo ""
echo "[install] To check status:"
echo "  systemctl --user status wrappers-go.target"
echo ""
echo "[install] To view logs:"
echo "  journalctl --user -u wrapper-nvidia-python -f"
echo "  journalctl --user -u wrapper-nous -f"
echo "  journalctl --user -u wrapper-openrouter -f"
echo "  journalctl --user -u wrapper-model-registry -f"
echo "  journalctl --user -u wrapper-dashboard -f"
