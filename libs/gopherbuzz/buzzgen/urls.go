package buzzgen

import (
	"fmt"
	"go/ast"
)

func urlsFamily() family {
	return family{
		name: "urls",
		gaps: []Gap{stdGap("net/url")},
		calls: map[string]stdRule{
			"net/url.QueryEscape":   urlEscape(true),
			"net/url.PathEscape":    urlEscape(false),
			"net/url.QueryUnescape": urlUnescape(true),
			"net/url.PathUnescape":  urlUnescape(false),
		},
		packages: map[string]packageGap{
			"net/url": library("buzzgen lowers the escape and unescape functions; url.Parse and url.Values need a *url.URL type, which only magus's url host module declares, outside gopherbuzz/std"),
		},
		support: urlsSupport,
		needs:   []string{"bytes", "errors", "strconv"},
	}
}

func urlEscape(query bool) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		v, err := f.expr(x.Args[0])
		if err != nil {
			return callText{}, err
		}
		f.u.helper("urls")
		return callText{code: fmt.Sprintf(`%s\urlEscape(%s, query: %t)`, supportName, v, query), rule: resultRule{Type: "str"}}, nil
	}
}

func urlUnescape(query bool) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		v, err := f.expr(x.Args[0])
		if err != nil {
			return callText{}, err
		}
		f.u.helper("urls")
		return callText{code: fmt.Sprintf(`%s\urlUnescape(%s, query: %t)`, supportName, v, query), rule: resultRule{Type: "str", Raises: true, Zero: `""`}}, nil
	}
}

// A path segment keeps $ & + : = @. A query keeps none and turns a space
// into +, as net/url's shouldEscape does.
const urlsSupport = `
export fun urlHex(n: int) > str {
    return "0123456789ABCDEF".sub(n, len: 1);
}

export fun urlHexValue(b: int) > int {
    if (b >= 48 and b <= 57) { return b - 48; }
    if (b >= 97 and b <= 102) { return b - 87; }
    if (b >= 65 and b <= 70) { return b - 55; }
    return -1;
}

export fun urlEscape(text: str, query: bool) > str {
    var escaped = "";
    var i = 0;
    while (i < text.len()) {
        final b = text.byte(i);
        final plain = (b >= 48 and b <= 57) or (b >= 65 and b <= 90) or (b >= 97 and b <= 122) or b == 45 or b == 95 or b == 46 or b == 126;
        if (plain) {
            escaped += text.sub(i, len: 1);
        } else if (query and b == 32) {
            escaped += "+";
        } else if (!query and (b == 36 or b == 38 or b == 43 or b == 58 or b == 61 or b == 64)) {
            escaped += text.sub(i, len: 1);
        } else {
            escaped += "%" + urlHex(b >> 4) + urlHex(b & 15);
        }
        i += 1;
    }
    return escaped;
}

export fun urlUnescape(text: str, query: bool) > str !> any {
    final bytes: mut [int] = mut [];
    var i = 0;
    while (i < text.len()) {
        final b = text.byte(i);
        if (b == 37) {
            final hi = if (i + 2 < text.len()) urlHexValue(text.byte(i + 1)) else -1;
            final lo = if (i + 2 < text.len()) urlHexValue(text.byte(i + 2)) else -1;
            if (hi < 0 or lo < 0) {
                final rest = text.len() - i;
                throw newError("invalid URL escape {quote(text.sub(i, len: if (rest > 3) 3 else rest))}");
            }
            bytes.append(hi * 16 + lo);
            i += 3;
        } else if (query and b == 43) {
            bytes.append(32);
            i += 1;
        } else {
            bytes.append(b);
            i += 1;
        }
    }
    return bytesString(bytes);
}
`
