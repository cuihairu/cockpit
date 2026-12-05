#!/usr/bin/env bash
# Stop the local instances started by run-server.sh (leaves .acceptance evidence and test units untouched)
# a1 is a root process started by sudo: cui killing it directly hits EPERM, so fall back to sudo -n kill
set -euo pipefail
WORK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.acceptance/services/instance"
for pidfile in "${WORK_DIR}"/agent-a*.pid "${WORK_DIR}/server.pid"; do
    [[ -f "${pidfile}" ]] || continue
    pid=$(cat "${pidfile}")
    if kill "${pid}" 2>/dev/null || sudo -n kill "${pid}" 2>/dev/null; then
        echo "stopped ${pidfile##*/} (${pid})"
    fi
    rm -f "${pidfile}"
done
