#!/bin/sh
# Run xrdp in a systemd-less container: sesman first, xrdp in the foreground
set -e
mkdir -p /var/run/xrdp
rm -f /var/run/xrdp/*.pid 2>/dev/null || true
xrdp-sesman --nodaemon &
sleep 1
exec xrdp -n
