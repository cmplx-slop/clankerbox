#!/bin/sh
# Build the guest's read-only root, Debian flavor: trixie minbase plus the
# handful of packages an agent session needs (git, curl, iproute2, dhcp),
# written straight into a squashfs — no intermediate root dir, no tarball.
# --customize points at the shaping hook (network plane; the shared guest
# shaping is sourced from guest-shape.sh).
set -eu

OUT="${1:?usage: rootfs.sh /out/rootfs-debian.squashfs}"
mkdir -p "$(dirname "$OUT")"

mmdebstrap trixie \
    --variant=minbase \
    --include systemd-sysv,ca-certificates,iproute2,iputils-ping,udev,isc-dhcp-client,ifupdown,dbus,curl,git,nano,procps \
    --format=squashfs \
    --arch=amd64 \
    --customize=/scripts/squashfs-postinstall.sh \
    "$OUT"
