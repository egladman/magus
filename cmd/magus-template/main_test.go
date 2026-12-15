package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/egladman/magus/internal/emit/template/testdata/gen"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/template"
	"github.com/stretchr/testify/require"
)

func TestGeneratedRenderMatchesRuntime(t *testing.T) {
	const source = "../../internal/emit/template/testdata/example.tmpl"
	src, err := os.ReadFile(source)
	require.NoError(t, err)
	index := map[string]spell.LanguageEncodings{".go": {Language: "Go", Encodings: []spell.Encoding{{Name: "ident", Pattern: "^[A-Za-z]+$"}}}}
	for _, first := range []string{"Round", "7"} {
		dynamic, problems := template.Load(source, src, map[string]any{"first": first, "second": "Zero"})
		require.Empty(t, problems)
		want, wantIssues := template.Render(dynamic, "names.go", index)
		got, issues := gen.NewExample(first, "Zero").Render("names.go", index)
		require.Equal(t, want, got)
		require.Equal(t, wantIssues, issues)
		if first == "Round" {
			require.NotEmpty(t, got)
		} else {
			require.NotEmpty(t, issues)
		}
	}
	_, issues := (gen.Example{}).Render("names.go", index)
	require.NotEmpty(t, issues)
}

func TestConstructorRequiresEveryTypedArgument(t *testing.T) {
	code, _, err := generate([]byte("{{interpolation}}\n{{n!s:raw}} {{name:raw}}"), "pair.tmpl", "Pair", "gen", map[string]string{"n": "int"})
	require.NoError(t, err)
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, "pair.go", code, 0)
	require.NoError(t, err)
	var declarations []ast.Decl
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.TYPE {
				declarations = append(declarations, d)
			}
		case *ast.FuncDecl:
			if d.Name.Name == "NewPair" {
				declarations = append(declarations, d)
			}
		}
	}
	file.Decls = declarations
	var config gotypes.Config
	pkg, err := config.Check("gen", fs, []*ast.File{file}, nil)
	require.NoError(t, err)
	for _, call := range []string{"NewPair(1)", "NewPair(1,\"x\",2)", "NewPair(true,\"x\")"} {
		_, err = gotypes.Eval(fs, pkg, token.NoPos, call)
		require.Error(t, err, call)
	}
	_, err = gotypes.Eval(fs, pkg, token.NoPos, "NewPair(0,\"\")")
	require.NoError(t, err)
}

func TestGenerateChecksFields(t *testing.T) {
	for _, tc := range []struct {
		body    string
		scalar  map[string]string
		message string
	}{
		{"{{a_b:raw}}{{aB:raw}}", nil, "both generate"},
		{"{{count!s:raw}}", nil, "requires -scalar"},
		{"{{count!s:raw}}", map[string]string{"count": "bytes"}, "requires -scalar"},
		{"{{count:block}}{{count:raw}}", nil, "conflicting types"},
		{"{{name:raw}}", map[string]string{"unused": "int"}, "unused scalar"},
	} {
		_, _, err := generate([]byte("{{interpolation}}\n"+tc.body), "example.tmpl", "Example", "gen", tc.scalar)
		require.ErrorContains(t, err, tc.message)
	}
	for _, kind := range []string{"int", "double", "bool", "str"} {
		g, b, err := generate([]byte("{{interpolation}}\n{{count!s:raw}}"), "n.tmpl", "N", "gen", map[string]string{"count": kind})
		require.NoError(t, err)
		require.Contains(t, string(g), "func NewN(")
		require.Contains(t, string(b), "valueCount: "+kind)
	}
}

func TestGenerateFromMissingOutputs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "status.tmpl")
	require.NoError(t, os.WriteFile(src, []byte("{{interpolation}}\n{{status:raw}}\n"), 0600))
	output := filepath.Join(dir, "gen")
	require.NoDirExists(t, output)
	_, err := command.Invoke(t.Context(), templateCommand(), []string{"-name", "Status", "-out", output, src}, command.Streams{Stdout: io.Discard, Stderr: io.Discard})
	require.NoError(t, err)
	for _, ext := range []string{"go", "buzz"} {
		require.FileExists(t, filepath.Join(output, "status."+ext))
	}
}

func TestTemplateCommandExitCodes(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"-h"}, exit.OK},
		{[]string{"-unknown"}, exit.Usage},
		{[]string{"-out", t.TempDir(), "-name", "Example"}, exit.Usage},
		{[]string{"-scalar", "count=int", "-scalar", "count=double"}, exit.Usage},
		{[]string{"-out", t.TempDir(), "-name", "Example", filepath.Join(t.TempDir(), "missing.tmpl")}, exit.Failure},
	} {
		streams := command.Streams{Stdout: io.Discard, Stderr: io.Discard}
		require.Equal(t, tc.code, command.Execute(t.Context(), templateCommand(), tc.args, streams), tc.args)
	}
}
