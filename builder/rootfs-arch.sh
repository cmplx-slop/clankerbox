#!/bin/sh
# Build the Arch guest root: the pacman `base` metapackage (carries no
# kernel) plus the handful of tools an agent session needs, written
# straight into a squashfs. Like the Debian flavor it is read-only; all
# mutable state lands in the env's journaled upper.
#
# Reproducibility note: the artifact hash pins the RECIPE, not the package
# set — the same recipe bakes whatever the mirrors serve at the time (Arch
# is rolling; the Dockerfile digest pin freezes only the base image under
# pacman). Once filed, a version dir's squashfs never changes, and env
# pins ride that.
set -eu

OUT="${1:?usage: rootfs-arch.sh /out/rootfs-arch.squashfs}"
ROOT=/archroot
mkdir -p "$(dirname "$OUT")" "$ROOT"

# Egress from build containers flakes on some hosts (DNS timeouts, stalled
# mirror connections). pacman resumes .part downloads, so retrying a failed
# transaction is cheap.
retry() {
    n=0
    until "$@"; do
        n=$((n + 1))
        if [ "$n" -ge 3 ]; then
            echo "rootfs-arch: failed after 3 tries (host egress?): $*" >&2
            return 1
        fi
        sleep 15
    done
}

# The fresh base image ships no sync db.
retry pacman -Sy --noconfirm

# squashfs tools + the keyring payload (pacman-key later reads
# /usr/share/pacman/keyrings from THIS host); pacstrap stays unused (see
# below), so arch-install-scripts is not needed.
retry pacman -S --noconfirm --needed squashfs-tools archlinux-keyring

# `base` is a metapackage (pacman 6 retired package groups — `pacman -Sgq
# base` finds nothing, an error easy to misread as a broken db sync). It
# pulls in NO kernel: base has never carried one (installers add `linux
# linux-firmware` deliberately), which is exactly what we want — no
# removal dance needed.
#
# pacstrap v32 is unusable here: it always chroots (the -d flag is gone)
# and its chroot_setup mounts devtmpfs, which Docker's default container
# refuses. Drive pacman directly; -Sy must run against the target (pacman
# -r relocates DBPath under the sysroot, so host dbs are invisible to it).
# Default transaction hooks still fire (alpm chroots them; most self-skip
# in-chroot) — CA-bundle rebuild and ldconfig come free. --noscriptlet
# skips per-package .install files; the one that matters, archlinux-
# keyring's keyring populate, is redone by hand below.
#
# pacman -r does NOT unpack %config files (/etc/pacman.conf) into the
# target — alpm resolves config collisions against the host — which is
# why pacstrap copies the host config afterwards; do the same, plus the
# mirrorlist.
mkdir -p "$ROOT/var/lib/pacman" "$ROOT/dev" /pkgcache
# alpm's hook chroot mounts no devtmpfs either, and no package owns /dev
# nodes (it is tmpfs at runtime); running the hooks against this empty
# /dev, they failed on /dev/null without these.
mknod "$ROOT/dev/null" c 1 3
mknod "$ROOT/dev/zero" c 1 5
mknod "$ROOT/dev/random" c 1 8
mknod "$ROOT/dev/urandom" c 1 9
retry pacman -r "$ROOT" --cachedir=/pkgcache --noscriptlet \
    -Sy --noconfirm base curl git iproute2 iputils procps-ng
cp /etc/pacman.conf "$ROOT/etc/pacman.conf"
cp /etc/pacman.d/mirrorlist "$ROOT/etc/pacman.d/mirrorlist"

# Give the guest a working pacman: its trust db (archlinux-keyring's
# populate scriptlet was skipped by --noscriptlet). Run host-side:
# populate uses bash process substitution (/dev/fd), which does not exist
# in a chroot without proc mounted.
pacman-key --gpgdir "$ROOT/etc/pacman.d/gnupg" --init
pacman-key --gpgdir "$ROOT/etc/pacman.d/gnupg" --populate archlinux

sh /scripts/arch-postinstall.sh "$ROOT"

# xz compression: SQUASHFS_XZ is a forced built-in of our kernel.
mksquashfs "$ROOT" "$OUT" -noappend -comp xz
