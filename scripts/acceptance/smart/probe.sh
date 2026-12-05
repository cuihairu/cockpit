#!/usr/bin/env bash
# Cockpit disk health (SMART) real-machine acceptance probe (docs/guide/disk-health-design.md).
#
# This host has a physical disk (/dev/sda) but smartctl reads need root (non-root only returns an empty-shell
# JSON), so the agent is launched with sudo -n (same precedent as probe-hosts modprobe); the host's disk is a VM virtual
# disk — smartctl only reports health=passed, no temperature sensor, no attr table — the assertion surface is therefore:
#
#   S1  Disk discovery: available=true + lsblk physical disks present (/dev/sda)
#   S2  Health state: health agrees with smartctl -H (this host's healthy disk = passed)
#   S3  Temperature channel agreement: 0-100 and equal when a sensor exists; this host has no sensor → both sides missing alike
#   S4  Missing attrs are not fabricated: when ground truth has no attr table, remapped/pending sectors
#       are likewise absent from the panel (no 0 values posing as real readings)
#
# Open items note: the attr numeric surface (non-zero real values for remapped/pending sectors/NVMe media_errors)
# needs a host with a real attr table (NAS/physical machine), unrelated to this host; 146 (FAILED disk alert)
# needs a really bad disk that cannot be fabricated, dedup logic is unit-tested; 147 (non-root sudo elevated reads)
# would require changing the host sudoers — no system-level changes. All stay pending.
#
# Usage:
#   ./scripts/acceptance/smart/probe.sh
#   SMART_KEEP=1 ./scripts/acceptance/smart/probe.sh   # keep the scene for troubleshooting
#
# Exit codes: 0 all scenarios pass; 1 any failure
# Evidence: .acceptance/smart/probe.log

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
WORK_DIR="${TMPDIR:-/tmp}/cockpit-smart-$$"
SERVER_HOST="127.0.0.1"
SERVER_PORT="${SMART_PORT:-19995}"
SERVER_URL="http://${SERVER_HOST}:${SERVER_PORT}"
AGENT_ID="smart-acc-local"
EVIDENCE_DIR="$ROOT_DIR/.acceptance/smart"
LOG_FILE="$EVIDENCE_DIR/probe.log"

log() { printf '\033[1;36m[smt]\033[0m %s\n' "$*" | tee -a "$LOG_FILE"; }
err() { printf '\033[1;31m[smt:err]\033[0m %s\n' "$*" >&2; }

SERVER_PID=""
AGENT_PID=""

cleanup() {
  # if the root agent cannot be killed, fall back to port-unique mode ($AGENT_PID is the sudo pid —
  # cui's signal never reaches the root process inside it)
  if [[ -n "$AGENT_PID" ]]; then
    sudo -n pkill -f "cockpit-agent start -server ws://${SERVER_HOST}:${SERVER_PORT}" 2>/dev/null || true
    kill "$AGENT_PID" 2>/dev/null || true
  fi
  [[ -n "$SERVER_PID" ]] && kill "$SERVER_PID" 2>/dev/null || true
  if [[ "${SMART_KEEP:-0}" == "1" ]]; then
    log "保留现场：${WORK_DIR}"
  else
    rm -rf "$WORK_DIR"
  fi
}
trap cleanup EXIT INT TERM

command -v smartctl >/dev/null || { err "本机无 smartctl，前置不满足"; exit 1; }
command -v python3 >/dev/null || { err "需要 python3"; exit 1; }

mkdir -p "$WORK_DIR/data" "$WORK_DIR/bin" "$EVIDENCE_DIR"
: > "$LOG_FILE"

# ---- build + server + local agent ----
log "S0: building server + agent..."
(cd "$ROOT_DIR" && GOBIN="$WORK_DIR/bin" go build -o "$WORK_DIR/bin/" ./cmd/cockpit ./cmd/cockpit-agent)

cat > "$WORK_DIR/cockpit.yaml" <<EOF
server:
  host: ${SERVER_HOST}
  port: ${SERVER_PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: smart-acc-jwt-secret
  expiration: 1h
EOF

log "S0: starting server on ${SERVER_URL}..."
ADMIN_USER="admin" ADMIN_PASSWORD="smart-acc-strong-pass-1" \
"$WORK_DIR/bin/cockpit" server -config "$WORK_DIR/cockpit.yaml" >>"$WORK_DIR/server.log" 2>&1 &
SERVER_PID=$!

for i in $(seq 1 30); do
  if curl -fsS "${SERVER_URL}/health" >/dev/null 2>&1; then break; fi
  sleep 1
  if [[ $i -eq 30 ]]; then
    err "server 未在 30s 内健康"; tail -n 50 "$WORK_DIR/server.log" >&2; exit 1
  fi
done

TOKEN=$(curl -fsS -X POST "${SERVER_URL}/api/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"smart-acc-strong-pass-1"}' \
  | python3 -c 'import sys, json; print(json.load(sys.stdin).get("token", ""))')
[[ -n "$TOKEN" ]] || { err "登录失败"; exit 1; }

log "S0: starting local agent (${AGENT_ID}, root——smartctl 读数需 root)..."
sudo -n env COCKPIT_DRIFT_BASELINE="$WORK_DIR/drift-baseline.json" \
  "$WORK_DIR/bin/cockpit-agent" start \
  -server "ws://${SERVER_HOST}:${SERVER_PORT}/ws" -id "$AGENT_ID" \
  >>"$WORK_DIR/agent.log" 2>&1 &
AGENT_PID=$!

for i in $(seq 1 60); do
  if curl -fsS "${SERVER_URL}/api/agents" -H "Authorization: Bearer $TOKEN" 2>/dev/null | \
    grep -q "\"id\":\"${AGENT_ID}\""; then
    ONLINE=$(curl -fsS "${SERVER_URL}/api/agents" -H "Authorization: Bearer $TOKEN" | \
      python3 -c "
import sys, json
agents = json.load(sys.stdin) or []
print(any(a.get('id') == '${AGENT_ID}' and a.get('status') == 'online' for a in agents))
")
    [[ "$ONLINE" == "True" ]] && break
  fi
  sleep 1
  if [[ $i -eq 60 ]]; then
    err "agent 未在 60s 内注册在线"; tail -n 30 "$WORK_DIR/agent.log" >&2; exit 1
  fi
done
log "S0: agent online"

# ---- ground truth: smartctl direct read (root — non-root only returns an empty-shell JSON)----
GT=$(sudo -n smartctl --json -H -A /dev/sda 2>/dev/null || true)
GT_HEALTH=$(python3 -c "
import json,sys
d = json.loads(sys.stdin.read() or '{}')
passed = d.get('smart_status', {}).get('passed')
print('passed' if passed is True else ('failed' if passed is False else 'N/A'))
" <<<"$GT")
GT_TEMP=$(python3 -c "
import json,sys
d = json.loads(sys.stdin.read() or '{}')
t = d.get('temperature', {})
print(t.get('current', 'MISSING'))
" <<<"$GT")
GT_HAS_ATTR=$(python3 -c "
import json,sys
d = json.loads(sys.stdin.read() or '{}')
print('YES' if d.get('ata_smart_attributes', {}).get('table') else 'NO')
" <<<"$GT")
GT_REALLOC=$(python3 -c "
import json,sys
d = json.loads(sys.stdin.read() or '{}')
for a in d.get('ata_smart_attributes', {}).get('table', []):
    if a.get('id') == 5:
        print(a.get('raw', {}).get('value', 'MISSING')); break
else:
    print('MISSING')
" <<<"$GT")
GT_PENDING=$(python3 -c "
import json,sys
d = json.loads(sys.stdin.read() or '{}')
for a in d.get('ata_smart_attributes', {}).get('table', []):
    if a.get('id') == 197:
        print(a.get('raw', {}).get('value', 'MISSING')); break
else:
    print('MISSING')
" <<<"$GT")
log "S0: ground truth health=${GT_HEALTH} temp=${GT_TEMP} attr_table=${GT_HAS_ATTR} realloc=${GT_REALLOC} pending=${GT_PENDING}"

# ---- S1-S4: REST 快照断言 ----
PASS=0; FAIL=0
check() {
  if [[ "$2" == "OK" ]]; then
    PASS=$((PASS+1)); log "[PASS] $1 — $3"
  else
    FAIL=$((FAIL+1)); log "[FAIL] $1 — $3"
  fi
}

DEVJSON="$WORK_DIR/dev.json"
SNAP=$(curl -fsS "${SERVER_URL}/api/agents/${AGENT_ID}/smart/status" \
  -H "Authorization: Bearer $TOKEN")
python3 -c "
import json, sys
d = json.loads(sys.stdin.read())
assert d.get('available') is True, 'available != true'
devs = [x for x in d.get('devices', []) if x.get('name') == '/dev/sda']
assert len(devs) == 1, '/dev/sda missing'
open(sys.argv[1], 'w').write(json.dumps(devs[0]))
" "$DEVJSON" <<<"$SNAP"

HEALTH=$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('health',''))" "$DEVJSON")
MODEL=$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('model','')[:32])" "$DEVJSON")
check "S1 盘发现（available + /dev/sda）" \
  "$( [[ "$HEALTH" != "" && "$MODEL" != "" ]] && echo OK || echo BAD )" \
  "model=${MODEL} sizeBytes=$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('sizeBytes',0))" "$DEVJSON")"

check "S2 健康态与 smartctl -H 一致（passed）" \
  "$( [[ "$HEALTH" == "$GT_HEALTH" && "$HEALTH" == "passed" ]] && echo OK || echo BAD )" \
  "panel=${HEALTH} ground_truth=${GT_HEALTH}"

TEMP=$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('temperatureC','MISSING'))" "$DEVJSON")
check "S3 温度通道一致（本机 VM 盘无传感器 → 双侧同缺）" \
  "$( python3 -c "
import sys
panel, gt = sys.argv[1], sys.argv[2]
if panel == 'MISSING' and gt in ('MISSING', '0'):
    sys.exit(0)
if panel != 'MISSING' and gt != 'MISSING' and panel == gt and 0 <= int(panel) <= 100:
    sys.exit(0)
sys.exit(1)
" "$TEMP" "$GT_TEMP" && echo OK || echo BAD )" \
  "panel=${TEMP} ground_truth=${GT_TEMP}（omitempty：0 值不渲染）"

REALLOC=$(python3 -c "import json,sys;v=json.load(open(sys.argv[1])).get('reallocatedSectors');print('MISSING' if v is None else v)" "$DEVJSON")
PENDING=$(python3 -c "import json,sys;v=json.load(open(sys.argv[1])).get('pendingSectors');print('MISSING' if v is None else v)" "$DEVJSON")
check "S4 attr 缺失不伪造（ground truth 无 attr 表 → 面板同缺）" \
  "$( python3 -c "
import sys
has_attr, realloc, pending, gt_realloc, gt_pending = sys.argv[1:6]
if has_attr == 'NO':
    sys.exit(0 if realloc == 'MISSING' and pending == 'MISSING' else 1)
sys.exit(0 if realloc == gt_realloc and pending == gt_pending else 1)
" "$GT_HAS_ATTR" "$REALLOC" "$PENDING" "$GT_REALLOC" "$GT_PENDING" && echo OK || echo BAD )" \
  "attr_table=${GT_HAS_ATTR} panel realloc=${REALLOC} pending=${PENDING}"

log "smart acceptance: PASS=${PASS} FAIL=${FAIL}"
[[ "$FAIL" -eq 0 ]] || exit 1
log "All SMART checks passed ✓ (S1-S4)"
