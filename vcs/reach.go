package vcs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/egladman/magus/types"
)

// ReachRule names the rule that found a base holding a tip's changes.
type ReachRule string

const (
	// ReachSame is every path the tip changed reading the same at the base.
	ReachSame ReachRule = "same"
	// ReachMerge is merging the tip onto the base changing nothing.
	ReachMerge ReachRule = "merge"
	// ReachCommit is one base commit since the split reading as the tip on every
	// path it changed: a squash the base edited since.
	ReachCommit ReachRule = "commit"
)

// Reach is whether a base holds what a tip changed, as [Reached] answers it.
type Reach struct {
	// Held is true when one of the rules found the tip's changes in the base.
	Held bool
	// By is the rule that found them, and empty when Held is false.
	By ReachRule
	// Differ is the paths the tip changed that read otherwise at the base,
	// sorted. A tip held by a merge or a commit still lists them.
	Differ []string
	// Missing counts the tip's commits the base lacks: at least one when Held
	// is false, zero when it is true.
	Missing int
}

// ReachOption narrows what [Reached] measures.
type ReachOption func(*reachOptions)

type reachOptions struct {
	since string
}

// Since measures the tip's changes from rev rather than from its split with
// the base, as a job's checkpoint on a stacked branch needs. It applies only
// when rev is an ancestor of the tip that the base lacks, and the tip changed
// files since.
func Since(rev string) ReachOption {
	return func(o *reachOptions) { o.since = rev }
}

// reachReader is what [Reached] reads.
type reachReader interface {
	revisionReader
	types.RangeReporter
	types.AncestryReporter
	MergeTrees(ctx context.Context, root string, m types.TreeMerge) (types.TreeMergeResult, error)
}

// Reached reports whether base holds what tip changed, by content. The first
// rule that holds answers: the changed paths read the same; else merging tip
// changes nothing; else one base commit reads as tip.
//
// A backend that cannot merge skips the second rule. If no other rule holds,
// the error wraps [types.ErrVCSUnsupported] beside the Reach the others gave.
func Reached(ctx context.Context, r reachReader, dir, base, tip string, opts ...ReachOption) (Reach, error) {
	var o reachOptions
	for _, opt := range opts {
		opt(&o)
	}
	since, err := ownWorkStart(ctx, r, dir, base, tip, o.since)
	if err != nil {
		return Reach{}, err
	}
	paths, err := r.RangeFiles(ctx, dir, cmp.Or(since, base), tip, nil)
	if err == nil && since != "" && len(paths) == 0 {
		since = ""
		paths, err = r.RangeFiles(ctx, dir, base, tip, nil)
	}
	if err != nil {
		return Reach{}, err
	}
	if len(paths) == 0 {
		return Reach{Held: true, By: ReachSame}, nil
	}
	differ, err := DifferingPaths(ctx, r, dir, base, tip, paths)
	if err != nil {
		return Reach{}, err
	}
	if len(differ) == 0 {
		return Reach{Held: true, By: ReachSame}, nil
	}
	slices.Sort(differ)
	merged, declined := mergeChangesNothing(ctx, r, dir, since, base, tip)
	if declined != nil && !errors.Is(declined, types.ErrVCSUnsupported) {
		return Reach{}, declined
	}
	if merged {
		return Reach{Held: true, By: ReachMerge, Differ: differ}, nil
	}
	byCommit, err := baseCommitReadsAsTip(ctx, r, dir, base, tip, paths)
	if err != nil {
		return Reach{}, err
	}
	if byCommit {
		return Reach{Held: true, By: ReachCommit, Differ: differ}, nil
	}
	commits, err := r.RangeCommits(ctx, dir, cmp.Or(since, base), tip, nil)
	if err != nil {
		return Reach{}, err
	}
	reach := Reach{Differ: differ, Missing: max(1, len(commits))}
	if declined != nil {
		return reach, fmt.Errorf("merge %s onto %s: %w", tip, base, declined)
	}
	return reach, nil
}

// ownWorkStart is since when tip's own work starts there. It is "" when tip
// is measured from its split: base already holds since, or tip does not.
func ownWorkStart(ctx context.Context, r reachReader, dir, base, tip, since string) (string, error) {
	if since == "" || since == tip {
		return "", nil
	}
	inherited, err := r.IsAncestor(ctx, dir, since, base)
	if err != nil {
		return "", fmt.Errorf("is %s in %s: %w", since, base, err)
	}
	if inherited {
		return "", nil
	}
	ancestor, err := r.IsAncestor(ctx, dir, since, tip)
	if err != nil {
		return "", fmt.Errorf("is %s in %s: %w", since, tip, err)
	}
	if !ancestor {
		return "", nil
	}
	return since, nil
}

// mergeChangesNothing reports whether merging tip onto base leaves base's tree
// as it is, with no conflict. An empty since merges from the split. Text only,
// so no merge driver runs.
func mergeChangesNothing(ctx context.Context, r reachReader, dir, since, base, tip string) (bool, error) {
	merged, err := r.MergeTrees(ctx, dir, types.TreeMerge{Base: since, Ours: base, Theirs: tip, TextOnly: true})
	if err != nil {
		return false, err
	}
	if len(merged.Conflicts) > 0 {
		return false, nil
	}
	tree, err := r.TreeID(ctx, dir, base)
	if err != nil {
		return false, err
	}
	return tree != "" && tree == merged.Tree, nil
}

// baseCommitReadsAsTip reports whether a base commit since the split reads as
// tip on every path. It finds a squash the base edited since, in a way a merge
// conflicts with.
func baseCommitReadsAsTip(ctx context.Context, r reachReader, dir, base, tip string, paths []string) (bool, error) {
	landed, err := r.RangeCommits(ctx, dir, tip, base, paths)
	if err != nil {
		return false, err
	}
	asked := make(map[string][]string, len(landed))
	for _, c := range landed {
		asked[c.ID] = paths
	}
	answers, err := DifferingPathsByRevision(ctx, r, dir, tip, asked)
	if err != nil {
		return false, err
	}
	for _, off := range answers {
		if len(off) == 0 {
			return true, nil
		}
	}
	return false, nil
}
