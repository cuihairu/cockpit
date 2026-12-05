#!/usr/bin/env bash
# Log acceptance: tear down the environment (the cockpit instance is cleaned up by stop-server.sh)
# The evidence directory .acceptance/logs/evidence/ is kept; clean it up manually after review
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
LG_DIR="${REPO_ROOT}/.acceptance/logs"

# T2 looping-log container (removed after its container logs are rolled up into the evidence)
if docker ps -a --format '{{.Names}}' 2>/dev/null | grep -q '^cockpit-acc-log$'; then
    docker logs cockpit-acc-log > "${LG_DIR}/evidence/container-teardown.log" 2>&1 || true
    docker rm -f cockpit-acc-log >/dev/null 2>&1 && echo "removed cockpit-acc-log" || true
fi

# T1/T3 system-domain transient units (--collect clears them on exit; this is the fallback when a probe aborted and left them behind)
sudo -n systemctl stop cockpit-acc-hf.service cockpit-acc-idle.service >/dev/null 2>&1 \
    && echo "stopped transient units" || true

# Stray journalctl -f / docker logs -f follower processes (fallback for an aborted probe)
pgrep -f "journalctl -f -n .*cockpit-acc" >/dev/null 2>&1 \
    && { pkill -f "journalctl -f -n .*cockpit-acc"; echo "killed stray journalctl -f"; } || true

echo "done（.acceptance/logs 下的证据文件保留，确认后手动清理）"
