package buzz

import (
	"fmt"
	"math/big"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// sizedOperators are the operators whose operands share one sized type, so an
// expected type flows through to them. A shift's count is the exception.
var sizedOperators = map[string]bool{
	"+": true, "-": true, "*": true, "/": true, "%": true,
	"&": true, "|": true, "^": true, "<<": true, ">>": true,
}

// sizedKind is t's sized kind, resolving a declared name first, or 0.
func (c *checker) sizedKind(t types.Type) ast.SizedKind {
	if t == nil {
		return 0
	}
	if n, ok := t.(*types.NamedType); ok {
		t = c.resolveType(n)
	}
	return ast.SizedKind(types.SizedKind(t))
}

func sizedName(k ast.SizedKind) string { return types.SizedByKind(uint8(k)).TypeName() }

// sizedSigned reports whether k is signed, as the first four kinds are.
func sizedSigned(k ast.SizedKind) bool { return k <= 4 }

// sizedWidth is k's width in bits. Signed and unsigned kinds both run from 8 to 64.
func sizedWidth(k ast.SizedKind) uint { return 8 << ((uint(k) - 1) % 4) }

// sizedFits reports whether v lies in kind k's range.
func sizedFits(k ast.SizedKind, v *big.Int) bool {
	lo, hi := new(big.Int), new(big.Int).Lsh(big.NewInt(1), sizedWidth(k))
	if sizedSigned(k) {
		hi.Rsh(hi, 1)
		lo.Neg(hi)
	}
	return v.Cmp(lo) >= 0 && v.Cmp(hi) < 0
}

// untypedIntConst reports whether n is built from integer literals alone, so it
// takes the type of a sized operand beside it. Each node is answered once.
func (c *checker) untypedIntConst(n ast.Node) bool {
	left, right := n, n
	switch v := n.(type) {
	case *ast.IntLit:
		return true
	case *ast.UnaryExpr:
		if v.Op != "-" && v.Op != "~" {
			return false
		}
		left, right = v.Operand, nil
	case *ast.BinaryExpr:
		if !sizedOperators[v.Op] {
			return false
		}
		left, right = v.Left, v.Right
	default:
		return false
	}
	if known, ok := c.intConsts[n]; ok {
		return known
	}
	isConst := c.untypedIntConst(left) && (right == nil || c.untypedIntConst(right))
	if c.intConsts == nil {
		c.intConsts = map[ast.Node]bool{}
	}
	c.intConsts[n] = isConst
	return isConst
}

// inferIntLit types an integer literal as want when that is sized, else int.
// negated leaves the range check to the minus in front of it.
func (c *checker) inferIntLit(v *ast.IntLit, want types.Type, negated bool) types.Type {
	v.Sized = c.sizedKind(want)
	mag := new(big.Int).SetUint64(uint64(v.Val))
	switch {
	case v.Sized == 0:
		if uint64(v.Val) >= 1<<47 {
			c.errorfc(v.Pos, TypeMismatch, "int overflow: %s does not fit a 48-bit int", mag)
		}
		return types.Int
	case negated:
		c.noteConst(v, mag)
	default:
		c.setConst(v, v.Sized, mag, v.Pos)
	}
	return want
}

// noteConst records n's constant value, nil once it has overflowed.
func (c *checker) noteConst(n ast.Node, v *big.Int) {
	if c.sizedConsts == nil {
		c.sizedConsts = map[ast.Node]*big.Int{}
	}
	c.sizedConsts[n] = v
}

// setConst records n's constant value, reporting it once when it does not fit k.
func (c *checker) setConst(n ast.Node, k ast.SizedKind, v *big.Int, pos ast.Pos) {
	if !sizedFits(k, v) {
		c.errorfc(pos, TypeMismatch, "constant %s overflows %s", v, sizedName(k))
		v = nil
	}
	c.noteConst(n, v)
}

// foldBinary folds a sized binary expression over constants. As in Go, an overflow
// or a division by zero is a compile error.
func (c *checker) foldBinary(v *ast.BinaryExpr) {
	left, leftConst := c.sizedConsts[v.Left]
	right, rightConst := c.sizedConsts[v.Right]
	if !leftConst || !rightConst {
		return
	}
	if left == nil || right == nil {
		c.noteConst(v, nil)
		return
	}
	switch {
	case (v.Op == "/" || v.Op == "%") && right.Sign() == 0:
		c.errorfc(v.Pos, TypeMismatch, "division by zero in a %s constant", sizedName(v.Sized))
		c.noteConst(v, nil)
	case (v.Op == "<<" || v.Op == ">>") && right.Sign() < 0:
		c.errorfc(v.Pos, TypeMismatch, "negative shift count %s", right)
		c.noteConst(v, nil)
	default:
		c.setConst(v, v.Sized, foldSized(v.Op, left, right), v.Pos)
	}
}

// foldSized applies one of sizedOperators to operands it is defined for.
func foldSized(op string, l, r *big.Int) *big.Int {
	result := new(big.Int)
	switch op {
	case "+":
		result.Add(l, r)
	case "-":
		result.Sub(l, r)
	case "*":
		result.Mul(l, r)
	case "/":
		result.Quo(l, r)
	case "%":
		result.Rem(l, r)
	case "&":
		result.And(l, r)
	case "|":
		result.Or(l, r)
	case "^":
		result.Xor(l, r)
	case "<<":
		result.Lsh(l, shiftCount(r))
	case ">>":
		result.Rsh(l, shiftCount(r))
	}
	return result
}

// shiftCount caps a shift at 128 bits, which already moves every bit out.
func shiftCount(r *big.Int) uint { return uint(min(r.Uint64(), 128)) }

// sizedBinary types a binary expression with a sized operand. done is false when
// neither is sized, or when the operator joins text.
func (c *checker) sizedBinary(v *ast.BinaryExpr, left, right types.Type) (t types.Type, done bool) {
	l, r := c.sizedKind(left), c.sizedKind(right)
	if l == 0 && r == 0 {
		return nil, false
	}
	switch v.Op {
	case "<<", ">>":
		return c.sizedShift(v, left, right)
	case "+", "-", "*", "/", "%", "&", "|", "^":
		if v.Op == "+" && (left == types.Str || right == types.Str) {
			return nil, false
		}
		if l == r {
			v.Sized = l
			c.foldBinary(v)
			return left, true
		}
		if dynamicType(left) || dynamicType(right) {
			return types.Unknown, true
		}
		c.mixedOperands(v, left, right)
		if l != 0 {
			return left, true
		}
		return right, true
	case "==", "!=", "<", "<=", ">", ">=":
		againstNull := (v.Op == "==" || v.Op == "!=") && (left == types.Null || right == types.Null)
		if l == r {
			v.Sized = l
		} else if !againstNull && !dynamicType(left) && !dynamicType(right) {
			c.mixedOperands(v, left, right)
		}
		return types.Bool, true
	}
	return nil, false
}

// sizedShift types a shift by its left side. The count may be any integer.
func (c *checker) sizedShift(v *ast.BinaryExpr, left, right types.Type) (t types.Type, done bool) {
	k := c.sizedKind(left)
	if k == 0 {
		return left, left == types.Int || dynamicType(left)
	}
	if c.sizedKind(right) == 0 && right != types.Int && !dynamicType(right) {
		c.errorfc(v.Pos, TypeMismatch, "shift count must be an integer, got %s", right.TypeName())
	}
	v.Sized = k
	c.foldBinary(v)
	return left, true
}

func (c *checker) mixedOperands(v *ast.BinaryExpr, left, right types.Type) {
	c.errorfc(v.Pos, TypeMismatch, "mismatched types %s and %s for %s; convert one side with `x as T` (checked) or T(x) (wrapping)",
		left.TypeName(), right.TypeName(), v.Op)
}

// inferNegation types `-x` and `~x`.
func (c *checker) inferNegation(v *ast.UnaryExpr) types.Type {
	want := c.sizedWant(v)
	lit, isLit := v.Operand.(*ast.IntLit)
	var t types.Type
	switch {
	case want == nil:
		t = c.infer(v.Operand)
	case isLit && v.Op == "-":
		t = c.inferIntLit(lit, want, true)
	default:
		t = c.inferExpected(v.Operand, want)
	}
	k := c.sizedKind(t)
	if k == 0 {
		return c.unsizedNegation(v, t)
	}
	v.Sized = k
	operand, isConst := c.sizedConsts[v.Operand]
	switch {
	case !isConst:
	case operand == nil:
		c.noteConst(v, nil)
	case v.Op == "-":
		c.setConst(v, k, new(big.Int).Neg(operand), v.Pos)
	case sizedSigned(k):
		c.setConst(v, k, new(big.Int).Not(operand), v.Pos)
	default:
		ones := new(big.Int).Lsh(big.NewInt(1), sizedWidth(k))
		ones.Sub(ones, big.NewInt(1))
		c.setConst(v, k, ones.Xor(ones, operand), v.Pos)
	}
	return t
}

func (c *checker) unsizedNegation(v *ast.UnaryExpr, t types.Type) types.Type {
	integer := t == types.Int || dynamicType(t)
	if v.Op == "~" {
		if !integer {
			c.errorfc(v.Pos, TypeMismatch, "unary ~ requires int operand, got %s", t.TypeName())
		}
		return types.Int
	}
	if integer || t == types.Double {
		return t
	}
	c.errorfc(v.Pos, TypeMismatch, "unary - requires numeric operand, got %s", t.TypeName())
	return types.Any
}

// conversionTarget is the sized type a call's callee names, `int64` or
// `ints\int64`, or nil when the callee is anything else.
func (c *checker) conversionTarget(callee ast.Node) types.Type {
	var name string
	switch v := callee.(type) {
	case *ast.IdentExpr:
		if _, bound := c.lookup(v.Name); bound {
			return nil
		}
		name = v.Name
	case *ast.MemberExpr:
		qual, isName := v.Object.(*ast.IdentExpr)
		if !v.Namespaced || !isName {
			return nil
		}
		if _, bound := c.lookup(qual.Name); !bound {
			return nil
		}
		name = v.Name
	default:
		return nil
	}
	t, ok := c.namedType(name)
	if !ok || types.SizedKind(t) == 0 {
		return nil
	}
	return t
}

// inferConversion types `T(x)`, which wraps an integer to T's width as Go does and
// never throws.
func (c *checker) inferConversion(v *ast.CallExpr, target types.Type) types.Type {
	v.Convert = c.sizedKind(target)
	if len(v.Args) != 1 || len(v.ArgNames) > 0 && v.ArgNames[0] != "" {
		c.errorfc(v.Pos, ArgumentError, "%s(x) takes exactly one unlabeled argument", target.TypeName())
		c.inferAll(v.Args)
		return target
	}
	// Only a constant has to fit T. Any other argument keeps the type it has.
	var source types.Type
	if c.untypedIntConst(v.Args[0]) {
		source = c.inferExpected(v.Args[0], target)
	} else {
		source = c.infer(v.Args[0])
	}
	c.checkConvertSource(v.Pos, source, target, true)
	return target
}

// checkConvertSource reports a value that cannot convert to sized target. A
// wrapping conversion takes integers only.
func (c *checker) checkConvertSource(pos ast.Pos, source, target types.Type, wrapping bool) {
	switch {
	case dynamicType(source) || source == types.Int || c.sizedKind(source) != 0:
	case source != types.Double:
		c.errorfc(pos, TypeMismatch, "cannot convert %s to %s", source.TypeName(), target.TypeName())
	case wrapping:
		c.errorfc(pos, TypeMismatch, "%s(x) wraps an integer; convert a double with `x as %s`", target.TypeName(), target.TypeName())
	}
}

// convertHint is the fix for using got where want is wanted when either is sized,
// or "".
func (c *checker) convertHint(got, want types.Type) string {
	if c.sizedKind(want) == 0 && c.sizedKind(got) == 0 {
		return ""
	}
	return fmt.Sprintf("; convert it with `x as %s` (checked) or %s(x) (wrapping)", want.TypeName(), want.TypeName())
}
