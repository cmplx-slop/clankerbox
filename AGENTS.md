# clankerbox — engineering directions

Directions collected from the operator over the life of the project.
Follow them; update this file when new ones are given.

## What this repo is

A product: `go install` of a single Go binary, whose first run builds
everything else fresh in Docker (kernel, squashfs root, e2fsprogs,
initramfs — from source; the CLI via the go toolchain; vmgate as a module
dependency; never ship or commit a prebuilt binary), and `clankerbox
here` boots a microVM sharing $PWD at /shared running a coding agent.
`README.md` is the landing page, `plan.md` the spec and field manual; this
file is how we work on it.
The old shell-script implementation is gone from the tree entirely.

Licence: Boost-1.0 currently committed in `LICENSE` (operator's call on
55bb722); the plan remains a move to BSL 1.1 — the fields (licensor,
change date, change license, use grant) are the operator's call.

## Code style

- Minimal, flat, logically ordered; one responsibility per file. The
  file map in `cmd/clankerbox/main.go`'s header comment must be literally true.
- Comments must earn their keep. Keep only: rationale, hard-won
  boot-protocol facts, contracts with invisible side effects (waitCh
  consumption, nil-tuple returns), and policy notes. Strip anything that
  restates what the code obviously does — good code reads without
  narration.
- Docs (esp. plan.md) must match the code. If they disagree, fix whichever
  is wrong, and re-audit the wording after every behavioral change.
- Config surfaces mirror upstream names (vmgate's TOML keys, etc.) so
  docs and mental models transfer.

## Readability audit

Validate the result by having a subagent cosplay a senior engineer on
their first day reading the repo, and have it report honestly. Fix what
it stumbles on; the map in `cmd/clankerbox/main.go` and every comment must
survive that read as true.

## Boot protocol — do not regress

plan.md § "Boot protocol (hard-won, do not regress)" is normative and
carries the full mechanics with each fact's failure mode. Summary of the
rules (violating one re-breaks a real, paid-for bug):

- exactly ONE `cmd.Wait()` per qemu process; everything signals through
  `waitCh`, and every arm of the run select (including its nested
  poweroff-grace wait) must consume `waitCh`;
- the run select has three arms — exitcode file / `waitCh` / `ctx.Done()`
  (killing the CLI must SIGTERM + reap qemu);
- the exitcode file is a cue, not a kill signal: the exitcode arm must let
  the guest's own poweroff bring qemu down (ACPI S5 — the microvm machine
  exits QEMU by itself; `waitCh` within `exitGrace`) before `stopQEMU`. An
  immediate SIGTERM raced the guest's shutdown umount, left every upper
  not-clean, and corrupted the old journal-less uppers;
- `reboot=triple` + `-no-reboot` are the panic/reboot backstop (triple
  fault → QEMU exit), not the normal exit path — and the kernel cmdline
  must carry `panic=1`: with `panic_timeout=0` (the default) a panicking
  kernel loops forever, QEMU never exits, and the CLI hangs;
- the upper must be a JOURNALED ext4 built by the static e2fsprogs in the
  initramfs — busybox's `mke2fs` applet silently ignores `-j` (rc 0!) and
  a journal-less upper is one lost in-flight write away from `deleted
  inode referenced` corruption; never reformat a disk whose superblock was
  readable at boot, and only format when e2fsck also declares the
  filesystem gone (rc ≥ 8 — that rc is also e2fsck's I/O-error bucket,
  so rc alone is not a format license);
- e2fsck never validates the journal inode itself — a mount that fails
  with `no journal found` after e2fsck says clean is a gutted journal
  inode (debugfs sees it, e2fsck does not); init strips the journal to
  boot on the data, and the migration pass re-adds a fresh one next boot;
- run dirs self-flock at `<id>/live` and `cleanStaleRuns` trusts that
  lock, not mtime;
- host paths containing commas are rejected (qemu option-string injection);
- guest `sync`s before writing the exitcode; upper drive `cache=writethrough`;
- ACPI stays ON — never add `acpi=off`: KVM's `pic=off` makes the microvm
  MADT the only ioapic discovery path (without it boots hang silently at
  "Run /init" — found on a real KVM host), and with ACPI off there is no
  S5 poweroff exit either — every run would silently degrade to grace +
  SIGTERM;
- console stdio chardev must be `mux=on,signal=off` — never plain
  `-nographic` (signal=on = QEMU quits on Ctrl-C; Ctrl-C belongs to the
  guest, Ctrl-A x is the in-terminal exit);
- the guest entry script IS root's login shell and therefore `$SHELL` —
  agents exec `$SHELL -c <cmd>` for every shell tool call, so it is
  re-entered constantly: the first entry of a boot claims the run session
  (`mkdir /run/clankerbox.session`) and every later entry must just
  `exec bash "$@"`. Unfixed, a re-entered entry wrote the exitcode and
  powered the VM off at the agent's first tool call (opencode);
- `qemu-img create` on an existing file SUCCEEDS and truncates — env-disk
  creation runs under the env flock, and 0-byte leftovers count as missing.
  Same lesson for the artifact store: a `versions/<hash>` dir is trusted
  only once it holds its `.done` marker (filing goes through a `.partial`
  dir + rename, under `.lock-build`).

## KVM vs TCG

KVM boots need `pit=off,pic=off` (the clocksource breaks otherwise).
TCG needs them ON. Boot always falls back to TCG with a warning;
`CLANKERBOX_ALLOW_TCG=1` only downgrades doctor's FAIL to WARN (strict
for CI). This box has no /dev/kvm: tests run under TCG at 2 cores /
~4GB — boots take 2–3 minutes, WG handshakes are slow. Be patient:
when waiting on long builds or boots, use sleep loops; never poll
aggressively; background long runs and wait for the notification.

## Rootfs flavors

One artifact version carries EVERY rootfs flavor (`rootfs-debian.squashfs`,
`rootfs-arch.squashfs`); flavor is chosen at boot: `--rootfs` flag > env
config > global config > debian. `env create --rootfs X`, first-start
wizard seeds the default env's flavor.

Arch recipe facts (paid for in failed builds — do not relearn):
- `base` is a METAPACKAGE with NO kernel in it (pacman 6 retired groups;
  `pacman -Sgq base` → "group not found" is not db corruption, and the
  kernel was never a group member — installers add `linux` deliberately);
- `pacman -r` does NOT unpack `%config` files (pacman.conf) into the
  target, and relocates DBPath under the sysroot (`-Sy` must run against
  the target); copy host pacman.conf + mirrorlist afterwards (pacstrap
  does the same — that is why it exists);
- `--hookdir` is ADDITIVE: default hooks always run, chrooted by alpm;
  pre-mknod `/dev` nodes in the target or hooks fail on `/dev/null`;
- arch-install-scripts v32 pacstrap always chroots and mounts devtmpfs —
  unusable in a docker build container; drive pacman directly;
- `pacman-key --populate` uses `/dev/fd` (bash process substitution) —
  run it HOST-side against `--gpgdir <target>/etc/pacman.d/gnupg`;
- the archlinux base image is digest-pinned (package set floats).

Checkout-side script modes matter: docker builds from a checkout COPY the
bits (new scripts landed 644 → exit 126); `builder/recipes_test.go`
guards both staged and checkout modes.

## Testing discipline

- Every behavior change gets a real boot proving it (E2E), plus the fast
  battery (env CRUD, doctor, help) before committing. Prove both
  directions of networking features with real application data, not
  just connection success.
- E2E invocation: `cd /tmp/opencode/shared-test &&
  CLANKERBOX_DATA=/tmp/opencode/cbnew CLANKERBOX_CONFIG=/tmp/opencode/cbnewconf
  CLANKERBOX_ALLOW_TCG=1 <binary> here -e NAME -- sh -c '…'`
- Harness fixture map (all host-side, outside the repo, on tmpfs — a box
  restart wipes it all, so probe before a round and rebuild): the CLI under
  test is `go build -o /tmp/opencode/cb-tryNN ./cmd/clankerbox` (fresh copy
  per round — a stale one is the classic false green/red); a fresh
  `cbnew/`+`cbnewconf/` pair doubles as the first-run bootstrap E2E (the
  CLI builds its own artifacts into it); `fcwork/` held the agent-E2E
  fixture set (`mock.mjs` mock OpenAI Responses-API server, `opencode.json`
  provider config, `churn*.sh` journal-churn stress) — recreate if wiped.
- Harness traps: `sh -c 'a; b; c'` masks earlier failures — chain with
  `&&` when the exit code must tell the truth;
  unquoted `===FOO===` in zsh triggers `=command` expansion; pkill
  patterns match your own background test runs — don't run kill-based
  probes beside E2E; guest port fixture: `git daemon --export-all` +
  host `git ls-remote` is proven, but needs `git config --global --add
  safe.directory '*'` first (9p host-owned repos are "dubious" — the
  daemon accepts connections then dies, looking like a plumbing bug);
  `systemd-socket-activate --inetd cat` fails ENOTCONN-on-stdin, don't
  bother.
- Host disk: ~89% fill evicts buildkit layers (cold 45-min kernel
  rebuilds, ENOSPC); kernel builds want ~6-8GB free.
- Never run two product boots concurrently: each guest wants multiple vCPUs
  (product default smp=4; test envs run 1–2) on a 2-core TCG host;
  solo-3-minute boots stretch past an hour (effectively hangs). E2E rounds
  must be serialized.
- TCG boots flake-stall: this host occasionally wedges a microvm boot at
  "Marking TSC unstable" (never progresses, ~1 in 20). Probe-VM scripts
  need retry loops; a stalled product boot must be killed by qemu PID.
- If the named builder's buildkitd goes unhealthy (`failed to list workers:
  ... frame too large`), `docker restart buildx_buildkit_clankerbox0` —
  `docker buildx rm` would destroy the kernel cache mounts too.
- Agent E2E without API keys: a mock OpenAI **Responses-API** server drives
  real opencode shell tool calls in-guest (opencode v2.0.29 speaks
  `/v1/responses` SSE, tool name `shell`; the title-gen request arrives
  first and must not gate the tool call). Fixture:
  `/tmp/opencode/fcwork/mock.mjs` + `opencode.json`.

## Wizard / CLI behavior

Wizard prompts only on a TTY (silent defaults otherwise); enter-spam =
host-aware defaults; flag overrides win; use ONE `newWizard()` per
command flow (separate bufio.Readers swallow buffered input). urfave/cli
v3: `cmd.Args()` is already past the command name; `cli.Exit(code)`
exits inside `app.Run` via OsExiter and never reaches main's error
handler — keep that documented where it bites.

## Dependencies (vmgate)

vmgate is a real module dependency (github.com/cmplx-slop/vmgate). When
it needs a change: develop it in a local clone, commit cleanly, export
`git format-patch`, get it upstreamed by the operator, then bump the pin
and drop any local `replace` BEFORE committing on this side. Never
commit a `replace` pointing at /tmp.

## Git

Commit per milestone/feature with conventional-commit messages
(`feat:`, `fix:`, `docs:`, `chore:`, `style:`). Keep the working tree
clean at session boundaries. Don't push without being asked.
