//go:build !unix && !windows

package recordlog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// errNoDurableRename refuses a save here: nothing on this system is known to make a rename
// survive a power cut.
var errNoDurableRename = fmt.Errorf("no rename is known to survive a power cut here: %w", errors.ErrUnsupported)

func openFile(path string, flag int) (*os.File, error) { return os.OpenFile(path, flag, 0) }

func makeDir(string, fs.FileMode) error { return errNoDurableRename }

func replaceFile(string, string) error { return errors.Join(errNotReplaced, errNoDurableRename) }
