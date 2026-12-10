package buzzgen

import (
	"go/ast"
	"go/types"
)

func bytesFamily() family {
	return family{
		name: "bytes",
		gaps: []Gap{gapConversion},
		calls: map[string]stdRule{
			"bytes.HasPrefix": byteComparison("bytesHasPrefix"),
			"bytes.Equal":     byteComparison("bytesEqual"),
		},
		methods:  binaryMethods(),
		packages: map[string]packageGap{"bytes": library("std buffer; buzzgen maps HasPrefix and Equal")},
		support:  binarySupport,
		imports:  []string{"buffer"},
	}
}

func byteComparison(name string) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		args, err := f.exprs(x.Args)
		if err != nil {
			return callText{}, err
		}
		f.u.helper("bytes")
		return callText{code: supportName + "\\" + name + "(" + args[0] + ", other: " + args[1] + ")", rule: resultRule{Type: "bool"}}, nil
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
export fun bytesHasPrefix(bytes: [int]?, other: [int]?) > bool {
    final left = bytes ?? [];
    final right = other ?? [];
    if (right.len() > left.len()) { return false; }
    for (var i = 0; i < right.len(); i += 1) {
        if (left[i] != right[i]) { return false; }
    }
    return true;
}

export fun bytesEqual(bytes: [int]?, other: [int]?) > bool {
    return (bytes ?? []).len() == (other ?? []).len() and bytesHasPrefix(bytes, other: other);
}

export fun bytesString(bytes: [int]?) > str {
    final data = bytes ?? [];
    final raw = buffer\Buffer.init(data.len());
    _ = raw.writeZ::<int>("u8", values: data);
    return raw.read(data.len());
}

export fun stringBytes(text: str) > mut [int] {
    final bytes: mut [int] = mut [];
    for (var i = 0; i < text.len(); i += 1) {
        bytes.append(text.byte(i));
    }
    return bytes;
}

export fun bigEndianUint16(bytes: [int]) > int {
    return bytes[0] * 256 + bytes[1];
}

export fun littleEndianUint16(bytes: [int]) > int {
    return bytes[1] * 256 + bytes[0];
}
`

func (f *fn) otherConversion(x *ast.CallExpr, to, from types.Type) (string, error) {
	if basic, ok := to.Underlying().(*types.Basic); ok && basic.Kind() == types.String {
		if slice, ok := from.Underlying().(*types.Slice); ok && types.Identical(slice.Elem(), types.Typ[types.Byte]) {
			value, err := f.expr(x.Args[0])
			if err != nil {
				return "", err
			}
			f.u.helper("bytes")
			return supportName + "\\bytesString(" + value + ")", nil
		}
	}
	if slice, ok := to.Underlying().(*types.Slice); ok && types.Identical(slice.Elem(), types.Typ[types.Byte]) {
		if basic, ok := from.Underlying().(*types.Basic); ok && basic.Kind() == types.String {
			value, err := f.expr(x.Args[0])
			if err != nil {
				return "", err
			}
			f.u.helper("bytes")
			return supportName + "\\stringBytes(" + value + ")", nil
		}
	}
	return "", refuseAt(x.Pos(), gapConversion, "%s to %s: strings and byte slices need a byte buffer type Buzz lacks", from, to)
}
