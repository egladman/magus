//go:build !noselfupdate

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/selfupdate"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/termkit"
	"github.com/egladman/magus/types"
)

// confirmInstall asks the caller to approve an install unless yes is set, and
// returns a non-nil error when they declined or when stdin is not a terminal
// and --yes was not given: a script piping this command must see a nonzero
// exit whenever nothing was installed, not the exit code of a prompt that
// silently returned nil after "aborted".
func confirmInstall(out io.Writer, in io.Reader, isTerminal, yes bool, version, host, targetPath string) error {
	if yes {
		return nil
	}
	if !isTerminal {
		return fmt.Errorf("non-interactive terminal: use --%s (-%s) to confirm the update", flags.FlagSelfUpdateYes, flags.FlagSelfUpdateY)
	}
	fmt.Fprintf(out, "Install magus %s from %s -> %s? [y/N] ", version, host, targetPath)
	var answer string
	_, scanErr := fmt.Fscanln(in, &answer)
	if scanErr != nil || strings.ToLower(strings.TrimSpace(answer)) != "y" {
		return fmt.Errorf("declined: magus %s was not installed", version)
	}
	return nil
}

// selfUpdateCompiled is true when the binary includes self-update support
// (the default; disable with -tags noselfupdate), enabling `self update`.
const selfUpdateCompiled = true

// A bare release tag always selects the signed channel, even when a file
// with the same name exists in the current directory.
func updateSource(args []string, pinned string) (release, local string, err error) {
	if len(args) > 1 {
		return "", "", exit.Usagef("magus self update: expected at most one VERSION or PATH")
	}
	if len(args) == 0 {
		return pinned, "", nil
	}
	if pinned != "" {
		return "", "", exit.Usagef("magus self update: cannot combine --version with VERSION or PATH")
	}
	arg := args[0]
	path := filepath.ToSlash(arg)
	if filepath.IsAbs(arg) || strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
		return "", arg, nil
	}
	if v, _ := types.ParseVersion(arg); v.Original == "" {
		return "", "", exit.Usagef("magus self update: expected a release version or an explicit path (e.g. ./magus-new), got %q", arg)
	}
	return arg, "", nil
}

// selfUpdateCommand implements `magus self update`; selfupdate.Update holds the flow.
func selfUpdateCommand(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("self update", flag.ContinueOnError)
	bindDisplayFlags(fs)
	fs.Usage = func() { printRegisteredHelp(fs) }
	// -y and --yes are one switch, which the registry expresses with AliasOf.
	uf := flags.BindSelfUpdate(fs)
	if err := command.Parse(fs, args); err != nil {
		return err
	}
	release, local, err := updateSource(fs.Args(), uf.Version)
	if err != nil {
		return err
	}
	format, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	structured := format.Format != outputText

	prompt := io.Writer(os.Stdout)
	if structured {
		prompt = os.Stderr
	}
	res, err := selfupdate.Update(ctx, selfupdate.Request{
		Current: version,
		Version: release,
		Local:   local,
		BinDir:  uf.BinDir,
		Check:   uf.Check,
		DryRun:  uf.DryRun,
		Force:   uf.Force,
		Confirm: func(release, host, target string) error {
			if local != "" {
				slog.WarnContext(ctx, fmt.Sprintf("WARNING: magus will run local code from %q without verifying a release signature and install it at %q. Proceed only if you trust this file.", host, target), attr.Notice(""))
			}
			return confirmInstall(prompt, os.Stdin, termkit.StdinIsTerminal(), uf.Yes, release, host, target)
		},
	})
	if err != nil {
		return err
	}
	if structured {
		name := res.Latest
		if res.Local != "" {
			name = res.Path
		}
		return emitRecord(format, selfUpdateOutput{Current: res.Current, Latest: res.Latest, Path: res.Path, Outcome: res.Outcome, Local: res.Local}, []string{name})
	}
	switch res.Outcome {
	case selfupdate.OutcomeChecked:
		selfupdate.PrintUpdateStatus(res.Latest, res.Current)
	case selfupdate.OutcomeDryRun:
		if res.Local != "" {
			fmt.Printf("dry-run: would run and install %q -> %q (no release signature verification)\n", res.Local, res.Path)
			return nil
		}
		fmt.Printf("dry-run: would install magus %s -> %s\n", res.Latest, res.Path)
	default:
		fmt.Printf("magus %s installed to %s\n", res.Latest, res.Path)
	}
	return nil
}

type selfUpdateOutput struct {
	Current string `json:"current"`
	Latest  string `json:"latest"`
	Path    string `json:"path,omitempty"`
	Local   string `json:"local,omitempty"`
	Outcome string `json:"outcome"`
}
