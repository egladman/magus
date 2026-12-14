package buzzgen

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

func integersFamily() family {
	return family{name: "integers", gaps: []Gap{gapIntRange, gapConversion}, support: integersSupport}
}

func (f *fn) intOutOfRange(pos token.Pos, v constant.Value) (string, error) {
	return "", refuseAt(pos, gapIntRange, "%s does not fit a Buzz int, which holds 48 bits", v)
}

// narrowing is a conversion to an integer type that holds fewer values.
func (f *fn) narrowing(x *ast.CallExpr, to, from types.Type) (string, error) {
	return "", refuseAt(x.Pos(), gapConversion, "%s(%s) wraps in Go; a Buzz int does not", to, from)
}

// intSupport names the support function that gives Go's answer for op on
// type t by the right operand count. It is "" when Buzz's own operator
// agrees. Buzz floors `%`, and shifts by more than 31 to 0.
func (f *fn) intSupport(op string, t types.Type, count ast.Expr) string {
	b, ok := t.Underlying().(*types.Basic)
	if !ok || b.Info()&types.IsInteger == 0 {
		return ""
	}
	name := ""
	switch op {
	case "%":
		if b.Info()&types.IsUnsigned == 0 {
			name = "rem"
		}
	case "<<", ">>":
		if !f.smallShift(count) {
			name = map[string]string{"<<": "shl", ">>": "shr"}[op]
		}
	}
	if name != "" {
		f.u.helper("integers")
	}
	return name
}

// smallShift reports a constant shift count Buzz shifts by as Go does.
func (f *fn) smallShift(count ast.Expr) bool {
	tv, ok := f.info.Types[count]
	if !ok || tv.Value == nil {
		return false
	}
	n, exact := constant.Int64Val(constant.ToInt(tv.Value))
	return exact && n >= 0 && n <= 31
}

// supportCall calls the integers support function name on x and y.
func (f *fn) supportCall(name, x, y string) string {
	return f.u.shim + `\` + name + "(" + x + ", y: " + y + ")"
}

// integersSupport is Go's `%` and shifts in Buzz. A shift by more than 31
// goes 31 at a time, so >> fills with the sign as Go does.
const integersSupport = `
export fun rem(x: int, y: int) > int {
    final r = x % y;
    if (r != 0 and (r < 0) != (x < 0)) { return r - y; }
    return r;
}

export fun shl(x: int, y: int) > int {
    var r = x;
    var n = y;
    while (n > 31) {
        r = r << 31;
        n = n - 31;
    }
    return r << n;
}

export fun shr(x: int, y: int) > int {
    var r = x;
    var n = y;
    while (n > 31) {
        r = r >> 31;
        n = n - 31;
    }
    return r >> n;
}
`
