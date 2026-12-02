package emit

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Prune removes each file under dir that ends in ext, holds the line header and
// is not in written, the paths this run wrote.
//
// The header proves which generator wrote a file, so another generator's output
// and a hand-written file stay. A deleted module's files would otherwise remain.
func Prune(dir, ext, header string, written map[string]bool) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ext) || written[path] {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !slices.Contains(strings.Split(string(body), "\n"), header) {
			return nil
		}
		return os.Remove(path)
	})
}
