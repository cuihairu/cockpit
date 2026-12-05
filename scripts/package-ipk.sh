#!/usr/bin/env bash
# package-ipk.sh assembles an OpenWrt .ipk package (ar archive: debian-binary +
# control.tar.gz + data.tar.gz) and a companion tar.gz manual distribution package.
#
# Usage: package-ipk.sh <binary> <openwrt-arch> <version> <out-dir>
#   binary       the cross-compiled cockpit-agent binary
#   openwrt-arch opkg arch name (mipsel/mips/aarch64_generic/...)
#                matching the output of `opkg print-architecture`
#   version      package version (nightly uses a date, e.g. 0.1.0-20260920)
#   out-dir      artifact directory
#
# Artifacts:
#   <out-dir>/cockpit-agent_<version>_<arch>.ipk
#   <out-dir>/cockpit-agent-openwrt-<arch>.tar.gz

set -euo pipefail

binary=$1
arch=$2
version=$3
out_dir=$4

if [ ! -x "$binary" ]; then
    echo "error: binary not found or not executable: $binary" >&2
    exit 1
fi

mkdir -p "$out_dir"
pkg_root=$(mktemp -d)
trap 'rm -rf "$pkg_root"' EXIT

# ---- data.tar.gz: target-machine file tree (root = /) ----
install -D -m 0755 "$binary" "$pkg_root/data/usr/bin/cockpit-agent"
install -D -m 0755 "$(dirname "$0")/openwrt/cockpit-agent.init" \
    "$pkg_root/data/etc/init.d/cockpit-agent"
install -D -m 0644 "$(dirname "$0")/openwrt/cockpit-agent.conf" \
    "$pkg_root/data/etc/config/cockpit-agent"

tar -C "$pkg_root/data" --owner=0 --group=0 --mtime='@0' -czf "$pkg_root/data.tar.gz" .

# ---- control.tar.gz ----
cat > "$pkg_root/control" <<EOF
Package: cockpit-agent
Version: $version
Architecture: $arch
Section: net
Priority: optional
Maintainer: cuihairu <cuihairu@users.noreply.github.com>
Depends:
Provides: cockpit-agent
Description: Cockpit Agent - personal hybrid infrastructure agent.
 Personal infrastructure monitoring agent; connects to a Cockpit
 server over WebSocket. Pure static Go binary, no runtime deps.
EOF

# conffiles: user config preserved across upgrades
echo /etc/config/cockpit-agent > "$pkg_root/conffiles"

# postinst: self-enable and print config instructions on real-machine installs (not in a chroot build environment)
cat > "$pkg_root/postinst" <<'EOF'
#!/bin/sh
[ -n "${IPKG_INSTROOT:-}" ] && exit 0
/etc/init.d/cockpit-agent enable
echo "cockpit-agent installed. Configure then start:"
echo "  uci set cockpit-agent.main.server='wss://<your-server>/ws'"
echo "  uci set cockpit-agent.main.secret='<secret>'"
echo "  uci commit cockpit-agent && /etc/init.d/cockpit-agent start"
exit 0
EOF
chmod 0755 "$pkg_root/postinst"

tar -C "$pkg_root" --owner=0 --group=0 --mtime='@0' -czf "$pkg_root/control.tar.gz" \
    control conffiles postinst

# ---- ipk: ar archive; debian-binary must be the first member ----
echo "2.0" > "$pkg_root/debian-binary"
ipk="$out_dir/cockpit-agent_${version}_${arch}.ipk"
ar rc "$ipk" "$pkg_root/debian-binary" "$pkg_root/control.tar.gz" "$pkg_root/data.tar.gz"

# ---- tar.gz manual distribution package (scp to the machine and unpack to use) ----
tgz="$out_dir/cockpit-agent-openwrt-${arch}.tar.gz"
tar -C "$pkg_root/data" --owner=0 --group=0 --mtime='@0' -czf "$tgz" .

echo "OK: $ipk"
echo "OK: $tgz"
