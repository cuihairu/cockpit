#!/usr/bin/env bash
# Agent file backup acceptance: tear down the environment (the instance is cleaned up by stop-server.sh).
# No units/containers; the fixture's large files (256MB random sample) live in .acceptance/agent-backup/work,
# and are kept as evidence alongside the instance before manual cleanup.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"

# Fallback: an aborted probe may leave server/agent receiver processes behind (matched exactly against this round's config paths)
pkill -f "cockpit server -config ${REPO_ROOT}/.acceptance/agent-backup/instance/cockpit.yaml" >/dev/null 2>&1 \
    && echo "killed stray server" || true
pkill -f "cockpit-agent start -server ws://127.0.0.1:19998" >/dev/null 2>&1 \
    && echo "killed stray agent" || true

echo "done（.acceptance/agent-backup 下的证据保留，确认后手动清理）"
