package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// signalContext cancels when the CLI gets SIGINT or SIGTERM. On a TTY
// that in practice means `kill` or a signal from another terminal: the
// console chardev runs the terminal raw with signal=off, so the user's
// Ctrl-C reaches the *guest* as a serial byte and the in-terminal exit
// is Ctrl-A x (which ends QEMU, surfacing through waitCh, not here).
// Without a TTY (piped stdin, E2E) nothing goes raw and Ctrl-C hits
// this directly — the ordinary Ctrl-C path for scripts.
func signalContext() (context.Context, func()) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	return ctx, stop
}
