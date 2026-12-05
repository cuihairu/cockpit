#!/usr/bin/env bash
# Notification channel real-machine acceptance (acceptance-checklist "Notification channels" row: configure at
# least one channel and verify delivery with the "test notification" button): environment setup.
#
# Form (all local): server :19997 (avoiding guac 19990 / traefik 19991 /
# logs 19992 / services 19993 / jobs 19994 / server-backup 19995/19996) +
# webhook receiver 127.0.0.1:9700/hook (scripts/acceptance/webhook_receiver.py,
# validates X-Cockpit-Secret). A second webhook channel pointing at dead port 9799 is also configured as the
# "per-channel delivery failure display" sample (the failure surface without killing any process). No systemd,
# no containers, no sudo, no cloud credentials (ntfy/telegram cloud delivery not verified, noted inline).
# Artifacts (.acceptance/notify/, gitignored).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
NT_DIR="${REPO_ROOT}/.acceptance/notify"

command -v go >/dev/null || { echo "ERROR: 需要 go 工具链" >&2; exit 1; }
command -v python3 >/dev/null || { echo "ERROR: 需要 python3（webhook 接收器）" >&2; exit 1; }
for port in 19997 9700 9799; do
    if ss -ltn "( sport = :${port} )" 2>/dev/null | grep -q "${port}"; then
        echo "ERROR: 端口 ${port} 已被占用（9700=上轮接收器未停先跑 stop-server.sh；" \
            "9799 须保持空闲=失败渠道样本）" >&2
        exit 1
    fi
done

mkdir -p "${NT_DIR}"/{logs,evidence}

{
    echo "date: $(date -Is)"
    echo "go: $(go version)"
    echo "python3: $(python3 --version 2>&1)"
    echo "ports 19997/9700/9799: free（9799 保持空闲=失败渠道样本）"
} > "${NT_DIR}/evidence/setup.log"

echo "== 验收环境就绪 =="
cat "${NT_DIR}/evidence/setup.log"
