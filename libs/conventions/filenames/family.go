package filenames

import (
	"go/ast"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/conventions/internal/source"
	"github.com/egladman/magus/libs/text/identifier"
	"golang.org/x/tools/go/analysis"
)

// A family counts distinct logical stems. Its value is the sole stem, or
// empty when two or more stems share the same first word.
type families map[string]string

func (m families) add(stem string) string {
	head, _, _ := strings.Cut(stem, "_")
	if prev, ok := m[head]; ok && prev != stem {
		m[head] = ""
	} else {
		m[head] = stem
	}
	return head
}

func (m families) introduced(head string, before families) bool {
	stem := m[head]
	return stem != "" && stem != head && stem != before[head]
}

func (c *checker) stem(name string) string {
	if strings.HasSuffix(name, "_test.go") {
		return ""
	}
	return strings.Join(c.segments(name), "_")
}

func (c *checker) checkFamilies(pass *analysis.Pass, files []*ast.File) {
	now := make(families)
	first := make(map[string]*ast.File)
	generated := make(map[string]bool)
	compound := make(map[string]bool)
	var dir string
	for _, f := range files {
		name := source.Name(pass, f)
		rel, err := filepath.Rel(c.root, name)
		if err != nil || c.skipped(filepath.ToSlash(rel)) || f.Name.Name != pass.Pkg.Name() {
			continue
		}
		dir = filepath.Dir(rel)
		base := filepath.Base(name)
		if ast.IsGenerated(f) {
			generated[base] = true
			continue
		}
		stem := c.stem(base)
		if stem == "" {
			continue
		}
		head := now.add(stem)
		if stem == head || now[head] == "" {
			continue
		}
		if first[head] == nil || name < source.Name(pass, first[head]) {
			first[head] = f
		}
		compound[head] = compound[head] || namesDeclaration(f, stem)
	}
	before := make(families)
	for _, name := range c.before[dir] {
		if stem := c.stem(name); stem != "" && !generated[name] {
			before.add(stem)
		}
	}
	for _, head := range slices.Sorted(maps.Keys(first)) {
		if !now.introduced(head, before) || compound[head] {
			continue
		}
		pkg := pass.Pkg.Name()
		if head == pkg || strings.ReplaceAll(now[head], "_", "") == pkg || strings.Trim(head, "0123456789") == "" {
			continue
		}
		f := first[head]
		name := filepath.Base(source.Name(pass, f))
		short := head + strings.TrimPrefix(name, now[head])
		pass.Reportf(f.Package, "%s shares its first word with no sibling and names no declaration: consider %s", name, short)
	}
}

// A whole declaration gives a compound its own meaning. APIResponse
// explains api_response.go, while readAPIResponse does not.
func namesDeclaration(f *ast.File, stem string) bool {
	match := func(id *ast.Ident) bool {
		return strings.EqualFold(strings.Join(identifier.Words(id.Name), "_"), stem)
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if match(d.Name) {
				return true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if match(s.Name) {
						return true
					}
				case *ast.ValueSpec:
					if slices.ContainsFunc(s.Names, match) {
						return true
					}
				}
			}
		}
	}
	return false
}
