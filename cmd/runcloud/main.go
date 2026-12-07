// Command runcloud is an unofficial CLI for the RunCloud API v3.
package main

import (
	"os"

	"golang.org/x/term"

	"github.com/fernando-789-mx/runcloud-cli/internal/cli"
)

// version is set at release time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(cli.Run(os.Args[1:], cli.Env{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Stdin:  os.Stdin,
		// Both ends must be a terminal: a person has to see the question and
		// type the answer.
		IsTTY: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
		},
		Getenv:  os.Getenv,
		Version: version,
	}))
}
