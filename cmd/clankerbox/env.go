package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/urfave/cli/v3"
)

// Environments are named, persistent guest filesystems pinned to the
// artifact version they were created from:
//
//	~/.config/clankerbox/envs/<name>.toml   per-env config
//	~/.local/share/clankerbox/envs/<name>/  disk.qcow2 + meta (base pin)
//
// The guest upper is the env's qcow2; booting always uses the pinned
// version's squashfs so upgrades never mutate an env behind its back.
// The CLI surface for envs lives in env_cmds.go.

type EnvConfig struct {
	Agent       string   `toml:"agent,omitempty"`
	Rootfs      string   `toml:"rootfs,omitempty"` // guest distro override (debian | arch)
	Memory      string   `toml:"memory,omitempty"`
	SMP         int      `toml:"smp,omitempty"`
	Disk        string   `toml:"disk,omitempty"`
	AptPackages []string `toml:"apt_packages,omitempty"` // decoded, not consumed yet (guest provisioning is next)
	Network     *Network `toml:"network,omitempty"`

	hasNetwork bool // [network] present, even if empty
}

// validate checks the hand-editable per-env fields; empty means unset and
// inherits the global config.
func (e *EnvConfig) validate() error {
	if e.Rootfs != "" && !validRootfs(e.Rootfs) {
		return fmt.Errorf("rootfs %q must be one of: %s", e.Rootfs, strings.Join(rootfsFlavors, ", "))
	}
	if e.Memory != "" {
		b, err := parseSize(e.Memory)
		if err != nil {
			return fmt.Errorf("memory: %w", err)
		}
		if b < 128<<20 {
			return errors.New("memory must be at least 128M")
		}
	}
	if e.Disk != "" {
		b, err := parseSize(e.Disk)
		if err != nil {
			return fmt.Errorf("disk: %w", err)
		}
		if b < 128<<20 {
			return errors.New("disk must be at least 128M")
		}
	}
	if e.SMP < 0 {
		return errors.New("smp must be positive")
	}
	if e.Network != nil {
		return e.Network.validate()
	}
	return nil
}

type EnvMeta struct {
	Base    string    `toml:"base"`
	Created time.Time `toml:"created"`
}

// ---- storage -------------------------------------------------------------

func envConfPath(name string) string {
	return filepath.Join(configDir(), "envs", sanitize(name)+".toml")
}

func envDataDir(name string) string { return filepath.Join(dataDir(), "envs", sanitize(name)) }

func envDiskPath(name string) string { return filepath.Join(envDataDir(name), "disk.qcow2") }

func envMetaPath(name string) string { return filepath.Join(envDataDir(name), "meta") }

func envExists(name string) bool {
	_, err := os.Stat(envConfPath(name))
	return err == nil
}

func listEnvs() ([]string, error) {
	ds, err := os.ReadDir(filepath.Join(configDir(), "envs"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range ds {
		if n := d.Name(); strings.HasSuffix(n, ".toml") {
			out = append(out, strings.TrimSuffix(n, ".toml"))
		}
	}
	return out, nil
}

func loadEnvConfig(name string) (*EnvConfig, error) {
	ec := &EnvConfig{}
	p := envConfPath(name)
	if !fileExists(p) {
		return ec, nil
	}
	md, err := decodeTOML(p, ec)
	if err != nil {
		return nil, err
	}
	ec.hasNetwork = md.IsDefined("network")
	return ec, nil
}

func loadEnvMeta(name string) (*EnvMeta, error) {
	p := envMetaPath(name)
	if !fileExists(p) {
		return nil, nil
	}
	m := &EnvMeta{}
	if _, err := decodeTOML(p, m); err != nil {
		return nil, err
	}
	return m, nil
}

func saveEnvConfig(name string, ec *EnvConfig) error {
	if err := os.MkdirAll(filepath.Dir(envConfPath(name)), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(envConfPath(name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString("# clankerbox environment " + name + "\n"); err != nil {
		return err
	}
	return toml.NewEncoder(f).Encode(ec)
}

func saveEnvMeta(name, base string) error {
	if err := os.MkdirAll(envDataDir(name), 0o755); err != nil {
		return err
	}
	return writeTOML(envMetaPath(name), &EnvMeta{Base: base, Created: time.Now().UTC()})
}

// ---- resolution -----------------------------------------------------------

// mergeEnv layers per-env settings over the global config. A [network]
// table in the env file merges field by field: set scalars override
// (vpn, mtu, disable=true) and list entries (forward, service,
// allow/deny_egress) append. The merge is one-way — an env cannot undo
// a global disable, clear a vpn, or delete a global entry. Originally
// the table replaced the global one wholesale — that was a footgun: an
// env adding a single [[network.forward]] silently dropped the global
// vpn, and the VM booted with no NIC at all.
func mergeEnv(cfg *Config, ec *EnvConfig) *Config {
	out := *cfg
	if ec.Agent != "" {
		out.Agent = ec.Agent
	}
	if ec.Rootfs != "" {
		out.Rootfs = ec.Rootfs
	}
	if ec.Memory != "" {
		out.Memory = ec.Memory
	}
	if ec.SMP > 0 {
		out.SMP = ec.SMP
	}
	if ec.Disk != "" {
		out.Disk = ec.Disk
	}
	if ec.hasNetwork {
		out.Network = mergeNetwork(cfg.Network, *ec.Network)
	}
	return &out
}

func mergeNetwork(base, env Network) Network {
	out := base
	if env.VPNConf != "" {
		out.VPNConf = env.VPNConf
	}
	if env.MTU != 0 {
		out.MTU = env.MTU
	}
	if env.Disable {
		out.Disable = true
	}
	// fresh slices: the merged Network must never share backing arrays
	// with the global config through leftover capacity
	out.AllowEgress = append(append([]string(nil), base.AllowEgress...), env.AllowEgress...)
	out.DenyEgress = append(append([]string(nil), base.DenyEgress...), env.DenyEgress...)
	out.Forwards = append(append([]Forward(nil), base.Forwards...), env.Forwards...)
	out.Services = append(append([]Service(nil), base.Services...), env.Services...)
	return out
}

// envNameFor: flag > default_env > "default".
func envNameFor(cmd *cli.Command, cfg *Config) string {
	if cmd != nil {
		if n := cmd.String("env"); n != "" {
			return n
		}
	}
	if cfg.DefaultEnv != "" {
		return cfg.DefaultEnv
	}
	return "default"
}

// ensureEnv auto-provisions the "default" env on first use so plain
// `clankerbox here` works before anyone runs env create; named envs
// always require an explicit create. The auto-created env snapshots the
// global settings — later global config edits do NOT change it (the env
// layer wins); that pinning is intentional. flavorAsked reports a
// --rootfs flag already resolved into cfg: the first-start wizard then
// has nothing to ask.
func ensureEnv(name string, cfg *Config, flavorAsked bool) error {
	if envExists(name) {
		return nil
	}
	if name != "default" {
		return fmt.Errorf("environment %q does not exist; create it with: clankerbox env create %s", name, name)
	}
	base, err := currentVersion()
	if err != nil {
		return err
	}
	// Serialize first-create against a concurrent clankerbox: qemu-img
	// happily truncates an existing image, so two racing creators must
	// not both run it.
	release, err := lockEnv(name, fmt.Sprintf("environment %q is being created right now by another clankerbox", name))
	if err != nil {
		return err
	}
	defer release()
	if envExists(name) {
		return nil
	}
	ec := &EnvConfig{Agent: cfg.Agent, Rootfs: cfg.Rootfs, Memory: cfg.Memory, SMP: cfg.SMP, Disk: cfg.Disk}
	// First-start flavor choice: the auto-created "default" env is what a
	// fresh machine boots first, so that is where the rootfs preference
	// gets asked (TTY only; config/flags answer it silently otherwise).
	if !flavorAsked {
		if w := newWizard(); w.tty {
			ec.Rootfs = w.askRootfs("Rootfs for the default env", ec.Rootfs)
		}
	}
	if err := saveEnvConfig(name, ec); err != nil {
		return err
	}
	if err := createEnvDisk(name, cfg.Disk); err != nil {
		return err
	}
	return saveEnvMeta(name, base)
}

// createEnvDisk creates the qcow2 when missing or empty — an interrupted
// create leaves a 0-byte file qemu cannot boot.
func createEnvDisk(name, size string) error {
	if fi, err := os.Stat(envDiskPath(name)); err == nil && fi.Size() > 0 {
		return nil
	}
	if err := os.MkdirAll(envDataDir(name), 0o755); err != nil {
		return err
	}
	cmd := exec.Command("qemu-img", "create", "-f", "qcow2", envDiskPath(name), size)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img create: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// artifactsForEnv picks the version an env boots: its pinned base, or the
// newest for ephemeral runs; the flavor is resolved from config layers by
// the caller (boot) and rides the merged cfg.
func artifactsForEnv(name string, ephemeral bool, flavor string) (*artifacts, string, error) {
	if ephemeral {
		a, err := resolveArtifacts(flavor)
		return a, "raw", err
	}
	meta, err := loadEnvMeta(name)
	if err != nil {
		return nil, "", err
	}
	if meta == nil || meta.Base == "" {
		a, err := resolveArtifacts(flavor)
		return a, "qcow2", err
	}
	a, err := resolveArtifactsFor(meta.Base, flavor)
	if err != nil {
		return nil, "", err
	}
	if cur, err := currentVersion(); err == nil && cur != meta.Base {
		fmt.Fprintf(os.Stderr, "clankerbox: env %q is pinned to %s (newest is %s); run: clankerbox env rebase %s\n",
			name, shortHash(meta.Base), shortHash(cur), name)
	}
	return a, "qcow2", nil
}

// ---- host-aware defaults --------------------------------------------------

func hostTotalRAM() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 4 << 30
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			var kib int64
			fmt.Sscanf(strings.TrimSpace(rest), "%d", &kib)
			return kib * 1024
		}
	}
	return 4 << 30
}

func defaultSMP() int {
	if n := runtime.NumCPU(); n < 4 {
		return n
	}
	return 4
}

func defaultMemory() string {
	half := hostTotalRAM() / 2
	if half > 2<<30 {
		half = 2 << 30
	}
	if half < 512<<20 {
		half = 512 << 20
	}
	return fmt.Sprintf("%dM", half/(1<<20))
}
