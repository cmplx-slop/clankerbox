package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// The interactive wizard behind `env create` and the confirmations in
// rm/rebase. It only speaks when stdin and stdout are both a TTY; every
// command stays fully scriptable by passing the corresponding flags.

type wizard struct {
	in  *bufio.Reader
	out *bufio.Writer
	tty bool
}

func newWizard() *wizard {
	w := &wizard{in: bufio.NewReader(os.Stdin), out: bufio.NewWriter(os.Stdout)}
	w.tty = interactive()
	return w
}

// ask prints "label [def]: " and returns the answer, or def when the user
// just presses enter (or stdin ends). Only called when stdin is a TTY.
func (w *wizard) ask(label, def string) string {
	if def != "" {
		fmt.Fprintf(w.out, "%s [%s]: ", label, def)
	} else {
		fmt.Fprintf(w.out, "%s: ", label)
	}
	w.out.Flush()
	line, err := w.in.ReadString('\n')
	if err != nil {
		return def
	}
	if v := strings.TrimSpace(line); v != "" {
		return v
	}
	return def
}

func (w *wizard) askSize(label, def string) string {
	for {
		v := w.ask(label, def)
		if _, err := parseSize(v); err == nil {
			return v
		}
		fmt.Fprintln(w.out, "  please use a size like 512M, 8G or 2T")
	}
}

func (w *wizard) askInt(label string, def int) int {
	for {
		v := w.ask(label, strconv.Itoa(def))
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 64 {
			return n
		}
		fmt.Fprintln(w.out, "  please give a core count between 1 and 64")
	}
}

// askRootfs loops over the distro names until the answer is a known
// flavor; every call site passes def from the global config.
func (w *wizard) askRootfs(label, def string) string {
	for {
		v := w.ask(label+" ("+strings.Join(rootfsFlavors, "/")+")", def)
		if validRootfs(v) {
			return v
		}
		fmt.Fprintln(w.out, "  please choose one of: "+strings.Join(rootfsFlavors, ", "))
	}
}

// yes asks a [y/N] question; only "y" accepts.
func (w *wizard) yes(prompt string) bool {
	return strings.ToLower(w.ask(prompt, "y/N")) == "y"
}
