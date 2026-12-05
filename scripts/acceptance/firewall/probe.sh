#!/usr/bin/env bash
# Cockpit firewall M1 read-only observance real-machine acceptance probe (docs/guide/firewall-design.md)
#
# Goal: on this host (needs nft/iptables tools and passwordless sudo), run through
#   server start -> three agent shapes registered -> capability report -> firewall.status readings
#
# Scenarios:
#   F0  server start + admin login
#   F1  root agent (full PATH): firewall capability reported (nft+iptables metadata)
#   F2  root agent readings (normal state): backend=nftables, real table/chain/rule counts
#   F3  root agent with nft removed from PATH (shim only allows the three iptables tools): backend=iptables
#       + variant parsing (local iptables v1.8.11 (nf_tables))
#   F4  non-root agent (explanatory state): capability still reported, available=false + the real
#       "you must be root" reason (D8)
#   F5  permission bits (D10): viewer built-in role reads 200; a custom role
#       without firewall:read gets 403
#
# Usage:
#   ./scripts/acceptance/firewall/probe.sh
#   FW_KEEP=1 ./scripts/acceptance/firewall/probe.sh   # keep the scene for debugging
#
# Exit code: 0 all scenarios pass; 1 any failure
# Evidence: .acceptance/firewall/probe.log

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
WORK_DIR="${TMPDIR:-/tmp}/cockpit-fw-$$"
SERVER_HOST="127.0.0.1"
SERVER_PORT="${FW_PORT:-19997}"
SERVER_URL="http://${SERVER_HOST}:${SERVER_PORT}"
WS_URL="ws://${SERVER_HOST}:${SERVER_PORT}/ws"
ADMIN_USER="admin"
ADMIN_PASS="fw-acc-strong-pass-1"
EVIDENCE_DIR="$ROOT_DIR/.acceptance/firewall"

log() { printf '\033[1;34m[fw]\033[0m %s\n' "$*"; }
err() { printf '\033[1;31m[fw:err]\033[0m %s\n' "$*" >&2; }

SERVER_PID=""
AGENT_PIDS=()

cleanup() {
  # The root agent is started via sudo, killing the sudo PID does not reach the root child process --
  # clean up by the probe-specific ID prefix (-fw-acc- unique naming, no collateral damage to other processes)
  sudo -n pkill -f "cockpit-agent start -server .* -id fw-acc-" 2>/dev/null || true
  for pid in "${AGENT_PIDS[@]:-}"; do
    [[ -n "$pid" ]] && kill "$pid" 2>/dev/null || true
  done
  [[ -n "$SERVER_PID" ]] && kill "$SERVER_PID" 2>/dev/null || true
  if [[ "${FW_KEEP:-0}" == "1" ]]; then
    log "保留现场：${WORK_DIR}"
  else
    rm -rf "$WORK_DIR"
  fi
}
trap cleanup EXIT INT TERM

[[ -d /usr/sbin ]] || { err "unexpected: no /usr/sbin"; exit 1; }
command -v nft >/dev/null || { err "本机无 nft，探针场景不完整"; exit 1; }
command -v iptables-save >/dev/null || { err "本机无 iptables-save"; exit 1; }
sudo -n true 2>/dev/null || { err "需要免密 sudo（root agent 场景）"; exit 1; }

mkdir -p "$WORK_DIR/data" "$WORK_DIR/bin" "$EVIDENCE_DIR"

# ---- F0: start server + admin login ----
cat > "$WORK_DIR/cockpit.yaml" <<EOF
server:
  host: ${SERVER_HOST}
  port: ${SERVER_PORT}
database:
  path: ${WORK_DIR}/data/cockpit.db
jwt:
  secret: fw-acc-jwt-secret
  expiration: 1h
EOF

log "F0: building binaries..."
(cd "$ROOT_DIR" && GOBIN="$WORK_DIR/bin" go build -o "$WORK_DIR/bin/" ./cmd/cockpit ./cmd/cockpit-agent)

log "F0: starting server on ${SERVER_URL}..."
ADMIN_USERNAME="$ADMIN_USER" \
ADMIN_PASSWORD="$ADMIN_PASS" \
"$WORK_DIR/bin/cockpit" server -config "$WORK_DIR/cockpit.yaml" >"$WORK_DIR/server.log" 2>&1 &
SERVER_PID=$!

for i in $(seq 1 30); do
  if curl -fsS "${SERVER_URL}/health" >/dev/null 2>&1; then break; fi
  sleep 1
  if [[ $i -eq 30 ]]; then
    err "server 未在 30s 内健康"; tail -n 50 "$WORK_DIR/server.log" >&2; exit 1
  fi
done

LOGIN_RESP=$(curl -fsS -X POST "${SERVER_URL}/api/auth/login" \
  -H "Content-Type: application/json" \
  -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\"}")
TOKEN=$(echo "$LOGIN_RESP" | python3 -c 'import sys, json; print(json.load(sys.stdin).get("token", ""))')
[[ -n "$TOKEN" ]] || { err "登录失败: $LOGIN_RESP"; exit 1; }
log "F0: server healthy + admin token acquired"

# ---- start the three agent shapes ----
# PATH shim: only allows the three iptables tools (no nft), exercising D2 backend selection's real fallback
mkdir -p "$WORK_DIR/fwshim"
for b in iptables iptables-save ip6tables-save; do
  ln -sf "$(command -v "$b")" "$WORK_DIR/fwshim/$b"
done

log "Starting agents: fw-acc-root (root) / fw-acc-ipt (root, no-nft PATH) / fw-acc-user (non-root)..."
sudo -n "$WORK_DIR/bin/cockpit-agent" start -server "$WS_URL" -id fw-acc-root \
  >"$WORK_DIR/agent-root.log" 2>&1 &
AGENT_PIDS+=($!)

sudo -n env PATH="$WORK_DIR/fwshim:/usr/bin:/bin" \
  "$WORK_DIR/bin/cockpit-agent" start -server "$WS_URL" -id fw-acc-ipt \
  >"$WORK_DIR/agent-ipt.log" 2>&1 &
AGENT_PIDS+=($!)

"$WORK_DIR/bin/cockpit-agent" start -server "$WS_URL" -id fw-acc-user \
  >"$WORK_DIR/agent-user.log" 2>&1 &
AGENT_PIDS+=($!)

# Wait for all three to register online (the root agent's process owner is root, kill needs sudo)
wait_agent() {
  local id="$1"
  for i in $(seq 1 30); do
    local body
    body=$(curl -fsS "${SERVER_URL}/api/agents" -H "Authorization: Bearer $TOKEN" 2>/dev/null || echo '[]')
    if echo "$body" | python3 -c "
import sys, json
agents = json.load(sys.stdin) or []
sys.exit(0 if any(a.get('id') == '$id' and a.get('status') == 'online' for a in agents) else 1)
" 2>/dev/null; then
      log "agent ${id} online"
      return 0
    fi
    sleep 1
  done
  err "agent ${id} 未在 30s 内注册在线"
  return 1
}
wait_agent fw-acc-root
wait_agent fw-acc-ipt
wait_agent fw-acc-user

status_of() {
  curl -fsS "${SERVER_URL}/api/agents/$1/firewall/status" -H "Authorization: Bearer $TOKEN"
}

# ---- F1: capability report (nft+iptables metadata) ----
log "F1: checking firewall capability on fw-acc-root..."
curl -fsS "${SERVER_URL}/api/agents" -H "Authorization: Bearer $TOKEN" | python3 -c "
import sys, json
agents = json.load(sys.stdin) or []
a = next((x for x in agents if x.get('id') == 'fw-acc-root'), None)
assert a, 'fw-acc-root missing'
caps = [c for c in (a.get('capabilities') or []) if c.get('type') == 'firewall']
assert caps, 'firewall capability missing: ' + json.dumps(a.get('capabilities'))
meta = caps[0].get('metadata') or {}
assert meta.get('nft') is True and meta.get('iptables') is True, 'metadata = ' + json.dumps(meta)
print('F1 PASS: capability firewall, metadata nft+iptables')
"

# ---- F2: normal-state readings (nftables backend, real ruleset) ----
log "F2: reading firewall status from fw-acc-root (root, nft backend)..."
status_of fw-acc-root | python3 -c "
import sys, json
s = json.load(sys.stdin)
assert s.get('available') is True, 'available = ' + json.dumps(s.get('available'))
assert s.get('backend') == 'nftables', 'backend = ' + json.dumps(s.get('backend'))
assert 'nft' in (s.get('backendVersion') or ''), 'version = ' + json.dumps(s.get('backendVersion'))
assert s.get('totalRules', 0) >= 1, 'totalRules = ' + json.dumps(s.get('totalRules'))
tables = s.get('tables') or []
assert tables, 'tables empty'
chains = [c for t in tables for c in (t.get('chains') or [])]
assert chains, 'chains empty'
assert s.get('truncated') is False, 'truncated = ' + json.dumps(s.get('truncated'))
print('F2 PASS: nftables backend, %d tables, %d chains, %d rules' % (
    len(tables), len(chains), s.get('totalRules')))
"

# ---- F3: real iptables-backend read (nft removed from PATH) ----
log "F3: reading firewall status from fw-acc-ipt (root, iptables backend)..."
status_of fw-acc-ipt | python3 -c "
import sys, json
s = json.load(sys.stdin)
assert s.get('available') is True, 'available = ' + json.dumps(s)
assert s.get('backend') == 'iptables', 'backend = ' + json.dumps(s.get('backend'))
assert s.get('iptablesVariant') == 'nf_tables', 'variant = ' + json.dumps(s.get('iptablesVariant'))
assert s.get('totalRules', 0) >= 1, 'totalRules = ' + json.dumps(s.get('totalRules'))
tables = s.get('tables') or []
fams = sorted({t.get('family') for t in tables})
assert 'ipv4' in fams, 'families = ' + json.dumps(fams)
print('F3 PASS: iptables backend (nf_tables variant), %d tables, families %s, %d rules' % (
    len(tables), fams, s.get('totalRules')))
"

# ---- F4: explanatory state (non-root: real Permission denied) ----
log "F4: reading firewall status from fw-acc-user (non-root)..."
status_of fw-acc-user | python3 -c "
import sys, json
s = json.load(sys.stdin)
assert s.get('available') is False, 'available = ' + json.dumps(s.get('available'))
assert 'must be root' in (s.get('error') or ''), 'error = ' + json.dumps(s.get('error'))
print('F4 PASS: available=false with real permission error (D8)')
"

# ---- F5: permission bits (viewer 200 / role without firewall:read 403) ----
log "F5: permission bit checks (D10)..."
curl -fsS -X POST "${SERVER_URL}/api/roles" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"fwless","permissions":["inventory:read"]}' >/dev/null
curl -fsS -X POST "${SERVER_URL}/api/users" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"username":"fw-acc-deny","password":"fw-acc-pass-1","role":"fwless"}' >/dev/null
curl -fsS -X POST "${SERVER_URL}/api/users" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"username":"fw-acc-view","password":"fw-acc-pass-1","role":"viewer"}' >/dev/null

DENY_TOKEN=$(curl -fsS -X POST "${SERVER_URL}/api/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"fw-acc-deny","password":"fw-acc-pass-1"}' | python3 -c 'import sys, json; print(json.load(sys.stdin).get("token", ""))')
VIEW_TOKEN=$(curl -fsS -X POST "${SERVER_URL}/api/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"fw-acc-view","password":"fw-acc-pass-1"}' | python3 -c 'import sys, json; print(json.load(sys.stdin).get("token", ""))')
[[ -n "$DENY_TOKEN" && -n "$VIEW_TOKEN" ]] || { err "F5 用户登录失败"; exit 1; }

denied=$(curl -s -o /dev/null -w "%{http_code}" "${SERVER_URL}/api/agents/fw-acc-root/firewall/status" \
  -H "Authorization: Bearer $DENY_TOKEN")
[[ "$denied" == "403" ]] || { err "F5: 无 firewall:read 用户期望 403，实际 $denied"; exit 1; }
log "F5: custom role without firewall:read -> 403"

viewed=$(curl -s -o /dev/null -w "%{http_code}" "${SERVER_URL}/api/agents/fw-acc-root/firewall/status" \
  -H "Authorization: Bearer $VIEW_TOKEN")
[[ "$viewed" == "200" ]] || { err "F5: viewer 期望 200，实际 $viewed"; exit 1; }
log "F5: built-in viewer (firewall:read) -> 200"

log "All firewall M1 checks passed ✓ (F0-F5)"
