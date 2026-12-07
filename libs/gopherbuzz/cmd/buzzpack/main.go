package main

import (
	"context"
	"fmt"
	"io"
	"runtime"

	"github.com/egladman/magus/libs/clikit/command"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	pack "github.com/egladman/magus/libs/gopherbuzz/package"
)

// Build metadata is injected at link time. The defaults serve `go run`.
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	line := fmt.Sprintf("buzzpack %s (gopherbuzz commit %s, buzz %s, manifest %s)",
		version, commit, buzz.LanguageVersion, pack.APIVersion)
	command.Main(buzzpackCommand(run), command.WithVersion(line))
}

// opts holds the parsed command line.
type opts struct {
	manifest string
	outDir   string
	check    bool
	verbose  bool
}

func buzzpackCommand(run func(context.Context, opts, io.Writer) error) command.Command {
	var o opts
	return command.Command{
		Name:  "buzzpack",
		Short: "buzzpack - package a Buzz application as one executable",
		Usage: "buzzpack [options]",
		Long: "Reads a manifest and generates a Go launcher in the directory its launcher key names.\n" +
			"With the go on PATH it precompiles the Buzz sources and builds the launcher, which\n" +
			"embeds the bytecode.\n" +
			"It writes the application for this platform: a signed .app on macOS, an executable\n" +
			"with a desktop entry and an icon on Linux.",
		Flags: []command.Flag{
			{Name: "manifest", Kind: command.String, Default: pack.ManifestName, Doc: "read the application from `file`", Target: &o.manifest},
			{Name: "out", Kind: command.String, Default: "dist", Doc: "write the application to `dir`", Target: &o.outDir},
			{Name: "check", Kind: command.Bool, Default: false, Doc: "report what a build would refuse, and write nothing", Target: &o.check},
			{Name: "verbose", Kind: command.Bool, Default: false, Doc: "print each tool's command line", Target: &o.verbose},
		},
		Run: func(ctx context.Context, inv command.Invocation) error {
			if len(inv.Args) > 0 {
				return fmt.Errorf("buzzpack takes no argument, got %q", inv.Args[0])
			}
			return run(ctx, o, inv.Stdout)
		},
	}
}

func run(ctx context.Context, o opts, stdout io.Writer) error {
	app, err := pack.Load(o.manifest)
	if err != nil {
		return err
	}
	if o.check {
		if err := pack.Check(app, runtime.GOOS); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s %s: nothing to refuse\n", app.Name, app.Version)
		return nil
	}
	options := pack.Options{OutDir: o.outDir}
	if o.verbose {
		options.Log = stdout
	}
	res, err := pack.Build(ctx, app, options)
	if err != nil {
		return err
	}
	for _, written := range []string{res.Bundle, res.Executable, res.Desktop, res.Icon} {
		if written != "" {
			fmt.Fprintln(stdout, written)
		}
	}
	return nil
}
