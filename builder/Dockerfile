# clankerbox builder. Four stages: kernel, rootfs, e2fsprogs, initramfs
# (which consumes the e2fsprogs stage's output); each installs deps, copies
# the recipe(s) it runs, runs them. The command logic and its reasoning live
# in the builder/*.sh recipes; this file is wiring only. The CLI is NOT
# built here — it is the binary that drives this build (shipped via
# `go install`, with these recipes embedded by builder/recipes.go). The
# final stage is exported with `buildx build --output`, so nothing is ever
# loaded into the image store. The kernel and e2fsprogs stages build on
# cached source trees (the kernel stage also on ccache) in the named buildx
# builder — those caches outlive `clankerbox prune` (which only GCs
# versions/); clear them only by removing the builder itself, see AGENTS.md.
#
# No `# syntax=` directive on purpose: it forces a registry resolve of a
# floating frontend tag on EVERY build (and fails outright when the network
# is down, breaking warm-cache offline rebuilds). The docker-container
# driver's built-in dockerfile frontend supports the cache mounts and
# multi-stage export we use.

ARG DEBIAN_IMAGE=debian:trixie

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
COPY builder/rootfs.sh builder/squashfs-postinstall.sh /scripts/
RUN /scripts/rootfs.sh /out/rootfs.squashfs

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
COPY --from=kernel    /out/vmlinux         /vmlinux
COPY --from=rootfs    /out/rootfs.squashfs /rootfs.squashfs
COPY --from=initramfs /out/initrd.cpio     /initrd.cpio
