package script

import (
	"os"
	"path/filepath"

	"github.com/egladman/magus/internal/workspace"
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
