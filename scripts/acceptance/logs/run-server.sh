#!/usr/bin/env bash
# Logs acceptance: local cockpit instance (same approach as scripts/e2e-smoke.sh, port 19992).
#   - server + 3 agents:
#       a1 with the full PATH (logs capability present, systemd/docker queries all succeed)
#       a2 with an empty PATH (no logs capability -> federated search no-logs attribution sample)
#       a4 with journalctl shadowed by a failing shim (capability present, query fails -> degraded sample)
#     The capability difference between a2/a4 is exactly the input facet federated search filters on (D12 target = online and
#     carrying the logs capability); a restricted PATH only works because the agent does no unconditional exec at startup
#     (every detector does LookPath/file guards first), already verified on the implementation side
#   - COCKPIT_DRIFT_BASELINE moved out of /var/lib/cockpit (this acceptance runs as a regular user)
# Artifacts (.acceptance/logs/instance/): binaries/config/db/logs/token/per-process pids
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
LG_DIR="${REPO_ROOT}/.acceptance/logs"
WORK_DIR="${LG_DIR}/instance"
PORT=19992
A1_ID=logs-acc-a1
A2_ID=logs-acc-a2
A4_ID=logs-acc-a4

ADMIN_USER="${ADMIN_USERNAME:-admin}"
ADMIN_PASS="${ADMIN_PASSWORD:-e2e-strong-pass-1}"

mkdir -p "${WORK_DIR}"/{data,bin,logs}

cat > "${WORK_DIR}/cockpit.yaml" <<EOF
server:
  host: 127.0.0.1
  port: ${PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: logs-accept-jwt-secret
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
        echo "server 启动失败："; tail -30 "${WORK_DIR}/logs/server.log"; exit 1
    fi
    sleep 1
done
curl -sf "http://127.0.0.1:${PORT}/health" >/dev/null || { echo "health 超时"; exit 1; }
echo "server ready (pid=${SERVER_PID}, :${PORT})"

echo "== 启动 agent ×3 =="
# a1: full PATH (real systemd + docker queries)
COCKPIT_DRIFT_BASELINE="${LG_DIR}/drift-baseline-a1.json" \
"${WORK_DIR}/bin/cockpit-agent" start -server "ws://127.0.0.1:${PORT}/ws" -id "${A1_ID}" \
    > "${WORK_DIR}/logs/agent-a1.log" 2>&1 &
echo $! > "${WORK_DIR}/agent-a1.pid"

# a2: PATH contains only an empty dir -> all LookPath calls fail -> no logs capability
# (the agent starts via absolute path; PATH only affects probing, not its own operation)
PATH="${LG_DIR}/fakebin-empty" \
COCKPIT_DRIFT_BASELINE="${LG_DIR}/drift-baseline-a2.json" \
"${WORK_DIR}/bin/cockpit-agent" start -server "ws://127.0.0.1:${PORT}/ws" -id "${A2_ID}" \
    > "${WORK_DIR}/logs/agent-a2.log" 2>&1 &
echo $! > "${WORK_DIR}/agent-a2.pid"

# a4: journalctl shadowed by a shim (other commands fine) -> has the logs capability,
# but systemd queries fail -> single-host degraded sample for federated search
PATH="${LG_DIR}/fakebin-journalctl-fail:${PATH}" \
COCKPIT_DRIFT_BASELINE="${LG_DIR}/drift-baseline-a4.json" \
"${WORK_DIR}/bin/cockpit-agent" start -server "ws://127.0.0.1:${PORT}/ws" -id "${A4_ID}" \
    > "${WORK_DIR}/logs/agent-a4.log" 2>&1 &
echo $! > "${WORK_DIR}/agent-a4.pid"

# Wait for all 3 agents to register + log in to get a token
TOKEN=""
for i in $(seq 1 60); do
    TOKEN=$(curl -sf -X POST "http://127.0.0.1:${PORT}/api/auth/login" \
        -H 'Content-Type: application/json' \
        -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}" \
        | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' 2>/dev/null) || TOKEN=""
    if [[ -n "${TOKEN}" ]]; then
        COUNT=$(curl -sf "http://127.0.0.1:${PORT}/api/agents" -H "Authorization: Bearer ${TOKEN}" \
            | python3 -c 'import json,sys; d=json.load(sys.stdin); print(len(d.get("agents", d)) if isinstance(d, dict) else len(d))' 2>/dev/null) || COUNT=0
        [[ "${COUNT}" == "3" ]] && break
    fi
    sleep 1
done
[[ -n "${TOKEN}" ]] || { echo "登录失败"; tail -20 "${WORK_DIR}/logs/server.log"; exit 1; }
[[ "${COUNT}" == "3" ]] || {
    echo "agent 注册不全（${COUNT}/3）——检查各 agent 日志："
    tail -5 "${WORK_DIR}/logs/agent-a1.log" "${WORK_DIR}/logs/agent-a2.log" "${WORK_DIR}/logs/agent-a4.log"
    exit 1
}
echo "${TOKEN}" > "${WORK_DIR}/token"
echo "3 agents 在线（/api/agents=${COUNT}），token 已存 ${WORK_DIR}/token"
