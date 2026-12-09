package buzzgen

import (
	"go/ast"
	"go/types"
)

func genericsFamily() family {
	return family{name: "generics", gaps: []Gap{gapGeneric}}
}

func genericFunc(fd *ast.FuncDecl) (string, error) {
	return "", refuseAt(fd.Pos(), gapGeneric, "generic function %s: buzzgen does not lower Go generics yet", fd.Name.Name)
}

func genericType(obj *types.TypeName) error {
	return refusef(gapGeneric, "generic type %s: buzzgen does not lower Go generics yet", obj.Name())
}

func lowerTypeParam(t *types.TypeParam, _ TypeOptions) (BuzzType, error) {
	return BuzzType{}, refusef(gapGeneric, "type parameter %s", t)
}

// genericInstance is f[T] used as a value.
func (f *fn) genericInstance(e ast.Expr) (string, error) {
	return "", refuseAt(e.Pos(), gapGeneric, "instantiating a generic: buzzgen does not lower Go generics yet")
}

// genericInstanceCall is f[T](args).
func (f *fn) genericInstanceCall(x *ast.CallExpr) (callText, error) {
	return callText{}, refuseAt(x.Pos(), gapGeneric, "calling an instantiated generic: buzzgen does not lower Go generics yet")
}

func (f *fn) genericCall(x *ast.CallExpr, obj *types.Func) (callText, error) {
	return callText{}, refuseAt(x.Pos(), gapGeneric, "calling generic %s: buzzgen does not lower Go generics yet", obj.Name())
}
