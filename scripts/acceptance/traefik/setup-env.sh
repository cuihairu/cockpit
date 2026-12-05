#!/usr/bin/env bash
# Traefik backend hot-reload real-machine acceptance (proxy-design.md M2 real-machine item): environment setup.
#
# Form (aligned with the production convention of "Traefik container + host directory mount"):
#   - Traefik container (traefik:v3.5): file provider watches the host dynamic directory,
#     entrypoints web(:80→18180) / websecure(:443→18453), api.insecure(:8080→18181)
#     — the API binds 127.0.0.1 only, for the probe to verify the route registration surface (the direct evidence of hot reload)
#   - Upstream backends x2: host python3 http.server (19091/19092, marker index.html);
#     Traefik reaches back to the host via host.docker.internal:host-gateway
#   - Self-signed cert (SAN s2.accept.test): verifies the https site's cert file reference is really loaded
#
# Prerequisites: docker daemon online (no compose CLI needed, docker run suffices) + openssl.
# Artifacts (.acceptance/traefik/, gitignored):
#   dynamic/ host dynamic directory (agent writes, Traefik reads; both sides look at this directory)
#   certs/   self-signed certs; backends/{a,b}/ marker homepages; logs/ evidence/
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
TF_DIR="${REPO_ROOT}/.acceptance/traefik"
DYN_DIR="${TF_DIR}/dynamic"
CERT_DIR="${TF_DIR}/certs"
BACKEND_DIR="${TF_DIR}/backends"

TRAEFIK_HTTP_PORT=18180   # Traefik web entrypoint (host side)
TRAEFIK_API_PORT=18181    # api.insecure (/ping /api/http/routers /api/version)
TRAEFIK_TLS_PORT=18453    # websecure entrypoint (host side)
BACKEND_A_PORT=19091
BACKEND_B_PORT=19092

command -v openssl >/dev/null || { echo "需要 openssl（生成自签证书）"; exit 1; }

mkdir -p "${DYN_DIR}" "${CERT_DIR}" "${TF_DIR}"/{logs,evidence} "${BACKEND_DIR}"/{a,b}

# ---- Upstream backend marker homepages (whichever backend curl lands on, the body tells at a glance)----
echo "TRAEFIK-ACC-BACKEND-A" > "${BACKEND_DIR}/a/index.html"
echo "TRAEFIK-ACC-BACKEND-B" > "${BACKEND_DIR}/b/index.html"

# ---- Self-signed cert (s2.accept.test, its own CA: curl --cacert alone verifies
#      Traefik really loaded the cert file referenced in the dynamic config)----
if [[ ! -f "${CERT_DIR}/accept.pem" ]]; then
    openssl req -x509 -newkey rsa:2048 -nodes -days 30 \
        -keyout "${CERT_DIR}/accept.key" -out "${CERT_DIR}/accept.pem" \
        -subj "/CN=s2.accept.test" \
        -addext "subjectAltName=DNS:s2.accept.test" >/dev/null 2>&1
fi

# ---- Traefik container (the host dynamic directory is mounted into the container as the file provider directory)----
docker rm -f cockpit-acc-traefik >/dev/null 2>&1 || true
docker pull -q traefik:v3.5 >/dev/null
docker run -d --name cockpit-acc-traefik \
    -p 127.0.0.1:${TRAEFIK_HTTP_PORT}:80 \
    -p 127.0.0.1:${TRAEFIK_API_PORT}:8080 \
    -p 127.0.0.1:${TRAEFIK_TLS_PORT}:443 \
    -v "${DYN_DIR}:/etc/traefik/dynamic" \
    -v "${CERT_DIR}:/etc/traefik/certs:ro" \
    --add-host=host.docker.internal:host-gateway \
    traefik:v3.5 \
    --providers.file.directory=/etc/traefik/dynamic \
    --providers.file.watch=true \
    --entrypoints.web.address=:80 \
    --entrypoints.websecure.address=:443 \
    --api.insecure=true \
    --log.level=INFO >/dev/null

# Version and image digest go into the evidence (floating tag v3.5; whichever version it resolves to, this is the record)
{
    echo "traefik image: $(docker inspect --format '{{.Config.Image}} {{.Image}}' cockpit-acc-traefik)"
    curl -sf "http://127.0.0.1:${TRAEFIK_API_PORT}/api/version" 2>/dev/null || true
    echo
} > "${TF_DIR}/evidence/setup.log"

# ---- Upstream backends (host processes, pidfiles left for teardown to clean)----
start_backend() { # port dir name
    local port="$1" dir="$2" name="$3"
    if [[ -f "${TF_DIR}/${name}.pid" ]] && kill -0 "$(cat "${TF_DIR}/${name}.pid")" 2>/dev/null; then
        return 0
    fi
    nohup python3 -m http.server "${port}" --directory "${dir}" \
        > "${TF_DIR}/logs/${name}.log" 2>&1 &
    echo $! > "${TF_DIR}/${name}.pid"
}
start_backend ${BACKEND_A_PORT} "${BACKEND_DIR}/a" backend-a
start_backend ${BACKEND_B_PORT} "${BACKEND_DIR}/b" backend-b

# ---- Readiness probes ----
wait_url() { # url name
    local i
    for i in $(seq 1 30); do
        if curl -sf -o /dev/null "$1"; then echo "$2 ready"; return 0; fi
        sleep 1
    done
    echo "ERROR: $2 未就绪（$1）" >&2
    docker logs cockpit-acc-traefik 2>&1 | tail -20 >&2 || true
    return 1
}
# v3 does not enable --ping by default; the readiness probe uses api.insecure's /api/version
wait_url "http://127.0.0.1:${TRAEFIK_API_PORT}/api/version" "traefik /api/version"
wait_url "http://127.0.0.1:${BACKEND_A_PORT}/" "backend-a"
wait_url "http://127.0.0.1:${BACKEND_B_PORT}/" "backend-b"

docker logs cockpit-acc-traefik > "${TF_DIR}/logs/traefik-startup.log" 2>&1 || true
echo
echo "== 验收环境就绪 =="
docker ps --filter name=cockpit-acc-traefik --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
cat "${TF_DIR}/evidence/setup.log"
