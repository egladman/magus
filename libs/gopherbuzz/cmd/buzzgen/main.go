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
	config   string
	root     string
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
		Usage: "buzzgen [--config <file>] [--dir <module>] [--root <folder>] <package>...",
		Long: "Each package becomes gen/<package>.buzz beside its Go source.\n" +
			"Every declaration left out is one line of gen/refusals.jsonl at the module\n" +
			"root, with the gap that refused it and who must close it: buzzgen, buzz or\n" +
			"a library.",
		Flags: []command.Flag{
			{Name: "config", Kind: command.String, Doc: "read generation settings from this YAML file", Target: &o.config},
			{Name: "dir", Kind: command.String, Default: ".", Doc: "the Go module to load packages from", Target: &o.dir},
			{Name: "root", Kind: command.String, Doc: "write under this `folder` in place of the module root, keeping each package's path", Target: &o.root},
		},
		Run: func(ctx context.Context, inv command.Invocation) error {
			o.patterns = inv.Args
			return run(ctx, o)
		},
	}
}

func run(ctx context.Context, o opts) error {
	if len(o.patterns) == 0 {
		return fmt.Errorf("buzzgen: name at least one package, such as ./...")
	}
	paths, err := expand(ctx, o.dir, o.patterns)
	if err != nil {
		return err
	}
	var cfg buzzgen.Config
	if o.config != "" {
		cfg, err = buzzgen.ReadConfig(o.config)
		if err != nil {
			return err
		}
	}
	program, err := buzzgen.Load(o.dir, cfg, paths...)
	if err != nil {
		return err
	}
	root := o.root
	if root == "" {
		first, err := program.Package(paths[0])
		if err != nil {
			return err
		}
		if first.Module == nil {
			return fmt.Errorf("buzzgen: %s is in no Go module: name the folder to write under with --root", paths[0])
		}
		root = first.Module.Dir
	}
	modules, err := program.Generate(paths, buzzgen.Base())
	if err != nil {
		return err
	}
	lowered, refused, err := write(root, modules)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "buzzgen: %d package(s): %d declaration(s) lowered, %d refused; see %s\n",
		len(paths), lowered, refused, filepath.Join(root, refusalsFile))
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

// refusalsFile sits beside the support module, in the root's own gen folder.
var refusalsFile = filepath.Join("gen", "refusals.jsonl")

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

func write(root string, modules []buzzgen.Module) (lowered, refused int, err error) {
	var lines []byte
	for _, m := range modules {
		path := filepath.Join(root, filepath.FromSlash(m.Path)+".buzz")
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
	refusals := filepath.Join(root, refusalsFile)
	if err := os.MkdirAll(filepath.Dir(refusals), 0o755); err != nil {
		return 0, 0, err
	}
	return lowered, refused, os.WriteFile(refusals, lines, 0o644)
}
