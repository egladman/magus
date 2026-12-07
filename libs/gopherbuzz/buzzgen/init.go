package buzzgen

import "go/ast"

func initFamily() family {
	return family{name: "init", gaps: []Gap{gapInit, gapMultiResult, gapStatement}}
}

func initFunc(fd *ast.FuncDecl) (string, error) {
	return "", refuseAt(fd.Pos(), gapInit, "package init: a Buzz module has no init function; its top-level declarations run on import")
}

// valuesFromCall is var a, b = f() at package level.
func valuesFromCall(name *ast.Ident) (string, error) {
	return "", refuseAt(name.Pos(), gapMultiResult, "package variables set from one multi-value call")
}

func valueNeedsStatements(name *ast.Ident) (string, error) {
	return "", refuseAt(name.Pos(), gapStatement, "package variable whose value needs statements")
}
