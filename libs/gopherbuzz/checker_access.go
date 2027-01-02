package buzz

import (
	"slices"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

func (c *checker) inferMember(v *ast.MemberExpr) types.Type {
	if ns := c.qualifiedNamespace(v); ns != nil {
		return ns
	}
	object := c.infer(v.Object)
	c.checkNamespaceDot(v)
	if c.checkObjectBackslash(v, object) {
		return types.Unknown
	}
	// A type declared after the object that uses it is still a name here.
	if name, ok := object.(*types.NamedType); ok {
		object = c.resolveType(name)
		if left, ok := object.(*types.NamedType); ok {
			if c.fun.typeParams[left.Name] && len(left.Args) == 0 {
				c.errorf(v.Pos, "`generic type %s` is not field accessible: a type parameter has no bound", left.Name)
			}
			return types.Unknown
		}
	}
	if object == types.Any {
		c.errorf(v.Pos, "`any` is not field accessible")
		return types.Any
	}
	if !c.checkFieldRead(v, object) {
		return types.Unknown
	}
	switch t := object.(type) {
	case *types.ObjectType:
		return c.objectMember(v, t)
	case *types.EnumType:
		return c.enumMember(v, t)
	case *types.ListType:
		return c.listMember(v, t)
	case *types.MapType:
		return c.mapMember(v, t)
	}
	if object == types.Str {
		if v.Name == "len" {
			return types.Int
		}
		c.checkBuiltinMethod(v, vm.StrReceiver, object)
		c.noteBuiltinRecv(v, object)
	}
	return types.Unknown
}

// qualifiedNamespace is the nested namespace v names, which is a module of its own.
// It is Unknown after reporting a qualifier no import binds, and nil for a member.
func (c *checker) qualifiedNamespace(v *ast.MemberExpr) types.Type {
	if path := nestedPath(v); path != "" {
		if ns := c.namespaceType(path); ns != nil {
			if c.unboundQualifier(path) {
				c.unimportedNamespace(v.Pos, path, "undefined: "+path)
				return types.Unknown
			}
			return ns
		}
	}
	id, ok := v.Object.(*ast.IdentExpr)
	if ok && v.Namespaced && !c.private[id.Name] && c.unboundQualifier(id.Name) {
		c.unimportedNamespace(id.Pos, id.Name, "undefined: "+id.Name+`\`+v.Name)
		return types.Unknown
	}
	return nil
}

// checkFieldRead reports a read through an optional, and a `.0` on anything but a
// tuple. An Unknown object may be a tuple whose annotation was erased.
func (c *checker) checkFieldRead(v *ast.MemberExpr, object types.Type) bool {
	if what, ok := c.optExprs[v.Object]; ok && !v.OptionalRecv {
		c.errorf(v.Pos, "optional doesn't have field access: %s may be null; unwrap it with `!`, `??` or `if (%s -> name)`, or read through `?.`", what, what)
		return false
	}
	if !v.TupleIndex || object == types.Unknown {
		return true
	}
	if m, ok := object.(*types.MapType); ok && m.Tuple {
		return true
	}
	c.errorf(v.Pos, "tuple index shorthand `.%s` is only allowed on tuples; use `.@%q` to read a field of that name", v.Name, v.Name)
	return false
}

func (c *checker) objectMember(v *ast.MemberExpr, object *types.ObjectType) types.Type {
	if field, ok := object.Fields[v.Name]; ok {
		if object.OptionalFields[v.Name] {
			c.markOptional(v, memberText(v))
		}
		if name, ok := field.(*types.NamedType); ok {
			return c.resolveType(name)
		}
		return field
	}
	if method, ok := object.Methods[v.Name]; ok {
		return method
	}
	if object.IsNamespace {
		c.unknownModuleMember(v, object)
	} else {
		c.errorf(v.Pos, "object %s has no field or method %q%s", object.Name, v.Name, membersHint(v.Name, memberNames(object)))
	}
	return types.Unknown
}

// enumMember types a member of an enum or of one of its cases. The two share a
// type, so `Hey.name` passes here and is null when it runs.
func (c *checker) enumMember(v *ast.MemberExpr, enum *types.EnumType) types.Type {
	switch {
	case slices.Contains(enum.Cases, v.Name):
		return enum
	case v.Name == "name", v.Name == "value" && enum.Backing == "str":
		return types.Str
	case v.Name == "value":
		return types.Int
	}
	c.errorf(v.Pos, "enum %s has no case %q%s", enum.Name, v.Name, membersHint(v.Name, enum.Cases))
	return types.Unknown
}

// inferIndexParts types an index expression: what it reads from, the index, and
// the element.
func (c *checker) inferIndexParts(v *ast.IndexExpr) (container, key, elem types.Type) {
	container, key = c.infer(v.Object), c.infer(v.Index)
	switch t := container.(type) {
	case *types.ListType:
		if name, e := c.namedEntry(v.Index); e.optional && !v.Optional {
			c.errorfc(v.Pos, TypeMismatch, "list index must be an int, but %q may be null; unwrap it or use ?[", name)
		}
		return container, key, t.Elem
	case *types.MapType:
		return container, key, t.Val
	}
	return container, key, types.Unknown
}
