#!/usr/bin/env bash
# Stop the local instance started by run-server.sh (leaving .acceptance evidence untouched)
set -euo pipefail
AB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.acceptance/agent-backup"
WORK_DIR="${AB_DIR}/instance"
for pidfile in "${WORK_DIR}/agent-a1.pid" "${WORK_DIR}/server.pid" "${WORK_DIR}/receiver.pid"; do
    [[ -f "${pidfile}" ]] || continue
    pid=$(cat "${pidfile}")
    kill "${pid}" 2>/dev/null && echo "stopped ${pidfile##*/} (${pid})" || true
    rm -f "${pidfile}"
done
