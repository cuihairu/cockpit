#!/usr/bin/env bash
# Cockpit NAS jump-probe real-machine acceptance (the mechanism half of acceptance-checklist
# "NAS system integration" section item 202: hosts lacking local storage tools can observe via COCKPIT_NAS_TARGETS as a jump).
# debian:12-slim bare container + targets env var -- the targets observation path is fully real
# (a real DSM/TrueNAS/OMV remote end needs a real NAS; stays suspended, see the checklist note).
#
# Form factor notes (verified on real machines): (1) docker bind-mounts the host's /etc/hosts etc. into the container,
# from df's view these are real host block devices (>=1GB counted into mounts) -- the "bare container" is not bare for df,
# available following mounts is correct product behavior; (2) /proc is shared with the host so mdstat always exists
# -> DetectNas's mdstat branch is always true on Linux and the nas capability is always reported --
# the env registration branch is only visible on platforms without mdstat (Windows/macOS jump hosts); this probe asserts
# the observation path, not the capability bit.
#
#   J1  Jump observation path: valid targets (one dsm entry pointing at a dead port) -> nas/status 200,
#       unreachable targets only log-and-skip: source=linux (no dsm mixed in), empty pools/shares,
#       available consistent with mounts, no crash and no timeout overall
#   J2  Invalid env does not crash: COCKPIT_NAS_TARGETS=non-JSON -> ignored entirely,
#       nas/status 200 with source=linux
#
# Usage:
#   ./scripts/acceptance/nas/probe-jump.sh
#   NAS_KEEP=1 ./scripts/acceptance/nas/probe-jump.sh   # keep the container scene around
#
# Exit codes: 0 all scenarios pass; 1 any failure
# Evidence: .acceptance/nas/probe-jump.log

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SERVER_HOST="0.0.0.0"  # container agents dial in via host.docker.internal (same precedent as the nginx probe)
SERVER_PORT="${NAS_PORT:-19999}"
SERVER_URL="http://127.0.0.1:${SERVER_PORT}"
CT="nas-acc-jump"
EVIDENCE_DIR="$ROOT_DIR/.acceptance/nas"
LOG_FILE="$EVIDENCE_DIR/probe-jump.log"
WORK_DIR="${TMPDIR:-/tmp}/cockpit-nas-jump-$$"

log() { printf '\033[1;36m[nas]\033[0m %s\n' "$*" | tee -a "$LOG_FILE"; }
err() { printf '\033[1;31m[nas:err]\033[0m %s\n' "$*" >&2; }

SERVER_PID=""

cleanup() {
  [[ -n "$SERVER_PID" ]] && kill "$SERVER_PID" 2>/dev/null || true
  if [[ "${NAS_KEEP:-0}" == "1" ]]; then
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
log "J0: building server + agent (agent static——容器 glibc 与宿主不同)..."
(cd "$ROOT_DIR" && GOBIN="$WORK_DIR/bin" go build -o "$WORK_DIR/bin/" ./cmd/cockpit)
(cd "$ROOT_DIR" && CGO_ENABLED=0 GOBIN="$WORK_DIR/bin" go build -o "$WORK_DIR/bin/cockpit-agent" ./cmd/cockpit-agent)

cat > "$WORK_DIR/cockpit.yaml" <<EOF
server:
  host: ${SERVER_HOST}
  port: ${SERVER_PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: nas-jump-jwt-secret
  expiration: 1h
EOF

log "J0: starting server on ${SERVER_URL}..."
ADMIN_USER="admin" ADMIN_PASSWORD="nas-jump-strong-pass-1" \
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
  -d '{"username":"admin","password":"nas-jump-strong-pass-1"}' \
  | python3 -c 'import sys, json; print(json.load(sys.stdin).get("token", ""))')
[[ -n "$TOKEN" ]] || { err "登录失败"; exit 1; }

# ---- J0: bare container (debian:12-slim -- zero storage tools, zero extra deps) ----
log "J0: starting bare container ${CT} (debian:12-slim)..."
docker rm -f "$CT" >/dev/null 2>&1 || true
docker run -d --name "$CT" --add-host host.docker.internal:host-gateway \
  debian:12-slim sleep infinity >/dev/null
docker cp "$WORK_DIR/bin/cockpit-agent" "$CT:/usr/local/bin/cockpit-agent"
docker exec "$CT" chmod +x /usr/local/bin/cockpit-agent

start_agent() { # start_agent ID "ENV" (ENV is space-separated K=V)
  docker exec -d "$CT" env $2 COCKPIT_DRIFT_BASELINE=/tmp/drift-baseline.json \
    /usr/local/bin/cockpit-agent start \
    -server "ws://host.docker.internal:${SERVER_PORT}/ws" -id "$1" \
    >>"$WORK_DIR/agent-$1.log" 2>&1
}
kill_agent() {
  docker exec "$CT" pkill -f "cockpit-agent start" >/dev/null 2>&1 || true
  sleep 1
}
wait_agent() { # wait_agent ID
  for i in $(seq 1 60); do
    ONLINE=$(curl -fsSL "${SERVER_URL}/api/agents" -H "Authorization: Bearer $TOKEN" 2>/dev/null | \
      python3 -c "
import sys, json
agents = json.load(sys.stdin) or []
print(any(a.get('id') == '$1' and a.get('status') == 'online' for a in agents))
" || echo "False")
    [[ "$ONLINE" == "True" ]] && return 0
    sleep 1
  done
  err "agent $1 未在 60s 内注册在线"; return 1
}
agent_capabilities() { # agent_capabilities ID -> space-separated type list
  curl -fsSL "${SERVER_URL}/api/agents" -H "Authorization: Bearer $TOKEN" | python3 -c "
import sys, json
agents = json.load(sys.stdin) or []
for a in agents:
    if a.get('id') == '$1':
        print(' '.join(sorted(c.get('type','') for c in a.get('capabilities') or [])))
        break
"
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

# ---- J1 jump observation path: valid targets (dead-port dsm entry) -> unreachable-target degradation ----
VALID_TARGETS='[{"name":"jump-dsm","type":"dsm","addr":"http://127.0.0.1:59999","username":"acc","password":"acc-pass","insecureTls":true}]'
log "J1: agent nas-acc-jump with valid targets (dead-port dsm)..."
start_agent "nas-acc-jump" "COCKPIT_NAS_TARGETS=$VALID_TARGETS"
wait_agent "nas-acc-jump"
log "J1: caps=[$(agent_capabilities nas-acc-jump)]（mdstat 恒在 → nas 恒上报，见头注）"
api GET "/api/agents/nas-acc-jump/nas/status"
J1=$(API_CODE="$API_CODE" API_BODY="$API_BODY" python3 -c "
import json, os, sys
if os.environ['API_CODE'] != '200':
    sys.exit(1)
d = json.loads(os.environ['API_BODY'])
mounts = d.get('mounts')
ok = (d.get('source') == 'linux'           # 失联 target 不掺进参与源
      and d.get('pools') == [] and d.get('shares') == []
      and isinstance(mounts, list)          # df 段独立工作（docker bind mount 形态）
      and d.get('available') == (len(mounts) > 0))
sys.exit(0 if ok else 1)" && echo OK || echo BAD)
check "J1 跳板观测：失联 target 只跳过——source=linux 不掺 dsm + pools/shares 空 + available 与 mounts 自洽" \
  "$J1" "code=${API_CODE} body=$(echo "$API_BODY" | head -c 260)"

# ---- J2 invalid env does not crash: non-JSON -> ignored entirely, observation as usual ----
log "J2: agent nas-acc-badenv with invalid targets JSON..."
kill_agent
start_agent "nas-acc-badenv" "COCKPIT_NAS_TARGETS=not-json-at-all"
wait_agent "nas-acc-badenv"
api GET "/api/agents/nas-acc-badenv/nas/status"
J2=$(API_CODE="$API_CODE" API_BODY="$API_BODY" python3 -c "
import json, os, sys
if os.environ['API_CODE'] != '200':
    sys.exit(1)
d = json.loads(os.environ['API_BODY'])
sys.exit(0 if d.get('source') == 'linux' and d.get('pools') == [] else 1)" && echo OK || echo BAD)
check "J2 非法 env：整体忽略不崩——nas/status 200 + source=linux" \
  "$J2" "code=${API_CODE} body=$(echo "$API_BODY" | head -c 200)"

log "nas jump acceptance: PASS=${PASS} FAIL=${FAIL}"
[[ "$FAIL" -eq 0 ]] || exit 1
log "All NAS-JUMP checks passed ✓ (J1-J2)"
