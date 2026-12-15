package spell

import (
	"fmt"
	"path"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
)

type Entry struct {
	File      string
	Name      string
	Namespace string
}

type Registry map[string]Entry

func (r Registry) register(file string, namespace string, decl *ast.FunDecl) error {
	dir := path.Dir(file)
	if path.Base(dir) == "gen" {
		dir = path.Dir(dir)
		if namespace == "" || path.Base(file) != namespace+".buzz" {
			return fmt.Errorf("%s: generated name must match namespace %q", file, namespace)
		}
	}
	if prior, ok := r[dir]; ok {
		return fmt.Errorf("%s and %s both declare the spell in %s", prior.File, file, dir)
	}
	if decl.Body != nil && len(decl.Body.Stmts) == 1 {
		if ret, ok := decl.Body.Stmts[0].(*ast.ReturnStmt); ok {
			if name, ok := ret.Value.(*ast.StringLit); ok && name.Val != "" {
				r[dir] = Entry{File: file, Name: name.Val, Namespace: namespace}
				return nil
			}
		}
	}
	return fmt.Errorf("%s: shipped mgs_getName must return a nonempty string literal", file)
}

type symbol struct{ dir, namespace, name string }

// Register builds a fresh index without evaluating any of the supplied files.
func Register(files []buzz.SourceFile) (Registry, error) {
	r := make(Registry)
	exports := make(map[symbol]string)
	for _, file := range files {
		if err := r.addFile(file, exports); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r Registry) addFile(file buzz.SourceFile, exports map[symbol]string) error {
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

func (r Registry) addExport(key symbol, file string, decl *ast.FunDecl, exports map[symbol]string) error {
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
