//go:build unix

package recordlog

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// This file is the Unix version. Windows has disk_windows.go, and other systems disk_other.go.

func openFile(path string, flag int) (*os.File, error) { return os.OpenFile(path, flag, 0) }

// makeDir creates dir, and its name survives a power cut once this returns.
func makeDir(dir string, perm fs.FileMode) error {
	if err := os.Mkdir(dir, perm); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return syncDir(filepath.Dir(dir))
}

// replaceFile renames from over to, and the change survives a power cut once this returns.
func replaceFile(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return errors.Join(errNotReplaced, err)
	}
	return syncDir(filepath.Dir(to))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
