#!/bin/sh
# The distro-independent half of guest shaping, sourced by each rootfs
# hook (squashfs-postinstall.sh for Debian, arch-postinstall.sh for Arch)
# with the chroot as $1. Everything here works the same on any systemd
# distro; the network plane differs per distro and stays in the hooks.
set -eu

# ---- serial console: autologin root, entry script is the shell ------------
mkdir -p "$1/etc/systemd/system/serial-getty@ttyS0.service.d"
cat > "$1/etc/systemd/system/serial-getty@ttyS0.service.d/autologin.conf" <<'EOF'
[Service]
ExecStart=
ExecStart=-/sbin/agetty --autologin root --noclear %I $TERM
EOF

mkdir -p "$1/etc/systemd/system"
for n in 1 2 3 4 5 6; do
    ln -sf /dev/null "$1/etc/systemd/system/getty@tty${n}.service"
done
ln -sf /dev/null "$1/etc/systemd/system/autovt@.service"

cat > "$1/usr/local/bin/clankerbox-entry" <<'ENTRY'
#!/bin/sh
# clankerbox guest entry. This is root's login shell on ttyS0: getty autologs
# in and lands here. If the host queued a command in the run channel, run it
# with this terminal as its tty; otherwise drop into an interactive shell.
#
# Either way, when it ends we write the exit code through the 9p run channel
# and power off. The write lands on the host's filesystem immediately; the
# host CLI treats the appearance of the exitcode file as "the guest is done"
# and waits for this poweroff — an ACPI S5 request the microvm machine
# honors by exiting QEMU — before doing anything else.
#
# Re-entry trap: being root's login shell also makes this script $SHELL, and
# coding agents resolve their shell tool through $SHELL (opencode execs
# "$SHELL" -c "<command>", as do claude-code and codex) — so every tool call
# a session runs lands back here. Only the FIRST entry of a boot is the run
# session: it claims that role with an atomic mkdir, and every later
# invocation must act as a plain shell — never touch the run channel, never
# power off. A session that powered off from its first tool call is this
# trap (observed: opencode's shell command re-entered the entry, which
# re-ran exec.sh and wrote the exitcode mid-run).

RUN=/run/clankerbox
# (Errs toward plain bash if mkdir itself fails; under systemd /run is always
# a fresh writable tmpfs, and a plain bash is recoverable while a stray
# exitcode is not.)
if ! mkdir /run/clankerbox.session 2>/dev/null; then
    exec bash "$@"
fi

# Give the session a real shell to hand out: agents that copy $SHELL into
# their tools' environments then exec bash, not this script. (Anything that
# instead resolves the shell via /etc/passwd lands here and is made inert by
# the marker below — the marker is what carries this.)
export SHELL=/bin/bash

if [ -f "$RUN/exec.sh" ]; then
    sh "$RUN/exec.sh"
    code=$?
else
    bash -l
    code=$?
fi

# The exitcode file is the host's cue that the run is over — not a kill
# signal. The host waits for the poweroff below to exit QEMU on its own, so
# the shutdown umounts finish before any teardown, and only intervenes if
# the guest stalls. Flush the guest's block devices BEFORE writing the cue,
# so everything the command wrote is already on disk when the host starts
# its teardown clock.
sync

printf '%s' "$code" > "$RUN/exitcode" 2>/dev/null || true
poweroff 2>/dev/null || reboot -f 2>/dev/null || true
ENTRY
chmod 755 "$1/usr/local/bin/clankerbox-entry"

# Distro spellings differ: Debian says /bin/bash, Arch /usr/bin/bash.
sed -i -e 's|^root:\(.*\):/bin/bash$|root:\1:/usr/local/bin/clankerbox-entry|' \
       -e 's|^root:\(.*\):/usr/bin/bash$|root:\1:/usr/local/bin/clankerbox-entry|' "$1/etc/passwd"
# Fail the build if that substitution ever misses (a distro changing root's
# shell): a silent no-op means the entry never runs and every run hangs.
grep -q ':/usr/local/bin/clankerbox-entry$' "$1/etc/passwd" || {
    echo "guest-shape: root's shell was not rewritten in /etc/passwd" >&2
    exit 1
}

# ---- 9p mounts: the shared workdir and the run channel ---------------------
# The host always exports both. nofail keeps boot moving even if an export is
# missing (e.g. hand-crafted qemu invocations). No _netdev: 9p rides
# virtio-mmio, not the network, and offline runs have no NIC to wait on.
cat > "$1/etc/fstab" <<'EOF'
proc        /proc             proc  defaults               0 0
shared      /shared           9p    trans=virtio,version=9p2000.L,nofail 0 0
clankerbox  /run/clankerbox   9p    trans=virtio,version=9p2000.L,nofail 0 0
EOF
mkdir -p "$1/shared" "$1/run/clankerbox"

# ---- identity and headroom for the agent runtimes --------------------------
echo "clankerbox" > "$1/etc/hostname"
# the profile.d marker the guest entry and future provisioning read
cat > "$1/etc/profile.d/clankerbox.sh" <<'EOF'
export CLANKERBOX_SHARED=/shared
EOF
