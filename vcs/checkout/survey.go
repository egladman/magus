package checkout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/vcs"
)

// Survey reads the caller's repository through host operations the caller checks. Git
// returns stdout and exit status. Stat reads the entry itself, never following a final
// symlink.
type Survey struct {
	// Root is the caller's own checkout.
	Root string
	// Base is the revision whose commits count as published, "" for remote refs alone.
	Base      string
	CacheHome string
	Git       func(context.Context, []string, string) (string, int, error)
	Processes func(context.Context) (string, error)
	Usage     func(context.Context, string) (int64, error)
	// MadeBy maps a checkout to the name of who made it, and UsedBy to the names of who is
	// working in it now. Both are required.
	MadeBy   func(context.Context) (map[string]string, error)
	UsedBy   func(context.Context) (map[string][]string, error)
	Stat     func(context.Context, string) (os.FileInfo, error)
	ReadFile func(context.Context, string) (string, error)
}

// Run runs git in dir and returns its stdout. A nonzero exit is an error.
func (s *Survey) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	text, code, err := s.Git(ctx, args, dir)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git %s in %q exited %d", args[0], dir, code)
	}
	return text, nil
}

// ResolveBase resolves Base to an object ID so git never parses a caller's revision as
// an option. With no such base it returns "", and only remote refs protect a commit.
func (s *Survey) ResolveBase(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil || s.Base == "" {
		return "", err
	}
	text, code, err := s.Git(ctx, []string{"rev-parse", "--verify", "--quiet", "--end-of-options", s.Base + "^0"}, s.Root)
	if err != nil {
		return "", err
	}
	if code == 1 {
		return "", nil
	}
	if code != 0 || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("cannot verify base %q (git exited %d)", s.Base, code)
	}
	return strings.TrimSpace(text), nil
}

// Worktrees lists what the repository registers, the main one first, a bare repository
// included. A listing without the caller's own checkout is an error.
func (s *Survey) Worktrees(ctx context.Context) ([]Worktree, error) {
	text, err := s.Run(ctx, s.Root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var trees []Worktree
	for _, c := range vcs.ParseWorktreeList(text) {
		trees = append(trees, Worktree{Path: c.Root, Branch: c.Branch, Head: c.Head, Bare: c.Bare})
	}
	own := false
	for _, t := range trees {
		if !filepath.IsAbs(t.Path) {
			return nil, fmt.Errorf("incomplete worktree record for %q", t.Path)
		}
		if t.Path == s.Root {
			own = true
		}
	}
	if !own {
		return nil, fmt.Errorf("git worktree list did not include the caller's checkout %q", s.Root)
	}
	return trees, nil
}

// Rules reads who made and uses trees, and the process working directories. include
// names more directories magus may remove from; keepRecent protects a checkout touched
// within it, and 0 protects none for being recent.
func (s *Survey) Rules(ctx context.Context, trees []Worktree, include []string, keepRecent time.Duration) (Rules, error) {
	if err := ctx.Err(); err != nil {
		return Rules{}, err
	}
	if keepRecent < 0 {
		return Rules{}, errors.New("keep-recent must be nonnegative")
	}
	if s.MadeBy == nil || s.UsedBy == nil {
		return Rules{}, errors.New("a survey needs MadeBy and UsedBy to say who made and uses a checkout")
	}
	madeBy, err := s.MadeBy(ctx)
	if err != nil {
		return Rules{}, fmt.Errorf("read who made the checkouts: %w", err)
	}
	usedBy, err := s.UsedBy(ctx)
	if err != nil {
		return Rules{}, fmt.Errorf("read who uses the checkouts: %w", err)
	}
	cwds, err := s.Processes(ctx)
	if err != nil {
		return Rules{}, fmt.Errorf("read process working directories: %w", err)
	}
	pids, err := processesByTree(cwds, trees)
	if err != nil {
		return Rules{}, err
	}
	return Rules{
		Main: trees[0].Path, Own: s.Root, Roots: ownedRoots(s.CacheHome, include),
		MadeBy: madeBy, UsedBy: usedBy, PIDs: pids, Now: time.Now(), KeepRecent: keepRecent,
	}, nil
}

// List reads the record of every checkout opts selects, in git's order. Each path in
// opts.Paths must be absolute and clean.
func (s *Survey) List(ctx context.Context, opts ListOptions) ([]Checkout, error) {
	all, err := s.Worktrees(ctx)
	if err != nil {
		return nil, err
	}
	trees := slices.DeleteFunc(slices.Clone(all), func(t Worktree) bool { return t.Bare })
	if len(opts.Paths) > 0 {
		if trees, err = selectTrees(trees, opts.Paths); err != nil {
			return nil, err
		}
	}
	rules, err := s.Rules(ctx, all, nil, 0)
	if err != nil {
		return nil, err
	}
	base, err := s.ResolveBase(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Checkout, 0, len(trees))
	for _, tree := range trees {
		o, err := s.Observe(ctx, tree, base)
		if err != nil {
			return nil, fmt.Errorf("inspect worktree %q: %w", tree.Path, err)
		}
		c := rules.Record(o)
		if opts.Measure && o.Dirty >= 0 && !o.Unborn() {
			if c.KiB, err = s.Usage(ctx, c.Path); err != nil {
				return nil, err
			}
		}
		out = append(out, c)
	}
	return out, nil
}

func selectTrees(trees []Worktree, paths []string) ([]Worktree, error) {
	var picked []Worktree
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, fmt.Errorf("checkout path %q is not absolute and clean", path)
		}
		i := slices.IndexFunc(trees, func(t Worktree) bool { return t.Path == path })
		if i < 0 {
			return nil, fmt.Errorf("no checkout is registered at %s: `git worktree list` names every one", path)
		}
		if !slices.Contains(picked, trees[i]) {
			picked = append(picked, trees[i])
		}
	}
	return picked, nil
}
