#!/bin/sh
# Build the guest's read-only root: Debian trixie minbase plus the handful
# of packages an agent session needs (git, curl, iproute2, dhcp), written
# straight into a squashfs — no intermediate root dir, no tarball.
# --customize points at the shaping script (autologin, entry, fstab).
set -eu

OUT="${1:?usage: rootfs.sh /out/rootfs.squashfs}"
mkdir -p "$(dirname "$OUT")"

mmdebstrap trixie \
    --variant=minbase \
    --include systemd-sysv,ca-certificates,iproute2,iputils-ping,udev,isc-dhcp-client,ifupdown,dbus,curl,git,nano,procps \
    --format=squashfs \
    --arch=amd64 \
    --customize=/scripts/squashfs-postinstall.sh \
    "$OUT"
