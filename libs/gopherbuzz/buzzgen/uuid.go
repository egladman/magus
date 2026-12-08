package buzzgen

import (
	"go/ast"
)

const uuidPath = "github.com/google/uuid"

func uuidFamily() family {
	return family{
		name: "uuid",
		gaps: []Gap{stdGap(uuidPath)},
		calls: map[string]stdRule{
			uuidPath + ".NewString": func(f *fn, x *ast.CallExpr) (callText, error) {
				f.u.helper("uuid")
				return callText{code: supportName + `\uuidV4()`, rule: resultRule{Type: "str"}}, nil
			},
			uuidPath + ".Parse": func(f *fn, x *ast.CallExpr) (callText, error) {
				v, err := f.expr(x.Args[0])
				if err != nil {
					return callText{}, err
				}
				f.u.helper("uuid")
				return callText{code: supportName + `\uuidParse(` + v + ")", rule: resultRule{Type: "str", Raises: true, Zero: zeroUUID}}, nil
			},
		},
		rewrites: CallTable{uuidPath + ".UUID.String": {Expr: "$0"}},
		// A UUID crosses as its canonical text.
		types: TypeTable{uuidPath + ".UUID": {Name: "str", Zero: zeroUUID}},
		packages: map[string]packageGap{
			uuidPath: library("buzzgen lowers NewString, Parse and UUID.String; the rest of google/uuid, NewV7 included, has no Buzz library"),
		},
		support: uuidSupport,
		needs:   []string{"errors", "strconv", "urls"},
	}
}

const zeroUUID = `"00000000-0000-0000-0000-000000000000"`

// uuidV4 draws from std\random, which is not a cryptographic source, where
// google/uuid reads crypto/rand.
const uuidSupport = `
export fun uuidV4() > str {
    var text = "";
    var i = 0;
    while (i < 32) {
        var digit = std\random(16);
        if (i == 12) { digit = 4; }
        if (i == 16) { digit = 8 + digit % 4; }
        text += "0123456789abcdef".sub(digit, len: 1);
        i += 1;
        if (i == 8 or i == 12 or i == 16 or i == 20) { text += "-"; }
    }
    return text;
}

// uuidParse is uuid.Parse: the canonical form, braces, a urn: prefix or
// no hyphens at all, with the errors google/uuid words the same way.
export fun uuidParse(text: str) > str !> any {
    var s = text;
    var hyphens = true;
    if (s.len() == 45) {
        if (s.sub(0, len: 9).lower() != "urn:uuid:") {
            throw newError("invalid urn prefix: {quote(s.sub(0, len: 9))}");
        }
        s = s.sub(9);
    } else if (s.len() == 38) {
        s = s.sub(1);
    } else if (s.len() == 32) {
        hyphens = false;
    } else if (s.len() != 36) {
        throw newError("invalid UUID length: {s.len()}");
    }
    if (hyphens and (s.byte(8) != 45 or s.byte(13) != 45 or s.byte(18) != 45 or s.byte(23) != 45)) {
        throw newError("invalid UUID format");
    }
    final offsets = [0, 2, 4, 6, 9, 11, 14, 16, 19, 21, 24, 26, 28, 30, 32, 34];
    var canonical = "";
    var k = 0;
    while (k < 16) {
        final at = if (hyphens) offsets[k] else k * 2;
        final hi = urlHexValue(s.byte(at));
        final lo = urlHexValue(s.byte(at + 1));
        if (hi < 0 or lo < 0) { throw newError("invalid UUID format"); }
        canonical += "0123456789abcdef".sub(hi, len: 1) + "0123456789abcdef".sub(lo, len: 1);
        k += 1;
        if (k == 4 or k == 6 or k == 8 or k == 10) { canonical += "-"; }
    }
    return canonical;
}
`
