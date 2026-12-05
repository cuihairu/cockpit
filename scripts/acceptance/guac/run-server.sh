#!/usr/bin/env bash
# Remote-control three-protocol acceptance: local cockpit instance (same approach as scripts/e2e-smoke.sh)
#   - server + agent started locally (port 19990)
#   - GUACD_ADDR/GUACD_RECORDING_PATH point at the guacd started by setup-env.sh
#   - egress policy uses an allow-list (127.0.0.1) rather than allow_arbitrary -- the reject branch is exercised too
# Artifacts (.acceptance/guac/instance/): binaries/config/db/logs/token
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
GUAC_DIR="${REPO_ROOT}/.acceptance/guac"
# Instances can be isolated: parallel acceptance (another session / another round of comparison) uses its own port and workdir,
# otherwise both sides truncate logs/ and fight over :19990, producing flaky "sometimes pass sometimes fail" false regressions
# (2026-10-02 relay acceptance pitfall: concurrent probes + restarting instances masqueraded as S9/S14 intermittent failures)
WORK_DIR="${GUAC_WORK_DIR:-${GUAC_DIR}/instance}"
REC_DIR="${GUAC_REC_DIR:-${GUAC_DIR}/rec}"
PORT="${GUAC_PORT:-19990}"

ADMIN_USER="${ADMIN_USERNAME:-admin}"
ADMIN_PASS="${ADMIN_PASSWORD:-e2e-strong-pass-1}"

mkdir -p "${WORK_DIR}"/{data,bin,logs}

cat > "${WORK_DIR}/cockpit.yaml" <<EOF
server:
  host: 127.0.0.1
  port: ${PORT}
  static_dir: ${REPO_ROOT}/web/dist
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: guac-accept-jwt-secret
  expiration: 2h
remote_control:
  allow_arbitrary_target: false
  allowed_targets:
    - 127.0.0.1
EOF

echo "== 构建二进制 =="
go build -o "${WORK_DIR}/bin/" ./cmd/cockpit ./cmd/cockpit-agent

echo "== 启动 server =="
ADMIN_USERNAME="${ADMIN_USER}" ADMIN_PASSWORD="${ADMIN_PASS}" \
GUACD_ADDR="${GUACD_ADDR:-127.0.0.1:4822}" \
GUACD_RECORDING_PATH="${REC_DIR}" \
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

echo "== 启动 agent =="
"${WORK_DIR}/bin/cockpit-agent" start -server "ws://127.0.0.1:${PORT}/ws" -id guac-acc-agent \
    > "${WORK_DIR}/logs/agent.log" 2>&1 &
AGENT_PID=$!
echo "${AGENT_PID}" > "${WORK_DIR}/agent.pid"

# Wait for the agent to really register online: must wait for a live connection with status=online in /api/agents,
# not count DB rows -- offline records also occupy rows, and probing takes time (the pve-api probe can take 6s+)
# letting it through early makes the probe all fire before registration (2026-10-02 walkthrough pitfall)
for i in $(seq 1 30); do
    TOKEN=$(curl -sf -X POST "http://127.0.0.1:${PORT}/api/auth/login" \
        -H 'Content-Type: application/json' \
        -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}" \
        | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' 2>/dev/null) || TOKEN=""
    if [[ -n "${TOKEN}" ]]; then
        # The online check must also require fresh lastSeen: on a non-graceful server restart the DB row still holds
        # the previous online status (nobody set it offline), and the stale row makes the probe fire before the agent registers
        # (2026-10-02 vault acceptance reproduced: 0/16 all 404, agent registered 4s after the probe)
        ONLINE=$(curl -sf "http://127.0.0.1:${PORT}/api/agents" -H "Authorization: Bearer ${TOKEN}" \
            | python3 -c 'import json,sys,datetime; d=json.load(sys.stdin); a=d.get("agents", d) if isinstance(d, dict) else d; now=datetime.datetime.now(datetime.timezone.utc);
import re
def fresh(x):
    ls=x.get("lastSeen","");
    if not ls: return False
    try: t=datetime.datetime.fromisoformat(ls.replace("Z","+00:00"))
    except Exception: return False
    return (now-t).total_seconds() < 60
print(sum(1 for x in a if x.get("status")=="online" and fresh(x)))' 2>/dev/null) || ONLINE=0
        [[ "${ONLINE}" != "0" ]] && break
    fi
    sleep 1
done
[[ -n "${TOKEN}" ]] || { echo "登录失败"; tail -20 "${WORK_DIR}/logs/server.log"; exit 1; }
[[ "${ONLINE}" != "0" ]] || { echo "agent 30s 内未上线"; tail -20 "${WORK_DIR}/logs/agent.log"; exit 1; }
echo "${TOKEN}" > "${WORK_DIR}/token"
echo "agent 在线（status=online ×${ONLINE}），token 已存 ${WORK_DIR}/token"
