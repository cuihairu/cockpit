#!/usr/bin/env bash
# Remote-control three-protocol (Guacamole SSH/RDP/VNC) real-machine acceptance: environment setup
#
# Prerequisites (see docs/guide/acceptance-checklist.md, remote-control three-protocol section):
#   - docker daemon online (compose CLI not needed; everything runs via docker run)
#   - local guacamole/guacd:1.5.5 image (docker pull fetches it automatically)
#
# Artifacts (.acceptance/guac/, already gitignored):
#   rec/    recording shared directory (GUACD_RECORDING_PATH, mounted at the same path in the guacd container and the server)
#   keys/   acceptance key pairs (ed25519 in OpenSSH format + RSA in PEM format, covering guacd private key format compatibility)
#   logs/   container logs
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
GUAC_DIR="${REPO_ROOT}/.acceptance/guac"
SRC_DIR="${REPO_ROOT}/scripts/acceptance/guac"

SSH_PORT=2222   # Local port 22 is taken by the real sshd (publickey-only); the acceptance target runs on 2222
REC_DIR="${GUAC_DIR}/rec"

mkdir -p "${GUAC_DIR}"/{rec,keys,logs}
chmod 0777 "${REC_DIR}"   # the guacd container writes recording files as the guacd user

# ---- Acceptance key pairs ----
if [[ ! -f "${GUAC_DIR}/keys/ed25519" ]]; then
    ssh-keygen -q -t ed25519 -N "" -C guac-accept-ed25519 -f "${GUAC_DIR}/keys/ed25519"
fi
if [[ ! -f "${GUAC_DIR}/keys/rsa_pem" ]]; then
    # -m PEM: classic PEM header format, used against the newer OpenSSH format to verify guacd/libssh2 private key compatibility
    ssh-keygen -q -t rsa -b 3072 -m PEM -N "" -C guac-accept-rsa -f "${GUAC_DIR}/keys/rsa_pem"
fi

cd "${SRC_DIR}"

# ---- Build target images ----
docker build -q -t cockpit-acc-sshd -f Dockerfile.sshd . >/dev/null
docker build -q -t cockpit-acc-vnc -f Dockerfile.vnc . >/dev/null
docker build -q -t cockpit-acc-rdp -f Dockerfile.rdp . >/dev/null

# ---- Clean up old containers ----
for name in cockpit-acc-sshd cockpit-acc-vnc cockpit-acc-rdp cockpit-acc-guacd cockpit-acc-chrome; do
    docker rm -f "${name}" >/dev/null 2>&1 || true
done

# ---- SSH target: real OpenSSH with password + public key auth ----
docker run -d --name cockpit-acc-sshd \
    -p 127.0.0.1:${SSH_PORT}:22 \
    -v "${GUAC_DIR}/keys:/pubkeys:ro" \
    cockpit-acc-sshd >/dev/null

# ---- VNC target: real Xvnc server (the agent probes port 5900 -> the Workbench VNC entry becomes visible) ----
docker run -d --name cockpit-acc-vnc \
    -p 127.0.0.1:5900:5900 \
    cockpit-acc-vnc >/dev/null

# ---- RDP target: xrdp (best effort; port 3389 is likewise probed by the agent) ----
docker run -d --name cockpit-acc-rdp \
    -p 127.0.0.1:3389:3389 \
    cockpit-acc-rdp >/dev/null

# ---- guacd: host network (4822 is reachable via the local loopback), recording directory mounted at the same path twice ----
docker run -d --name cockpit-acc-guacd \
    --network host \
    -e GUACD_LOG_LEVEL=info \
    -v "${REC_DIR}:${REC_DIR}" \
    guacamole/guacd:1.5.5 >/dev/null

# ---- Readiness probes ----
wait_port() {
    local port="$1" name="$2" i
    for i in $(seq 1 30); do
        if timeout 1 bash -c "</dev/tcp/127.0.0.1/${port}" 2>/dev/null; then
            echo "${name} ready on 127.0.0.1:${port}"
            return 0
        fi
        sleep 1
    done
    echo "ERROR: ${name} not ready on 127.0.0.1:${port}" >&2
    return 1
}
wait_port ${SSH_PORT} "sshd"
wait_port 4822 "guacd"
wait_port 5900 "vnc"
wait_port 3389 "rdp"

docker logs cockpit-acc-guacd > "${GUAC_DIR}/logs/guacd.log" 2>&1 || true
echo
echo "== 验收环境就绪 =="
docker ps --filter name=cockpit-acc- --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
