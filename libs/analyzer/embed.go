package analyzer

import (
	"embed"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Prefix is the import path every module of the library sits under.
const Prefix = "magus/analyzer/"

//go:embed *.buzz
var files embed.FS

// Module is one library file as a source module: its import path, the first sentence
// of its header comment, and its Buzz source.
type Module struct {
	Path   string
	Doc    string
	Source string
}

var siblingImport = regexp.MustCompile(`(?m)^import "([a-z][a-z0-9-]*)"`)

// Modules is every non-test .buzz file of the library, by import path. A checkout
// resolves a bare sibling import beside the importing file on disk. A binary has no
// disk, so such an import is rewritten to the sibling's magus/analyzer path. An import
// that names no sibling, such as "fs", is kept.
func Modules() ([]Module, error) {
	entries, err := files.ReadDir(".")
	if err != nil {
		return nil, fmt.Errorf("list the analyzer library: %w", err)
	}
	var stems []string
	for _, e := range entries {
		if name := e.Name(); !strings.HasSuffix(name, "_test.buzz") {
			stems = append(stems, strings.TrimSuffix(name, ".buzz"))
		}
	}
	modules := make([]Module, 0, len(stems))
	for _, stem := range stems {
		data, err := files.ReadFile(stem + ".buzz")
		if err != nil {
			return nil, fmt.Errorf("read %s.buzz: %w", stem, err)
		}
		src := siblingImport.ReplaceAllStringFunc(string(data), func(line string) string {
			name := siblingImport.FindStringSubmatch(line)[1]
			if !slices.Contains(stems, name) {
				return line
			}
			return fmt.Sprintf("import %q", Prefix+name)
		})
		modules = append(modules, Module{Path: path.Join(Prefix, stem), Doc: header(src, stem), Source: src})
	}
	return modules, nil
}

// header reads the first sentence after the module's namespace.
func header(src, stem string) string {
	if first, rest, ok := strings.Cut(src, "\n"); ok && strings.HasPrefix(first, "namespace ") {
		src = strings.TrimSpace(rest)
	}
	var words []string
	for line := range strings.Lines(src) {
		text, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "//")
		if !ok {
			break
		}
		words = append(words, strings.Fields(text)...)
	}
	comment := strings.Join(words, " ")
	if comment == "" {
		return fmt.Sprintf("The %s module of the analyzer library.", stem)
	}
	if i := strings.Index(comment, ". "); i >= 0 {
		return comment[:i+1]
	}
	return comment
}
