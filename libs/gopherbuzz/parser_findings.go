package buzz

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/token"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// syntaxFinding is a broken rule whose program still parses.
type syntaxFinding struct {
	typeError
	// arg is the unlabeled argument, which only the checker can match to a parameter.
	arg ast.Node
	n   int
}

func unlabeledArg(arg ast.Node, n int) syntaxFinding {
	pos := ast.NodePos(arg)
	return syntaxFinding{
		typeError: typeError{Line: pos.Line, Col: pos.Col, Code: UnlabeledArgument, Msg: unlabeledMessage(n, "")},
		arg:       arg, n: n,
	}
}

func unlabeledMessage(n int, name string) string {
	if name == "" {
		return fmt.Sprintf("argument %d must be labeled: write its parameter name before it, as in `name: value`", n)
	}
	return fmt.Sprintf("argument %d must be labeled: write `%s:` before it", n, name)
}

// reservedName reports t used as a name. A name right after a type word is the
// C order, so the fix is to swap the two.
func reservedName(t, next token.Token) syntaxFinding {
	word := t.Val
	if word == "" {
		word = t.Kind.Word()
	}
	msg := fmt.Sprintf("%q is a reserved word and cannot be used as a name", word)
	instead := reservedIdents[word]
	switch {
	case next.Kind == token.Ident:
		msg += fmt.Sprintf(": a name comes before its type, as in `%s: %s`", next.Val, word)
	case instead != "":
		msg += fmt.Sprintf(": rename it, for example `%s`", instead)
	default:
		msg += fmt.Sprintf(": rename it, for example `%sValue`", word)
	}
	return syntaxFinding{typeError: typeError{Line: t.Line, Col: t.Col, Code: ReservedName, Msg: msg}}
}

// syntaxErrors is a program that broke rules the parser read past, and the failure
// that then stopped the check, if one did. It reads as its first finding.
type syntaxErrors struct {
	found []typeError
	then  error
}

func (e *syntaxErrors) Error() string { return e.found[0].Error() }

func (e *syntaxErrors) Unwrap() []error {
	if e.then == nil {
		return []error{e.found[0]}
	}
	return []error{e.found[0], e.then}
}

// failure is what a parse that ended with err reports: err, the findings, or nil.
func (p *parser) failure(err error) error {
	for _, f := range p.findings {
		if f.Code == ReservedName {
			// The word keeps its own meaning further on, so a later error may be its echo.
			return joinFindings(p.findings, nil)
		}
	}
	return joinFindings(p.findings, err)
}

func joinFindings(findings []syntaxFinding, then error) error {
	if len(findings) == 0 {
		return then
	}
	if more, ok := then.(*syntaxErrors); ok {
		return &syntaxErrors{found: mergeFindings(findings, more.found), then: more.then}
	}
	return &syntaxErrors{found: mergeFindings(findings, nil), then: then}
}

// mergeFindings puts findings among errs in source order, and drops an error at a
// finding's own position.
func mergeFindings(findings []syntaxFinding, errs []typeError) []typeError {
	if len(findings) == 0 {
		return errs
	}
	merged := make([]typeError, 0, len(findings)+len(errs))
	at := make(map[ast.Pos]bool, len(findings))
	for _, f := range findings {
		merged = append(merged, f.typeError)
		at[ast.Pos{Line: f.Line, Col: f.Col}] = true
	}
	for _, e := range errs {
		if !at[ast.Pos{Line: e.Line, Col: e.Col}] {
			merged = append(merged, e)
		}
	}
	slices.SortStableFunc(merged, func(a, b typeError) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Col, b.Col))
	})
	return merged
}

// syntaxDiagnostics is every diagnostic in err, a failure before type-checking.
func syntaxDiagnostics(err error) []Diagnostic {
	var se *syntaxErrors
	if !errors.As(err, &se) {
		return []Diagnostic{parseDiagnostic(err)}
	}
	out := make([]Diagnostic, 0, len(se.found)+1)
	for _, e := range se.found {
		out = append(out, e.diagnostic())
	}
	if se.then != nil {
		out = append(out, syntaxDiagnostics(se.then)...)
	}
	return out
}

func (e typeError) diagnostic() Diagnostic {
	return Diagnostic{Line: e.Line, Col: e.Col, Code: e.Code, Msg: e.Msg, Severity: e.Severity}
}

// unlabeledArgs is the unlabeled arguments in findings, for the checker to name.
func unlabeledArgs(findings []syntaxFinding) map[ast.Node]string {
	var args map[ast.Node]string
	for _, f := range findings {
		if f.arg == nil {
			continue
		}
		if args == nil {
			args = map[ast.Node]string{}
		}
		args[f.arg] = ""
	}
	return args
}

// nameFindings completes each label finding whose parameter the checker named.
func nameFindings(findings []syntaxFinding, names map[ast.Node]string) {
	for i, f := range findings {
		if name := names[f.arg]; f.arg != nil && name != "" {
			findings[i].Msg = unlabeledMessage(f.n, name)
		}
	}
}

// builtinParamNames are the labels a builtin method's later arguments take.
// Upstream declares them in src/builtin; the VM reads the arguments by position.
var builtinParamNames = map[string][]string{
	"sub": {"start", "len"}, "replace": {"needle", "with"},
	"insert": {"index", "value"}, "reduce": {"callback", "initial"},
}

// nameUnlabeled records the parameter each unlabeled argument of v fills. It also
// labels it, so the call is then judged as if fixed.
func (c *checker) nameUnlabeled(v *ast.CallExpr, ft *types.FuncType) {
	if len(c.unlabeled) == 0 {
		return
	}
	var names []string
	variadic := false
	if ft != nil {
		names, variadic = ft.ParamNames, ft.Variadic
	} else if m, ok := v.Callee.(*ast.MemberExpr); ok && c.builtinRecv[m] != nil {
		names = builtinParamNames[m.Name]
	}
	for i, arg := range v.Args {
		if name, missing := c.unlabeled[arg]; !missing || name != "" {
			continue
		}
		at := i
		if variadic {
			at = min(i, len(names)-1)
		}
		if at < 0 || at >= len(names) {
			continue
		}
		c.unlabeled[arg] = names[at]
		if i < len(v.ArgNames) && v.ArgNames[i] == "" {
			v.ArgNames[i] = names[at]
		}
	}
}
