package buzz

import (
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// checkInput is what a check reads besides the program. The zero value checks a
// program that imports nothing.
type checkInput struct {
	// globals are names the host defined. One that names a declared module is
	// typed as its namespace; any other is unknown.
	globals []string
	// embedded mirrors Session.embedded. It turns on checks upstream lacks.
	embedded bool

	// base holds the builtins and imported types. A check adds only the namespace
	// types it builds.
	//
	// optimization: a session registers imported types and namespaces once, not per check.
	//
	//	measured: BenchmarkSessionImportedTypes -43% B/op, -77% allocs/op (benchstat, n=10).
	//	trade-off: a global resolves through two map layers (scopes[0], then base), and
	//	a type a check rewrites must be copied out of base first (ownBaseObject).
	base *checkPrelude

	// moduleFuncs, moduleTypes and moduleVars hold what each module exports, by
	// the name its import binds.
	moduleFuncs map[string][]*ast.FunDecl
	moduleTypes map[string][]ast.Node
	moduleVars  map[string][]*ast.DeclStmt
	// typeExports are the types modules export, usable bare or qualified.
	typeExports map[string]types.Type
	// declImports maps a module to its own imports, by qualifier.
	declImports map[string]map[string]string
	// importNamespaces maps an unaliased file import to the namespace it binds.
	importNamespaces map[string]string
	// valueImports names the imports bound to a value, not a module.
	valueImports map[string]bool
	// nested are the nested namespaces the program's own imports bind.
	nested *chunkNamespaces
	// private names exist in an imported module that does not export them.
	private map[string]bool
	// closedEnums holds the enumKey of each enum that takes only its own cases.
	closedEnums map[string]bool

	// homes says which module each imported object or protocol came from.
	homes map[*ast.ObjectDecl]*declHome
	// own is the program's own home; nil derives it from the program.
	own *declHome
	// unlabeled holds each argument that lacks a label. The check fills in the
	// parameter's name.
	unlabeled map[ast.Node]string
}
