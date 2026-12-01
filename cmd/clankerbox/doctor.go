package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/urfave/cli/v3"
)

// Maintenance commands: doctor, update, version.

// doctor accumulates check results; anything FAILed makes the command exit 1.
type doctor struct{ failed bool }

func (d *doctor) check(ok bool, label, hint string) {
	if ok {
		fmt.Printf("ok   %s\n", label)
		return
	}
	fmt.Printf("FAIL %s\n", label)
	if hint != "" {
		fmt.Printf("     → %s\n", hint)
	}
	d.failed = true
}

func (d *doctor) warn(ok bool, label, hint string) {
	if ok {
		fmt.Printf("ok   %s\n", label)
		return
	}
	fmt.Printf("WARN %s\n     → %s\n", label, hint)
}

func doctorCmd() *cli.Command {
	return &cli.Command{
		Name:  "doctor",
		Usage: "check the host for everything a clankerbox run needs",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			d := &doctor{}
			d.host()
			d.kvm()
			d.qemu()
			d.artifacts()
			d.envs()
			d.network()
			d.builder()
			if d.failed {
				return fmt.Errorf("some checks failed")
			}
			return nil
		},
	}
}

func (d *doctor) host() {
	d.check(runtime.GOOS == "linux" && runtime.GOARCH == "amd64",
		"linux/amd64 host", "clankerbox v1 needs Linux x86_64 (arm64 guests are planned)")
}

// kvm: usable, or tolerated (CLANKERBOX_ALLOW_TCG), or a FAIL. Boot always
// falls back to TCG with a warning; doctor is strict so CI notices.
func (d *doctor) kvm() {
	switch {
	case kvmUsable():
		fmt.Println("ok   /dev/kvm")
	case os.Getenv("CLANKERBOX_ALLOW_TCG") != "":
		d.warn(false, "/dev/kvm not usable", "running under TCG; will be slow")
	default:
		d.check(false, "/dev/kvm not usable", "load kvm modules (modprobe kvm_intel/kvm_amd) and grant access, or set CLANKERBOX_ALLOW_TCG=1 to accept the slow TCG fallback")
	}
}

func (d *doctor) qemu() {
	path, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		d.check(false, "qemu-system-x86_64 installed", "apt install qemu-system-x86")
	} else {
		out, _ := exec.Command(path, "-machine", "help").Output()
		d.check(strings.Contains(string(out), "microvm"), "qemu-system-x86_64 with the microvm machine (≥5.0)", "")
		out2, _ := exec.Command(path, "-netdev", "help").Output()
		d.check(strings.Contains(string(out2), "stream"), "qemu stream netdev (≥7.2, for fd-passing)", "upgrade qemu; -netdev stream,addr.type=fd is required")
	}
	_, err = exec.LookPath("qemu-img")
	d.check(err == nil, "qemu-img (for env disks)", "apt install qemu-utils")
}

func (d *doctor) artifacts() {
	a, err := resolveArtifacts(rootfsFlavors[0])
	if err != nil {
		d.check(false, "build artifacts", "the first clankerbox here builds them, or run clankerbox update")
		return
	}
	fmt.Printf("ok   artifacts at version %s\n", shortHash(a.Hash))
	for _, f := range rootfsFlavors[1:] { // the probe above covered [0]
		if _, err := resolveArtifactsFor(a.Hash, f); err != nil {
			d.warn(false, fmt.Sprintf("rootfs flavor %q missing from %s", f, shortHash(a.Hash)), "clankerbox update (versions predating this flavor lack it)")
		}
	}
}

// envs: pinned versions must still exist; skew is a warning, a missing
// artifact or disk is a failure worth refusing the boot for.
func (d *doctor) envs() {
	names, err := listEnvs()
	if err != nil {
		return
	}
	cur, curErr := currentVersion()
	for _, n := range names {
		m, _ := loadEnvMeta(n)
		ec, err := loadEnvConfig(n)
		if ec == nil {
			ec = &EnvConfig{} // load error below still gets probed with defaults
		}
		if err != nil {
			d.check(false, fmt.Sprintf("env %s config unreadable: %v", n, err), "clankerbox env edit "+n)
		} else if verr := ec.validate(); verr != nil {
			d.check(false, fmt.Sprintf("env %s config: %v", n, verr), "clankerbox env edit "+n)
		}
		flavor := ec.Rootfs
		if !validRootfs(flavor) { // invalid/empty: probe with the default, the FAIL above already says why
			flavor = rootfsFlavors[0]
		}
		if m == nil || m.Base == "" {
			d.warn(false, fmt.Sprintf("env %s has no version pin", n), "clankerbox env rebase "+n)
		} else if _, err := resolveArtifactsFor(m.Base, flavor); err != nil {
			d.check(false, fmt.Sprintf("env %s pinned to missing version %s", n, shortHash(m.Base)), "clankerbox update, then clankerbox env rebase "+n)
		} else if curErr == nil && m.Base != cur {
			d.warn(false, fmt.Sprintf("env %s pinned to %s (newest %s)", n, shortHash(m.Base), shortHash(cur)), "clankerbox env rebase "+n)
		}
		if !fileExists(envDiskPath(n)) {
			d.check(false, fmt.Sprintf("env %s disk missing", n), "clankerbox env rebase "+n+" recreates it")
		}
	}
}

func (d *doctor) network() {
	cfg, err := loadConfig()
	if err != nil {
		d.check(false, "config parses", err.Error())
		return
	}
	if err := cfg.Network.validate(); err != nil {
		d.check(false, "[network] port passes valid", err.Error())
	}
	vpn := cfg.Network.vpnPath()
	switch {
	case cfg.Network.Disable:
		fmt.Println("ok   network disabled by config")
	case vpn == "":
		d.warn(false, "no [network] vpn conf set", "vmgate has no guest egress without a WireGuard config; set [network] vpn = \"~/wg.conf\" or network.disable = true")
	case fileExists(vpn):
		fmt.Printf("ok   vmgate vpn conf %s\n", vpn)
	default:
		d.check(false, fmt.Sprintf("vmgate vpn conf %s missing", vpn), "point [network] vpn at a wg-quick configuration file")
	}
}

// builder: only needed to rebuild artifacts — but with none filed, the
// first run cannot bootstrap, which is a FAIL; once artifacts exist it
// softens to a WARN.
func (d *doctor) builder() {
	_, haveArtifacts := resolveArtifactsOK(rootfsFlavors[0])
	w := d.warn
	label := "docker + buildx (to build/rebuild artifacts)"
	if !haveArtifacts {
		w = func(ok bool, label, hint string) { d.check(ok, label, hint) }
		label = "docker + buildx (required: no artifacts filed yet)"
	}
	if _, err := exec.LookPath("docker"); err != nil {
		w(false, "docker not installed", "needed to build artifacts on first run and for updates")
		return
	}
	err := exec.Command("docker", "buildx", "version").Run()
	w(err == nil, label, "install docker buildx")
}

func updateCmd() *cli.Command {
	return &cli.Command{
		Name:  "update",
		Usage: "rebuild artifacts from this binary's embedded recipes",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if _, err := buildArtifacts(); err != nil {
				return fmt.Errorf("rebuild failed: %w", err)
			}
			fmt.Println("clankerbox updated; the running binary will pick up the new artifacts next invocation")
			return nil
		},
	}
}

func versionCmd() *cli.Command {
	return &cli.Command{
		Name:  "version",
		Usage: "print CLI version and active artifact version",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			fmt.Printf("clankerbox %s\n", version)
			if a, err := resolveArtifacts(rootfsFlavors[0]); err == nil {
				fmt.Printf("artifacts: %s\n", a.Hash)
			}
			return nil
		},
	}
}
