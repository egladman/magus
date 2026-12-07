package buzzgen

import "go/ast"

func nilFamily() family {
	return family{name: "nil", gaps: []Gap{gapExpression, gapNilFunc, gapNilParam}}
}

// nilValue is nil where a value of type bt is wanted and bt has no null.
func (f *fn) nilValue(e ast.Expr, bt BuzzType) (string, error) {
	return "", refuseAt(e.Pos(), gapExpression, "nil as a %s: Buzz has no nil list or map", bt.Name)
}

func (f *fn) nilCompare(x *ast.BinaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "comparing a slice or map to nil: Buzz has no nil list or map")
}

func (f *fn) nilFuncCompare(x *ast.BinaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapNilFunc, "comparing a function to nil: Buzz cannot spell a nullable function type")
}

func (f *fn) nilPointerArg(arg ast.Expr, name string) (string, error) {
	return "", refuseAt(arg.Pos(), gapNilParam, "nil for pointer parameter %s: Buzz refuses a nullable mutable parameter, since it would default to null", name)
}
