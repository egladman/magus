package disk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/types"
)

// Reclaimer observes the caller's repository through the same checked host
// operations used by the scripts. Git returns stdout and exit status. Stat
// checks the entry itself, without following a final symlink.
type Reclaimer struct {
	Root      string
	Base      string
	CacheHome string
	Git       func(context.Context, []string, string) (string, int, error)
	Processes func(context.Context) (string, error)
	Usage     func(context.Context, string) (int64, error)
	Jobs      func(context.Context) (types.JobList, error)
	Guard     func(context.Context, string, string) error
	Stat      func(context.Context, string) (os.FileInfo, error)
	ReadFile  func(context.Context, string) (string, error)
}

func (r *Reclaimer) git(ctx context.Context, dir string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	text, code, err := r.Git(ctx, args, dir)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git %s in %q exited %d", args[0], dir, code)
	}
	return text, nil
}

// Resolve the base to an object ID so git never parses a caller's revision
// as an option. With no such base, only remote refs can protect a commit.
func (r *Reclaimer) base(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil || r.Base == "" {
		return "", err
	}
	text, code, err := r.Git(ctx, []string{"rev-parse", "--verify", "--quiet", "--end-of-options", r.Base + "^0"}, r.Root)
	if err != nil {
		return "", err
	}
	if code == 1 {
		return "", nil
	}
	if code != 0 || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("cannot verify base %q (git exited %d)", r.Base, code)
	}
	return strings.TrimSpace(text), nil
}

func (r *Reclaimer) worktrees(ctx context.Context) ([]worktree, error) {
	text, err := r.git(ctx, r.Root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	trees := parseWorktrees(text)
	own := false
	for _, t := range trees {
		if !filepath.IsAbs(t.Path) || t.Tip == "" || t.Branch == "" {
			return nil, fmt.Errorf("incomplete worktree record for %q", t.Path)
		}
		if t.Path == r.Root {
			own = true
		}
	}
	if !own {
		return nil, fmt.Errorf("git worktree list did not include the caller's checkout %q", r.Root)
	}
	return trees, nil
}

func (r *Reclaimer) protections(ctx context.Context, opts Options, trees []worktree) (policy, error) {
	if err := ctx.Err(); err != nil {
		return policy{}, err
	}
	jobs, err := r.Jobs(ctx)
	if err != nil {
		return policy{}, fmt.Errorf("read worktree leases: %w", err)
	}
	cwds, err := r.Processes(ctx)
	if err != nil {
		return policy{}, fmt.Errorf("read process working directories: %w", err)
	}
	pids, err := processesByTree(cwds, trees)
	if err != nil {
		return policy{}, err
	}
	return policy{
		main: trees[0].Path, own: r.Root, roots: ownedRoots(r.CacheHome, opts.Include),
		made: madeCheckouts(jobs), leases: liveLeases(jobs), pids: pids, now: time.Now(), keepRecent: opts.KeepRecent,
	}, nil
}

// Plan ranks candidates by size and retains every protected worktree with
// its reasons. Reading the plan never authorizes a removal.
func (r *Reclaimer) Plan(ctx context.Context, opts Options) ([]Item, error) {
	if opts.KeepRecent < 0 {
		return nil, errors.New("keep-recent must be nonnegative")
	}
	trees, err := r.worktrees(ctx)
	if err != nil {
		return nil, err
	}
	base, err := r.base(ctx)
	if err != nil {
		return nil, err
	}
	p, err := r.protections(ctx, opts, trees)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(trees))
	removable := make(map[string]bool)
	for _, tree := range trees {
		o, err := r.observe(ctx, tree, base)
		if err != nil {
			return nil, fmt.Errorf("inspect worktree %q: %w", tree.Path, err)
		}
		item := p.classify(o)
		if item.Class == "removable" {
			removable[item.Path] = true
			if opts.Measure {
				if err := r.measure(ctx, &item); err != nil {
					return nil, err
				}
			}
		}
		items = append(items, item)
	}
	branches, err := r.branches(ctx, base, trees, removable)
	if err != nil {
		return nil, err
	}
	items = append(items, branches...)
	slices.SortFunc(items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(b.KiB, a.KiB), cmp.Compare(b.Class, a.Class), cmp.Compare(a.Name, b.Name))
	})
	return items, nil
}

// Compare object IDs directly. A decorated log can quote, shorten or omit
// names and cannot distinguish a comma in a branch name from a separator.
func (r *Reclaimer) branches(ctx context.Context, base string, trees []worktree, removable map[string]bool) ([]Item, error) {
	refs, err := r.git(ctx, r.Root, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", "refs/heads/worktree-agent-*", "refs/heads/agent-*")
	if err != nil || refs == "" {
		return nil, err
	}
	args := []string{"rev-list", "--branches=worktree-agent-*", "--branches=agent-*", "--not", "--remotes"}
	if base != "" {
		args = append(args, base)
	}
	log, err := r.git(ctx, r.Root, args...)
	if err != nil {
		return nil, err
	}
	unique := make(map[string]bool)
	for oid := range strings.SplitSeq(log, "\n") {
		unique[oid] = true
	}
	var items []Item
	for line := range strings.SplitSeq(refs, "\n") {
		parts := strings.Fields(line)
		if len(parts) != 2 || unique[parts[1]] {
			continue
		}
		name := strings.TrimPrefix(parts[0], "refs/heads/")
		if !strings.HasPrefix(name, "agent-") && !strings.HasPrefix(name, "worktree-agent-") {
			continue
		}
		holder := ""
		for _, t := range trees {
			if t.Branch != name {
				continue
			}
			if holder != "" || t.Tip != parts[1] || !removable[t.Path] {
				holder = "-"
				break
			}
			holder = t.Path
		}
		if holder == "-" {
			continue
		}
		why := "no worktree holds it"
		if holder != "" {
			why = "its worktree is removed by this plan"
		}
		items = append(items, Item{
			Kind: "branch", Class: "removable", Name: name, Branch: name, Tip: parts[1], Path: holder,
			Identity: fmt.Sprintf("%q:%q:%s", r.Root, r.Base, parts[1]),
			Keys:     []string{}, Caches: []Cache{}, Reasons: []string{why + "; every commit is on a remote or the base"},
		})
	}
	return items, nil
}
