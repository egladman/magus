package buzzgen

import (
	"go/ast"
	"go/types"
)

func bytesFamily() family {
	return family{
		name:     "bytes",
		gaps:     []Gap{gapConversion},
		packages: map[string]packageGap{"bytes": library("std buffer; buzzgen maps none of it yet")},
	}
}

// otherConversion is a conversion no rule lowered: in practice a string to
// or from a slice of bytes or runes.
func (f *fn) otherConversion(x *ast.CallExpr, to, from types.Type) (string, error) {
	return "", refuseAt(x.Pos(), gapConversion, "%s to %s: strings and byte slices need a byte buffer type Buzz lacks", from, to)
}
