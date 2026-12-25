package disk

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/libs/text/plural"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// Options are supplied by the caller independently of any rows it confirms.
type Options struct {
	KeepRecent time.Duration
	Include    []string
	Measure    bool
}

// Item records a decision and the observations it was based on. Identity and
// Touched travel with a confirmation, outside the script's JSON report.
type Item struct {
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	Class    string   `json:"class"`
	Reasons  []string `json:"reasons"`
	Keys     []string `json:"keys"`
	KiB      int64    `json:"kib" buzz:"kib"`
	Caches   []Cache  `json:"caches"`
	Path     string   `json:"path"`
	Branch   string   `json:"branch"`
	Tip      string   `json:"tip"`
	Identity string   `json:"-" buzz:"identity"`
	Touched  float64  `json:"-" buzz:"touched"`
	Result   string   `json:"result"`
}

type observed struct {
	worktree
	dirty, unique int
	locked        *string
	touched       time.Time
	identity      string
}

type policy struct {
	main, own  string
	roots      []string
	made       map[string]bool
	leases     map[string][]string
	pids       map[string][]string
	now        time.Time
	keepRecent time.Duration
}

func ownedRoots(cacheHome string, include []string) []string {
	var roots []string
	if filepath.IsAbs(cacheHome) {
		roots = append(roots, filepath.Join(cacheHome, "magus", "tmp"), filepath.Join(cacheHome, "magus", "checkouts"))
	}
	return append(roots, include...)
}

func below(path, root string) bool {
	prefix := strings.TrimSuffix(root, "/") + "/"
	return strings.HasPrefix(path, prefix)
}

func owns(path string, roots []string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	if strings.Contains(path, "/.claude/worktrees/") {
		return true
	}
	return slices.ContainsFunc(roots, func(root string) bool {
		return filepath.IsAbs(root) && below(path, filepath.Clean(root))
	})
}

// madeCheckouts holds every standing checkout a job's fork made, wherever it sits.
// The job store's record, not the path, says magus owns it.
func madeCheckouts(list types.JobList) map[string]bool {
	made := make(map[string]bool)
	for _, j := range list.Jobs {
		if wt := j.Worktree; wt.Standing() && wt.Made && filepath.IsAbs(wt.Root) {
			made[filepath.Clean(wt.Root)] = true
		}
	}
	return made
}

func liveLeases(list types.JobList) map[string][]string {
	leases := make(map[string][]string)
	for _, j := range list.Jobs {
		if j.CheckoutRoot != "" && j.State.Live() {
			root := filepath.Clean(j.CheckoutRoot)
			leases[root] = append(leases[root], fmt.Sprintf("%s (%s)", j.ID, j.State))
		}
	}
	return leases
}

// Assign each process to its deepest worktree, including worktrees nested
// inside the main one. A sibling with the same prefix never counts.
func processesByTree(lsof string, trees []worktree) (map[string][]string, error) {
	pids := make(map[string][]string)
	var pid string
	seen := false
	for line := range strings.SplitSeq(lsof, "\n") {
		if strings.HasPrefix(line, "p") {
			pid = line[1:]
			continue
		}
		dir, ok := strings.CutPrefix(line, "n")
		if !ok || pid == "" || !filepath.IsAbs(dir) {
			continue
		}
		seen = true
		var best string
		for _, tree := range trees {
			if len(tree.Path) > len(best) && (dir == tree.Path || below(dir, tree.Path)) {
				best = tree.Path
			}
		}
		if best != "" && !slices.Contains(pids[best], pid) {
			pids[best] = append(pids[best], pid)
		}
	}
	if !seen {
		return nil, fmt.Errorf("lsof returned no working directories")
	}
	return pids, nil
}

// magusLocked reports the lock magus puts on every checkout it makes, on one a row made.
// That lock guards against `git worktree prune`, not against removal, so it keeps nothing.
func (p policy) magusLocked(o observed) bool {
	return o.locked != nil && *o.locked == vcs.CheckoutLockReason && p.made[o.Path]
}

func (p policy) classify(o observed) Item {
	item := Item{
		Kind: "worktree", Class: "removable", Name: displayPath(o.Path, p.main),
		Path: o.Path, Branch: o.Branch, Tip: o.Tip, Identity: o.identity,
		KiB: -1, Caches: []Cache{}, Keys: []string{},
	}
	keep := func(key, why string) {
		item.Class = "keep"
		item.Keys = append(item.Keys, key)
		item.Reasons = append(item.Reasons, why)
	}
	if o.Path == p.main {
		keep("main", "the main worktree, which holds the repository")
	}
	if o.Path == p.own {
		keep("own", "the caller's own checkout")
	}
	if !owns(o.Path, p.roots) && !p.made[o.Path] {
		keep("foreign", "outside the managed worktree directories and made by no job's fork; --include <root> names another")
	}
	if o.unborn() {
		keep("unborn", "the checkout has no HEAD commit")
	}
	if o.dirty < 0 {
		keep("gone", "checkout or Git metadata missing")
	}
	if o.locked != nil && !p.magusLocked(o) {
		reason := "locked"
		if *o.locked != "" {
			reason += ": " + *o.locked
		}
		keep("locked", reason)
	}
	if o.dirty > 0 {
		keep("dirty", plural.Count(o.dirty, "uncommitted file", "uncommitted files"))
	}
	if o.unique > 0 {
		keep("unique", plural.Count(o.unique, "commit", "commits")+" on no remote and not in the base")
	}
	for _, lease := range p.leases[o.Path] {
		keep("lease", "live job "+lease)
	}
	if pids := p.pids[o.Path]; len(pids) != 0 {
		keep("process", "working directory of pid "+strings.Join(pids, ", "))
	}
	idle := p.now.Sub(o.touched)
	if o.dirty >= 0 && !o.unborn() {
		item.Touched = float64(o.touched.UnixMilli())
		if idle < p.keepRecent {
			keep("recent", fmt.Sprintf("touched %s ago, within --keep-recent", age(idle)))
		}
	}
	if item.Class == "removable" {
		if guardLine(p.own, o.Path) == "" {
			keep("quoting", "its path needs shell quoting, which the guard check does not cover")
		} else {
			item.Reasons = []string{"clean, every commit on a remote or the base, no live job, process or lock, untouched for " + age(idle)}
		}
	}
	return item
}
