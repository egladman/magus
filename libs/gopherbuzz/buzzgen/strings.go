package buzzgen

import (
	"fmt"
	"go/ast"
	"strings"
)

func stringsFamily() family {
	return family{
		name: "strings",
		gaps: []Gap{stdGap("strings")},
		calls: map[string]stdRule{
			"strings.Index":        stringLookup(false),
			"strings.Contains":     stringLookup(true),
			"strings.TrimPrefix":   stringHelper("stringTrimPrefix", "affix", "str"),
			"strings.TrimSuffix":   stringHelper("stringTrimSuffix", "affix", "str"),
			"strings.TrimRight":    stringHelper("stringTrimRight", "cutset", "str"),
			"strings.Compare":      compare,
			"strings.NewReplacer":  newStringReplacer,
			"strings.ContainsAny":  stringHelper("stringContainsAny", "chars", "bool"),
			"strings.ContainsRune": stringHelper("stringContainsRune", "needle", "bool"),
			"strings.Fields":       stringHelper("stringFields", "", "mut [str]"),
		},
		methods: map[string]methodRule{
			"strings.Replacer": stringReplacerCall,
			"strings.Builder": func(f *fn, x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
				return f.builderCall(x, recv, method)
			},
		},
		multi: map[string]multiRule{
			"strings.Cut": func(f *fn, lhs []ast.Expr, x *ast.CallExpr, define bool) error {
				return f.cut(lhs, x, define)
			},
		},
		rewrites: stringsRewrites,
		support:  stringsSupport,
		needs:    []string{"runes"},
		// A strings.Builder is the str it builds.
		types: TypeTable{"strings.Builder": {Name: "str", Zero: "\"\""}, "strings.Replacer": {Name: "mut [str]", Zero: "mut []"}},
	}
}

// stringsRewrites are the strings calls one Buzz built-in method answers.
var stringsRewrites = CallTable{
	"strings.ToLower":    {Expr: "$1.lower()"},
	"strings.ToUpper":    {Expr: "$1.upper()"},
	"strings.TrimSpace":  {Expr: "$1.trim()"},
	"strings.HasPrefix":  {Expr: "$1.startsWith($2)"},
	"strings.HasSuffix":  {Expr: "$1.endsWith($2)"},
	"strings.Repeat":     {Expr: "$1.repeat($2)"},
	"strings.ReplaceAll": {Expr: "$1.replace($2, with: $3)"},
	"strings.Split":      {Expr: "$1.split($2).cloneMutable()"},
	"strings.Join":       {Expr: "$1.join($2)"},
	"strings.EqualFold":  {Expr: "($1.lower() == $2.lower())"},
}

func stringLookup(contains bool) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		var lookup callText
		if pure(x.Args[1]) {
			args, err := f.exprs(x.Args)
			if err != nil {
				return callText{}, err
			}
			if f.nonEmptyConst(x.Args[1]) {
				// A non-empty separator never matches at zero on empty input,
				// so indexOf alone agrees with Go.
				text := paren(args[0]) + ".indexOf(" + args[1] + ")"
				if contains {
					return callText{code: "(" + text + " != null)", rule: resultRule{Type: "bool"}}, nil
				}
				return callText{code: "(" + text + " ?? -1)", rule: resultRule{Type: "int"}}, nil
			}
			lookup.code = stringIndex(paren(args[0]), args[1])
		} else {
			// Evaluate a computed separator exactly once.
			var err error
			lookup, err = stringHelper("stringIndex", "sep", "int")(f, x)
			if err != nil {
				return callText{}, err
			}
		}
		lookup.rule.Type = "int"
		if contains {
			lookup.code = "(" + lookup.code + " >= 0)"
			lookup.rule.Type = "bool"
		}
		return lookup, nil
	}
}

// Buzz misses the empty separator on empty input. Go always finds it at zero.
func stringIndex(text, sep string) string {
	return fmt.Sprintf(`(%s.indexOf(%s) ?? (if (%s == "") 0 else -1))`, text, sep, sep)
}

// cut lowers before, after, found := strings.Cut(s, sep). Buzz returns one
// value, so the three are read off one indexOf.
func (f *fn) cut(lhs []ast.Expr, x *ast.CallExpr, define bool) error {
	args, err := f.exprs(x.Args)
	if err != nil {
		return err
	}
	// Each operand is read more than once, so anything but a plain name or
	// a literal is bound first.
	for i, arg := range x.Args {
		if !pure(arg) {
			t := f.temp("cut")
			f.line("final %s = %s;", t, args[i])
			args[i] = t
		}
	}
	s, sep := paren(args[0]), paren(args[1])
	at := f.temp("at")
	f.line("final %s = %s;", at, stringIndex(s, sep))
	if err := f.store(lhs[0], fmt.Sprintf("if (%s >= 0) %s.sub(0, len: %s) else %s", at, s, at, s), define); err != nil {
		return err
	}
	if err := f.store(lhs[1], fmt.Sprintf(`if (%s >= 0) %s.sub(%s + %s.len()) else ""`, at, s, at, sep), define); err != nil {
		return err
	}
	return f.store(lhs[2], at+" >= 0", define)
}

func newStringReplacer(f *fn, x *ast.CallExpr) (callText, error) {
	if x.Ellipsis.IsValid() || len(x.Args)%2 != 0 {
		return callText{}, refuseAt(x.Pos(), stdGap("strings"), "strings.NewReplacer requires an explicit even number of arguments")
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	return callText{code: "mut [" + strings.Join(args, ", ") + "]", rule: resultRule{Type: "mut [str]"}}, nil
}

func stringReplacerCall(f *fn, x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
	if method != "Replace" {
		return callText{}, refuseAt(x.Pos(), stdGap("strings"), "strings.Replacer.%s: buzzgen lowers Replace", method)
	}
	r, err := f.expr(recv)
	if err != nil {
		return callText{}, err
	}
	arg, err := f.expr(x.Args[0])
	if err != nil {
		return callText{}, err
	}
	f.u.helper("strings")
	return callText{code: f.u.shim + `\stringReplace(` + r + ", text: " + arg + ")", rule: resultRule{Type: "str"}}, nil
}

func stringHelper(name, label, result string) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		args, err := f.exprs(x.Args)
		if err != nil {
			return callText{}, err
		}
		f.u.helper("strings")
		code := f.u.shim + `\` + name + "(" + args[0]
		if len(args) == 2 {
			code += ", " + label + ": " + args[1]
		}
		return callText{code: code + ")", rule: resultRule{Type: result}}, nil
	}
}

const stringsSupport = `
export fun stringIndex(text: str, sep: str) > int {
    return if (sep == "") 0 else (text.indexOf(sep) ?? -1);
}

export fun stringContainsRune(text: str, needle: int) > bool {
    var at = 0;
    while (at < text.len()) {
        final packed = decodeRune(text, at: at);
        if ((packed >> 2) == needle) { return true; }
        at += (packed & 3) + 1;
    }
    return false;
}

export fun stringContainsAny(text: str, chars: str) > bool {
    var at = 0;
    while (at < chars.len()) {
        final packed = decodeRune(chars, at: at);
        if (stringContainsRune(text, needle: packed >> 2)) { return true; }
        at += (packed & 3) + 1;
    }
    return false;
}

export fun stringFields(text: str) > mut [str] {
    final fields: mut [str] = mut [];
    var at = 0;
    var start = -1;
    while (at < text.len()) {
        final packed = decodeRune(text, at: at);
        final r = packed >> 2;
        final space = (r >= 9 and r <= 13) or r == 32 or r == 133 or r == 160 or r == 5760 or (r >= 8192 and r <= 8202) or r == 8232 or r == 8233 or r == 8239 or r == 8287 or r == 12288;
        if (space) {
            if (start >= 0) {
                fields.append(text.sub(start, len: at - start));
                start = -1;
            }
        } else if (start < 0) {
            start = at;
        }
        at += (packed & 3) + 1;
    }
    if (start >= 0) { fields.append(text.sub(start)); }
    return fields;
}

export fun stringTrimPrefix(text: str, affix: str) > str {
    return if (text.startsWith(affix)) text.sub(affix.len()) else text;
}

export fun stringTrimSuffix(text: str, affix: str) > str {
    return if (text.endsWith(affix)) text.sub(0, len: text.len() - affix.len()) else text;
}

// keep is where the last rune outside the cutset ends: a cutset is a set
// of runes, not a suffix.
export fun stringTrimRight(text: str, cutset: str) > str {
    var at = 0;
    var keep = 0;
    while (at < text.len()) {
        final packed = decodeRune(text, at: at);
        final width = (packed & 3) + 1;
        if (!stringContainsRune(cutset, needle: packed >> 2)) { keep = at + width; }
        at += width;
    }
    return text.sub(0, len: keep);
}

export fun stringReplace(pairs: [str], text: str) > str {
    var result = "";
    var at = 0;
    var emptyUsed = false;
    while (at <= text.len()) {
        var matched = false;
        var i = 0;
        while (i < pairs.len()) {
            final old = pairs[i];
            if ((old.len() > 0 or !emptyUsed) and text.sub(at).startsWith(old)) {
                result += pairs[i + 1];
                matched = true;
                emptyUsed = old.len() == 0;
                at += old.len();
                break;
            }
            i += 2;
        }
        if (!matched) {
            if (at == text.len()) { break; }
            result += text.sub(at, len: 1);
            at += 1;
            emptyUsed = false;
        }
    }
    return result;
}

export fun stringRune(r: int) > str {
    return std\char(if (r < 0 or r > 1114111 or (r >= 55296 and r <= 57343)) 65533 else r);
}
`

// builderWrites are the strings.Builder methods that change the text.
var builderWrites = map[string]bool{"WriteString": true, "WriteByte": true, "WriteRune": true, "Write": true, "Reset": true, "Grow": true}

// builderCall lowers a strings.Builder method. A builder is the str it is
// building, so a write assigns the longer text back.
func (f *fn) builderCall(x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
	b, err := f.expr(recv)
	if err != nil {
		return callText{}, err
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	void := resultRule{Type: "void"}
	switch method {
	case "WriteRune", "WriteByte":
		if !pure(recv) {
			return callText{}, refuseAt(x.Pos(), stdGap("strings"), "strings.Builder.%s requires a plain builder receiver: it is read twice", method)
		}
		arg := args[0]
		if !pure(x.Args[0]) {
			arg = f.temp("arg")
			f.line("final %s: int = %s;", arg, args[0])
		}
		if method == "WriteByte" {
			f.u.helper("bytes")
			return callText{code: b + " = " + b + " + " + f.u.shim + "\\bytesString([" + arg + "])", rule: void}, nil
		}
		f.u.helper("strings")
		return callText{code: b + " = " + b + " + " + f.u.shim + "\\stringRune(" + arg + ")", rule: void}, nil
	case "WriteString":
		return callText{code: b + " = " + b + " + " + paren(args[0]), rule: void}, nil
	case "Reset":
		return callText{code: b + ` = ""`, rule: void}, nil
	case "Len":
		return callText{code: paren(b) + ".len()", rule: resultRule{Type: "int"}}, nil
	case "String":
		return callText{code: b, rule: resultRule{Type: "str"}}, nil
	}
	return callText{}, refuseAt(x.Pos(), stdGap("strings"), "strings.Builder.%s: buzzgen lowers WriteString, WriteByte, WriteRune, Reset, Len and String", method)
}
