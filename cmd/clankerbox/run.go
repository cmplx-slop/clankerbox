package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

func hereCmd() *cli.Command {
	return &cli.Command{
		Name:          "here",
		Usage:         "boot the microVM with the current directory shared and run an agent on it",
		ArgsUsage:     "[cmd args… | -- cmd args…]",
		ShellComplete: completeEnvAfterFlag,
		Flags: append(runFlags(),
			&cli.StringFlag{Name: "agent", Usage: "agent to run, overrides config (opencode, claude-code, codex, pi…)"},
		),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			name, cfg, err := envForRun(cmd, cfg)
			if err != nil {
				return err
			}

			// NB: in cli v3, Args() for a subcommand is already positioned
			// past the command name — Tail() here would eat argv[0] of the
			// user's command (observed: `-- sh -c …` shipped `-c` as the
			// command word into the guest).
			var cmdline []string
			if tail := cmd.Args().Slice(); len(tail) > 0 {
				cmdline = tail
			} else if a := cmd.String("agent"); a != "" {
				cmdline = agentCommand(a)
			} else if cfg.Agent != "" {
				cmdline = agentCommand(cfg.Agent)
			}

			return runAndExit(ctx, cfg, name, cmdline, cmd.Bool("ephemeral"))
		},
	}
}

func shellCmd() *cli.Command {
	return &cli.Command{
		Name:          "shell",
		Usage:         "boot the microVM and drop into a root shell on the serial console",
		ShellComplete: completeEnvAfterFlag,
		Flags:         runFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			name, cfg, err := envForRun(cmd, cfg)
			if err != nil {
				return err
			}
			return runAndExit(ctx, cfg, name, nil, cmd.Bool("ephemeral"))
		},
	}
}

func runFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "env", Aliases: []string{"e"},
			Usage: "environment to boot (default: default_env, else \"default\")"},
		&cli.StringFlag{Name: "memory", Usage: "override config memory, e.g. 2G"},
		&cli.IntFlag{Name: "smp", Usage: "override config core count"},
		&cli.StringFlag{Name: "disk", Usage: "upper size for --ephemeral runs (env disks keep their created size)"},
		&cli.StringFlag{Name: "rootfs", Usage: "guest distro for this run (debian, arch); overrides env and config"},
		&cli.BoolFlag{Name: "no-net", Usage: "start the VM without a NIC"},
		&cli.BoolFlag{Name: "ephemeral", Usage: "throwaway guest state instead of the env's persistent disk"},
	}
}

// envForRun resolves the environment for a boot: flag > default_env >
// "default", auto-creating only "default" on first use. Flags win over
// both config layers. The bootstrap (first run builds the artifacts)
// belongs here, ahead of ensureEnv: pinning the default env's meta needs
// the version store to exist.
func envForRun(cmd *cli.Command, cfg *Config) (string, *Config, error) {
	if err := ensureArtifacts(); err != nil {
		return "", nil, err
	}
	// The --rootfs flag must land in cfg BEFORE ensureEnv snapshots the
	// default env, so a first run with `--rootfs arch` seeds the default
	// env with arch (and the flavor prompt defaults to it).
	if v := cmd.String("rootfs"); v != "" {
		if !validRootfs(v) {
			return "", nil, fmt.Errorf("--rootfs must be one of: %s", strings.Join(rootfsFlavors, ", "))
		}
		cfg.Rootfs = v
	}
	name := envNameFor(cmd, cfg)
	if err := ensureEnv(name, cfg, cmd.IsSet("rootfs")); err != nil {
		return "", nil, err
	}
	ec, err := loadEnvConfig(name)
	if err != nil {
		return "", nil, err
	}
	merged := mergeEnv(cfg, ec)
	if err := applyOverrides(cmd, merged); err != nil {
		return "", nil, err
	}
	return name, merged, nil
}

func applyOverrides(cmd *cli.Command, cfg *Config) error {
	if v := cmd.String("memory"); v != "" {
		cfg.Memory = v
	}
	if cmd.IsSet("smp") {
		n := int(cmd.Int("smp"))
		if n <= 0 {
			return fmt.Errorf("--smp must be a positive number of cores")
		}
		cfg.SMP = n
	}
	if v := cmd.String("disk"); v != "" {
		cfg.Disk = v
	}
	if v := cmd.String("rootfs"); v != "" {
		cfg.Rootfs = v // already validated earlier in envForRun
	}
	if cmd.Bool("no-net") {
		cfg.Network.Disable = true
	}
	return nil
}

// Unknown agent names are assumed to be commands already installed in the
// guest and run verbatim.
func agentCommand(name string) []string {
	switch name {
	case "claude-code", "claude":
		return []string{"claude"}
	default:
		return []string{name}
	}
}

func runAndExit(ctx context.Context, cfg *Config, envName string, cmdline []string, ephemeral bool) error {
	code, err := boot(ctx, cfg, envName, cmdline, ephemeral)
	if err != nil {
		return err
	}
	if code != 0 {
		return cli.Exit("", code)
	}
	return nil
}

func boot(ctx context.Context, cfg *Config, envName string, cmdline []string, ephemeral bool) (int, error) {
	arts, diskFormat, err := artifactsForEnv(envName, ephemeral, cfg.Rootfs)
	if err != nil {
		return 0, err
	}
	unlock, err := lockEnv(envName, fmt.Sprintf("another clankerbox run owns environment %q; it will not share the upper disk", envName))
	if err != nil {
		return 0, err
	}
	defer unlock()

	cleanStaleRuns()
	wd, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	paths := newRunPaths(fmt.Sprintf("%d", time.Now().UnixNano()))
	if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
		return 0, err
	}
	liveRelease, err := lockRun(paths)
	if err != nil {
		return 0, err
	}
	defer liveRelease()

	if !ephemeral {
		paths.Disk = envDiskPath(envName) // created on demand by prepareUpper
	}

	// qemu options are comma-delimited, and host paths get interpolated
	// straight into them: a comma anywhere would silently re-cut the
	// option string (or inject options). Refuse instead.
	for _, p := range []string{wd, paths.Disk, arts.Kernel, arts.Rootfs, arts.Initrd} {
		if strings.Contains(p, ",") {
			return 0, fmt.Errorf("paths containing commas break qemu's option parsing: %s", p)
		}
	}

	if len(cmdline) > 0 {
		if err := writeExecScript(paths.Exec, cfg, cmdline); err != nil {
			return 0, err
		}
	}

	accel := "kvm"
	if !kvmUsable() {
		accel = "tcg"
		fmt.Fprintln(os.Stderr, "clankerbox: no usable /dev/kvm, falling back to TCG (slow)")
	}

	code, err := runVM(ctx, &runOpts{
		Artifacts:  arts,
		Config:     cfg,
		Paths:      paths,
		WorkDir:    wd,
		EnvName:    envName,
		Accelerate: accel,
		DiskFormat: diskFormat,
	}, newLogger())

	if code == 127 {
		fmt.Fprintln(os.Stderr, "clankerbox: command not found in the guest — it is not in the base image yet; install it inside the VM or use `clankerbox shell`")
	}
	if code != 0 || err != nil {
		// Any failure keeps the scene; cleanStaleRuns purges after 24h.
		// Say so: the exec.sh in there holds the forwarded secrets.
		fmt.Fprintf(os.Stderr, "clankerbox: run dir kept for postmortem: %s (contains forwarded secrets; purged after 24h)\n", paths.Dir)
	} else {
		os.RemoveAll(paths.Dir)
	}
	return code, err
}

// writeExecScript drops the guest-visible launch script into the run
// channel. It carries forwarded secrets: 0600 on the host, read by the
// guest as root over 9p.
func writeExecScript(path string, cfg *Config, cmdline []string) error {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n# generated by clankerbox; contains forwarded secrets\n")
	b.WriteString("export TERM=${TERM:-xterm-256color}\n")
	b.WriteString("export CLANKERBOX=1\n")
	for _, name := range cfg.PassEnv {
		if v, ok := os.LookupEnv(name); ok && v != "" {
			fmt.Fprintf(&b, "export %s=%s\n", name, shellQuote(v))
		}
	}
	quoted := make([]string, len(cmdline))
	for i, arg := range cmdline {
		quoted[i] = shellQuote(arg)
	}
	b.WriteString("cd /shared\n")
	b.WriteString(strings.Join(quoted, " "))
	b.WriteString("\n")
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
