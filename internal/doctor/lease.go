package doctor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types/check"
)

func (r *runner) checkJobTree(ctx context.Context) check.Check {
	return checkJobTree(ctx, r.jobPlace(), r.opts.cfg.Jobs, time.Now().Unix())
}

// jobPlace places the workspace's job store and checkout record. A user state dir that
// will not resolve is left empty, which the store reports as an error.
func (r *runner) jobPlace() jobs.Location {
	stateBase, _ := xdg.StateDir()
	return jobs.Location{CacheDir: r.cacheDir(), StateBase: stateBase, Root: r.ws.Root()}
}

// checkJobTree reports live jobs nobody may be waiting on, including a job blocked on a
// dependency that ended without passing. Reading the store has already ended every row
// magus could prove dead (see job.Store.List), so what is left is work somebody took and
// went quiet on, and the finding names the exit command a person runs for it.
func checkJobTree(ctx context.Context, loc jobs.Location, limits config.Jobs, now int64) check.Check {
	const name = "job-tree"

	rows, err := jobs.NewStore(jobs.Location{Root: loc.Root, StateBase: loc.StateBase}).List(ctx, jobtypes.IncludingEnded(), jobtypes.Swept())
	if err != nil {
		return check.Check{Name: name, Status: check.Fail, Evidence: check.EvidenceUnknown,
			Message: fmt.Sprintf("could not read the job store: %v", err)}
	}
	flagged := jobtypes.NewList(rows).Flag(now, limits.StaleAfter)
	var parts, details []string
	if len(flagged.Stale) > 0 {
		parts = append(parts, fmt.Sprintf("%d live job(s) not updated within jobs.stale_after (%s): %s",
			len(flagged.Stale), limits.StaleAfter, strings.Join(flagged.Stale, ", ")))
	}
	// A job blocked on a dependency that ended without passing owns nothing and never will
	// until somebody re-plans it; one waiting on live work is the plan working.
	var stuck []string
	for _, b := range flagged.Blocked {
		if b.State == "" || b.State.Terminal() {
			stuck = append(stuck, b.Job)
			parts = append(parts, fmt.Sprintf("%s is %s", b.Job, b.String()))
		}
	}
	if len(parts) == 0 {
		return check.Check{Name: name, Status: check.OK, Message: "every live job has a live root and a recent update"}
	}
	seen := map[string]bool{}
	for _, id := range append(slices.Clone(flagged.Stale), stuck...) {
		if !seen[id] {
			seen[id] = true
			details = append(details, "if nobody holds it: "+hint.JobExit.With(id))
		}
	}
	details = append(details, "magus ends a row itself only when it can prove nobody holds it; these it cannot")
	return check.Check{Name: name, Status: check.Advice, Message: strings.Join(parts, "; "), Details: details}
}

func (r *runner) checkBoundLease(ctx context.Context) check.Check {
	wired, err := workspace.WiredHarnesses(r.ws)
	if err != nil {
		return unknownWiring("bound-lease", err)
	}
	return checkBoundLease(ctx, r.jobPlace(), wired...)
}

// checkBoundLease grades the lease this checkout is bound to: an unknown id, a
// job that is not live and a live job with no registered base each grade a write
// differently from a normal lease, and all three render exactly like a guarded
// session in the verdict itself (see leases.md#what-the-guard-enforces-under-a-lease).
//
// It reads the job store through Root alone, so a diagnostic never adopts a legacy
// cache-dir store on the way past. MCP calls are outside what it can see: no leg
// here says anything about whether a magus tool call is judged.
//
// Named for the subject (the bound lease), not "binding": that word rhymes with
// guard-wiring / checkpoint-wiring and suggests a wiring check, which this is not.
func checkBoundLease(ctx context.Context, loc jobs.Location, wired ...string) check.Check {
	const name = "bound-lease"

	claimed := recorder.LeaseFromEnv()
	id, from := jobs.ActingLease(loc, claimed)
	if id == "" {
		return check.Check{Name: name, Status: check.OK, Message: "no lease bound; the guard advises only"}
	}
	if from == jobtypes.LeaseSourceContested {
		return check.Check{
			Name:    name,
			Status:  check.Fail,
			Message: fmt.Sprintf("this checkout's marker binds lease %q while the environment claims %q", id, claimed),
			Details: []string{
				fmt.Sprintf("the guard wrote the marker when a caller whose host names no session ran `%s` here, so magus grades every write under %s and ignores the claim: a record of where the work is beats an assertion a shell can rewrite", hint.JobExec.String(), id),
				fmt.Sprintf("unset %s, or take the lease you mean here with `%s`", recorder.EnvBaggage, hint.JobExec.With(claimed)),
			},
		}
	}

	rows, err := jobs.NewStore(jobs.Location{Root: loc.Root, StateBase: loc.StateBase}).List(ctx, jobtypes.IncludingEnded(), jobtypes.Swept())
	if err != nil {
		return check.Check{
			Name:     name,
			Status:   check.Fail,
			Evidence: check.EvidenceUnknown,
			Message:  fmt.Sprintf("could not read the job store: %v", err),
		}
	}
	i := slices.IndexFunc(rows, func(lease jobtypes.Job) bool { return lease.ID == id })
	if i < 0 {
		return check.Check{
			Name:    name,
			Status:  check.Fail,
			Message: fmt.Sprintf("lease %q is bound here, and no row declares it", id),
			Details: []string{
				"the guard grades every write here as an unattributed edit: advisory, never denied",
				"declare the row under this id: " + hint.JobFork.With(id, "--instructions", "<instructions>"),
			},
		}
	}
	row := rows[i]

	// The guard's own predicate, not a second enumeration of it: a row with no state at
	// all is not live either, and the two answering differently is the failure this
	// check exists to report.
	if !row.State.Live() {
		state := string(row.State)
		// compat(until: no job store row carries an empty state; observe: this check never
		// reports "no state"): the store stores a declaration naming no state as declared,
		// so only a row an older magus wrote still has none.
		if state == "" {
			state = "no state"
		}
		return check.Check{
			Name:    name,
			Status:  check.Fail,
			Message: fmt.Sprintf("lease %q is bound here and not live (%s), so its lease-scoped rules are inert", id, state),
			Details: []string{"every write here grades as an unattributed edit until this checkout binds a live lease"},
		}
	}

	if row.Registered == 0 {
		return check.Check{
			Name:    name,
			Status:  check.Fail,
			Message: fmt.Sprintf("lease %q is bound here and live, but has no registered base, so the guard denies every write until one is recorded", id),
			Details: []string{fmt.Sprintf("record one: %s, then exec it on this lease", hint.VCSCheckpoint.With("-o", "name"))},
		}
	}

	if len(guardHookConfigs(ctx, loc.Root, wired...)) == 0 {
		return check.Check{
			Name:    name,
			Status:  check.Advice,
			Message: fmt.Sprintf("lease %q is bound here, live and registered, but no host hook config in this checkout invokes the guard", id),
			Details: []string{"the guard-wiring check names what is missing; MCP calls are not checked here"},
		}
	}

	return check.Check{
		Name:    name,
		Status:  check.OK,
		Message: fmt.Sprintf("lease %q is bound here, live, registered, and a host hook is wired to judge it", id),
	}
}
