package std

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/result"
)

// PreludeOption names Result and Diagnostic bare in the session it is given to.
func PreludeOption() (buzz.Option, error) {
	p, err := result.Prelude()
	if err != nil {
		return nil, fmt.Errorf("result prelude: %w", err)
	}
	return buzz.WithPrelude(p), nil
}

// DeclareResult declares the module the prelude imports, so a session built before
// any host bindings are registered still reads.
func DeclareResult(sess *buzz.Session) {
	sess.SetModuleDecls(result.ModulePath, result.Source)
}

// importLine matches the import statements an example opens with, so the session
// built for it declares exactly the modules it names.
var importLine = regexp.MustCompile(`(?m)^import\s+"([^"]+)"`)

// compileExample parses and type-checks src, one std/examples snippet, the way
// cmd/magus-docs presents it: as a fragment of a magusfile target body, so
// top-level control flow and positional arguments are legal.
//
// It compiles rather than evaluates, so it needs the DECLARATIONS only: the
// session carries Buzz's own stdlib for `import "std"`, the Buzz-implemented
// modules (magus/modeltiers and the rest) as the engine registers them, and, from
// decls, the declarations of every magus module src imports. No host bindings.
// decls is keyed by the bare module name (encoding/json -> json) and the result
// is registered under the IMPORT PATH src spells, the same split resolveImport
// makes. It is a parameter because the declarations live in internal/spell, whose
// own tests import this package.
func compileExample(src, dir string, decls func(module string) (string, bool)) error {
	prelude, err := result.Prelude()
	if err != nil {
		return err
	}
	sess := buzz.NewSession(context.Background(), buzz.WithEmbedded(), buzz.WithPrelude(prelude))
	sess.SetIncludeDirs([]string{dir})
	defer func() { _ = sess.Close() }()

	buzzstd.Register(sess)
	// A declaration may import another, magus importing magus/agent, so the
	// imports are followed through each declaration registered.
	type source struct{ text, dir string }
	pending := []source{{src, dir}}
	seen := map[string]bool{}
	for _, sm := range AllSource() {
		sess.SetModuleDecls(sm.ImportPath(), sm.Source)
		seen[sm.ImportPath()] = true
		pending = append(pending, source{sm.Source, dir})
	}
	for len(pending) > 0 {
		text := pending[0]
		pending = pending[1:]
		for _, m := range importLine.FindAllStringSubmatch(text.text, -1) {
			importPath := m[1]
			if strings.HasPrefix(importPath, "./") || strings.HasPrefix(importPath, "../") {
				path := filepath.Join(text.dir, importPath+".buzz")
				if !seen[path] {
					child, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					seen[path] = true
					pending = append(pending, source{string(child), filepath.Dir(path)})
				}
				continue
			}
			if seen[importPath] {
				continue
			}
			seen[importPath] = true
			d, ok := decls(importPath)
			if !ok {
				d, ok = decls(importPath[strings.LastIndex(importPath, "/")+1:])
			}
			if ok {
				sess.SetModuleDecls(importPath, d)
				pending = append(pending, source{d, dir})
			}
		}
	}

	_, err = sess.Compile(src)
	return err
}
