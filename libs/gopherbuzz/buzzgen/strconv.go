package buzzgen

import (
	"fmt"
	"go/ast"
)

func strconvFamily() family {
	return family{
		name:    "strconv",
		gaps:    []Gap{stdGap("strconv")},
		calls:   strconvCalls(),
		support: strconvSupport,
		needs:   []string{"errors"},
	}
}

func strconvCalls() map[string]stdRule {
	str := resultRule{Type: "str"}
	return map[string]stdRule{
		"strconv.Itoa": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			return callText{code: `"{` + v + `}"`, rule: str}, err
		},
		"strconv.FormatBool": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			return callText{code: `"{` + v + `}"`, rule: str}, err
		},
		"strconv.FormatInt": func(f *fn, x *ast.CallExpr) (callText, error) {
			if !constIs(f.info, x.Args[1], 10) {
				return callText{}, refuseAt(x.Pos(), stdGap("strconv"), "strconv.FormatInt in a base other than 10: Buzz formats decimal only")
			}
			v, err := f.expr(x.Args[0])
			return callText{code: `"{` + v + `}"`, rule: str}, err
		},
		"strconv.Atoi": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			f.u.helper("strconv")
			return callText{code: supportName + `\atoi(` + v + ")", rule: resultRule{Type: "int", Raises: true, Zero: "0"}}, err
		},
		"strconv.ParseInt": func(f *fn, x *ast.CallExpr) (callText, error) {
			if !constIs(f.info, x.Args[1], 10) && !constIs(f.info, x.Args[1], 0) {
				return callText{}, refuseAt(x.Pos(), stdGap("strconv"), "strconv.ParseInt in a base other than 10")
			}
			v, err := f.expr(x.Args[0])
			f.u.helper("strconv")
			return callText{code: supportName + `\atoi(` + v + ")", rule: resultRule{Type: "int", Raises: true, Zero: "0"}}, err
		},
		"strconv.ParseUint": func(f *fn, x *ast.CallExpr) (callText, error) {
			bits, ok := constInt(f.info, x.Args[2])
			if !constIs(f.info, x.Args[1], 10) || !ok || bits < 1 || bits > 48 {
				return callText{}, refuseAt(x.Pos(), stdGap("strconv"), "strconv.ParseUint outside base 10 and a constant size of 1 to 48 bits: a Buzz int holds 48")
			}
			// A Buzz int is signed, so the top bit of a 48-bit size is out
			// of range here where Go would take it.
			limit := min(int64(1)<<bits-1, int64(1)<<47-1)
			v, err := f.expr(x.Args[0])
			f.u.helper("strconv")
			return callText{code: fmt.Sprintf(`%s\parseUint(%s, limit: %d)`, supportName, v, limit), rule: resultRule{Type: "int", Raises: true, Zero: "0"}}, err
		},
		"strconv.Quote": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			f.u.helper("strconv")
			return callText{code: supportName + `\quote(` + v + ")", rule: str}, err
		},
	}
}

const strconvSupport = `
export fun atoi(text: str) > int !> any {
    if (std\parseInt(text) -> n) {
        return n;
    }
    throw newError("strconv.Atoi: parsing \"{text}\": invalid syntax");
}

// parseUint is strconv.ParseUint in base 10: digits only, at most limit.
export fun parseUint(text: str, limit: int) > int !> any {
    var digits = text.len() > 0;
    var i = 0;
    while (digits and i < text.len()) {
        final b = text.byte(i);
        digits = b >= 48 and b <= 57;
        i = i + 1;
    }
    if (!digits) {
        throw newError("strconv.ParseUint: parsing \"{text}\": invalid syntax");
    }
    if (std\parseInt(text) -> n) {
        if (n <= limit) {
            return n;
        }
    }
    throw newError("strconv.ParseUint: parsing \"{text}\": value out of range");
}

// quote is strconv.Quote for text with no control character other than a
// newline, a tab or a carriage return.
export fun quote(text: str) > str {
    var quoted = "\"";
    var i = 0;
    while (i < text.len()) {
        final ch = text.sub(i, len: 1);
        if (ch == "\"") {
            quoted = quoted + "\\\"";
        } else if (ch == "\\") {
            quoted = quoted + "\\\\";
        } else if (ch == "\n") {
            quoted = quoted + "\\n";
        } else if (ch == "\t") {
            quoted = quoted + "\\t";
        } else if (ch == "\r") {
            quoted = quoted + "\\r";
        } else {
            quoted = quoted + ch;
        }
        i = i + 1;
    }
    return quoted + "\"";
}
`
