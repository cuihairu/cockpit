#!/usr/bin/env bash
# Notification channel acceptance: local cockpit instance (:19997) + webhook receiver (:9700).
#   webhook channel 1 -> http://127.0.0.1:9700/hook (secret auth, live sample)
#   webhook channel 2 -> http://127.0.0.1:9799/hook (dead port, delivery-failure sample)
# "Test notification" = POST /api/notification/test (TestAll bypasses the event allowlist and
# returns results per channel) -> the probe cross-checks the API result surface against the packets the receiver actually got.
# Artifacts (.acceptance/notify/instance/): config/db/logs/token/pid/received-packaging JSONL
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
NT_DIR="${REPO_ROOT}/.acceptance/notify"
WORK_DIR="${NT_DIR}/instance"
PORT=19997
RECEIVER_PORT=9700
SECRET="notify-accept-secret"

ADMIN_USER="${ADMIN_USERNAME:-admin}"
ADMIN_PASS="${ADMIN_PASSWORD:-e2e-strong-pass-1}"

mkdir -p "${WORK_DIR}"/{data,bin,logs}

# Re-run normalization: clear the previous run's DB and received packets -- audit/reception assertions are all based on this run
rm -f "${WORK_DIR}/data/cockpit.db" "${WORK_DIR}/data/cockpit.db-"*
rm -f "${NT_DIR}/evidence/webhooks.jsonl"

cat > "${WORK_DIR}/cockpit.yaml" <<EOF
server:
  host: 127.0.0.1
  port: ${PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: notify-accept-jwt-secret
  expiration: 2h
notification:
  enabled: true
  webhook:
    - url: http://127.0.0.1:${RECEIVER_PORT}/hook
      secret: ${SECRET}
    - url: http://127.0.0.1:9799/hook
      secret: dead-port
EOF

echo "== 启动 webhook 接收器 (:${RECEIVER_PORT}) =="
python3 "${REPO_ROOT}/scripts/acceptance/webhook_receiver.py" \
    "${SECRET}" "${NT_DIR}/evidence/webhooks.jsonl" \
    > "${WORK_DIR}/logs/receiver.log" 2>&1 &
echo $! > "${WORK_DIR}/receiver.pid"
sleep 1
if ! kill -0 "$(cat "${WORK_DIR}/receiver.pid")" 2>/dev/null; then
    echo "接收器启动失败："; cat "${WORK_DIR}/logs/receiver.log"; exit 1
fi
curl -sf -o /dev/null -X POST "http://127.0.0.1:${RECEIVER_PORT}/hook" \
    -H "X-Cockpit-Secret: ${SECRET}" -d 'ping' \
    || { echo "接收器健康检查失败"; exit 1; }
# the health probe packet does not count as delivery evidence
rm -f "${NT_DIR}/evidence/webhooks.jsonl"
echo "接收器 ready (pid=$(cat "${WORK_DIR}/receiver.pid"))"

echo "== 构建并启动 server (:${PORT}) =="
go build -o "${WORK_DIR}/bin/cockpit" ./cmd/cockpit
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

TOKEN=""
for i in $(seq 1 30); do
    TOKEN=$(curl -sf -X POST "http://127.0.0.1:${PORT}/api/auth/login" \
        -H 'Content-Type: application/json' \
        -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}" \
        | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])' 2>/dev/null) || TOKEN=""
    [[ -n "${TOKEN}" ]] && break
    sleep 1
done
[[ -n "${TOKEN}" ]] || { echo "登录失败"; tail -n 20 "${WORK_DIR}/logs/server.log"; exit 1; }
echo "${TOKEN}" > "${WORK_DIR}/token"
echo "server ready (pid=${SERVER_PID})，token 已存 ${WORK_DIR}/token"
