package buzzgen

import (
	"go/ast"
	"go/types"
)

func valuesFamily() family {
	return family{name: "values", gaps: []Gap{gapValueCopy}}
}

func valueReceiverWrite(lhs ast.Expr) error {
	return refuseAt(lhs.Pos(), gapValueCopy, "a value receiver writes its own copy; the Buzz object is shared with the caller")
}

// fieldOfCopy is a write to a field of a struct value Go holds a copy of.
func (f *fn) fieldOfCopy(x *ast.SelectorExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapValueCopy, "writing a field of a struct value that is a copy in Go: the Buzz object would be shared")
}

func (f *fn) pointerMethodOnCopy(x *ast.CallExpr, m *types.Func) (callText, error) {
	return callText{}, refuseAt(x.Pos(), gapValueCopy, "calling pointer method %s on a struct value that is a copy in Go: the Buzz object would be shared", m.Name())
}

func (f *fn) structEqual(x *ast.BinaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapValueCopy, "comparing struct values: Go compares fields, Buzz compares objects by identity")
}
