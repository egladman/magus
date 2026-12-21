package selfupdate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/egladman/magus/internal/file"
)

// ShorthandName is the de facto short name for magus. Every shipped completion
// script already registers it alongside magus, so the symlink is the only part
// of the shorthand a user still has to set up by hand.
const ShorthandName = "mgs"

func fileDigest(path string) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, in); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// placeInto probes the exact inode that will become active. A running process
// keeps its original executable, and a hard link remains available
// for explicit recovery. A failed probe never changes either path.
func placeInto(ctx context.Context, source io.Reader, target string, approve, probe func(string) error) error {
	before, err := os.Lstat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if before != nil && !before.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace non-regular file %s", target)
	}
	dir, base := filepath.Dir(target), filepath.Base(target)
	stage, err := os.MkdirTemp(dir, fmt.Sprintf(".%s-stage-*", base))
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	candidate := filepath.Join(stage, base)
	if err := stageBinary(candidate, source); err != nil {
		return err
	}
	// Approval can take arbitrarily long. Check the staged file again before
	// execution and under the install lock after the probe.
	var verify func() error
	if approve != nil {
		staged, err := os.Lstat(candidate)
		if err != nil {
			return err
		}
		digest, err := fileDigest(candidate)
		if err != nil {
			return err
		}
		if err := approve(digest); err != nil {
			return err
		}
		verify = func() error {
			current, err := os.Lstat(candidate)
			if err != nil {
				return err
			}
			if !current.Mode().IsRegular() || !os.SameFile(staged, current) {
				return fmt.Errorf("staged file was replaced after approval")
			}
			got, err := fileDigest(candidate)
			if err != nil {
				return err
			}
			if got != digest {
				return fmt.Errorf("staged file changed after approval")
			}
			return nil
		}
		if err := verify(); err != nil {
			return err
		}
	}
	if err := probe(candidate); err != nil {
		return err
	}
	state := filepath.Join(dir, fmt.Sprintf(".%s-upgrade", base))
	return file.WithLock(ctx, filepath.Join(state, "lock"), file.LockWait, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := os.Lstat(target)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if (before == nil) != (current == nil) || before != nil && !os.SameFile(before, current) {
			return fmt.Errorf("%s changed during verification, check the installed version before retrying", target)
		}
		if verify != nil {
			if err := verify(); err != nil {
				return err
			}
		}
		if current != nil {
			old := filepath.Join(stage, "previous")
			if err := os.Link(target, old); err != nil {
				return fmt.Errorf("retain %s for recovery: %w", target, err)
			}
			if err := os.Rename(old, filepath.Join(state, base)); err != nil {
				return err
			}
		}
		return os.Rename(candidate, target)
	})
}

func stageBinary(path string, source io.Reader) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, source)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

// RunningBinary returns the real path of the running binary. os.Executable
// reports the as-invoked path on macOS, so running this through an existing mgs
// link would otherwise point the new link at a link. EvalSymlinks pins it to the
// real file. It does not borrow ResolveTargetPath, which only the updater's build
// compiles in.
func RunningBinary() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}
	return exe, nil
}

// Shorthand is the link InstallShorthand left or found.
type Shorthand struct {
	Link    string
	Target  string
	Created bool
}

// InstallShorthand symlinks the shorthand to the running binary.
//
// A symlink beats a shell alias because it also resolves in scripts, Makefiles,
// and anything else that is not an interactive shell. It survives an update:
// selfupdate resolves symlinks before it swaps, so the real binary is replaced
// underneath a link that keeps pointing at it. dir empty means beside the binary.
func InstallShorthand(dir string, force bool) (Shorthand, error) {
	target, err := RunningBinary()
	if err != nil {
		return Shorthand{}, fmt.Errorf("magus self install-shorthand: %w", err)
	}

	name := ShorthandName
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	linkDir := dir
	if linkDir == "" {
		linkDir = filepath.Dir(target)
	}
	linkPath := filepath.Join(linkDir, name)

	if _, err := os.Lstat(linkPath); err == nil {
		if resolved, err := filepath.EvalSymlinks(linkPath); err == nil && resolved == target {
			return Shorthand{Link: linkPath, Target: target}, nil
		}
		if !force {
			return Shorthand{}, fmt.Errorf("%s already exists (use --force to replace it)", linkPath)
		}
		if err := os.Remove(linkPath); err != nil {
			return Shorthand{}, fmt.Errorf("magus self install-shorthand: replace %s: %w", linkPath, err)
		}
	}

	if err := os.Symlink(target, linkPath); err != nil {
		if runtime.GOOS == "windows" {
			return Shorthand{}, fmt.Errorf("magus self install-shorthand: create %s (Windows creates symlinks only in Developer Mode or an elevated shell): %w", linkPath, err)
		}
		return Shorthand{}, fmt.Errorf("magus self install-shorthand: create %s: %w", linkPath, err)
	}
	return Shorthand{Link: linkPath, Target: target, Created: true}, nil
}
