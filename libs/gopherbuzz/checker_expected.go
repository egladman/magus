package buzz

import (
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// expectation is the type wanted of one node. What lies beneath the node sees it
// too, except a number, which takes a type only from its own.
type expectation struct {
	node ast.Node
	want types.Type
}

// inferExpected infers n where a value of type want is used. A nil want hides the
// enclosing one.
func (c *checker) inferExpected(n ast.Node, want types.Type) types.Type {
	c.expected = append(c.expected, expectation{node: n, want: want})
	got := c.infer(n)
	c.expected = c.expected[:len(c.expected)-1]
	return got
}

// wantType is the type wanted at the position being inferred, or nil.
func (c *checker) wantType() types.Type {
	if len(c.expected) == 0 {
		return nil
	}
	return c.expected[len(c.expected)-1].want
}

// ownWant is the type wanted of n itself, or nil.
func (c *checker) ownWant(n ast.Node) types.Type {
	if len(c.expected) == 0 || c.expected[len(c.expected)-1].node != n {
		return nil
	}
	return c.expected[len(c.expected)-1].want
}

// sizedWant is the sized number type wanted of n itself, or nil.
func (c *checker) sizedWant(n ast.Node) types.Type {
	want := c.ownWant(n)
	if c.sizedKind(want) == 0 {
		return nil
	}
	return c.resolveType(want)
}

// expectedObject is the object a `.{ ... }` fills where want is wanted, or nil. In
// a list it is the element.
func expectedObject(want types.Type) *types.ObjectType {
	switch t := want.(type) {
	case *types.ObjectType:
		if !t.IsNamespace {
			return t
		}
	case *types.ListType:
		return expectedObject(t.Elem)
	}
	return nil
}

// expectedEnum is the enum a bare `.case` belongs to where want is wanted, or nil.
func expectedEnum(want types.Type) *types.EnumType {
	switch t := want.(type) {
	case *types.EnumType:
		return t
	case *types.ListType:
		return expectedEnum(t.Elem)
	}
	return nil
}

// anonObjectType is the shape of an `obj{ ... }` annotation. It is only ever
// wanted, never inferred, since the rest of the checker erases it.
type anonObjectType struct {
	annot  string
	names  []string
	fields map[string]types.Type
}

func (t *anonObjectType) TypeName() string { return t.annot }

// expectAnnot is the type annot wants of a value: t, or the shape of an
// `obj{ ... }`, which t erases.
func (c *checker) expectAnnot(annot string, t types.Type) types.Type {
	body, opens := strings.CutPrefix(strings.TrimPrefix(annot, "mut "), "obj{")
	body, closes := strings.CutSuffix(body, "}")
	if !opens || !closes {
		return t
	}
	shape := &anonObjectType{annot: annot, fields: map[string]types.Type{}}
	for _, member := range splitTopLevel(body) {
		name, field, found := strings.Cut(member, ":")
		if !found || name == "" {
			return t
		}
		shape.names = append(shape.names, name)
		shape.fields[name] = c.expectAnnot(field, c.resolveAnnot(field))
	}
	return shape
}

// splitTopLevel splits s at each comma outside brackets. A `>` closes only an open
// `<`, since it also marks a function's return.
func splitTopLevel(s string) []string {
	var parts []string
	depth, angle, start := 0, 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case '<':
			angle++
		case '>':
			angle = max(0, angle-1)
		case ',':
			if depth == 0 && angle == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	if start < len(s) {
		parts = append(parts, s[start:])
	}
	return parts
}

// inferAnonObject checks a `.{ ... }` against an `obj{ ... }` annotation.
func (c *checker) inferAnonObject(v *ast.MapExpr, shape *anonObjectType) types.Type {
	seen := make(map[string]bool, len(v.Keys))
	for i, k := range v.Keys {
		value := v.Values[i]
		name, isField := k.(*ast.StringLit)
		if !isField {
			c.infer(value)
			continue
		}
		seen[name.Val] = true
		want, declared := shape.fields[name.Val]
		if !declared {
			c.errorfc(ast.NodePos(k), TypeMismatch, "anonymous object %s has no field %q", shape.annot, name.Val)
			c.infer(value)
			continue
		}
		got := c.inferExpected(value, want)
		if !anonFieldCompat(got, want) {
			c.errorfc(ast.NodePos(value), TypeMismatch, "wrong property type: field %s of %s is %s, got %s", name.Val, shape.annot, want.TypeName(), got.TypeName())
		}
	}
	for _, name := range shape.names {
		if !seen[name] {
			c.errorfc(v.Pos, TypeMismatch, "anonymous object %s is missing field %q", shape.annot, name)
		}
	}
	return types.Unknown
}

// anonFieldCompat passes a nested shape, whose fields were checked already, and an
// unresolved name.
func anonFieldCompat(got, want types.Type) bool {
	switch want.(type) {
	case *anonObjectType, *types.NamedType:
		return true
	}
	return types.Compat(got, want)
}
