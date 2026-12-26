package source

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/stretchr/testify/suite"
)

type FuncKeySuite struct{ suite.Suite }

func TestFuncKeySuite(t *testing.T) { suite.Run(t, new(FuncKeySuite)) }

func (s *FuncKeySuite) TestNamesEachDeclarationByItsReceiverType() {
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+
		"func F() {}\n"+
		"func (T) Value() {}\n"+
		"func (*T) Pointer() {}\n"+
		"func ((*T)) Parenthesized() {}\n"+
		"func (*G[K]) OneParam() {}\n"+
		"func (G[K, V]) TwoParams() {}\n", parser.SkipObjectResolution)
	s.Require().NoError(err)

	var got []string
	for _, decl := range f.Decls {
		got = append(got, FuncKey(decl.(*ast.FuncDecl)))
	}

	s.Equal([]string{"F", "T.Value", "T.Pointer", "T.Parenthesized", "G.OneParam", "G.TwoParams"}, got)
}
