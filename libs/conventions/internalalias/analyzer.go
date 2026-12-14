package internalalias

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

func New(_ struct{}) (*analysis.Analyzer, error) {
	return &analysis.Analyzer{
		Name: "internalalias",
		Doc:  "reject exported type aliases that expose internal packages",
		Run:  run,
	}, nil
}

func internal(path string) bool {
	return strings.Contains("/"+path+"/", "/internal/")
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Name() == "main" || internal(pass.Pkg.Path()) {
		return nil, nil
	}
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, spec := range group.Specs {
				t, ok := spec.(*ast.TypeSpec)
				if !ok || !t.Assign.IsValid() || !t.Name.IsExported() {
					continue
				}
				if owner := internalOwner(pass.TypesInfo, t.Type); owner != "" {
					pass.Reportf(t.Name.Pos(), "%s aliases %s; define the contract in its public package and let the implementation use it", t.Name.Name, owner)
				}
			}
		}
	}
	return nil, nil
}

func internalOwner(info *types.Info, expr ast.Expr) string {
	var owner string
	ast.Inspect(expr, func(node ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok || owner != "" {
			return owner == ""
		}
		obj, ok := info.Uses[id].(*types.TypeName)
		if !ok {
			return false
		}
		if pkg := obj.Pkg(); pkg != nil && internal(pkg.Path()) {
			owner = pkg.Path() + "." + obj.Name()
		} else if named, ok := types.Unalias(obj.Type()).(*types.Named); ok {
			if pkg := named.Obj().Pkg(); pkg != nil && internal(pkg.Path()) {
				owner = pkg.Path() + "." + named.Obj().Name()
			}
		}
		return false
	})
	return owner
}
