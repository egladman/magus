package disk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/vcs/checkout"
)

var guardPath = regexp.MustCompile(`^/[a-zA-Z0-9/._-]+$`)

func guardLine(root, path string) string {
	if !guardPath.MatchString(root) || !guardPath.MatchString(path) {
		return ""
	}
	return fmt.Sprintf("git -C %s worktree remove %s", root, path)
}

type candidate struct {
	kind, path, branch, tip, identity string
}

func (it Item) candidate() candidate {
	return candidate{it.Kind, it.Path, it.Branch, it.Tip, it.Identity}
}

// Apply accepts confirmations, never commands. Only rows still in a new
// plan for the caller's options can run, and only with the new plan's data.
func (r *Reclaimer) Apply(ctx context.Context, opts Options, requested []Item) ([]Item, error) {
	opts.Measure = false
	items, err := r.Plan(ctx, opts)
	if err != nil {
		return nil, err
	}
	current := make(map[candidate]Item)
	for _, it := range items {
		current[it.candidate()] = it
	}
	done := slices.Clone(requested)
	for i, it := range done {
		done[i].Result = ""
		if it.Class != "removable" {
			continue
		}
		fresh, ok := current[it.candidate()]
		delete(current, it.candidate())
		switch {
		case !ok || it.Name != fresh.Name:
			done[i].Result = "skipped: no matching candidate in the current plan"
		case fresh.Class != "removable":
			done[i].Result = "skipped: " + strings.Join(fresh.Reasons, "; ")
		default:
			fresh.KiB, fresh.Caches = it.KiB, it.Caches
			done[i] = fresh
		}
	}
	r.apply(ctx, opts, done)
	return done, nil
}

// Chunk takes at most two of the oldest eligible worktrees. It returns the
// full survey, including unselected and protected rows, for the tick report.
func (r *Reclaimer) Chunk(ctx context.Context) ([]Item, error) {
	opts := Options{KeepRecent: 2 * time.Hour}
	items, err := r.Plan(ctx, opts)
	if err != nil {
		return nil, err
	}
	picked := pickChunk(items, 2)
	r.apply(ctx, opts, picked)
	results := make(map[candidate]string)
	for _, it := range picked {
		results[it.candidate()] = it.Result
	}
	for i, it := range items {
		items[i].Result = results[it.candidate()]
	}
	return items, nil
}

func pickChunk(items []Item, limit int) []Item {
	var picked []Item
	for _, it := range items {
		if it.Kind == "worktree" && it.Class == "removable" {
			picked = append(picked, it)
		}
	}
	slices.SortStableFunc(picked, func(a, b Item) int { return cmp.Compare(a.Touched, b.Touched) })
	picked = picked[:min(limit, len(picked))]
	paths := map[string]bool{"": true}
	for _, it := range picked {
		paths[it.Path] = true
	}
	for _, it := range items {
		if it.Kind == "branch" && it.Class == "removable" && paths[it.Path] {
			picked = append(picked, it)
		}
	}
	return picked
}

func (r *Reclaimer) apply(ctx context.Context, opts Options, items []Item) {
	removed := make(map[string]string)
	for i, it := range items {
		if it.Kind == "worktree" && it.Class == "removable" && it.Result == "" {
			items[i].Result = r.remove(ctx, opts, it)
			if items[i].Result == "removed" {
				removed[it.Path] = it.Branch
			}
		}
	}
	for i, it := range items {
		if it.Kind != "branch" || it.Class != "removable" || it.Result != "" {
			continue
		}
		if it.Path != "" && removed[it.Path] != it.Branch {
			items[i].Result = "skipped: its worktree was not removed"
			continue
		}
		items[i].Result = r.deleteBranch(ctx, it)
	}
}

func (r *Reclaimer) remove(ctx context.Context, opts Options, it Item) string {
	line := guardLine(r.Root, it.Path)
	if line == "" || r.Guard == nil {
		return "skipped: no guard check available"
	}
	if err := ctx.Err(); err != nil {
		return "skipped: " + err.Error()
	}
	if err := r.Guard(ctx, r.Root, line); err != nil {
		return "refused by the guard: " + err.Error()
	}
	// The guard can take time. Recheck the identity, protections and holders
	// after it returns, immediately before the non-forced git operation.
	o, err := r.recheck(ctx, opts, it)
	if err != nil {
		return "skipped: " + err.Error()
	}
	held, err := r.otherRef(ctx, it.Tip, "")
	if err != nil {
		return "skipped: " + err.Error()
	}
	if held == "" {
		return fmt.Sprintf("skipped: no ref holds its head %s", it.Tip)
	}
	// Only magus's own lock on a checkout a row made survives the recheck. Git refuses
	// to remove a locked tree, and forcing would also drop its uncommitted work.
	if o.Lock != nil {
		if _, err := r.git(ctx, r.Root, "worktree", "unlock", it.Path); err != nil {
			return "failed: " + err.Error()
		}
	}
	if _, err := r.git(ctx, r.Root, "worktree", "remove", it.Path); err != nil {
		if o.Lock != nil {
			if _, relock := r.git(ctx, r.Root, "worktree", "lock", "--reason", *o.Lock, it.Path); relock != nil {
				return fmt.Sprintf("failed: %v, and relocking it failed: %v", err, relock)
			}
		}
		return "failed: " + err.Error()
	}
	return "removed"
}

func (r *Reclaimer) recheck(ctx context.Context, opts Options, it Item) (checkout.Observation, error) {
	s := r.survey()
	trees, err := s.Worktrees(ctx)
	if err != nil {
		return checkout.Observation{}, err
	}
	i := slices.IndexFunc(trees, func(t checkout.Worktree) bool { return t.Path == it.Path })
	if i < 0 || trees[i].Branch != it.Branch || trees[i].Head != it.Tip {
		return checkout.Observation{}, errors.New("worktree identity changed")
	}
	base, err := s.ResolveBase(ctx)
	if err != nil {
		return checkout.Observation{}, err
	}
	o, err := s.Observe(ctx, trees[i], base)
	if err != nil {
		return checkout.Observation{}, err
	}
	rules, err := s.Rules(ctx, trees, opts.Include, opts.KeepRecent)
	if err != nil {
		return checkout.Observation{}, err
	}
	current := classify(rules, o)
	if current.Class != "removable" {
		return checkout.Observation{}, fmt.Errorf("now protected: %s", strings.Join(current.Reasons, "; "))
	}
	if current.Identity != it.Identity {
		return checkout.Observation{}, errors.New("worktree identity changed")
	}
	return o, nil
}

// otherRef names a ref other than except that reaches tip, "" for none. A commit only a
// reflog reaches is one gc drops.
func (r *Reclaimer) otherRef(ctx context.Context, tip, except string) (string, error) {
	out, err := r.git(ctx, r.Root, "for-each-ref", "--format=%(refname)", "--contains", tip)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(out, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] != except {
			return fields[0], nil
		}
	}
	return "", nil
}

func (r *Reclaimer) deleteBranch(ctx context.Context, it Item) string {
	s := r.survey()
	base, err := s.ResolveBase(ctx)
	if err != nil {
		return "skipped: " + err.Error()
	}
	trees, err := s.Worktrees(ctx)
	if err != nil {
		return "skipped: " + err.Error()
	}
	// With no removable holders, even a newly checked-out matching tip
	// cannot pass. Git's compare-and-delete then protects a concurrent push.
	branches, err := r.branches(ctx, base, trees, nil)
	if err != nil {
		return "skipped: " + err.Error()
	}
	if !slices.ContainsFunc(branches, func(b Item) bool { return b.Branch == it.Branch && b.Tip == it.Tip }) {
		return "skipped: branch changed, held or no longer merged"
	}
	held, err := r.otherRef(ctx, it.Tip, "refs/heads/"+it.Branch)
	if err != nil {
		return "skipped: " + err.Error()
	}
	if held == "" {
		return fmt.Sprintf("skipped: no other ref holds %s, so deleting the branch would leave it to the reflog", it.Tip)
	}
	if _, err := r.git(ctx, r.Root, "update-ref", "--no-deref", "-d", "refs/heads/"+it.Branch, it.Tip); err != nil {
		return "failed: " + err.Error()
	}
	return "deleted"
}
