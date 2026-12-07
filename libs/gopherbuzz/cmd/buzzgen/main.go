package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/gopherbuzz/buzzgen"
	"golang.org/x/tools/go/packages"
)

// opts holds the parsed command line.
type opts struct {
	dir      string
	out      string
	patterns []string
}

func main() {
	command.Main(buzzgenCommand(run))
}

func buzzgenCommand(run func(context.Context, opts) error) command.Command {
	var o opts
	return command.Command{
		Name:  "buzzgen",
		Short: "buzzgen - lower Go packages to Buzz modules",
		Usage: "buzzgen --out <folder> [--dir <module>] <package>...",
		Long: "Each package becomes <out>/<path>.buzz, its path taken relative to its module.\n" +
			"Every declaration left out is one line of <out>/refusals.jsonl, with the gap\n" +
			"that refused it and who must close it: buzzgen, buzz or a library.",
		Flags: []command.Flag{
			{Name: "dir", Kind: command.String, Default: ".", Doc: "the Go module to load packages from", Target: &o.dir},
			{Name: "out", Kind: command.String, Doc: "the `folder` to write Buzz modules into", Target: &o.out},
		},
		Run: func(ctx context.Context, inv command.Invocation) error {
			o.patterns = inv.Args
			return run(ctx, o)
		},
	}
}

func run(ctx context.Context, o opts) error {
	if o.out == "" {
		return fmt.Errorf("buzzgen: --out names the folder to write into")
	}
	if len(o.patterns) == 0 {
		return fmt.Errorf("buzzgen: name at least one package, such as ./...")
	}
	paths, err := expand(ctx, o.dir, o.patterns)
	if err != nil {
		return err
	}
	program, err := buzzgen.Load(o.dir, buzzgen.Config{}, paths...)
	if err != nil {
		return err
	}
	modules, err := program.Generate(paths)
	if err != nil {
		return err
	}
	lowered, refused, err := write(o.out, modules)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "buzzgen: %d package(s): %d declaration(s) lowered, %d refused; see %s\n",
		len(paths), lowered, refused, filepath.Join(o.out, refusalsFile))
	return nil
}

// expand resolves package patterns such as ./... to import paths.
func expand(ctx context.Context, dir string, patterns []string) ([]string, error) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName, Dir: dir, Context: ctx}, patterns...)
	if err != nil {
		return nil, fmt.Errorf("buzzgen: resolve packages: %w", err)
	}
	var paths []string
	for _, pkg := range pkgs {
		for _, e := range pkg.Errors {
			return nil, fmt.Errorf("buzzgen: %s: %s", pkg.PkgPath, e)
		}
		paths = append(paths, pkg.PkgPath)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("buzzgen: %v matched no package in %s", patterns, dir)
	}
	slices.Sort(paths)
	return paths, nil
}

const refusalsFile = "refusals.jsonl"

// refusalLine is one refusal as refusals.jsonl records it.
type refusalLine struct {
	Package string `json:"package"`
	Decl    string `json:"decl"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Gap     string `json:"gap"`
	Lacks   string `json:"lacks"`
	Message string `json:"message"`
}

func write(out string, modules []buzzgen.Module) (lowered, refused int, err error) {
	var lines []byte
	for _, m := range modules {
		path := filepath.Join(out, filepath.FromSlash(m.Path)+".buzz")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return 0, 0, err
		}
		if err := os.WriteFile(path, []byte(m.Source), 0o644); err != nil {
			return 0, 0, err
		}
		lowered += len(m.Lowered)
		refused += len(m.Refusals)
		for _, r := range m.Refusals {
			line, err := json.Marshal(refusalLine{
				Package: m.Package, Decl: r.Decl, File: r.Pos.Filename, Line: r.Pos.Line,
				Gap: r.Gap.Name, Lacks: string(r.Gap.Lacks), Message: r.Message,
			})
			if err != nil {
				return 0, 0, err
			}
			lines = append(append(lines, line...), '\n')
		}
	}
	return lowered, refused, os.WriteFile(filepath.Join(out, refusalsFile), lines, 0o644)
}
