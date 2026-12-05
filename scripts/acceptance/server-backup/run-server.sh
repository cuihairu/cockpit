#!/usr/bin/env bash
# Panel database backup acceptance: two local cockpit instances (server-only, no agent -- backups are
# a server-side-only pipeline):
#   a  :19995  retention_days=1 (sample proving tick-based daily cleanup)
#   b  :19996  retention_days=0 (0=forever sample)
# interval_hours/retention_days are PUT right after the probe starts (the 24h/7d defaults are too slow).
# The production tick is fixed at 1h (serverBackupLoop wakes once an hour), so scheduled artifacts appear at
# T+60min at the earliest -- the probe is responsible for polling and collecting evidence. Token TTL is 4h (probe takes ~65min total).
# Artifacts (.acceptance/server-backup/instance-{a,b}/): config/db/logs/token/pid
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SB_DIR="${REPO_ROOT}/.acceptance/server-backup"

ADMIN_USER="${ADMIN_USERNAME:-admin}"
ADMIN_PASS="${ADMIN_PASSWORD:-e2e-strong-pass-1}"

echo "== 构建二进制 =="
mkdir -p "${SB_DIR}/bin"
go build -o "${SB_DIR}/bin/cockpit" ./cmd/cockpit

for inst in a b; do
    case "${inst}" in
        a) PORT=19995 ;;
        b) PORT=19996 ;;
    esac
    INST_DIR="${SB_DIR}/instance-${inst}"
    mkdir -p "${INST_DIR}/data" "${INST_DIR}/logs"

    # Re-run normalization: wipe the previous round's DB and backup dir -- config Settings and the backup list all return
    # to a fresh baseline (the B0 assertion on the 24h/7d defaults depends on a clean DB)
    rm -rf "${INST_DIR}/data/server-backups"
    rm -f "${INST_DIR}/data/cockpit.db" "${INST_DIR}/data/cockpit.db-"*

    cat > "${INST_DIR}/cockpit.yaml" <<EOF
server:
  host: 127.0.0.1
  port: ${PORT}
database:
  path: ${INST_DIR}/data/cockpit.db
jwt:
  secret: sb-accept-jwt-secret
  expiration: 4h
EOF

    echo "== 启动实例 ${inst} (:${PORT}) =="
    ADMIN_USERNAME="${ADMIN_USER}" ADMIN_PASSWORD="${ADMIN_PASS}" \
        "${SB_DIR}/bin/cockpit" server -config "${INST_DIR}/cockpit.yaml" \
        > "${INST_DIR}/logs/server.log" 2>&1 &
    SERVER_PID=$!
    echo "${SERVER_PID}" > "${INST_DIR}/server.pid"

    for i in $(seq 1 30); do
        if curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null 2>&1; then break; fi
        if ! kill -0 "${SERVER_PID}" 2>/dev/null; then
            echo "server ${inst} 启动失败："; tail -n 30 "${INST_DIR}/logs/server.log"; exit 1
        fi
        sleep 1
    done
    curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null || { echo "health 超时 (${inst})"; exit 1; }

    TOKEN=""
    for i in $(seq 1 30); do
        TOKEN=$(curl -sf -X POST "http://127.0.0.1:${PORT}/api/auth/login" \
            -H 'Content-Type: application/json' \
            -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}" \
            | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' 2>/dev/null) || TOKEN=""
        [[ -n "${TOKEN}" ]] && break
        sleep 1
    done
    [[ -n "${TOKEN}" ]] || { echo "登录失败 (${inst})"; tail -n 20 "${INST_DIR}/logs/server.log"; exit 1; }
    echo "${TOKEN}" > "${INST_DIR}/token"
    echo "实例 ${inst} ready (pid=${SERVER_PID}, :${PORT})"
done

echo "== 双实例就绪：定时 tick 预计 T+60min 触发，探针轮询取证 =="
