package buzz

import (
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// flagLoopAccumulation warns on `x = x + y` inside a loop x outlives, which
// copies all of x on every pass.
func (c *checker) flagLoopAccumulation(v *ast.AssignStmt) {
	if len(c.loops) == 0 {
		return
	}
	id, ok := v.Target.(*ast.IdentExpr)
	if !ok || !c.declaredOutsideLoop(id.Name) || !extends(v.Value, id.Name) {
		return
	}
	e, _ := c.lookup(id.Name)
	kind, fix := "", ""
	switch e.typ.(type) {
	case *types.ListType:
		kind, fix = "list", "append() each element to a mut list instead"
	case *types.MapType:
		kind, fix = "map", "set each key on a mut map instead"
	default:
		// The VM extends a string in place when it is the first operand.
		if e.typ == types.Str && !leads(v.Value, id.Name) {
			c.warnfc(v.Pos, LoopAccumulation,
				"%q is rebuilt with text before it inside a loop, copying the whole string every iteration; make %q the first operand, which extends it in place",
				id.Name, id.Name)
		}
		return
	}
	c.warnfc(v.Pos, LoopAccumulation,
		"%q is rebuilt from itself with + inside a loop, copying the whole %s every iteration; %s",
		id.Name, kind, fix)
}

// extends reports whether n builds on name with `+` or an interpolation.
func extends(n ast.Node, name string) bool {
	switch v := n.(type) {
	case *ast.BinaryExpr:
		return v.Op == "+" && (carries(v.Left, name) || carries(v.Right, name))
	case *ast.InterpExpr:
		for _, part := range v.Parts {
			if part.Expr != nil && carries(part.Expr, name) {
				return true
			}
		}
	}
	return false
}

func carries(n ast.Node, name string) bool {
	if id, ok := n.(*ast.IdentExpr); ok && id.Name == name {
		return true
	}
	return extends(n, name)
}

// leads reports whether n's text begins with name's.
func leads(n ast.Node, name string) bool {
	switch v := n.(type) {
	case *ast.IdentExpr:
		return v.Name == name
	case *ast.BinaryExpr:
		return v.Op == "+" && leads(v.Left, name)
	case *ast.InterpExpr:
		return len(v.Parts) > 0 && v.Parts[0].Expr != nil && leads(v.Parts[0].Expr, name)
	}
	return false
}
