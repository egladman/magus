package buzz

import (
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// collectionMethod is what the checker knows of a builtin list or map method.
type collectionMethod struct {
	// mutates marks a method that changes its receiver, which must be `mut`.
	mutates bool
	// copies is set for a method that answers a collection of the receiver's type.
	copies copyMut
}

// copyMut says whether a returned collection is `mut`. The zero value returns none.
type copyMut uint8

const (
	copyNone copyMut = iota
	copySame
	copyMutable
	copyImmutable
)

var (
	listMethods = map[string]collectionMethod{
		"append": {mutates: true}, "insert": {mutates: true}, "remove": {mutates: true}, "pop": {mutates: true},
		"fill": {mutates: true, copies: copySame}, "sort": {mutates: true, copies: copySame},
		"sub": {copies: copySame}, "filter": {copies: copySame}, "reverse": {copies: copySame},
		"clone": {copies: copyImmutable}, "cloneImmutable": {copies: copyImmutable}, "copyImmutable": {copies: copyImmutable},
		"cloneMutable": {copies: copyMutable}, "copyMutable": {copies: copyMutable},
	}
	mapMethods = map[string]collectionMethod{
		"remove": {mutates: true}, "sort": {mutates: true, copies: copySame},
		"filter": {copies: copySame}, "diff": {copies: copySame}, "intersect": {copies: copySame},
		"clone": {copies: copyImmutable}, "cloneImmutable": {copies: copyImmutable}, "copyImmutable": {copies: copyImmutable},
		"cloneMutable": {copies: copyMutable}, "copyMutable": {copies: copyMutable},
	}
)

// of reports whether a copy of a receiver is `mut`.
func (m copyMut) of(receiverMut bool) bool {
	return m == copyMutable || m == copySame && receiverMut
}

func (c *checker) listMember(v *ast.MemberExpr, list *types.ListType) types.Type {
	if v.Name == "len" {
		return types.Int
	}
	c.checkBuiltinMethod(v, vm.ListReceiver, list)
	c.noteBuiltinRecv(v, list)
	method := listMethods[v.Name]
	if method.mutates && !list.Mut {
		c.errorf(v.Pos, "method `%s` requires a mutable list: declare it with `mut`", v.Name)
	}
	c.noteMutatingUse(v)
	if method.copies == copyNone {
		return types.Unknown
	}
	return selfReturning(&types.ListType{Elem: list.Elem, Mut: method.copies.of(list.Mut)})
}

func (c *checker) mapMember(v *ast.MemberExpr, m *types.MapType) types.Type {
	if v.Name == "len" {
		return types.Int
	}
	if !c.anonMaps[m] {
		c.checkBuiltinMethod(v, vm.MapReceiver, m)
	}
	c.noteBuiltinRecv(v, m)
	method := mapMethods[v.Name]
	if method.mutates && !m.Mut {
		c.errorf(v.Pos, "method `%s` requires a mutable map: declare it with `mut`", v.Name)
	}
	c.noteMutatingUse(v)
	if method.copies == copyNone {
		return types.Unknown
	}
	return selfReturning(&types.MapType{Key: m.Key, Val: m.Val, Mut: method.copies.of(m.Mut)})
}

// selfReturning is a signature that checks no argument, since only the result of
// these methods is known.
func selfReturning(ret types.Type) types.Type {
	return &types.FuncType{Ret: ret, Variadic: true}
}

// noteMutatingUse counts a change made in place as a use that justifies a `var`, as
// upstream does. Lists have every method that changes a map.
func (c *checker) noteMutatingUse(v *ast.MemberExpr) {
	if id, ok := v.Object.(*ast.IdentExpr); ok && listMethods[v.Name].mutates {
		c.mark(id.Name, useAssigned)
	}
}

// inferListExpr types a list literal by its `<T>`, else by its first item.
func (c *checker) inferListExpr(v *ast.ListExpr) types.Type {
	if v.ElemType != "" {
		elem := c.resolveAnnot(v.ElemType)
		for _, item := range v.Items {
			c.inferExpected(item, elem)
		}
		return &types.ListType{Elem: elem, Mut: v.Mut}
	}
	if len(v.Items) == 0 {
		return &types.ListType{Elem: types.Any, Mut: v.Mut}
	}
	elem := c.infer(v.Items[0])
	// Objects of several types may share a list that wants their protocol.
	if want, ok := c.ownWant(v).(*types.ListType); ok {
		if protocol, ok := want.Elem.(*types.ObjectType); ok && protocol.IsProtocol && c.compat(elem, protocol) {
			elem = protocol
		}
	}
	for _, item := range v.Items[1:] {
		got := c.infer(item)
		if isInstance(elem) && isInstance(got) && !c.compat(got, elem) {
			c.errorfc(ast.NodePos(item), TypeMismatch, "bad list type: got %s, expected %s", got.TypeName(), elem.TypeName())
		}
	}
	return &types.ListType{Elem: elem, Mut: v.Mut}
}

func isInstance(t types.Type) bool {
	ot, ok := t.(*types.ObjectType)
	return ok && !ot.IsNamespace
}

// inferMapExpr types a map literal. A `.{ ... }` parses to one too, and takes the
// object its position wants.
func (c *checker) inferMapExpr(v *ast.MapExpr) types.Type {
	want := c.wantType()
	if v.Anon {
		if shape, ok := want.(*anonObjectType); ok && !v.Tuple {
			return c.inferAnonObject(v, shape)
		}
		if object := expectedObject(want); object != nil {
			return c.inferObjectFields(v, object)
		}
	}
	if v.ValType != "" || v.KeyType != "" {
		key, val := c.resolveAnnot(v.KeyType), c.resolveAnnot(v.ValType)
		for i := range v.Keys {
			c.inferExpected(v.Keys[i], key)
			c.inferExpected(v.Values[i], val)
		}
		return &types.MapType{Key: key, Val: val, Mut: v.Mut}
	}
	if m, ok := want.(*types.MapType); ok {
		return c.inferMapAgainst(v, m)
	}
	if len(v.Keys) == 0 {
		return &types.MapType{Key: types.Any, Val: types.Any, Mut: v.Mut}
	}
	m := &types.MapType{Key: c.infer(v.Keys[0]), Val: c.infer(v.Values[0]), Mut: v.Mut, Tuple: v.Tuple}
	for i := 1; i < len(v.Keys); i++ {
		c.infer(v.Keys[i])
		c.infer(v.Values[i])
	}
	if v.Anon {
		if c.anonMaps == nil {
			c.anonMaps = map[*types.MapType]bool{}
		}
		c.anonMaps[m] = true
	}
	return m
}

// inferObjectFields checks a `.{ ... }` that fills object, and records the object
// for the compiler.
func (c *checker) inferObjectFields(v *ast.MapExpr, object *types.ObjectType) types.Type {
	for i, k := range v.Keys {
		name, isField := k.(*ast.StringLit)
		if isField {
			if field, known := object.Fields[name.Val]; known {
				c.inferExpected(v.Values[i], c.resolveType(field))
				continue
			}
			// A tuple's position names no field.
			if !v.Tuple {
				c.errorfc(ast.NodePos(k), ArgumentError, "object %s has no field %q", object.Name, name.Val)
			}
		}
		c.infer(v.Values[i])
	}
	v.ObjectName = object.Name
	return object
}

// inferMapAgainst checks a map literal's entries against the map type wanted. It
// answers the first key or value type that did not fit, for the caller to report.
func (c *checker) inferMapAgainst(v *ast.MapExpr, want *types.MapType) types.Type {
	keyWant, valWant := c.resolveType(want.Key), c.resolveType(want.Val)
	key, val := keyWant, valWant
	for i := range v.Keys {
		if got := c.inferExpected(v.Keys[i], keyWant); key == keyWant && !elemFits(got, keyWant) {
			key = got
		}
		if got := c.inferExpected(v.Values[i], valWant); val == valWant && !elemFits(got, valWant) {
			val = got
		}
	}
	return &types.MapType{Key: key, Val: val, Mut: v.Mut}
}
