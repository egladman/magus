package godecl

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
)

// Parse reads path into an AST. Callers that need several readers over one file
// should Parse once and pass the result, rather than re-reading per reader.
//
// Readers here are build-time utilities. Keep domain classifiers with their schema. For
// example, config's flag-kind switch distinguishes *bool, time.Duration and []string from their
// bare identifiers.
func Parse(path string) (*ast.File, error) {
	return parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
}

// Tag returns the value of key in a struct tag, without options.
//
// `json:"size_mb,omitempty"` under key "json" yields "size_mb". Use [TagRaw] when
// the options matter.
func Tag(raw, key string) string {
	return strings.Split(TagRaw(raw, key), ",")[0]
}

// TagRaw returns the full value of key in a struct tag, options included.
func TagRaw(raw, key string) string {
	return reflect.StructTag(strings.Trim(raw, "`")).Get(key)
}

// flagBinders are the flag.FlagSet methods that name a flag in their first argument.
var flagBinders = map[string]bool{
	"Bool": true, "BoolVar": true,
	"String": true, "StringVar": true,
	"Int": true, "IntVar": true,
	"Int64": true, "Int64Var": true,
	"Uint": true, "UintVar": true,
	"Float64": true, "Float64Var": true,
	"Duration": true, "DurationVar": true,
	"Func": true, "Var": true,
}

// FlagNames returns every flag name bound on a *flag.FlagSet anywhere in file.
//
// Use this to answer "what flags does this FILE make reachable", checking a
// completion script, say, where a flag bound in any function is one a user can type.
// Scoped to a single function it reported a flag as nonexistent whenever the binding
// lived in a sibling, which is three false positives for every real finding.
//
// The receiver is not checked against a type: matching any x.Bool("name", ...) would
// catch slog.Bool and similar, so the receiver must be spelled `fs`, which is the
// convention every FlagSet in this repo follows.
func FlagNames(file *ast.File) []string { return flagNames(file) }

func flagNames(root ast.Node) []string {
	var out []string
	ast.Inspect(root, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !flagBinders[sel.Sel.Name] {
			return true
		}
		recv, ok := sel.X.(*ast.Ident)
		if !ok || recv.Name != "fs" {
			return true
		}
		// Var/Func and the *Var forms take the destination first, so the name is the
		// first STRING argument rather than the first argument.
		for _, arg := range call.Args {
			if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				out = append(out, strings.Trim(lit.Value, `"`))
				break
			}
		}
		return true
	})
	return out
}
