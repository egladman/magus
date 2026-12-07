package buzzgen

import (
	"go/ast"
	"go/types"
)

func pointersFamily() family {
	return family{name: "pointers", gaps: []Gap{gapAddress}}
}

// takeAddress is &x where x is not an object Go already shares by address.
func (f *fn) takeAddress(x *ast.UnaryExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapAddress, "&%s: Buzz has no pointer, and only an object Go shares by address is shared", types.ExprString(x.X))
}

func (f *fn) star(x *ast.StarExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapAddress, "*p copies the value Go points to; Buzz has no pointer and would share it")
}

func (f *fn) assignThroughPointer(x *ast.StarExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapAddress, "assigning through *p: Buzz has no pointer")
}

func (f *fn) assignReceiver(x *ast.Ident) (string, error) {
	return "", refuseAt(x.Pos(), gapAddress, "assigning the receiver itself: Buzz cannot replace this")
}

func (f *fn) newScalar(x *ast.CallExpr) (string, error) {
	return "", refuseAt(x.Pos(), gapAddress, "new of a non-object: Buzz has no pointer")
}

// scalarPointer is *T where T lowered to elem, which is no object.
func scalarPointer(t *types.Pointer, _ BuzzType, _ TypeOptions) (BuzzType, error) {
	return BuzzType{}, refusef(gapAddress, "pointer to %s: Buzz has no pointer, and only an object is shared by reference", t.Elem())
}

// scalarPointerMethod is a pointer-receiver method on a type that is no
// struct.
func scalarPointerMethod(fd *ast.FuncDecl, owner *types.TypeName) (string, error) {
	return "", refuseAt(fd.Pos(), gapAddress, "pointer receiver on %s, a %s: Buzz has no pointer to a scalar", owner.Name(), owner.Type().Underlying())
}
