package main

import (
	"fmt"
	"go/token"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

type registration struct {
	file string
	name string
}

type registry map[string]registration

func (r registry) register(file string, namespace string, decl *ast.FunDecl) error {
	dir := path.Dir(file)
	if path.Base(dir) == "gen" {
		dir = path.Dir(dir)
		if namespace == "" || path.Base(file) != namespace+".buzz" {
			return fmt.Errorf("%s: generated name must match namespace %q", file, namespace)
		}
	}
	if prior, ok := r[dir]; ok {
		return fmt.Errorf("%s and %s both declare the spell in %s", prior.file, file, dir)
	}
	if decl.Body != nil && len(decl.Body.Stmts) == 1 {
		if ret, ok := decl.Body.Stmts[0].(*ast.ReturnStmt); ok {
			if name, ok := ret.Value.(*ast.StringLit); ok && name.Val != "" {
				r[dir] = registration{file: file, name: name.Val}
				return nil
			}
		}
	}
	return fmt.Errorf("%s: shipped mgs_getName must return a nonempty string literal", file)
}

type symbol struct{ dir, namespace, name string }

func (r registry) collect(files []buzz.SourceFile) error {
	exports := make(map[symbol]string)
	for _, file := range files {
		if err := r.addFile(file, exports); err != nil {
			return err
		}
	}
	return nil
}

func (r registry) addFile(file buzz.SourceFile, exports map[symbol]string) error {
	key := symbol{dir: path.Dir(file.Path)}
	for _, stmt := range file.Program.Stmts {
		switch decl := stmt.(type) {
		case *ast.NamespaceStmt:
			key.namespace = decl.Name
		case *ast.FunDecl:
			if !decl.IsExported {
				continue
			}
			key.name = decl.Name
			if err := r.addExport(key, file.Path, decl, exports); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r registry) addExport(key symbol, file string, decl *ast.FunDecl, exports map[symbol]string) error {
	if key.namespace != "" {
		if prior := exports[key]; prior != "" {
			return fmt.Errorf("%s and %s both export %s in namespace %s", prior, file, key.name, key.namespace)
		}
		exports[key] = file
	}
	if key.name == "mgs_getName" {
		return r.register(file, key.namespace, decl)
	}
	return nil
}

var spellings = map[string]string{
	"aws": "AWS", "ci": "CI", "s3": "S3", "json": "JSON", "toml": "TOML", "yaml": "YAML",
	"github": "GitHub", "gitlab": "GitLab", "golang": "Go", "endoflife": "EndOfLife",
	"opencode": "OpenCode", "latex": "LaTeX", "onepassword": "OnePassword", "typescript": "TypeScript",
}

func identifier(dir string) (string, error) {
	var id strings.Builder
	for _, word := range strings.FieldsFunc(dir, func(c rune) bool { return c == '/' || c == '-' || c == '_' }) {
		if name, ok := spellings[word]; ok {
			id.WriteString(name)
		} else {
			first, size := utf8.DecodeRuneInString(word)
			id.WriteRune(unicode.ToUpper(first))
			id.WriteString(word[size:])
		}
	}
	if !token.IsIdentifier(id.String()) || !token.IsExported(id.String()) {
		return "", fmt.Errorf("%s: invalid Go spell identifier %q", dir, id.String())
	}
	return id.String(), nil
}
