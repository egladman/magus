package buzz

import (
	"slices"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// infer is the type of n. It reports what is wrong inside n, and answers Unknown
// where a type would only repeat that.
func (c *checker) infer(n ast.Node) types.Type {
	c.inferCalls++
	switch v := n.(type) {
	case *ast.IntLit:
		return c.inferIntLit(v, c.sizedWant(v), false)
	case *ast.FloatLit:
		return types.Double
	case *ast.StringLit:
		return types.Str
	case *ast.BoolLit:
		return types.Bool
	case *ast.NullLit:
		return types.Null
	case *ast.PatLit:
		return types.Pat
	case *ast.InterpExpr:
		for _, part := range v.Parts {
			if part.Expr != nil {
				c.infer(part.Expr)
			}
		}
		return types.Str
	case *ast.RangeExpr:
		c.infer(v.Lo)
		c.infer(v.Hi)
		return types.Rng
	case *ast.ListExpr:
		return c.inferListExpr(v)
	case *ast.MapExpr:
		return c.inferMapExpr(v)
	case *ast.ObjectLit:
		return c.inferObjectLit(v)
	case *ast.FunExpr:
		return c.inferFunExpr(v)
	case *ast.EnumCaseExpr:
		return c.inferEnumCase(v)
	case *ast.IdentExpr:
		return c.inferIdent(v)
	case *ast.MemberExpr:
		return c.inferMember(v)
	case *ast.IndexExpr:
		_, _, elem := c.inferIndexParts(v)
		return elem
	case *ast.CallExpr:
		return c.inferCall(v)
	case *ast.BinaryExpr:
		return c.inferBinary(v)
	case *ast.UnaryExpr:
		return c.inferUnary(v)
	case *ast.ForceExpr:
		c.flagRedundantUnwrap(v)
		return c.infer(v.Operand)
	case *ast.IfExpr:
		return c.inferIfExpr(v)
	case *ast.MatchExpr:
		return c.inferMatch(v)
	case *ast.BlockExpr:
		return c.inferBlockExpr(v)
	case *ast.CatchExpr:
		return c.inferCatch(v)
	case *ast.TypeExpr:
		v.Resolved = canonicalTypeName(c.resolveAnnot(v.Annot))
		return types.TypeVal
	case *ast.TypeOfExpr:
		v.Resolved = canonicalTypeName(c.typeOfOperand(v.Operand))
		return types.TypeVal
	case *ast.IsExpr:
		c.infer(v.Expr)
		v.Sized = c.sizedKind(c.operatorType(v.Pos, v.TypeName))
		return types.Bool
	case *ast.AsExpr:
		return c.inferAs(v)
	case *ast.YieldExpr:
		return c.inferYield(v)
	case *ast.FiberExpr:
		return c.inferFiber(v)
	case *ast.ResumeExpr:
		if fib, ok := c.infer(v.Fiber).(*types.FibType); ok {
			return fib.Yield
		}
	case *ast.ResolveExpr:
		if fib, ok := c.infer(v.Fiber).(*types.FibType); ok {
			return fib.Return
		}
	}
	return types.Any
}

func (c *checker) inferIdent(v *ast.IdentExpr) types.Type {
	if e, ok := c.lookup(v.Name); ok {
		c.mark(v.Name, useRead)
		return e.typ
	}
	if c.private[v.Name] {
		c.errorfc(v.Pos, UndefinedName, "undefined: %s (an imported module declares %q but does not export it; add `export` to it)", v.Name, v.Name)
	} else {
		c.undefinedName(v.Pos, v.Name)
	}
	return types.Unknown
}

// inferEnumCase resolves a bare `.case` and records its enum for the compiler,
// which cannot work it out again.
func (c *checker) inferEnumCase(v *ast.EnumCaseExpr) types.Type {
	enum := expectedEnum(c.wantType())
	if enum == nil {
		c.errorf(v.Pos, "cannot infer which enum .%s belongs to here; name it explicitly (Enum.%s)", v.Name, v.Name)
		return types.Unknown
	}
	if !slices.Contains(enum.Cases, v.Name) {
		c.errorf(v.Pos, "enum %s has no case %q%s", enum.Name, v.Name, membersHint(v.Name, enum.Cases))
		return types.Unknown
	}
	v.Enum, v.EnumNS = enum.Name, c.enumNS[enum.Name]
	return enum
}

// inferIfExpr types an inline if by its branches when one fits the other. A null
// branch makes the result optional, which types erase.
func (c *checker) inferIfExpr(v *ast.IfExpr) types.Type {
	cond := c.infer(v.Cond)
	c.pushScope()
	if v.BindName != "" {
		c.define(v.BindName, cond, false)
	} else {
		c.checkCondition("inline if", v.Cond, cond)
	}
	then := c.infer(v.Then)
	c.popScope()
	otherwise := c.infer(v.Else)
	switch {
	case c.compat(otherwise, then):
		return then
	case c.compat(then, otherwise):
		return otherwise
	}
	return types.Unknown
}

// inferBlockExpr checks a `from { ... }`. Its type is Unknown, because it comes
// from whichever `out` runs.
func (c *checker) inferBlockExpr(v *ast.BlockExpr) types.Type {
	c.pushScope()
	c.checkStmts(v.Body.Stmts)
	c.checkUnreachable(v.Body)
	if !terminates(v.Body) {
		c.errorf(v.Pos, "all block expression paths must end with `out`")
	}
	c.popScope()
	return types.Unknown
}

// inferCatch types `expr catch default` by expr, which is also what the default
// has to be.
func (c *checker) inferCatch(v *ast.CatchExpr) types.Type {
	c.catchDepth++
	t := c.infer(v.Expr)
	c.catchDepth--
	c.inferExpected(v.Default, t)
	return t
}

// typeOfOperand is the type `typeof n` names. Naming a type asks after the type
// value, so `typeof A` is `<type>` where `typeof A{}` is `<A>`.
func (c *checker) typeOfOperand(n ast.Node) types.Type {
	if id, ok := n.(*ast.IdentExpr); ok {
		if declared, isType := c.namedType(id.Name); isType {
			// A local that shadows the type is an ordinary value.
			if e, bound := c.lookup(id.Name); !bound || e.typ == declared {
				return types.TypeVal
			}
		}
	}
	return c.infer(n)
}

// operatorType resolves the type named by an `is` or `as`.
func (c *checker) operatorType(pos ast.Pos, annot string) types.Type {
	(&typeNameWalk{c: c}).annot(pos, annot, c.fun.typeParams)
	return c.resolveAnnot(annot)
}

func (c *checker) inferAs(v *ast.AsExpr) types.Type {
	source := c.infer(v.Expr)
	target := c.operatorType(v.Pos, v.TypeName)
	if k := c.sizedKind(target); k != 0 {
		v.Sized = k
		c.checkConvertSource(v.Pos, source, target, false)
	}
	return target
}

// inferYield checks a yielded value and answers null, the value resumed with.
// Upstream refuses a yield in a function with no `*>`; here it goes unchecked.
func (c *checker) inferYield(v *ast.YieldExpr) types.Type {
	declared := c.fun.sig.Yield
	got := c.inferExpected(v.Value, declared)
	if declared != nil && !c.compat(got, declared) {
		c.errorfc(v.Pos, TypeMismatch, "yield type mismatch: got %s, want %s", got.TypeName(), declared.TypeName())
	}
	return types.Null
}

// inferFiber types `&f(...)`. It wraps the call, so what f raises or yields does
// not reach the enclosing function.
func (c *checker) inferFiber(v *ast.FiberExpr) types.Type {
	call := v.Call
	sig, ok := c.infer(call.Callee).(*types.FuncType)
	if !ok {
		call.ArgNames = nil
		c.inferAll(call.Args)
		return types.Fib
	}
	resolved := c.resolveNamedArgs(call, sig)
	for i, arg := range call.Args {
		if i < len(sig.Params) {
			c.inferArg(sig, i, arg, resolved)
		} else {
			c.infer(arg)
		}
	}
	c.checkArgCount(v.Pos, call, sig)
	yield := sig.Yield
	if yield == nil {
		yield = types.Any
	}
	return &types.FibType{Yield: yield, Return: sig.Ret}
}

func (c *checker) inferAll(nodes []ast.Node) {
	for _, n := range nodes {
		c.infer(n)
	}
}
