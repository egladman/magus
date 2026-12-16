package buzz

import (
	"fmt"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

// Prelude is a host's list of import statements that every program and every
// Buzz-source module a session reads behaves as if it began with. Upstream
// Buzz has no prelude: a script that writes the same lines itself is portable.
// The zero Prelude imports nothing.
type Prelude struct {
	src     string
	imports []*ast.ImportStmt
}

// ParsePrelude parses src, which may hold only top-level imports: plain, `as`
// an alias, `as _`, or selective. A parse error, or any other statement, is
// returned naming its line. A blank src is the zero Prelude.
func ParsePrelude(src string) (Prelude, error) {
	if strings.TrimSpace(src) == "" {
		return Prelude{}, nil
	}
	prog, err := parseModed(nil, nil, src, false)
	if err != nil {
		return Prelude{}, fmt.Errorf("buzz: prelude: %w", err)
	}
	imports := make([]*ast.ImportStmt, 0, len(prog.Stmts))
	for _, stmt := range prog.Stmts {
		imp, ok := stmt.(*ast.ImportStmt)
		if !ok {
			return Prelude{}, fmt.Errorf("buzz: prelude: line %d: only an import may appear here", ast.NodePos(stmt).Line)
		}
		// Line 0 is no line of the program, so a prelude import never shares a
		// position with one the program writes.
		imports = append(imports, &ast.ImportStmt{Pos: ast.Pos{Col: imp.Col}, Path: imp.Path, Alias: imp.Alias, Only: imp.Only})
	}
	return Prelude{src: src, imports: imports}, nil
}

// WithPrelude applies p to every program and module the session, and every
// session made from it, reads. Each import resolves when a program is read,
// so it may name a module the host registers after NewSession. A module the
// prelude imports, and anything that module imports, is read without it.
func WithPrelude(p Prelude) Option {
	return func(s *Session) { s.prelude = p }
}

// withPrelude is prog as the session reads it: the prelude's imports ahead of
// its own statements. prog may be shared, so it is copied, never extended.
func (s *Session) withPrelude(prog *ast.Program) *ast.Program {
	if !s.appliesPrelude() {
		return prog
	}
	stmts := make([]ast.Node, 0, len(s.prelude.imports)+len(prog.Stmts))
	for _, imp := range s.prelude.imports {
		stmts = append(stmts, imp)
	}
	read := *prog
	read.Stmts = append(stmts, prog.Stmts...)
	return &read
}

// appliesPrelude reports whether the code being read gets the prelude.
func (s *Session) appliesPrelude() bool {
	return len(s.prelude.imports) > 0 && s.preludeDepth == 0
}

// preludeImports reports whether path is one the prelude imports.
func (s *Session) preludeImports(path string) bool {
	for _, imp := range s.prelude.imports {
		if imp.Path == path {
			return true
		}
	}
	return false
}
