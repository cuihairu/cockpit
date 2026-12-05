#!/usr/bin/env bash
# Stop the instance and receiver started by run-server.sh (leaves .acceptance evidence untouched)
set -euo pipefail
WORK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.acceptance/notify/instance"
for pidfile in "${WORK_DIR}/receiver.pid" "${WORK_DIR}/server.pid"; do
    [[ -f "${pidfile}" ]] || continue
    pid=$(cat "${pidfile}")
    kill "${pid}" 2>/dev/null && echo "stopped ${pidfile##*/} (${pid})" || true
    rm -f "${pidfile}"
done
