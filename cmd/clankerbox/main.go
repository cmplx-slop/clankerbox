package main

import (
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"

	"github.com/urfave/cli/v3"
)

// clankerbox runs coding agents in a local microVM that shares the caller's
// workdir at /shared. This file is just the map of the tool; each command
// lives in the file for the thing it operates on:
//
//	run.go     the here/shell boot path: flag + env resolution, exec.sh
//	runvm.go   the QEMU/vmgate machinery and the poweroff-first teardown
//	build.go   first-run bootstrap: embedded recipes -> docker build -> store
//	env*.go    named persistent environments (model in env.go, CLI + the
//	           version `prune` in env_cmds.go, wizard in wizard.go)
//	doctor.go  maintenance: doctor, update, version
//	edit.go    the `config` command group and the editor plumbing env edit shares
//	config.go  global config.toml; layout.go the on-disk layout and locks; net.go the vmgate seam
//	signals.go the Ctrl-C/SIGTERM context; util.go small shared helpers
//	completion.go env-name tab completion layered on urfave's built-in
//
// version is the module version stamped by the go toolchain: go install
// records the tag/pseudo-version, a go build inside a git checkout derives
// a VCS pseudo-version (+dirty when uncommitted), anything else is "dev".
var version = buildVersion()

func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}

func main() {
	ctx, cancel := signalContext()
	defer cancel()

	app := &cli.Command{
		Name:    "clankerbox",
		Usage:   "run coding agents in a local microvm that shares your workdir",
		Version: version,
		// adds the hidden `completion <shell>` command (bash/zsh/fish/pwsh)
		EnableShellCompletion: true,
		Commands: []*cli.Command{
			hereCmd(),
			shellCmd(),
			envCmd(),
			configCmd(),
			doctorCmd(),
			updateCmd(),
			pruneCmd(),
			versionCmd(),
		},
	}
	// Actions report guest exit codes as cli.Exit("", code): urfave handles
	// that inside app.Run (its OsExiter exits there and then), so the
	// handler below only ever sees internal errors -> message + exit 1.
	if err := app.Run(ctx, os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "clankerbox: %v\n", err)
		os.Exit(1)
	}
}

func newLogger() *slog.Logger {
	level := slog.LevelInfo
	if os.Getenv("CLANKERBOX_DEBUG") != "" {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}
