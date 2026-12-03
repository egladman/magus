package guard

import (
	"context"
	"fmt"
	"slices"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/job"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

const denyRuleSpawnColdContinuation denyRuleName = "continue-cold-worker"

// recordRework counts one rework round on the job whose worker addressed was sent a
// continuation after handing back: the worker's spawn title names a job that has exited or
// ended. The model-tier lens reads the count, as evidence that a tier needed another round.
//
// It fails open and records nothing it cannot attribute: no cache, an unreadable store, a
// spawn the spawner could not hand a job out in (see [spawnedAgent.UntrustedJob]), a job
// still taken, and a dry run. It never changes the verdict.
func recordRework(ctx context.Context, at location, facts hint.Gate, host, addressed string) {
	if isDryRun(ctx) {
		return
	}
	if row, ok := handedBackRow(ctx, at, facts, host, addressed); ok {
		_ = job.NewStore(at.jobs()).RecordRework(ctx, row.ID)
	}
}

// handedBackRow is the row addressed took when it has exited or ended; false when
// nothing attributes one.
func handedBackRow(ctx context.Context, at location, facts hint.Gate, host, addressed string) (jobtypes.Job, bool) {
	row, ok := continuedJob(ctx, at, facts, host, addressed)
	if !ok || (row.State != jobtypes.StateExited && !row.State.Terminal()) {
		return jobtypes.Job{}, false
	}
	return row, true
}

// continuedJob is the row addressed took: the one its spawn title names, else the one
// bound to addressed as a session of host. A started session has no spawn record.
func continuedJob(ctx context.Context, at location, facts hint.Gate, host, addressed string) (jobtypes.Job, bool) {
	if at.cacheDir == "" || addressed == "" {
		return jobtypes.Job{}, false
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return jobtypes.Job{}, false
	}
	if rec, ok := readSpawnedAgent(facts, resolveAgentID(facts, addressed)); ok {
		if rec.UntrustedJob != "" {
			return jobtypes.Job{}, false
		}
		return spawnTitleRow(rows, rec.Description)
	}
	b := job.NewStore(at.jobs()).Binding(job.Caller{Host: host, Session: addressed})
	i := slices.IndexFunc(rows, func(r jobtypes.Job) bool { return r.ID == b.Job })
	if b.Job == "" || b.Gone || i < 0 {
		return jobtypes.Job{}, false
	}
	return rows[i], true
}

// adviseContinueHandedBack tells the root the worker it continues handed its
// job back. It never denies, so the root keeps its own call.
func adviseContinueHandedBack(ctx context.Context, at location, facts hint.Gate, host, addressed string) advice {
	row, ok := handedBackRow(ctx, at, facts, host, addressed)
	if !ok {
		return advice{}
	}
	return handedBackAdvice(row)
}

func handedBackAdvice(row jobtypes.Job) advice {
	if row.State.Terminal() {
		return advice{
			Say: fmt.Sprintf("magus workspace: job %s is %s; fork a new job for more work.", row.ID, row.State),
			Why: "An ended job grades nothing and the worker holds no write paths, so its writes in its checkout are denied.",
		}
	}
	return advice{
		Say: fmt.Sprintf("magus workspace: job %s is exited; widen it yourself with `%s`, or the worker re-takes it with `%s`.",
			row.ID, hint.JobApply, hint.JobExec.With(row.ID)),
		Why: "The worker stays bound to the exited job's write paths, and a write outside them is denied.",
	}
}
