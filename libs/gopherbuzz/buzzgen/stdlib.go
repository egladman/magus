package buzzgen

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

// missingLibrary names the Go packages whose calls need a Buzz library that
// does not exist yet, and what that library would hold.
var missingLibrary = map[string]string{
	"time":          "no time module: no instant, duration arithmetic, zone or formatting",
	"log/slog":      "no structured log",
	"net/http":      "no HTTP server; magus hosts a client module outside gopherbuzz/std",
	"database/sql":  "no SQL driver reachable from Buzz",
	"net/url":       "magus hosts a url module outside gopherbuzz/std",
	"io":            "std io has files and stdio, no Reader or Writer to pass around",
	"io/fs":         "std io has files and stdio, no file system interface",
	"net":           "no sockets or interface addresses",
	"net/netip":     "no address type",
	"encoding/json": "std serialize decodes to Boxed; nothing decodes into a declared object by field tags",
	"encoding/csv":  "no csv writer in gopherbuzz/std",
	"image":         "no image decoding or drawing",
	"image/jpeg":    "no image decoding or drawing",
	"image/draw":    "no image decoding or drawing",
	"unicode/utf8":  "str has utf8Len, no rune iteration",
	"crypto/rand":   "no cryptographic random source",
	"bufio":         "no buffered reader or writer",
	"os":            "std os and fs cover files and the environment; buzzgen maps none of it yet",
	"path/filepath": "std fs joins and splits paths; buzzgen maps none of it yet",
	"bytes":         "std buffer; buzzgen maps none of it yet",
	"regexp":        "no regular expressions in gopherbuzz/std",
	"math":          "std math; buzzgen maps none of it yet",
}

// missingLanguage names the Go packages whose calls need the Buzz language
// itself to change.
var missingLanguage = map[string]string{
	"sync":        "Buzz is single-threaded, so a lock guarding against a goroutine has nothing to lower to",
	"sync/atomic": "Buzz is single-threaded and has no atomic",
	"context":     "no cancellation or deadline; a context only passed along could be dropped",
	"runtime":     "no runtime introspection",
	"unsafe":      "no pointer",
	"reflect":     "no reflection over declared types",
	"os/signal":   "no signal delivery",
}

// foreign refuses a use of a package buzzgen does not lower.
func foreign(pos token.Pos, pkg, name string) error {
	if why, ok := missingLanguage[pkg]; ok {
		return refuseAt(pos, languageGap(pkg), "%s.%s: %s", pkg, name, why)
	}
	if why, ok := missingLibrary[pkg]; ok {
		return refuseAt(pos, libraryGap(pkg), "%s.%s: %s", pkg, name, why)
	}
	if first, _, _ := strings.Cut(pkg, "/"); strings.Contains(first, ".") {
		return refuseAt(pos, libraryGap(pkg), "%s.%s: %s is not lowered and has no Buzz library", pkg, name, pkg)
	}
	return refuseAt(pos, stdGap(pkg), "%s.%s: buzzgen has no rule for this call yet", pkg, name)
}

type stdRule func(f *fn, x *ast.CallExpr) (callText, error)

// stdCalls holds the standard-library calls a Registry's Call cannot
// rewrite: a format string, an error value, an operand read twice. It is a
// function because its rules lower operands, which reaches stdCall again.
func stdCalls() map[string]stdRule {
	str := resultRule{Type: "str"}
	boolean := resultRule{Type: "bool"}
	integer := resultRule{Type: "int"}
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
			f.u.support = true
			if len(wrapped) == 0 {
				return callText{code: supportName + `\newError(` + text + ")", rule: resultRule{Type: "any?"}}, nil
			}
			return callText{code: supportName + `\wrap(` + text + ", wrapped: [" + strings.Join(wrapped, ", ") + "])", rule: resultRule{Type: "any?"}}, nil
		},
		"errors.New": func(f *fn, x *ast.CallExpr) (callText, error) {
			msg, err := f.expr(x.Args[0])
			f.u.support = true
			return callText{code: supportName + `\newError(` + msg + ")", rule: resultRule{Type: "any?"}}, err
		},
		"errors.Is": func(f *fn, x *ast.CallExpr) (callText, error) {
			args, err := f.exprs(x.Args)
			if err != nil {
				return callText{}, err
			}
			f.u.support = true
			return callText{code: supportName + `\matches(` + args[0] + ", target: " + args[1] + ")", rule: boolean}, nil
		},
		"errors.As": func(f *fn, x *ast.CallExpr) (callText, error) {
			return callText{}, refuseAt(x.Pos(), gapAddressOf, "errors.As writes its match through a pointer: Buzz has no pointer")
		},
		"strings.TrimPrefix": trimAffix("startsWith", true),
		"strings.TrimSuffix": trimAffix("endsWith", false),
		"strings.Compare":    compare,
		"cmp.Compare":        compare,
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
			f.u.support = true
			return callText{code: supportName + `\atoi(` + v + ")", rule: resultRule{Type: "int", Raises: true, Zero: "0"}}, err
		},
		"strconv.ParseInt": func(f *fn, x *ast.CallExpr) (callText, error) {
			if !constIs(f.info, x.Args[1], 10) && !constIs(f.info, x.Args[1], 0) {
				return callText{}, refuseAt(x.Pos(), stdGap("strconv"), "strconv.ParseInt in a base other than 10")
			}
			v, err := f.expr(x.Args[0])
			f.u.support = true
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
			f.u.support = true
			return callText{code: fmt.Sprintf(`%s\parseUint(%s, limit: %d)`, supportName, v, limit), rule: resultRule{Type: "int", Raises: true, Zero: "0"}}, err
		},
		"strconv.Quote": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			f.u.support = true
			return callText{code: supportName + `\quote(` + v + ")", rule: str}, err
		},
		"slices.Clone": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			bt, terr := f.buzzType(f.exprType(x))
			if terr != nil {
				return callText{}, terr
			}
			return callText{code: paren(v) + ".cloneMutable()", rule: resultRule{Type: bt.Name}}, err
		},
		"slices.Sort": func(f *fn, x *ast.CallExpr) (callText, error) {
			v, err := f.expr(x.Args[0])
			if err != nil {
				return callText{}, err
			}
			elem, err := f.elemType(x.Args[0])
			if err != nil {
				return callText{}, err
			}
			return callText{code: paren(v) + ".sort(fun (a: " + elem + ", b: " + elem + ") > bool => a < b)", rule: resultRule{Type: "void"}}, nil
		},
		"slices.SortFunc":     helper("sortFunc", "compare", resultRule{Type: "void"}),
		"slices.ContainsFunc": helper("containsFunc", "predicate", boolean),
		"slices.IndexFunc":    helper("indexFunc", "predicate", integer),
	}
}

func (f *fn) exprs(list []ast.Expr) ([]string, error) {
	out := make([]string, len(list))
	for i, e := range list {
		v, err := f.expr(e)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (f *fn) elemType(list ast.Expr) (string, error) {
	s, ok := f.exprType(list).Underlying().(*types.Slice)
	if !ok {
		return "", refuseAt(list.Pos(), gapExpression, "%s is not a slice", f.exprType(list))
	}
	bt, err := f.buzzType(s.Elem())
	return bt.Name, err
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

func compare(f *fn, x *ast.CallExpr) (callText, error) {
	if !pure(x.Args[0]) || !pure(x.Args[1]) {
		return callText{}, refuseAt(x.Pos(), stdGap("cmp"), "comparing operands that are not plain names or literals: each is read twice")
	}
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	a, b := args[0], args[1]
	return callText{code: "(if (" + a + " < " + b + ") -1 else if (" + a + " > " + b + ") 1 else 0)", rule: resultRule{Type: "int"}}, nil
}

// helper lowers a slices call to a generic function the support module
// declares, instantiated at the slice's element type.
func helper(name, label string, rule resultRule) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		elem, err := f.elemType(x.Args[0])
		if err != nil {
			return callText{}, err
		}
		args, err := f.exprs(x.Args)
		if err != nil {
			return callText{}, err
		}
		f.u.support = true
		return callText{code: supportName + `\` + name + "::<" + elem + ">(" + args[0] + ", " + label + ": " + args[1] + ")", rule: rule}, nil
	}
}

func constIs(info *types.Info, e ast.Expr, want int64) bool {
	n, ok := constInt(info, e)
	return ok && n == want
}

func constInt(info *types.Info, e ast.Expr) (int64, bool) {
	tv := info.Types[e]
	if tv.Value == nil {
		return 0, false
	}
	return constant.Int64Val(tv.Value)
}

func (f *fn) stdCall(pkg, name string, x *ast.CallExpr) (callText, error) {
	rule, ok := stdCalls()[pkg+"."+name]
	if !ok {
		return callText{}, foreign(x.Pos(), pkg, name)
	}
	return rule(f, x)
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
			f.u.support = true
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
	if strings.IndexByte("svdq", kind) < 0 {
		return "", refuseAt(x.Pos(), stdGap("fmt"), "verb %s: buzzgen lowers %%s, %%v, %%d, %%q and %%w", verb)
	}
	text := isString(t)
	switch m := stringer(t); {
	case isErrorType(t):
		f.u.support = true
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
		f.u.support = true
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
	f.u.support = true
	return fmt.Sprintf(`%s\pad("{%s}", width: %d, zero: %t, left: %t)`, supportName, v, width, zero && !left, left), nil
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

func isInteger(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}
