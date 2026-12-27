package jobs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/types"
)

// AttemptResolver resolves the recorded run behind a result's output ref. A result is
// evidence only when that ref names a real run, and the resolver is deliberately a
// function rather than a Store method: output records live in a checkout cache while
// job rows live per repository.
type AttemptResolver func(context.Context, string) (job.CapturedRun, error)

// gradedByHolder reports whether row is read-only and declares no check or postcondition: magus has
// nothing to grade beyond the filed result. A leased worker still needs a separate verifier.
func gradedByHolder(row job.Job) bool {
	return row.ReadOnly && row.Check.IsZero() && len(row.Postconditions) == 0
}

// exitHead is the commit row's checkout stands at, or why it was not read.
// A row that writes nothing, or that no holder took, has no head to record.
func exitHead(ctx context.Context, row job.Job) (head, unread string) {
	if row.ReadOnly || row.Delivery == job.DeliveryFindings || row.Registered == 0 || row.CheckoutRoot == "" {
		return "", ""
	}
	if info, err := os.Stat(row.CheckoutRoot); err != nil || !info.IsDir() {
		return "", fmt.Sprintf("its checkout %s does not read: %v", row.CheckoutRoot, cmp.Or(err, errors.New("not a directory")))
	}
	driver, why := resolveDriver(ctx, row.CheckoutRoot)
	if driver == nil {
		return "", why
	}
	at, err := driver.FindCommit(ctx, row.CheckoutRoot, "")
	if err != nil {
		return "", fmt.Sprintf("the head of %s: %v", row.CheckoutRoot, err)
	}
	return at.ID, ""
}

// returnedReason is the end_reason of a row [gradedByHolder] passed.
const returnedReason = "returned: its holder filed a result, and a read-only row declaring no check or postcondition passes on it"

// endedReason says which end a write recording no_return on the live row prev is, so a
// row its holder returned with nothing to grade never reads as one nobody returned. byHolder
// is a write under the row's lease or from the checkout its holder took it in.
// filed says prev's live attempt filed a result.
func endedReason(prev job.Job, attempt job.Attempt, byHolder bool) string {
	switch {
	case attempt.Status.Result != nil && prev.Rejection != nil && prev.Rejection.Submission == attempt.Submission():
		return "ended after rejection: verification rejected the filed result and no correction was submitted"
	case attempt.Status.Result != nil:
		return fmt.Sprintf("ended unverified: its holder filed a result and nobody ran `%s` on it", hint.JobReap.With(prev.ID))
	case prev.Registered == 0:
		return fmt.Sprintf("ended with no result filed, before any holder ran `%s` on it", hint.JobExec.With(prev.ID))
	case gradedByHolder(prev):
		return "ended ungraded: a read-only row declaring no check or postcondition has nothing magus can grade, so what it found went only to its caller"
	case byHolder:
		return "abandoned by its holder, which filed no result"
	default:
		return "ended by someone other than its holder, which filed no result, so nothing was graded"
	}
}

// Exit records how a worker ended one job. A nil result is an abandonment, distinct from
// a failed verification: nobody returned evidence at all. A non-nil result is filed with
// the output attempt resolved in the worker's checkout, so a verifier in another
// worktree does not need that checkout's cache to reopen the evidence.
// Either way the row keeps every write path: its holder may be sent back.
// Only an unbound caller can finish a [gradedByHolder] row without a separate verdict.
// A result with unresolved risks always waits for review.
//
// An abandonment is refused while any live job is below id, since ending id ends them;
// [Abandon] ends a tree whose every member is named. A result is refused while a job
// below id is still working. A row that already ended fails as `<id> already ended <state>
// <ago>`. A dry-run store returns the row as it would end and writes nothing.
func Exit(ctx context.Context, store *Store, id string, result *job.Result, resolve AttemptResolver) (job.Job, error) {
	// Update declares a row it does not find, so an exit naming a mistyped or never-forked
	// id would mint a job only to end it. Nobody declared it, so there is nothing to end.
	rows, err := store.List(ctx, job.IncludingEnded())
	if err != nil {
		return job.Job{}, err
	}
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id })
	if i < 0 {
		return job.Job{}, fmt.Errorf("%w: %q, nothing declared it, so there is nothing to end", job.ErrUnknownJob, id)
	}
	// An ended row is not ended again: a second end would rewrite how the first one ended.
	if rows[i].State.Terminal() {
		return job.Job{}, &alreadyEndedError{Row: rows[i]}
	}
	if result != nil {
		if err := refuseNonHolder(rows[i]); err != nil {
			return job.Job{}, err
		}
	}
	if err := refuseLiveDescendants(ctx, rows, id, result != nil); err != nil {
		return job.Job{}, err
	}
	tries, err := store.Attempts(ctx)
	if err != nil {
		return job.Job{}, err
	}
	var filed *job.Result
	var rejection *job.Rejection
	head, headUnread := exitHead(ctx, rows[i])
	update := func(change func(*job.Job)) (job.Job, error) {
		apply := func(row *job.Job) {
			change(row)
			if head != "" || headUnread != "" {
				row.Head, row.HeadUnread = head, headUnread
			}
		}
		if store.dryRun {
			row := rows[i].Clone()
			apply(&row)
			if row.State == job.StateNoReturn {
				row.EndReason = endedReason(rows[i], job.NewAttempts(tries).Live(id), store.endsOwnRow(rows[i]))
			}
			store.EndDry(row)
			return row, nil
		}
		if err := store.pinWork(ctx, rows[i]); err != nil {
			return rows[i], err
		}
		row, err := store.Update(ctx, id, apply)
		if err != nil {
			return row, err
		}
		if filed != nil {
			return row, store.fileResult(ctx, id, filed, rejection, store.now().Unix())
		}
		return row, store.EndAttempt(ctx, id, job.AttemptEndExit, store.now())
	}
	if result == nil {
		return update(func(row *job.Job) { row.State = job.StateNoReturn })
	}
	if resolve == nil {
		return job.Job{}, errors.New("jobs: no output resolver files a result's validation evidence")
	}
	if !rows[i].ReadOnly && emptyResult(*result) {
		return job.Job{}, fmt.Errorf("jobs: %s writes, and its result names no changed path, evidence or risk, so it records nothing: File this shape: %s",
			id, resultShape(rows[i]))
	}
	if !rows[i].ReadOnly {
		tree := WorkTree(store.root, rows[i])
		dirty, unread := uncommitted(ctx, tree, rows[i])
		if unread != "" {
			return job.Job{}, fmt.Errorf("jobs: %s's result is refused: %s", id, unread)
		}
		if len(dirty) > 0 {
			if rows[i].Delivery == job.DeliveryFindings {
				return job.Job{}, fmt.Errorf("jobs: discard the prototype changes in %s (%s), then file the findings again", tree, listPaths(dirty))
			}
			return job.Job{}, fmt.Errorf("jobs: %s's checkout %s: %d path(s) in it hold uncommitted work (%s), so commit them, then file the result again",
				id, tree, len(dirty), listPaths(dirty))
		}
	}
	resolve, where := store.acrossCheckouts(rows, id, resolve)
	attempt, postconditionAttempts, err := resolveResultAttempts(ctx, *result, resolve, where)
	if err != nil {
		return job.Job{}, err
	}
	if err := store.refuseUnstoredVerdicts(rows[i], *result); err != nil {
		return job.Job{}, err
	}
	tree := WorkTree(store.root, rows[i])
	postconditions := rows[i].EffectivePostconditions()
	changed := func() ([]string, map[string]bool) {
		return rowFiles(tree, Observed{}, *result, store.generated), namedFiles(tree, postconditions, result.ChangedPaths)
	}
	ws, unknown := store.loadedWorkspace()
	claim := Observed{projects: ws.Projects, projectsUnknown: unknown}
	graded := gradedRow(tree, rows[i], claim, *result)
	if err := refuseWrongRun(graded, attempt, postconditionAttempts, workspaceDefaultCharms(tree), claim, changed, store.testSelection()); err != nil {
		return job.Job{}, err
	}
	if err := refuseFailedRunWithoutFollowUp(*result, attempt, postconditionAttempts); err != nil {
		return job.Job{}, err
	}
	return update(func(row *job.Job) {
		prev := row.Clone()
		rejection = row.Rejection
		generation := max(row.Generation, 1)
		stamped := *result
		stamped.ObservedGeneration = generation
		filed = &stamped
		stampRuns(*row, &attempt, postconditionAttempts)
		row.PostconditionAttempts = postconditionAttempts
		if attempt.Found {
			row.Attempt = &attempt
		} else {
			row.Attempt = nil
		}
		row.State = job.StateExited
		if gradedByHolder(prev) && len(result.Unresolved.Risks) == 0 && !store.Actor().Bound() {
			row.State = job.StatePass
		}
	})
}

// refuseNonHolder refuses a result for a declared row: nobody took it with `job exec`, so
// there is no holder to file one.
func refuseNonHolder(row job.Job) error {
	if row.State != job.StateDeclared {
		return nil
	}
	return fmt.Errorf("jobs: %s is not held here, so it takes no result: take it first with `%s`, in the checkout that will do its work",
		row.ID, hint.JobExec.With(row.ID))
}

// workspaceDefaultCharms are the defaults a wait grades tree's runs under.
// One person's global config must not change what exit accepts.
func workspaceDefaultCharms(tree string) []string {
	cfg, err := config.LoadWorkspaceOnly(tree)
	if err != nil {
		return nil
	}
	return cfg.DefaultCharms
}

// refuseFailedRunWithoutFollowUp refuses a result that cites a failed run and files no
// follow_ups, so a failure cannot leave with nothing recording what is left. Evidence filed
// as unrun cites no ref and is not read.
func refuseFailedRunWithoutFollowUp(result job.Result, primary job.CapturedRun, gates []job.PostconditionAttempt) error {
	if len(result.FollowUps) > 0 {
		return nil
	}
	var failed []string
	if primary.Found && primary.Failed {
		failed = append(failed, result.Validation.OutputRef)
	}
	for _, gate := range gates {
		if !gate.Attempt.Failed {
			continue
		}
		if i := slices.IndexFunc(result.VerificationEvidence, func(e job.VerificationEvidence) bool { return e.GateID == gate.PostconditionID }); i >= 0 {
			failed = append(failed, result.VerificationEvidence[i].OutputRef)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return fmt.Errorf("jobs: the result cites a failed run (output ref %s) and files no follow_ups: add one naming what is left and that ref, for example \"follow_ups\": [\"<what still fails>, output ref %s\"]",
		strings.Join(failed, ", "), failed[0])
}

// refuseWrongRun refuses evidence of another command than its postcondition's check,
// charm set included. A postcondition the row does not declare is left for the wait.
// changed is what the result claims: exit reads no diff, and the wait does. It
// loads the workspace, so only a run the check does not name verbatim asks.
func refuseWrongRun(row job.Job, primary job.CapturedRun, gates []job.PostconditionAttempt, defaults []string, claim Observed,
	changed func() ([]string, map[string]bool), selection testSelection,
) error {
	postconditions, err := effectiveChecks(row)
	if err != nil {
		return err
	}
	check := func(id string, attempt job.CapturedRun) error {
		i := slices.IndexFunc(postconditions, func(g postconditionCheck) bool {
			return g.Postcondition.ID == id && g.Postcondition.Kind == job.PostconditionKindCheck
		})
		if i < 0 || ranCheck(postconditions[i].Check, attempt, defaults, selection) {
			return nil
		}
		c := postconditions[i].Check
		files, named := changed()
		files = claim.lintable(c, files)
		if ranOver(c, attempt, defaults, files, named, selection) {
			return nil
		}
		gap := runGap(c, attempt, files, named, selection)
		if note := claim.lintUnknown(c); note != "" {
			gap += "; " + note
		}
		return fmt.Errorf("jobs: postcondition %q cites output ref %q, which records `%s`, and its check runs `%s`%s: cite a run of that check, or file it as owed with no output_ref",
			id, attempt.Ref, recordedCommand(attempt), expectedCommand(c, defaults), gap)
	}
	if primary.Found {
		if err := check(job.PrimaryPostconditionID, primary); err != nil {
			return err
		}
	}
	for _, gate := range gates {
		if err := check(gate.PostconditionID, gate.Attempt); err != nil {
			return err
		}
	}
	return nil
}

// alreadyEndedError is [Exit]'s failure for a row that ended before: a second end would
// rewrite how the first one ended. It asked for what is already true, so [Abandon]
// reports it beside the rows it ended rather than as a refusal.
type alreadyEndedError struct {
	Row job.Job
}

func (e *alreadyEndedError) Error() string {
	reason := ""
	if e.Row.EndReason != "" {
		reason = fmt.Sprintf(" (%s)", e.Row.EndReason)
	}
	return fmt.Sprintf("%s already ended %s %s ago%s", e.Row.ID, e.Row.State, updatedAgo(e.Row), reason)
}

// Wait verifies a returned result against the current job terms and records pass under
// the same Store update that read those terms. A rejected result is an ordinary Status,
// not an error: callers need its violations to decide what to repair, and the row records
// them as its Rejection in the same write, its state left where it was. result=nil uses the
// result and attempts filed by Exit at the row's generation (see [evidenceAt]), and evidence
// filed against an earlier spec never passes; a supplied result is resolved in this checkout.
// A bound store verifies only a row below its own lease (see [job.Actor.Verifies]).
//
// evidence names, per check postcondition, a run recorded in the waiter's checkout to grade in place
// of the holder's: the key is the postcondition id, or [job.PrimaryPostconditionID] for the job's own
// check, and the value the run's output ref, which resolve must look up in this checkout
// alone. Nil or empty grades the filed evidence. See [graded.withWaiterEvidence] for what
// must hold first.
//
// observe reads store's footprint cache and fills it, unless store is a dry run's.
func Wait(ctx context.Context, store *Store, id string, result *job.Result, resolve AttemptResolver, observe Observer, evidence map[string]string) (job.Status, error) {
	if len(evidence) > 0 && result != nil {
		return job.Status{}, errors.New("jobs: waiter evidence starts from the result filed with the job, and a supplied result is not that")
	}
	ctx = withFootprintCache(ctx, store.footprintCache())
	jobs, err := store.List(ctx, job.Swept(), job.IncludingEnded())
	if err != nil {
		return job.Status{}, err
	}
	actor := store.Actor()
	if !actor.Verifies(jobs, id) {
		return job.Status{}, fmt.Errorf("jobs: this checkout holds the lease on %s and a holder does not verify its own work", actor.Lease)
	}
	i := slices.IndexFunc(jobs, func(row job.Job) bool { return row.ID == id })
	if i < 0 {
		return job.Status{}, fmt.Errorf("jobs: there is no job %q", id)
	}

	tries, err := store.Attempts(ctx)
	if err != nil {
		return job.Status{}, err
	}
	attempts := job.NewAttempts(tries)
	filed := attempts.Result(id)
	var ev graded
	var prior int
	if result == nil {
		if filed == nil {
			return job.Status{}, fmt.Errorf("jobs: %s has filed no result", id)
		}
		ev, prior = evidenceAt(jobs[i], filed)
	} else {
		resolve, where := store.acrossCheckouts(jobs, id, resolve)
		ev.result = *result
		ev.attempt, ev.postconditionAttempts, err = resolveResultAttempts(ctx, *result, resolve, where)
		if err != nil {
			return job.Status{}, err
		}
		if err := store.refuseUnstoredVerdicts(jobs[i], *result); err != nil {
			return job.Status{}, err
		}
	}

	tree := WorkTree(store.root, jobs[i])
	if jobs[i].State.Terminal() && missingCheckout(tree, jobs[i]) {
		return closedStatus(jobs[i], ev.result), nil
	}

	// Observed BEFORE the update, like the attempts above and for the same reason: reading
	// a VCS under the store lock would hold every other agent's writes behind a subprocess.
	// A resolver that fails leaves the observation UNKNOWN rather than empty, and a gate
	// that needed it refuses; nothing here turns a failed look into a satisfied gate.
	var seen Observed
	if observe != nil {
		if seen, err = observe(ctx, inheritPostconditions(jobs[i], jobs)); err != nil {
			return job.Status{}, err
		}
	}
	seen.TestSelection = store.testSelection()
	ws, unknown := store.loadedWorkspace()
	seen.projects, seen.projectsUnknown = ws.Projects, unknown
	seen.tries = attempts
	seen.Stale = staleRuns(ctx, tree, seen, ev.result, store.generated, ev.runs()...)
	seen.changedFiles = rowFiles(tree, seen, ev.result, store.generated)
	seen.sources, seen.sourcesKnown = changedSources(tree, jobs[i], seen, ev.result, store.generated)
	seen.namedFiles = namedFiles(tree, inheritPostconditions(jobs[i], jobs).EffectivePostconditions(), slices.Concat(seen.Changed, ev.result.ChangedPaths))

	var taken *job.Integration
	if len(evidence) > 0 {
		if ev, taken, err = ev.withWaiterEvidence(ctx, store, inheritPostconditions(jobs[i], jobs), evidence, resolve, seen); err != nil {
			return job.Status{}, err
		}
	}

	var status job.Status
	var heldForRoot string
	_, err = store.Mutate(ctx, id, job.AsVerdict, func(row *job.Job, exists bool, now int64) error {
		if !exists {
			return fmt.Errorf("jobs: there is no job %q", id)
		}
		heldForRoot = ""
		held := gradedRow(tree, inheritPostconditions(*row, jobs), seen, ev.result)
		status = VerifyGates(held, ev.result, ev.attempt, ev.postconditionAttempts, jobs, seen)
		// A verdict declares nothing, so the row keeps this generation through the write.
		generation := max(row.Generation, 1)
		status.ObservedGeneration, status.PriorGeneration = generation, prior
		// Evidence taken against an earlier spec never passes: what the spec now asks was
		// never run.
		if prior != 0 {
			status.Verified = false
			status.Violations = append(status.Violations, fmt.Sprintf("the evidence is from generation %d and the spec is now generation %d:"+
				" run %s again and file its result with `%s`", prior, generation, checkLine(held), hint.JobExit.With(id, "--stdin")))
		}
		if !status.Verified {
			// A repeated wait leaves the original verdict intact.
			if row.State == job.StatePass {
				return nil
			}
			row.Rejection = &job.Rejection{
				Submission:         attempts.Live(id).Submission(),
				Unmet:              unmetGates(status.Gates),
				Violations:         slices.Clone(status.Violations[:min(len(status.Violations), maxFolded)]),
				At:                 now,
				ObservedGeneration: generation,
			}
			// Rework cannot clear what the harness blocked, so the row keeps its commits
			// and write paths for the root's own run.
			if blocked := blockedGates(status); row.State == job.StateExited && len(blocked) > 0 {
				heldForRoot = fmt.Sprintf("%s stays %s for the root: the harness blocked postcondition(s) %s, which its worker cannot clear:"+
					" run each where nothing blocks it and grade that run with `%s`",
					row.ID, row.State, strings.Join(blocked, ", "), hint.JobReap.With(row.ID, "--evidence", "<postcondition>=<ref>"))
				status.Notes = append(status.Notes, heldForRoot)
				return nil
			}
			if note := reclaimForRework(row, filed, jobs); note != "" {
				status.Notes = append(status.Notes, note)
			}
			return nil
		}
		row.State = job.StatePass
		row.Rejection = nil
		if taken != nil {
			row.WaiterEvidence = gradedTake(*taken, status, now)
		}
		return nil
	})
	if err != nil {
		return job.Status{}, err
	}
	// No worker acts on an exited row, so a note alone leaves the root to poll for it.
	if heldForRoot != "" {
		noteAttention(ctx, store.root, blockedSource, id, heldForRoot)
	}
	return status, nil
}

// blockedSource is the attention source of a row that waits for the root to run the
// checks the harness blocked.
const blockedSource = "magus/blocked"

// blockedGates are the ids of status's unmet postconditions when every violation it holds
// is one of a postcondition owed as [owedBlocked], and none otherwise.
func blockedGates(status job.Status) []string {
	var ids []string
	held := map[string]bool{}
	for _, gate := range status.Gates {
		if len(gate.Violations) == 0 {
			continue
		}
		if _, blocked := blockedRef(gate.Owed); !blocked || owedReasonError(gate.Owed) != nil {
			return nil
		}
		ids = append(ids, gate.ID)
		for _, violation := range prefixedGateViolations(gate) {
			held[violation] = true
		}
	}
	if slices.ContainsFunc(status.Violations, func(violation string) bool { return !held[violation] }) {
		return nil
	}
	return ids
}

// reclaimForRework sends a rejected exited row back to running under [checkClaimPath].
// A path another job took that the result changed ends the row as fail: exited and
// ungraded, nothing would end it. One it never touched goes to that job.
func reclaimForRework(row *job.Job, filed *job.Result, rows []job.Job) string {
	if row.State != job.StateExited {
		return ""
	}
	kept := make([]string, 0, len(row.Paths.Write))
	var gaveUp []string
	for _, entry := range row.Paths.Write {
		file, _ := job.SplitClaim(entry)
		err := checkClaimPath(job.Job{ID: row.ID}, file, rows)
		switch {
		case err == nil:
			kept = append(kept, entry)
		case filed != nil && slices.ContainsFunc(filed.ChangedPaths, func(p string) bool { return job.PathWithin(p, file) }):
			row.State = job.StateFail
			return fmt.Sprintf("%s ends as %s with its rejection recorded, since its rework could not re-claim its write paths: %v; `magus job fork` declares it again",
				row.ID, job.StateFail, err)
		default:
			gaveUp = append(gaveUp, fmt.Sprintf("%s (%v)", entry, err))
		}
	}
	row.State = job.StateRunning
	if len(gaveUp) == 0 {
		return fmt.Sprintf("%s is running again and holds its write paths again for its rework", row.ID)
	}
	row.Paths.Write = kept
	return fmt.Sprintf("%s is running again for its rework and gave up what it never touched and another job took: %s", row.ID, strings.Join(gaveUp, "; "))
}

// staleRuns names, by [attemptKey], each of runs that read one of the job's changed paths other
// than it reads now in tree, with why: the job wrote after the run, so the run graded
// other files. The changed paths are those observed since the checkpoint and those the
// result names, less those generated reports: an output the gate regenerates after the run
// (MAGUS.md, a gen/ tree) differs from what the run read without the run having graded
// other work.
func staleRuns(ctx context.Context, tree string, seen Observed, result job.Result, generated func(string) bool, runs ...job.CapturedRun) map[string]string {
	if tree == "" {
		return nil
	}
	changed := localSources(seen.own(slices.Concat(seen.Changed, result.ChangedPaths)), generated)
	stale := map[string]string{}
	for _, run := range runs {
		if !run.Found || seen.CurrentRun.holds(ctx, tree, run) {
			continue
		}
		if why := unreadSince(ctx, tree, changed, run); why != "" {
			stale[attemptKey(run)] = why
		}
	}
	return stale
}

// localSources is paths as sorted local slash paths, less what generated names.
func localSources(paths []string, generated func(string) bool) []string {
	var out []string
	for _, c := range paths {
		if p := job.CleanPath(c); filepath.IsLocal(filepath.FromSlash(p)) && !generated(p) {
			out = append(out, p)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(out)))
}

// rowFiles is what a file-scoped postcondition's run has to have read: what the job's
// branch committed, else its diff, and what its result claims. A generated
// report or a deleted file has nothing to read.
func rowFiles(tree string, seen Observed, result job.Result, generated func(string) bool) []string {
	changed := seen.Changed
	if seen.LandedKnown {
		changed = seen.Landed
	}
	return slices.DeleteFunc(localSources(seen.own(slices.Concat(changed, result.ChangedPaths)), generated), func(p string) bool {
		info, err := os.Lstat(filepath.Join(tree, filepath.FromSlash(p)))
		return errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir()
	})
}

// changedSources are the sources row itself changed, deletions included. False when the
// change is unknown: none is claimed, or the diff is unread or starts from a guess.
// A tree other than its holder's checkout is unknown too.
func changedSources(tree string, row job.Job, seen Observed, result job.Result, generated func(string) bool) ([]string, bool) {
	if !seen.ChangedKnown || seen.baseGuessed || row.Integrating() || len(result.ChangedPaths) == 0 {
		return nil, false
	}
	if row.CheckoutRoot == "" || tree != row.CheckoutRoot {
		return nil, false
	}
	return localSources(seen.own(slices.Concat(seen.Changed, seen.Landed, result.ChangedPaths)), generated), true
}

// generated reports whether p, a workspace-relative slash path, is one magus maintains
// itself or a declared output of a project in s's workspace, the test `describe file`
// applies. A Store opened without a workspace knows only the first.
func (s *Store) generated(p string) bool {
	if types.IsMagusMaintained(p) {
		return true
	}
	ws, _ := s.loadedWorkspace()
	for _, project := range ws.Projects {
		for _, refs := range project.TargetOutputs {
			for _, ref := range refs {
				if ref.Rooted(project.Path).Match(p) {
					return true
				}
			}
		}
	}
	return false
}

// CurrentRun answers whether a run is current in tree: its check would mint there the
// run's cache key, or the key the run settled at. A cache HIT replays a run that began
// before the job's last write, and a `:rw` run rewrote a file it read. The clock calls
// both stale while their inputs are on disk.
type CurrentRun func(ctx context.Context, tree string, run job.CapturedRun) bool

func (c CurrentRun) holds(ctx context.Context, tree string, run job.CapturedRun) bool {
	return c != nil && c(ctx, tree, run)
}

// attemptKey names one recorded run: its attempt id, which no later run takes over, else its ref.
func attemptKey(run job.CapturedRun) string { return cmp.Or(run.AttemptID, run.Ref) }

// unreadSince says why run did not read each of paths, local slash paths under here, as
// they read now, or "" when it did.
func unreadSince(ctx context.Context, here string, paths []string, run job.CapturedRun) string {
	name := attemptKey(run)
	var driver types.VCSDriver
	if run.Revision != "" {
		driver = revisionReader(ctx, here, run.Revision)
	}
	started := time.UnixMilli(run.TimestampMs - run.DurationMs)
	var moved, later []string
	for _, p := range paths {
		if driver != nil {
			if same, decided := readsAsRevision(ctx, driver, here, run.Revision, p); decided {
				switch {
				case same:
					continue
				case !run.Dirty:
					moved = append(moved, p)
					continue
				}
				// A dirty run may have read this path edited, so only its file time can date it.
			}
		}
		if reason := stalePath(here, filepath.FromSlash(p), started); reason != "" {
			later = append(later, fmt.Sprintf("%s (%s)", p, reason))
		}
	}
	switch {
	case len(moved) > 0:
		return fmt.Sprintf("the changed paths read now as the run read them,"+
			" and %d in %s differ from %s, the clean revision run %s read: %s", len(moved), here, run.Revision, name, listPaths(moved))
	case len(later) > 0:
		return fmt.Sprintf("the paths in %s did not change after it started at %s. Run %s cannot establish that for %s",
			here, started.UTC().Format(time.RFC3339), name, listPaths(later))
	}
	return ""
}

// revisionReader is the VCS that reads revision in root, or nil when none can: without one
// a path missing at the revision and a revision missing from the store read alike.
func revisionReader(ctx context.Context, root, revision string) types.VCSDriver { //nolint:ireturn // the VCS driver is picked by detection at runtime
	driver, _ := resolveDriver(ctx, root)
	if driver == nil {
		return nil
	}
	if _, err := driver.FindCommit(ctx, root, revision); err != nil {
		return nil
	}
	return driver
}

// readsAsRevision reports whether p, a local slash path under root, reads now as it does at
// revision, a path absent from both reading the same. decided is false for a directory
// here: a revision holds one as a tree, or a submodule as another repository's commit,
// and neither compares with a file.
func readsAsRevision(ctx context.Context, driver types.VCSDriver, root, revision, p string) (same, decided bool) {
	full := filepath.Join(root, filepath.FromSlash(p))
	info, err := os.Lstat(full)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		_, err := driver.ReadRevisionFile(ctx, root, revision, p)
		return err != nil, true
	case err != nil:
		return false, true
	case info.IsDir():
		return false, false
	}
	then, err := driver.ReadRevisionFile(ctx, root, revision, p)
	if err != nil {
		return false, true
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(full)
		return err == nil && target == then, true
	case info.Mode().IsRegular():
		now, err := os.ReadFile(full)
		return err == nil && string(now) == then, true
	}
	return false, true
}

// listPaths names the first five of paths and counts the rest.
func listPaths(paths []string) string {
	shown := paths[:min(len(paths), 5)]
	if rest := len(paths) - len(shown); rest > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(shown, ", "), rest)
	}
	return strings.Join(shown, ", ")
}

// stalePath names the evidence that prevents dating rel to the run, or returns
// an empty string. Deletion leaves only a directory timestamp and a rename
// preserves the file's old time. A sibling edit can stamp the same directory.
func stalePath(root, rel string, t time.Time) string {
	for dir := filepath.Dir(rel); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(filepath.Join(root, dir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err.Error()
		}
		if err == nil && info.ModTime().After(t) {
			return fmt.Sprintf("directory %s modified", filepath.ToSlash(dir))
		}
		if dir == "." {
			break
		}
	}
	full := filepath.Join(root, rel)
	if _, err := os.Lstat(full); errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	var reason string
	err := filepath.WalkDir(full, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(t) {
			reason = "modified " + strings.TrimPrefix(path, root+string(filepath.Separator))
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return err.Error()
	}
	return reason
}

// sameContent reports whether left and right hold the same thing: the same bytes for a
// file, the same target for a symbolic link, which is never followed, and for a directory
// the same entries, each the same. A directory holding .git is a nested repository, such
// as a submodule, and is the same at the same HEAD with the same other entries: its .git
// points at metadata of its own checkout, which never matches another's. Both absent is
// the same; any other read failure is not.
func sameContent(ctx context.Context, left, right string) bool {
	li, lerr := os.Lstat(left)
	ri, rerr := os.Lstat(right)
	if lerr != nil || rerr != nil {
		return errors.Is(lerr, fs.ErrNotExist) && errors.Is(rerr, fs.ErrNotExist)
	}
	if li.Mode().Type() != ri.Mode().Type() {
		return false
	}
	switch {
	case li.Mode()&fs.ModeSymlink != 0:
		l, lerr := os.Readlink(left)
		r, rerr := os.Readlink(right)
		return lerr == nil && rerr == nil && l == r
	case li.IsDir():
		l, lerr := os.ReadDir(left)
		r, rerr := os.ReadDir(right)
		if lerr != nil || rerr != nil {
			return false
		}
		isGit := func(e fs.DirEntry) bool { return e.Name() == ".git" }
		if slices.ContainsFunc(l, isGit) || slices.ContainsFunc(r, isGit) {
			if !sameHead(ctx, left, right) {
				return false
			}
			l, r = slices.DeleteFunc(l, isGit), slices.DeleteFunc(r, isGit)
		}
		if len(l) != len(r) {
			return false
		}
		for i := range l {
			if l[i].Name() != r[i].Name() || !sameContent(ctx, filepath.Join(left, l[i].Name()), filepath.Join(right, r[i].Name())) {
				return false
			}
		}
		return true
	case li.Mode().IsRegular():
		l, lerr := os.ReadFile(left)
		r, rerr := os.ReadFile(right)
		return lerr == nil && rerr == nil && bytes.Equal(l, r)
	}
	return false
}

// sameHead reports whether the repositories checked out at left and right both read a
// HEAD, and the same one.
func sameHead(ctx context.Context, left, right string) bool {
	head := func(dir string) string {
		driver, _ := resolveDriver(ctx, dir)
		if driver == nil {
			return ""
		}
		c, err := driver.FindCommit(ctx, dir, "")
		if err != nil {
			return ""
		}
		return c.ID
	}
	l := head(left)
	return l != "" && l == head(right)
}

// resolveResultAttempts takes a portable snapshot for every evidence reference the
// holder supplied. It deliberately does not infer which gates exist from the result:
// verification compares these snapshots to the row's declared gates under the store
// lock, so an extra or missing reference never becomes authority. where names the
// checkouts resolve searched, for the refusal.
func resolveResultAttempts(ctx context.Context, result job.Result, resolve AttemptResolver, where string) (job.CapturedRun, []job.PostconditionAttempt, error) {
	if resolve == nil {
		return job.CapturedRun{}, nil, errors.New("jobs: no output resolver files a result's evidence")
	}
	var primary job.CapturedRun
	if err := refuseOwedReason(result); err != nil {
		return job.CapturedRun{}, nil, err
	}
	if result.Validation.Owed != "" && result.Validation.Unrun != "" {
		return job.CapturedRun{}, nil, errors.New("jobs: the result files its check as both owed and unrun: a check the machine would not seat is owed, and one the environment kept from running is unrun, so name one")
	}
	if ref := result.Validation.OutputRef; ref != "" {
		if result.Validation.Owed != "" {
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: the result files its check as owed and cites output ref %q, and an owed run has no ref, so name one or the other", ref)
		}
		if result.Validation.Unrun != "" {
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: the result files its check as unrun and cites output ref %q: a run that failed is cited by its ref alone, so name one or the other", ref)
		}
		attempt, err := resolve(ctx, ref)
		if err != nil {
			return job.CapturedRun{}, nil, err
		}
		if !attempt.Found {
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: the result's output ref %q names no run %s recorded", ref, where)
		}
		primary = attempt
	}
	seen := map[string]bool{}
	gates := make([]job.PostconditionAttempt, 0, len(result.VerificationEvidence))
	for _, evidence := range result.VerificationEvidence {
		switch {
		case evidence.GateID == "":
			return job.CapturedRun{}, nil, errors.New("jobs: each verification_evidence entry requires gate_id")
		case evidence.Owed != "" && evidence.Unrun != "":
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: postcondition %q is filed as both owed and unrun, so name one", evidence.GateID)
		case evidence.Owed != "" && evidence.OutputRef != "":
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: postcondition %q is filed as owed and cites output ref %q, and an owed run has no ref, so name one or the other", evidence.GateID, evidence.OutputRef)
		case evidence.Unrun != "" && evidence.OutputRef != "":
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: postcondition %q is filed as unrun and cites output ref %q: a run that failed is cited by its ref alone, so name one or the other", evidence.GateID, evidence.OutputRef)
		case evidence.Owed == "" && evidence.Unrun == "" && evidence.OutputRef == "":
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: postcondition %q names none of output_ref, owed or unrun, so it files nothing", evidence.GateID)
		}
		if seen[evidence.GateID] {
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: the result carries duplicate evidence for postcondition %q", evidence.GateID)
		}
		seen[evidence.GateID] = true
		if evidence.Owed != "" || evidence.Unrun != "" {
			continue
		}
		attempt, err := resolve(ctx, evidence.OutputRef)
		if err != nil {
			return job.CapturedRun{}, nil, err
		}
		if !attempt.Found {
			return job.CapturedRun{}, nil, fmt.Errorf("jobs: postcondition %q output ref %q names no run %s recorded", evidence.GateID, evidence.OutputRef, where)
		}
		gates = append(gates, job.PostconditionAttempt{PostconditionID: evidence.GateID, Attempt: attempt})
	}
	return primary, gates, nil
}

// owedReasons is the owed reason result files per postcondition id, "" for one it does not owe.
func owedReasons(result job.Result) map[string]string {
	owed := map[string]string{job.PrimaryPostconditionID: result.Validation.Owed}
	for _, evidence := range result.VerificationEvidence {
		owed[evidence.GateID] = evidence.Owed
	}
	return owed
}

// refuseOwedReason refuses a result owing a run for a reason [owedReasonError] refuses,
// and names where the reasons workers reach for go instead.
func refuseOwedReason(result job.Result) error {
	owed := owedReasons(result)
	for _, postcondition := range slices.Sorted(maps.Keys(owed)) {
		reason := owed[postcondition]
		if reason == "" {
			continue
		}
		err := owedReasonError(reason)
		if err == nil {
			continue
		}
		if _, blocked := blockedRef(reason); blocked {
			return fmt.Errorf("jobs: postcondition %q is filed as owed because %q, and %s", postcondition, reason, err.Error())
		}
		return fmt.Errorf("jobs: postcondition %q is filed as owed because %q, and %s:"+
			" a check the guard refused is filed %q with the ref its refusal printed, which the root clears,"+
			" a check the environment kept from running is filed as unrun with that cause, which fails the job,"+
			" the integrator regenerates an output outside the write paths, so that files nothing,"+
			" your orchestrator drops a postcondition that is not this job's or adds a deviation,"+
			" and a lint finding in a file this job did not change clears by linting the files it changed",
			postcondition, reason, err.Error(), owedBlocked+"<ref>")
	}
	return nil
}

// guardVerdictRef reports whether ref is shaped as a guard verdict's ref.
func guardVerdictRef(ref string) bool {
	kind, ok := journal.ClassifyRef(ref)
	return ok && kind.Prefix == journal.RefGuardVerdict
}

// refuseUnstoredVerdicts refuses a result owing a check as blocked by a guard verdict
// that neither this checkout's trail nor the holder's stores. A ref nobody can read is
// no evidence for the root.
func (s *Store) refuseUnstoredVerdicts(row job.Job, result job.Result) error {
	blocked := map[string]string{}
	for postcondition, reason := range owedReasons(result) {
		if ref, ok := blockedRef(reason); ok {
			blocked[postcondition] = ref
		}
	}
	if len(blocked) == 0 {
		return nil
	}
	ids := slices.Sorted(maps.Keys(blocked))
	trail, err := s.holderTrail(row.CheckoutRoot)
	if err != nil {
		return fmt.Errorf("reading the holder's trail for the guard verdicts %s owes postcondition(s) %s on: %w",
			row.ID, strings.Join(ids, ", "), err)
	}
	bases := slices.Compact(slices.DeleteFunc([]string{s.cacheDir, trail}, func(base string) bool { return base == "" }))
	for _, postcondition := range ids {
		if err := storedVerdict(bases, blocked[postcondition]); err != nil {
			return fmt.Errorf("jobs: postcondition %q is owed as blocked by %s, and %s", postcondition, blocked[postcondition], err.Error())
		}
	}
	return nil
}

// storedVerdict is nil when a trail under bases stores the guard verdict ref, and says
// where it looked otherwise.
func storedVerdict(bases []string, ref string) error {
	if len(bases) == 0 {
		return errors.New("this checkout knows no trail to read it from: file the result from the checkout the guard refused it in")
	}
	for _, base := range bases {
		_, err := recorder.ReadCallPayload(base, journal.Payload{Ref: ref})
		if err == nil {
			return nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("reading it under %s failed: %w", base, err)
		}
	}
	return fmt.Errorf("no guard verdict by that ref is stored under %s: cite the ref the refusal printed", strings.Join(bases, " or "))
}

// acrossCheckouts is resolve, falling back to the output stores of the checkouts job id
// and its descendants were taken in (see [Location.Outputs]) when resolve finds no run,
// and the phrase naming where it looked. A fallback that fails is skipped: a removed
// worktree has no store left to ask.
func (s *Store) acrossCheckouts(rows []job.Job, id string, resolve AttemptResolver) (AttemptResolver, string) {
	const here = "this checkout"
	if resolve == nil || s.outputs == nil {
		return resolve, here
	}
	self := ""
	if s.root != "" {
		self, _ = filepath.Abs(s.root)
	}
	var roots []string
	for _, row := range rows {
		if row.ID != id && !slices.ContainsFunc(job.Ancestors(rows, row.ID), func(a job.Job) bool { return a.ID == id }) {
			continue
		}
		if r := row.CheckoutRoot; r != "" && r != self && !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	if len(roots) == 0 {
		return resolve, here
	}
	return func(ctx context.Context, ref string) (job.CapturedRun, error) {
		attempt, err := resolve(ctx, ref)
		if err != nil || attempt.Found {
			return attempt, err
		}
		for _, root := range roots {
			if found, ferr := s.outputs(root)(ctx, ref); ferr == nil && found.Found {
				return found, nil
			}
		}
		return attempt, nil
	}, fmt.Sprintf("%s or %s", here, strings.Join(roots, ", "))
}

func closedStatus(row job.Job, result job.Result) Status {
	v := observedStatus(row, result, Observed{RegionsReason: "the job's checkout is unavailable"})
	v.ObservedGeneration = max(row.Generation, 1)
	return recordedVerdict(row, v)
}

// GradeGates returns the current verdict and the job with the checks it graded.
// It records neither, so the holder can inspect the commands before filing.
//
// The same VerifyGates every verdict comes from, so the answer cannot drift from the one
// `Wait` will reach: a probe with its own rules is a second contract, and the two disagree
// the first time either changes. What differs is only that nothing is written and the
// store's terminal-state rule is not applied, because a job still running is not a job
// being verified.
//
// It reads whatever the holder has filed so far, attempts included, and resolves nothing
// new; for a job still in flight that is usually nothing. That is the point: the gates that
// turn on evidence magus holds (files changed, symbols resolved) answer for a job that has
// filed no result at all.
//
// observe reads store's footprint cache and fills it, unless store is a dry run's.
func GradeGates(ctx context.Context, store *Store, id string, observe Observer) (job.Status, job.Job, error) {
	ctx = withFootprintCache(ctx, store.footprintCache())
	jobs, err := store.List(ctx, job.IncludingEnded())
	if err != nil {
		return job.Status{}, job.Job{}, err
	}
	i := slices.IndexFunc(jobs, func(row job.Job) bool { return row.ID == id })
	if i < 0 {
		return job.Status{}, job.Job{}, fmt.Errorf("jobs: there is no job %q", id)
	}
	row := inheritPostconditions(jobs[i], jobs)

	tries, err := store.Attempts(ctx)
	if err != nil {
		return job.Status{}, job.Job{}, err
	}
	ev, prior := evidenceAt(jobs[i], job.NewAttempts(tries).Result(id))
	tree := WorkTree(store.root, row)
	if row.State.Terminal() && missingCheckout(tree, row) {
		return closedStatus(row, ev.result), row, nil
	}
	var seen Observed
	if observe != nil {
		if seen, err = observe(ctx, row); err != nil {
			return job.Status{}, job.Job{}, err
		}
	}
	seen.TestSelection = store.testSelection()
	ws, unknown := store.loadedWorkspace()
	seen.projects, seen.projectsUnknown = ws.Projects, unknown
	seen.tries = job.NewAttempts(tries)
	seen.Stale = staleRuns(ctx, tree, seen, ev.result, store.generated, ev.runs()...)
	seen.changedFiles = rowFiles(tree, seen, ev.result, store.generated)
	seen.sources, seen.sourcesKnown = changedSources(tree, row, seen, ev.result, store.generated)
	seen.namedFiles = namedFiles(tree, row.EffectivePostconditions(), slices.Concat(seen.Changed, ev.result.ChangedPaths))
	// Graded against a row whose state is cleared, so the "already verified" rule does not
	// fire on a job that legitimately passed: this asks where the gates stand, and a job
	// that finished stands with all of them met.
	graded := gradedRow(tree, row, seen, ev.result)
	row = graded
	row.State = ""
	status := VerifyGates(row, ev.result, ev.attempt, ev.postconditionAttempts, jobs, seen)
	status.ObservedGeneration, status.PriorGeneration = max(row.Generation, 1), prior

	// The GATES decide this verdict, not the whole result. VerifyGates also applies the
	// rules a filed result must satisfy (a change set that is not empty, paths inside the
	// declared boundary, descendants the store carries), and a job still in flight has filed no result
	// to hold to them: inherited, they report every unfinished job as failing for reasons
	// that have nothing to do with what was asked. The violations stay in the status, so a
	// reader still sees them; only the verdict is narrowed to the question.
	status.Verified = !slices.ContainsFunc(status.Gates, func(g job.VerificationStatus) bool { return !g.Verified })
	return status, graded, nil
}

// ending is one live row the sweep ends, and the reason it records.
type ending struct {
	id, reason string
	landed     bool
}

// sweeper decides which live rows are provably dead as of one instant. It carries what
// one sweep should compute once however many passes it makes: the stat of each bound
// checkout, and jobs.stale_after, which is read only if some row needs it.
type sweeper struct {
	now    int64
	window func() (time.Duration, error)
	gone   map[string]bool
	// landed is the exited rows whose work is on the base, probed once before the lock
	// because the probe reads the VCS; see [Store.landings].
	landed map[string]landing
	// unheld is the rows [Store.Unheld] names. Only Prune reads it: a person's own
	// terminal binds nothing, so the sweep never ends a row on it.
	unheld map[string]bool
}

// landing is a probe's verdict on one exited row, valid while the row's Updated is the
// one it was probed at.
type landing struct {
	updated int64
	reason  string
}

// dead returns the live rows nobody will finish, with why. It repeats until a pass
// ends nothing, since ending a row can orphan another. A landed row ends no_return:
// only `magus job reap` records pass.
func (w *sweeper) dead(rows []job.Job) ([]ending, error) {
	rows = slices.Clone(rows)
	var out []ending
	for {
		x := indexRows(rows)
		var round []ending
		for _, row := range rows {
			if !row.State.Live() || row.ServerRun() || readOnly(row) != nil {
				continue
			}
			reason, err := w.reason(x, rows, row)
			if err != nil {
				return nil, err
			}
			if reason != "" {
				round = append(round, ending{id: row.ID, reason: reason, landed: w.proved(row.ID, reason)})
			}
		}
		if len(round) == 0 {
			return out, nil
		}
		for _, e := range round {
			i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == e.id })
			rows[i].State = job.StateNoReturn
		}
		out = append(out, round...)
	}
}

// proved reports reason as the landing probe's verdict on id.
func (w *sweeper) proved(id, reason string) bool {
	l, ok := w.landed[id]
	return ok && l.reason == reason
}

// rowIndex is one sweep round's rows by id, and the ids with a live child. Built once per
// round: asked of every live row, a scan of the plan per question made the sweep
// quadratic in the plan's size.
type rowIndex struct {
	byID      map[string]job.Job
	liveChild map[string]bool
}

func indexRows(rows []job.Job) rowIndex {
	x := rowIndex{byID: make(map[string]job.Job, len(rows)), liveChild: map[string]bool{}}
	for _, r := range rows {
		x.byID[r.ID] = r
		if r.Parent != "" && r.State.Live() {
			x.liveChild[r.Parent] = true
		}
	}
	return x
}

// endedAncestor is [job.EndedAncestor] over the index.
func (x rowIndex) endedAncestor(id string) (job.Job, bool) {
	seen := map[string]bool{id: true}
	cur, ok := x.byID[id]
	for ok && cur.Parent != "" && !seen[cur.Parent] {
		seen[cur.Parent] = true
		if cur, ok = x.byID[cur.Parent]; ok && cur.State.Terminal() {
			return cur, true
		}
	}
	return job.Job{}, false
}

// reason is why row is dead, or "" when it is not. See [sweeper.dead].
func (w *sweeper) reason(x rowIndex, rows []job.Job, row job.Job) (string, error) {
	if a, ok := x.endedAncestor(row.ID); ok {
		kin := "ancestor"
		if a.ID == row.Parent {
			kin = "parent"
		}
		return fmt.Sprintf("%s %s ended as %s, and its tree ends with it", kin, a.ID, a.State), nil
	}
	if row.PausedAt(w.now) {
		return "", nil
	}
	liveChild := x.liveChild[row.ID]
	if l, ok := w.landed[row.ID]; ok && landingCandidate(row) && l.updated == row.Updated && !liveChild {
		return l.reason, nil
	}
	if row.State != job.StateExited && w.checkoutGone(row.CheckoutRoot) {
		return fmt.Sprintf("taken in %s, which no longer exists", row.CheckoutRoot), nil
	}
	if Editing(row) && row.Registered != 0 && row.Overdue(w.now) {
		return fmt.Sprintf("%s%s ago", overdueReasonPrefix, time.Duration(w.now-row.Deadline)*time.Second), nil
	}
	// Only a registration says a holder took it; a checkout_root without one names no holder.
	if row.Registered != 0 || row.State != job.StateDeclared {
		return "", nil
	}
	if liveChild {
		return "", nil
	}
	window, err := w.window()
	if err != nil {
		return "", err
	}
	if !job.StaleAt(rows, row, w.now, window) {
		return "", nil
	}
	since, _ := job.IdleSince(rows, row)
	return fmt.Sprintf("declared and never taken, untouched for %s (jobs.stale_after is %s)",
		time.Duration(w.now-since)*time.Second, window), nil
}

// checkoutGone reports whether root names a directory that provably does not exist.
func (w *sweeper) checkoutGone(root string) bool {
	if root == "" {
		return false
	}
	gone, ok := w.gone[root]
	if !ok {
		_, err := os.Stat(root)
		gone = errors.Is(err, fs.ErrNotExist)
		w.gone[root] = gone
	}
	return gone
}

// sweep ends every row in f the [sweeper] proves dead, tombstones the binding records
// whose job's checkout is gone (see [Store.sweepRecords]), and returns the plan as written.
// A dry-run store ends the rows in the returned plan only.
//
// It is the module store's [job.WithSweep], run by every [job.Store.List].
func (s *Store) sweep(ctx context.Context, f job.Rows) (job.Rows, error) {
	clock := s.clock
	if clock == nil {
		clock = time.Now
	}
	w := &sweeper{now: clock().Unix(), window: sync.OnceValues(s.resolveStaleAfter), gone: map[string]bool{}}
	// A write runs retention, which forgets rows, so this goes first.
	if !s.dryRun {
		s.backfillHeads(ctx, f)
	}
	w.landed = s.landings(ctx, f.Jobs, w.now)
	if s.dryRun {
		dead, err := w.dead(f.Jobs)
		if err != nil {
			return job.Rows{}, err
		}
		endRows(f.Jobs, dead, w.now)
		return f, nil
	}
	f, ended, err := s.endDead(ctx, w, f)
	if err != nil {
		return job.Rows{}, err
	}
	s.sweepRecords(ctx, w, f.Jobs, ended)
	return f, nil
}

// headsPinnedMember is the header member listing each "<id>@<head>" already pinned.
const headsPinnedMember = "heads_pinned"

// backfillHeads pins each unlanded head [headsPinnedMember] does not list. A head it
// cannot pin stays unlisted, so the next sweep tries again. The sweep never fails on it.
func (s *Store) backfillHeads(ctx context.Context, f job.Rows) {
	if s.root == "" {
		return
	}
	listed := pinnedHeads(ctx, f)
	var todo []job.Job
	for _, row := range f.Jobs {
		if row.Head != "" && !row.Landed && !listed[headKey(row)] {
			todo = append(todo, row)
		}
	}
	if len(todo) == 0 {
		return
	}
	drv, why := resolveDriver(ctx, s.root)
	if drv == nil {
		slog.WarnContext(ctx, fmt.Sprintf("%d job head(s) are not pinned: %s", len(todo), why), attr.Notice("note"))
		return
	}
	var pinned []string
	var failed []error
	for _, row := range todo {
		if err := pinHead(ctx, drv, s.root, row); err != nil {
			failed = append(failed, err)
			continue
		}
		pinned = append(pinned, headKey(row))
	}
	if len(failed) > 0 {
		slog.WarnContext(ctx, fmt.Sprintf("%d job head(s) are not pinned", len(failed)), attr.Error(errors.Join(failed...)), attr.Notice("note"))
	}
	if len(pinned) == 0 {
		return
	}
	if err := s.listPinned(ctx, pinned); err != nil {
		slog.WarnContext(ctx, "job heads are pinned but not listed, so the next sweep reads them again", attr.Error(err), attr.Notice("note"))
	}
}

// listPinned adds pinned to [headsPinnedMember], dropping keys no row still has.
func (s *Store) listPinned(ctx context.Context, pinned []string) error {
	return s.Rewrite(ctx, func(cur *job.Rows) error {
		all := pinnedHeads(ctx, *cur)
		for _, key := range pinned {
			all[key] = true
		}
		var keys []string
		for _, row := range cur.Jobs {
			if all[headKey(row)] {
				keys = append(keys, headKey(row))
			}
		}
		raw, err := json.Marshal(keys)
		if err != nil {
			return fmt.Errorf("jobs: listing the pinned heads: %w", err)
		}
		*cur = cur.WithMember(headsPinnedMember, raw)
		return nil
	})
}

func headKey(row job.Job) string { return fmt.Sprintf("%s@%s", row.ID, row.Head) }

// pinnedHeads is the set [headsPinnedMember] lists. One that does not read lists
// nothing, which costs pinning again and loses nothing.
func pinnedHeads(ctx context.Context, f job.Rows) map[string]bool {
	var header struct {
		Heads []string `json:"heads_pinned"`
	}
	raw, err := json.Marshal(f)
	if err == nil {
		err = json.Unmarshal(raw, &header)
	}
	if err != nil {
		slog.WarnContext(ctx, "the job store's pinned heads do not read, so each is read again", attr.Error(err), attr.Notice("note"))
	}
	set := make(map[string]bool, len(header.Heads))
	for _, key := range header.Heads {
		set[key] = true
	}
	return set
}

// pinHead holds row's head under the job's pin. A name holding other work stays put,
// and git refuses a/b beside a. The head then goes under magus/heads/<head>.
func pinHead(ctx context.Context, drv types.VCSDriver, root string, row job.Job) error {
	if _, err := drv.FindCommit(ctx, root, row.Head); err != nil {
		return fmt.Errorf("%s's recorded head %.12s is in no store here: %w", row.ID, row.Head, err)
	}
	name := pinName(row.ID)
	if held, err := drv.FindCommit(ctx, root, name); err == nil {
		has, err := drv.IsAncestor(ctx, root, row.Head, held.ID)
		if err != nil {
			return fmt.Errorf("reading what %s holds: %w", name, err)
		}
		if has {
			return nil
		}
	} else if _, err := drv.Pin(ctx, root, name, row.Head); err == nil {
		return nil
	}
	if _, err := drv.Pin(ctx, root, "magus/heads/"+row.Head, row.Head); err != nil {
		return fmt.Errorf("pinning %s's head %.12s: %w", row.ID, row.Head, err)
	}
	return nil
}

// endDead ends every row in f that w proves dead, and reports whether it ended any. The
// verdict is reached twice: once lock-free, so a plan with nothing to end costs no lock,
// and again under the file lock against a fresh read, so a row another process revived in
// between is not ended on a stale view.
func (s *Store) endDead(ctx context.Context, w *sweeper, f job.Rows) (job.Rows, bool, error) {
	dead, err := w.dead(f.Jobs)
	if err != nil || len(dead) == 0 {
		return f, false, err
	}
	var ended endings
	err = s.Rewrite(ctx, func(cur *job.Rows) error {
		ended = endings{}
		var err error
		if dead, err = w.dead(cur.Jobs); err != nil {
			return err
		}
		dead = s.pinDead(ctx, cur.Jobs, dead)
		endRows(cur.Jobs, dead, w.now)
		f = *cur
		if len(dead) == 0 {
			return job.ErrSkipWrite
		}
		for _, e := range dead {
			i := slices.IndexFunc(cur.Jobs, func(r job.Job) bool { return r.ID == e.id })
			if err := ended.hold(ctx, s, cur.Jobs, cur.Jobs[i]); err != nil {
				return err
			}
		}
		return nil
	})
	out := s.notices
	if out == nil {
		out = os.Stderr
	}
	if err != nil {
		return job.Rows{}, false, err
	}
	for _, e := range dead {
		fmt.Fprintf(out, "ended %s: %s\n", e.id, e.reason)
		if strings.HasPrefix(e.reason, overdueReasonPrefix) {
			s.noteEnded(e.id, e.reason)
		}
	}
	if err := ended.record(ctx, w.now*1000); err != nil {
		return job.Rows{}, false, err
	}
	return f, len(dead) > 0, nil
}

// pinDead pins the work of each of dead and returns those it pinned. A row whose work
// cannot be pinned stays live, saying why, so no sweep ends work it could lose.
func (s *Store) pinDead(ctx context.Context, rows []job.Job, dead []ending) []ending {
	return slices.DeleteFunc(dead, func(e ending) bool {
		i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == e.id })
		err := s.pinWork(ctx, rows[i])
		if err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("%s stays live although %s", e.id, e.reason), attr.Error(err), attr.Notice("note"))
		}
		return err != nil
	})
}

// endRows ends each of dead in rows as no_return at now.
func endRows(rows []job.Job, dead []ending, now int64) {
	for _, e := range dead {
		i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == e.id })
		rows[i].State = job.StateNoReturn
		rows[i].EndReason = e.reason
		rows[i].Landed = e.landed
		rows[i].Updated = now
	}
}

// Ending is one live row [Store.Prune] ends, and the end_reason it records.
type Ending struct {
	ID     string `json:"id"     yaml:"id"`
	Reason string `json:"reason" yaml:"reason"`
}

// PruneOptions widens or previews [Store.Prune].
type PruneOptions struct {
	// All also ends a row a holder took and nobody touched within jobs.stale_after.
	All bool
	// DryRun decides what would end and writes nothing.
	DryRun bool
	// Open is the change list a named prune places each row's work against.
	Open OpenChanges
}

// Pruned is what [Store.Prune] ended, in the order they ended, and the exited rows it
// kept because the root may still reap them.
type Pruned struct {
	Ended []Ending `json:"ended"          yaml:"ended"`
	Kept  []Ending `json:"kept,omitempty" yaml:"kept,omitempty"`
}

// Prune ends, as no_return, every live row nobody is working ([sweeper.prunable]). Named
// rows and their descendants scope it; a name no row holds, or a named row it would not
// end, refuses it. A row ending only with its ancestor must be named too
// ([Store.refuseTreeEndings]). A bound actor is refused.
func (s *Store) Prune(ctx context.Context, opts PruneOptions, named ...string) (Pruned, error) {
	if actor := s.Actor(); actor.Bound() {
		return Pruned{}, refuse(actor, actor.Lease, "pruning ends other leases' rows, so it belongs to whoever declared the plan")
	}
	window, err := s.resolveStaleAfter()
	if err != nil {
		return Pruned{}, err
	}
	clock := s.clock
	if clock == nil {
		clock = time.Now
	}
	w := &sweeper{now: clock().Unix(), window: func() (time.Duration, error) { return window, nil }, gone: map[string]bool{}}

	f, err := s.Read(ctx)
	if err != nil {
		return Pruned{}, err
	}
	for _, id := range named {
		if !slices.ContainsFunc(f.Jobs, func(r job.Job) bool { return r.ID == id }) {
			return Pruned{}, fmt.Errorf("jobs: there is no job %q to prune: `%s` lists them", id, hint.LsJobs)
		}
	}
	// Probed outside the file lock, as the sweep does: the probe runs the VCS.
	w.landed = s.landings(ctx, f.Jobs, w.now)
	// So is the work a row ending with its tree holds, read in its checkout. The write
	// below holds the verdict against a fresh read, so a row that joined a tree since
	// is refused rather than ended on this view.
	var taken []job.Job
	var places map[string]endPlace
	if !opts.DryRun || len(named) > 0 {
		w.unheld = s.unheldSet(f.Jobs)
		preview, err := w.prunable(f.Jobs, window, opts.All, named)
		if err != nil {
			return Pruned{}, err
		}
		if !opts.DryRun {
			if taken, err = w.treeEndings(f.Jobs, preview, window); err != nil {
				return Pruned{}, err
			}
			if err := s.refuseTreeEndings(ctx, f.Jobs, preview, taken, named); err != nil {
				return Pruned{}, err
			}
		}
		// Only a named prune is a person ending these rows; an unnamed one sweeps,
		// and its waiting work stays counted.
		if len(named) > 0 {
			if places, err = s.placePrune(ctx, w, f.Jobs, preview, opts.Open); err != nil {
				return Pruned{}, err
			}
		}
	}

	var out, kept []Ending
	var ended endings
	err = s.Rewrite(ctx, func(cur *job.Rows) error {
		ended = endings{}
		w.unheld = s.unheldSet(cur.Jobs)
		var err error
		if out, err = w.prunable(cur.Jobs, window, opts.All, named); err != nil {
			return err
		}
		if err := endsEachNamed(out, named); err != nil {
			return err
		}
		kept = w.awaitingReap(cur.Jobs, out, window, named)
		for k, e := range out {
			if p, ok := places[e.ID]; ok {
				out[k].Reason = p.reason(e.Reason)
			}
		}
		if opts.DryRun || len(out) == 0 {
			return job.ErrSkipWrite
		}
		fresh, err := w.treeEndings(cur.Jobs, out, window)
		if err != nil {
			return err
		}
		for _, row := range fresh {
			if !slices.ContainsFunc(taken, func(r job.Job) bool { return r.ID == row.ID }) {
				return fmt.Errorf("jobs: %s joined a tree this prune ends after it was read, so nothing was ended: prune again to see it", row.ID)
			}
		}
		var unpinned []error
		for _, e := range out {
			i := slices.IndexFunc(cur.Jobs, func(r job.Job) bool { return r.ID == e.ID })
			if err := s.pinWork(ctx, cur.Jobs[i]); err != nil {
				unpinned = append(unpinned, err)
			}
		}
		if len(unpinned) > 0 {
			return fmt.Errorf("jobs: nothing was pruned, since work would go unpinned: %w", errors.Join(unpinned...))
		}
		for _, e := range out {
			i := slices.IndexFunc(cur.Jobs, func(r job.Job) bool { return r.ID == e.ID })
			cur.Jobs[i].State = job.StateNoReturn
			cur.Jobs[i].EndReason = e.Reason
			cur.Jobs[i].Landed = w.proved(e.ID, e.Reason) || places[e.ID].landed
			cur.Jobs[i].Updated = w.now
			if err := ended.hold(ctx, s, cur.Jobs, cur.Jobs[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Pruned{}, err
	}
	pruned := Pruned{Ended: out, Kept: kept}
	if err := ended.record(ctx, w.now*1000); err != nil {
		return pruned, err
	}
	return pruned, nil
}

// placePrune places the work of each row a named prune ends ([Store.placeEnds]). A row
// the landing probe proved is left out: its end records the landing already.
func (s *Store) placePrune(ctx context.Context, w *sweeper, rows []job.Job, out []Ending, open OpenChanges) (map[string]endPlace, error) {
	var ids []string
	for _, e := range out {
		if !w.proved(e.ID, e.Reason) {
			ids = append(ids, e.ID)
		}
	}
	places, refused := s.placeEnds(ctx, rows, ids, open)
	var errs []error
	for _, id := range ids {
		if err := refused[id]; err != nil {
			errs = append(errs, err)
		}
	}
	return places, errors.Join(errs...)
}

// prunable is what [Store.Prune] ends, repeated to a fixed point like [sweeper.dead]
// because ending a row orphans its children.
func (w *sweeper) prunable(rows []job.Job, window time.Duration, all bool, scope []string) ([]Ending, error) {
	rows = slices.Clone(rows)
	var out []Ending
	for {
		flagged := job.List{Jobs: rows}.Flag(w.now, window)
		kept := w.worked(rows, window, all, scope)
		x := indexRows(rows)
		var round []Ending
		for _, row := range rows {
			if !row.State.Live() || row.ServerRun() || readOnly(row) != nil || kept[row.ID] || !inScope(rows, row, scope) {
				continue
			}
			reason, err := w.reason(x, rows, row)
			if err != nil {
				return nil, err
			}
			if reason == "" {
				reason = w.pruneReason(row, flagged, window)
			}
			if reason != "" {
				round = append(round, Ending{ID: row.ID, Reason: reason})
			}
		}
		if len(round) == 0 {
			return out, nil
		}
		for _, e := range round {
			i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == e.ID })
			rows[i].State = job.StateNoReturn
		}
		out = append(out, round...)
	}
}

// inScope reports row named in scope, or a descendant of one. An empty scope holds every row.
func inScope(rows []job.Job, row job.Job, scope []string) bool {
	if len(scope) == 0 || slices.Contains(scope, row.ID) {
		return true
	}
	return slices.ContainsFunc(job.Ancestors(rows, row.ID), func(a job.Job) bool { return slices.Contains(scope, a.ID) })
}

// endsEachNamed refuses a prune that would leave a named row live. Naming it asked
// for its end, which ending the rest alone would hide.
func endsEachNamed(out []Ending, named []string) error {
	var left []string
	for _, id := range named {
		if !slices.ContainsFunc(out, func(e Ending) bool { return e.ID == id }) {
			left = append(left, id)
		}
	}
	if len(left) == 0 {
		return nil
	}
	return fmt.Errorf("jobs: prune would not end %s: nothing shows nobody is working it, so nothing was ended (`magus job prune --dry-run` lists what it ends)",
		strings.Join(left, ", "))
}

// worked is the ids Prune keeps: a row a holder may still be working, a paused row
// until its pause lapses, a row [sweeper.awaitsReap] holds, and each one's ancestors.
func (w *sweeper) worked(rows []job.Job, window time.Duration, all bool, named []string) map[string]bool {
	kept := map[string]bool{}
	for _, row := range rows {
		if w.awaitsReap(row, window, named) || w.awaitsRetake(row, window, named) {
			kept[row.ID] = true
			for _, a := range job.Ancestors(rows, row.ID) {
				kept[a.ID] = true
			}
			continue
		}
		paused := row.State.Live() && row.PausedAt(w.now)
		if !paused && (!Editing(row) || row.Registered == 0 || w.unheld[row.ID]) {
			continue
		}
		if !paused && (row.Overdue(w.now) || (all && window > 0 && w.now-row.Updated >= int64(window/time.Second))) {
			continue
		}
		kept[row.ID] = true
		for _, a := range job.Ancestors(rows, row.ID) {
			kept[a.ID] = true
		}
	}
	return kept
}

// Exit releases the root's binding before the grader can reject a submission.
// Give the holder the idle window to retake the checkout after rejection.
func (w *sweeper) awaitsRetake(row job.Job, window time.Duration, named []string) bool {
	if row.State != job.StateRunning || row.Rejection == nil || !w.unheld[row.ID] ||
		row.Overdue(w.now) || slices.Contains(named, row.ID) {
		return false
	}
	return window <= 0 || w.now-max(row.Updated, row.Rejection.At) < int64(window/time.Second)
}

// awaitsReap reports an exited row idle under jobs.stale_after, or any exited row while
// it is 0. Its root reaps it soon after it exits; a fork in between must not end it.
func (w *sweeper) awaitsReap(row job.Job, window time.Duration, named []string) bool {
	if row.State != job.StateExited || row.ServerRun() || slices.Contains(named, row.ID) {
		return false
	}
	return window <= 0 || w.now-row.Updated < int64(window/time.Second)
}

// awaitingReap is each row in scope that [sweeper.awaitsReap] kept, and why, for prune
// to say. A row in ended is left out.
func (w *sweeper) awaitingReap(rows []job.Job, ended []Ending, window time.Duration, scope []string) []Ending {
	var out []Ending
	for _, row := range rows {
		if !w.awaitsReap(row, window, scope) || !inScope(rows, row, scope) ||
			slices.ContainsFunc(ended, func(e Ending) bool { return e.ID == row.ID }) {
			continue
		}
		idle := time.Duration(w.now-row.Updated) * time.Second
		until := fmt.Sprintf("until it is idle for jobs.stale_after (%s)", window)
		if window <= 0 {
			until = "while jobs.stale_after is 0"
		}
		out = append(out, Ending{ID: row.ID, Reason: fmt.Sprintf("exited %s ago, so it waits for `%s` %s; naming it ends it now",
			idle, hint.JobReap.With(row.ID), until)})
	}
	return out
}

// pruneReason is why Prune ends a row the sweep would keep, or "" when it keeps it too.
func (w *sweeper) pruneReason(row job.Job, flagged job.List, window time.Duration) string {
	idle := time.Duration(w.now-row.Updated) * time.Second
	switch {
	case row.State == job.StateExited:
		return fmt.Sprintf("exited %s ago and nobody collected its result with `magus job reap`", idle)
	case slices.Contains(flagged.Overdue, row.ID):
		return fmt.Sprintf("%s%s ago", overdueReasonPrefix, time.Duration(w.now-row.Deadline)*time.Second)
	case w.unheld[row.ID]:
		return unheldReason
	case !slices.Contains(flagged.Stale, row.ID):
		return ""
	case row.Registered == 0:
		since, _ := job.IdleSince(flagged.Jobs, row)
		return fmt.Sprintf("declared and never taken, untouched for %s (jobs.stale_after is %s)", time.Duration(w.now-since)*time.Second, window)
	default:
		return fmt.Sprintf("taken, then untouched for %s (jobs.stale_after is %s)", idle, window)
	}
}

// unheldReason is the end_reason of a row Prune ends because [Store.Unheld] names it.
const unheldReason = "taken, and no binding record names it, so no session holds it"

// unheldSet is [Store.Unheld] as a set.
func (s *Store) unheldSet(rows []job.Job) map[string]bool {
	set := map[string]bool{}
	for _, id := range s.Unheld(rows) {
		set[id] = true
	}
	return set
}

// overdueReasonPrefix opens the end_reason of a row ended for passing its deadline.
const overdueReasonPrefix = "overdue: its deadline passed "

// resolveStaleAfter is jobs.stale_after from the workspace's own magus.yaml. Workspace
// only, like every rule that acts rather than reports: a value in one person's global
// config must not end rows in a repository that never chose it.
func (s *Store) resolveStaleAfter() (time.Duration, error) {
	if s.staleAfter != nil {
		return *s.staleAfter, nil
	}
	cfg, err := config.LoadWorkspaceOnly(s.root)
	if err != nil {
		return 0, fmt.Errorf("jobs: read jobs.stale_after to end untaken jobs: %w", err)
	}
	return cfg.Jobs.StaleAfter, nil
}
