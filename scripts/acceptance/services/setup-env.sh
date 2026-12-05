#!/usr/bin/env bash
# Service management real-environment acceptance (acceptance-checklist "Service Management (three backends)" systemd line,
# remaining systemd service-management items in todo.md): environment setup.
#
# Shape (all local, port 19993, avoiding guac 19990 / traefik 19991 / logs 19992):
#   - test units x2 (never touch user business units):
#       cockpit-acc-svc.service    installed in /usr/lib/systemd/system -- mask only
#                                   shadows the same-named symlink at /etc; a real file at
#                                   /etc is rejected by systemd (File already exists,
#                                   measured); the enable symlink stays under /etc wants/
#       cockpit-acc-ghost.service  installed in /etc but never enabled/started (no reference
#                                   after daemon-reload, so not loaded) -> "not loaded" sample
#   - dual-agent comparison (started by run-server.sh):
#       a1 svc-acc-a1  root (sudo -n)         -> restart/enable/mask success group
#       a2 svc-acc-a2  non-root (cui)        -> polkit rejects (Access denied ...) ->
#                                          error pass-through group (measured: rejected with and without session)
# Prerequisites: systemd host + passwordless sudo. Artifacts (.acceptance/services/, gitignored).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SV_DIR="${REPO_ROOT}/.acceptance/services"
UNIT=cockpit-acc-svc.service
GHOST=cockpit-acc-ghost.service
# R3 journal sample: install to /usr/lib, never enable -- the probe first PUTs a marker-bearing
# ExecStart (dogfood coverage slot + bundled daemon-reload), start produces journal history,
# then stop + daemon-reload turns it into a "not loaded" unit; log jumps query history by unit
JLOG=cockpit-acc-jlog.service

command -v systemctl >/dev/null || { echo "ERROR: 需要 systemctl" >&2; exit 1; }
[ -d /run/systemd/system ] || { echo "ERROR: 非 systemd 主机（/run/systemd/system 不存在）" >&2; exit 1; }
if ! sudo -n true 2>/dev/null; then
    echo "ERROR: 需要免密 sudo（安装测试 unit 与 root agent）" >&2; exit 1
fi

mkdir -p "${SV_DIR}"/{logs,evidence} "${SV_DIR}"/instance/{data,bin,logs}

# Clean leftovers (rerunnable): first unmask possible leftover mask links, then remove both unit files and unwind the wants chain
sudo -n systemctl unmask "${UNIT}" >/dev/null 2>&1 || true
sudo -n systemctl disable --now "${UNIT}" >/dev/null 2>&1 || true
sudo -n systemctl stop "${UNIT}" >/dev/null 2>&1 || true
sudo -n systemctl stop "${JLOG}" >/dev/null 2>&1 || true
sudo -n rm -f "/etc/systemd/system/${UNIT}" "/etc/systemd/system/${GHOST}" \
    "/usr/lib/systemd/system/${UNIT}" \
    "/etc/systemd/system/${JLOG}" "/usr/lib/systemd/system/${JLOG}" \
    "/etc/systemd/system/multi-user.target.wants/${UNIT}" \
    "/etc/systemd/system/multi-user.target.wants/${JLOG}"
sudo -n systemctl daemon-reload

# Not-loaded sample: install the file without enabling or starting (no reference after reload -> absent from list-units)
sudo -n tee "/etc/systemd/system/${GHOST}" >/dev/null <<'EOF'
[Unit]
Description=cockpit acceptance ghost unit (installed, never enabled, never started)
[Service]
Type=simple
ExecStart=/bin/true
[Install]
WantedBy=multi-user.target
EOF

# Operational surface sample: installed in /usr/lib (needed by the mask/unmask chain), enable --now sets baseline
# (active + enabled); all later verbs are driven by the probe over REST
cat > /tmp/cockpit-acc-svc.service <<'EOF'
[Unit]
Description=cockpit acceptance test unit (throwaway)
[Service]
Type=simple
ExecStart=/bin/sleep infinity
[Install]
WantedBy=multi-user.target
EOF
sudo -n cp /tmp/cockpit-acc-svc.service "/usr/lib/systemd/system/${UNIT}"

# Journal sample: installed in /usr/lib (needed by the PUT override chain) never enabled/started -- the baseline
# ExecStart=/bin/true has no marker, so it only produces output after the probe PUTs the marker-bearing version
cat > /tmp/cockpit-acc-jlog.service <<'EOF'
[Unit]
Description=cockpit acceptance journal sample (throwaway)
[Service]
Type=oneshot
ExecStart=/bin/true
[Install]
WantedBy=multi-user.target
EOF
sudo -n cp /tmp/cockpit-acc-jlog.service "/usr/lib/systemd/system/${JLOG}"
sudo -n systemctl daemon-reload
sudo -n systemctl enable --now "${UNIT}"

# Baseline and ghost semantics recorded as evidence (real-machine comparison baseline: runtime table 0 / install table disabled)
{
    echo "date: $(date -Is)"
    echo "sudo passwordless: OK"
    echo "systemd: $(systemctl --version | head -1)"
    echo "svc baseline: active=$(systemctl is-active "${UNIT}") enabled=$(systemctl is-enabled "${UNIT}")"
    echo "ghost in list-units (want 0): $(systemctl list-units --type=service --no-legend --no-pager | grep -c "${GHOST}" || true)"
    echo "ghost in list-unit-files: $(systemctl list-unit-files --type=service --no-legend --no-pager | grep "${GHOST}" || echo MISSING)"
    echo "jlog baseline: active=$(systemctl is-active "${JLOG}") enabled=$(systemctl is-enabled "${JLOG}") path=$(systemctl show -p FragmentPath --value "${JLOG}")"
    echo "unit path: $(systemctl show -p FragmentPath --value "${UNIT}")"
} > "${SV_DIR}/evidence/setup.log"

echo "== 验收环境就绪 =="
cat "${SV_DIR}/evidence/setup.log"
