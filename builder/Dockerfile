# clankerbox builder. Five stages: kernel, two rootfs flavors (Debian and
# Arch), e2fsprogs, initramfs (which consumes the e2fsprogs stage's
# output); each installs deps, copies the recipe(s) it runs, runs them. The
# command logic and its reasoning live in the builder/*.sh recipes; this
# file is wiring only. The CLI is NOT built here — it is the binary that
# drives this build (shipped via `go install`, with these recipes embedded
# by builder/recipes.go). The final stage is exported with
# `buildx build --output`, so nothing is ever loaded into the image store.
# The kernel and e2fsprogs stages build on cached source trees (the kernel
# stage also on ccache) in the named buildx builder — those caches outlive
# `clankerbox prune` (which only GCs versions/); clear them only by
# removing the builder itself, see AGENTS.md.
#
# No `# syntax=` directive on purpose: it forces a registry resolve of a
# floating frontend tag on EVERY build (and fails outright when the network
# is down, breaking warm-cache offline rebuilds). The docker-container
# driver's built-in dockerfile frontend supports the cache mounts and
# multi-stage export we use.

ARG DEBIAN_IMAGE=debian:trixie
# Digest-pinned: Arch is rolling, and this is the only lever keeping the
# BASE IMAGE's content from moving under the recipe (the package set pacman
# serves still floats at bake time — see rootfs-arch.sh).
ARG ARCH_IMAGE=archlinux@sha256:2c5ac1ad1892a11f26b77c0de62d15556ab4b11e97c166db9706f13e35ab77a7

# ---- kernel: vmlinux from git ----------------------------------------
FROM $DEBIAN_IMAGE AS kernel
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates git wget build-essential ccache bc bison flex \
      libssl-dev libelf-dev libncurses-dev dwarves \
 && rm -rf /var/lib/apt/lists/*
COPY builder/kernel.sh /scripts/kernel.sh
RUN --mount=type=cache,target=/root/.cache/ccache \
    --mount=type=cache,target=/src \
    /scripts/kernel.sh /out/vmlinux

# ---- rootfs: Debian minbase -> squashfs -------------------------------
FROM $DEBIAN_IMAGE AS rootfs
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates mmdebstrap squashfs-tools-ng \
 && rm -rf /var/lib/apt/lists/*
COPY builder/rootfs.sh builder/squashfs-postinstall.sh builder/guest-shape.sh /scripts/
RUN /scripts/rootfs.sh /out/rootfs-debian.squashfs

# ---- rootfs: Arch base (no kernel) -> squashfs --------------------------
# All pacman work lives in the recipe: one sync, one flaky-egress window,
# and one layer whose failure message points at the real problem.
FROM $ARCH_IMAGE AS rootfs-arch
COPY builder/rootfs-arch.sh builder/arch-postinstall.sh builder/guest-shape.sh /scripts/
RUN /scripts/rootfs-arch.sh /out/rootfs-arch.squashfs

# ---- e2fsprogs: static mkfs/tune/fsck for the initramfs ---------------
FROM $DEBIAN_IMAGE AS e2fsprogs
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates wget build-essential \
 && rm -rf /var/lib/apt/lists/*
COPY builder/e2fsprogs.sh /scripts/e2fsprogs.sh
RUN --mount=type=cache,target=/src /scripts/e2fsprogs.sh /out

# ---- initramfs: busybox + e2fsprogs + init -> cpio ---------------------
FROM $DEBIAN_IMAGE AS initramfs
RUN apt-get update \
 && apt-get install -y --no-install-recommends busybox-static cpio \
 && rm -rf /var/lib/apt/lists/*
COPY builder/initramfs.sh builder/initramfs-init /scripts/
COPY --from=e2fsprogs /out /e2fsprogs
RUN /scripts/initramfs.sh /out/initrd.cpio

# ---- export ------------------------------------------------------------
FROM scratch AS artifacts
COPY --from=kernel      /out/vmlinux                /vmlinux
COPY --from=rootfs      /out/rootfs-debian.squashfs /rootfs-debian.squashfs
COPY --from=rootfs-arch /out/rootfs-arch.squashfs   /rootfs-arch.squashfs
COPY --from=initramfs   /out/initrd.cpio            /initrd.cpio
