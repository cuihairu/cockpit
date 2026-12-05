#!/usr/bin/env bash
# Agent file backup real-machine acceptance (backup-design.md, acceptance-checklist "Backup and Recovery
# (agent side)" section): environment setup.
#
# Shape (all local, port 19998, avoiding guac 19990 / traefik 19991 / logs 19992 /
# services 19993 / jobs 19994 / server-backup 19995-19996 / notify 19997):
# the backup chain only needs server + an online agent + the agent-side filesystem -- no systemd unit,
# no containers, no sudo. The webhook receiver takes 9701 (9700 belongs to notify).
# Artifacts (.acceptance/agent-backup/, gitignored).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
AB_DIR="${REPO_ROOT}/.acceptance/agent-backup"

command -v go >/dev/null || { echo "ERROR: 需要 go 工具链" >&2; exit 1; }
for port in 19998 9701; do
    if ss -ltn "( sport = :${port} )" 2>/dev/null | grep -q "${port}"; then
        echo "ERROR: 端口 ${port} 已被占用（上一轮实例未停？先跑 stop-server.sh）" >&2
        exit 1
    fi
done

mkdir -p "${AB_DIR}"/{logs,evidence} "${AB_DIR}"/instance/{data,bin,logs}

command -v tar >/dev/null || { echo "ERROR: 需要 tar（证据留档复核）" >&2; exit 1; }
command -v python3 >/dev/null || { echo "ERROR: 需要 python3（webhook 接收器）" >&2; exit 1; }

{
    echo "date: $(date -Is)"
    echo "go: $(go version)"
    echo "tar: $(command -v tar)"
    echo "python3: $(command -v python3)"
    echo "ports 19998/9701: free"
} > "${AB_DIR}/evidence/setup.log"

echo "== 验收环境就绪 =="
cat "${AB_DIR}/evidence/setup.log"
