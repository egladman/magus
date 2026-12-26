package checkout

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/file"
)

// Worktree is one checkout as git registers it.
type Worktree struct {
	Path string
	// Branch is "" for a detached head.
	Branch string
	// Head is "" for a checkout with no commit yet.
	Head string
	// Bare marks a repository with no working tree, which is no checkout to record.
	Bare bool
}

// Unborn reports a checkout with no HEAD commit.
func (tree Worktree) Unborn() bool {
	return tree.Head == "" && !tree.Bare
}

// Observation is one checkout as a survey read it from disk.
type Observation struct {
	Worktree
	// Dirty counts changed files, -1 for a checkout or Git metadata that is missing.
	Dirty int
	// Unpublished counts commits on no remote and not in the base.
	Unpublished int
	// Lock is the lock reason, nil for an unlocked checkout.
	Lock    *string
	Touched time.Time
	// Identity binds a later removal to this observation: the directory, its inode and
	// its times. It changes when anything a protection reads may have changed.
	Identity string
}

type status struct {
	dirty, unpublished int
}

func (s *Survey) status(ctx context.Context, path, base string) (status, error) {
	text, err := s.Run(ctx, path, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return status{}, err
	}
	var st status
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" {
			st.dirty++
		}
	}
	args := []string{"rev-list", "--count", "HEAD", "--not", "--remotes"}
	if base != "" {
		args = append(args, base)
	}
	count, err := s.Run(ctx, path, args...)
	if err != nil {
		return status{}, err
	}
	st.unpublished, err = strconv.Atoi(strings.TrimSpace(count))
	if err != nil || st.unpublished < 0 {
		return status{}, fmt.Errorf("invalid git rev-list count %q for %q", count, path)
	}
	return st, nil
}

func (s *Survey) gitDir(ctx context.Context, path string) (string, error) {
	dot := filepath.Join(path, ".git")
	info, err := s.Stat(ctx, dot)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return dot, nil
	}
	text, err := s.ReadFile(ctx, dot)
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(text), "gitdir: ")
	if !ok || dir == "" {
		return "", fmt.Errorf("invalid gitdir in %q", dot)
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(path, dir)
	}
	return dir, nil
}

// Observe reads tree's state from disk. base is a resolved object ID, "" for none.
func (s *Survey) Observe(ctx context.Context, tree Worktree, base string) (Observation, error) {
	o := Observation{Worktree: tree}
	if tree.Unborn() {
		return o, nil
	}
	info, err := s.Stat(ctx, tree.Path)
	if errors.Is(err, fs.ErrNotExist) {
		o.Dirty = -1
		return o, nil
	}
	if err != nil {
		return o, err
	}
	if !info.IsDir() {
		return o, fmt.Errorf("%q is not a worktree directory", tree.Path)
	}
	dir, err := s.gitDir(ctx, tree.Path)
	if errors.Is(err, fs.ErrNotExist) {
		o.Dirty = -1
		return o, nil
	}
	if err != nil {
		return o, err
	}
	lock, err := s.ReadFile(ctx, filepath.Join(dir, "locked"))
	switch {
	case err == nil:
		reason := strings.TrimSpace(lock)
		o.Lock = &reason
	case !errors.Is(err, fs.ErrNotExist):
		return o, err
	}
	st, err := s.status(ctx, tree.Path, base)
	if err != nil {
		return o, err
	}
	o.Dirty, o.Unpublished = st.dirty, st.unpublished
	o.Touched = info.ModTime()
	for _, name := range []string{"index", "HEAD", "logs/HEAD"} {
		f, err := s.Stat(ctx, filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return o, err
		}
		if f.ModTime().After(o.Touched) {
			o.Touched = f.ModTime()
		}
	}
	o.Identity = s.identity(info, dir, o.Touched)
	return o, nil
}

func (s *Survey) identity(info os.FileInfo, dir string, touched time.Time) string {
	ino, _, _ := file.Identity(info)
	return fmt.Sprintf("%q:%q:%q:%d:%d:%d", s.Root, s.Base, dir, ino, info.ModTime().UnixNano(), touched.UnixNano())
}
