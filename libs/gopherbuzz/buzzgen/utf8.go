package buzzgen

import "go/ast"

func utf8Family() family {
	return family{
		name:     "utf8",
		packages: map[string]packageGap{"unicode/utf8": library("str has utf8Len; RuneStart checks a UTF-8 leading byte")},
		calls: map[string]stdRule{
			"unicode/utf8.FullRune": utf8FullRune,
		},
		rewrites: CallTable{
			"unicode/utf8.RuneCountInString": {Expr: "$1.utf8Len()"},
			"unicode/utf8.RuneStart":         {Expr: "(($1 & 192) != 128)"},
		},
		support: utf8Support,
	}
}

func utf8FullRune(f *fn, x *ast.CallExpr) (callText, error) {
	bytes, err := f.expr(x.Args[0])
	if err != nil {
		return callText{}, err
	}
	f.u.helper("utf8")
	return callText{code: supportName + `\utf8FullRune(` + bytes + ")", rule: resultRule{Type: "bool"}}, nil
}

const utf8Support = `
export fun utf8FullRune(bytes: [int]?) > bool {
    if (bytes == null) { return false; }
    final data = bytes!;
    final n = data.len();
    if (n == 0) { return false; }
    final first = data[0];
    if (first < 128) { return true; }
    if (first < 194 or first > 244) { return true; }
    if (first < 224) { return n >= 2; }
    if (n >= 2) {
        final second = data[1];
        if (second < 128 or second > 191) { return true; }
        if (first == 224 and second < 160) { return true; }
        if (first == 237 and second > 159) { return true; }
        if (first == 240 and second < 144) { return true; }
        if (first == 244 and second > 143) { return true; }
    }
    if (first < 240) { return n >= 3; }
    if (n >= 3 and (data[2] < 128 or data[2] > 191)) { return true; }
    return n >= 4;
}
`
