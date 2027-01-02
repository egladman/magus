package guard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/jobs/evidence/coverage"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/workspace"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// phaseUnverified is the trail phase of one magus\workspace(dir).unverified read.
const phaseUnverified = "unverified"

// guardUnverified is the reader a workspace command rule's magus\workspace(dir).unverified
// calls. A judgment asks it once per checkout and revision: the approved and the working
// tree's rule are asked apart, and both would otherwise read. It locates the checkout
// holding dir, so `git -C other push` reads the store of other. A checkout no magus
// workspace holds is read as one that declares no target, and the report says so.
func guardUnverified(deps Dependencies) coverage.Reader {
	var mu sync.Mutex
	answered := map[[2]string]types.UnverifiedReport{}
	return func(ctx context.Context, dir, revision string) (types.UnverifiedReport, error) {
		if deps.Inspect == nil {
			return types.UnverifiedReport{}, errors.New("this caller cannot open the workspace, so no run can be read")
		}
		checkout, noWorkspace, ok := unverifiedCheckout(deps, dir)
		checkout.Recorded = jobRowRuns(ctx)
		if !ok {
			return types.UnverifiedReport{Revision: revision, Unknown: fmt.Sprintf("the coverage store of the repository holding %#q cannot be located", dir)}, nil
		}
		key := [2]string{checkout.Workspace, revision}
		mu.Lock()
		defer mu.Unlock()
		if got, ok := answered[key]; ok {
			return got, nil
		}
		report := readWithin(ctx, checkout, revision)
		report.NoWorkspace = noWorkspace && report.Unknown == ""
		answered[key] = report
		return report, nil
	}
}

// jobRowRuns are the runs the pinned job rows recorded. A worker ran them in a checkout that
// may be gone; unreadable rows add none.
func jobRowRuns(ctx context.Context) []cache.Coverage {
	snap, ok := jobs.SnapshotFromContext(ctx)
	if !ok || snap.Err != nil {
		return nil
	}
	var captured []jobtypes.CapturedRun
	for _, row := range snap.Rows {
		if row.Attempt != nil {
			captured = append(captured, *row.Attempt)
		}
		for _, g := range row.PostconditionAttempts {
			captured = append(captured, g.Attempt)
		}
	}
	return coverage.RecordedRuns(captured)
}

// unverifiedCheckout is the checkout a read of dir weighs: the workspace holding it and its
// store, or, when no magus workspace holds dir, dir with no projects and no store, which
// noWorkspace reports. False when a workspace holds dir but its store cannot be located.
func unverifiedCheckout(deps Dependencies, dir string) (checkout coverage.Checkout, noWorkspace, ok bool) {
	// FindRoot falls back to the version-control checkout when nothing declares a
	// workspace, which an open would read as one with projects of its own.
	if root, err := workspace.FindRoot(dir); err != nil || !declaresWorkspace(root) {
		return coverage.Checkout{
			Dir: dir, Workspace: dir, VCS: deps.VCS,
			Declared: func(context.Context) (types.TargetPolicyIndex, error) { return types.TargetPolicyIndex{}, nil },
		}, true, true
	}
	root, err := workspace.FindRoot(dir)
	if err != nil || deps.StoreDir == nil {
		return coverage.Checkout{}, false, false
	}
	storeDir, err := deps.StoreDir(root)
	if err != nil || storeDir == "" {
		return coverage.Checkout{}, false, false
	}
	return coverage.Checkout{
		Dir: dir, Workspace: root, StoreDir: storeDir, VCS: deps.VCS,
		Declared: func(c context.Context) (types.TargetPolicyIndex, error) { return declaredTargets(c, deps, root) },
	}, false, true
}

// declaredTargets is what the workspace at root declares: the recorded index while it is
// current, else an open that says it ran.
func declaredTargets(ctx context.Context, deps Dependencies, root string) (types.TargetPolicyIndex, error) {
	ix, note, err := declaredPolicies(ctx, deps, root, lazyWorkspace(ctx, deps, root))
	if err != nil {
		opens := fmt.Sprintf("%s -C %s %s", hint.BinaryName(), shellQuoted(root), hint.Ls.Leaf())
		return types.TargetPolicyIndex{}, fmt.Errorf("the workspace at %s did not open, and %#q shows when it does: %w", root, opens, err)
	}
	if note != "" {
		slog.InfoContext(ctx, note, attr.Component("magus shell"))
	}
	return ix, nil
}

// declaresWorkspace reports whether root holds a magus.yaml or a magusfile. It copies the
// markers internal/workspace's FindRoot reads, which keeps them unexported.
func declaresWorkspace(root string) bool {
	return slices.ContainsFunc([]string{"magus.yaml", "magusfile.buzz", "magusfiles"}, func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	})
}

// readWithin reads revision within phaseBudget. A workspace open that cut it short is
// named, as an earlier rule's when it had already run out. An unfinished read marks the
// judgment unread.
func readWithin(ctx context.Context, checkout coverage.Checkout, revision string) types.UnverifiedReport {
	log := judgmentPhases(ctx)
	earlier, lapsedBefore := log.lapsedPhase(phaseInspect)
	budget := phaseBudget(ctx)
	wait, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	log.begin(phaseUnverified)
	start := time.Now()
	report := coverage.Open(wait, checkout, revision)
	own := false
	if report.Unknown != "" {
		opened, lapsedOpen := log.lapsedPhase(phaseInspect)
		switch {
		case lapsedBefore:
			report = types.UnverifiedReport{Revision: revision, Unknown: lapseWording{
				"an earlier rule of this judgment opened the workspace, and that open", "finish",
			}.clause(time.Duration(earlier.BudgetMs)*time.Millisecond) + ", so no target's inputs could be read for this push"}
		case lapsedOpen:
			own = true
			report = types.UnverifiedReport{Revision: revision, Unknown: lapseWording{
				"opening the workspace to read which targets declare the changed files", "finish",
			}.clause(time.Duration(opened.BudgetMs) * time.Millisecond)}
		case wait.Err() != nil:
			own = true
			report = types.UnverifiedReport{Revision: revision, Unknown: fmt.Sprintf("%s. It stopped at: %s", lapseWording{
				"weighing the changed files against the recorded runs", "finish",
			}.clause(budget), report.Unknown)}
		}
		// Added after the switch, which replaces what the read said with a lapse.
		snippet := fmt.Sprintf(`import "std"; import "magus"; fun main(args: [str]) > void !> any { `+
			`final r = magus\workspace(".").unverified("%s"); std\print("unknown: {r.unknown}"); `+
			`foreach (f in r.unverified) { std\print("unverified: {f.path}"); } }`, revision)
		report.Unknown += fmt.Sprintf("\n`%s buzz -C %s -e %s` answers the same read with no hook deadline",
			hint.BinaryName(), shellQuoted(checkout.Dir), shellQuoted(snippet))
		log.markUnread()
	}
	log.record(timedPhase(phaseUnverified, time.Since(start), budget, own))
	return report
}
