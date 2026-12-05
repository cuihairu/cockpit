#!/usr/bin/env bash
# Log tailing and cross-machine federated search real-machine acceptance (logs-design.md M2/M3 real-machine items,
# acceptance-checklist "Log Search" section): environment setup.
#
# Shape (all local, port 19992, avoiding guac 19990 / traefik 19991):
#   - journalctl high-frequency/idle sources: system-domain transient units (sudo -n systemd-run)
#     -- local experiment finding: journalctl -u does not match user-domain transient units (records only carry
#     _SYSTEMD_USER_UNIT); only system-domain units are hit by -u; -f on an already-finished unit stays resident
#     and never exits (the timeout fallback is the only exit, exactly the semantics L143 must verify)
#   - docker source: alpine looping-output container (docker stop -> docker logs -f exits)
#   - federated search topology (run-server.sh starts 3 agents):
#       a1 full PATH   -> logs capability, query succeeds (result sample)
#       a2 empty PATH  -> no logs capability (skipped: no-logs sample)
#       a4 journalctl shadowed by a failing shim -> has capability but query fails
#                       (single-agent failure degradation ok=false sample)
#     ghost id -> skipped: offline sample (absent means offline, not-found is not distinguished)
#
# Prerequisites: passwordless sudo (system-domain systemd-run) + journalctl + docker (daemon online,
# no compose CLI needed) + alpine image. Artifacts (.acceptance/logs/, gitignored).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
LG_DIR="${REPO_ROOT}/.acceptance/logs"

command -v journalctl >/dev/null || { echo "ERROR: 需要 journalctl" >&2; exit 1; }
command -v systemd-run >/dev/null || { echo "ERROR: 需要 systemd-run" >&2; exit 1; }
command -v docker >/dev/null || { echo "ERROR: 需要 docker CLI" >&2; exit 1; }
docker info >/dev/null 2>&1 || { echo "ERROR: docker daemon 不在线" >&2; exit 1; }
# Passwordless sudo: T1 high-frequency source and T3 idle source both need transient units in the system domain
# (non-sudo systemd-run is rejected by polkit: interactive authentication)
if ! sudo -n true 2>/dev/null; then
    echo "ERROR: 需要免密 sudo（systemd-run 系统域建 transient unit）" >&2
    exit 1
fi

mkdir -p "${LG_DIR}"/{logs,evidence} "${LG_DIR}"/instance/{data,bin,logs} \
    "${LG_DIR}/fakebin-empty" "${LG_DIR}/fakebin-journalctl-fail"

# a2 fixture: empty PATH -- DetectLogs is pure LookPath (probing does not execute commands), so neither log
# binary is found -> no logs capability (.keep is not executable, so it does not count as a probe hit)
: > "${LG_DIR}/fakebin-empty/.keep"

# a4 fixture: journalctl failure shim -- LookPath hits (capability holds),
# execution always fails (exit 1, no output) -> the "single-machine failure degradation" sample for federated search
cat > "${LG_DIR}/fakebin-journalctl-fail/journalctl" <<'EOF'
#!/bin/sh
# 验收夹具：遮蔽真 journalctl——探测（LookPath）通过、查询（exec）失败，
# 制造「带 logs capability 但单机查询失败」的降级样本（L144）
echo "journalctl: acceptance injected failure (shim)" >&2
exit 1
EOF
chmod +x "${LG_DIR}/fakebin-journalctl-fail/journalctl"

# T2 looping-log container image
docker image inspect alpine:latest >/dev/null 2>&1 || docker pull -q alpine:latest

{
    echo "date: $(date -Is)"
    echo "sudo passwordless: OK"
    echo "systemd: $(systemctl --version | head -1)"
    echo "journalctl: $(command -v journalctl)"
    echo "docker: $(docker --version)"
    echo "alpine image: $(docker image inspect --format '{{.Id}}' alpine:latest)"
    echo "fixtures: fakebin-empty(PATH 全空) fakebin-journalctl-fail(shim 遮蔽)"
} > "${LG_DIR}/evidence/setup.log"

# Clean leftover same-name containers/units first (rerunnable)
docker rm -f cockpit-acc-log >/dev/null 2>&1 || true
sudo -n systemctl stop cockpit-acc-hf.service cockpit-acc-idle.service >/dev/null 2>&1 || true

echo "== 验收环境就绪 =="
cat "${LG_DIR}/evidence/setup.log"
