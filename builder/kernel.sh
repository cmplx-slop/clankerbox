#!/bin/bash
# Build a vmlinux for the microVM, from source, inside the builder stage.
# The git tree and ccache live on buildkit cache mounts, so `clankerbox
# update` with an unchanged kernel config is a link step, not a rebuild.
set -euo pipefail

# Everything the build depends on is a pinned constant here: the recipe
# files' content is what defines the artifact hash (builder.Hash), so
# floating refs would break "one hash, one artifact set".
KERNEL_REF="v6.18"
KERNEL_CONFIG_URL="https://raw.githubusercontent.com/firecracker-microvm/firecracker/v1.18.0/resources/guest_configs/microvm-kernel-ci-x86_64-6.18.config"
KERNEL_CONFIG_SHA256="ba22401a0c7292a4c024ebcd10a562d4a1f1bfd2faed671406d3b159c0cf5215"
OUT="${1:?usage: kernel.sh /out/vmlinux}"

# ccache in front of the compiler; the cache dir is a cache mount.
export PATH="/usr/lib/ccache:$PATH"

SRC="/src/${KERNEL_REF}"
if [ ! -e "$SRC/.git" ]; then
    git clone --depth 1 --branch "$KERNEL_REF" \
        https://git.kernel.org/pub/scm/linux/kernel/git/stable/linux.git "$SRC"
fi

cd "$SRC"
wget -q "$KERNEL_CONFIG_URL" -O .config
echo "$KERNEL_CONFIG_SHA256  .config" | sha256sum -c --quiet - || {
    echo "kernel base config no longer matches its pinned sha256" >&2
    exit 1
}

# We build `make vmlinux` only — no modules exist afterwards — so everything
# the boot path and the 9p share need must be built-in, not =m. The
# firecracker CI configs deliberately leave 9p out; scripts/config's CLI has
# drifted across kernel versions (no --builtin in 6.18), so rewrite .config
# directly and let olddefconfig settle it. The check below fails the build if
# any of it silently disappears.
force_y() {
    for sym in "$@"; do
        if grep -q "^CONFIG_${sym}=m$" .config; then
            sed -i "s/^CONFIG_${sym}=m\$/CONFIG_${sym}=y/" .config
        elif grep -q "^# CONFIG_${sym} is not set\$" .config; then
            sed -i "s/^# CONFIG_${sym} is not set\$/CONFIG_${sym}=y/" .config
        elif ! grep -q "^CONFIG_${sym}=" .config; then
            echo "CONFIG_${sym}=y" >> .config
        fi
    done
}

force_y VIRTIO VIRTIO_MMIO VIRTIO_MMIO_CMDLINE_DEVICES NET_9P NET_9P_VIRTIO 9P_FS \
        SQUASHFS SQUASHFS_XZ EXT4_FS OVERLAY_FS
make olddefconfig

# Fail loudly instead of building a kernel that cannot mount the share:
# a silent config drop is exactly the "fucky firecracker kernel" failure mode.
for sym in NET_9P NET_9P_VIRTIO 9P_FS SQUASHFS EXT4_FS OVERLAY_FS VIRTIO_MMIO VIRTIO_MMIO_CMDLINE_DEVICES; do
    grep -q "^CONFIG_${sym}=y$" .config || {
        echo "kernel config lost CONFIG_${sym} (want =y)" >&2
        exit 1
    }
done
make -j"$(nproc)" vmlinux

mkdir -p "$(dirname "$OUT")"
cp vmlinux "$OUT"
