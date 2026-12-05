#!/usr/bin/env bash
# Traefik backend hot-reload acceptance: tear down the environment (the cockpit instance is cleaned up by stop-server.sh)
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
TF_DIR="${REPO_ROOT}/.acceptance/traefik"

# Fold the Traefik log tail into evidence (the portion after the probe run)
if docker ps -a --format '{{.Names}}' 2>/dev/null | grep -q '^cockpit-acc-traefik$'; then
    docker logs cockpit-acc-traefik > "${TF_DIR}/evidence/traefik-teardown.log" 2>&1 || true
fi
docker rm -f cockpit-acc-traefik >/dev/null 2>&1 && echo "removed cockpit-acc-traefik" || true

# host upstream backends
for name in backend-a backend-b; do
    if [[ -f "${TF_DIR}/${name}.pid" ]]; then
        pid=$(cat "${TF_DIR}/${name}.pid")
        kill "${pid}" 2>/dev/null && echo "stopped ${name} (${pid})" || true
        rm -f "${TF_DIR}/${name}.pid"
    fi
done
echo "done（.acceptance/traefik 下的证据文件保留，确认后手动清理）"
