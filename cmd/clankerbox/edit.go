package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/urfave/cli/v3"
)

// The editor plumbing shared by `config edit` and `env edit`, plus the
// `config` command group itself (config.go is kept to model + loading).
//
// openInEditor and warnInvalidConfig back both edit commands, which
// follow the same contract: a file that no longer parses still opens,
// with a warning - re-running the command is the repair path for a bad
// save. And both re-read and validate after the editor exits, strict as
// at boot, so a typo surfaces here and not as a failed run later.

func openInEditor(path string) error {
	if !interactive() {
		return errors.New("editing needs a terminal")
	}
	ed := os.Getenv("VISUAL")
	if ed == "" {
		ed = os.Getenv("EDITOR")
	}
	if ed == "" {
		// Debian's alternatives system provides /usr/bin/editor
		// precisely so tools can default sensibly when nothing is
		// configured; only if that is missing do we ask.
		if _, err := exec.LookPath("editor"); err != nil {
			return errors.New("no editor found: set $EDITOR (or $VISUAL), or install one that provides /usr/bin/editor")
		}
		ed = "editor"
	}
	argv := strings.Fields(ed)
	xc := exec.Command(argv[0], append(argv[1:], path)...)
	xc.Stdin, xc.Stdout, xc.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := xc.Run(); err != nil {
		return fmt.Errorf("editor %q failed: %w", ed, err)
	}
	return nil
}

func warnInvalidConfig(err error) {
	fmt.Fprintf(os.Stderr, "clankerbox: warning: config currently invalid: %v\n", err)
}

func configCmd() *cli.Command {
	return &cli.Command{
		Name:   "config",
		Usage:  "manage the global config.toml",
		Action: nil, // no Action + subcommands: v3 prints the subcommand help
		Commands: []*cli.Command{
			configEditCmd(),
		},
	}
}

func configEditCmd() *cli.Command {
	return &cli.Command{
		Name:  "edit",
		Usage: "open the global config file in an editor ($VISUAL, $EDITOR, or editor)",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 0 {
				return errors.New("usage: clankerbox config edit")
			}
			p := configPath()
			if _, err := loadConfig(); err != nil {
				warnInvalidConfig(err)
			}
			if err := openInEditor(p); err != nil {
				return err
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			if err := cfg.Network.validate(); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			fmt.Printf("clankerbox: config now memory=%s cores=%d disk=%s agent=%s\n",
				cfg.Memory, cfg.SMP, cfg.Disk, quoteEmpty(cfg.Agent))
			return nil
		},
	}
}
