package buzzgen

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Module is one Go package lowered to a Buzz module.
type Module struct {
	// Package is the Go import path.
	Package string
	// Path is where the module is written and imported from, relative to
	// the Go module's root and without .buzz: internal/money/gen/money.
	Path string
	// Source is the module's Buzz text.
	Source string
	// Lowered names each declaration written, in source order.
	Lowered []string
	// Refusals are the declarations left out, each with its reason.
	Refusals []Refusal
}

// Generate lowers every package in pkgPaths to a Buzz module, dependencies
// first. A call into a refused declaration refuses too, so the output holds
// only Buzz that checks. A call outside pkgPaths refuses unless r maps it.
// Each module goes in a gen folder beside its package.
func (p *Program) Generate(pkgPaths []string, r Registry) ([]Module, error) {
	g := &generator{
		p:       p,
		r:       r,
		refused: map[types.Object]error{},
		enums:   map[*types.TypeName]Enum{},
		paths:   map[*types.Package]string{},
	}
	wanted := map[string]*packages.Package{}
	for _, path := range pkgPaths {
		pkg, err := p.Package(path)
		if err != nil {
			return nil, err
		}
		wanted[path] = pkg
	}
	// An implementer's module imports the protocol it conforms to, so the
	// protocol's package lowers first, as an import's does.
	var extra map[string][]string
	g.impls, extra, g.cyclic = conformances(wanted)
	var order []*packages.Package
	seen := map[string]bool{}
	var visit func(*packages.Package)
	visit = func(pkg *packages.Package) {
		if seen[pkg.PkgPath] {
			return
		}
		seen[pkg.PkgPath] = true
		deps := slices.Clone(extra[pkg.PkgPath])
		for path := range pkg.Imports {
			if _, ok := wanted[path]; ok {
				deps = append(deps, path)
			}
		}
		slices.Sort(deps)
		for _, path := range slices.Compact(deps) {
			visit(wanted[path])
		}
		order = append(order, pkg)
	}
	for _, path := range pkgPaths {
		visit(wanted[path])
	}
	for _, pkg := range order {
		name, err := r.fileName(pkg.Types)
		if err != nil {
			return nil, err
		}
		g.paths[pkg.Types] = modulePath(pkg, name)
	}
	g.planSlices(order)
	var out []Module
	for _, pkg := range order {
		m, err := g.module(pkg)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if len(g.shared) > 0 {
		name := *p.Config.Namespace + `\shim`
		g.runtimes = append(g.runtimes, helperModule(genFolder+"/shim", name, g.shared))
	}
	out = append(out, g.runtimes...)
	seenPaths := make(map[string]bool, len(out))
	for _, m := range out {
		if seenPaths[m.Path] {
			return nil, fmt.Errorf("buzzgen: multiple modules target %s.buzz", m.Path)
		}
		seenPaths[m.Path] = true
	}
	return out, nil
}

func helperModule(path, name string, families map[string]bool) Module {
	return Module{Path: path, Source: "namespace " + name + ";\n\n" + supportSource(families)}
}

// modulePath places pkg's module under name in the gen folder beside the
// package, relative to the Go module's root.
func modulePath(pkg *packages.Package, name string) string {
	dir := pkg.PkgPath
	if pkg.Module != nil {
		if pkg.PkgPath == pkg.Module.Path {
			return genFolder + "/" + name
		}
		if rest, ok := strings.CutPrefix(pkg.PkgPath, pkg.Module.Path+"/"); ok {
			dir = rest
		}
	}
	return dir + "/" + genFolder + "/" + name
}

type generator struct {
	slices   sliceLayout
	p        *Program
	r        Registry
	runtimes []Module
	shared   map[string]bool
	// refused holds every declaration left out, so a use of one refuses.
	refused map[types.Object]error
	enums   map[*types.TypeName]Enum
	paths   map[*types.Package]string
	// impls holds the interfaces each pointer implementer is converted to.
	impls map[*types.TypeName][]*types.Named
	// cyclic holds the pairs whose conformance would close an import cycle.
	cyclic map[conformancePair]bool
}

// unit is one package being lowered.
type unit struct {
	g       *generator
	pkg     *packages.Package
	imports map[*types.Package]string
	aliases map[string]bool
	shim    string
	// helpers are the families whose support this module calls.
	helpers map[string]bool
	// modules holds the import path of each module a mapped type or call
	// names.
	modules map[string]bool
	// assigned holds every package-level variable some function assigns.
	assigned map[types.Object]bool
}

func (u *unit) typeOptions() TypeOptions {
	return TypeOptions{
		From:    u.pkg.Types,
		Qualify: u.alias,
		Mapped: func(obj *types.TypeName) (BuzzType, bool) {
			bt, ok := u.g.r.mapType(obj)
			if ok && bt.Import != "" {
				u.modules[bt.Import] = true
			}
			if !ok {
				return httpType(u, obj)
			}
			return bt, ok
		},
		Enum: u.g.enum,
		Refused: func(obj *types.TypeName) error {
			if _, generated := u.g.paths[obj.Pkg()]; obj.Pkg() != nil && !generated {
				return foreign(obj.Pos(), obj.Pkg().Path(), obj.Name())
			}
			return u.g.refusedErr(obj)
		},
		Unexported: true,
		Protocols:  true,
	}
}

func (g *generator) refusedErr(obj types.Object) error {
	if err, ok := g.refused[obj]; ok {
		return refusef(gapRefusedCallee, "%s was not lowered: %v", qualifiedName(obj), err)
	}
	return nil
}

func qualifiedName(obj types.Object) string {
	if fn, ok := obj.(*types.Func); ok {
		if recv := fn.Signature().Recv(); recv != nil {
			return recvTypeName(recv.Type()) + "." + fn.Name()
		}
	}
	return obj.Name()
}

func recvTypeName(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Obj().Name()
	}
	return t.String()
}

func (g *generator) enum(t *types.Named) (Enum, bool) {
	e, ok := g.enums[t.Obj()]
	return e, ok
}

// alias names the import a module refers to pkg by, recording the import.
func (u *unit) alias(pkg *types.Package) string {
	if a, ok := u.imports[pkg]; ok {
		return a
	}
	a := pkg.Name()
	for i := 2; u.aliases[a] || reservedName(a) || a == "std"; i++ {
		a = fmt.Sprintf("%s%d", pkg.Name(), i)
	}
	u.aliases[a] = true
	u.imports[pkg] = a
	return a
}

func (g *generator) module(pkg *packages.Package) (Module, error) {
	namespace := pkg.Name
	if g.p.Config.Namespace != nil {
		namespace = *g.p.Config.Namespace
	}
	if !token.IsIdentifier(namespace) || reservedName(namespace) {
		return Module{}, fmt.Errorf("buzzgen: invalid namespace %q for %s", namespace, pkg.PkgPath)
	}
	u := &unit{g: g, pkg: pkg, shim: namespace + "Shim", imports: map[*types.Package]string{}, aliases: map[string]bool{}, assigned: map[types.Object]bool{}, modules: map[string]bool{}, helpers: map[string]bool{}}
	m := Module{Package: pkg.PkgPath, Path: g.paths[pkg.Types]}
	refuse := func(obj types.Object, decl string, err error) error {
		r, ok := asRefusal(err, pkg.Fset, decl, obj.Pos())
		if !ok {
			return fmt.Errorf("buzzgen: %s: %s: %w", pkg.PkgPath, decl, err)
		}
		g.refused[obj] = err
		m.Refusals = append(m.Refusals, r)
		return nil
	}

	var typeSpecs []*ast.TypeSpec
	var funcs []*ast.FuncDecl
	var values []*ast.ValueSpec
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				funcs = append(funcs, d)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						typeSpecs = append(typeSpecs, s)
					case *ast.ValueSpec:
						values = append(values, s)
					}
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			for _, lhs := range assignedExprs(n) {
				if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
					if obj := pkg.TypesInfo.Uses[id]; obj != nil && obj.Parent() == pkg.Types.Scope() {
						u.assigned[obj] = true
					}
				}
			}
			return true
		})
	}

	// Enums come first: fields and functions spell an enum by name.
	for _, ts := range typeSpecs {
		obj := pkg.TypesInfo.Defs[ts.Name].(*types.TypeName)
		named, ok := obj.Type().(*types.Named)
		if !ok || ts.TypeParams != nil {
			continue
		}
		if basic, ok := named.Underlying().(*types.Basic); !ok || basic.Kind() != types.String {
			continue
		}
		if len(declaredConstants(named, []*types.Package{pkg.Types})) == 0 {
			continue
		}
		ref := g.p.typeRef(pkg.PkgPath, obj.Name())
		if ref.OpenReason() != "" {
			continue
		}
		e, err := DeriveEnum(named, ref, []*types.Package{pkg.Types})
		if err != nil {
			if rerr := refuse(obj, "type "+obj.Name(), refusef(gapSignature, "%v", err)); rerr != nil {
				return Module{}, rerr
			}
			continue
		}
		g.enums[obj] = e
	}

	structs := map[*types.TypeName]bool{}
	protocols := map[*types.TypeName]bool{}
	for _, ts := range typeSpecs {
		obj := pkg.TypesInfo.Defs[ts.Name].(*types.TypeName)
		if _, isEnum := g.enums[obj]; isEnum || obj.IsAlias() {
			continue
		}
		if _, refused := g.refused[obj]; refused {
			continue
		}
		var err error
		switch under := obj.Type().Underlying().(type) {
		case *types.Struct:
			if ts.TypeParams != nil {
				err = genericType(obj)
			} else {
				structs[obj] = true
			}
		case *types.Interface:
			switch {
			case under.Empty():
			case ts.TypeParams != nil:
				err = genericType(obj)
			default:
				protocols[obj] = true
			}
		}
		if err != nil {
			if rerr := refuse(obj, "type "+obj.Name(), err); rerr != nil {
				return Module{}, rerr
			}
		}
	}
	// A field or a protocol method may name a type that just refused, so
	// repeat until stable.
	for changed := true; changed; {
		changed = false
		for _, ts := range typeSpecs {
			obj := pkg.TypesInfo.Defs[ts.Name].(*types.TypeName)
			var err error
			switch {
			case structs[obj]:
				_, err = NamedObjectDecl(obj.Type().(*types.Named), u.typeOptions())
			case protocols[obj]:
				_, err = interfaceDecl(obj, u.typeOptions())
			default:
				continue
			}
			if err != nil {
				if rerr := refuse(obj, "type "+obj.Name(), err); rerr != nil {
					return Module{}, rerr
				}
				delete(structs, obj)
				delete(protocols, obj)
				changed = true
			}
		}
	}

	// A function that calls a refused declaration refuses, which may refuse
	// its own callers, so lowering repeats until nothing new refuses.
	bodies := map[*ast.FuncDecl]string{}
	for changed := true; changed; {
		changed = false
		clear(bodies)
		clear(u.helpers)
		for _, fd := range funcs {
			obj := pkg.TypesInfo.Defs[fd.Name].(*types.Func)
			if _, done := g.refused[obj]; done {
				continue
			}
			err := u.interfaceUses(fd.Body, obj.Signature())
			var text string
			if err == nil {
				text, err = u.lowerFunc(fd, obj)
			}
			if err != nil {
				if rerr := refuse(obj, qualifiedName(obj), err); rerr != nil {
					return Module{}, rerr
				}
				changed = true
				continue
			}
			bodies[fd] = text
		}
		for _, vs := range values {
			for _, name := range vs.Names {
				obj := pkg.TypesInfo.Defs[name]
				if obj == nil || name.Name == "_" {
					continue
				}
				if _, done := g.refused[obj]; done {
					continue
				}
				err := u.interfaceUses(vs, nil)
				if err == nil {
					_, err = u.lowerValue(vs, name)
				}
				if err != nil {
					if rerr := refuse(obj, obj.Name(), err); rerr != nil {
						return Module{}, rerr
					}
					changed = true
				}
			}
		}
	}

	var decls strings.Builder
	for _, ts := range typeSpecs {
		obj := pkg.TypesInfo.Defs[ts.Name].(*types.TypeName)
		if e, ok := g.enums[obj]; ok {
			decls.WriteString("\n")
			decls.Write(EnumDecl(e))
			m.Lowered = append(m.Lowered, "type "+obj.Name())
		}
	}
	for _, ts := range typeSpecs {
		obj := pkg.TypesInfo.Defs[ts.Name].(*types.TypeName)
		if !protocols[obj] {
			continue
		}
		text, err := interfaceDecl(obj, u.typeOptions())
		if err != nil {
			return Module{}, fmt.Errorf("buzzgen: %s: type %s: %w", pkg.PkgPath, obj.Name(), err)
		}
		decls.WriteString("\n")
		decls.Write(text)
		m.Lowered = append(m.Lowered, "type "+obj.Name())
	}
	for _, ts := range typeSpecs {
		obj := pkg.TypesInfo.Defs[ts.Name].(*types.TypeName)
		if !structs[obj] {
			continue
		}
		var methods []string
		var names []string
		for _, fd := range funcs {
			if text, ok := bodies[fd]; ok && fd.Recv != nil && receiverObj(pkg, fd) == obj {
				methods = append(methods, text)
				names = append(names, obj.Name()+"."+fd.Name.Name)
			}
		}
		o := u.typeOptions()
		text, err := namedObjectDecl(obj.Type().(*types.Named), o, g.declaredProtocols(obj, o), methods...)
		if err != nil {
			return Module{}, fmt.Errorf("buzzgen: %s: type %s: %w", pkg.PkgPath, obj.Name(), err)
		}
		decls.WriteString("\n")
		decls.Write(text)
		m.Lowered = append(m.Lowered, "type "+obj.Name())
		m.Lowered = append(m.Lowered, names...)
	}
	for _, vs := range values {
		for _, name := range vs.Names {
			obj := pkg.TypesInfo.Defs[name]
			if obj == nil || name.Name == "_" {
				continue
			}
			if _, done := g.refused[obj]; done {
				continue
			}
			text, err := u.lowerValue(vs, name)
			if err != nil {
				return Module{}, fmt.Errorf("buzzgen: %s: %s: %w", pkg.PkgPath, name.Name, err)
			}
			if text == "" {
				continue
			}
			decls.WriteString("\n" + text)
			m.Lowered = append(m.Lowered, name.Name)
		}
	}
	// A method on a named scalar or an enum is written here too, as the
	// function it lowers to.
	for _, fd := range funcs {
		if text, ok := bodies[fd]; ok && (fd.Recv == nil || !structs[receiverObj(pkg, fd)]) {
			decls.WriteString("\n" + text)
			m.Lowered = append(m.Lowered, qualifiedName(pkg.TypesInfo.Defs[fd.Name]))
		}
	}

	for _, d := range g.r.Declarers {
		if text := d.Declare(pkg.Types); text != "" {
			decls.WriteString("\n" + strings.TrimRight(text, "\n") + "\n")
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "namespace %s;\n\n// Code generated by buzzgen from %s. DO NOT EDIT.\n", namespace, pkg.PkgPath)
	if strings.Contains(decls.String(), `std\`) {
		b.WriteString("import \"std\";\n")
	}
	if len(u.helpers) > 0 {
		path := modulePath(pkg, "shim")
		if g.p.Config.Namespace == nil {
			g.runtimes = append(g.runtimes, helperModule(path, namespace+`\shim`, u.helpers))
		} else {
			path = genFolder + "/shim"
			if g.shared == nil {
				g.shared = map[string]bool{}
			}
			for family := range u.helpers {
				g.shared[family] = true
			}
		}
		fmt.Fprintf(&b, "import %q as %s;\n", path, u.shim)
	}
	var imports []string
	for path := range u.modules {
		if path != "std" {
			imports = append(imports, fmt.Sprintf("import %q;\n", path))
		}
	}
	for dep, alias := range u.imports {
		imports = append(imports, fmt.Sprintf("import %q as %s;\n", g.paths[dep], alias))
	}
	slices.Sort(imports)
	b.WriteString(strings.Join(imports, ""))
	b.WriteString(decls.String())
	m.Source = b.String()
	return m, nil
}

// typeRef is the config's entry for a type, or a bare one.
func (p *Program) typeRef(pkg, name string) TypeRef {
	ref := TypeRef{Package: pkg, Name: name}
	if cfg, ok := p.Config.Packages[pkg]; ok {
		ref.Settings = p.Config.Settings.over(cfg.Config)
		if tc, ok := cfg.Types[name]; ok {
			ref.Settings = ref.Settings.over(tc.Config)
		}
	}
	return ref
}

func receiverObj(pkg *packages.Package, fd *ast.FuncDecl) *types.TypeName {
	obj, ok := pkg.TypesInfo.Defs[fd.Name].(*types.Func)
	if !ok || obj.Signature().Recv() == nil {
		return nil
	}
	t := obj.Signature().Recv().Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
}

// appendsInPlace reports x = append(x, ...), which lowers to x.append and
// so leaves x itself unassigned.
func appendsInPlace(s *ast.AssignStmt) bool {
	if len(s.Lhs) != 1 || len(s.Rhs) != 1 {
		return false
	}
	call, ok := s.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	fun, ok := call.Fun.(*ast.Ident)
	return ok && fun.Name == "append" && types.ExprString(s.Lhs[0]) == types.ExprString(call.Args[0])
}

// assignedExprs returns the expressions n assigns to, outside a definition.
func assignedExprs(n ast.Node) []ast.Expr {
	switch s := n.(type) {
	case *ast.AssignStmt:
		if s.Tok == token.DEFINE || appendsInPlace(s) {
			return nil
		}
		return s.Lhs
	case *ast.IncDecStmt:
		return []ast.Expr{s.X}
	case *ast.RangeStmt:
		if s.Tok == token.ASSIGN {
			return []ast.Expr{s.Key, s.Value}
		}
	case *ast.UnaryExpr:
		if s.Op == token.AND {
			return []ast.Expr{s.X}
		}
	}
	return nil
}
