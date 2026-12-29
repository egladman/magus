package script

import (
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
	program    *ast.Program
}

// TestSibling finds the source paired with a test file.
// A matching explicit namespace opts in. An ordinary import of the sibling
// keeps its usual exports-only visibility, including through a relative path.
func TestSibling(path, code string) (Sibling, error) {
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

// Prepare keeps the parsed declarations for the test chunk. Inline tests belong to
// the production file's own run and must not be registered a second time.
func (s *Sibling) Prepare(sess *buzz.Session) {
	sess.SetEntryFilter("test-sibling", func(prog *ast.Program, _ buzz.ImportLookup) {
		prog.Stmts = slices.DeleteFunc(prog.Stmts, func(stmt ast.Node) bool {
			_, test := stmt.(*ast.TestDecl)
			return test
		})
		s.program = prog
	})
}

// Activate makes the source declarations visible to the test chunk.
func (s *Sibling) Activate(sess *buzz.Session) {
	sess.SetEntryFilter("", nil)
	sess.SetTestSibling(s.program)
}

// Diagnostics checks the source before its tests and names any source errors.
func (s *Sibling) Diagnostics(sess *buzz.Session, code string) []buzz.Diagnostic {
	if s.Path == "" {
		return sess.Diagnostics(code)
	}
	s.Prepare(sess)
	diags := sess.Diagnostics(s.Code)
	for i := range diags {
		if diags[i].File == "" {
			diags[i].File = s.Path
		}
	}
	s.Activate(sess)
	if !slices.ContainsFunc(diags, func(d buzz.Diagnostic) bool { return d.Severity != buzz.SeverityWarning }) {
		diags = append(diags, sess.Diagnostics(code)...)
	}
	return diags
}
