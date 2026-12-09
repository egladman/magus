package buzzgen

import "go/ast"

func funcvaluesFamily() family {
	return family{name: "funcvalues", gaps: []Gap{gapExpression, gapStatement}}
}

func (f *fn) methodValue(x *ast.SelectorExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "method value %s: wrap the call in a func literal", x.Sel.Name)
}

func (f *fn) methodExpr(x *ast.SelectorExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "method expression %s", x.Sel.Name)
}

func (f *fn) namedResultsLit(x *ast.FuncLit) (string, error) {
	return "", refuseAt(x.Pos(), gapStatement, "named results in a func literal")
}

// callLiteral is a func literal called where it is written.
func (f *fn) callLiteral(x *ast.CallExpr) (callText, error) {
	return callText{}, refuseAt(x.Pos(), gapExpression, "calling a func literal where it is written: bind it to a variable first")
}
