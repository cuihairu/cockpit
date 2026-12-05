#!/usr/bin/env bash
# Cockpit overlay observance frp tiering real-machine acceptance (acceptance-checklist "Overlay
# Observance" section: zero config publishes only version+processes; tunnel counts appear after admin addresses are set). No frp on this host, so containers build the shape:
# a debian:12 container runs real frps + frpc (GitHub release binaries), the agent lives in the same container --
# frp runs exactly on the host the agent runs on, the whole observance surface is real.
#
#   O0  container orchestration: frps (bind 7100 + admin 7400) + frpc (one tcp proxy +
#       admin 7500) really start processes, really register
#   O1  zero-config tier: agent without COCKPIT_FRPC_ADMIN/FRPS_ADMIN -> frp tool
#       status=ok + version + frpc/frps running=true, and no tunnels/proxies keys
#   O2  admin counts: both admin addresses set -> frpc.tunnels >=1, frps.proxies >=1
#   O3  degraded tier: COCKPIT_FRPC_ADMIN points at a dead port -> status=degraded +
#       frpc.adminError set (the frps side is unaffected, proxies still reported)
#
# Usage:
#   ./scripts/acceptance/overlay/probe-frp.sh
#   OVL_KEEP=1 ./scripts/acceptance/overlay/probe-frp.sh   # keep the container scene
#
# Exit code: 0 all scenarios pass; 1 any failure
# Evidence: .acceptance/overlay/probe-frp.log

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SERVER_HOST="0.0.0.0"  # container agents dial in via host.docker.internal, so it must listen on 0.0.0.0 (same precedent as the nginx probe)
SERVER_PORT="${OVL_PORT:-19997}"
SERVER_URL="http://${SERVER_HOST}:${SERVER_PORT}"
AGENT_ID="ovl-acc-frp"
CT="ovl-acc-frp"
FRP_VER="0.61.2"
EVIDENCE_DIR="$ROOT_DIR/.acceptance/overlay"
LOG_FILE="$EVIDENCE_DIR/probe-frp.log"
WORK_DIR="${TMPDIR:-/tmp}/cockpit-ovl-frp-$$"

log() { printf '\033[1;36m[ovl]\033[0m %s\n' "$*" | tee -a "$LOG_FILE"; }
err() { printf '\033[1;31m[ovl:err]\033[0m %s\n' "$*" >&2; }

SERVER_PID=""

cleanup() {
  [[ -n "$SERVER_PID" ]] && kill "$SERVER_PID" 2>/dev/null || true
  if [[ "${OVL_KEEP:-0}" == "1" ]]; then
    log "保留现场：容器 ${CT} 与 ${WORK_DIR}"
  else
    docker rm -f "$CT" >/dev/null 2>&1 || true
    rm -rf "$WORK_DIR"
  fi
}
trap cleanup EXIT INT TERM

command -v docker >/dev/null || { err "需要 docker"; exit 1; }
mkdir -p "$WORK_DIR/data" "$WORK_DIR/bin" "$EVIDENCE_DIR"
: > "$LOG_FILE"

# ---- S0: build + server ----
log "O0: building server + agent (agent static——容器 glibc 与宿主不同)..."
(cd "$ROOT_DIR" && GOBIN="$WORK_DIR/bin" go build -o "$WORK_DIR/bin/" ./cmd/cockpit)
(cd "$ROOT_DIR" && CGO_ENABLED=0 GOBIN="$WORK_DIR/bin" go build -o "$WORK_DIR/bin/cockpit-agent" ./cmd/cockpit-agent)

cat > "$WORK_DIR/cockpit.yaml" <<EOF
server:
  host: ${SERVER_HOST}
  port: ${SERVER_PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: ovl-acc-jwt-secret
  expiration: 1h
EOF

log "O0: starting server on ${SERVER_URL}..."
ADMIN_USER="admin" ADMIN_PASSWORD="ovl-acc-strong-pass-1" \
"$WORK_DIR/bin/cockpit" server -config "$WORK_DIR/cockpit.yaml" >>"$WORK_DIR/server.log" 2>&1 &
SERVER_PID=$!

for i in $(seq 1 30); do
  if curl -fsS "${SERVER_URL}/health" >/dev/null 2>&1; then break; fi
  sleep 1
  if [[ $i -eq 30 ]]; then
    err "server 未在 30s 内健康"; tail -n 50 "$WORK_DIR/server.log" >&2; exit 1
  fi
done

TOKEN=$(curl -fsSL -X POST "${SERVER_URL}/api/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"ovl-acc-strong-pass-1"}' \
  | python3 -c 'import sys, json; print(json.load(sys.stdin).get("token", ""))')
[[ -n "$TOKEN" ]] || { err "登录失败"; exit 1; }

# ---- O0: container orchestration -- real frps + real frpc ----
log "O0: starting container ${CT} (debian:12)..."
docker rm -f "$CT" >/dev/null 2>&1 || true
docker run -d --name "$CT" --add-host host.docker.internal:host-gateway debian:12 \
  sleep infinity >/dev/null

log "O0: installing deps + frp ${FRP_VER}..."
docker exec "$CT" sh -c "apt-get update -qq && apt-get install -y -qq --no-install-recommends wget ca-certificates tar procps >/dev/null"
docker exec "$CT" sh -c "wget -q https://github.com/fatedier/frp/releases/download/v${FRP_VER}/frp_${FRP_VER}_linux_amd64.tar.gz -O /tmp/frp.tgz && tar -C /tmp -xzf /tmp/frp.tgz && install /tmp/frp_${FRP_VER}_linux_amd64/frpc /tmp/frp_${FRP_VER}_linux_amd64/frps /usr/local/bin/ && frpc -v && frps -v"

docker exec "$CT" sh -c 'cat > /etc/frps.toml <<EOF
bindAddr = "127.0.0.1"
bindPort = 7100
webServer.addr = "127.0.0.1"
webServer.port = 7400
EOF'
docker exec "$CT" sh -c 'cat > /etc/frpc.toml <<EOF
serverAddr = "127.0.0.1"
serverPort = 7100
loginFailExit = false
webServer.addr = "127.0.0.1"
webServer.port = 7500

[[proxies]]
name = "web"
type = "tcp"
localIP = "127.0.0.1"
localPort = 80
remotePort = 7200
EOF'

# Start frps first (if frpc's first connect hits a not-yet-listening port, loginFailExit makes it exit permanently)
docker exec -d "$CT" sh -c 'frps -c /etc/frps.toml >/var/log/frps.log 2>&1'
sleep 1
docker exec -d "$CT" sh -c 'frpc -c /etc/frpc.toml >/var/log/frpc.log 2>&1'
sleep 3
FRP_UP=$(docker exec "$CT" sh -c 'pgrep -x frps >/dev/null && pgrep -x frpc >/dev/null && echo FRP-UP || echo FRP-DOWN')
[[ "$FRP_UP" == "FRP-UP" ]] || { err "frps/frpc 未起来"; docker exec "$CT" sh -c 'cat /var/log/frps.log /var/log/frpc.log' >&2; exit 1; }
log "O0: frps + frpc running (bind 7100 / admin 7400+7500 / proxy web->7200)"

# Put the agent into the container (admin env vars injected per scenario)
copy_agent() {
  docker cp "$WORK_DIR/bin/cockpit-agent" "$CT:/usr/local/bin/cockpit-agent"
  docker exec "$CT" chmod +x /usr/local/bin/cockpit-agent
}
start_agent() { # start_agent "ENV_K=V ENV_K2=V2"
  docker exec -d "$CT" env $1 COCKPIT_DRIFT_BASELINE=/tmp/drift-baseline.json \
    /usr/local/bin/cockpit-agent start \
    -server "ws://host.docker.internal:${SERVER_PORT}/ws" -id "$AGENT_ID" \
    >>"$WORK_DIR/agent.log" 2>&1
}
kill_agent() {
  docker exec "$CT" pkill -f "cockpit-agent start" >/dev/null 2>&1 || true
  sleep 1
}
wait_agent() {
  for i in $(seq 1 60); do
    ONLINE=$(curl -fsSL "${SERVER_URL}/api/agents" -H "Authorization: Bearer $TOKEN" 2>/dev/null | \
      python3 -c "
import sys, json
agents = json.load(sys.stdin) or []
print(any(a.get('id') == '${AGENT_ID}' and a.get('status') == 'online' for a in agents))
" || echo "False")
    [[ "$ONLINE" == "True" ]] && return 0
    sleep 1
  done
  err "agent 未在 60s 内注册在线"; tail -n 30 "$WORK_DIR/agent.log" >&2; return 1
}

api() { # api METHOD PATH -> API_CODE / API_BODY
  local resp
  resp=$(curl -sSL -X "$1" "${SERVER_URL}$2" -H "Authorization: Bearer $TOKEN" -w '\n%{http_code}')
  API_CODE=$(echo "$resp" | tail -n 1)
  API_BODY=$(echo "$resp" | sed '$d')
}
PASS=0; FAIL=0
check() {
  if [[ "$2" == "OK" ]]; then
    PASS=$((PASS+1)); log "[PASS] $1 — $3"
  else
    FAIL=$((FAIL+1)); log "[FAIL] $1 — $3"
  fi
}
# frp_tool: extract the frp tool's JSON from overlay.status
frp_tool() {
  api GET "/api/agents/${AGENT_ID}/overlay/status"
  echo "$API_BODY" | python3 -c "
import json, sys
d = json.load(sys.stdin)
for t in d.get('tools', []):
    if t.get('tool') == 'frp':
        print(json.dumps(t))
        break
"
}

copy_agent

# ---- O1 zero-config tier: no admin env -> version+processes, no tunnels/proxies ----
log "O1: agent without admin env..."
kill_agent
start_agent ""
wait_agent
O1=$(frp_tool | python3 -c "
import json, sys
t = json.loads(sys.stdin.read() or '{}')
extra = t.get('extra') or {}
frpc = extra.get('frpc') or {}
frps = extra.get('frps') or {}
ok = (t.get('status') == 'ok'
      and bool(t.get('version'))
      and frpc.get('running') is True
      and frps.get('running') is True
      and 'tunnels' not in frpc and 'proxies' not in frps
      and 'adminError' not in frpc and 'adminError' not in frps)
print('OK' if ok else 'BAD')
" || echo BAD)
check "O1 零配置：status=ok + version + 双进程 running + 无 tunnels/proxies 键" \
  "$O1" "$(frp_tool | head -c 300)"

# ---- O2 admin counts: dual admin addresses -> tunnels/proxies >=1 ----
log "O2: agent with live admin env..."
kill_agent
start_agent "COCKPIT_FRPC_ADMIN=127.0.0.1:7500 COCKPIT_FRPS_ADMIN=127.0.0.1:7400"
wait_agent
O2=$(frp_tool | python3 -c "
import json, sys
t = json.loads(sys.stdin.read() or '{}')
extra = t.get('extra') or {}
frpc = extra.get('frpc') or {}
frps = extra.get('frps') or {}
ok = (t.get('status') == 'ok'
      and isinstance(frpc.get('tunnels'), int) and frpc.get('tunnels') >= 1
      and isinstance(frps.get('proxies'), int) and frps.get('proxies') >= 1)
print('OK' if ok else 'BAD')
" || echo BAD)
check "O2 admin 计数：frpc.tunnels >=1 + frps.proxies >=1" \
  "$O2" "$(frp_tool | head -c 300)"

# ---- O3 degraded tier: frpc admin dead port -> degraded + adminError, frps side unaffected ----
log "O3: agent with dead frpc admin..."
kill_agent
start_agent "COCKPIT_FRPC_ADMIN=127.0.0.1:7499 COCKPIT_FRPS_ADMIN=127.0.0.1:7400"
wait_agent
O3=$(frp_tool | python3 -c "
import json, sys
t = json.loads(sys.stdin.read() or '{}')
extra = t.get('extra') or {}
frpc = extra.get('frpc') or {}
frps = extra.get('frps') or {}
ok = (t.get('status') == 'degraded'
      and bool(frpc.get('adminError'))
      and isinstance(frps.get('proxies'), int) and frps.get('proxies') >= 1)
print('OK' if ok else 'BAD')
" || echo BAD)
check "O3 降级：死端口 → status=degraded + frpc.adminError（frps.proxies 不受影响）" \
  "$O3" "$(frp_tool | head -c 300)"

log "overlay frp acceptance: PASS=${PASS} FAIL=${FAIL}"
[[ "$FAIL" -eq 0 ]] || exit 1
log "All OVL-FRP checks passed ✓ (O1-O3)"
