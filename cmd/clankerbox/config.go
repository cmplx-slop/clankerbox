package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Global config: ~/.config/clankerbox/config.toml. Per-env files
// (envs/<name>.toml) layer on top of it; see env.go.

type Config struct {
	DefaultEnv string   `toml:"default_env,omitempty"` // env used when -e is not given
	Rootfs     string   `toml:"rootfs"`                // guest distro: debian | arch
	Memory     string   `toml:"memory"`                // qemu -m, e.g. "2G"
	SMP        int      `toml:"smp"`                   // qemu -smp
	Disk       string   `toml:"disk"`                  // upper disk virtual size, e.g. "8G"
	Agent      string   `toml:"agent"`                 // default command for `clankerbox here`
	Verbose    bool     `toml:"verbose"`               // vmgate log verbosity
	Network    Network  `toml:"network"`               // vmgate options
	PassEnv    []string `toml:"pass_env"`              // env vars forwarded into the guest
}

type Network struct {
	VPNConf     string   `toml:"vpn"` // wg-quick conf; vmgate has no egress without it
	MTU         int      `toml:"mtu"`
	AllowEgress []string `toml:"allow_egress"`
	DenyEgress  []string `toml:"deny_egress"`
	Disable     bool     `toml:"disable"` // run the VM with no NIC at all

	// Port passes, named exactly like vmgate's TOML sections. Forwards
	// listen on the host and dial into the guest (host 127.0.0.1:2222 ->
	// guest :22); Services listen on the gateway for guest dials and splice
	// to a host endpoint (guest -> 10.0.2.2:11434 -> host 127.0.0.1:11434).
	// Empty host_addr/guest_addr/proto take vmgate's defaults (127.0.0.1,
	// the guest's lease, tcp).
	Forwards []Forward `toml:"forward"`
	Services []Service `toml:"service"`
}

type Forward struct {
	HostAddr  string `toml:"host_addr"`
	HostPort  int    `toml:"host_port"`
	GuestAddr string `toml:"guest_addr"`
	GuestPort int    `toml:"guest_port"`
	Proto     string `toml:"proto"`
}

type Service struct {
	GuestPort int    `toml:"guest_port"`
	HostAddr  string `toml:"host_addr"`
	HostPort  int    `toml:"host_port"`
	Proto     string `toml:"proto"`
}

// validate catches bad ports/proto before qemu starts, so the mistake
// arrives as a clankerbox error instead of a vmgate log line beside a
// booted-but-networkless VM. Since env [network] sections merge into
// the global one, it also catches two listeners fighting for the same
// endpoint across the merge. The comparison is literal — two spellings
// of one address (localhost vs 127.0.0.1) slip through and vmgate's
// bind catches those.
func (n *Network) validate() error {
	hostSide := map[string]string{} // forwards: listen on the host
	gwSide := map[string]string{}   // services: listen on the gateway
	for i, f := range n.Forwards {
		if err := portProto(fmt.Sprintf("forward %d", i+1), f.HostPort, f.GuestPort, f.Proto); err != nil {
			return err
		}
		key := fmt.Sprintf("%s:%d/%s", orDefault(f.HostAddr, "127.0.0.1"), f.HostPort, orDefault(f.Proto, "tcp"))
		if first, dup := hostSide[key]; dup {
			return fmt.Errorf("forward %d: another forward already listens on %s (%s)", i+1, key, first)
		}
		hostSide[key] = fmt.Sprintf("forward %d", i+1)
	}
	for i, s := range n.Services {
		if err := portProto(fmt.Sprintf("service %d", i+1), s.HostPort, s.GuestPort, s.Proto); err != nil {
			return err
		}
		key := fmt.Sprintf(":%d/%s", s.GuestPort, orDefault(s.Proto, "tcp"))
		if first, dup := gwSide[key]; dup {
			return fmt.Errorf("service %d: another service already listens on the gateway at %s (%s)", i+1, key, first)
		}
		gwSide[key] = fmt.Sprintf("service %d", i+1)
	}
	return nil
}

func portProto(label string, hostPort, guestPort int, proto string) error {
	switch proto {
	case "", "tcp", "udp":
	default:
		return fmt.Errorf("%s: proto %q is not tcp or udp", label, proto)
	}
	for _, p := range []struct {
		what string
		v    int
	}{{"host_port", hostPort}, {"guest_port", guestPort}} {
		if p.v < 1 || p.v > 65535 {
			return fmt.Errorf("%s: %s %d out of range", label, p.what, p.v)
		}
	}
	return nil
}

func configPath() string { return filepath.Join(configDir(), "config.toml") }

func loadConfig() (*Config, error) {
	cfg := &Config{
		Rootfs: rootfsFlavors[0],
		Memory: "2G",
		SMP:    4,
		Disk:   "8G",
		// Coding agents authenticate through these; the list is deliberately
		// explicit because everything here ends up readable by the guest.
		PassEnv: []string{
			"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GOOGLE_API_KEY",
			"GEMINI_API_KEY", "XAI_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN",
			"GITHUB_TOKEN", "HUGGING_FACE_TOKEN",
		},
	}
	path := configPath()
	if !fileExists(path) {
		return cfg, nil
	}
	if _, err := decodeTOML(path, cfg); err != nil {
		return nil, err
	}
	if cfg.Rootfs == "" {
		cfg.Rootfs = rootfsFlavors[0]
	}
	if !validRootfs(cfg.Rootfs) {
		return nil, fmt.Errorf("%s: rootfs %q must be one of: %s", path, cfg.Rootfs, strings.Join(rootfsFlavors, ", "))
	}
	if cfg.Memory == "" || cfg.SMP <= 0 {
		return nil, fmt.Errorf("%s: memory and smp must be set", path)
	}
	for _, name := range cfg.PassEnv {
		if !validEnvVarName(name) {
			return nil, fmt.Errorf("%s: pass_env entry %q is not a valid variable name", path, name)
		}
	}
	return cfg, nil
}

// validEnvVarName guards the pass_env interpolation into exec.sh.
func validEnvVarName(s string) bool {
	if s == "" || (s[0] != '_' && (s[0] < 'a' || s[0] > 'z') && (s[0] < 'A' || s[0] > 'Z')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

// vpnPath resolves the vmgate tunnel config; "" means no network was asked
// for. vmgate insists on a tunnel for guest egress, so this file is not
// optional when networking is on.
func (n *Network) vpnPath() string {
	if n.Disable || n.VPNConf == "" {
		return ""
	}
	if strings.HasPrefix(n.VPNConf, "~") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(n.VPNConf, "~"))
	}
	return n.VPNConf
}

// ---- TOML plumbing shared by every config file ----------------------------

// decodeTOML rejects unknown keys, so typos fail loudly instead of
// silently doing nothing. The metadata distinguishes "table absent" from
// "table present but empty".
func decodeTOML(path string, v any) (*toml.MetaData, error) {
	md, err := toml.DecodeFile(path, v)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		keys := make([]string, 0, len(unknown))
		for _, k := range unknown {
			keys = append(keys, strings.Join(k, "."))
		}
		return nil, fmt.Errorf("%s: unknown setting: %s", path, strings.Join(keys, ", "))
	}
	return &md, nil
}

func writeTOML(path string, v any) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return toml.NewEncoder(f).Encode(v)
}
