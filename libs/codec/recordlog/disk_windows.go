//go:build windows

package recordlog

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// openFile lets another process rename a new file over this one while it is open, which
// os.OpenFile's sharing mode refuses.
func openFile(path string, flag int) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	access := uint32(windows.GENERIC_READ)
	if flag&os.O_RDWR != 0 {
		access |= windows.GENERIC_WRITE
	}
	h, err := windows.CreateFile(name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// makeDir creates dir under another name and moves it into place, since Windows documents a
// flush for a move and none for a new directory.
func makeDir(dir string, perm fs.FileMode) error {
	made, err := os.MkdirTemp(filepath.Dir(dir), ".dir-*")
	if err != nil {
		return err
	}
	if err := os.Chmod(made, perm); err != nil {
		return errors.Join(err, os.Remove(made))
	}
	err = move(made, dir, windows.MOVEFILE_WRITE_THROUGH)
	if err == nil {
		return nil
	}
	if _, there := os.Stat(dir); there == nil {
		err = nil
	}
	return errors.Join(err, os.Remove(made))
}

// replaceFile moves from over to. Windows has no directory flush. MOVEFILE_WRITE_THROUGH
// makes the move durable instead: the call returns once the move is on the disk.
func replaceFile(from, to string) error {
	if err := move(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return errors.Join(errNotReplaced, err)
	}
	return nil
}

func move(from, to string, flags uint32) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(src, dst, flags); err != nil {
		return &os.LinkError{Op: "move", Old: from, New: to, Err: err}
	}
	return nil
}
