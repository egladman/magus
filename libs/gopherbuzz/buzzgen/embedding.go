package buzzgen

import (
	"go/ast"
	"go/types"
)

func embeddingFamily() family {
	return family{name: "embedding", gaps: []Gap{gapEmbedded}}
}

func (f *fn) embeddedInLiteral(elt ast.Expr) (string, error) {
	return "", refuseAt(elt.Pos(), gapEmbedded, "a literal setting an embedded field: the object inlines its fields")
}

func embeddedPointer(v *types.Var) error {
	return refusef(gapEmbedded, "field %s: an embedded pointer may be nil, which an inlined field cannot say", v.Name())
}

func embeddedNonStruct(v *types.Var) error {
	return refusef(gapEmbedded, "field %s: an embedded %s is not a struct, so it has no fields to inline", v.Name(), v.Type())
}
