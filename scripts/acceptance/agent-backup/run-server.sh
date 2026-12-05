#!/usr/bin/env bash
# Agent file backup acceptance: local cockpit instance (port 19998, one online agent) + webhook
# receiver (:9701, receives backup.failed failure notifications):
#   abk-acc-a1   backup execution target (the full archive/restore/download chain on the local agent)
# Artifacts (.acceptance/agent-backup/instance/): binaries/config/db/logs/token/per-agent pids
# Rerun normalization: clear the previous round's DB and received-packet records (schedule/run history assertions all take this round as the baseline).
# The stopped-server follow-up scenario is covered by restart-server.sh, which restarts only the server (keeping DB/agent/receiver).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
AB_DIR="${REPO_ROOT}/.acceptance/agent-backup"
WORK_DIR="${AB_DIR}/instance"
PORT=19998
RECEIVER_PORT=9701
SECRET="abk-accept-secret"
A1_ID=abk-acc-a1

ADMIN_USER="${ADMIN_USERNAME:-admin}"
ADMIN_PASS="${ADMIN_PASSWORD:-e2e-strong-pass-1}"

mkdir -p "${WORK_DIR}"/{data,bin,logs}

# Rerun normalization: clear the previous instance's DB — history/schedule assertions take this round as the baseline; the receiver's received-packet records likewise
rm -f "${WORK_DIR}/data/cockpit.db" "${WORK_DIR}/data/cockpit.db-"*
rm -f "${AB_DIR}/evidence/webhooks.jsonl"

cat > "${WORK_DIR}/cockpit.yaml" <<EOF
server:
  host: 127.0.0.1
  port: ${PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: abk-accept-jwt-secret
  expiration: 4h
notification:
  enabled: true
  webhook:
    - url: http://127.0.0.1:${RECEIVER_PORT}/hook
      secret: ${SECRET}
  events:
    backup.failed:
      type: backup.failed   # 白名单按 EventConfig.Type 字段匹配（service.IsEventEnabled）
      enabled: true
EOF

echo "== 启动 webhook 接收器 (:${RECEIVER_PORT}) =="
python3 "${REPO_ROOT}/scripts/acceptance/webhook_receiver.py" \
    "${SECRET}" "${AB_DIR}/evidence/webhooks.jsonl" "${RECEIVER_PORT}" \
    > "${WORK_DIR}/logs/receiver.log" 2>&1 &
echo $! > "${WORK_DIR}/receiver.pid"
sleep 1
if ! kill -0 "$(cat "${WORK_DIR}/receiver.pid")" 2>/dev/null; then
    echo "接收器启动失败："; cat "${WORK_DIR}/logs/receiver.log"; exit 1
fi
curl -sf -o /dev/null -X POST "http://127.0.0.1:${RECEIVER_PORT}/hook" \
    -H "X-Cockpit-Secret: ${SECRET}" -d 'ping' \
    || { echo "接收器健康检查失败"; exit 1; }
# The health-probe packet does not count as delivery evidence
rm -f "${AB_DIR}/evidence/webhooks.jsonl"
echo "接收器 ready (pid=$(cat "${WORK_DIR}/receiver.pid"))"

echo "== 构建二进制 =="
go build -o "${WORK_DIR}/bin/" ./cmd/cockpit ./cmd/cockpit-agent

echo "== 启动 server =="
ADMIN_USERNAME="${ADMIN_USER}" ADMIN_PASSWORD="${ADMIN_PASS}" \
    "${WORK_DIR}/bin/cockpit" server -config "${WORK_DIR}/cockpit.yaml" \
    > "${WORK_DIR}/logs/server.log" 2>&1 &
SERVER_PID=$!
echo "${SERVER_PID}" > "${WORK_DIR}/server.pid"

for i in $(seq 1 30); do
    curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null 2>&1 && break
    if ! kill -0 "${SERVER_PID}" 2>/dev/null; then
        echo "server 启动失败："; tail -n 30 "${WORK_DIR}/logs/server.log"; exit 1
    fi
    sleep 1
done
curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null || { echo "health 超时"; exit 1; }
echo "server ready (pid=${SERVER_PID}, :${PORT})"

echo "== 启动 agent（${A1_ID}）=="
"${WORK_DIR}/bin/cockpit-agent" start -server "ws://127.0.0.1:${PORT}/ws" -id "${A1_ID}" \
    > "${WORK_DIR}/logs/agent-a1.log" 2>&1 &
echo $! > "${WORK_DIR}/agent-a1.pid"

TOKEN=""
for i in $(seq 1 60); do
    TOKEN=$(curl -sf -X POST "http://127.0.0.1:${PORT}/api/auth/login" \
        -H 'Content-Type: application/json' \
        -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}" \
        | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' 2>/dev/null) || TOKEN=""
    if [[ -n "${TOKEN}" ]]; then
        ONLINE=$(curl -sf "http://127.0.0.1:${PORT}/api/agents" -H "Authorization: Bearer ${TOKEN}" \
            | python3 -c 'import json,sys; d=json.load(sys.stdin); a=d.get("agents",d) if isinstance(d,dict) else d; print(sum(1 for x in a if x.get("status")=="online"))' 2>/dev/null) || ONLINE=0
        [[ "${ONLINE}" == "1" ]] && break
    fi
    sleep 1
done
[[ -n "${TOKEN}" ]] || { echo "登录失败"; tail -n 20 "${WORK_DIR}/logs/server.log"; exit 1; }
[[ "${ONLINE}" == "1" ]] || {
    echo "agent 未注册在线——检查 agent 日志："; tail -n 20 "${WORK_DIR}/logs/agent-a1.log"; exit 1
}
echo "${TOKEN}" > "${WORK_DIR}/token"
echo "agent ${A1_ID} 在线，token 已存 ${WORK_DIR}/token"
