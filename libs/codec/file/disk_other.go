//go:build !unix && !windows

package file

import (
	"errors"
	"io/fs"
	"os"
)

// errNoDurableRename refuses a save here: nothing on this system is known to make a rename
// survive a power cut.
var errNoDurableRename = errors.New("this system has no rename known to survive a power cut")

func openFile(path string, flag int) (*os.File, error) { return os.OpenFile(path, flag, 0) }

func makeDir(string, fs.FileMode) error { return errNoDurableRename }

func replaceFile(string, string) error { return errors.Join(errNotReplaced, errNoDurableRename) }
