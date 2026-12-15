package spell

import (
	"fmt"
	"io/fs"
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

// NewRegistry indexes Go declarations by their source directory.
func NewRegistry(entries ...Entry) (Registry, error) {
	r := make(Registry, len(entries))
	for _, entry := range entries {
		if err := r.Register(entry); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Register adds a declaration without running the spell or replacing an existing entry.
func (r Registry) Register(entry Entry) error {
	if r == nil {
		return fmt.Errorf("register %q: nil spell registry", entry.Name)
	}
	if entry.Name == "" || entry.File == "." || !fs.ValidPath(entry.File) {
		return fmt.Errorf("spell registration requires a name and a relative source file, got %q at %q", entry.Name, entry.File)
	}
	dir := path.Dir(entry.File)
	if path.Base(dir) == "gen" {
		dir = path.Dir(dir)
		if entry.Namespace == "" || path.Base(entry.File) != entry.Namespace+".buzz" {
			return fmt.Errorf("%s: generated name must match namespace %q", entry.File, entry.Namespace)
		}
	}
	if prior, ok := r[dir]; ok {
		return fmt.Errorf("%s and %s both declare the spell in %s", prior.File, entry.File, dir)
	}
	r[dir] = entry
	return nil
}

type symbol struct{ dir, namespace, name string }

// FromBuzz reads declarations from parsed files without evaluating their bodies.
func FromBuzz(files []buzz.SourceFile) (Registry, error) {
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
	if key.name != "mgs_getName" {
		return nil
	}
	if decl.Body != nil && len(decl.Body.Stmts) == 1 {
		if ret, ok := decl.Body.Stmts[0].(*ast.ReturnStmt); ok {
			if name, ok := ret.Value.(*ast.StringLit); ok {
				return r.Register(Entry{File: file, Name: name.Val, Namespace: key.namespace})
			}
		}
	}
	return fmt.Errorf("%s: shipped mgs_getName must return a string literal", file)
}
