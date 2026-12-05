#!/usr/bin/env bash
# Panel database backup (server side) real-machine acceptance (server-backup-design.md,
# acceptance-checklist "Panel database backup" section): environment setup.
#
# Form (all local, ports 19995/19996, avoiding guac 19990 / traefik 19991 /
# logs 19992 / services 19993 / jobs 19994): the backup chain depends only on the server itself
# (VACUUM INTO + directory scan + timer loop); no agent, no systemd, no containers,
# no sudo. Extra dependency: sqlite3 (acceptance requires reopening the artifacts with sqlite3 to spot-check table data).
# Timer-path evidence must wait for the real binary's 1h tick (serverBackupTick=time.Hour is not
# injectable); two instances run in parallel (retention=1 / retention=0) — one wait proves both rows.
# Artifacts (.acceptance/server-backup/, gitignored).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SB_DIR="${REPO_ROOT}/.acceptance/server-backup"

command -v go >/dev/null || { echo "ERROR: 需要 go 工具链" >&2; exit 1; }
command -v sqlite3 >/dev/null || { echo "ERROR: 需要 sqlite3（产物完整性抽查）" >&2; exit 1; }
for port in 19995 19996; do
    if ss -ltn "( sport = :${port} )" 2>/dev/null | grep -q "${port}"; then
        echo "ERROR: 端口 ${port} 已被占用（上一轮实例未停？先跑 stop-server.sh）" >&2
        exit 1
    fi
done

mkdir -p "${SB_DIR}"/{logs,evidence}

{
    echo "date: $(date -Is)"
    echo "go: $(go version)"
    echo "sqlite3: $(sqlite3 --version | awk '{print $1}')"
    echo "ports 19995/19996: free"
} > "${SB_DIR}/evidence/setup.log"

echo "== 验收环境就绪 =="
cat "${SB_DIR}/evidence/setup.log"
