package stutter

import (
	"errors"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/conventions/internal/source"
	"golang.org/x/tools/go/analysis"
)

const message = "%s.%s stutters: it reads as %s.%s... at every call site; drop the package name from the " +
	"symbol, or add %q to stutter's allow setting and say why"

const defaultMinPackageLen = 3

// Options configures the analyzer returned by [New]. The zero value checks
// every package whose name is three bytes or longer.
type Options struct {
	// MinPackageLen is the shortest package name checked, in bytes; zero means
	// 3. A two-letter package shares a prefix with too many ordinary words for
	// the match to mean much.
	MinPackageLen int `json:"min-package-len"`

	// Allow names packages whose exported names repeat the package on purpose.
	Allow []string `json:"allow"`
}

// New returns the analyzer configured by opts, erroring on a negative
// MinPackageLen.
func New(opts Options) (*analysis.Analyzer, error) {
	if opts.MinPackageLen < 0 {
		return nil, errors.New("stutter: min-package-len is negative")
	}
	if opts.MinPackageLen == 0 {
		opts.MinPackageLen = defaultMinPackageLen
	}
	return &analysis.Analyzer{
		Name: "stutter",
		Doc:  "report exported names that repeat their package's name",
		Run:  func(pass *analysis.Pass) (any, error) { return nil, run(pass, opts) },
	}, nil
}

func checkConstructor(pass *analysis.Pass, pkg string, id *ast.Ident) {
	if id.Name != "New" && !strings.EqualFold(id.Name, "New"+pkg) {
		return
	}
	fn, ok := pass.TypesInfo.Defs[id].(*types.Func)
	if !ok {
		return
	}
	results := fn.Signature().Results()
	if results.Len() == 0 {
		return
	}
	t := types.Unalias(results.At(0).Type())
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() != pass.Pkg || !named.Obj().Exported() {
		return
	}
	name := named.Obj().Name()
	if strings.EqualFold(name, pkg) {
		if id.Name == "New"+name {
			pass.Reportf(id.Pos(), "%s.%s repeats the package name, use %s.New", pkg, id.Name, pkg)
		}
		return
	}
	scope := pass.Pkg.Scope()
	if id.Name != "New" || scope.Lookup("New"+name) != nil {
		return
	}
	for _, candidate := range scope.Names() {
		if !ast.IsExported(candidate) || !strings.EqualFold(candidate, pkg) {
			continue
		}
		if _, ok := scope.Lookup(candidate).(*types.TypeName); ok {
			pass.Reportf(id.Pos(), "%s.New returns %s, use %s.New%s", pkg, name, pkg, name)
		}
		return
	}
}

func run(pass *analysis.Pass, opts Options) error {
	pkg := strings.TrimSuffix(pass.Pkg.Name(), "_test")
	if pkg == "main" || len(pkg) < opts.MinPackageLen || slices.Contains(opts.Allow, pkg) {
		return nil
	}
	files, err := source.Files(pass)
	if err != nil {
		return err
	}
	check := func(id *ast.Ident) {
		name := id.Name
		if ast.IsExported(name) && len(name) > len(pkg) && strings.EqualFold(name[:len(pkg)], pkg) {
			pass.Reportf(id.Pos(), message, pkg, name, pkg, pkg, pkg)
		}
	}
	for _, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					check(d.Name)
					checkConstructor(pass, pkg, d.Name)
				}
			case *ast.GenDecl:
				if d.Tok == token.IMPORT {
					continue
				}
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						check(s.Name)
					case *ast.ValueSpec:
						for _, id := range s.Names {
							check(id)
						}
					}
				}
			}
		}
	}
	return nil
}
