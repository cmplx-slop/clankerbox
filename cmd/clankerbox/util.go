package main

import (
	"os"

	"golang.org/x/term"
)

// Shared helpers: anything used by more than one command file lands here.

// interactive is the repo's one terminal test: prompts (wizard) and
// editors (`edit` commands) only engage when both ends are TTYs.
func interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// shortHash: full version hashes never fit in a terminal line.
func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func quoteEmpty(s string) string {
	if s == "" {
		return "(shell)"
	}
	return s
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func orDefaultI(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}
