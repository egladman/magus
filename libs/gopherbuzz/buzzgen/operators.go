package buzzgen

import "go/ast"

func operatorsFamily() family {
	return family{name: "operators", gaps: []Gap{gapExpression}, support: operatorsSupport}
}

func (f *fn) andNot(x *ast.BinaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "&^: Buzz has no and-not operator")
}

func (f *fn) andNotAssign(s *ast.AssignStmt) error {
	return refuseAt(s.Pos(), gapExpression, "&^=: Buzz has no and-not operator")
}

// Function arguments evaluate once in source order, even inside a short circuit.
func (f *fn) minMax(x *ast.CallExpr, name string) (string, error) {
	if len(x.Args) != 2 {
		return "", refuseAt(x.Pos(), gapExpression, "%s needs two operands", name)
	}
	t, err := f.buzzType(f.exprType(x))
	if err != nil {
		return "", err
	}
	suffix := "Int"
	if t.Name == "str" {
		suffix = "String"
	} else if t.Name != "int" {
		return "", refuseAt(x.Pos(), gapExpression, "%s of %s", name, t.Name)
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return "", err
	}
	f.u.helper("operators")
	return f.u.shim + `\` + name + suffix + "(" + args[0] + ", b: " + args[1] + ")", nil
}

const operatorsSupport = `
export fun minInt(a: int, b: int) > int { return if (a < b) a else b; }
export fun maxInt(a: int, b: int) > int { return if (a > b) a else b; }
export fun minString(a: str, b: str) > str { return if (a < b) a else b; }
export fun maxString(a: str, b: str) > str { return if (a > b) a else b; }
`
