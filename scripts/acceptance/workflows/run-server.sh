#!/usr/bin/env bash
# Workflow orchestration acceptance: local cockpit instance (port 20010, two online agents):
#   a1 workflows-acc-a1  online execution target (success chain / fail-stop / retry / cancel scenarios)
#   a2 workflows-acc-a2  second online target (W10 multi-target fan-out)
#   offline samples use a ghost id that never registered (workflows-acc-ghost) -- absent from the registry means
#   503, the same registry.Get branch as "was online then went offline" (noted with the same rationale as the jobs probe)
# Artifacts (.acceptance/workflows/instance/): binaries/config/db/logs/token/each pid
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
WF_DIR="${REPO_ROOT}/.acceptance/workflows"
WORK_DIR="${WF_DIR}/instance"
PORT=20010
A1_ID=workflows-acc-a1
A2_ID=workflows-acc-a2

ADMIN_USER="${ADMIN_USERNAME:-admin}"
ADMIN_PASS="${ADMIN_PASSWORD:-e2e-strong-pass-1}"

mkdir -p "${WORK_DIR}"/{data,bin,logs}

# Re-run normalization: wipe the previous round's instance DB -- this round's assertion baseline is an empty ledger
# (W2 run-ledger-has-exactly-N compares by count), stale Workflow/Job rows would pollute it; users and roles are rebuilt from start env
rm -f "${WORK_DIR}/data/cockpit.db" "${WORK_DIR}/data/cockpit.db-"*

cat > "${WORK_DIR}/cockpit.yaml" <<EOF
server:
  host: 127.0.0.1
  port: ${PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: workflows-accept-jwt-secret
  expiration: 2h
EOF

echo "== 构建二进制 =="
go build -o "${WORK_DIR}/bin/" ./cmd/cockpit ./cmd/cockpit-agent

echo "== 启动 server =="
ADMIN_USERNAME="${ADMIN_USER}" ADMIN_PASSWORD="${ADMIN_PASS}" \
    "${WORK_DIR}/bin/cockpit" server -config "${WORK_DIR}/cockpit.yaml" \
    > "${WORK_DIR}/logs/server.log" 2>&1 &
SERVER_PID=$!
echo "${SERVER_PID}" > "${WORK_DIR}/server.pid"

for i in $(seq 1 30); do
    if curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null 2>&1; then break; fi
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

echo "== 启动 agent（${A2_ID}）=="
"${WORK_DIR}/bin/cockpit-agent" start -server "ws://127.0.0.1:${PORT}/ws" -id "${A2_ID}" \
    > "${WORK_DIR}/logs/agent-a2.log" 2>&1 &
echo $! > "${WORK_DIR}/agent-a2.pid"

# Wait for agent registration + login to fetch a token
TOKEN=""
for i in $(seq 1 60); do
    TOKEN=$(curl -sf -X POST "http://127.0.0.1:${PORT}/api/auth/login" \
        -H 'Content-Type: application/json' \
        -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}" \
        | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' 2>/dev/null) || TOKEN=""
    if [[ -n "${TOKEN}" ]]; then
        ONLINE=$(curl -sf "http://127.0.0.1:${PORT}/api/agents" -H "Authorization: Bearer ${TOKEN}" \
            | python3 -c 'import json,sys; d=json.load(sys.stdin); a=d.get("agents",d) if isinstance(d,dict) else d; print(sum(1 for x in a if x.get("status")=="online"))' 2>/dev/null) || ONLINE=0
        [[ "${ONLINE}" == "2" ]] && break
    fi
    sleep 1
done
[[ -n "${TOKEN}" ]] || { echo "登录失败"; tail -n 20 "${WORK_DIR}/logs/server.log"; exit 1; }
[[ "${ONLINE}" == "2" ]] || {
    echo "agent 未注册在线（需 2 台）——检查 agent 日志："
    tail -n 5 "${WORK_DIR}/logs/agent-a1.log" "${WORK_DIR}/logs/agent-a2.log"; exit 1
}
echo "${TOKEN}" > "${WORK_DIR}/token"
echo "agent ${A1_ID}/${A2_ID} 在线，token 已存 ${WORK_DIR}/token"
