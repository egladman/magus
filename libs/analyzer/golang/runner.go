package golang

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"
)

type request struct {
	Root        string
	Project     string
	Files       []string
	Passes      map[string]map[string]any
	Baselines   map[string][]exception
	Environment map[string]string

	// Catalog asks what each pass reports and runs none of them.
	Catalog bool
}

type exception struct {
	Path *regexp.Regexp
	Text *regexp.Regexp
}

type finding struct {
	Analyzer string `json:"analyzer"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Col      int    `json:"col"`
	Message  string `json:"message"`
}

type rule struct {
	Name string `json:"name"`
	Doc  string `json:"doc"`
}

// Run handles one project per process. Constructors resolve policy relative to
// the working directory, so the command changes directory before building them.
func Run(ctx context.Context, in io.Reader, out io.Writer) error {
	var req request
	decoder := json.NewDecoder(in)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return fmt.Errorf("Go analyzer request: %w", err)
	}
	if !filepath.IsAbs(req.Root) || !filepath.IsLocal(req.Project) || len(req.Passes) == 0 {
		return errors.New("expected a workspace root, relative project and at least one Go analyzer")
	}
	if err := os.Chdir(filepath.Join(req.Root, req.Project)); err != nil {
		return err
	}
	if req.Catalog {
		rules, err := req.catalog()
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(rules)
	}
	found, err := req.run(ctx, nil)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(found)
}

// catalog gives the first line of each Doc, since some go on for paragraphs.
func (r request) catalog() ([]rule, error) {
	module, err := r.module()
	if err != nil {
		return nil, err
	}
	passes, err := configured(module, r.Passes)
	if err != nil {
		return nil, err
	}
	rules := make([]rule, 0, len(passes))
	for _, pass := range passes {
		doc, _, _ := strings.Cut(pass.Doc, "\n")
		rules = append(rules, rule{Name: pass.Name, Doc: doc})
	}
	return rules, nil
}

// A project can be a package inside a larger Go module. Resolve its module
// before building the passes, whose fact requirements determine the load mode.
func (r request) module() (string, error) {
	for dir := filepath.Clean(r.Project); ; dir = filepath.Dir(dir) {
		path := filepath.Join(r.Root, dir, "go.mod")
		mod, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) && dir != "." {
			continue
		}
		if err != nil {
			return "", err
		}
		module := modfile.ModulePath(mod)
		if module == "" {
			return "", fmt.Errorf("%s declares no module", path)
		}
		return module, nil
	}
}

func (r request) run(ctx context.Context, opts *checker.Options) ([]finding, error) {
	module, err := r.module()
	if err != nil {
		return nil, err
	}
	passes, err := configured(module, r.Passes)
	if err != nil {
		return nil, err
	}
	for name, rows := range r.Baselines {
		for _, row := range rows {
			if (row.Path == nil || row.Path.String() == "") && (row.Text == nil || row.Text.String() == "") {
				return nil, fmt.Errorf("%s baseline needs a path or text pattern", name)
			}
		}
	}
	files := make(map[string]string)
	for _, path := range r.Files {
		local, err := filepath.Rel(r.Project, path)
		if err != nil || !filepath.IsLocal(local) {
			return nil, fmt.Errorf("%q outside project %q", path, r.Project)
		}
		if !strings.HasSuffix(local, ".go") || skipped(local) {
			continue
		}
		files[local] = path
	}
	if len(files) == 0 {
		return []finding{}, nil
	}
	pkgs, err := load(ctx, files, passes, r.Environment)
	if err != nil {
		return nil, err
	}
	return analyze(pkgs, passes, files, r.Baselines, opts)
}

func skipped(path string) bool {
	// Go ignores these basenames even in an explicitly named package.
	// Directory prefixes only affect wildcard discovery.
	base := filepath.Base(path)
	if strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
		return true
	}
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if part == "vendor" {
			return true
		}
	}
	return false
}

func load(ctx context.Context, files map[string]string, passes []*analysis.Analyzer, env map[string]string) ([]*packages.Package, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	directories := make(map[string]bool)
	selected := make(map[string]bool, len(files))
	for path := range files {
		directories["./"+filepath.Dir(path)] = true
		selected[filepath.Join(wd, path)] = true
	}
	mode := packages.LoadSyntax
	for _, a := range passes {
		if len(a.FactTypes) != 0 {
			mode = packages.LoadAllSyntax
		}
	}
	cfg := &packages.Config{Context: ctx, Mode: mode | packages.NeedModule, Tests: true, Env: os.Environ()}
	for key, value := range env {
		cfg.Env = append(cfg.Env, key+"="+value)
	}
	pkgs, err := packages.Load(cfg, slices.Sorted(maps.Keys(directories))...)
	if err != nil {
		return nil, err
	}
	if len(pkgs) == 0 {
		return nil, errors.New("no packages loaded for selected Go files")
	}
	for _, pkg := range pkgs {
		if len(pkg.Errors) != 0 {
			return nil, pkg.Errors[0]
		}
	}
	// Keep whole packages even when build constraints exclude a selected
	// file. The generated test main owns no requested source.
	requested := func(path string) bool { return selected[path] }
	return slices.DeleteFunc(pkgs, func(pkg *packages.Package) bool {
		return !slices.ContainsFunc(pkg.GoFiles, requested) && !slices.ContainsFunc(pkg.IgnoredFiles, requested)
	}), nil
}

func analyze(pkgs []*packages.Package, passes []*analysis.Analyzer, files map[string]string, baselines map[string][]exception, opts *checker.Options) ([]finding, error) {
	graph, err := checker.Analyze(passes, pkgs, opts)
	if err != nil {
		return nil, err
	}
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	found := []finding{}
	seen := make(map[string]*ast.File)
	fset := token.NewFileSet()
	for action := range graph.All() {
		if action.Err != nil {
			return nil, fmt.Errorf("%s: %w", action, action.Err)
		}
		if !action.IsRoot {
			continue
		}
		name := action.Analyzer.Name
		for _, d := range action.Diagnostics {
			pos := action.Package.Fset.PositionFor(d.Pos, false)
			local, err := filepath.Rel(wd, pos.Filename)
			if err != nil {
				return nil, err
			}
			path, ok := files[local]
			if !ok || excepted(baselines[name], filepath.ToSlash(local), d.Message) {
				continue
			}
			if seen[local] == nil {
				file, err := parser.ParseFile(fset, local, nil, parser.ParseComments|parser.SkipObjectResolution)
				if err != nil {
					return nil, err
				}
				seen[local] = file
			}
			if !suppressed(fset, seen[local], pos.Line, name) {
				found = append(found, finding{name, path, pos.Line, pos.Column, d.Message})
			}
		}
	}
	// A package and its in-package test variant may report the same finding.
	slices.SortFunc(found, func(a, b finding) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Col, b.Col),
			cmp.Compare(a.Analyzer, b.Analyzer), cmp.Compare(a.Message, b.Message))
	})
	return slices.Compact(found), nil
}

func excepted(rows []exception, path, message string) bool {
	for _, row := range rows {
		if (row.Path == nil || row.Path.MatchString(path)) && (row.Text == nil || row.Text.MatchString(message)) {
			return true
		}
	}
	return false
}

func suppressed(fset *token.FileSet, file *ast.File, line int, name string) bool {
	if ast.IsGenerated(file) {
		return true
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			list, ok := strings.CutPrefix(comment.Text, "//nolint:")
			if !ok || fset.PositionFor(comment.Pos(), false).Line != line {
				continue
			}
			list, _, _ = strings.Cut(list, " ")
			if slices.Contains(strings.Split(list, ","), name) {
				return true
			}
		}
	}
	return false
}
