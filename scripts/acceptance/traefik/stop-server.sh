#!/usr/bin/env bash
# Stop the local instance started by run-server.sh (leaves .acceptance evidence untouched)
set -euo pipefail
WORK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.acceptance/traefik/instance"
for pidfile in "${WORK_DIR}/agent.pid" "${WORK_DIR}/server.pid"; do
    if [[ -f "${pidfile}" ]]; then
        pid=$(cat "${pidfile}")
        kill "${pid}" 2>/dev/null && echo "stopped ${pidfile##*/} (${pid})" || true
        rm -f "${pidfile}"
    fi
done
