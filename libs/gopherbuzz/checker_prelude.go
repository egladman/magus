package buzz

import (
	"maps"
	"slices"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// checkPrelude holds what every check in a session starts from: the builtins, the
// imported object and enum types, and the namespaces of imported modules. The
// session keeps one and extends it as its imports grow.
type checkPrelude struct {
	imported []ast.Node
	types    map[string]types.Type
	scope    map[string]scopeEntry
	ns       map[string]*preludeNS
	required map[*types.ObjectType][]string
}

// preludeNS is one module's namespace type and the declarations it was built
// from. It holds until those change or a type name in refs is registered.
type preludeNS struct {
	funcs []*ast.FunDecl
	decls []ast.Node
	vars  []*ast.DeclStmt
	typ   *types.ObjectType
	// enums are the enums whose cases compile through the namespace.
	enums []string
	refs  map[string]bool
}

func newCheckPrelude() *checkPrelude {
	p := &checkPrelude{
		types:    map[string]types.Type{},
		scope:    map[string]scopeEntry{},
		ns:       map[string]*preludeNS{},
		required: map[*types.ObjectType][]string{},
	}
	p.registrar(nil).registerBuiltins()
	return p
}

// registrar is a checker whose declarations go into p itself. It has no base.
func (p *checkPrelude) registrar(homes map[*ast.ObjectDecl]*declHome) *checker {
	return &checker{
		checkInput: checkInput{homes: homes},
		types:      p.types, scopes: []map[string]scopeEntry{p.scope}, required: p.required,
	}
}

// sync returns p with the declarations added to imported since the last check.
// It starts over when p is nil or imported does not extend what p registered.
func (p *checkPrelude) sync(imported []ast.Node, homes map[*ast.ObjectDecl]*declHome) *checkPrelude {
	if p == nil || len(imported) < len(p.imported) || !slices.Equal(imported[:len(p.imported)], p.imported) {
		p = newCheckPrelude()
	}
	p.adoptConformance(homes)
	added := imported[len(p.imported):]
	if len(added) == 0 {
		return p
	}
	p.registrar(homes).registerTypeDecls(added)
	p.imported = append(p.imported, added...)
	maps.DeleteFunc(p.ns, func(_ string, ns *preludeNS) bool {
		return slices.ContainsFunc(added, func(d ast.Node) bool { return ns.refs[typeDeclName(d)] })
	})
	return p
}

// adoptConformance gives each registered object the conformance its module's
// own compile resolved. That compile runs after the module's declarations are
// registered here, so every sync looks again.
func (p *checkPrelude) adoptConformance(homes map[*ast.ObjectDecl]*declHome) {
	for _, d := range p.imported {
		v, ok := d.(*ast.ObjectDecl)
		if !ok || len(v.Conforms) == 0 {
			continue
		}
		home := homes[v]
		if home == nil {
			continue
		}
		resolved, ok := home.resolved[protocolName(home.qualifier, v.Name)]
		if !ok {
			continue
		}
		// A later import of the same name holds the bare name, not v's type.
		if ot, ok := p.types[v.Name].(*types.ObjectType); ok && ot.Module == home.qualifier {
			ot.Conforms = resolved
		}
	}
}

// clone copies p for a sub-session, whose own imports must not reach p.
func (p *checkPrelude) clone() *checkPrelude {
	if p == nil {
		return nil
	}
	return &checkPrelude{
		imported: slices.Clip(p.imported),
		types:    maps.Clone(p.types),
		scope:    maps.Clone(p.scope),
		ns:       maps.Clone(p.ns),
		required: maps.Clone(p.required),
	}
}

// registerBuiltins defines the builtin functions. `resume` and `resolve` are
// keywords, so they are not here.
func (c *checker) registerBuiltins() {
	builtin := func(name string, ret types.Type, params ...types.Type) {
		c.define(name, &types.FuncType{Params: params, Ret: ret}, true)
	}
	builtin("str", types.Str, types.Any)
	builtin("int", types.Int, types.Any)
	builtin("double", types.Double, types.Any)
	builtin("bool", types.Bool, types.Any)
	builtin("type", types.Str, types.Any)
	// Unknown, so reading a member of the library it loads is not an error.
	builtin("zdef", types.Unknown, types.Str, types.Str)
	variadic := &types.FuncType{Params: []types.Type{types.Any}, Ret: types.Any, Variadic: true}
	c.define("print", variadic, true)
	c.define("assert", variadic, true)
}

// baseEntry is name's entry in base's scope, which sits beneath scopes[0].
func (c *checker) baseEntry(name string) (scopeEntry, bool) {
	if c.base == nil {
		return scopeEntry{}, false
	}
	e, ok := c.base.scope[name]
	return e, ok
}

// namedType resolves a type name through this check's own declarations, then base.
func (c *checker) namedType(name string) (types.Type, bool) {
	if t, ok := c.types[name]; ok {
		return t, true
	}
	if c.base == nil {
		return nil, false
	}
	t, ok := c.base.types[name]
	return t, ok
}

// ownBaseObject copies base's object type into this check, so that rewriting its
// methods does not reach later checks. It is nil when base has no such object.
func (c *checker) ownBaseObject(name string) *types.ObjectType {
	shared, ok := c.base.types[name].(*types.ObjectType)
	if !ok {
		return nil
	}
	own := *shared
	own.Methods = maps.Clone(shared.Methods)
	c.types[name] = &own
	if r, ok := c.base.required[shared]; ok {
		c.required[&own] = r
	}
	if e, ok := c.base.scope[name]; ok && e.typ == types.Type(shared) {
		e.typ = &own
		c.scopes[0][name] = e
	}
	return &own
}
