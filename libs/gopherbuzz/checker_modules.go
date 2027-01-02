package buzz

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// namespaceBuild is a module namespace under construction. Its bare names mean
// its own types first.
type namespaceBuild struct {
	name  string
	types map[string]types.Type
}

// registerTypeExports makes the names an imported module exports nameable. A
// type an import already declares under the same name is reported, since the
// two would otherwise shadow each other silently.
func (c *checker) registerTypeExports(prog *ast.Program) {
	for name, t := range c.typeExports {
		if prior, ok := c.namedType(name); ok && prior != t {
			c.errorf(firstImportPos(prog), "type %q is exported by an imported module and also declared by another import", name)
		}
		c.types[name] = t
	}
}

func firstImportPos(prog *ast.Program) ast.Pos {
	for _, s := range prog.Stmts {
		if imp, ok := s.(*ast.ImportStmt); ok {
			return imp.Pos
		}
	}
	return ast.Pos{}
}

// namespaceOrUnknown is the namespace type bound to name. An untracked module is
// Unknown, so reading its members is not an error.
func (c *checker) namespaceOrUnknown(name string) types.Type {
	if ns := c.namespaceType(name); ns != nil {
		return ns
	}
	return types.Unknown
}

// namespaceType is the type of the module bound to name, or nil when nothing
// declares that module.
func (c *checker) namespaceType(name string) *types.ObjectType {
	decls := preludeNS{funcs: c.moduleFuncs[name], decls: c.moduleTypes[name], vars: c.moduleVars[name]}
	if len(decls.funcs) == 0 && len(decls.decls) == 0 && len(decls.vars) == 0 {
		return nil
	}
	// A namespace is shared only while this check has no types of its own, since
	// until then it resolves every name as the prelude does.
	if c.base == nil || len(c.types) != 0 {
		return c.buildNamespaceType(name, decls)
	}
	e := c.base.ns[name]
	if e == nil || !e.builtFrom(decls) {
		e = c.cacheNamespace(name, decls)
	}
	// A namespace built inside another's depends on the names this one resolved.
	if c.typeRefs != nil {
		maps.Copy(c.typeRefs, e.refs)
	}
	for _, enum := range e.enums {
		c.routeEnum(enum, name)
	}
	return e.typ
}

// builtFrom reports whether ns came from the same declarations as decls.
func (ns *preludeNS) builtFrom(decls preludeNS) bool {
	return slices.Equal(ns.funcs, decls.funcs) && slices.Equal(ns.decls, decls.decls) && slices.Equal(ns.vars, decls.vars)
}

// cacheNamespace builds a namespace into base, with the enums and type names it
// depends on recorded apart from this check's own.
func (c *checker) cacheNamespace(name string, decls preludeNS) *preludeNS {
	enumNS, typeRefs := c.enumNS, c.typeRefs
	c.enumNS, c.typeRefs = nil, map[string]bool{}
	decls.typ = c.buildNamespaceType(name, decls)
	decls.refs = c.typeRefs
	for enum := range c.enumNS {
		decls.enums = append(decls.enums, enum)
	}
	c.enumNS, c.typeRefs = enumNS, typeRefs
	c.base.ns[name] = &decls
	return &decls
}

// routeEnum records that a resolved case of enum compiles to `ns\Enum.case`.
func (c *checker) routeEnum(enum, ns string) {
	if c.enumNS == nil {
		c.enumNS = map[string]string{}
	}
	c.enumNS[enum] = ns
}

func (c *checker) buildNamespaceType(name string, decls preludeNS) *types.ObjectType {
	outer := c.building
	c.building = namespaceBuild{name: name, types: make(map[string]types.Type, len(decls.decls))}
	defer func() { c.building = outer }()
	// No program binds a declaration's own import, so a case of its enum has no
	// namespace to compile through.
	routesEnums := !strings.HasPrefix(name, declDepKey(""))
	// Types first, so a signature names them and not another module's of that name.
	for _, d := range decls.decls {
		switch v := d.(type) {
		case *ast.ObjectDecl:
			c.building.types[v.Name] = c.buildObjectType(v)
		case *ast.EnumDecl:
			c.building.types[v.Name] = enumDeclType(v)
			if routesEnums {
				c.routeEnum(v.Name, name)
			}
		}
	}
	c.resolveConformance(decls.decls, c.building.types)
	ns := &types.ObjectType{
		Name: name, IsNamespace: true, Methods: map[string]*types.FuncType{},
		Fields: make(map[string]types.Type, len(decls.funcs)+len(decls.vars)+len(decls.decls)),
	}
	for _, fd := range decls.funcs {
		ns.Fields[fd.Name] = c.funDeclType(fd)
	}
	for _, vd := range decls.vars {
		ns.Fields[vd.Name] = c.exportedVarType(vd)
		noteOptionalField(ns, vd.Name, vd.TypeAnnot)
	}
	maps.Copy(ns.Fields, c.building.types)
	return ns
}

// exportedVarType types an export from its annotation or its object literal. Any
// other initializer may name what its module keeps private, so it is Unknown.
func (c *checker) exportedVarType(vd *ast.DeclStmt) types.Type {
	if vd.TypeAnnot != "" {
		return c.resolveAnnot(vd.TypeAnnot)
	}
	lit, ok := vd.Value.(*ast.ObjectLit)
	if !ok {
		return types.Unknown
	}
	named, _ := c.namedType(lit.TypeName)
	if own, ok := c.building.types[lit.TypeName]; ok && lit.Namespace == "" {
		named = own
	}
	ot, ok := named.(*types.ObjectType)
	if !ok {
		return types.Unknown
	}
	if lit.TypeArgs != "" {
		return types.Instantiate(ot, c.literalTypeArgs(lit.TypeArgs))
	}
	return ot
}

// unimportedNamespace reports what, a reference qualified by ns, where no import
// in this module binds ns.
func (c *checker) unimportedNamespace(p ast.Pos, ns, what string) {
	c.errors = append(c.errors, typeError{
		Line: p.Line, Col: p.Col, Code: UnimportedNamespace, namespace: ns,
		Msg: fmt.Sprintf("%s: no import binds %s in this module", what, ns),
	})
}

// importBindsByValue reports whether the session binds path as one value with or
// without an alias. A file import does not: an alias runs the file apart, and no
// alias merges its globals into the importer.
func importBindsByValue(path string) bool {
	return strings.HasPrefix(path, "project/") ||
		strings.HasPrefix(path, "spells/") ||
		strings.HasPrefix(path, "magus/spell/") ||
		strings.HasPrefix(path, "buzz:")
}
