package buzzgen

import (
	"go/ast"
	"go/types"
)

func interfacesFamily() family {
	return family{name: "interfaces", gaps: []Gap{gapInterfaceType}}
}

func interfaceDecl(obj *types.TypeName) error {
	return refusef(gapInterfaceType, "interface %s: gopherbuzz's is and as? never match a protocol, so a call through one has nothing to dispatch on", obj.Name())
}

func interfaceType(t types.Type, _ TypeOptions) (BuzzType, error) {
	return BuzzType{}, refusef(gapInterfaceType, "interface %s: gopherbuzz's is and as? never match a protocol, so a call through one has nothing to dispatch on", t)
}

// interfaceCall is a call of m on a value of interface type recvT.
func (f *fn) interfaceCall(x *ast.CallExpr, m *types.Func, recvT types.Type) (callText, error) {
	return callText{}, refuseAt(x.Pos(), gapInterfaceType, "call of %s through interface %s: gopherbuzz's is and as? never match a protocol, so there is nothing to dispatch on", m.Name(), recvT)
}
