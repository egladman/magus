package script

import (
	"os"
	"path/filepath"

	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/gopherbuzz/token"
)

// IncludeDirs adds the workspace root after the script's directory, for
// project-relative imports. The root is FindRoot's: docs/ has its own magusfile
// and is not the workspace.
func IncludeDirs(dir string) []string {
	root, err := workspace.FindRoot(dir)
	if err != nil || root == dir {
		return []string{dir}
	}
	return []string{dir, root}
}

// FindImport resolves p the way the session does for a file import: beside the
// importing file first, then each include dir.
func FindImport(p, dir string, includeDirs []string) string {
	dirs := includeDirs
	if dir != "" {
		dirs = append([]string{dir}, includeDirs...)
	}
	for _, d := range dirs {
		candidate := filepath.Join(d, p+".buzz")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

// ImportPaths lists the paths code's import statements name, or none when code
// does not lex; the session reports that error itself.
func ImportPaths(code string) []string {
	toks, err := token.Tokenize(code)
	if err != nil {
		return nil
	}
	var paths []string
	for i, t := range toks {
		if t.Kind != token.Import {
			continue
		}
		for _, next := range toks[i+1:] {
			if next.Kind == token.String {
				paths = append(paths, next.Val)
				break
			}
			if next.Kind != token.Ident && next.Kind != token.Comma {
				break
			}
		}
	}
	return paths
}
