package buzzgen

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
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

// stdCalls maps a Go standard-library call to Buzz. A call missing here is
// refused by foreign. It is a function because its rules lower operands,
// which reaches stdCall again: a package variable would be an
// initialization cycle.
func stdCalls() map[string]stdRule {
	str := resultRule{Type: "str"}
	boolean := resultRule{Type: "bool"}
	integer := resultRule{Type: "int"}
	method := func(name string, rule resultRule) stdRule {
		return func(f *fn, x *ast.CallExpr) (callText, error) {
			recv, err := f.expr(x.Args[0])
			if err != nil {
				return callText{}, err
			}
			args, err := f.exprs(x.Args[1:])
			if err != nil {
				return callText{}, err
			}
			return callText{code: paren(recv) + "." + name + "(" + strings.Join(args, ", ") + ")", rule: rule}, nil
		}
	}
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
				return callText{code: SupportPath + `\newError(` + text + ")", rule: resultRule{Type: "any?"}}, nil
			}
			return callText{code: SupportPath + `\wrap(` + text + ", wrapped: [" + strings.Join(wrapped, ", ") + "])", rule: resultRule{Type: "any?"}}, nil
		},
		"errors.New": func(f *fn, x *ast.CallExpr) (callText, error) {
			msg, err := f.expr(x.Args[0])
			f.u.support = true
			return callText{code: SupportPath + `\newError(` + msg + ")", rule: resultRule{Type: "any?"}}, err
		},
		"errors.Is": func(f *fn, x *ast.CallExpr) (callText, error) {
			args, err := f.exprs(x.Args)
			if err != nil {
				return callText{}, err
			}
			f.u.support = true
			return callText{code: SupportPath + `\matches(` + args[0] + ", target: " + args[1] + ")", rule: boolean}, nil
		},
		"errors.As": func(f *fn, x *ast.CallExpr) (callText, error) {
			return callText{}, refuseAt(x.Pos(), gapAddressOf, "errors.As writes its match through a pointer: Buzz has no pointer")
		},
		"strings.ToLower":    method("lower", str),
		"strings.ToUpper":    method("upper", str),
		"strings.TrimSpace":  method("trim", str),
		"strings.HasPrefix":  method("startsWith", boolean),
		"strings.HasSuffix":  method("endsWith", boolean),
		"strings.Repeat":     method("repeat", str),
		"strings.Contains":   found("indexOf", "!= null"),
		"strings.Index":      found("indexOf", "?? -1"),
		"strings.ReplaceAll": replaceAll,
		"strings.Split": func(f *fn, x *ast.CallExpr) (callText, error) {
			c, err := method("split", resultRule{Type: "mut [str]"})(f, x)
			c.code += ".cloneMutable()"
			return c, err
		},
		"strings.Join": func(f *fn, x *ast.CallExpr) (callText, error) {
			args, err := f.exprs(x.Args)
			if err != nil {
				return callText{}, err
			}
			return callText{code: paren(args[0]) + ".join(" + args[1] + ")", rule: str}, nil
		},
		"strings.EqualFold": func(f *fn, x *ast.CallExpr) (callText, error) {
			args, err := f.exprs(x.Args)
			if err != nil {
				return callText{}, err
			}
			return callText{code: "(" + paren(args[0]) + ".lower() == " + paren(args[1]) + ".lower())", rule: boolean}, nil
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
			return callText{code: SupportPath + `\atoi(` + v + ")", rule: resultRule{Type: "int", Raises: true, Zero: "0"}}, err
		},
		"strconv.ParseInt": func(f *fn, x *ast.CallExpr) (callText, error) {
			if !constIs(f.info, x.Args[1], 10) && !constIs(f.info, x.Args[1], 0) {
				return callText{}, refuseAt(x.Pos(), stdGap("strconv"), "strconv.ParseInt in a base other than 10")
			}
			v, err := f.expr(x.Args[0])
			f.u.support = true
			return callText{code: SupportPath + `\atoi(` + v + ")", rule: resultRule{Type: "int", Raises: true, Zero: "0"}}, err
		},
		"strconv.Quote": func(f *fn, x *ast.CallExpr) (callText, error) {
			return callText{}, refuseAt(x.Pos(), stdGap("strconv"), "strconv.Quote: Buzz std has no Go-style quoting function")
		},
		"slices.Contains": found("indexOf", "!= null"),
		"slices.Index":    found("indexOf", "?? -1"),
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

// found lowers a search whose Buzz form answers int?.
func found(name, tail string) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		args, err := f.exprs(x.Args)
		if err != nil {
			return callText{}, err
		}
		rule := resultRule{Type: "bool"}
		if strings.HasPrefix(tail, "??") {
			rule = resultRule{Type: "int"}
		}
		return callText{code: "(" + paren(args[0]) + "." + name + "(" + args[1] + ") " + tail + ")", rule: rule}, nil
	}
}

func replaceAll(f *fn, x *ast.CallExpr) (callText, error) {
	args, err := f.exprs(x.Args)
	if err != nil {
		return callText{}, err
	}
	return callText{code: paren(args[0]) + ".replace(" + args[1] + ", with: " + args[2] + ")", rule: resultRule{Type: "str"}}, nil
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
		return callText{code: SupportPath + `\` + name + "::<" + elem + ">(" + args[0] + ", " + label + ": " + args[1] + ")", rule: rule}, nil
	}
}

func constIs(info *types.Info, e ast.Expr, want int64) bool {
	tv := info.Types[e]
	if tv.Value == nil {
		return false
	}
	n, ok := constant.Int64Val(tv.Value)
	return ok && n == want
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
		t := f.exprType(arg)
		switch verb {
		case "%w":
			if !wrap {
				return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "%%w outside Errorf")
			}
			wrapped = append(wrapped, v)
			f.u.support = true
			v = SupportPath + `\text(` + v + ")"
		case "%s", "%v", "%d":
			switch {
			case isErrorType(t):
				f.u.support = true
				v = SupportPath + `\text(` + v + ")"
			case f.isEnum(t):
				v = paren(v) + ".value"
			case verb == "%d" && !isInteger(t):
				return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "%%d of %s", t)
			case !isString(t) && !isInteger(t) && !isBool(t):
				return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "%s of %s: Buzz prints it unlike Go", verb, t)
			}
		default:
			return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "verb %s: Buzz std has no number padding, precision or quoting", verb)
		}
		b.WriteString("{" + v + "}")
	}
	if next != len(args) {
		return "", nil, refuseAt(x.Pos(), stdGap("fmt"), "format %q has fewer verbs than operands", format)
	}
	b.WriteByte('"')
	return b.String(), wrapped, nil
}

func isInteger(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsInteger != 0
}
