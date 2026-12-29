package globalrestore

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/conventions/internal/source"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const message = "%s assigns %s, process-global state every test in the binary shares, with no t.Cleanup " +
	"or defer restoring it: the value leaks into whichever test runs next"

// Options configures the analyzer returned by [New].
type Options struct {
	// Module, when set, is the module holding [Options.Package], which must then
	// exist on disk and declare every one of [Options.Vars].
	Module string `json:"module"`

	// Package is the import path declaring the variables.
	Package string `json:"package"`

	// Vars are the package-level variables a test must restore.
	Vars []string `json:"vars"`

	// Hint is appended to every diagnostic: the repository's own restore helper.
	Hint string `json:"hint"`
}

// New returns the analyzer configured by opts, erroring on a missing package or
// vars, or, with a module, on a var the package does not declare.
func New(opts Options) (*analysis.Analyzer, error) {
	if opts.Package == "" || len(opts.Vars) == 0 {
		return nil, errors.New("globalrestore: package and vars are both required")
	}
	if err := source.InModule("globalrestore", opts.Module, func(root string) error {
		if err := source.RequirePackage("globalrestore", "package", root, opts.Module, opts.Package); err != nil {
			return err
		}
		return requireVars(root, opts)
	}); err != nil {
		return nil, err
	}
	return &analysis.Analyzer{
		Name: "globalrestore",
		Doc:  "require a test that assigns process-global state to restore it",
		Run:  func(pass *analysis.Pass) (any, error) { return nil, run(pass, opts) },
	}, nil
}

// requireVars errors on a configured name no non-test file of the package
// declares at package level: a renamed variable would otherwise turn the rule
// off without a word.
func requireVars(root string, opts Options) error {
	dir := root
	if opts.Package != opts.Module {
		dir = filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(opts.Package, opts.Module+"/")))
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	declared := map[string]bool{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				for _, id := range spec.(*ast.ValueSpec).Names {
					declared[id.Name] = true
				}
			}
		}
	}
	for _, v := range opts.Vars {
		if !declared[v] {
			return fmt.Errorf("globalrestore: vars entry %q is no package-level var of %s under %s, so it was renamed or moved",
				v, opts.Package, root)
		}
	}
	return nil
}

type checker struct {
	pass *analysis.Pass
	opts Options

	// Only a snapshot returned by a package function or an unconditional
	// registration on a fixture's test parameter can cross a call boundary.
	snapshots map[*types.Func][]string
	fixtures  map[*types.Func]fixture
}

type fixture struct {
	param int
	vars  []string
}

func run(pass *analysis.Pass, opts Options) error {
	var tests []*ast.File
	for _, f := range pass.Files {
		if source.IsTest(pass, f) {
			tests = append(tests, f)
		}
	}
	if len(tests) == 0 {
		return nil
	}
	c := &checker{pass: pass, opts: opts, snapshots: make(map[*types.Func][]string), fixtures: make(map[*types.Func]fixture)}
	var helpers []*ast.FuncDecl
	for _, f := range pass.Files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil {
				continue
			}
			if vars := c.snapshot(fn.Body); len(vars) > 0 {
				c.snapshots[pass.TypesInfo.Defs[fn.Name].(*types.Func)] = vars
			}
			if c.testParam(fn.Type) != nil {
				helpers = append(helpers, fn)
			}
		}
	}
	for _, fn := range helpers {
		c.indexFixture(fn)
	}
	for _, f := range tests {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				if param := c.testParam(fn.Type); param != nil {
					c.scope(fn.Name.Name, fn.Body, param, nil)
				}
			}
		}
	}
	return nil
}

// A registration covers subsequent statements in this block and its
// children. Keep branch-local registrations out of siblings and the parent.
// A subtest inherits its parent's coverage but reports its own first leak.
func (c *checker) scope(name string, body *ast.BlockStmt, param types.Object, restored []string) {
	saved := c.captures(body)
	reported := false
	report := func(lhs ast.Expr, covered []string) {
		v := c.target(lhs)
		if v == "" || reported || slices.Contains(covered, v) {
			return
		}
		path := c.location(lhs)
		for _, root := range covered {
			if path == root || strings.HasPrefix(path, root+".") {
				return
			}
		}
		reported = true
		c.pass.Reportf(lhs.Pos(), "%s", source.Hint(fmt.Sprintf(message, name, v), c.opts.Hint))
	}
	var block func(*ast.BlockStmt, []string)
	block = func(body *ast.BlockStmt, covered []string) {
		for _, stmt := range body.List {
			ast.Inspect(stmt, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					if child := c.testParam(n.Type); child != nil {
						c.scope(name+" subtest", n.Body, child, covered)
					} else {
						block(n.Body, covered)
					}
					return false
				case *ast.BlockStmt:
					block(n, covered)
					return false
				case *ast.CallExpr:
					return !c.isCleanup(n)
				case *ast.DeferStmt:
					return false
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						report(lhs, covered)
					}
				case *ast.IncDecStmt:
					report(n.X, covered)
				}
				return true
			})
			if !saved.changed[param] {
				covered = append(covered, c.registration(stmt, param, saved)...)
			}
		}
	}
	block(body, restored)
}

// target is the configured variable an assignment to e writes, directly or
// through a field or element of it, or "" when it writes something else.
func (c *checker) target(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if _, qualifier := c.pass.TypesInfo.Uses[id].(*types.PkgName); qualifier {
					return c.configured(x.Sel)
				}
			}
			e = x.X
		case *ast.Ident:
			return c.configured(x)
		default:
			return ""
		}
	}
}

func (c *checker) configured(id *ast.Ident) string {
	v, ok := c.pass.TypesInfo.Uses[id].(*types.Var)
	if !ok || v.Pkg() == nil || v.Pkg().Path() != c.opts.Package || v.Parent() != v.Pkg().Scope() {
		return ""
	}
	if slices.Contains(c.opts.Vars, v.Name()) {
		return v.Name()
	}
	return ""
}

// snapshot recognizes a save followed by a returned restore closure.
// Compare objects in corresponding assignment slots so a reset, a swapped
// pair or a write in an unrelated nested closure cannot stand in for it.
func (c *checker) snapshot(body *ast.BlockStmt) []string {
	if len(body.List) != 2 {
		return nil
	}
	save, ok := body.List[0].(*ast.AssignStmt)
	if !ok || save.Tok != token.DEFINE || len(save.Lhs) != len(save.Rhs) {
		return nil
	}
	ret, ok := body.List[1].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	lit, ok := ast.Unparen(ret.Results[0]).(*ast.FuncLit)
	if !ok || len(lit.Body.List) != 1 {
		return nil
	}
	return c.restores(lit, c.captures(body))
}

func (c *checker) wholeVar(e ast.Expr) string {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		return c.configured(e)
	case *ast.SelectorExpr:
		return c.configured(e.Sel)
	}
	return ""
}

// indexFixture accepts a straight-line prefix of calls. A branch may return
// before registration, and a defer runs before the caller gets control back.
// Only a direct cleanup counts here, so summaries are declaration-order independent.
func (c *checker) indexFixture(fn *ast.FuncDecl) {
	obj := c.pass.TypesInfo.Defs[fn.Name].(*types.Func)
	param := c.testParam(fn.Type)
	params := obj.Signature().Params()
	for i := range params.Len() {
		if params.At(i) != param {
			continue
		}
		for _, stmt := range fn.Body.List {
			expr, ok := stmt.(*ast.ExprStmt)
			if !ok {
				return
			}
			call, ok := expr.X.(*ast.CallExpr)
			if !ok || !c.cleanupOn(call, param) {
				continue
			}
			if vars := c.snapshotCall(call.Args[0]); len(vars) != 0 {
				c.fixtures[obj] = fixture{param: i, vars: vars}
				return
			}
		}
	}
}

func (c *checker) snapshotCall(e ast.Expr) []string {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return nil
	}
	return c.snapshots[typeutil.StaticCallee(c.pass.TypesInfo, call)]
}

func (c *checker) registration(stmt ast.Stmt, param types.Object, saved captures) []string {
	switch stmt := stmt.(type) {
	case *ast.ExprStmt:
		call, ok := stmt.X.(*ast.CallExpr)
		if !ok {
			return nil
		}
		if c.cleanupOn(call, param) {
			return c.restores(call.Args[0], saved)
		}
		f, ok := c.fixtures[typeutil.StaticCallee(c.pass.TypesInfo, call)]
		if ok && f.param < len(call.Args) && c.sameParam(call.Args[f.param], param) {
			return f.vars
		}
	case *ast.DeferStmt:
		return c.restores(stmt.Call.Fun, saved)
	}
	return nil
}

// captures records a local's initial value only while its identity is
// stable. A reassigned test handle or saved value proves nothing.
type captures struct {
	values  map[types.Object]string
	actions map[types.Object][]string
	changed map[types.Object]bool
}

func (c *checker) captures(body *ast.BlockStmt) captures {
	info := c.pass.TypesInfo
	s := captures{make(map[types.Object]string), make(map[types.Object][]string), make(map[types.Object]bool)}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				id, ok := ast.Unparen(lhs).(*ast.Ident)
				if !ok {
					continue
				}
				if obj := info.Defs[id]; obj != nil && len(n.Lhs) == len(n.Rhs) {
					if vars := c.snapshotCall(n.Rhs[i]); len(vars) > 0 {
						s.actions[obj] = vars
					} else if v := c.location(n.Rhs[i]); v != "" {
						s.values[obj] = v
					}
				} else {
					s.changed[info.Uses[id]] = true
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				s.changed[c.object(n.X)] = true
			}
		case *ast.IncDecStmt:
			s.changed[c.object(n.X)] = true
		}
		return true
	})
	for obj := range s.changed {
		delete(s.actions, obj)
		delete(s.values, obj)
	}
	return s
}

func (c *checker) object(e ast.Expr) types.Object {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		return c.pass.TypesInfo.Uses[id]
	}
	return nil
}

func (c *checker) location(e ast.Expr) string {
	if v := c.wholeVar(e); v != "" {
		return v
	}
	if sel, ok := ast.Unparen(e).(*ast.SelectorExpr); ok {
		if base := c.location(sel.X); base != "" {
			return base + "." + sel.Sel.Name
		}
	}
	return ""
}

// A conditional return can skip the restore, even if the restore itself is
// a top-level statement in the closure.
func (c *checker) restores(e ast.Expr, saved captures) []string {
	lit, ok := ast.Unparen(e).(*ast.FuncLit)
	if !ok {
		if vars := saved.actions[c.object(e)]; len(vars) > 0 {
			return vars
		}
		return c.snapshotCall(e)
	}
	var vars []string
	for _, stmt := range lit.Body.List {
		switch stmt := stmt.(type) {
		case *ast.AssignStmt:
			if stmt.Tok != token.ASSIGN || len(stmt.Lhs) != len(stmt.Rhs) {
				continue
			}
			for i, lhs := range stmt.Lhs {
				if v := c.location(lhs); v != "" && saved.values[c.object(stmt.Rhs[i])] == v {
					vars = append(vars, v)
				}
			}
		case *ast.ExprStmt:
			if call, ok := stmt.X.(*ast.CallExpr); ok {
				vars = append(vars, saved.actions[c.object(call.Fun)]...)
			}
		case *ast.IfStmt:
			for n := range ast.Preorder(stmt) {
				switch n.(type) {
				case *ast.ReturnStmt, *ast.BranchStmt:
					return vars
				}
			}
		default:
			return vars
		}
	}
	return vars
}

func (c *checker) sameParam(e ast.Expr, param types.Object) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && c.pass.TypesInfo.Uses[id] == param
}

func (c *checker) cleanupOn(call *ast.CallExpr, param types.Object) bool {
	return c.isCleanup(call) && c.sameParam(call.Fun.(*ast.SelectorExpr).X, param)
}

func (c *checker) isCleanup(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Cleanup" && len(call.Args) == 1 && isTesting(c.pass.TypesInfo.TypeOf(sel.X))
}

func (c *checker) testParam(ft *ast.FuncType) types.Object {
	for _, field := range ft.Params.List {
		if isTesting(c.pass.TypesInfo.TypeOf(field.Type)) {
			if len(field.Names) == 0 {
				return c.pass.TypesInfo.Implicits[field]
			}
			return c.pass.TypesInfo.Defs[field.Names[0]]
		}
	}
	return nil
}

func isTesting(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != "testing" {
		return false
	}
	switch named.Obj().Name() {
	case "T", "B", "F", "TB":
		return true
	}
	return false
}
