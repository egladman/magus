package interp

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

type scriptSibling struct {
	path, code string
	program    *ast.Program
}

// A matching explicit namespace opts in. An ordinary import of the sibling
// keeps its usual exports-only visibility, including through a relative path.
func testSibling(path, code string) (scriptSibling, error) {
	stem, ok := strings.CutSuffix(path, "_test.buzz")
	if !ok {
		return scriptSibling{}, nil
	}
	test, _ := buzz.ParseEmbedded(code)
	if test == nil || len(test.Stmts) == 0 {
		return scriptSibling{}, nil // the normal check reports the parse error
	}
	ns, ok := test.Stmts[0].(*ast.NamespaceStmt)
	if !ok {
		return scriptSibling{}, nil
	}
	file := stem + ".buzz"
	abs, err := filepath.Abs(file)
	if err != nil {
		return scriptSibling{}, err
	}
	dirs := scriptIncludeDirs(filepath.Dir(abs))
	for _, stmt := range test.Stmts {
		if imp, ok := stmt.(*ast.ImportStmt); ok && findScriptImport(strings.TrimPrefix(imp.Path, "buzz:"), "", dirs) == abs {
			return scriptSibling{}, nil
		}
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return scriptSibling{}, nil
	}
	if err != nil {
		return scriptSibling{}, err
	}
	src := string(data)
	if !buzz.InNamespace(src, ns.Name) {
		return scriptSibling{}, nil
	}
	return scriptSibling{path: file, code: src}, nil
}

// Keep the parsed declarations for the test chunk. Inline tests belong to
// the production file's own run and must not be registered a second time.
func (s *scriptSibling) prepare(sess *buzz.Session) {
	sess.SetEntryFilter("test-sibling", func(prog *ast.Program, _ buzz.ImportLookup) {
		prog.Stmts = slices.DeleteFunc(prog.Stmts, func(stmt ast.Node) bool {
			_, test := stmt.(*ast.TestDecl)
			return test
		})
		s.program = prog
	})
}

func (s *scriptSibling) activate(sess *buzz.Session) {
	sess.SetEntryFilter("", nil)
	sess.SetTestSibling(s.program)
}
