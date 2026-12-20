package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/egladman/magus/libs/clikit/exit"
)

// selfCommand is the dispatcher for `magus self <subcommand>`.
//
// This file carries NO build tag, and that is the point. `self` is the noun for
// "things magus does to its own installation", and only the UPDATER is what
// `-tags noselfupdate` removes. The dispatcher used to be written twice, once per
// tag, so every subcommand had to be added to both files and a subcommand that has
// nothing to do with updating still disappeared from the stub if you forgot. The
// tagged files now supply one function each (selfUpdateCommand), and everything else
// lives here and works in both builds.
func selfCommand(ctx context.Context, _ string, args []string) error {
	if len(args) == 0 {
		selfCommandUsage()
		return exit.Usagef("magus self: subcommand required (want %s)", selfSubcommands())
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "-h", "--help", "help":
		selfCommandUsage()
		return nil
	case "update":
		return selfUpdateCommand(ctx, rest)
	case "install-shorthand":
		return installShorthandCommand(rest)
	case "completion":
		return completion(rest)
	case "man":
		return manCommand(rest)
	default:
		selfCommandUsage()
		return exit.Usagef("magus self: unknown subcommand %q (want %s)", sub, selfSubcommands())
	}
}

// selfSubcommands names what this build actually offers, so the error a
// noselfupdate binary prints does not advertise a subcommand it will refuse.
func selfSubcommands() string {
	spec, _ := commandAt("self")
	names := make([]string, 0, len(spec.Children))
	for _, c := range spec.Children {
		names = append(names, c.Name)
	}
	return strings.Join(names, ", ")
}

func selfCommandUsage() {
	spec, _ := commandAt("self")
	fmt.Fprintf(os.Stderr, "Usage: %s\n\n%s\n\nSubcommands:\n", spec.Usage, spec.Long)
	for _, c := range spec.Children {
		fmt.Fprintf(os.Stderr, "  %-20s %s\n", c.Name, c.Short)
	}
	fmt.Fprintln(os.Stderr, "\nRun 'magus self <subcommand> --help' for subcommand flags.")
}
