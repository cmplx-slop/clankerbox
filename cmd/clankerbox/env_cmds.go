package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

// The `env` command tree and `prune`: thin handlers over the env storage
// in env.go. Destructive ones gate on lockEnv (no VM running) plus a
// confirmation that cannot be silently skipped in non-interactive use.

func envCmd() *cli.Command {
	return &cli.Command{
		Name:   "env",
		Usage:  "manage named environments",
		Action: nil, // no Action + subcommands: v3 prints the subcommand help
		Commands: []*cli.Command{
			envCreateCmd(), envListCmd(), envShowCmd(), envEditCmd(), envRmCmd(), envRebaseCmd(), envDefaultCmd(),
		},
	}
}

func oneArg(cmd *cli.Command, use string) (string, error) {
	if cmd.Args().Len() != 1 {
		return "", fmt.Errorf("usage: clankerbox %s", use)
	}
	return cmd.Args().First(), nil
}

// errDeclined means the user answered a confirmation with no; handlers
// translate it into a friendly "left alone" and exit 0.
var errDeclined = errors.New("declined")

// confirmDestructive gates destructive commands: --force skips everything,
// a TTY gets the prompt, and without either we refuse rather than wipe
// something unseen.
func confirmDestructive(cmd *cli.Command, prompt, noTTYHint string) error {
	if cmd.Bool("force") {
		return nil
	}
	w := newWizard()
	if !w.tty {
		return fmt.Errorf("%s", noTTYHint)
	}
	if !w.yes(prompt) {
		return errDeclined
	}
	return nil
}

func envCreateCmd() *cli.Command {
	return &cli.Command{
		Name:      "create",
		Usage:     "create a named environment (clankerbox env create NAME)",
		ArgsUsage: "NAME",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "agent", Usage: "agent to run by default; never prompted when given"},
			&cli.StringFlag{Name: "rootfs", Usage: "guest distro (debian, arch); never prompted when given"},
			&cli.StringFlag{Name: "memory", Usage: "guest memory, e.g. 2G; never prompted when given"},
			&cli.IntFlag{Name: "smp", Usage: "guest cores; never prompted when given"},
			&cli.StringFlag{Name: "disk", Usage: "upper disk virtual size, e.g. 8G; never prompted when given"},
			&cli.BoolFlag{Name: "defaults", Usage: "take all defaults silently (also automatic when stdin is not a TTY)"},
			&cli.BoolFlag{Name: "default", Usage: "set as default_env (skips the prompt)"},
			&cli.BoolFlag{Name: "no-default", Usage: "do not change default_env (skips the prompt)"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			name, err := oneArg(cmd, "env create NAME")
			if err != nil {
				return err
			}
			if name == "" || sanitize(name) != name {
				return fmt.Errorf("env name may only contain letters, digits, '-' and '_'")
			}
			if envExists(name) {
				return fmt.Errorf("environment %q already exists", name)
			}
			cfg, err := loadConfig() // also validates the global config early
			if err != nil {
				return err
			}
			base, err := currentVersion()
			if err != nil {
				return err
			}

			// One wizard for the whole flow: separate bufio.Readers on
			// stdin would buffer-read past one prompt and swallow the
			// next answer.
			w := newWizard()
			spec, err := askEnvSpec(cmd, w, cfg)
			if err != nil {
				return err
			}
			setDefault := askSetDefault(cmd, w)

			ec := &EnvConfig{Agent: spec.agent, Rootfs: spec.rootfs, Memory: spec.memory, SMP: spec.smp, Disk: spec.disk}
			if err := saveEnvConfig(name, ec); err != nil {
				return err
			}
			if err := createEnvDisk(name, spec.disk); err != nil {
				return err
			}
			if err := saveEnvMeta(name, base); err != nil {
				return err
			}
			if setDefault {
				if err := setDefaultEnv(name); err != nil {
					return err
				}
			}
			suffix := ""
			if setDefault {
				suffix = ", default_env set"
			}
			fmt.Printf("clankerbox: environment %q created (agent=%q rootfs=%s memory=%s cores=%d disk=%s base=%s%s)\n",
				name, spec.agent, spec.rootfs, spec.memory, spec.smp, spec.disk, shortHash(base), suffix)
			return nil
		},
	}
}

type envSpec struct {
	agent, rootfs, memory, disk string
	smp                         int
}

// askEnvSpec takes flag values, fills gaps with wizard prompts when the
// terminal allows it, then applies host-aware defaults (the global config
// answers for anything left unset) and validates.
func askEnvSpec(cmd *cli.Command, w *wizard, cfg *Config) (*envSpec, error) {
	s := &envSpec{
		agent:  cmd.String("agent"),
		rootfs: cmd.String("rootfs"),
		memory: cmd.String("memory"),
		smp:    int(cmd.Int("smp")),
		disk:   cmd.String("disk"),
	}
	if w.tty && !cmd.Bool("defaults") {
		if !cmd.IsSet("agent") {
			s.agent = w.ask("Agent", "opencode")
		}
		if !cmd.IsSet("rootfs") {
			s.rootfs = w.askRootfs("Rootfs", cfg.Rootfs)
		}
		if !cmd.IsSet("memory") {
			s.memory = w.askSize("Memory", defaultMemory())
		}
		if !cmd.IsSet("smp") {
			s.smp = w.askInt("Cores", defaultSMP())
		}
		if !cmd.IsSet("disk") {
			s.disk = w.askSize("Disk", "8G")
		}
	}
	if s.rootfs == "" {
		s.rootfs = cfg.Rootfs // inherit what the global config chose
	}
	if !validRootfs(s.rootfs) {
		return nil, fmt.Errorf("rootfs %q must be one of: %s", s.rootfs, strings.Join(rootfsFlavors, ", "))
	}
	if s.memory == "" {
		s.memory = defaultMemory()
	}
	if s.smp <= 0 {
		s.smp = defaultSMP()
	}
	if s.disk == "" {
		s.disk = "8G"
	}

	memB, err := parseSize(s.memory)
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	if memB < 128<<20 {
		return nil, fmt.Errorf("memory must be at least 128M")
	}
	if host := hostTotalRAM(); memB > host {
		fmt.Fprintf(os.Stderr, "clankerbox: warning: %s exceeds host RAM (%dM); the VM will thrash or fail to start\n",
			s.memory, host>>20)
	}
	diskB, err := parseSize(s.disk)
	if err != nil {
		return nil, fmt.Errorf("disk: %w", err)
	}
	if diskB < 128<<20 {
		return nil, fmt.Errorf("disk must be at least 128M")
	}
	return s, nil
}

func askSetDefault(cmd *cli.Command, w *wizard) bool {
	switch {
	case cmd.Bool("default"):
		return true
	case cmd.Bool("no-default"), cmd.Bool("defaults"):
		return false
	case !w.tty:
		return false
	}
	return strings.ToLower(w.ask("Set as default env?", "Y")) != "n"
}

func envListCmd() *cli.Command {
	return &cli.Command{
		Name:  "list",
		Usage: "list environments",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			names, err := listEnvs()
			if err != nil {
				return err
			}
			if len(names) == 0 {
				fmt.Println("no environments yet; create one: clankerbox env create NAME")
				return nil
			}
			cur, curErr := currentVersion()
			for _, n := range names {
				ec, err := loadEnvConfig(n)
				if err != nil {
					return err
				}
				meta, _ := loadEnvMeta(n)
				base := ""
				if meta != nil {
					base = shortHash(meta.Base)
					if curErr == nil && meta.Base != cur {
						base += " (outdated)"
					}
				}
				def := ""
				if envNameFor(nil, cfg) == n {
					def = " (default)"
				}
				fmt.Printf("%-16s agent=%-12s rootfs=%-6s mem=%-5s cores=%-2d disk=%-4s base=%s%s\n",
					n, quoteEmpty(ec.Agent), orDefault(ec.Rootfs, cfg.Rootfs), orDefault(ec.Memory, cfg.Memory),
					orDefaultI(ec.SMP, cfg.SMP), orDefault(ec.Disk, cfg.Disk), base, def)
			}
			return nil
		},
	}
}

func envShowCmd() *cli.Command {
	return &cli.Command{
		Name:          "show",
		Usage:         "show an environment's effective config",
		ArgsUsage:     "NAME",
		ShellComplete: completeEnvNames,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			name, err := oneArg(cmd, "env show NAME")
			if err != nil {
				return err
			}
			if !envExists(name) {
				return fmt.Errorf("environment %q does not exist", name)
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			ec, err := loadEnvConfig(name)
			if err != nil {
				return err
			}
			meta, _ := loadEnvMeta(name)
			eff := mergeEnv(cfg, ec)
			fmt.Printf("environment: %s\n", name)
			fmt.Printf("  agent:   %s\n", quoteEmpty(eff.Agent))
			fmt.Printf("  rootfs:  %s\n", eff.Rootfs)
			fmt.Printf("  memory:  %s\n", eff.Memory)
			fmt.Printf("  cores:   %d\n", eff.SMP)
			fmt.Printf("  disk:    %s (%s)\n", eff.Disk, envDiskPath(name))
			if meta != nil {
				fmt.Printf("  base:    %s (created %s)\n", shortHash(meta.Base), meta.Created.Format(time.RFC3339))
			}
			switch {
			case eff.Network.Disable:
				fmt.Printf("  network: disabled (no NIC)\n")
			case eff.Network.vpnPath() != "":
				fmt.Printf("  network: vmgate vpn=%s\n", eff.Network.vpnPath())
				for _, f := range eff.Network.Forwards {
					fmt.Printf("    forward %s:%d -> guest :%d/%s\n",
						orDefault(f.HostAddr, "127.0.0.1"), f.HostPort, f.GuestPort, orDefault(f.Proto, "tcp"))
				}
				for _, s := range eff.Network.Services {
					fmt.Printf("    service gateway :%d -> %s:%d/%s\n",
						s.GuestPort, orDefault(s.HostAddr, "127.0.0.1"), s.HostPort, orDefault(s.Proto, "tcp"))
				}
			default:
				fmt.Printf("  network: no [network] vpn configured -> boots offline\n")
			}
			return nil
		},
	}
}

func envEditCmd() *cli.Command {
	return &cli.Command{
		Name:          "edit",
		Usage:         "open an environment's config file in an editor ($VISUAL, $EDITOR, or editor)",
		ArgsUsage:     "NAME",
		ShellComplete: completeEnvNames,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			name, err := oneArg(cmd, "env edit NAME")
			if err != nil {
				return err
			}
			if !envExists(name) {
				return fmt.Errorf("environment %q does not exist", name)
			}
			pre, preErr := loadEnvConfig(name)
			if preErr != nil {
				warnInvalidConfig(preErr) // loadEnvConfig's tuple is (nil, err) on failure, hence preErr's guard below
			}
			if err := openInEditor(envConfPath(name)); err != nil {
				return err
			}
			ec, err := loadEnvConfig(name)
			if err != nil {
				return err
			}
			if err := ec.validate(); err != nil {
				return fmt.Errorf("%s: %w", envConfPath(name), err)
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			eff := mergeEnv(cfg, ec)
			fmt.Printf("clankerbox: environment %q now agent=%q rootfs=%s memory=%s cores=%d disk=%s\n",
				name, quoteEmpty(eff.Agent), eff.Rootfs, eff.Memory, eff.SMP, eff.Disk)
			if ec.Disk != "" && preErr == nil && ec.Disk != pre.Disk {
				fmt.Println("clankerbox: note: existing disks keep their size; rebase recreates the disk at the new size")
			}
			return nil
		},
	}
}

func envRmCmd() *cli.Command {
	return &cli.Command{
		Name:          "rm",
		Usage:         "delete an environment and its disk",
		ArgsUsage:     "NAME",
		ShellComplete: completeEnvNames,
		Flags:         []cli.Flag{&cli.BoolFlag{Name: "force", Usage: "skip the confirmation prompt"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			name, err := oneArg(cmd, "env rm NAME")
			if err != nil {
				return err
			}
			if !envExists(name) {
				return fmt.Errorf("environment %q does not exist", name)
			}
			release, err := lockEnv(name, fmt.Sprintf("environment %q is in use by a running clankerbox", name))
			if err != nil {
				return err
			}
			defer release()
			err = confirmDestructive(cmd,
				fmt.Sprintf("Delete environment %q and its disk?", name),
				fmt.Sprintf("refusing to delete %q without a confirmation prompt; pass --force in non-interactive use", name))
			if errors.Is(err, errDeclined) {
				fmt.Println("clankerbox: left alone")
				return nil
			}
			if err != nil {
				return err
			}

			if err := os.RemoveAll(envDataDir(name)); err != nil {
				return err
			}
			if err := os.Remove(envConfPath(name)); err != nil && !os.IsNotExist(err) {
				return err
			}
			if cfg, err := loadConfig(); err == nil && cfg.DefaultEnv == name {
				cfg.DefaultEnv = ""
				_ = writeTOML(configPath(), cfg)
			}
			fmt.Printf("clankerbox: environment %q removed\n", name)
			return nil
		},
	}
}

func envRebaseCmd() *cli.Command {
	return &cli.Command{
		Name:          "rebase",
		Usage:         "move an environment onto the current artifact version (fresh disk: guest state is lost)",
		ArgsUsage:     "NAME",
		ShellComplete: completeEnvNames,
		Flags:         []cli.Flag{&cli.BoolFlag{Name: "force", Usage: "skip the confirmation prompt"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			name, err := oneArg(cmd, "env rebase NAME")
			if err != nil {
				return err
			}
			if !envExists(name) {
				return fmt.Errorf("environment %q does not exist", name)
			}
			ec, err := loadEnvConfig(name)
			if err != nil {
				return err
			}
			release, err := lockEnv(name, fmt.Sprintf("environment %q is in use by a running clankerbox", name))
			if err != nil {
				return err
			}
			defer release()
			base, err := currentVersion()
			if err != nil {
				return err
			}
			meta, _ := loadEnvMeta(name)
			if meta != nil && meta.Base == base {
				fmt.Printf("clankerbox: environment %q already on %s\n", name, shortHash(base))
				return nil
			}
			err = confirmDestructive(cmd,
				fmt.Sprintf("Rebase %q to %s? The disk is recreated and guest state is lost.", name, shortHash(base)),
				"rebasing wipes the guest disk; pass --force to confirm in non-interactive use")
			if errors.Is(err, errDeclined) {
				fmt.Println("clankerbox: left alone")
				return nil
			}
			if err != nil {
				return err
			}

			if err := os.Remove(envDiskPath(name)); err != nil && !os.IsNotExist(err) {
				return err
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			if err := createEnvDisk(name, orDefault(ec.Disk, cfg.Disk)); err != nil {
				return err
			}
			if err := saveEnvMeta(name, base); err != nil {
				return err
			}
			fmt.Printf("clankerbox: environment %q rebased to %s (fresh disk)\n", name, shortHash(base))
			return nil
		},
	}
}

func envDefaultCmd() *cli.Command {
	return &cli.Command{
		Name:          "default",
		Usage:         "set the default environment ('none' clears it back to \"default\")",
		ArgsUsage:     "NAME|none",
		ShellComplete: completeEnvDefault,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			name, err := oneArg(cmd, "env default NAME|none")
			if err != nil {
				return err
			}
			if name != "none" && !envExists(name) {
				return fmt.Errorf("environment %q does not exist", name)
			}
			if err := setDefaultEnv(name); err != nil {
				return err
			}
			if name == "none" {
				fmt.Println("clankerbox: default_env cleared (plain runs use \"default\")")
			} else {
				fmt.Printf("clankerbox: default env is now %q\n", name)
			}
			return nil
		},
	}
}

// setDefaultEnv rewrites config.toml. BurntSushi's encoder emits no
// comments, so this replaces any hand-written comments in the file; only
// the default_env line is meant to be machine-managed.
func setDefaultEnv(name string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if name == "none" {
		name = ""
	}
	cfg.DefaultEnv = name
	return writeTOML(configPath(), cfg)
}

func pruneCmd() *cli.Command {
	return &cli.Command{
		Name:  "prune",
		Usage: "delete artifact versions no env is pinned to",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			// the build lock keeps prune from deleting an in-flight
			// versions/<hash>.partial and vice versa
			release, err := lockBuild("an artifact build is running; try prune afterwards")
			if err != nil {
				return err
			}
			defer release()
			keep, err := referencedVersions()
			if err != nil {
				return err
			}
			vs, err := listVersions()
			if err != nil {
				return err
			}
			removed := 0
			for _, v := range vs {
				if keep[v] {
					continue
				}
				if err := os.RemoveAll(filepath.Join(dataDir(), "versions", v)); err != nil {
					return err
				}
				fmt.Printf("clankerbox: pruned %s\n", shortHash(v))
				removed++
			}
			if removed == 0 {
				fmt.Println("clankerbox: nothing to prune")
			}
			return nil
		},
	}
}

// referencedVersions: active version plus every env-pinned version.
func referencedVersions() (map[string]bool, error) {
	cur, err := currentVersion()
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{cur: true}
	names, err := listEnvs()
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if m, _ := loadEnvMeta(n); m != nil {
			keep[m.Base] = true
		}
	}
	return keep, nil
}
