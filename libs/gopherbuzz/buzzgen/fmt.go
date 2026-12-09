package buzzgen

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"strconv"
	"strings"
)

func fmtFamily() family {
	return family{
		name:    "fmt",
		gaps:    []Gap{stdGap("fmt"), gapExpression},
		calls:   fmtCalls(),
		support: fmtSupport,
		needs:   []string{"errors", "strconv"},
	}
}

func fmtCalls() map[string]stdRule {
	str := resultRule{Type: "str"}
	return map[string]stdRule{
		"fmt.Sprintf": func(f *fn, x *ast.CallExpr) (callText, error) {
			text, _, err := f.format(x, false)
			return callText{code: text, rule: str}, err
		},
		"fmt.Errorf": func(f *fn, x *ast.CallExpr) (callText, error) {
			text, wrapped, err := f.format(x, true)
			if err != nil {
				return callText{}, err
			}
			f.u.helper("fmt")
			if len(wrapped) == 0 {
				return callText{code: supportName + `\newError(` + text + ")", rule: resultRule{Type: "any?"}}, nil
			}
			return callText{code: supportName + `\wrap(` + text + ", wrapped: [" + strings.Join(wrapped, ", ") + "])", rule: resultRule{Type: "any?"}}, nil
		},
	}
}

// printStmt lowers the print and println builtins.
func (f *fn) printStmt(x *ast.CallExpr, name string) (string, error) {
	return "", refuseAt(x.Pos(), gapExpression, "builtin %s as a statement", name)
}

// format lowers a Sprintf or Errorf call to an interpolated string. With
// wrap, each %w operand is returned so the error carries it in its chain.
func (f *fn) format(x *ast.CallExpr, wrap bool) (string, []string, error) {
	pkgFn := "fmt.Sprintf"
	if wrap {
		pkgFn = "fmt.Errorf"
	}
	tv := f.info.Types[x.Args[0]]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "%s with a format that is not a constant", pkgFn)
	}
	format := constant.StringVal(tv.Value)
	args := x.Args[1:]
	var b strings.Builder
	var wrapped []string
	b.WriteByte('"')
	next := 0
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c != '%' {
			lit := quote(string(c))
			b.WriteString(lit[1 : len(lit)-1])
			continue
		}
		j := i + 1
		for j < len(format) && strings.IndexByte("+-# 0123456789.*[]", format[j]) >= 0 {
			j++
		}
		if j >= len(format) {
			return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "format %q ends inside a verb", format)
		}
		verb := format[i : j+1]
		i = j
		if verb == "%%" {
			b.WriteByte('%')
			continue
		}
		if next >= len(args) {
			return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "format %q has more verbs than operands", format)
		}
		arg := args[next]
		next++
		v, err := f.expr(arg)
		if err != nil {
			return "", nil, err
		}
		switch verb {
		case "%w":
			if !wrap {
				return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "%%w outside Errorf")
			}
			wrapped = append(wrapped, v)
			f.u.helper("fmt")
			v = supportName + `\text(` + v + ")"
		default:
			if v, err = f.printed(x, arg, v, verb); err != nil {
				return "", nil, err
			}
		}
		b.WriteString("{" + v + "}")
	}
	if next != len(args) {
		return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "format %q has fewer verbs than operands", format)
	}
	b.WriteByte('"')
	return b.String(), wrapped, nil
}

// printed lowers one operand of a format verb other than %w. v is the
// operand as already lowered.
func (f *fn) printed(x *ast.CallExpr, arg ast.Expr, v, verb string) (string, error) {
	t := f.exprType(arg)
	kind, spec := verb[len(verb)-1], verb[1:len(verb)-1]
	if kind == 'f' {
		return f.fixed(x, t, v, verb, spec)
	}
	if strings.IndexByte("svdq", kind) < 0 {
		return "", refuseAt(x.Pos(), stdGap("fmt"), "verb %s: buzzgen lowers %%s, %%v, %%d, %%q, %%f and %%w", verb)
	}
	text := isString(t)
	switch m := stringer(t); {
	case isErrorType(t):
		f.u.helper("fmt")
		v, text = supportName+`\text(`+v+")", true
	case kind != 'd' && m != nil:
		// fmt calls String for every verb that prints text.
		c, err := f.callMethod(&ast.CallExpr{Fun: &ast.SelectorExpr{X: arg, Sel: ast.NewIdent("String")}}, arg, m, t)
		if err != nil {
			return "", err
		}
		v, text = c.code, true
	case f.isEnum(t):
		v, text = paren(v)+".value", true
	case kind == 'd' && !isInteger(t):
		return "", refuseAt(x.Pos(), stdGap("fmt"), "%%d of %s", t)
	case !isString(t) && !isInteger(t) && !isBool(t):
		return "", refuseAt(x.Pos(), stdGap("fmt"), "%s of %s: Buzz prints it unlike Go", verb, t)
	}
	if kind == 'q' {
		if !text {
			return "", refuseAt(x.Pos(), stdGap("fmt"), "%%q of %s: buzzgen quotes text only", t)
		}
		f.u.helper("fmt")
		v = supportName + `\quote(` + v + ")"
	}
	if spec == "" {
		return v, nil
	}
	left, zero := strings.HasPrefix(spec, "-"), strings.HasPrefix(spec, "0")
	width, err := strconv.Atoi(strings.TrimLeft(spec, "-0"))
	if err != nil || strings.Count(spec, "-") > 1 {
		return "", refuseAt(x.Pos(), stdGap("fmt"), "verb %s: buzzgen lowers a width and the - and 0 flags, no precision or other flag", verb)
	}
	f.u.helper("fmt")
	return fmt.Sprintf(`%s\pad("{%s}", width: %d, zero: %t, left: %t)`, supportName, v, width, zero && !left, left), nil
}

// fixed lowers %f of a float: a width, the `-` and `0` flags and a precision.
// Go rounds the exact binary value, so the support function expands it.
func (f *fn) fixed(x *ast.CallExpr, t types.Type, v, verb, spec string) (string, error) {
	if b, ok := t.Underlying().(*types.Basic); !ok || b.Info()&types.IsFloat == 0 {
		return "", refuseAt(x.Pos(), stdGap("fmt"), "%s of %s: buzzgen formats floats only", verb, t)
	}
	flags, prec, hasPrec := strings.Cut(spec, ".")
	digits := 6
	if hasPrec {
		digits = 0
		if prec != "" {
			n, err := strconv.Atoi(prec)
			if err != nil || n < 0 || strings.TrimLeft(prec, "0123456789") != "" {
				return "", refuseAt(x.Pos(), stdGap("fmt"), "verb %s: buzzgen lowers a precision of digits only", verb)
			}
			digits = n
		}
	}
	left, zero := strings.HasPrefix(flags, "-"), strings.HasPrefix(flags, "0")
	width := 0
	if rest := strings.TrimLeft(flags, "-0"); rest != "" {
		n, err := strconv.Atoi(rest)
		if err != nil || n < 0 || strings.TrimLeft(rest, "0123456789") != "" {
			return "", refuseAt(x.Pos(), stdGap("fmt"), "verb %s: buzzgen lowers a width and the - and 0 flags, no other flag", verb)
		}
		width = n
	}
	if strings.Count(flags, "-") > 1 {
		return "", refuseAt(x.Pos(), stdGap("fmt"), "verb %s: buzzgen lowers a width and the - and 0 flags, no other flag", verb)
	}
	f.u.helper("fmt")
	text := fmt.Sprintf(`%s\fixed(%s, digits: %d)`, supportName, v, digits)
	if width == 0 {
		return text, nil
	}
	return fmt.Sprintf(`%s\pad("{%s}", width: %d, zero: %t, left: %t)`, supportName, text, width, zero && !left, left), nil
}

// stringer returns t's String method when fmt would call it.
func stringer(t types.Type) *types.Func {
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "String")
	m, ok := obj.(*types.Func)
	if !ok {
		return nil
	}
	sig := m.Signature()
	if sig.Params().Len() != 0 || sig.Results().Len() != 1 || !isString(sig.Results().At(0).Type()) {
		return nil
	}
	// fmt holds a copy, so a pointer method is out of its reach.
	_, ptrRecv := sig.Recv().Type().(*types.Pointer)
	if _, ptr := types.Unalias(t).(*types.Pointer); ptrRecv && !ptr {
		return nil
	}
	return m
}

const fmtSupport = `
// fixed is %.{digits}f. The exact decimal expansion of the fraction is
// built from its binary digits, so a tie rounds to even only when the
// value is exactly halfway, as Go does. Below 2^47 the whole part is a
// Buzz int; past it the program stops.
export fun fixed(x: double, digits: int) > str {
    if (x != x) { return "NaN"; }
    if (x - x != 0.0) { return if (x > 0.0) "+Inf" else "-Inf"; }
    final negative = x < 0.0;
    final magnitude = if (negative) 0.0 - x else x;
    if (magnitude >= 140737488355328.0) {
        std\panic("fmt: %f of a value past 2^47 is not lowered");
    }
    final whole = std\toInt(magnitude);
    var rest = magnitude - std\toDouble(whole);
    final bits: mut [int] = mut [];
    while (rest > 0.0 and bits.len() < 1100) {
        rest = rest * 2.0;
        if (rest >= 1.0) {
            bits.append(1);
            rest = rest - 1.0;
        } else {
            bits.append(0);
        }
    }
    final frac: mut [int] = mut [];
    var b = bits.len();
    while (b > 0) {
        b -= 1;
        var rem = bits[b];
        var j = 0;
        while (j < frac.len()) {
            final cur = rem * 10 + frac[j];
            frac[j] = cur >> 1;
            rem = cur & 1;
            j += 1;
        }
        if (rem > 0) { frac.append(5); }
    }
    while (frac.len() <= digits) { frac.append(0); }
    var up = false;
    final next = frac[digits];
    if (next > 5) {
        up = true;
    } else if (next == 5) {
        var tail = false;
        var k = digits + 1;
        while (k < frac.len()) {
            if (frac[k] != 0) { tail = true; }
            k += 1;
        }
        final last = if (digits > 0) frac[digits - 1] else whole % 10;
        up = tail or last % 2 == 1;
    }
    var intPart = whole;
    final kept: mut [int] = mut [];
    var m = 0;
    while (m < digits) {
        kept.append(frac[m]);
        m += 1;
    }
    if (up) {
        var pos = digits;
        var carry = true;
        while (carry and pos > 0) {
            pos -= 1;
            if (kept[pos] == 9) {
                kept[pos] = 0;
            } else {
                kept[pos] = kept[pos] + 1;
                carry = false;
            }
        }
        if (carry) { intPart += 1; }
    }
    var text = "{intPart}";
    if (digits > 0) {
        text += ".";
        foreach (d in kept) { text += "{d}"; }
    }
    return if (negative) "-" + text else text;
}

// pad is a format verb's width: spaces on the left, or on the right with
// left, or zeros after the sign with zero.
export fun pad(text: str, width: int, zero: bool, left: bool) > str {
    final missing = width - text.utf8Len();
    if (missing <= 0) {
        return text;
    }
    if (left) {
        return text + " ".repeat(missing);
    }
    if (zero) {
        if (text.startsWith("-")) {
            return "-" + "0".repeat(missing) + text.sub(1);
        }
        return "0".repeat(missing) + text;
    }
    return " ".repeat(missing) + text;
}
`
