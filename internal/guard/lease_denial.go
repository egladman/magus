package guard

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
)

// rewriteDenial refuses an rw run past the write paths. Say names the files:
// a host shows Say and hides Why behind the ref. A narrowed run is the next
// step when one exists, since the read-only run writes nothing.
func rewriteDenial(v runVerdict, me job.Job, defaults []string) denial {
	r, next := v.run, v.run.readOnly(defaults)
	does := "reports the same drift without writing it"
	switch {
	case v.narrowed != nil:
		next, does = v.narrowed.command, "rewrites only files they cover"
		if len(v.narrowed.left) > 0 {
			does += ", leaving out " + strings.Join(v.narrowed.left, ", ")
		}
	case v.unnarrowed != nil:
		does += fmt.Sprintf("; no narrower run is offered: %v", v.unnarrowed)
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: %#q rewrites %s outside lease %s's write paths; run %#q.", r.target, outsideShown(v.outside), me.ID, next),
		Why: fmt.Sprintf("Under the rw charm %#q writes %s, which lease %s's write paths (%s) do not cover.\n"+
			"%#q %s. The checkout's integrator, "+integratorIs+", rewrites the rest after it integrates the units; name the files in your result's unresolved risks if the unit needs them.",
			r.target, backquotedList(v.outside), me.ID, writePathsShown(me), next, does),
	}
}

// outsideShown quotes the first writePathsShownMax of globs, then counts the
// rest, which the refusal's Why lists.
func outsideShown(globs []string) string {
	if len(globs) <= writePathsShownMax {
		return backquotedList(globs)
	}
	return fmt.Sprintf("%s and %d more", backquotedList(globs[:writePathsShownMax]), len(globs)-writePathsShownMax)
}

// backquotedList joins items with commas, each in its own backquotes.
func backquotedList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = fmt.Sprintf("%#q", s)
	}
	return strings.Join(quoted, ", ")
}

// writePathsShown lists row's write paths, the first writePathsShownMax of
// them, then names how many more and where they are.
func writePathsShown(row job.Job) string {
	if len(row.Paths.Write) <= writePathsShownMax {
		return strings.Join(row.Paths.Write, ", ")
	}
	return fmt.Sprintf("%s and %d more (%s)", strings.Join(row.Paths.Write[:writePathsShownMax], ", "),
		len(row.Paths.Write)-writePathsShownMax, hint.DescribeJob.With(row.ID))
}

// denyLeaseCheckout refuses a row's holder a magus call outside the row's
// standing checkout. A cd, -C or --root on the line places the call; an
// unreadable directory places it where the host started. Reports pass.
func denyLeaseCheckout(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" {
		return denial{}
	}
	runs := func(c hint.Invocation) bool { return isMagusInvocation(c) && !reportsOnly(c.Args) }
	calls, ok := placeMagusCalls(ctx, deps, command, runs)
	if !ok || len(calls) == 0 {
		return denial{}
	}
	me, ok := actingLiveLease(ctx, deps, actingLease)
	if !ok || me.Worktree == nil || me.Worktree.Root == "" || workerRole(me, deps.caller) == "" {
		return denial{}
	}
	// An adopted checkout nobody took yet is bound by the worker's exec
	// (job.Store.Exec), so no tree is its own yet.
	if !me.Worktree.Made && me.CheckoutRoot == "" {
		return denial{}
	}
	root := me.Worktree.Root
	envelope := hookLocation(ctx, deps).workspace
	for _, c := range calls {
		if there := cmp.Or(c.root, envelope); there == "" || samePath(there, root) || scratchWorkspace(there, root) {
			continue
		}
		say := fmt.Sprintf("magus workspace: %#q runs outside lease %s's checkout %s; ", elideCommand(command), me.ID, root)
		if _, err := os.Stat(filepath.Join(root, "magus")); err != nil {
			say += fmt.Sprintf("run it there, which has no ./magus yet (%v): build or place one first.", err)
		} else {
			say += fmt.Sprintf("run it there: %#q.", strings.Join(slices.Concat([]string{"cd", root, "&&", "./magus"}, withoutRelocation(c.inv.Args)), " "))
		}
		return denial{
			Say: say,
			Why: "A host shell can start a subagent's call in its parent's directory, and a cd does not persist between calls, so a worker's magus run lands in a tree its row does not own and is graded against that tree. " +
				"Naming the checkout on the line places the call there, and that checkout's binary judges it with the sources it was linked from.",
		}
	}
	return denial{}
}
