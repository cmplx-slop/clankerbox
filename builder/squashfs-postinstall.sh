#!/bin/sh
# Debian rootfs hook, run by mmdebstrap with the chroot as $1. The shared
# guest shaping lives in guest-shape.sh; this file is the Debian-specific
# network plane only (ifupdown + isc-dhcp-client from the minbase list).
set -eu

. /scripts/guest-shape.sh

# eth0 comes from vmgate's userspace gateway via DHCP; net.ifnames=0 on the
# kernel cmdline keeps the name stable on virtio-mmio.
cat > "$1/etc/network/interfaces" <<'EOF'
auto lo
iface lo inet loopback

allow-hotplug eth0
iface eth0 inet dhcp
EOF

echo "# managed by dhclient over vmgate; blank on purpose" > "$1/etc/resolv.conf"
rm -rf "$1/var/run"
