#!/usr/bin/env bash
# Service management acceptance: tear down the environment (cockpit instances are cleaned by stop-server.sh)
# Full removal of the test unit: unmask residual links -> disable --now -> delete unit files in both locations ->
# daemon-reload; root agent artifact (drift-baseline-a1.json) removed with sudo
# Evidence dir .acceptance/services/evidence/ is kept; clean up manually once confirmed
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SV_DIR="${REPO_ROOT}/.acceptance/services"
UNIT=cockpit-acc-svc.service
GHOST=cockpit-acc-ghost.service
JLOG=cockpit-acc-jlog.service

# Test unit (mask residual links / enable symlink / unit files in both locations / the /etc override copy
# created by PUT / the dual locations and wants links of jlog)
sudo -n systemctl unmask "${UNIT}" >/dev/null 2>&1 || true
sudo -n systemctl disable --now "${UNIT}" >/dev/null 2>&1 || true
sudo -n systemctl stop "${UNIT}" "${JLOG}" >/dev/null 2>&1 || true
sudo -n rm -f "/usr/lib/systemd/system/${UNIT}" "/etc/systemd/system/${UNIT}" \
    "/etc/systemd/system/${GHOST}" \
    "/usr/lib/systemd/system/${JLOG}" "/etc/systemd/system/${JLOG}" \
    "/etc/systemd/system/multi-user.target.wants/${UNIT}" \
    "/etc/systemd/system/multi-user.target.wants/${JLOG}"
sudo -n systemctl daemon-reload

# root agent artifact
sudo -n rm -f "${SV_DIR}/drift-baseline-a1.json"

# Leftover acceptance instance processes (fallback for stale pid files; the root agent needs sudo pkill)
pkill -f "cockpit-agent start -server ws://127.0.0.1:19993" >/dev/null 2>&1 \
    && echo "killed stray agent" || true
sudo -n pkill -f "cockpit-agent start -server ws://127.0.0.1:19993" >/dev/null 2>&1 \
    && echo "killed stray root agent" || true

echo "done（.acceptance/services 下的证据文件保留，确认后手动清理）"
