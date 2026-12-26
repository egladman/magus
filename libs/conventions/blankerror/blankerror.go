package blankerror

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/egladman/magus/libs/conventions/internal/deviation"
	"github.com/egladman/magus/libs/conventions/internal/source"
	"golang.org/x/tools/go/analysis"
)

const message = "this drops an error with a blank assignment: " +
	"handle it, return it, or say why dropping it is safe in a comment on the same line"

// Options configures the analyzer returned by [New].
type Options struct {
	// Module makes each file answer to the analyzers.yaml of the nearest module
	// at or above it. Empty reads the one analyzers.yaml in the working
	// directory.
	Module string `json:"module"`

	// Hint is appended to every diagnostic: the repository's own remedy.
	Hint string `json:"hint"`
}

// New returns the analyzer configured by opts. It reports every blank-assigned
// error in the package's non-test files. A comment on the assignment's line is
// its reason. Its exits and baseline rows are the blankerror key of each
// project's analyzers.yaml, naming a function as "Name" or "Recv.Name".
func New(opts Options) (*analysis.Analyzer, error) {
	ledgers := deviation.NewLedgers("blankerror", opts.Module)
	return &analysis.Analyzer{
		Name: "blankerror",
		Doc:  "report a blank-assigned error with no reason on its line",
		Run: func(pass *analysis.Pass) (any, error) {
			return nil, run(pass, opts, ledgers)
		},
	}, nil
}

func run(pass *analysis.Pass, opts Options, ledgers *deviation.Ledgers) error {
	tally := ledgers.Tally(pass)
	for _, f := range pass.Files {
		if source.IsTest(pass, f) {
			continue
		}
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok || d.Body == nil {
				continue
			}
			var dropped []*ast.AssignStmt
			for _, as := range sitesIn(pass.Fset, f, d) {
				if dropsError(pass, as) {
					dropped = append(dropped, as)
				}
			}
			if len(dropped) == 0 {
				continue
			}
			key := source.FuncKey(d)
			kept, err := tally.Absorb(f, key, len(dropped))
			if err != nil {
				return err
			}
			text := message
			if kept > 0 {
				text = fmt.Sprintf("%s; %s holds %d and its baseline row allows %d: fix this one, since the baseline only shrinks", message, key, len(dropped), kept)
			}
			for _, as := range dropped[kept:] {
				pass.Reportf(as.Pos(), "%s", source.Hint(text, opts.Hint))
			}
		}
	}
	return tally.ReportStale(opts.Hint)
}

// sitesIn lists the reasonless blank assignments from a call in d.
func sitesIn(fset *token.FileSet, f *ast.File, d *ast.FuncDecl) []*ast.AssignStmt {
	var sites []*ast.AssignStmt
	ast.Inspect(d.Body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok && blankFromCall(as) && !hasReason(fset, f, as) {
			sites = append(sites, as)
		}
		return true
	})
	return sites
}

func isBlank(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "_"
}

func isCall(e ast.Expr) bool {
	_, ok := ast.Unparen(e).(*ast.CallExpr)
	return ok
}

func blankFromCall(as *ast.AssignStmt) bool {
	if as.Tok != token.ASSIGN {
		return false
	}
	hasBlank := false
	for _, l := range as.Lhs {
		hasBlank = hasBlank || isBlank(l)
	}
	if !hasBlank {
		return false
	}
	for _, r := range as.Rhs {
		if isCall(r) {
			return true
		}
	}
	return false
}

func hasReason(fset *token.FileSet, f *ast.File, as *ast.AssignStmt) bool {
	end := fset.Position(as.End()).Line
	for _, group := range f.Comments {
		for _, c := range group.List {
			if fset.Position(c.Pos()).Line == end && strings.TrimSpace(strings.TrimLeft(c.Text, "/*")) != "" {
				return true
			}
		}
	}
	return false
}

func dropsError(pass *analysis.Pass, as *ast.AssignStmt) bool {
	errType := types.Universe.Lookup("error").Type()
	isError := func(t types.Type) bool {
		if b, ok := t.(*types.Basic); ok && b.Kind() == types.UntypedNil {
			return false
		}
		return t != nil && types.AssignableTo(t, errType)
	}
	if len(as.Lhs) == len(as.Rhs) {
		for i, r := range as.Rhs {
			if isBlank(as.Lhs[i]) && isCall(r) && isError(pass.TypesInfo.TypeOf(r)) {
				return true
			}
		}
		return false
	}
	if len(as.Rhs) != 1 {
		return false
	}
	tuple, ok := pass.TypesInfo.TypeOf(as.Rhs[0]).(*types.Tuple)
	if !ok {
		return false
	}
	for i, l := range as.Lhs {
		if i < tuple.Len() && isBlank(l) && isError(tuple.At(i).Type()) {
			return true
		}
	}
	return false
}
