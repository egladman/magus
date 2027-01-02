package buzz

import (
	"maps"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// declHome is what a declaration's own module says about protocols.
type declHome struct {
	// qualifier names the module's protocols: its namespace, else what its loader
	// tells it apart by. Empty for the entry program.
	qualifier string
	// protocols are the protocols the module declares, exported or not. A bare
	// name in one of its conformance lists means these first.
	protocols map[string]bool
	// resolved is the session's record of each loaded module's conformance lists
	// as its own compile resolved them, by protocolName of module and object.
	// Only that compile sees the module's imports. Nil outside a session.
	resolved map[string][]string
}

// programHome is prog's declHome. fallback qualifies a prog with no namespace.
func programHome(prog *ast.Program, fallback string) *declHome {
	home := &declHome{qualifier: fallback}
	for _, stmt := range prog.Stmts {
		switch d := stmt.(type) {
		case *ast.NamespaceStmt:
			home.qualifier = d.Name
		case *ast.ObjectDecl:
			if !d.IsProtocol {
				continue
			}
			if home.protocols == nil {
				home.protocols = map[string]bool{}
			}
			home.protocols[d.Name] = true
		}
	}
	return home
}

// protocolName is the name conformance to a protocol is matched by: the
// qualifier of the module that declared it, and its name. The entry program's
// protocols keep their bare names.
func protocolName(qualifier, name string) string {
	if qualifier == "" {
		return name
	}
	return QualifiedTypeKey(qualifier, name)
}

// resolveHome returns the declHome of the module that declared v, and whether
// an import brought v here.
func (c *checker) resolveHome(v *ast.ObjectDecl) (home declHome, imported bool) {
	if h, ok := c.homes[v]; ok {
		return *h, true
	}
	if c.own != nil {
		return *c.own, false
	}
	return declHome{}, false
}

// resolveConformance fills the Conforms of each object type built from decls, once
// every type beside it is registered in built.
func (c *checker) resolveConformance(decls []ast.Node, built map[string]types.Type) {
	for _, d := range decls {
		v, ok := d.(*ast.ObjectDecl)
		if !ok || len(v.Conforms) == 0 {
			continue
		}
		if ot, ok := built[v.Name].(*types.ObjectType); ok {
			ot.Conforms = c.conformance(v)
		}
	}
}

// conformance names each protocol v declares by its ProtocolName. A bare name
// is read where v was declared: its own module's protocol first, and for an
// imported v never one the importing program declares.
func (c *checker) conformance(v *ast.ObjectDecl) []string {
	if len(v.Conforms) == 0 {
		return nil
	}
	home, imported := c.resolveHome(v)
	if resolved, ok := home.resolved[protocolName(home.qualifier, v.Name)]; ok && imported {
		return resolved
	}
	names := make([]string, 0, len(v.Conforms))
	for _, name := range v.Conforms {
		bare := strings.IndexByte(name, '\\') < 0
		if bare && home.protocols[name] {
			names = append(names, protocolName(home.qualifier, name))
			continue
		}
		var resolved types.Type
		if bare && imported {
			resolved = c.importedNamed(name)
		} else {
			resolved = c.resolveAnnot(name)
		}
		if pt, ok := resolved.(*types.ObjectType); ok && pt.IsProtocol {
			names = append(names, pt.ProtocolName())
		} else if bare && !imported {
			// No declaration in reach: an earlier chunk of this module declared it.
			names = append(names, protocolName(home.qualifier, name))
		}
	}
	return names
}

// importedNamed is the type a bare name means inside an imported module: one
// of the namespace being built, else an imported one. The checked program's own
// types are out of its reach.
func (c *checker) importedNamed(name string) types.Type {
	if t, ok := c.building.types[name]; ok {
		return t
	}
	if c.base != nil {
		return c.base.types[name]
	}
	return c.types[name]
}

// checkProtocolConformance reports each method a declared protocol names that v
// lacks or declares differently. An unresolved name is reported elsewhere.
func (c *checker) checkProtocolConformance(v *ast.ObjectDecl, ot *types.ObjectType) {
	for _, name := range v.Conforms {
		protocol, ok := c.resolveAnnot(name).(*types.ObjectType)
		if !ok || !protocol.IsProtocol {
			continue
		}
		methods := slices.Sorted(maps.Keys(protocol.Methods))
		for _, m := range methods {
			if _, has := ot.Methods[m]; !has {
				c.errorf(v.Pos, "object %s is declared as conforming to protocol %s but does not implement method %q", v.Name, name, m)
			}
		}
		for _, m := range methods {
			got, has := ot.Methods[m]
			if has && !c.sameSignature(got, protocol.Methods[m]) {
				c.errorfc(v.Pos, TypeMismatch, "method not conforming to protocol: %s.%s is %s, protocol %s expects %s", v.Name, m, got.TypeName(), name, protocol.Methods[m].TypeName())
			}
		}
	}
}

// sameSignature reports whether a method has the parameter and return types its
// protocol declares. An omitted return is void.
func (c *checker) sameSignature(got, want *types.FuncType) bool {
	if len(got.Params) != len(want.Params) {
		return false
	}
	for i := range got.Params {
		if !c.sameType(got.Params[i], want.Params[i]) {
			return false
		}
	}
	return c.sameType(returnType(got), returnType(want))
}

func (c *checker) sameType(a, b types.Type) bool {
	a, b = c.resolveType(a), c.resolveType(b)
	return c.compat(a, b) && c.compat(b, a)
}

func returnType(sig *types.FuncType) types.Type {
	if sig.Ret == nil {
		return types.Void
	}
	return sig.Ret
}
