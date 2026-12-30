package script

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

// Sibling holds the source paired with a test. Its zero value means no pairing.
type Sibling struct {
	Path, Code string
}

// LoadTestSibling reads the source paired with a test file.
// A matching explicit namespace opts in. An ordinary import of the sibling
// keeps its usual exports-only visibility, including through a relative path.
func LoadTestSibling(path, code string) (Sibling, error) {
	stem, ok := strings.CutSuffix(path, "_test.buzz")
	if !ok {
		return Sibling{}, nil
	}
	test, _ := buzz.ParseEmbedded(code)
	if test == nil || len(test.Stmts) == 0 {
		return Sibling{}, nil // the normal check reports the parse error
	}
	ns, ok := test.Stmts[0].(*ast.NamespaceStmt)
	if !ok {
		return Sibling{}, nil
	}
	file := stem + ".buzz"
	abs, err := filepath.Abs(file)
	if err != nil {
		return Sibling{}, err
	}
	dirs := IncludeDirs(filepath.Dir(abs))
	for _, stmt := range test.Stmts {
		if imp, ok := stmt.(*ast.ImportStmt); ok && FindImport(strings.TrimPrefix(imp.Path, "buzz:"), "", dirs) == abs {
			return Sibling{}, nil
		}
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return Sibling{}, nil
	}
	if err != nil {
		return Sibling{}, err
	}
	src := string(data)
	if !buzz.InNamespace(src, ns.Name) {
		return Sibling{}, nil
	}
	return Sibling{Path: file, Code: src}, nil
}

// prepareSibling captures declarations for this session only. Inline tests
// belong to the production file's own run.
func prepareSibling(sess *buzz.Session) func() {
	var program *ast.Program
	sess.SetEntryFilter("test-sibling", func(prog *ast.Program, _ buzz.ImportLookup) {
		prog.Stmts = slices.DeleteFunc(prog.Stmts, func(stmt ast.Node) bool {
			_, test := stmt.(*ast.TestDecl)
			return test
		})
		program = prog
	})
	return func() {
		sess.SetEntryFilter("", nil)
		sess.SetTestSibling(program)
	}
}

// Exec runs the source and makes its declarations visible to the test chunk.
func (s Sibling) Exec(ctx context.Context, sess *buzz.Session) error {
	activate := prepareSibling(sess)
	if err := sess.Exec(ctx, s.Code); err != nil {
		sess.SetEntryFilter("", nil)
		return err
	}
	activate()
	return nil
}

// Diagnostics checks the source before its tests and names any source errors.
func (s Sibling) Diagnostics(sess *buzz.Session, code string) []buzz.Diagnostic {
	if s.Path == "" {
		return sess.Diagnostics(code)
	}
	activate := prepareSibling(sess)
	diags := sess.Diagnostics(s.Code)
	for i := range diags {
		if diags[i].File == "" {
			diags[i].File = s.Path
		}
	}
	activate()
	if !slices.ContainsFunc(diags, func(d buzz.Diagnostic) bool { return d.Severity != buzz.SeverityWarning }) {
		diags = append(diags, sess.Diagnostics(code)...)
	}
	return diags
}
