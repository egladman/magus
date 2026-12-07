package buzzgen

import "go/ast"

func deferFamily() family {
	return family{name: "defer", gaps: []Gap{gapDefer, gapPanic}}
}

func (f *fn) deferStmt(s *ast.DeferStmt) error {
	return refuseAt(s.Pos(), gapDefer, "defer: Buzz has no defer, and writing the call before every return would miss a throw")
}

// recoverStmt is recover() with its value dropped.
func (f *fn) recoverStmt(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapPanic, "recover: a Buzz panic cannot be caught")
}

func (f *fn) recoverValue(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "builtin recover")
}
