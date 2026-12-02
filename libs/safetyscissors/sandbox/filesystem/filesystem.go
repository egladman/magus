package filesystem

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrDenied is what Ruleset.Check wraps when an access falls outside the allowlist.
var ErrDenied = errors.New("filesystem: operation denied by the sandbox policy")

// Access is one kind of filesystem access a check asks about.
type Access int

const (
	Read  Access = iota // open for reading, list a directory
	Write               // write, create, remove, rename
	Exec                // execve a binary
)

// String names a: read, write or exec.
func (a Access) String() string {
	switch a {
	case Read:
		return "read"
	case Write:
		return "write"
	case Exec:
		return "exec"
	}
	return fmt.Sprintf("access(%d)", int(a))
}

// Rule is one entry in the filesystem allowlist. Each flag grants its access alone.
// Exec without Read permits execve and nothing else; Read without Exec suffices for
// dlopen and mmap but not execve. The kernel layer and Check read the flags alike.
type Rule struct {
	Path  string
	Read  bool
	Write bool
	Exec  bool
	// Create lets the kernel layer make Path as a directory when it is missing. Only a
	// declared grant sets it: a missing workspace or git directory stays missing.
	Create bool
}

// Grants reports whether r grants access.
func (r Rule) Grants(access Access) bool {
	switch access {
	case Read:
		return r.Read
	case Write:
		return r.Write
	case Exec:
		return r.Exec
	}
	return false
}

// Ruleset is the filesystem allowlist a Policy consults.
type Ruleset struct {
	Rules []Rule
}

// Check reports whether the ruleset permits access to path, resolved through every
// symlink first, a dangling one included. An error wraps ErrDenied. The check races the
// operation: landlock confines magus's children, never magus itself.
func (rs Ruleset) Check(path string, access Access) error {
	abs, err := normalizePath(path)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrDenied, path, err)
	}
	for _, r := range rs.Rules {
		if Under(abs, r.Path) && r.Grants(access) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s %s is outside the allowlist", ErrDenied, access, abs)
}

// maxSymlinks bounds link expansion, as Linux does.
const maxSymlinks = 40

// normalizePath returns path absolute, clean and resolved through every symlink. ".."
// applies to the resolved prefix, as the kernel does. A missing component and what
// follows stay lexical, so a write target need not exist; a dangling link is followed.
func normalizePath(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty path")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return "", errors.New("path contains NUL")
	}
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Not filepath.Join: it cleans, and cleaning before resolution is the bug.
		path = fmt.Sprintf("%s%c%s", wd, filepath.Separator, path)
	}
	vol := filepath.VolumeName(path)
	resolved := vol + string(filepath.Separator)
	pending := splitPath(path[len(vol):])
	links := 0
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, c)
		info, err := os.Lstat(next)
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			resolved = next
			continue
		case err != nil:
			return "", err
		case info.Mode()&fs.ModeSymlink == 0:
			resolved = next
			continue
		}
		links++
		if links > maxSymlinks {
			return "", &fs.PathError{Op: "resolve", Path: path, Err: syscall.ELOOP}
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			tvol := filepath.VolumeName(target)
			resolved = tvol + string(filepath.Separator)
			target = target[len(tvol):]
		}
		pending = append(splitPath(target), pending...)
	}
	return filepath.Clean(resolved), nil
}

func splitPath(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return os.IsPathSeparator(uint8(r)) })
}

// ResolveRulePath normalizes path as Check does, so rule and checked paths compare
// equal. Rule paths must pass through it at build time: an unresolved rule matches
// nothing. A path normalizePath rejects comes back lexically clean.
func ResolveRulePath(path string) string {
	resolved, err := normalizePath(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return resolved
}

// Under reports whether child is at or beneath parent, both absolute and clean. An
// empty parent contains nothing.
func Under(child, parent string) bool {
	if parent == "" {
		return false
	}
	if child == parent {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(parent, sep) {
		parent += sep
	}
	return strings.HasPrefix(child, parent)
}
