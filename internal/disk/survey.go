package disk

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/egladman/magus/vcs/checkout"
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
	// MadeBy and UsedBy are [checkout.Survey]'s, read again before each removal.
	MadeBy   func(context.Context) (map[string]string, error)
	UsedBy   func(context.Context) (map[string][]string, error)
	Guard    func(context.Context, string, string) error
	Stat     func(context.Context, string) (os.FileInfo, error)
	ReadFile func(context.Context, string) (string, error)
}

// survey reads checkouts through the reclaimer's own host operations.
func (r *Reclaimer) survey() *checkout.Survey {
	return &checkout.Survey{
		Root: r.Root, Base: r.Base, CacheHome: r.CacheHome,
		Git: r.Git, Processes: r.Processes, Usage: r.Usage, MadeBy: r.MadeBy, UsedBy: r.UsedBy, Stat: r.Stat, ReadFile: r.ReadFile,
	}
}

func (r *Reclaimer) git(ctx context.Context, dir string, args ...string) (string, error) {
	return r.survey().Run(ctx, dir, args...)
}

// Plan ranks candidates by size and retains every protected worktree with
// its reasons. Reading the plan never authorizes a removal.
func (r *Reclaimer) Plan(ctx context.Context, opts Options) ([]Item, error) {
	s := r.survey()
	trees, err := s.Worktrees(ctx)
	if err != nil {
		return nil, err
	}
	base, err := s.ResolveBase(ctx)
	if err != nil {
		return nil, err
	}
	rules, err := s.Rules(ctx, trees, opts.Include, opts.KeepRecent)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(trees))
	removable := make(map[string]bool)
	for _, tree := range trees {
		if tree.Bare {
			continue
		}
		o, err := s.Observe(ctx, tree, base)
		if err != nil {
			return nil, fmt.Errorf("inspect worktree %q: %w", tree.Path, err)
		}
		item := classify(rules, o)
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
func (r *Reclaimer) branches(ctx context.Context, base string, trees []checkout.Worktree, removable map[string]bool) ([]Item, error) {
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
			if holder != "" || t.Head != parts[1] || !removable[t.Path] {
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
