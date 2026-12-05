#!/usr/bin/env bash
# Remote-control three-protocol acceptance: tear down the target containers (the cockpit instance is cleaned up by run-server.sh itself)
set -euo pipefail
for name in cockpit-acc-sshd cockpit-acc-vnc cockpit-acc-rdp cockpit-acc-guacd cockpit-acc-chrome; do
    docker rm -f "${name}" >/dev/null 2>&1 && echo "removed ${name}" || true
done
echo "done（.acceptance/guac 下的证据文件保留，确认后手动清理）"
