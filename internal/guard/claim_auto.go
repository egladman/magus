package guard

import (
	"context"
	"fmt"
	"strings"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// gradeClaimOutside grades a write to rel outside lease me's write paths: when
// [job.DecideAutoClaim] allows, it records the claim as `magus job apply` does and passes
// the write with a line naming it; otherwise the lease-claim refusal when that line would
// apply, or no opinion. stop names what kept magus from claiming rel. rows are every job,
// and dead the live ones holding rel whose holder [deadHolder] judged dead.
func gradeClaimOutside(ctx context.Context, deps Dependencies, at location, checkout string, me jobtypes.Job, rows []jobtypes.Job, dead []jobs.DeadHolder, rel string) (g writeGrade, stop string) {
	// Observing the claim facts diffs the whole checkout against the checkpoint. An
	// integration row's diff is every merged branch, which took the write judgment past
	// its deadline on each write, and no edge from a merge's diff proves a claim.
	// The row's own branches do scope it: a merge's conflict is its holder's.
	if me.Integrating() {
		if branch := integratedBranchChanging(ctx, checkout, me, rel); branch != "" {
			return writeGrade{Decision: verdict.Advise,
				Context: fmt.Sprintf("magus workspace: %s is in scope for lease %s: %s, a branch it integrates, changed it.", rel, me.ID, branch),
				Why:     "The row names its branches, so the paths their merges bring are its to settle, as `git checkout` and `git commit` of them already are."}, ""
		}
		return writeGrade{}, fmt.Sprintf("%s integrates %d branches, and none of them changed %s", me.ID, len(me.Integrates), rel)
	}
	var projects []*types.Project
	if repo, err := deps.inspect(ctx, checkout); err == nil && repo != nil {
		projects = repo.All()
	}
	cfg, err := config.LoadWorkspaceOnly(at.workspace)
	cfg, err = skipUnknownKeys(ctx, cfg, err)
	if err != nil {
		return writeGrade{}, "magus could not read jobs.max_claims from magus.yaml: " + err.Error()
	}
	facts := jobs.ObserveClaim(ctx, checkout, me, []string{rel}, projects).WithDeadHolders(dead)
	d := jobs.DecideAutoClaim(me, rel, facts, rows, projects, deps.fileFanIn, cfg.Jobs)
	switch {
	case d.Stop == "":
		store := jobs.NewStore(at.jobs()).As(jobtypes.Actor{Lease: me.ID})
		if _, err := store.Claim(ctx, me.ID, []jobtypes.ClaimRequest{d.Request}, facts, cfg.Jobs, isDryRun(ctx)); err != nil {
			return writeGrade{}, "the job store refused the claim: " + err.Error()
		}
		return writeGrade{Decision: verdict.Advise,
			Context: fmt.Sprintf("magus workspace: claimed %s for lease %s by %s: %s.", d.Request.Path, me.ID, d.Request.Because, d.Proof),
			Why: fmt.Sprintf("The claim is recorded on the job as `%s` records one, and `%s` lists the path among its write paths.",
				hint.JobApply, hint.DescribeJob.With(me.ID))}, ""
	case d.Appliable:
		return withStop(gradeProvedClaim(ctx, deps, checkout, me, rows, rel), d.Stop), d.Stop
	}
	return writeGrade{}, d.Stop
}

// integratedBranchChanging names the first branch me integrates that changed
// rel since me's checkpoint, or "". A branch git cannot read shows no change.
func integratedBranchChanging(ctx context.Context, checkout string, me jobtypes.Job, rel string) string {
	rev, _ := types.ParseCheckpointToken(me.Checkpoint)
	if rev == "" {
		return ""
	}
	for _, branch := range me.Integrates {
		if names, err := gitNames(ctx, checkout, "diff", "--name-only", fmt.Sprintf("%s...%s", rev, branch), "--", rel); err == nil && len(names) > 0 {
			return branch
		}
	}
	return ""
}

// withStop adds to a refusal's verdict line why magus did not claim the path itself.
func withStop(g writeGrade, stop string) writeGrade {
	if g.Decision != verdict.Deny {
		return g
	}
	say, why, _ := strings.Cut(g.Reason, "\n")
	g.Reason = denial{Say: fmt.Sprintf("%s magus did not claim it on its own: %s.", say, stop), Why: why}.full()
	return g
}

// fileFanIn is the fan-in [job.DecideAutoClaim] reads, from the index the last graph build
// wrote, current or not: a file's fan-in moves slowly, and a file the index never saw stops the claim.
func (d Dependencies) fileFanIn(file string, names []string) (int, error) {
	users := map[string]bool{}
	recorded := false
	for _, name := range names {
		if len(d.symbolIDs(name)) != 1 {
			continue
		}
		sites, _ := d.symbolSites(name)
		for _, s := range sites {
			if s.File == file {
				recorded = true
			} else {
				users[s.File] = true
			}
		}
	}
	if len(names) > 0 && !recorded {
		return 0, fmt.Errorf("the symbol index holds no record of %s, so its fan-in is unmeasured, and `%s` builds one", file, hint.GraphBuild)
	}
	return len(users), nil
}
