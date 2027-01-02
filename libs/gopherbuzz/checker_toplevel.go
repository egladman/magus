package buzz

import (
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// collectTopLevel registers the top-level names first, so a body can name what
// is declared after it.
func (c *checker) collectTopLevel(prog *ast.Program) {
	for _, s := range prog.Stmts {
		switch v := s.(type) {
		case *ast.ImportStmt:
			c.collectImport(v)
		case *ast.FunDecl:
			c.define(v.Name, c.funDeclType(v), true)
		case *ast.DeclStmt:
			// Only the annotation is known yet. checkDecl defines the name again with
			// its full type, so this serves the references above it.
			typ := types.Unknown
			if v.TypeAnnot != "" {
				typ = c.resolveAnnot(v.TypeAnnot)
			}
			c.define(v.Name, typ, v.IsConst)
		case *ast.ObjectDecl, *ast.EnumDecl:
			c.registerTypeDecls([]ast.Node{v})
		case *ast.ExprStmt:
			c.collectForeign(v.Expr)
		}
	}
}

func (c *checker) collectImport(v *ast.ImportStmt) {
	if rel, nested := c.nested.relative(v.Path); nested {
		// The full path resolves through c.nested; only the relative spelling is a global.
		if rel != "" {
			c.define(rel, c.namespaceOrUnknown(rel), false)
		}
		return
	}
	path := strings.TrimPrefix(v.Path, "buzz:")
	name := path[strings.LastIndexByte(path, '/')+1:]
	if declared, ok := c.importNamespaces[v.Path]; ok && v.Alias == "" && len(v.Only) == 0 {
		name = declared
	}
	byValue := importBindsByValue(v.Path)
	if c.embedded && v.Alias != "" && v.Alias != "_" && v.Alias == name && byValue {
		c.errorfc(v.Pos, RedundantImportAlias, "import alias %q is redundant, drop `as %s`", v.Alias, v.Alias)
	}
	if v.Alias == "_" || len(v.Only) > 0 {
		// The session merges these values in; defining them here types the calls.
		for _, fd := range c.moduleFuncs[name] {
			if len(v.Only) == 0 || slices.Contains(v.Only, fd.Name) {
				c.define(fd.Name, c.funDeclType(fd), true)
			}
		}
		return
	}
	if v.Alias != "" {
		name = v.Alias
	}
	// A spell or project import binds an object, whose members take a dot.
	isModule := (!byValue || strings.HasPrefix(v.Path, "buzz:")) && !c.valueImports[name]
	c.bind(name, scopeEntry{typ: c.namespaceOrUnknown(name), module: isModule})
}

// collectForeign defines what a top-level `zdef("lib", "<decls>")` declares: a
// type for each struct, and a function that takes anything for each symbol.
func (c *checker) collectForeign(n ast.Node) {
	structs := zdefStructDecls(n)
	for _, od := range structs {
		if c.foreignStructs == nil {
			c.foreignStructs = map[string]bool{}
		}
		c.foreignStructs[od.Name] = true
	}
	if len(structs) > 0 {
		decls := make([]ast.Node, len(structs))
		for i, od := range structs {
			decls[i] = od
		}
		c.registerTypeDecls(decls)
	}
	_, names, ok := zdefDeclNames(n)
	if !ok {
		return
	}
	foreign := &types.FuncType{Params: []types.Type{types.Unknown}, Ret: types.Unknown, Variadic: true}
	for _, name := range names {
		if !slices.ContainsFunc(structs, func(od *ast.ObjectDecl) bool { return od.Name == name }) {
			c.define(name, foreign, true)
		}
	}
}

// registerTypeDecls makes each object and enum nameable in an annotation and
// usable as a value.
func (c *checker) registerTypeDecls(decls []ast.Node) {
	for _, d := range decls {
		if name := typeDeclName(d); c.typeExports[name] != nil {
			c.errorf(ast.NodePos(d), "type %q is declared here and also exported by an imported module; rename this declaration", name)
		}
		switch v := d.(type) {
		case *ast.ObjectDecl:
			c.registerType(v.Name, c.buildObjectType(v))
		case *ast.EnumDecl:
			c.registerType(v.Name, enumDeclType(v))
			// It shadows a namespaced enum of that name, whose cases compile elsewhere.
			delete(c.enumNS, v.Name)
		}
	}
	c.resolveConformance(decls, c.types)
}

func (c *checker) registerType(name string, t types.Type) {
	c.types[name] = t
	c.define(name, t, true)
}

func enumDeclType(v *ast.EnumDecl) *types.EnumType {
	return &types.EnumType{Name: v.Name, Cases: v.Cases, Backing: v.Backing}
}

func typeDeclName(d ast.Node) string {
	switch v := d.(type) {
	case *ast.ObjectDecl:
		return v.Name
	case *ast.EnumDecl:
		return v.Name
	}
	return ""
}

// inferUnannotatedReturns types each unannotated `fun f() => expr` before any
// body is checked, since a call may precede it. Errors found here are dropped:
// the body is checked again in order.
func (c *checker) inferUnannotatedReturns(prog *ast.Program) {
	errors, warnings := c.errors, c.warnings
	defer func() { c.errors, c.warnings = errors, warnings }()
	for _, stmt := range prog.Stmts {
		switch d := stmt.(type) {
		case *ast.FunDecl:
			e, _ := c.lookup(d.Name)
			if sig, ok := e.typ.(*types.FuncType); ok {
				c.fillReturn(d, sig, nil)
			}
		case *ast.ObjectDecl:
			ot, ok := c.types[d.Name].(*types.ObjectType)
			if !ok {
				continue
			}
			for _, m := range d.Methods {
				if sig, ok := ot.Methods[m.Name]; ok {
					c.fillReturn(m, sig, ot)
				}
			}
		}
	}
}

// fillReturn writes the type of fd's lone `return expr` onto sig, so every call
// site that holds sig sees it. receiver is nil for a function.
func (c *checker) fillReturn(fd *ast.FunDecl, sig *types.FuncType, receiver *types.ObjectType) {
	if fd.RetAnnot != "" || fd.IsExtern || fd.Body == nil || len(fd.Body.Stmts) != 1 {
		return
	}
	ret, isReturn := fd.Body.Stmts[0].(*ast.ReturnStmt)
	if !isReturn || ret.Value == nil {
		return
	}
	c.pushScope()
	if receiver != nil {
		c.define("this", receiver, false)
	}
	for i, name := range fd.Params {
		typ := types.Unknown
		if i < len(sig.Params) {
			typ = sig.Params[i]
		}
		c.define(name, typ, false)
	}
	got := c.infer(ret.Value)
	c.dropScope()
	if got != types.Unknown {
		sig.Ret = got
	}
}
