package buzz

import (
	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

// Types erase optionality. What the checker knows of null it reads from a name's
// declaration and from the expressions in checker.optExprs.

// possiblyNullName names the declared optional that n may pass straight through. A
// `??`, an unwrap or a computed value is a new value, so it does not count.
func (c *checker) possiblyNullName(n ast.Node) (string, bool) {
	switch e := n.(type) {
	case *ast.IdentExpr:
		if entry, found := c.lookup(e.Name); found && entry.optional {
			return e.Name, true
		}
	case *ast.CallExpr, *ast.MemberExpr:
		what, ok := c.optExprs[e]
		return what, ok
	case *ast.MatchExpr:
		for _, arm := range e.Branches {
			if name, ok := c.possiblyNullName(arm.Body); ok {
				return name, true
			}
		}
	case *ast.IfExpr:
		// The bound name is never null, even when it hides an optional of that name.
		c.pushScope()
		c.define(e.BindName, nil, false)
		name, ok := c.possiblyNullName(e.Then)
		c.dropScope()
		if ok {
			return name, true
		}
		return c.possiblyNullName(e.Else)
	}
	return "", false
}

// returnsNullLiteral reports whether n is null, or a match or inline if that may
// answer a literal null.
func returnsNullLiteral(n ast.Node) bool {
	switch e := n.(type) {
	case *ast.NullLit:
		return true
	case *ast.MatchExpr:
		for _, arm := range e.Branches {
			if returnsNullLiteral(arm.Body) {
				return true
			}
		}
	case *ast.IfExpr:
		return returnsNullLiteral(e.Then) || returnsNullLiteral(e.Else)
	}
	return false
}

// markOptional records that n reads a value declared optional, named what.
func (c *checker) markOptional(n ast.Node, what string) {
	if c.optExprs == nil {
		c.optExprs = map[ast.Node]string{}
	}
	c.optExprs[n] = what
}

// memberText names a member in a message: `object.name`, or `value.name` when the
// object is not a plain name.
func memberText(m *ast.MemberExpr) string {
	if id, ok := m.Object.(*ast.IdentExpr); ok {
		return id.Name + "." + m.Name
	}
	return "value." + m.Name
}

// flagRedundantUnwrap warns on `!` over an operand proven not optional. Any other
// operand may be an optional the checker cannot see.
func (c *checker) flagRedundantUnwrap(v *ast.ForceExpr) {
	if isScalarLiteral(v.Operand) {
		c.warnfc(v.Pos, RedundantUnwrap, "force-unwrap `!` on a value that is not optional")
		return
	}
	if name, e := c.namedEntry(v.Operand); e.nonOptional && !e.optional {
		c.warnfc(v.Pos, RedundantUnwrap, "force-unwrap `!` on %q, which is not optional", name)
	}
}
