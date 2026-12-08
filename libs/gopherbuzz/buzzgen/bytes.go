package buzzgen

import (
	"go/ast"
	"go/types"
)

func bytesFamily() family {
	return family{
		name:     "bytes",
		gaps:     []Gap{gapConversion},
		methods:  binaryMethods(),
		packages: map[string]packageGap{"bytes": library("std buffer; buzzgen maps none of it yet")},
		support:  binarySupport,
	}
}

func binaryMethods() map[string]methodRule {
	return map[string]methodRule{
		"encoding/binary.bigEndian": func(f *fn, x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
			if method != "Uint16" {
				return callText{}, foreign(x.Pos(), "encoding/binary", "bigEndian."+method)
			}
			return binaryUint16(f, x, "bigEndianUint16")
		},
		"encoding/binary.littleEndian": func(f *fn, x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
			if method != "Uint16" {
				return callText{}, foreign(x.Pos(), "encoding/binary", "littleEndian."+method)
			}
			return binaryUint16(f, x, "littleEndianUint16")
		},
	}
}

func binaryUint16(f *fn, x *ast.CallExpr, name string) (callText, error) {
	v, err := f.expr(x.Args[0])
	if err != nil {
		return callText{}, err
	}
	f.u.helper("bytes")
	return callText{code: supportName + `\` + name + "(" + v + ")", rule: resultRule{Type: "int"}}, nil
}

const binarySupport = `
export fun bigEndianUint16(bytes: [int]) > int {
    return bytes[0] * 256 + bytes[1];
}

export fun littleEndianUint16(bytes: [int]) > int {
    return bytes[1] * 256 + bytes[0];
}
`

// otherConversion is a conversion no rule lowered: in practice a string to
// or from a slice of bytes or runes.
func (f *fn) otherConversion(x *ast.CallExpr, to, from types.Type) (string, error) {
	return "", refuseAt(x.Pos(), gapConversion, "%s to %s: strings and byte slices need a byte buffer type Buzz lacks", from, to)
}
