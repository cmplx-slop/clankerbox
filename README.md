# clankerbox

Run coding agents (opencode, Claude Code, Codex, …) in a tiny local microVM
that shares your current directory at `/shared`. The agent gets its own
kernel, its own filesystem, and a host-side network guard; your repo stays
your repo.

```bash
cd some/project
clankerbox here          # boot the default env, run the configured agent on $PWD
clankerbox here -e go    # boot the "go" env instead
clankerbox shell         # or just a root shell in the VM
clankerbox here -- git log --oneline
```

## How you get it

Everything is built fresh on your machine. `go install` compiles the CLI
from source; the CLI itself carries its build recipes (embedded) and builds
the rest — kernel, guest root filesystem, initramfs — in a pinned Docker
build the first time you run it. No prebuilt binaries are ever shipped.

Host requirements: **Linux x86_64**, a **Go toolchain** (to install),
**docker + buildx** (first run and artifact rebuilds),
**qemu-system-x86 + qemu-utils** (to run VMs), and **/dev/kvm** strongly
recommended (without it, boots fall back to slow TCG emulation).

```bash
go install github.com/cmplx-slop/clankerbox/cmd/clankerbox@latest
# (until the first release tag: go install ./cmd/clankerbox from a checkout)
clankerbox doctor    # checks your host
cd some/project
clankerbox here      # first run builds the artifacts, then boots
```

## Environments

An *env* is a named, persistent guest filesystem pinned to the artifact
version it was created from — install things once, keep them across boots,
and upgrades never mutate an env behind its back. The read-only guest root
comes in two flavors, **Debian** (default) and **Arch**, chosen per env at
creation (the first start asks you for the default env).

```bash
clankerbox env create go        # wizard, or all flags for scripting
clankerbox env create archy --rootfs arch
clankerbox env list
clankerbox env show go
clankerbox env edit go          # per-env config (agent, rootfs, memory, cores, disk, network)
clankerbox env rebase go        # move onto a new artifact version
clankerbox env default go       # plain `clankerbox here` uses it
clankerbox env rm go
```

A plain `clankerbox here` uses an auto-created `default` env; `--ephemeral`
boots a throwaway instead. Guest state lives in `$HOME/.local/share/clankerbox`
(config in `$HOME/.config/clankerbox`) — one directory you can `rm -rf`.

## Networking

Guest traffic goes through `vmgate` (github.com/cmplx-slop/vmgate), a
userspace gateway compiled into the CLI: the VM's only NIC is one file
descriptor talking to the host gateway over a WireGuard tunnel. Named TCP
forwards (host → guest: reach a server running inside the VM from
localhost) and gateway services (guest → a fixed host endpoint) are
declared per-env in TOML. Without a `[network]` config the VM simply boots
with no NIC.

## Status & docs

Milestones M1 (build + boot) and M2 (environments, lifecycle, networking)
are complete; M3 (agent provisioning in the guest) is in progress.
Pre-release software: expect rough edges.

- [`plan.md`](plan.md) — the spec, architecture, and the hard-won boot-protocol
  facts; every claim there is normative and matched to the code.
- [`AGENTS.md`](AGENTS.md) — engineering working rules for humans and agents.

License: Boost Software License 1.0 (`LICENSE`). A move to BSL 1.1 is the
standing plan; the fields (licensor, change date, change license, use
grant) remain the operator's call.
