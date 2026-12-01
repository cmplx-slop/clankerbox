# clankerbox — product spec & field manual

Run coding agents (opencode, Claude Code, Codex, pi, …) inside a tiny local
microVM that shares the current directory into the guest at `/shared`.

```bash
cd some/project
clankerbox here                                        # boots the default env, runs the configured agent on $PWD
clankerbox here -e go                                  # use the "go" env instead
clankerbox here -- nvim .                              # or any other command
```

**Status: M1 ✅, M2 ✅, M3 in progress.** Pre-release: the first release
tag will light up `go install …@latest`; until then, `go install
./cmd/clankerbox` from a checkout. The milestone checklists at the end
carry the evidence and the open edges.

## Design principles

- **No prebuilt binaries.** The CLI is compiled from source by the user's
  go toolchain (`go install`); the artifacts (kernel, rootfs, initramfs)
  are built fresh in a pinned multi-stage Docker build on the user's
  machine, by the CLI itself, on first run.
- **Self-contained CLI.** `go install` of one pure-Go binary (static with
  `CGO_ENABLED=0 go install`) is the complete distribution: the artifact
  build recipes ride inside it (`go:embed`, `builder/recipes.go`), and first
  run synthesizes the Docker build context, builds, files the artifacts,
  and seeds a starter config.
- **x86_64 Linux + KVM for v1.** The qemu `microvm` machine is x86-only.
  `clankerbox doctor` enforces prerequisites; KVM missing is a FAIL in
  doctor (strict for CI) but every boot falls back to TCG with a warning —
  slow, functional (`CLANKERBOX_ALLOW_TCG=1` downgrades the FAIL to WARN).
- **The network boundary is a gateway, not the VM's stack.** `vmgate`
  (github.com/cmplx-slop/vmgate) is a Go module compiled *into* the CLI.
  The guest's only NIC is one socketpair fd that QEMU holds as a stream
  netdev; the host process decides everything that egresses or ingresses.
  Without a `[network]` vpn config the VM boots with **no NIC at all**.
- **Environments are real objects.** Named envs (`go`, `js`, …) with a
  per-env TOML config and a persistent qcow2 upper, **pinned to the artifact
  version they were created from** — `clankerbox update` never mutates an
  env's guest world behind its back; `env rebase` moves it deliberately.
- **Self-healing, never surprising.** Boot repairs filesystems (bounded,
  never reformatting a disk that might hold data), falls back KVM→TCG. But
  destructive commands (`env rm`, `env rebase`) gate on a lock probe plus a
  confirmation that cannot be skipped silently in non-interactive use.
- **Minimal host deps.** To *run*: qemu-system-x86 (≥7.2: stream netdev;
  ≥5.0: microvm machine) + qemu-utils. To *build*: docker + buildx.
  `doctor` checks exactly this set.

## What gets built

| Artifact | From | Notes |
|---|---|---|
| `vmlinux` | kernel **v6.18** (`git.kernel.org` stable tree, depth-1 clone; ref pinned in `builder/kernel.sh`) | base config = Firecracker's CI microvm config **pinned by tag (`v1.18.0`) and sha256**; `force_y` + post-build check force built-in `VIRTIO, VIRTIO_MMIO, VIRTIO_MMIO_CMDLINE_DEVICES, NET_9P, NET_9P_VIRTIO, 9P_FS, SQUASHFS(+XZ), EXT4_FS, OVERLAY_FS` — `make vmlinux` only, **no modules exist**, so a silently dropped symbol means an unmountable share (the build fails loudly instead). `panic=1` rides the kernel cmdline, not the config |
| `rootfs-debian.squashfs` | `mmdebstrap trixie --variant=minbase` (+ `systemd-sysv, ca-certificates, iproute2, iputils-ping, udev, isc-dhcp-client, ifupdown, dbus, curl, git, nano, procps`) | built straight to squashfs, no intermediate dir; guest shaping (autologin, entry script, fstab) is shared via `builder/guest-shape.sh`, Debian's network plane (ifupdown) in `builder/squashfs-postinstall.sh`. **No agents preinstalled** — that's M3 |
| `rootfs-arch.squashfs` | `pacman -r` install of the **`base` metapackage** (no kernel in it) + `curl, git, iproute2, iputils, procps-ng`, on the **digest-pinned** `archlinux` image (`builder/rootfs-arch.sh`) | network plane = systemd-networkd (`builder/arch-postinstall.sh`); boot-critical units (udevd, networkd) linked by hand. Base image digest-pinned, package set floats with the mirror at bake time (Arch is rolling) — env pins keep a guest's root static under that |
| e2fsprogs | source, pinned + sha256-pinned in `builder/e2fsprogs.sh` (1.47.2) | `LDFLAGS=-static` (static glibc): `mke2fs`, `tune2fs`, `e2fsck` go into the initramfs; busybox's applets are not enough (see journal facts) |
| `initrd.cpio` | static busybox + the static e2fsprogs + `/init` from `builder/initramfs-init` (newc cpio, `builder/initramfs.sh`) | no kernel modules inside — drivers are built into our kernel; the init's `modprobe` lines are no-ops there and a lifeline for a distro kernel |
| `clankerbox` | `CGO_ENABLED=0 go install github.com/cmplx-slop/clankerbox/cmd/clankerbox` | version stamped by the go toolchain's VCS/module info |
| vmgate | **Go module dependency** (`github.com/cmplx-slop/vmgate`, pinned in `go.mod`), compiled into the CLI | not vendored, not a separate process |

Builder layout: `builder/Dockerfile` is wiring only (five stages: kernel,
two rootfs flavors, e2fsprogs, initramfs consuming e2fsprogs' output;
exported with `buildx --output`, nothing loaded into the image store — the
CLI is not built in Docker, it is the binary driving the build). One
version carries **all** rootfs flavors: the artifact hash covers every
recipe, so flavor is chosen at boot (flag > env > global config), not per
version. The kernel and
e2fsprogs stages build on source trees + ccache in buildkit **cache mounts
inside the named buildx builder** (`CLANKERBOX_BUILDER`, default
`clankerbox`) — nothing in the CLI clears those caches (`prune` GCs
`versions/`, not the builder). The driver is `cmd/clankerbox/build.go`:
it hashes the embedded recipes (`builder.Hash()` — sha256 over recipe
names + bytes, deliberately NOT the CLI code, so a CLI rebuild never
orphans env pins), stages the context, runs buildx, and files output
under `versions/<hash>/` atomically. `builder/recipes.go` is the embed
seam that carries the recipes into the binary.

## Repository map

- `cmd/clankerbox/` — the product (the `go install` target); the file map
  is the header comment of `cmd/clankerbox/main.go`. `build.go` there is
  the first-run bootstrap: embedded recipes → Docker build → version
  store → starter config.
- `builder/` — Dockerfile + per-artifact recipes (see table above) +
  `recipes.go` (the go:embed seam; its patterns define what counts toward
  the artifact hash).
- `README.md` — public landing page. `plan.md` (this file) — spec and field
  manual. `AGENTS.md` — working rules.

## User model

An **env** = a named, persistent, version-pinned guest filesystem.

| What | Disk | Use |
|---|---|---|
| `default` | `envs/default/disk.qcow2` | auto-created on first plain `here` (its rootfs flavor is asked on a TTY then); plain `here` boots it |
| named (`go`, `js`, …) | `envs/<name>/disk.qcow2` | created by `env create` (wizard or flags) |
| `--ephemeral` | `runs/<id>/disk.img` (raw, sparse) | throwaway guest state; gone with the run dir |

Env names: letters, digits, `-`, `_` (the name must survive the lock-file
sanitizer unchanged). `default` is special (auto-created); `here`/`shell`
resolve **flag `-e` > `default_env` > `"default"`**, and only `default` is
ever created implicitly — a missing named env is an error telling you to
create it.

### Config: one global TOML + one per env

`~/.config/clankerbox/config.toml` (decoder rejects **unknown keys** — typos
fail loudly):

```toml
default_env = ""     # env used without -e; "" -> "default"
rootfs = "debian"    # guest distro for the read-only root: debian | arch
memory = "2G"        # qemu -m; >=128M, warn above host RAM
smp = 4              # qemu -smp
disk = "8G"          # upper virtual size (env disks keep their created size)
agent = ""           # default command for `clankerbox here`
verbose = false      # vmgate log verbosity
pass_env = ["ANTHROPIC_API_KEY", "OPENAI_API_KEY", …]  # forwarded into the guest; explicit list because everything here is readable by the guest

[network]
vpn = "~/.config/clankerbox/wg.conf"  # wg-quick conf; vmgate has no egress without it
mtu = 0
allow_egress = []    # vmgate egress policy
deny_egress  = []
disable = true       # true -> VM boots with no NIC at all

[[network.forward]]  # host listens, dial into guest: host 127.0.0.1:2222 -> guest :22
host_port = 2222
guest_port = 22

[[network.service]]  # gateway listens for guest dials, splices to host endpoint: guest dials 10.0.2.2:11434 -> host 127.0.0.1:11434
guest_port = 11434
host_addr = "127.0.0.1"
host_port = 11434
```

`~/.config/clankerbox/envs/<name>.toml` layers over it (`agent`, `rootfs`,
`memory`,
`smp`, `disk`, `apt_packages` (decoded, consumed in M3), and a
`[network]` section that **merges field by field**: set scalars override,
list entries append — the merge is one-way (an env cannot undo a global
`disable` or delete a global entry). Section names mirror vmgate's TOML
names so upstream docs transfer.

### Lifecycle

| Command | Effect |
|---|---|
| `clankerbox here [-e env] [--memory/--smp/--disk] [--rootfs R] [--no-net] [--ephemeral] [--agent A] [cmd…]` | boot with `$PWD` at `/shared`, run `cmd` (or the agent from config); exit code propagates |
| `clankerbox shell [-e env …]` | boot and drop into `bash -l` on the serial console |
| `clankerbox env create NAME [flags]` | wizard on a TTY (flags override, `--defaults` silences); qcow2 + config + `meta` pin; `--rootfs debian\|arch` picks the guest distro; `--default` sets `default_env` |
| `clankerbox env list` | name, agent, rootfs, mem, cores, disk, pin (`(outdated)` vs current) |
| `clankerbox env show NAME` | effective merged config incl. network |
| `clankerbox env edit NAME` | `$VISUAL`/`$EDITOR` on the env file, validate on save |
| `clankerbox env rm NAME [--force]` | lock probe (refuses if a VM owns the env), confirmation (refuses without one when not a TTY unless `--force`), then removes config + disk |
| `clankerbox config edit` | open the global config.toml in an editor (`$VISUAL`/`$EDITOR`), validate on save |
| `clankerbox env rebase NAME [--force]` | repin to the current version; **recreates the disk — guest state is lost**, same confirm gate |
| `clankerbox env default NAME\|none` | set/clear `default_env` |
| `clankerbox doctor` | host checks (below); FAIL → exit 1 |
| `clankerbox update` | rebuild artifacts from this binary's embedded recipes, repoint `current` |
| `clankerbox prune` | delete `versions/` entries no env is pinned to and not `current` |
| `clankerbox version` | CLI version + active artifact hash |
| `clankerbox completion <shell>` | hidden (urfave built-in) + env-name completion for `-e` |

On a fresh machine the first `here`/`shell` run bootstraps automatically:
build artifacts (guarded by `.lock-build`), file them, seed the starter
config; on a TTY the auto-created `default` env also asks which rootfs
flavor to boot (answered silently by global `rootfs` otherwise).
`here` argument resolution: positional args (or `--`) are the command; else
`--agent`, else config `agent` (`claude-code` → `claude`; unknown names run
verbatim — they must exist in the guest, and rc 127 prints a pointed hint).
Flag > env > global > built-in (2G / 4 cores / 8G; flavor: `--rootfs` >
env `rootfs` > global `rootfs` > debian).

### `clankerbox doctor` check set

linux/amd64 · `/dev/kvm` (FAIL without `CLANKERBOX_ALLOW_TCG`) ·
qemu-system-x86_64 with microvm machine + stream netdev · qemu-img ·
artifacts present · every env's pin resolves to existing artifacts and its
disk exists (skew is a WARN urging `env rebase`) · `[network]` passes
validation and the vpn conf exists (missing vpn while not disabled is a
WARN: boots come up offline) · docker+buildx — a FAIL when no artifacts are
filed yet (the first run cannot bootstrap without them), a WARN once they exist.

## On-disk layout

Data dir `$CLANKERBOX_DATA` (default `~/.local/share/clankerbox`) — one
directory, safe to `rm -rf`:

```
current                 # text file: active version hash (atomic mv)
versions/<hash>/        # vmlinux rootfs-debian.squashfs
                        # rootfs-arch.squashfs initrd.cpio
                        #   hash = sha256 over the embedded build recipes
                        #   (one version carries every rootfs flavor;
                        #   versions predating the split hold a plain
                        #   rootfs.squashfs, used for debian)
envs/<name>/            # disk.qcow2 (persistent upper) + meta (base pin, created)
runs/<id>/              # disk.img (ephemeral) exec.sh exitcode live(lock)
lock-<env>.lock         # per-env flock; .lock-build (outside the env namespace) guards builds + prune
# transient during install: current.next, versions/<hash>.partial
# a version dir is "installed" only once it holds .done
```

Config lives under `$CLANKERBOX_CONFIG` (default `~/.config/clankerbox`):
`config.toml` + `envs/<name>.toml`. `CLANKERBOX_DEBUG=1` raises guest-side
logging (slog debug + vmgate verbosity).

## Locking & concurrency

- **Per-env flock `lock-<env>.lock`, never blocking**: a second clankerbox
  targeting the same env refuses outright ("it will not share the upper
  disk") — two VMs on one qcow2 would corrupt it. Same lock serializes the
  first-create of `default` (`qemu-img create` on an existing file SUCCEEDS
  and truncates), and gates `env rm`/`env rebase`. The artifact bootstrap
  and `prune` take `.lock-build` instead — deliberately outside the env
  lock namespace, so an env literally named `build` can never cross-wire
  VM runs against builds.
- **Run dirs self-flock at `<id>/live`**; `cleanStaleRuns` (run at every
  boot) deletes run dirs older than 24h **only if the flock is unheld** —
  mtime alone never kills a live run's 9p exports.
- Failed runs keep their run dir for postmortem (it holds the forwarded
  secrets; purged after 24h by the same rule), successful ones delete theirs.

## Boot protocol (hard-won, do not regress)

Normative. Each fact below cost a debugging session; violating one re-breaks
a real failure mode. The operational summary lives in `AGENTS.md` § Boot
protocol.

### Host side — the exit path (`cmd/clankerbox/runvm.go`)

- **Exactly one `cmd.Wait()` per qemu process**, feeding a `waitCh`. Every
  arm of the run select (including the nested poweroff-grace wait inside
  the exitcode arm) must consume `waitCh` — a dead `waitCh` reader means
  `stopQEMU` hangs forever.
- The run select has **three arms**: the guest's exitcode file, `waitCh`
  (QEMU died on its own: crash, `-no-reboot` panic backstop, `Ctrl-A x`),
  and `ctx.Done()` (the CLI was interrupted — it must SIGTERM + reap qemu
  via `stopQEMU`, which escalates SIGTERM→SIGKILL past `killGrace`).
- **The exitcode file is a cue, not a kill signal.** Its appearance means
  "the guest has synced and is powering off"; the exitcode arm *waits for
  the guest's own poweroff to bring QEMU down* (ACPI S5 — the microvm
  machine exits QEMU by itself) within `exitGrace`, and only then falls
  back to `stopQEMU`. Sending SIGTERM on the cue raced the guest's shutdown
  umount, every upper came home not-clean, and on journal-less uppers that
  corrupted the filesystem. `watchExitcode` polls (150ms) — 9p writes land
  on the host immediately — and the `waitCh` arm also consults the
  exitcode file first, since it may have landed just before QEMU died.
- **`panic=1` on the kernel cmdline + `reboot=triple` + `-no-reboot`** is
  the panic backstop: with the default `panic_timeout=0` a panicking kernel
  loops forever, QEMU never exits, the CLI hangs. With panic=1 the kernel
  reboots after 1s, the triple fault hits `-no-reboot`, QEMU exits through
  `waitCh`. Normal exit is still the guest's own poweroff.
- The guest `sync`s **before** writing the exitcode; the upper drive is
  `cache=writethrough` (qemu hands writes to the host page cache
  immediately; qemu's own writeback cache does not survive a kill —
  observed: guest writes vanished 150ms after the exitcode file).
- **The vmgate conn (`guestConn`) is closed after `runCtx` is cancelled**
  (`defer` ordering beside the serve goroutine): the gateway must not keep
  the netdev pipe open past the run, and closing the fd before the context
  cancel would let a stuck `Serve` block teardown.

### Host side — the QEMU invocation (`qemuArgs`)

- **All devices are virtio-mmio** (`virtio-blk-device`, `virtio-9p-device`,
  `virtio-net-device`) — the `microvm` machine has no PCI. The machine
  appends the correct `virtio_mmio.device=` parameters to the kernel
  cmdline itself (0xfeb00000 windows, IRQs from 5); hand-rolling them is
  dangerous (wrong addresses register phantom devices), and the kernel
  config forces `VIRTIO_MMIO_CMDLINE_DEVICES=y` so it parses them.
- **Machine flags depend on the accelerator**: KVM →
  `microvm,pit=off,pic=off` (the pv clock is the timer source; legacy chips
  mangle clocksource setup). TCG → `pit=on,pic=on` (no pv clock: with no
  timer reference the kernel cannot calibrate a clocksource and freezes at
  "Marking TSC unstable"). **ACPI stays ON for both**: with `pic=off` the
  kernel can only discover the ioapic from the microvm MADT, and without
  it virtio-mmio IRQs never route — silent hang right after "Run /init"
  (found on a real KVM host; TCG masked it via the legacy 8259).
- `-cpu host` on KVM, `-cpu max` on TCG.
- Console: `-display none -chardev stdio,id=console0,mux=on,signal=off`
  wired to **both** `-serial` and `-monitor` — never plain `-nographic`
  (same wiring but `signal=on`: QEMU catches Ctrl-C and quits; muscle-
  memory Ctrl-C killed the VM). `signal=off` makes Ctrl-C an ordinary
  0x03 byte on the guest console (SIGINTs the guest's foreground command).
  In-terminal controls: `Ctrl-A c` → QEMU monitor, `Ctrl-A x` → quit QEMU
  (surfaces through `waitCh`), `Ctrl-A a` → literal ^A. (microvm has no
  power button: monitor `system_powerdown` is a no-op.)
- **Host paths containing commas are rejected before exec** (`boot()` in
  `cmd/clankerbox/run.go` checks workdir, upper disk, and all artifact paths): qemu's
  option strings are comma-delimited with no escape mechanism, so a
  `/tmp/p,path=/etc` directory name would be option injection.
- 9p: two `-fsdev local` exports with `security_model=none` (host-side
  permissions govern; the guest runs as root and sees the same uids) —
  tags `shared` (the workdir) and `clankerbox` (the run channel).
- The NIC (only when a vpn conf is set): socketpair, child end passed via
  `ExtraFiles` (lands as fd 3; our copy is closed right after start so EOF
  works), QEMU side `-netdev stream,id=vnet,server=off,addr.type=fd,
  addr.str=3 -device virtio-net-device,netdev=vnet`. No filesystem socket,
  no races.

### The initramfs (`builder/initramfs-init`)

- Waits for both virtio disks (`/dev/vda` squashfs lower, `/dev/vdb` upper)
  up to 30s, drops to a shell with a named error if they never appear.
- **The upper must be a JOURNALED ext4.** busybox `mke2fs` silently ignores
  `-j` (rc 0!) — a journal-less upper's multi-block updates aren't atomic
  and lost in-flight writes gave observed `deleted inode referenced`
  corruption. Hence the static e2fsprogs in the cpio, always called by
  absolute `/sbin` path (busybox applets shadow the PATH names).
- **The decision tree** (each branch deliberate):
  1. `tune2fs -l` features line (the version banner lies; only the
     features line proves a filesystem) → if present but no `has_journal`:
     one-time `tune2fs -O has_journal` + `e2fsck -f -y` (clears the
     not-clean flag the journal-less era stamped; repairs what the missing
     journal already did).
  2. mount fail → `e2fsck -f -y`, mount again.
  3. still failing: **format only when `e2fsck` rc ≥ 8 AND the superblock
     was unreadable before e2fsck ever ran** — rc ≥ 8 alone is not a
     format license (it's also e2fsck's I/O-error bucket). Never reformat
     a disk whose superblock was readable at boot; those keep the disk for
     host-side forensics (init says so and drops a shell).
  4. second `e2fsck` pass, then if it still won't mount: **strip the
     journal** (`tune2fs -O ^has_journal`) and mount. Rationale: `e2fsck`
     never validates the journal inode itself — a gutted one reads clean
     through all five passes yet is fatal to the kernel mount
     ("no journal found"). Stripping costs only future journaling; step 1
     re-adds a fresh one next boot.
- Overlay root: `lowerdir=/lower,upperdir=/upper/upper,workdir=/upper/work`
  at `/newroot`; `dev/proc/sys` are `mount --move`d in, then
  **`exec switch_root /newroot /sbin/init`** (systemd). The 9p mounts are
  the *guest's* fstab job inside the new root — the pre-systemd busybox
  init had the opposite contract (its `umount -a` couldn't unmount moved
  9p mounts, so switch_root wedged shutdown); systemd's clean shutdown
  unmounts them, which is what makes the exitcode→S5 dance safe.

### Guest boot (`builder/guest-shape.sh`, per-distro hooks)

- systemd (`systemd-sysv`), root autologin on ttyS0 via `agetty`; **root's
  login shell is `/usr/local/bin/clankerbox-entry`** (the `sed` that
  rewrites `/etc/passwd` has a postcondition guard — a silent miss means
  every run hangs, so the build fails instead). Other getties masked.
- **The entry script must be re-entrant.** Being root's login shell also
  makes it `$SHELL`, and agents resolve their shell tool through `$SHELL`
  (`$SHELL -c <command>` — opencode, claude-code, codex) — so every agent
  tool call re-enters it. Only the **first** entry of a boot is the run
  session: it claims that role with an atomic `mkdir /run/clankerbox.session`
  and runs `exec.sh` (or `bash -l` when no command was queued); every later
  entry must `exec bash "$@"` — never touch the run channel, never power
  off. Unfixed, a re-entered entry wrote the exitcode and powered the VM
  off at the agent's first tool call. The entry also exports
  `SHELL=/bin/bash` (agents that copy `$SHELL` into tool envs get bash
  handed to them — but it is the marker, not the export, that makes
  passwd-resolving agents inert).
- `exec.sh` is host-written per run into the run channel (0600):
  `TERM` + `CLANKERBOX=1` + `pass_env` secrets interpolated, `cd /shared`,
  then the quoted command. The entry `sh`es it with the console as its tty.
- **Exit ritual**: command ends → `sync` (flush block devices *before* the
  cue) → write `exitcode` through the run channel → `poweroff` (ACPI S5;
  `reboot -f` fallback only if poweroff itself fails).
- fstab mounts both 9p tags with `nofail` (hand-crafted qemu invocations
  boot anyway); **no `_netdev`** — 9p rides virtio-mmio, offline runs have
  no NIC to wait on. `eth0` comes from vmgate's gateway via DHCP
  (`net.ifnames=0` on the cmdline keeps the name on mmio); the DHCP
  client is per-flavor: ifupdown/dhclient on Debian,
  systemd-networkd (`UseDNS=true` puts the gateway resolver in
  `resolv.conf`) on Arch, whose boot-critical units (udevd, networkd)
  are linked into wants by the bake. `/etc/profile.d/clankerbox.sh`
  exports `CLANKERBOX_SHARED=/shared` for interactive shells.

### Networking plane

- **In-process vmgate**: `vmgate.Serve(ctx, conn, config)` (the single
  import, `cmd/clankerbox/net.go`) runs the userspace gateway over the socketpair
  whose other end QEMU holds as its stream netdev. One gateway per run,
  cancelled with the run context.
- **The WireGuard tunnel is the transport, not an option**: vmgate has no
  egress without `[network] vpn` pointing at a wg-quick conf. `disable =
  true` (the shipped default) means no NIC at all.
- **Forwards** (`[[network.forward]]`): listen on the host, splice into the
  guest. **Services** (`[[network.service]]`): listen on the gateway for
  guest dials, splice to a host endpoint. Defaults: host_addr 127.0.0.1,
  guest_addr = the guest's lease, proto tcp.
- **Config validation before qemu starts** (`Network.validate`): proto ∈
  {tcp,udp}, ports 1–65535, and duplicate listeners — *across the
  global+env merge*, since merged sections can fight for one endpoint. The
  comparison is literal; two spellings of one address (localhost vs
  127.0.0.1) slip through and vmgate's bind catches those.

## Security notes

Implemented today:

- comma-rejection on every host path interpolated into qemu options
  (option-string injection is closed, fail-before-exec);
- run channel 0700 dir / 0600 `exec.sh` (holds forwarded secrets); failed
  runs kept 24h for postmortem, never longer;
- `pass_env` is an explicit allowlist — nothing reaches the guest ambient
  environment implicitly;
- unknown config keys rejected; network validated pre-boot;
- the guest never listens on a host interface — ingress is an explicit
  `[[network.forward]]` decision.

Deferred (M4): seccomp profile for qemu, netns isolation, artifact signing,
9p export dirfd pinning.

## Milestones & acceptance

### M1 — artifact build + hello-VM ✅ complete

- [x] `builder/Dockerfile` (four stages then; five with the Arch rootfs
      split) + `cmd/clankerbox/build.go`: kernel
      from git (cached source + ccache), mmdebstrap squashfs root, static
      e2fsprogs from source, initramfs; recipe-content hash for filing.
- [x] Distribution: `go install` of the single binary; first run bootstraps
      artifacts (docker build, atomic `versions/<hash>` filing) and seeds
      the starter config; `clankerbox here` then boots.
- [x] `clankerbox here`: boots (TCG on this box with the fallback warning),
      console with Ctrl-A multiplexer, guest poweroff exits QEMU (S5),
      host→guest **and** guest→host file sync over 9p, agent exitcode
      propagates (`here -- sh -c 'exit 7'` → rc 7).
- [x] `-- cmd` execs with `$PWD` at /shared; SIGINT to the CLI kills +
      reaps qemu (`ctx.Done()` arm); Ctrl-C on a run reaches the guest's
      foreground command (signal=off console).
- [x] `clankerbox doctor`: the check set listed above.
- [x] Concurrency: second `here -e same-env` refuses on the env flock.
- [x] TCG fallback with warning; `CLANKERBOX_ALLOW_TCG=1` for doctor.
- [x] `completion` for env names (`-e`) via urfave built-in.

### M2 — environments, lifecycle, network ✅ complete

- [x] env CRUD (`create/list/show/edit/rm/rebase/default`) + wizard
      (TTY-aware, flags override, `--defaults` silent).
- [x] env boot path: qcow2 upper + squashfs lower (overlayfs), version pin
      in `meta` (envs boot their pinned artifacts; skew warns with the
      rebase command).
- [x] journaled-upper decision tree **proven on real env boots**, both
      directions: journal-less upper gets migrated (`tune2fs -O
      has_journal` + e2fsck) and boots; gutted-journal-inode upper gets
      stripped, boots, re-journals next boot; data-bearing unmountable
      disks are *not* reformatted.
- [x] in-process vmgate over the stream netdev: `[[forward]]` proven
      host→guest with a real git fixture (`git daemon --export-all` in the
      guest + `git ls-remote` from the host), `[[service]]` and the
      egress allow/deny lists exercised in the same rounds; guest DHCP +
      dhclient DNS from the gateway. `disable = true` boots a NIC-less VM —
      both directions proven.
- [x] per-env config merge incl. the dup-listener cross-check
      (the `netmerge`/`dupsvc`/`dupnet` rounds).
- [x] `update` (rebuild from embedded recipes) and `prune`
      (versions no env pins).
- [x] run-dir postmortem rule (kept 24h on failure, flock-gated).

### M3 — agent provisioning ← in progress

- [ ] guest provisioning: `apt_packages` is decoded in the env model but
      not yet consumed; the install loop (apt + npm/pip/cargo/binary per
      agent, carried by the vmgate network) is the open piece.
- [ ] agents are **not** in the base image (opencode prints "not in the
      base image yet" on rc 127) — until provisioning lands, install
      inside the VM (state persists in the env disk).
- [ ] `env` resize for existing disks (`builder/e2fsprogs.sh` deliberately
      keeps `resize2fs` out of the initramfs copy until this lands).
- [x] **the entry script is re-entrant** — the `$SHELL` trap and its fix
      (see Guest boot); regression E2E exists: a mock OpenAI
      Responses-API server in the guest drives a real opencode shell tool
      call; before the fix the VM powered off mid-call.
- [ ] `doctor --json` for CI.
- [ ] first-run agent TUI stability: SIGWINCH/resize, scrollback.

### M4 — hardening & polish

- [ ] release tags so `go install …@latest` resolves (pre-release today).
- [ ] `update` rollback (repoint `current` if the new binary fails).
- [ ] netns isolation; seccomp profile for qemu; artifact signing
      (`SIGNATURE.json`, minisign); 9p export dirfd pinning.
- [ ] virtio-pty console refactor (clean SIGWINCH, separate agent stream
      from the monitor mux).
- [ ] docs site.

### Rootfs flavors — prototype branch (Debian + Arch)

- [x] one build files both roots (`rootfs-debian.squashfs`,
      `rootfs-arch.squashfs`); first-start wizard seeds the default env's
      flavor (TTY; silent default otherwise); `env create --rootfs`,
      `here/shell --rootfs`, env/global config layering (flag > env >
      global > debian) — all wired and exercised in the battery below.
- [x] **Arch boots** (TCG, real boots): fresh-store bootstrap built both
      flavors and booted Debian (rc 7, re-run rc 3 no rebuild); `env
      create archy --rootfs arch` then booted — console shows
      `PRETTY_NAME="Arch Linux"`, 9p share mounted (`shared=ok`), exit
      code propagates (rc 9). The squashfs is kernel-free (`unsquashfs -l`
      has no vmlinuz/modules).
- [x] **Arch network plane proven** with application data: with a (fake-
      keys) `vpn` conf + a `[[network.service]]` fixture, the Arch guest
      got a systemd-networkd DHCP lease (`10.0.2.15/24`, `proto dhcp`,
      `default via 10.0.2.2`), and `curl` from the guest to
      `10.0.2.2:19999` spliced through vmgate to a host listener
      (vmgate log `service: tcp forward`; the response reached curl).
      WG-tunnel egress itself is the M2-proven path, unchanged by flavor.
- [x] run-level override boot: arch env booted `--rootfs debian` shows
      `ID=debian` (rc 0).
- [x] pre-flavor version dirs keep working: resolveArtifactsFor falls
      back to `rootfs.squashfs` for debian; doctor WARNs only the missing
      `arch` flavor there (demonstrated against a faked old version dir).

### Test matrix

- **Fast battery** (no boot): doctor, env CRUD, help, config validation.
  Runs on every change.
- **Boot E2E**: a real TCG boot proving the behavior in question, plus both
  directions for anything with two (sync host→guest *and* guest→host;
  egress allowed *and* denied; mount-repair *and* refuse-to-format).
- **TCG-host traps** (the harness, not the product): serial boots only,
  flake-stall retries, `sh -c` exit-code masking, git `safe.directory` for
  host-owned repos — see `AGENTS.md` § Testing discipline.
