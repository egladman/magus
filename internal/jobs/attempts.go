package jobs

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

const (
	// maxFolded caps each list one ended attempt keeps.
	maxFolded = 8
	// maxDenialsRead caps the denials read from the trail for one attempt, before the fold
	// keeps the newest maxFolded.
	maxDenialsRead = 64
)

// wideningRules are the guard rules that deny a holder a path outside its job's boundary:
// another attempt inside the same boundary meets the same denial. internal/guard cannot be
// imported here, so a test holds each name to a rule the guard catalogs.
var wideningRules = []string{"claimed-declaration", "focus-read", "lease-claim", "lease-write"}

// outsideWritePaths is the phrase [VerifyGates] words a changed path outside the job's write
// paths with.
const outsideWritePaths = "outside the job's write paths"

// refuseAttempt refuses a fork of ended row prev, declared again as row, that starts an
// attempt past row's max_attempts. The cap read is the new record's, so a fork that raises
// it in the same write passes. used is prev's live attempt.
func refuseAttempt(id string, used int, row job.Job) error {
	if row.MaxAttempts == 0 || used < row.MaxAttempts {
		return nil
	}
	err := fmt.Errorf("%w: %s used %d of its %d attempt(s): fork it with a record raising max_attempts (`%s`), or the root does the job itself",
		job.ErrMaxAttempts, id, used, row.MaxAttempts, hint.JobFork.With("--stdin"))
	return types.NonRetryable(err, job.RetryAfterPerson, "a person raises max_attempts or does the job")
}

// foldAttempt is ended row prev as the attempt the next one inherits: what it ended as,
// what its last wait refused, what it left unresolved and the failed runs to reopen, with
// denials the guard's refusals of its holder and known whether the trail still reached back
// to its start. now stands in for an end prev never stamped.
// live is prev's try, and earlier the tries before it.
func foldAttempt(prev job.Job, live job.Attempt, earlier []job.Attempt, denials []job.Denial, known bool, now int64) job.Attempt {
	a := live.Clone()
	p := &a.Status
	p.State, p.ObservedGeneration, p.EndReason = prev.State, prev.Generation, prev.EndReason
	p.Checkpoint, p.ReportedBase = prev.Checkpoint, prev.ReportedBase
	p.ReworkRounds, p.Widenings = prev.ReworkRounds, prev.Widenings
	p.Denials, p.DenialsKnown = slices.Clone(denials[max(len(denials)-maxFolded, 0):]), known
	if p.Ended == 0 {
		p.Ended, p.End = cmp.Or(prev.Updated, now), job.AttemptEndJob
	}
	if prev.ModelTier != nil {
		p.ModelTier = prev.ModelTier.Name
	}
	if r := prev.Rejection; r != nil {
		p.Unmet = cloneGates(r.Unmet[:min(len(r.Unmet), maxFolded)])
		p.Violations = slices.Clone(r.Violations[:min(len(r.Violations), maxFolded)])
	}
	runs := make([]job.CapturedRun, 0, len(prev.PostconditionAttempts)+1)
	if prev.Attempt != nil {
		runs = append(runs, *prev.Attempt)
	}
	for _, g := range prev.PostconditionAttempts {
		runs = append(runs, g.Attempt)
	}
	for _, run := range runs {
		if run.Failed && run.Ref != "" && !slices.Contains(p.FailingRefs, run.Ref) && len(p.FailingRefs) < maxFolded {
			p.FailingRefs = append(p.FailingRefs, run.Ref)
		}
	}
	p.Retry = classifyAttempt(a, earlier)
	return a
}

// classifyAttempt says what must change before another attempt like p could help, earlier
// being the attempts before it, newest last. A boundary denial or a changed path outside the
// write paths needs a widening; a postcondition unmet in p and in the attempt before it needs a
// person, since a second agent already failed it. Anything else, an end the sweep wrote
// included, is retryable as is.
func classifyAttempt(p job.Attempt, earlier []job.Attempt) job.RetryVerdict {
	for _, d := range p.Status.Denials {
		if slices.Contains(wideningRules, d.Rule) {
			reason := "the guard denied its holder under " + d.Rule
			if line := firstLine(d.Reason); line != "" {
				reason += ": " + line
			}
			return job.RetryVerdict{Change: job.RetryAfterWidening, Reason: reason}
		}
	}
	for _, v := range p.Status.Violations {
		if strings.Contains(v, outsideWritePaths) {
			return job.RetryVerdict{Change: job.RetryAfterWidening, Reason: v}
		}
	}
	if len(earlier) > 0 {
		before := earlier[len(earlier)-1]
		for _, postcondition := range p.Status.Unmet {
			if slices.ContainsFunc(before.Status.Unmet, func(g job.VerificationStatus) bool { return g.ID == postcondition.ID }) {
				return job.RetryVerdict{Change: job.RetryAfterPerson,
					Reason: fmt.Sprintf("postcondition %s was unmet in attempts %d and %d", postcondition.ID, before.N, p.N)}
			}
		}
	}
	return job.RetryVerdict{Retryable: true}
}

// evidenceAt is row's result and the runs [setAsideBy] keeps. prior is the oldest
// generation of a dropped run whose postcondition row still declares. A result of an
// earlier generation still grades against the diff.
func evidenceAt(row job.Job, result *job.Result) (ev graded, prior int) {
	kept := func(id string, run job.CapturedRun) bool {
		why := setAsideBy(row, id, run)
		if why == "" {
			return true
		}
		if why != postconditionRemoved && (prior == 0 || run.ObservedGeneration < prior) {
			prior = run.ObservedGeneration
		}
		return false
	}
	ev.result = job.Result{Job: row.ID}
	if result != nil {
		ev.result = *result
	}
	if row.Attempt != nil && kept(job.PrimaryPostconditionID, *row.Attempt) {
		ev.attempt = *row.Attempt
	}
	for _, g := range row.PostconditionAttempts {
		if kept(g.PostconditionID, g.Attempt) {
			ev.postconditionAttempts = append(ev.postconditionAttempts, g)
		}
	}
	return ev, prior
}

// postconditionRemoved is why [setAsideBy] drops a run of a postcondition the spec
// dropped. Nothing owes that run again.
const postconditionRemoved = "its postcondition was removed"

// setAsideBy says why row sets aside run, filed for postcondition id, or "" to keep
// it. An earlier generation's run stays while it names the same check and checkpoint.
// A run with no generation stamp is unknown and stays.
func setAsideBy(row job.Job, id string, run job.CapturedRun) string {
	if !row.SpecChangedSince(run.ObservedGeneration) {
		return ""
	}
	postconditions := row.EffectivePostconditions()
	i := slices.IndexFunc(postconditions, func(g job.Postcondition) bool { return g.ID == id })
	switch {
	case i < 0:
		return postconditionRemoved
	case run.Check.IsZero():
		return "it records no check to compare"
	case run.Checkpoint != row.Checkpoint:
		return "the checkpoint moved"
	}
	if same, err := (leaseChecks{}).Equal(postconditions[i].Check, run.Check); err != nil || !same {
		return "its check changed"
	}
	return ""
}

// stampRuns stamps each run with its generation, its postcondition's check and the
// checkpoint, which [setAsideBy] compares after a later spec change.
func stampRuns(row job.Job, attempt *job.CapturedRun, postconditionAttempts []job.PostconditionAttempt) {
	postconditions := row.EffectivePostconditions()
	stamp := func(id string, run *job.CapturedRun) {
		run.ObservedGeneration = max(row.Generation, 1)
		run.Checkpoint = row.Checkpoint
		if i := slices.IndexFunc(postconditions, func(g job.Postcondition) bool { return g.ID == id }); i >= 0 {
			run.Check = postconditions[i].Check
		}
	}
	stamp(job.PrimaryPostconditionID, attempt)
	for i := range postconditionAttempts {
		stamp(postconditionAttempts[i].PostconditionID, &postconditionAttempts[i].Attempt)
	}
}

// unmetGates are the postconditions among gates that did not verify, at most maxFolded, copied.
func unmetGates(gates []job.VerificationStatus) []job.VerificationStatus {
	var out []job.VerificationStatus
	for _, g := range gates {
		if !g.Verified && len(out) < maxFolded {
			out = append(out, g)
		}
	}
	return cloneGates(out)
}

func cloneGates(in []job.VerificationStatus) []job.VerificationStatus {
	if in == nil {
		return nil
	}
	out := slices.Clone(in)
	for i := range out {
		out[i].Violations = slices.Clone(out[i].Violations)
	}
	return out
}
