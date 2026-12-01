#!/bin/sh
# Arch rootfs hook, run by rootfs-arch.sh with the pacman -r tree as $1.
# Shared shaping comes from guest-shape.sh; this file is the Arch-specific
# network plane (systemd-networkd instead of ifupdown) plus the unit
# enabling an installer would normally do.
set -eu

. /scripts/guest-shape.sh

# Arch has no ifupdown: systemd-networkd does the DHCP against vmgate's
# gateway. net.ifnames=0 on the kernel cmdline keeps the name eth0.
# UseDNS=true makes networkd write whatever DNS the lease carries into
# resolv.conf — dhclient-equivalent on the Debian flavor.
mkdir -p "$1/etc/systemd/network"
cat > "$1/etc/systemd/network/10-eth0.network" <<'EOF'
[Match]
Name=eth0

[Network]
DHCP=yes

[DHCP]
UseDNS=true
EOF

# Enable the units the boot needs by hand: which preset-driven units end up
# enabled depends on which hooks fire during the pacman transaction, and
# networkd in particular cannot be trusted to be (Arch's installer enables
# it as a deliberate step). ln -sf is idempotent against anything already
# enabled. serial-getty@ttyS0 comes free (the getty generator creates it
# from console= on the kernel cmdline); udevd and networkd do not.
mkdir -p "$1/etc/systemd/system/sysinit.target.wants" \
         "$1/etc/systemd/system/multi-user.target.wants"
ln -sf /usr/lib/systemd/system/systemd-udevd.service \
    "$1/etc/systemd/system/sysinit.target.wants/systemd-udevd.service"
ln -sf /usr/lib/systemd/system/systemd-networkd.service \
    "$1/etc/systemd/system/multi-user.target.wants/systemd-networkd.service"

# pacman leaves the build machine's identity behind; an empty machine-id
# makes systemd generate a fresh one on first boot.
: > "$1/etc/machine-id"
rm -f "$1/var/lib/dbus/machine-id"

echo "# managed by systemd-networkd over vmgate" > "$1/etc/resolv.conf"
