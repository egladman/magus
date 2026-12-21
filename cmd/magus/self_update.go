//go:build !noselfupdate

package main

import (
	"context"
	"encoding/hex"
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

func confirmLocal(in io.Reader, out io.Writer, terminal, yes, pinned bool, build selfupdate.Result) error {
	if _, err := fmt.Fprintf(out, "WARNING: magus will run %q as the current user without verifying a release signature, even if installation fails.\nTarget: %q\nSHA-256: %s\n", build.Local, build.Path, build.SHA256); err != nil {
		return err
	}
	if yes && pinned {
		return nil
	}
	if yes || !terminal {
		return fmt.Errorf("non-interactive local updates require --yes and --sha256 with a digest from a trusted source")
	}
	fmt.Fprint(out, "Run and install this local build? [y/N] ")
	var answer string
	if _, err := fmt.Fscanln(in, &answer); err != nil || !strings.EqualFold(answer, "y") {
		return fmt.Errorf("declined: local build was not run or installed")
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
	fs.Visit(func(f *flag.Flag) {
		if f.Name == flags.FlagSelfUpdateSha256 {
			if digest, decodeErr := hex.DecodeString(uf.Sha256); decodeErr != nil || len(digest) != 32 {
				err = exit.Usagef("magus self update: --sha256 requires exactly 64 hex digits")
			}
		}
	})
	if err != nil {
		return err
	}
	format, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	structured := format.Format != outputText

	prompt := io.Writer(os.Stdout)
	if structured || local != "" {
		prompt = os.Stderr
	}
	res, err := selfupdate.Update(ctx, selfupdate.Request{
		Current: version,
		Version: release,
		Local:   local,
		SHA256:  uf.Sha256,
		BinDir:  uf.BinDir,
		Check:   uf.Check,
		DryRun:  uf.DryRun,
		Force:   uf.Force,
		Confirm: func(release, host, target string) error {
			return confirmInstall(prompt, os.Stdin, termkit.StdinIsTerminal(), uf.Yes, release, host, target)
		},
		ConfirmLocal: func(build selfupdate.Result) error {
			return confirmLocal(os.Stdin, prompt, termkit.StdinIsTerminal(), uf.Yes, uf.Sha256 != "", build)
		},
	})
	if err != nil {
		return err
	}
	if res.Local != "" && res.Outcome == selfupdate.OutcomeDryRun {
		slog.WarnContext(ctx, "Local file has no release signature verification. Dry run did not execute it or check its build stamp.", attr.Notice(""))
	}
	if structured {
		name := res.Latest
		if res.Local != "" {
			name = res.Path
		}
		return emitRecord(format, selfUpdateOutput{Current: res.Current, Latest: res.Latest, Path: res.Path, Outcome: res.Outcome, Local: res.Local, SHA256: res.SHA256}, []string{name})
	}
	switch res.Outcome {
	case selfupdate.OutcomeChecked:
		selfupdate.PrintUpdateStatus(res.Latest, res.Current)
	case selfupdate.OutcomeDryRun:
		if res.Local != "" {
			fmt.Printf("dry-run: would run and install %q -> %q (SHA-256: %s)\n", res.Local, res.Path, res.SHA256)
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
	SHA256  string `json:"sha256,omitempty"`
	Outcome string `json:"outcome"`
}
