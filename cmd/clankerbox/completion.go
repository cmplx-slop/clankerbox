package main

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"
)

// Environment-name completion, layered on urfave's default candidates
// (which the shell scripts fetch by re-invoking us with
// --generate-shell-completion). Candidate lines are "name:description".

// completeEnvNames suits the commands whose single argument is an env
// name (env show/edit/rm/rebase).
func completeEnvNames(ctx context.Context, cmd *cli.Command) {
	cli.DefaultCompleteWithFlags(ctx, cmd)
	printEnvNames(cmd)
}

// `env default NAME` also takes the literal "none" (unset the default).
func completeEnvDefault(ctx context.Context, cmd *cli.Command) {
	cli.DefaultCompleteWithFlags(ctx, cmd)
	printEnvNames(cmd)
	fmt.Fprintf(cmd.Root().Writer, "none:unset the default environment\n")
}

// For here/shell the first positional is the *guest* command, so env
// names only belong in the candidates while -e's value slot is open.
func completeEnvAfterFlag(ctx context.Context, cmd *cli.Command) {
	cli.DefaultCompleteWithFlags(ctx, cmd)
	if envSlotOpen(cmd) {
		printEnvNames(cmd)
	}
}

// envSlotOpen reconstructs where the cursor is from the words urfave's
// scripts send back. A trailing valueless "-e" is never applied — in
// completion mode urfave deliberately leaves it in the positional args
// ("here -e <TAB>"), and "--env=" applies with an empty value. A value
// that parsed ("here -e pe<TAB>") is indistinguishable from one already
// completed ("here -e work <TAB> guestcmd"), so the tie-breaker is the
// env file: a value that names an existing env has left the slot,
// anything else is still being typed.
func envSlotOpen(cmd *cli.Command) bool {
	if cmd.IsSet("env") {
		return !envExists(cmd.String("env"))
	}
	args := cmd.Args().Slice()
	if len(args) == 0 {
		return false
	}
	last := args[len(args)-1]
	return last == "-e" || last == "--env"
}

func printEnvNames(cmd *cli.Command) {
	names, err := listEnvs()
	if err != nil {
		return
	}
	for _, n := range names {
		desc := "clankerbox environment"
		if ec, err := loadEnvConfig(n); err == nil && ec.Agent != "" {
			desc = "agent: " + ec.Agent
		}
		fmt.Fprintf(cmd.Root().Writer, "%s:%s\n", n, desc)
	}
}
