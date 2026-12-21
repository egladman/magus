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

// worktree is one stanza of git worktree list.
type worktree struct {
	Path   string
	Branch string
	Tip    string
}

func (tree worktree) unborn() bool {
	return tree.Tip != "" && strings.Trim(tree.Tip, "0") == ""
}

// parseWorktrees reads ordinary porcelain or its unquoted -z form.
func parseWorktrees(porcelain string) []worktree {
	separator := "\n"
	if strings.ContainsRune(porcelain, 0) {
		separator = "\x00"
	}
	var trees []worktree
	var tree worktree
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
			tree = worktree{}
		}
	}
	if tree.Path != "" {
		trees = append(trees, tree)
	}
	return trees
}

// displayPath shortens paths inside the main checkout.
func displayPath(path, main string) string {
	if path == main {
		return "."
	}
	return strings.TrimPrefix(path, strings.TrimSuffix(main, "/")+"/")
}

// checkoutStatus counts changed files and commits absent from all remotes.
// Dirty is -1 for a missing checkout.
type checkoutStatus struct {
	Dirty    int
	Unpushed int
}

func (r *Reclaimer) status(ctx context.Context, path, base string) (checkoutStatus, error) {
	text, err := r.git(ctx, path, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return checkoutStatus{}, err
	}
	var st checkoutStatus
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
		return checkoutStatus{}, err
	}
	st.Unpushed, err = strconv.Atoi(strings.TrimSpace(count))
	if err != nil || st.Unpushed < 0 {
		return checkoutStatus{}, fmt.Errorf("invalid git rev-list count %q for %q", count, path)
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

func (r *Reclaimer) observe(ctx context.Context, tree worktree, base string) (observed, error) {
	o := observed{worktree: tree}
	if tree.unborn() {
		return o, nil
	}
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
	if errors.Is(err, fs.ErrNotExist) {
		o.dirty = -1
		return o, nil
	}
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
