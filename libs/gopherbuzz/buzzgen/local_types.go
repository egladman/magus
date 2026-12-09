package buzzgen

import (
	"go/ast"
	"go/types"
)

func localTypesFamily() family {
	return family{name: "local_types", gaps: []Gap{gapStatement, gapSignature}}
}

func (f *fn) localType(s *ast.DeclStmt) error {
	return refuseAt(s.Pos(), gapStatement, "type declared inside a function: Buzz declares objects at the top level only")
}

func (f *fn) anonStructLit(x *ast.CompositeLit) (string, error) {
	return "", refuseAt(x.Pos(), gapSignature, "anonymous struct literal: Buzz has no structural object type")
}

func anonStructType(t *types.Struct, _ TypeOptions) (BuzzType, error) {
	return BuzzType{}, refusef(gapSignature, "anonymous struct %s: Buzz has no structural object type", t)
}
