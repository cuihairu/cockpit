#!/usr/bin/env bash
# Notification channel acceptance: tear down the environment (instance and receiver are cleaned up by stop-server.sh).
# Only a backstop cleaning up processes possibly left behind after a probe interruption (exact matching on paths/ports unique to the acceptance instance,
# never touching other acceptance domains or user processes)
# The .acceptance/notify/evidence/ directory is kept; clean it up manually after review
set -euo pipefail
if pkill -f "cockpit server -config .*/notify/instance/cockpit.yaml" >/dev/null 2>&1; then
    echo "killed stray notify server"
fi
if pkill -f "webhook_receiver.py notify-accept-secret" >/dev/null 2>&1; then
    echo "killed stray webhook receiver"
fi
echo "done（.acceptance/notify 下的证据文件保留，确认后手动清理）"
