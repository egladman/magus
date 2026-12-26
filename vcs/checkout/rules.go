package checkout

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/libs/text/plural"
	"github.com/egladman/magus/vcs"
)

// Rules is the state around the checkouts that classifies each one: the repository's
// main checkout, the caller's, who made and uses each, and the processes.
type Rules struct {
	Main, Own string
	// Roots are the directories magus may remove a checkout from, whoever made it.
	Roots []string
	// MadeBy maps a checkout to the name of who made it.
	MadeBy map[string]string
	// UsedBy maps a checkout to the names of who is working in it now.
	UsedBy map[string][]string
	// PIDs maps a checkout to the processes working in it.
	PIDs       map[string][]string
	Now        time.Time
	KeepRecent time.Duration
}

// ownedRoots is magus's own checkout directories under cacheHome, then include.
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

// Managed reports whether path sits under a directory magus may remove a checkout from.
func (r Rules) Managed(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	if strings.Contains(path, "/.claude/worktrees/") {
		return true
	}
	return slices.ContainsFunc(r.Roots, func(root string) bool {
		return filepath.IsAbs(root) && below(path, filepath.Clean(root))
	})
}

// processesByTree assigns each process to its deepest checkout, a checkout nested inside
// the main one included. A sibling with the same prefix never counts.
func processesByTree(lsof string, trees []Worktree) (map[string][]string, error) {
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

// magusLocked reports the lock magus puts on every checkout it makes, on one it knows the maker of.
// That lock guards against `git worktree prune`, not against removal, so it keeps nothing.
func (r Rules) magusLocked(o Observation) bool {
	return o.Lock != nil && *o.Lock == vcs.CheckoutLockReason && r.MadeBy[o.Path] != ""
}

func (r Rules) kind(o Observation) Kind {
	switch {
	case o.Path == r.Main:
		return KindPrimary
	case r.MadeBy[o.Path] != "" || o.Lock != nil && *o.Lock == vcs.CheckoutLockReason:
		return KindMagus
	case r.Managed(o.Path):
		return KindManaged
	default:
		return KindOther
	}
}

// kindPolicy is the policy kind fixes: magus removes what it made or manages, and keeps
// the primary checkout and anything another tool made.
func kindPolicy(kind Kind) Policy {
	if kind == KindMagus || kind == KindManaged {
		return PolicyRemove
	}
	return PolicyKeep
}

// Record classifies o: its kind and policy, who is working in it and every protection
// that stops its removal now. It leaves KiB unmeasured.
func (r Rules) Record(o Observation) Checkout {
	kind := r.kind(o)
	c := Checkout{
		Path: o.Path, Kind: kind, Branch: o.Branch, Head: o.Head, MadeBy: r.MadeBy[o.Path],
		UsedBy: []string{}, Phase: PhaseUnused, Policy: kindPolicy(kind),
		Protections: []Protection{}, KiB: -1,
	}
	protect := func(key, why string) {
		c.Protections = append(c.Protections, Protection{Key: key, Reason: why})
	}
	if o.Path == r.Own {
		protect("own", "the caller's own checkout")
	}
	if o.Unborn() {
		protect("unborn", "the checkout has no HEAD commit")
	}
	if o.Dirty < 0 {
		protect("gone", "checkout or Git metadata missing")
	}
	if o.Lock != nil && !r.magusLocked(o) {
		reason := "locked"
		if *o.Lock != "" {
			reason += ": " + *o.Lock
		}
		protect("locked", reason)
	}
	if o.Dirty > 0 {
		protect("dirty", plural.Count(o.Dirty, "uncommitted file", "uncommitted files"))
	}
	if o.Unpublished > 0 {
		protect("unpublished", plural.Count(o.Unpublished, "commit", "commits")+" on no remote and not in the base")
	}
	for _, name := range r.UsedBy[o.Path] {
		c.UsedBy = append(c.UsedBy, name)
		protect("used", name+" is working in it")
	}
	if len(c.UsedBy) > 0 {
		c.Phase = PhaseUsed
	}
	if pids := r.PIDs[o.Path]; len(pids) != 0 {
		protect("process", "working directory of pid "+strings.Join(pids, ", "))
	}
	if o.Dirty >= 0 && !o.Unborn() {
		c.Touched = o.Touched.Unix()
		if idle := r.Now.Sub(o.Touched); idle < r.KeepRecent {
			protect("recent", fmt.Sprintf("touched %s ago, within --keep-recent", Age(idle)))
		}
	}
	return c
}

// Age is idle in minutes below two hours, in hours below two days, else in days.
func Age(idle time.Duration) string {
	switch {
	case idle < 2*time.Hour:
		return fmt.Sprintf("%dm", idle/time.Minute)
	case idle < 48*time.Hour:
		return fmt.Sprintf("%dh", idle/time.Hour)
	default:
		return fmt.Sprintf("%dd", idle/(24*time.Hour))
	}
}
