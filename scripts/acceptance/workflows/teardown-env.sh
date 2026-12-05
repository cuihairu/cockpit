#!/usr/bin/env bash
# Workflow orchestration acceptance: tear down the environment (the cockpit instance is cleaned up by stop-server.sh).
# No units/containers/temporary fixtures; only a fallback cleanup of possible stray sleeps from a canceled probe scenario
# (in-flight sleep steps finish naturally on the normal path; this is a safety net for abnormal probe interruption)
# the evidence directory .acceptance/workflows/evidence/ is kept; clean it up manually after review
set -euo pipefail

if pgrep -f "sleep 12" >/dev/null 2>&1; then
    pkill -f "sleep 12" && echo "killed stray sleep 12" || true
fi
pkill -f "cockpit-agent start -server ws://127.0.0.1:20010" >/dev/null 2>&1 \
    && echo "killed stray agent" || true

echo "done（.acceptance/workflows 下的证据文件保留，确认后手动清理）"
