package buzzgen

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

func enumconvFamily() family {
	return family{name: "enumconv", gaps: []Gap{gapConversion, gapEnumValue}}
}

func (f *fn) enumToEnum(x *ast.CallExpr, to, from types.Type) (string, error) {
	return "", refuseAt(x.Pos(), gapConversion, "converting enum %s to enum %s", from, to)
}

// scalarToEnum is a conversion to an enum of a value that is not a string.
func (f *fn) scalarToEnum(x *ast.CallExpr, to types.Type, arg ast.Expr) (string, error) {
	return "", refuseAt(x.Pos(), gapEnumValue, "%s(%s): only a string converts to an enum", to, types.ExprString(arg))
}

// unknownCase is a constant of an enum's type that is none of its cases.
func (f *fn) unknownCase(pos token.Pos, v constant.Value, e Enum) (string, error) {
	return "", refuseAt(pos, gapEnumValue, "%q is no case of enum %s", constant.StringVal(v), e.Name)
}
