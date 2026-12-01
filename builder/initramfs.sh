#!/bin/sh
# Assemble the initramfs: static busybox, the static e2fsprogs tools the
# init needs for the upper, and our init, as a newc cpio. Everything the
# boot path needs comes built into the from-source kernel; busybox is the
# shell and mount, e2fsprogs the filesystem tools (busybox's mke2fs applet
# cannot create journals — see e2fsprogs.sh).
set -eu

OUT="${1:?usage: initramfs.sh /out/initrd.cpio}"
mkdir -p "$(dirname "$OUT")"

rm -rf /tmp/initramfs
mkdir -p /tmp/initramfs/bin /tmp/initramfs/sbin
cp /scripts/initramfs-init /tmp/initramfs/init
cp /usr/bin/busybox /tmp/initramfs/bin/busybox
cp /e2fsprogs/mke2fs /e2fsprogs/tune2fs /e2fsprogs/e2fsck /tmp/initramfs/sbin/
(cd /tmp/initramfs && find . | cpio -H newc -o > "$OUT")
