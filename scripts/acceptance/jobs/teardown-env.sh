#!/usr/bin/env bash
# Job execution acceptance: tear down the environment (the cockpit instance is cleaned up by stop-server.sh).
# No units/containers/temporary fixtures; only a backstop cleaning up leftover sleeps from probe timeout scenarios
# (on the normal path the agent already SIGKILLs the process group; this is insurance for abnormal probe interruption)
# The .acceptance/jobs/evidence/ directory is kept; clean it up manually after review
set -euo pipefail

if pgrep -f "sleep 297" >/dev/null 2>&1; then
    pkill -f "sleep 297" && echo "killed stray sleep 297" || true
fi
pkill -f "cockpit-agent start -server ws://127.0.0.1:19994" >/dev/null 2>&1 \
    && echo "killed stray agent" || true

echo "done（.acceptance/jobs 下的证据文件保留，确认后手动清理）"
