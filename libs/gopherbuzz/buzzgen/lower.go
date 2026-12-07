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
	// the output root and without .buzz: internal/money.
	Path string
	// Source is the module's Buzz text.
	Source string
	// Lowered names each declaration written, in source order.
	Lowered []string
	// Refusals are the declarations left out, each with its reason.
	Refusals []Refusal
}

// SupportPath is the module a lowered module imports for Go's error values.
// Generate writes it as one more Module.
const SupportPath = "buzzgen"

// Generate lowers every package in pkgPaths to a Buzz module, dependencies
// first. A call into a declaration another package refused is refused too,
// so the output holds only Buzz that checks. A call into a package outside
// pkgPaths refuses.
func (p *Program) Generate(pkgPaths []string) ([]Module, error) {
	g := &generator{
		p:       p,
		refused: map[types.Object]error{},
		enums:   map[*types.TypeName]Enum{},
		paths:   map[*types.Package]string{},
	}
	var order []*packages.Package
	seen := map[string]bool{}
	wanted := map[string]bool{}
	for _, path := range pkgPaths {
		wanted[path] = true
	}
	var visit func(*packages.Package)
	visit = func(pkg *packages.Package) {
		if seen[pkg.PkgPath] {
			return
		}
		seen[pkg.PkgPath] = true
		imports := make([]string, 0, len(pkg.Imports))
		for path := range pkg.Imports {
			imports = append(imports, path)
		}
		slices.Sort(imports)
		for _, path := range imports {
			if wanted[path] {
				visit(pkg.Imports[path])
			}
		}
		order = append(order, pkg)
	}
	for _, path := range pkgPaths {
		pkg, err := p.Package(path)
		if err != nil {
			return nil, err
		}
		visit(pkg)
	}
	for _, pkg := range order {
		g.paths[pkg.Types] = modulePath(pkg)
	}
	var out []Module
	support := false
	for _, pkg := range order {
		m, err := g.module(pkg)
		if err != nil {
			return nil, err
		}
		support = support || strings.Contains(m.Source, `import "`+SupportPath+`";`)
		out = append(out, m)
	}
	if support {
		out = append(out, Module{Path: SupportPath, Source: supportModule})
	}
	return out, nil
}

// modulePath is pkg's import path less its module's, so the generated tree
// mirrors the Go tree.
func modulePath(pkg *packages.Package) string {
	if pkg.Module != nil {
		if pkg.PkgPath == pkg.Module.Path {
			return pkg.Name
		}
		if rest, ok := strings.CutPrefix(pkg.PkgPath, pkg.Module.Path+"/"); ok {
			return rest
		}
	}
	return pkg.PkgPath
}

type generator struct {
	p *Program
	// refused holds every declaration left out, so a use of one refuses.
	refused map[types.Object]error
	enums   map[*types.TypeName]Enum
	paths   map[*types.Package]string
}

// unit is one package being lowered.
type unit struct {
	g       *generator
	pkg     *packages.Package
	imports map[*types.Package]string
	aliases map[string]bool
	support bool
	// assigned holds every package-level variable some function assigns.
	assigned map[types.Object]bool
}

func (u *unit) typeOptions() TypeOptions {
	return TypeOptions{
		From:       u.pkg.Types,
		Qualify:    u.alias,
		Enum:       u.g.enum,
		Refused: func(obj *types.TypeName) error {
			if _, generated := u.g.paths[obj.Pkg()]; obj.Pkg() != nil && !generated {
				return foreign(obj.Pos(), obj.Pkg().Path(), obj.Name())
			}
			return u.g.refusedErr(obj)
		},
		Unexported: true,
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
	for i := 2; u.aliases[a] || reservedName(a) || a == SupportPath || a == "std"; i++ {
		a = fmt.Sprintf("%s%d", pkg.Name(), i)
	}
	u.aliases[a] = true
	u.imports[pkg] = a
	return a
}

func (g *generator) module(pkg *packages.Package) (Module, error) {
	u := &unit{g: g, pkg: pkg, imports: map[*types.Package]string{}, aliases: map[string]bool{}, assigned: map[types.Object]bool{}}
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
				err = refusef(gapGeneric, "generic type %s: buzzgen does not lower Go generics yet", obj.Name())
			} else {
				structs[obj] = true
			}
		case *types.Interface:
			if !under.Empty() {
				err = refusef(gapInterfaceType, "interface %s: gopherbuzz's is and as? never match a protocol, so a call through one has nothing to dispatch on", obj.Name())
			}
		}
		if err != nil {
			if rerr := refuse(obj, "type "+obj.Name(), err); rerr != nil {
				return Module{}, rerr
			}
		}
	}
	// A field may name a struct that just refused, so repeat until stable.
	for changed := true; changed; {
		changed = false
		for _, ts := range typeSpecs {
			obj := pkg.TypesInfo.Defs[ts.Name].(*types.TypeName)
			if !structs[obj] {
				continue
			}
			if _, err := ObjectDeclOf(obj.Type().(*types.Named), u.typeOptions()); err != nil {
				if rerr := refuse(obj, "type "+obj.Name(), err); rerr != nil {
					return Module{}, rerr
				}
				delete(structs, obj)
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
		u.support = false
		for _, fd := range funcs {
			obj := pkg.TypesInfo.Defs[fd.Name].(*types.Func)
			if _, done := g.refused[obj]; done {
				continue
			}
			text, err := u.lowerFunc(fd, obj)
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
				if _, err := u.lowerValue(vs, name); err != nil {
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
		text, err := ObjectDeclOf(obj.Type().(*types.Named), u.typeOptions(), methods...)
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
	for _, fd := range funcs {
		if text, ok := bodies[fd]; ok && fd.Recv == nil {
			decls.WriteString("\n" + text)
			m.Lowered = append(m.Lowered, fd.Name.Name)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by buzzgen from %s. DO NOT EDIT.\n\n", pkg.PkgPath)
	if strings.Contains(decls.String(), `std\`) {
		b.WriteString("import \"std\";\n")
	}
	if u.support {
		fmt.Fprintf(&b, "import %q;\n", SupportPath)
	}
	var imports []string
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
