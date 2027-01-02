package buzz

import (
	"fmt"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// dynamicType reports whether t is `any` or Unknown, a type the checker lost
// track of. Neither is held against the program.
func dynamicType(t types.Type) bool { return t == types.Any || t == types.Unknown }

// isPlainValue reports whether t is a str, int, double or bool.
func isPlainValue(t types.Type) bool {
	return t == types.Str || t == types.Int || t == types.Double || t == types.Bool
}

// resolveAnnot parses an annotation and resolves the names in it. A qualified
// `ns\T` resolves through the namespace bound to ns.
func (c *checker) resolveAnnot(s string) types.Type {
	return c.resolveTypeIn(types.ParseAnnot(s), qualifiedTypeNames(s))
}

func (c *checker) resolveType(t types.Type) types.Type { return c.resolveTypeIn(t, nil) }

// resolveTypeIn resolves t, reading a name in quals through the namespace its
// qualifier binds; see qualifiedTypeNames.
func (c *checker) resolveTypeIn(t types.Type, quals map[string]string) types.Type {
	switch v := t.(type) {
	case *types.NamedType:
		if c.typeRefs != nil {
			c.typeRefs[v.Name] = true
		}
		found := c.resolveName(v.Name, quals[v.Name])
		if found == nil {
			return v
		}
		if ot, ok := found.(*types.ObjectType); ok && len(v.Args) > 0 {
			args := make([]types.Type, len(v.Args))
			for i, a := range v.Args {
				args[i] = c.resolveTypeIn(a, quals)
			}
			return types.Instantiate(ot, args)
		}
		return found
	case *types.ListType:
		return &types.ListType{Elem: c.resolveTypeIn(v.Elem, quals), Mut: v.Mut}
	case *types.MapType:
		return &types.MapType{Key: c.resolveTypeIn(v.Key, quals), Val: c.resolveTypeIn(v.Val, quals), Mut: v.Mut}
	case *types.FuncType:
		sig := *v
		sig.Params = make([]types.Type, len(v.Params))
		for i, p := range v.Params {
			sig.Params[i] = c.resolveTypeIn(p, quals)
		}
		sig.Ret = c.resolveTypeIn(v.Ret, quals)
		return &sig
	}
	return t
}

// resolveName is the type name means, behind qual when it has one, or nil.
func (c *checker) resolveName(name, qual string) types.Type {
	if qual == "" {
		if own, ok := c.building.types[name]; ok {
			return own
		}
	} else {
		if member := c.declImportedType(qual, name); member != nil {
			return member
		}
		// A cached namespace is shared by checks whose scopes may bind qual differently.
		if c.typeRefs == nil {
			if member, known := c.namespaceMemberType(qual, name); known {
				return member
			}
			if c.unboundQualifier(qual) {
				return nil
			}
		}
	}
	t, _ := c.namedType(name)
	return t
}

// declImportedType is the type `qual\name` names inside the namespace being built,
// through that module's own declaration imports; nil when they do not resolve it.
// The answer does not depend on the importer, so a memoized namespace may hold it.
func (c *checker) declImportedType(qual, name string) types.Type {
	home, ok := c.declImports[c.building.name][qual]
	if !ok {
		return nil
	}
	ns := c.namespaceType(home)
	if ns == nil {
		return nil
	}
	switch member := ns.Fields[name].(type) {
	case *types.ObjectType, *types.EnumType:
		return member
	}
	return nil
}

// literalTypeArgs resolves the comma-separated `::<A, B>` text of an object
// literal into its type arguments.
func (c *checker) literalTypeArgs(text string) []types.Type {
	nt, ok := types.ParseAnnot("_::<" + text + ">").(*types.NamedType)
	if !ok {
		return nil
	}
	quals := qualifiedTypeNames(text)
	args := make([]types.Type, len(nt.Args))
	for i, a := range nt.Args {
		args[i] = c.resolveTypeIn(a, quals)
	}
	return args
}

// hasErasedType reports whether t holds a name nothing resolves, at any depth. A
// type parameter is one. Comparing against it would report correct programs.
func hasErasedType(t types.Type) bool {
	switch v := t.(type) {
	case *types.NamedType:
		return true
	case *types.ListType:
		return hasErasedType(v.Elem)
	case *types.MapType:
		return hasErasedType(v.Key) || hasErasedType(v.Val)
	case *types.FuncType:
		for _, p := range v.Params {
			if hasErasedType(p) {
				return true
			}
		}
		return hasErasedType(v.Ret)
	}
	return false
}

// elemFits is types.Compat that passes a type with an erased generic part.
func elemFits(got, want types.Type) bool {
	return hasErasedType(got) || hasErasedType(want) || types.Compat(got, want)
}

// compat is types.Compat with two rules for enums a file module declares: only
// the same declaration fits, and a plain str or int never does. Host enums keep
// the lenient rule, which their open parameters rely on.
func (c *checker) compat(got, want types.Type) bool {
	if got == nil || want == nil || dynamicType(got) || dynamicType(want) || got == types.Null {
		return types.Compat(got, want)
	}
	switch w := want.(type) {
	case *types.EnumType:
		if g, ok := got.(*types.EnumType); ok {
			return enumKey(g) == enumKey(w)
		}
		if isPlainValue(got) && c.closedEnums[enumKey(w)] {
			return false
		}
	case *types.ListType:
		if g, ok := got.(*types.ListType); ok {
			return (g.Mut || !w.Mut) && c.compat(g.Elem, w.Elem)
		}
	case *types.MapType:
		if g, ok := got.(*types.MapType); ok {
			return (g.Mut || !w.Mut) && c.compat(g.Key, w.Key) && c.compat(g.Val, w.Val)
		}
	case *types.ObjectType:
		if g, ok := got.(*types.ObjectType); ok && sameDeclaration(g, w) {
			return c.argsCompat(g.Args, w.Args)
		}
	}
	return types.Compat(got, want)
}

// sameDeclaration reports whether two object types differ in their arguments at
// most. Protocols of two modules may share a name, and conformance settles those.
func sameDeclaration(got, want *types.ObjectType) bool {
	return got.Name == want.Name && !got.IsNamespace && got.IsProtocol == want.IsProtocol &&
		(!want.IsProtocol || got.Module == want.Module)
}

// argsCompat compares type arguments pairwise, skipping an erased one. Arguments
// are invariant: a Result over a concrete error does not stand where one over its
// protocol does.
func (c *checker) argsCompat(got, want []types.Type) bool {
	if len(got) == 0 || len(want) == 0 {
		return true
	}
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		_, gErased := got[i].(*types.NamedType)
		_, wErased := want[i].(*types.NamedType)
		if !gErased && !wErased && !(c.compat(got[i], want[i]) && c.compat(want[i], got[i])) {
			return false
		}
	}
	return true
}

// enumGotPrimitive reports a plain value where an enum is wanted, or a list of
// them where a list of an enum is. Compat lets them pass, but no case equals one.
func (c *checker) enumGotPrimitive(want, got types.Type) bool {
	switch w := want.(type) {
	case *types.ListType:
		g, ok := got.(*types.ListType)
		return ok && c.enumGotPrimitive(c.resolveType(w.Elem), g.Elem)
	case *types.EnumType:
		return len(w.Cases) > 0 && isPlainValue(got)
	}
	return false
}

// enumKey names an enum by its declaration, since two modules may each declare
// an enum called Op and types.Compat compares by name.
func enumKey(e *types.EnumType) string { return enumDeclKey(e.Name, e.Backing, e.Cases) }

func enumDeclKey(name, backing string, cases []string) string {
	return name + "|" + backing + "|" + strings.Join(cases, ",")
}

// canonicalTypeName is the one spelling of a type as a value, so the two sides of
// `typeof x == <T>` agree. It follows upstream, which spaces a map and calls
// null's type void.
func canonicalTypeName(t types.Type) string {
	switch v := t.(type) {
	case *types.ListType:
		return fmt.Sprintf("%s[%s]", mutSpelling(v.Mut), canonicalTypeName(v.Elem))
	case *types.MapType:
		return fmt.Sprintf("%s{%s: %s}", mutSpelling(v.Mut), canonicalTypeName(v.Key), canonicalTypeName(v.Val))
	case *types.ObjectType:
		return v.Name // the VM erases type arguments
	}
	switch t {
	case nil, types.Unknown:
		return "any"
	case types.Null:
		return "void"
	}
	return t.TypeName()
}

func mutSpelling(mut bool) string {
	if mut {
		return "mut "
	}
	return ""
}
