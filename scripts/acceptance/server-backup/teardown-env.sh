#!/usr/bin/env bash
# Panel database backup acceptance: tear down the environment (instances cleaned by stop-server.sh).
# No units/containers/cron fixtures; just a best-effort cleanup of instance processes possibly left behind if the probe was interrupted
# (matched precisely by the acceptance instance config path, never touching other acceptance domains or user processes)
# Evidence dir .acceptance/server-backup/evidence/ is kept; clean up manually once confirmed
set -euo pipefail
for inst in a b; do
    if pkill -f "cockpit server -config .*/instance-${inst}/cockpit.yaml" >/dev/null 2>&1; then
        echo "killed stray instance-${inst}"
    fi
done
echo "done（.acceptance/server-backup 下的证据文件保留，确认后手动清理）"
