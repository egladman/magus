package buzzgen

import (
	"go/ast"
	"go/types"
)

func variadicFamily() family {
	return family{name: "variadic", gaps: []Gap{gapVariadic}}
}

func variadicFunc(fd *ast.FuncDecl) (string, error) {
	return "", refuseAt(fd.Pos(), gapVariadic, "variadic parameter: Buzz has no variadic parameter")
}

func (f *fn) variadicLit(x *ast.FuncLit) (string, error) {
	return "", refuseAt(x.Pos(), gapVariadic, "variadic func literal: Buzz has no variadic parameter")
}

// variadicSpread is f(xs...).
func (f *fn) variadicSpread(x *ast.CallExpr) (callText, error) {
	return callText{}, refuseAt(x.Pos(), gapVariadic, "spreading a slice into a variadic parameter: Buzz has no variadic parameter")
}

func (f *fn) variadicCall(x *ast.CallExpr, name string) (callText, error) {
	return callText{}, refuseAt(x.Pos(), gapVariadic, "calling variadic %s: Buzz has no variadic parameter", name)
}

func variadicFuncType(t *types.Signature, _ TypeOptions) (BuzzType, error) {
	return BuzzType{}, refusef(gapVariadic, "variadic function type %s: Buzz has no variadic parameter", t)
}
