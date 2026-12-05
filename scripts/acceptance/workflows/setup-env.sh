#!/usr/bin/env bash
# Workflow orchestration real-machine acceptance (workflow-design.md M1, acceptance-checklist "Workflow
# Orchestration" section): environment setup.
#
# Shape (all local, port 20010, clear of the existing 1999x/2000x port ranges): the Workflow chain
# only needs server + an online agent + agent-side sh -- no systemd unit, no containers, no sudo.
# Environment checks cover only build tools and port occupancy.
# Artifacts (.acceptance/workflows/, gitignored).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
WF_DIR="${REPO_ROOT}/.acceptance/workflows"

command -v go >/dev/null || { echo "ERROR: 需要 go 工具链" >&2; exit 1; }
if ss -ltn "( sport = :20010 )" 2>/dev/null | grep -q 20010; then
    echo "ERROR: 端口 20010 已被占用（上一轮实例未停？先跑 stop-server.sh）" >&2
    exit 1
fi

mkdir -p "${WF_DIR}"/{logs,evidence} "${WF_DIR}"/instance/{data,bin,logs}

command -v sh >/dev/null || { echo "ERROR: 需要 sh（agent.exec 经 sh -c 执行）" >&2; exit 1; }

{
    echo "date: $(date -Is)"
    echo "go: $(go version)"
    echo "sh: $(command -v sh)"
    echo "port 20010: free"
} > "${WF_DIR}/evidence/setup.log"

echo "== 验收环境就绪 =="
cat "${WF_DIR}/evidence/setup.log"
