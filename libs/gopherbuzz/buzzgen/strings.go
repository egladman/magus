package buzzgen

import (
	"fmt"
	"go/ast"
)

func stringsFamily() family {
	return family{
		name: "strings",
		gaps: []Gap{stdGap("strings")},
		calls: map[string]stdRule{
			"strings.TrimPrefix": trimAffix("startsWith", true),
			"strings.TrimSuffix": trimAffix("endsWith", false),
			"strings.Compare":    compare,
		},
		methods: map[string]methodRule{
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
		// A strings.Builder is the str it builds.
		types: TypeTable{"strings.Builder": {Name: "str", Zero: "\"\""}},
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
	"strings.Contains":   {Expr: "($1.indexOf($2) != null)"},
	"strings.Index":      {Expr: "($1.indexOf($2) ?? -1)"},
	"strings.ReplaceAll": {Expr: "$1.replace($2, with: $3)"},
	"strings.Split":      {Expr: "$1.split($2).cloneMutable()"},
	"strings.Join":       {Expr: "$1.join($2)"},
	"strings.EqualFold":  {Expr: "($1.lower() == $2.lower())"},
}

func trimAffix(test string, prefix bool) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		if !pure(x.Args[0]) || !pure(x.Args[1]) {
			return callText{}, refuseAt(x.Pos(), stdGap("strings"), "trimming an operand that is not a plain name or literal: it is read twice")
		}
		args, err := f.exprs(x.Args)
		if err != nil {
			return callText{}, err
		}
		s, affix := paren(args[0]), paren(args[1])
		cut := s + ".sub(" + affix + ".len())"
		if !prefix {
			cut = s + ".sub(0, len: " + s + ".len() - " + affix + ".len())"
		}
		return callText{code: "(if (" + s + "." + test + "(" + affix + ")) " + cut + " else " + s + ")", rule: resultRule{Type: "str"}}, nil
	}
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
	f.line("final %s = %s.indexOf(%s);", at, s, sep)
	if err := f.store(lhs[0], fmt.Sprintf("if (%s != null) %s.sub(0, len: %s!) else %s", at, s, at, s), define); err != nil {
		return err
	}
	if err := f.store(lhs[1], fmt.Sprintf(`if (%s != null) %s.sub(%s! + %s.len()) else ""`, at, s, at, sep), define); err != nil {
		return err
	}
	return f.store(lhs[2], at+" != null", define)
}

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
	case "WriteString":
		return callText{code: b + " = " + b + " + " + paren(args[0]), rule: void}, nil
	case "WriteByte":
		return callText{code: b + " = " + b + ` + std\char(` + args[0] + ")", rule: void}, nil
	case "Reset":
		return callText{code: b + ` = ""`, rule: void}, nil
	case "Len":
		return callText{code: paren(b) + ".len()", rule: resultRule{Type: "int"}}, nil
	case "String":
		return callText{code: b, rule: resultRule{Type: "str"}}, nil
	}
	return callText{}, refuseAt(x.Pos(), stdGap("strings"), "strings.Builder.%s: buzzgen lowers WriteString, WriteByte, Reset, Len and String", method)
}
