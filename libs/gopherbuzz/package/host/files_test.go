package host

import (
	"io/fs"
	"os"
	"path/filepath"
)

func writeFile(dir, name, content string) error {
	return os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
}

func dirFS(dir string) fs.FS { return os.DirFS(dir) }
