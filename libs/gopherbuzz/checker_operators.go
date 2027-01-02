package buzz

import (
	"fmt"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// inferBinary types a binary expression. An ordering comparison goes unchecked: a
// generic call's result is erased, so a check would refuse correct programs.
func (c *checker) inferBinary(v *ast.BinaryExpr) types.Type {
	left, right := c.inferOperands(v)
	if t, done := c.sizedBinary(v, left, right); done {
		return t
	}
	switch v.Op {
	case "+":
		return c.sumResult(v.Pos, left, right)
	case "-", "*", "%":
		return c.numericResult(v.Pos, left, right)
	case "/":
		if left == types.Double || right == types.Double {
			return types.Double
		}
		if left == types.Unknown || right == types.Unknown {
			return types.Unknown
		}
		return types.Int
	case "&", "|", "^", "<<", ">>":
		return c.integerResult(v.Pos, v.Op, left, right)
	case "==", "!=":
		c.checkEnumEquality(v.Pos, v.Op, left, right)
		return types.Bool
	case "<", ">", "<=", ">=", "and", "or":
		return types.Bool
	case "??":
		if left == types.Null || dynamicType(left) {
			return right
		}
		return left
	}
	return types.Any
}

// inferOperands infers both sides, each with the other as its wanted type. The
// side that needs the hint goes last, since a reported error cannot be taken back.
func (c *checker) inferOperands(v *ast.BinaryExpr) (left, right types.Type) {
	shift := v.Op == "<<" || v.Op == ">>"
	if want := c.sizedWant(v); want != nil && sizedOperators[v.Op] {
		left = c.inferExpected(v.Left, want)
		if shift {
			return left, c.infer(v.Right)
		}
		return left, c.inferExpected(v.Right, want)
	}
	if _, bare := v.Left.(*ast.EnumCaseExpr); bare {
		right = c.infer(v.Right)
		return c.inferExpected(v.Left, right), right
	}
	if !shift && c.untypedIntConst(v.Left) && !c.untypedIntConst(v.Right) {
		right = c.infer(v.Right)
		if c.sizedKind(right) != 0 {
			return c.inferExpected(v.Left, right), right
		}
		return c.infer(v.Left), right
	}
	left = c.infer(v.Left)
	return left, c.inferExpected(v.Right, left)
}

// sumResult types `+`, which also joins strings, lists and maps.
func (c *checker) sumResult(pos ast.Pos, left, right types.Type) types.Type {
	if left == types.Str || right == types.Str {
		return types.Str
	}
	for _, t := range [...]types.Type{left, right} {
		if _, isList := t.(*types.ListType); isList {
			return t
		}
	}
	for _, t := range [...]types.Type{left, right} {
		if _, isMap := t.(*types.MapType); isMap {
			return t
		}
	}
	return c.numericResult(pos, left, right)
}

func (c *checker) numericResult(pos ast.Pos, left, right types.Type) types.Type {
	switch {
	case dynamicType(left) || dynamicType(right):
		return types.Unknown
	case left == types.Double || right == types.Double:
		return types.Double
	case left == types.Int && right == types.Int:
		return types.Int
	case left != types.Int:
		c.errorfc(pos, TypeMismatch, "invalid type %s in arithmetic expression", left.TypeName())
	}
	return types.Any
}

func (c *checker) integerResult(pos ast.Pos, op string, left, right types.Type) types.Type {
	for _, t := range [...]types.Type{left, right} {
		if dynamicType(t) {
			return types.Unknown
		}
		if t != types.Int {
			c.errorfc(pos, TypeMismatch, "%s requires int operands, got %s", op, t.TypeName())
			return types.Int
		}
	}
	return types.Int
}

func (c *checker) inferUnary(v *ast.UnaryExpr) types.Type {
	if v.Op == "-" || v.Op == "~" {
		return c.inferNegation(v)
	}
	c.infer(v.Operand)
	if v.Op == "!" {
		return types.Bool
	}
	return types.Any
}

// checkEnumEquality reports an enum compared with a plain value, which no case
// ever equals.
func (c *checker) checkEnumEquality(pos ast.Pos, op string, left, right types.Type) {
	enum, other := enumAndOther(c.resolveType(left), c.resolveType(right))
	if enum == nil || len(enum.Cases) == 0 || !isPlainValue(other) {
		return
	}
	backing := types.Int
	if enum.Backing == "str" {
		backing = types.Str
	}
	fix := fmt.Sprintf("compare to a case (%s.%s)", enum.Name, enum.Cases[0])
	if backing == other {
		fix += fmt.Sprintf(", convert the %s with %s(s), or compare the enum's .value", other.TypeName(), enum.Name)
	}
	c.errorfc(pos, TypeMismatch, "Type mismatch: got type `%s`, expected `%s`: %s between an enum and `%s` is always %t; %s",
		other.TypeName(), enum.Name, op, other.TypeName(), op == "!=", fix)
}

// enumAndOther splits a pair with one enum in it. enum is nil for any other pair.
func enumAndOther(left, right types.Type) (enum *types.EnumType, other types.Type) {
	l, leftIs := left.(*types.EnumType)
	r, rightIs := right.(*types.EnumType)
	switch {
	case leftIs && !rightIs:
		return l, right
	case rightIs && !leftIs:
		return r, left
	}
	return nil, nil
}
