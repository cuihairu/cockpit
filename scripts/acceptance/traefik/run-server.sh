#!/usr/bin/env bash
# Traefik backend hot-reload acceptance: local cockpit instance (same approach as scripts/e2e-smoke.sh).
#   - server + agent start locally (port 19991, avoiding the 19990 the guac acceptance usually uses)
#   - the agent points COCKPIT_TRAEFIK_DIR at the host dynamic directory (setup-env.sh already mounts it
#     into the Traefik container) -- this is exactly the D12 production shape of "containerized host, directory as source of truth"
#   - COCKPIT_DRIFT_BASELINE moved out of /var/lib/cockpit (this acceptance runs as a regular user,
#     touching no system dirs; used for the drift four-state verification)
# Artifacts (.acceptance/traefik/instance/): binaries/config/db/logs/token
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
TF_DIR="${REPO_ROOT}/.acceptance/traefik"
WORK_DIR="${TF_DIR}/instance"
DYN_DIR="${TF_DIR}/dynamic"
PORT=19991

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
  secret: traefik-accept-jwt-secret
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

echo "== 启动 agent（traefik 能力经目录探测）=="
COCKPIT_TRAEFIK_DIR="${DYN_DIR}" \
COCKPIT_DRIFT_BASELINE="${TF_DIR}/drift-baseline.json" \
"${WORK_DIR}/bin/cockpit-agent" start -server "ws://127.0.0.1:${PORT}/ws" -id traefik-acc-agent \
    > "${WORK_DIR}/logs/agent.log" 2>&1 &
AGENT_PID=$!
echo "${AGENT_PID}" > "${WORK_DIR}/agent.pid"

# Wait for the agent to register and come online + get a token
TOKEN=""
for i in $(seq 1 30); do
    TOKEN=$(curl -sf -X POST "http://127.0.0.1:${PORT}/api/auth/login" \
        -H 'Content-Type: application/json' \
        -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}" \
        | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' 2>/dev/null) || TOKEN=""
    if [[ -n "${TOKEN}" ]]; then
        COUNT=$(curl -sf "http://127.0.0.1:${PORT}/api/agents" -H "Authorization: Bearer ${TOKEN}" \
            | python3 -c 'import json,sys; d=json.load(sys.stdin); print(len(d.get("agents", d)) if isinstance(d, dict) else len(d))' 2>/dev/null) || COUNT=0
        [[ "${COUNT}" != "0" ]] && break
    fi
    sleep 1
done
[[ -n "${TOKEN}" ]] || { echo "登录失败"; tail -20 "${WORK_DIR}/logs/server.log"; exit 1; }
echo "${TOKEN}" > "${WORK_DIR}/token"
echo "agent 在线（/api/agents=${COUNT}），token 已存 ${WORK_DIR}/token"
