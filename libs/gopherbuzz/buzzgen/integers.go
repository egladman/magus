package buzzgen

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

func integersFamily() family {
	return family{name: "integers", gaps: []Gap{gapIntRange, gapConversion}}
}

func (f *fn) intOutOfRange(pos token.Pos, v constant.Value) (string, error) {
	return "", refuseAt(pos, gapIntRange, "%s does not fit a Buzz int, which holds 48 bits", v)
}

// narrowing is a conversion to an integer type that holds fewer values.
func (f *fn) narrowing(x *ast.CallExpr, to, from types.Type) (string, error) {
	return "", refuseAt(x.Pos(), gapConversion, "%s(%s) wraps in Go; a Buzz int does not", to, from)
}
