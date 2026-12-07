package buzzgen

import "go/ast"

func operatorsFamily() family {
	return family{name: "operators", gaps: []Gap{gapExpression}}
}

func (f *fn) andNot(x *ast.BinaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "&^: Buzz has no and-not operator")
}

func (f *fn) andNotAssign(s *ast.AssignStmt) error {
	return refuseAt(s.Pos(), gapExpression, "&^=: Buzz has no and-not operator")
}

// minMax is min or max of operands the if expression would read twice.
func (f *fn) minMax(x *ast.CallExpr, name string) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "%s of other than two plain operands: each is read twice", name)
}
