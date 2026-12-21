package disk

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

// Worktree is one stanza of git worktree list.
type Worktree struct {
	Path   string
	Branch string
	Tip    string
}

// ParseWorktrees reads ordinary porcelain or its unquoted -z form.
func ParseWorktrees(porcelain string) []Worktree {
	separator := "\n"
	if strings.ContainsRune(porcelain, 0) {
		separator = "\x00"
	}
	var trees []Worktree
	var tree Worktree
	for line := range strings.SplitSeq(porcelain+separator, separator) {
		switch {
		case strings.HasPrefix(line, "worktree "):
			tree.Path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "HEAD "):
			tree.Tip = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch refs/heads/"):
			tree.Branch = strings.TrimPrefix(line, "branch refs/heads/")
		case line == "detached":
			tree.Branch = "(detached)"
		case line == "" && tree.Path != "":
			trees = append(trees, tree)
			tree = Worktree{}
		}
	}
	if tree.Path != "" {
		trees = append(trees, tree)
	}
	return trees
}

// DisplayPath shortens paths inside the main checkout.
func DisplayPath(path, main string) string {
	if path == main {
		return "."
	}
	return strings.TrimPrefix(path, strings.TrimSuffix(main, "/")+"/")
}

// Status counts changed files and commits absent from all remotes.
// Dirty is -1 for a missing checkout.
type Status struct {
	Dirty    int
	Unpushed int
}

// Status reads a checkout without refreshing its index.
func (r *Reclaimer) Status(ctx context.Context, path string) (Status, error) {
	info, err := r.Stat(ctx, path)
	if errors.Is(err, fs.ErrNotExist) {
		return Status{Dirty: -1}, nil
	}
	if err != nil {
		return Status{}, err
	}
	if !info.IsDir() {
		return Status{}, fmt.Errorf("%q is not a worktree directory", path)
	}
	return r.status(ctx, path, "")
}

func (r *Reclaimer) status(ctx context.Context, path, base string) (Status, error) {
	text, err := r.git(ctx, path, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return Status{}, err
	}
	var st Status
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" {
			st.Dirty++
		}
	}
	args := []string{"rev-list", "--count", "HEAD", "--not", "--remotes"}
	if base != "" {
		args = append(args, base)
	}
	count, err := r.git(ctx, path, args...)
	if err != nil {
		return Status{}, err
	}
	st.Unpushed, err = strconv.Atoi(strings.TrimSpace(count))
	if err != nil || st.Unpushed < 0 {
		return Status{}, fmt.Errorf("invalid git rev-list count %q for %q", count, path)
	}
	return st, nil
}

func (r *Reclaimer) gitDir(ctx context.Context, path string) (string, error) {
	dot := filepath.Join(path, ".git")
	info, err := r.Stat(ctx, dot)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return dot, nil
	}
	text, err := r.ReadFile(ctx, dot)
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

func (r *Reclaimer) observe(ctx context.Context, tree Worktree, base string) (observed, error) {
	o := observed{Worktree: tree}
	info, err := r.Stat(ctx, tree.Path)
	if errors.Is(err, fs.ErrNotExist) {
		o.dirty = -1
		return o, nil
	}
	if err != nil {
		return o, err
	}
	if !info.IsDir() {
		return o, fmt.Errorf("%q is not a worktree directory", tree.Path)
	}
	dir, err := r.gitDir(ctx, tree.Path)
	if err != nil {
		return o, err
	}
	lock, err := r.ReadFile(ctx, filepath.Join(dir, "locked"))
	switch {
	case err == nil:
		reason := strings.TrimSpace(lock)
		o.locked = &reason
	case !errors.Is(err, fs.ErrNotExist):
		return o, err
	}
	st, err := r.status(ctx, tree.Path, base)
	if err != nil {
		return o, err
	}
	o.dirty, o.unique = st.Dirty, st.Unpushed
	o.touched = info.ModTime()
	for _, name := range []string{"index", "HEAD", "logs/HEAD"} {
		f, err := r.Stat(ctx, filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return o, err
		}
		if f.ModTime().After(o.touched) {
			o.touched = f.ModTime()
		}
	}
	o.identity = r.identity(info, dir, o.touched)
	return o, nil
}

func (r *Reclaimer) identity(info os.FileInfo, dir string, touched time.Time) string {
	ino, _, _ := file.Identity(info)
	return fmt.Sprintf("%q:%q:%q:%d:%d:%d", r.Root, r.Base, dir, ino, info.ModTime().UnixNano(), touched.UnixNano())
}
