#!/usr/bin/env bash
# Dedicated to the downtime catch-up scenario: restarts only the server (keeps the DB/agents/webhook receiver and all artifacts).
# Usage: restart-server.sh [down-secs]
#   down-secs  downtime between the kill and the restart (default 0). Pass ~110 for the catch-up scenario,
#              so the configured daily@ due time lands inside the downtime window.
# After the server is back, agents re-register automatically via the existing reconnect loop; the JWT secret is unchanged so the probe token stays valid.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
WORK_DIR="${REPO_ROOT}/.acceptance/agent-backup/instance"
PORT=19998
DOWN_SECS="${1:-0}"

ADMIN_USER="${ADMIN_USERNAME:-admin}"
ADMIN_PASS="${ADMIN_PASSWORD:-e2e-strong-pass-1}"

OLD_PID="$(cat "${WORK_DIR}/server.pid")"
kill "${OLD_PID}"
echo "server ${OLD_PID} stopped，停机 ${DOWN_SECS}s"
sleep "${DOWN_SECS}"

ADMIN_USERNAME="${ADMIN_USER}" ADMIN_PASSWORD="${ADMIN_PASS}" \
    "${WORK_DIR}/bin/cockpit" server -config "${WORK_DIR}/cockpit.yaml" \
    >> "${WORK_DIR}/logs/server.log" 2>&1 &
NEW_PID=$!
echo "${NEW_PID}" > "${WORK_DIR}/server.pid"

for i in $(seq 1 30); do
    curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null 2>&1 && break
    if ! kill -0 "${NEW_PID}" 2>/dev/null; then
        echo "server 重启失败："; tail -n 30 "${WORK_DIR}/logs/server.log"; exit 1
    fi
    sleep 1
done
curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null || { echo "health 超时"; exit 1; }
echo "server 重启完成 (pid=${NEW_PID})"
