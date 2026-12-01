#!/bin/bash
# Build a static e2fsprogs for the initramfs: mke2fs, tune2fs, e2fsck.
# The busybox mke2fs applet cannot create journals — it silently accepts and
# ignores -j (rc 0!) — so an upper formatted with it is a journal-less
# ext2-flavored fs whose multi-block metadata updates are not atomic; lost
# in-flight writes gave observed "deleted inode referenced" corruption.
# LDFLAGS=-static yields binaries that need nothing but themselves in the
# cpio. The tarball rides the shared /src cache mount; the checksum guard
# re-downloads if it was ever truncated.
set -euo pipefail

E2FSPROGS_VERSION="1.47.2"
E2FSPROGS_SHA256="7a959221c1b1cc6e28b7d7a4e204a2ffd8ec6d8a2de4461c482b64c5f4463cca"
OUT="${1:?usage: e2fsprogs.sh /out}"

SRC=/src
NAME=e2fsprogs-$E2FSPROGS_VERSION
cd "$SRC"
if ! echo "$E2FSPROGS_SHA256  $NAME.tar.gz" | sha256sum -c --quiet --status -; then
    wget -q "https://www.kernel.org/pub/linux/kernel/people/tytso/e2fsprogs/v$E2FSPROGS_VERSION/$NAME.tar.gz" -O "$NAME.tar.gz"
    echo "$E2FSPROGS_SHA256  $NAME.tar.gz" | sha256sum -c -
fi
tar xf "$NAME.tar.gz"
cd "$NAME"
# --disable-fsck drops only the generic /sbin/fsck dispatcher wrapper, not
# e2fsck itself (separate build dir). resize2fs is deliberately NOT disabled
# — M3's env resize wants it guest-side (see plan.md) — but it is not in
# the copy list below until that lands.
# Flag-name traps, stepped in once: mke2fs -C is the CLUSTER size (bigalloc);
# the forced-check knobs are tune2fs -c (max mount count) and -i (interval),
# while tune2fs -C sets the current mount COUNT and -I the INODE SIZE. The
# ext4 defaults are already -1/0 (checks disabled), so no hygiene flags are
# needed anywhere — e2fsck, not the mount-count policy, is what clears the
# kernel's "mounting unchecked fs" warning.
LDFLAGS=-static ./configure --disable-nls --disable-e2initrd-helper --disable-fsck \
    --disable-imager >/dev/null
make -j"$(nproc)" >/dev/null

mkdir -p "$OUT"
cp misc/mke2fs misc/tune2fs e2fsck/e2fsck "$OUT/"
