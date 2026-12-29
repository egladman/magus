package jobs

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
)

// ResultSchema is the JSON Schema for [job.Result], embedded so a harness can give a
// holder a response format without magus having to render one. Generated from the struct
// itself; see [DeclarationSchema].
//
//go:embed gen/result.schema.json
var ResultSchema string

// Status is kept as the internal package spelling for callers that predate
// job.Status. The public type lives in types because it now crosses the typed Buzz
// boundary from magus\job.wait.
type Status = job.Status

// Observer answers what magus itself saw of a job, for the gates that are graded against
// the tree rather than against the output store. Supplied by the caller for the same
// reason AttemptResolver is: the work is IO, and the store's lock must not be held across
// it. A nil Observer means nobody looked, which is what leaves Observed zero and fails any
// gate that needed the answer.
type Observer func(ctx context.Context, row job.Job) (Observed, error)

// Observed is what magus itself saw of the job, as opposed to what the holder reported.
//
// Every observation carries a Known flag, so its absence is stated rather than assumed: a
// gate that needed an observation nobody could make fails naming it, instead of passing
// on an empty value.
type Observed struct {
	// TestSelection resolves the forwarded selector dialect from loaded dispatch
	// metadata. The bool says the answer is known; nil or unknown keeps evidence
	// arguments strict instead of guessing from a target name.
	TestSelection func(types.LeaseCheck) (string, bool)

	// Changed are the paths that actually differ from the job's checkpoint, as the
	// CALLER computed them. The caller resolves it for the same reason it resolves an
	// attempt: nothing here reads a VCS, a file or a graph while the store's lock is held.
	Changed []string
	// ChangedKnown says the diff was computed, so an empty Changed means "this job
	// changed nothing" rather than "nobody looked". Without it the two are one value
	// and a gate would be satisfied by a failed observation.
	ChangedKnown bool
	// Integrated records branches reachable from checkout HEAD.
	Integrated       []string
	IntegratedKnown  bool
	IntegratedReason string
	// ChangedFrom is the checkpoint the diff was taken against, named in violations so
	// a reader can re-run the comparison.
	ChangedFrom string
	// ChangedRevision is the bare revision Changed was read from, for a caller that reads
	// more of the same diff; ChangedFrom may carry prose around it.
	ChangedRevision string
	// Landed are the paths the job's own branch committed (see landedSince).
	// LandedReason says why an observer that looked could not read them.
	Landed       []string
	LandedKnown  bool
	LandedReason string
	// Inherited are the paths merges of the base brought in and nothing else touched
	// (see inheritedFromBase). InheritedReason says why a merge could not be judged.
	Inherited       []string
	InheritedReason string
	// Rekey grades each changed path-keyed file: a job may re-key or drop only the rows of files it moved or deleted.
	Rekey map[string]Rekeying
	// baseGuessed says the diff starts from a fallback, not the merge base.
	baseGuessed bool
	// sources are the files a derived check may owe a run for: see [changedSources].
	sources      []string
	sourcesKnown bool
	// changedFiles are what a file-scoped postcondition's run must have read: rowFiles.
	changedFiles []string
	// namedFiles says which postcondition arguments name a file: see [namedFiles].
	namedFiles map[string]bool
	// Regenerated are the declared outputs of the row's write paths that the diff may
	// hold. Empty when the workspace could not be read, which leaves them refused.
	Regenerated []RegeneratedOutput
	// Present are the paths that exist in the tree right now, and PresentKnown says
	// somebody looked. Separate from Changed because they answer different questions: a
	// file can exist and be untouched, or be deleted and therefore changed.
	Present      []string
	PresentKnown bool
	// Symbols is what the knowledge graph says about each symbol a gate named, keyed by
	// the name as declared. SymbolsKnown says the graph was readable; a name the graph
	// could answer for but did not find is present in the map with Defined false, which
	// is a real answer and not a missing one.
	Symbols      map[string]SymbolFact
	SymbolsKnown bool
	// Signatures is what the graph says about each symbol a signature postcondition named, read
	// against the postcondition's declared signature and keyed by the name. Known under SymbolsKnown,
	// since both come from one pass over the graph.
	Signatures map[string]SymbolFact
	// conflicts are the names two postconditions declared different signatures for, which one
	// graph read cannot answer for both. Only inherited postconditions reach here that way: a row's
	// own are refused at declaration.
	conflicts map[string]bool
	// Regions are the declarations the lines of Changed land in, read over the same
	// revision and only for those paths. RegionsKnown says the VCS answered, so an empty
	// Regions means "no line of the diff" rather than "nobody looked"; a backend that
	// declines the capability leaves it false. RegionsReason says why, for a reader who
	// would otherwise take the silence for an empty footprint.
	//
	// Graded only against a job's declaration claims; see claimViolations.
	Regions       []job.RegionChange
	RegionsKnown  bool
	RegionsReason string
	// GreenGate is the newest green ci gate recorded for this checkout's branch, with
	// the tier of the change since it. The zero value means none was found or assessed.
	GreenGate GreenGate
	// Stale holds, by [attemptKey], each run behind the job's evidence that read a changed path
	// other than it reads now, with why: the job wrote after it, so its pass graded other
	// files. A run absent from it read the tree as it stands, or was never compared.
	Stale map[string]string
	// CurrentRun is the observer's answer to whether a recorded run is current in a tree,
	// which clears it of Stale and of the waiter-evidence read test. Nil answers no.
	CurrentRun CurrentRun
	// DefaultCharms are the default_charms in effect in the job's checkout, which `magus
	// run` stacks under the charms a target names. A check is resolved against them before
	// it is compared with a recorded run; nil resolves every check to the charms it names.
	DefaultCharms []string
	// AddedExports are the exported symbols the diff added, and LeftUnreferenced the
	// symbols that lost their last use in it and are still defined. SymbolDeltaKnown says
	// both were read. They feed report fields and never decide a verdict.
	AddedExports     []string
	LeftUnreferenced []string
	SymbolDeltaKnown bool
	// anyLease accepts a run recorded under any lease. Integration grades runs in the
	// integrator's own tree, where its validators run checks under their own leases.
	anyLease bool
	// tries are the store's attempts. An integration owes runs their
	// results owe.
	tries job.Attempts
	// projects narrow what a lint is graded over ([newLintReader]). projectsUnknown says why
	// they were not read; each lint is then graded over every changed file under its project.
	projects        []*types.Project
	projectsUnknown string
}

// own is paths less those a merge of the base brought in.
func (o Observed) own(paths []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return slices.Contains(o.Inherited, job.CleanPath(p)) })
}

// owesNoRun reports a check the fork derived whose project holds no source the job
// changed. A check the row's author declared always owes its run.
func (o Observed) owesNoRun(gate job.Postcondition, check types.LeaseCheck) bool {
	if !gate.Derived || gate.Kind != job.PostconditionKindCheck || !o.sourcesKnown {
		return false
	}
	if isLintCheck(check) {
		r := newLintReader(o.projects, o.projectsUnknown, check.Project)
		return !slices.ContainsFunc(o.sources, func(file string) bool {
			return r.reads(file) || r.importsFile(file)
		})
	}
	return len(filesIn(path.Clean(check.Project), o.sources)) == 0
}

// lintable is changed less the files under a lint check's project that its lint does not
// read. Any other check keeps every file.
func (o Observed) lintable(c types.LeaseCheck, changed []string) []string {
	if !isLintCheck(c) {
		return changed
	}
	r := newLintReader(o.projects, o.projectsUnknown, c.Project)
	return slices.DeleteFunc(slices.Clone(changed), func(f string) bool { return r.holds(f) && !r.reads(f) })
}

// lintUnknown says why a lint check is graded over every file under its project. It is ""
// when the lint's inputs were read, and for any other check.
func (o Observed) lintUnknown(c types.LeaseCheck) string {
	if !isLintCheck(c) {
		return ""
	}
	if r := newLintReader(o.projects, o.projectsUnknown, c.Project); r.unknown != "" {
		return "its lint was graded over " + r.judgedBy()
	}
	return ""
}

// scopeNotes tells a reader when the run behind a verified check covered less than the
// check names, by test selection or by file.
func (o Observed) scopeNotes(id string, check types.LeaseCheck, ref string, run job.CapturedRun) []string {
	if o.GreenGate.covers(check) {
		return nil
	}
	var notes []string
	if scopedRun(check, run, o.TestSelection) {
		notes = append(notes, fmt.Sprintf("postcondition %q was graded on output ref %q, a run scoped with `-- %s`:"+
			" -run and -skip select tests inside the packages `%s` runs, so it ran every package the check does",
			id, ref, strings.Join(run.ExtraArgs, " "), CheckCommand(check)))
	}
	if narrowedFiles(check, run, o.namedFiles, o.TestSelection) {
		notes = append(notes, fmt.Sprintf("postcondition %q was graded on output ref %q, a run over the files this job changed: `-- %s`",
			id, ref, strings.Join(run.ExtraArgs, " ")))
	}
	return notes
}

// A findings job may use its write paths as scratch. Its output is the
// recorded conclusion and the check that supports it.
func findingsViolations(rep job.Result, seen Observed) []string {
	var violations []string
	if len(rep.Findings) == 0 || slices.ContainsFunc(rep.Findings, func(s string) bool { return strings.TrimSpace(s) == "" }) {
		violations = append(violations, "file a nonempty conclusion in findings")
	}
	if rep.Validation.OutputRef == "" {
		violations = append(violations, "a findings delivery requires recorded output from its declared check")
	}
	if !seen.ChangedKnown {
		violations = append(violations, "could not verify that the prototype was discarded")
	}
	if len(rep.ChangedPaths) != 0 || len(seen.Changed) != 0 {
		violations = append(violations, "a findings delivery must return its checkout to its checkpoint")
	}
	return violations
}

// GreenGate is a passing ci gate and what changed since it.
type GreenGate struct {
	// Commit is the revision the gate ran at; empty means there is no gate.
	Commit string
	// Projects are the projects the gate covered.
	Projects []string
	// Tier is the tier of the change from Commit to the tree now.
	Tier check.Tier
}

// covers reports whether the gate vouches for a check that runs ci: the gate covered
// the check's project, and the change since it tiers trivial, so no step of ci can
// observe it. The gate may predate the job; the tier, not the timestamp, is what rules
// out a stale verdict.
func (g GreenGate) covers(c types.LeaseCheck) bool {
	project := path.Clean(c.Project)
	if c.Project == "" {
		project = "."
	}
	return g.Commit != "" && c.Target == types.TargetCI && g.Tier == check.RiskTrivial && slices.Contains(g.Projects, project)
}

// SymbolFact is what the graph knows about one symbol a gate named.
type SymbolFact struct {
	// DefinedIn are the files that define the symbol, so a `symbol` + `changed` gate can
	// ask whether the diff touched one of them. Empty means the graph resolved nothing.
	DefinedIn []string
	// ReferenceCount is how many places reference it, which is what `unreferenced` grades.
	ReferenceCount int
	// SameNameDefinitions is one defining file per graph symbol a BARE name matched, filled only
	// when it matched more than one: the graph grades the top-ranked match silently, so a
	// gate on an ambiguous name would grade whichever symbol happened to rank first.
	SameNameDefinitions []string
	// Signature is the declaration as the index renders it, empty when it holds none.
	// SignatureMatch says a declared signature the reader was asked about matched it, and is
	// false when none was asked about.
	Signature      string
	SignatureMatch bool
}

// Defined reports whether the symbol resolves at all. Derived rather than stored: a bool
// beside DefinedIn is a second copy of len(DefinedIn) > 0, and the two can disagree.
func (f SymbolFact) Defined() bool { return len(f.DefinedIn) > 0 }

// missing names the observation this kind and condition need and did not get, or "" when
// magus looked. Absence of evidence never satisfies a gate: a guard that cannot ask must
// stand down, and a gate that cannot verify must refuse, or the cheapest way to pass one
// is to break the observation.
func (o Observed) missing(kind job.PostconditionKind, expect job.PostconditionExpect) string {
	switch {
	case kind == job.PostconditionKindPaths && expect == job.ExpectChanged && !o.ChangedKnown:
		return "magus could not read what this job changed, so there is no diff to hold the declared paths against"
	case kind == job.PostconditionKindPaths && expect != job.ExpectChanged && !o.PresentKnown:
		return "magus could not read the tree, so it cannot say whether the declared paths are there"
	case kind == job.PostconditionKindSymbol && expect == job.ExpectChanged && !o.ChangedKnown:
		return "magus could not read what this job changed, so it cannot say whether the declared symbols moved"
	case kind == job.PostconditionKindSymbol && !o.SymbolsKnown:
		return fmt.Sprintf("magus could not read the symbol graph, so it cannot say what the declared symbols are. `%s` builds it", hint.GraphBuild.String())
	}
	return ""
}

// holds grades ONE declared subject, and returns the reason when it does not. The reason
// is per subject rather than per gate because a partial result is the common case: the
// migration lands and the test beside it does not, and a verdict naming only the gate
// makes the reader re-derive which half is missing.
func (o Observed) holds(kind job.PostconditionKind, expect job.PostconditionExpect, declared, signature string) (bool, string) {
	from := o.ChangedFrom
	if from == "" {
		from = "the job's checkpoint"
	}
	switch kind {
	case job.PostconditionKindPaths:
		switch expect {
		case job.ExpectChanged:
			if o.covering(declared, o.Changed) {
				return true, ""
			}
			return false, fmt.Sprintf("nothing matching %q changed since %s, so this postcondition is unmet", declared, from)
		case job.ExpectPresent:
			if o.covering(declared, o.Present) {
				return true, ""
			}
			return false, fmt.Sprintf("nothing matching %q is in the tree, so this postcondition is unmet", declared)
		case job.ExpectAbsent, job.ExpectPassed, job.ExpectSignature, job.ExpectUnreferenced:
			if !o.covering(declared, o.Present) {
				return true, ""
			}
			return false, fmt.Sprintf("%q is still in the tree, and this postcondition expects it gone", declared)
		}
	case job.PostconditionKindCheck, job.PostconditionKindSymbol:
		if expect == job.ExpectSignature {
			return o.signatureHolds(declared, signature)
		}
		return o.symbolHolds(expect, declared, from)
	}
	return false, fmt.Sprintf("postcondition kind %q with expectation %q is not one magus grades, so it is unmet", kind, expect)
}

// signatureHolds grades a signature postcondition. Every answer short of a compared match is unmet:
// an index with no signature for the symbol has nothing to compare, not a match.
func (o Observed) signatureHolds(declared, signature string) (bool, string) {
	if o.conflicts[declared] {
		return false, fmt.Sprintf("this job and an ancestor declare different signatures for %q, and a symbol has one", declared)
	}
	fact, asked := o.Signatures[declared]
	switch {
	case !asked:
		return false, fmt.Sprintf("magus did not ask the symbol graph about the signature of %q, so this postcondition is unmet", declared)
	case !fact.Defined():
		return false, fmt.Sprintf("%q is defined nowhere the graph can see, so it has no signature to hold", declared)
	case fact.Signature == "":
		return false, fmt.Sprintf("the symbol index holds no signature for %q, so nothing could be compared with `%s`", declared, signature)
	case !fact.SignatureMatch:
		return false, fmt.Sprintf("%q is declared `%s`, and this postcondition expects `%s`", declared, fact.Signature, signature)
	}
	return true, ""
}

func (o Observed) symbolHolds(expect job.PostconditionExpect, declared, from string) (bool, string) {
	fact, asked := o.Symbols[declared]
	if !asked {
		// A name nobody asked the graph about reads as undefined and unreferenced, which
		// would satisfy `absent` and `unreferenced` on no evidence.
		return false, fmt.Sprintf("magus did not ask the symbol graph about %q, so this postcondition is unmet", declared)
	}
	switch expect {
	case job.ExpectPresent:
		if fact.Defined() {
			return true, ""
		}
		return false, fmt.Sprintf("%q is defined nowhere the graph can see, so this postcondition is unmet", declared)
	case job.ExpectAbsent:
		if !fact.Defined() {
			return true, ""
		}
		return false, fmt.Sprintf("%q is still defined in %s, and this postcondition expects it gone", declared, strings.Join(fact.DefinedIn, ", "))
	case job.ExpectUnreferenced:
		if !fact.Defined() {
			// The graph counts references into a definition, so with none left a caller
			// that still names it is invisible here, and zero is not evidence.
			return false, fmt.Sprintf("%q is defined nowhere the graph can see, so it cannot count what still names it;"+
				" hold a removal to `absent` and a check that builds its callers", declared)
		}
		if fact.ReferenceCount == 0 {
			return true, ""
		}
		return false, fmt.Sprintf("%d place(s) still reference %q, and this postcondition expects none", fact.ReferenceCount, declared)
	case job.ExpectChanged, job.ExpectPassed, job.ExpectSignature:
		if !fact.Defined() {
			return false, fmt.Sprintf("%q is defined nowhere the graph can see, so nothing of it could have changed", declared)
		}
		// covers(), not a bare equality: a definition file is compared with the same
		// matcher a paths gate uses, so one question is not answered two ways.
		for _, file := range fact.DefinedIn {
			if o.covering(file, o.Changed) {
				return true, ""
			}
		}
		return false, fmt.Sprintf("%q is defined in %s, and none of that changed since %s", declared, strings.Join(fact.DefinedIn, ", "), from)
	}
	return false, fmt.Sprintf("expectation %q is not one magus grades for a symbol, so this postcondition is unmet", expect)
}

// integratorTargets are the root targets an integrator runs over every merged tree.
var integratorTargets = []string{"go-test", lintTarget}

// integratorPostconditions are the check postconditions an integration row holds beyond its declaration, one
// per [integratorTargets] entry no postcondition of the row already runs at the root: the integrator
// files their runs as evidence, and a row grading them as undeclared could never pass.
func integratorPostconditions(row job.Job) ([]job.Postcondition, error) {
	if !row.Integrating() {
		return nil, nil
	}
	declared := row.EffectivePostconditions()
	taken := make(map[string]bool, len(declared))
	for _, g := range declared {
		taken[g.ID] = true
	}
	checks, err := effectiveChecks(row)
	if err != nil {
		return nil, err
	}
	var postconditions []job.Postcondition
	for _, target := range integratorTargets {
		if slices.ContainsFunc(checks, func(g postconditionCheck) bool {
			return g.Postcondition.Kind == job.PostconditionKindCheck && g.Check.Target == target && g.Check.Project == "."
		}) {
			continue
		}
		postcondition, err := unrunPostcondition(".", target, taken).Module()
		if err != nil {
			return nil, err
		}
		postconditions = append(postconditions, postcondition)
	}
	return postconditions, nil
}

// OwedNoSeat is the reason a worker files a check as owed when the machine would not
// seat it, its build budget full or its memory short. It is a fallback, not the normal
// path: a worker's run waits for a seat where the harness lets it.
const OwedNoSeat = "no seat"

// owedRemoteCI is the reason a check is owed when the workspace declares a
// remote CI (ci.remote_gate) that runs it on the pull request.
const owedRemoteCI = "remote CI runs it"

// owedBlocked opens `blocked: <ref>`: the ref of the guard verdict that kept the check
// from passing. Its worker cannot clear that, so verification holds it as a violation
// the root clears with a run of its own.
const owedBlocked = "blocked: "

// blockedRef is the ref after [owedBlocked] in reason, and whether reason opens so.
func blockedRef(reason string) (string, bool) {
	ref, ok := strings.CutPrefix(reason, owedBlocked)
	return strings.TrimSpace(ref), ok
}

// owedReasonError is nil for a reason a run may be owed for: [OwedNoSeat], [owedRemoteCI],
// or [owedBlocked] naming a guard verdict's ref. It says what is wrong with any other.
func owedReasonError(reason string) error {
	if ref, blocked := blockedRef(reason); blocked {
		if !guardVerdictRef(ref) {
			return fmt.Errorf("%q names no guard verdict (grd and 16 hex characters): cite the ref the refusal that blocked the check printed", ref)
		}
		return nil
	}
	if reason == OwedNoSeat || reason == owedRemoteCI {
		return nil
	}
	return fmt.Errorf("the reasons a run is owed are %q, %q and %q followed by the guard verdict that blocked it", OwedNoSeat, owedRemoteCI, owedBlocked)
}

// owedPostconditions are the checks the jobs row merges filed as owed (see [OwedNoSeat]), one
// postcondition per check no postcondition in held or before it covers. A merged job is one whose id names a
// branch row integrates.
func owedPostconditions(row job.Job, declared []job.Job, tries job.Attempts, held []job.Postcondition) ([]job.Postcondition, error) {
	if !row.Integrating() {
		return nil, nil
	}
	taken := make(map[string]bool, len(held))
	for _, g := range held {
		taken[g.ID] = true
	}
	heldChecks, err := readPostconditionChecks(held)
	if err != nil {
		return nil, err
	}
	var (
		postconditions []job.Postcondition
		owed           []types.LeaseCheck
	)
	covered := func(c types.LeaseCheck) bool {
		return slices.ContainsFunc(heldChecks, func(g postconditionCheck) bool {
			return g.Postcondition.Kind == job.PostconditionKindCheck && checkCovers(g.Check, c)
		}) ||
			slices.ContainsFunc(owed, func(o types.LeaseCheck) bool { return checkCovers(o, c) })
	}
	for _, d := range declared {
		result := tries.Result(d.ID)
		if result == nil || !slices.Contains(row.Integrates, d.ID) {
			continue
		}
		checks, err := owedChecks(d, *result)
		if err != nil {
			return nil, err
		}
		for _, c := range checks {
			if covered(c) {
				continue
			}
			view := unrunPostcondition(cmp.Or(c.Project, "."), c.Target, taken)
			view.Check = c
			postcondition, err := view.Module()
			if err != nil {
				return nil, err
			}
			postconditions, owed = append(postconditions, postcondition), append(owed, c)
		}
	}
	return postconditions, nil
}

// owedChecks are the checks d's result files as owed rather than citing a run.
func owedChecks(d job.Job, result job.Result) ([]types.LeaseCheck, error) {
	owed := map[string]bool{}
	if result.Validation.Owed != "" {
		owed[job.PrimaryPostconditionID] = true
	}
	for _, e := range result.VerificationEvidence {
		if e.Owed != "" {
			owed[e.GateID] = true
		}
	}
	checks, err := effectiveChecks(d)
	if err != nil {
		return nil, err
	}
	var out []types.LeaseCheck
	for _, g := range checks {
		if g.Postcondition.Kind == job.PostconditionKindCheck && owed[g.Postcondition.ID] {
			out = append(out, g.Check)
		}
	}
	return out, nil
}

// checkCovers reports whether a run of full is also a run of c: the same script, or the
// same target in the same project with c's args or none, since a run with no args covers
// every package and test a narrower one selects.
func checkCovers(full, c types.LeaseCheck) bool {
	if full.Script != "" || c.Script != "" {
		return sameLeaseCheck(&full, &c)
	}
	name := func(target string) string {
		_, tail, ok := strings.Cut(target, "::")
		if !ok {
			return target
		}
		return tail
	}
	return name(full.Target) == name(c.Target) && path.Clean(cmp.Or(full.Project, ".")) == path.Clean(cmp.Or(c.Project, ".")) &&
		(len(full.Args) == 0 || slices.Equal(full.Args, c.Args))
}

// regeneratedAs is the declared output that holds file, when the row's write paths regenerate one.
func (o Observed) regeneratedAs(file string) (RegeneratedOutput, bool) {
	i := slices.IndexFunc(o.Regenerated, func(r RegeneratedOutput) bool { return r.Holds(file) })
	if i < 0 {
		return RegeneratedOutput{}, false
	}
	return o.Regenerated[i], true
}

// covering reports whether any observed path is covered by the declared glob.
func (o Observed) covering(declared string, paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return job.Covers(declared, p) })
}

func observedStatus(row job.Job, rep job.Result, seen Observed) Status {
	added, deleted := netLines(seen.Regions)
	return Status{
		LinesAdded: added, LinesDeleted: deleted,
		Job: row.ID, Unresolved: rep.Unresolved, Command: rep.Validation.Command,
		Footprint: seen.Regions, FootprintKnown: seen.RegionsKnown, FootprintReason: seen.RegionsReason,
		FootprintUnclaimed: unclaimedFootprint(row, seen.Regions),
		SymbolDeltaKnown:   seen.SymbolDeltaKnown,
		LeftUnreferenced:   sortedCopy(seen.LeftUnreferenced),
		UndeclaredExports:  undeclaredExports(row, seen.AddedExports),
	}
}

// recordedVerdict answers a wait on an ended row with the verdict it ended under. A job is
// verified once. Its checkout may be gone, and the diff rules would then read another tree.
func recordedVerdict(row job.Job, v Status) Status {
	v.Verified = row.State == job.StatePass
	said := fmt.Sprintf("job %s ended %s; that recorded verdict stands, and nothing was graded again", row.ID, row.State)
	if row.EndReason != "" {
		said += ": " + row.EndReason
	}
	if v.Verified {
		v.Notes = append(v.Notes, said)
	} else {
		v.Violations = append(v.Violations, said+". Fork a new job to try the work again")
	}
	return v
}

// VerifyGates checks a holder's result against the job it was given: every changed path
// inside the declared write paths, outside the deny list and in the diff magus observed, no
// descendant still live, descendants the store carries, and a recorded passing run behind
// the primary check and every postcondition.
//
// IT VERIFIES EVIDENCE, NOT ASSERTIONS: every rule turns on something magus already holds,
// and VerificationEvidence has no passed bit by design. Whether the work is
// GOOD, and whether the
// prose Criteria were met, stay the reading of whoever forked the job.
//
// att and postconditionAttempts are what an output store recorded, and seen is what the caller
// observed of the tree; nothing here resolves either, so no IO runs under the store's lock.
func VerifyGates(row job.Job, rep job.Result, att job.CapturedRun, postconditionAttempts []job.PostconditionAttempt, declared []job.Job, seen Observed) Status {
	v := observedStatus(row, rep, seen)

	if rep.Job != "" && rep.Job != row.ID {
		v.Violations = append(v.Violations, fmt.Sprintf("the result is filed under job %q and this one is %q", rep.Job, row.ID))
	}
	if row.State.Terminal() {
		return recordedVerdict(row, v)
	}

	checkDelivery(&v, row, rep, seen)
	if !row.ReadOnly && !row.Integrating() && row.Delivery != job.DeliveryFindings {
		v.Violations = append(v.Violations, diffViolations(row, rep, seen)...)
		v.Violations = append(v.Violations, claimViolations(row, seen, v.FootprintUnclaimed)...)
	}
	unnamed := unnamedLanded(rep, seen)
	if !row.Integrating() {
		v.Violations = append(v.Violations, landedViolations(row, unnamed, seen)...)
		if seen.ChangedKnown && !seen.LandedKnown && seen.LandedReason != "" {
			v.Notes = append(v.Notes, fmt.Sprintf("what the branch committed could not be read (%s), so the write paths graded changed_paths alone", seen.LandedReason))
		}
	}
	graded := rep
	graded.ChangedPaths = slices.Concat(rep.ChangedPaths, unnamed)
	v.Violations = append(v.Violations, denyViolations(row, graded, seen)...)
	var live []string
	for _, d := range job.Descendants(declared, row.ID) {
		if d.State.Live() {
			live = append(live, fmt.Sprintf("%s (%s)", d.ID, d.State))
		}
	}
	if len(live) > 0 {
		v.Violations = append(v.Violations, fmt.Sprintf("job %s still has live descendants, %s, and a job is not done while work it"+
			" handed out is: wait on them, or end them with `%s`", row.ID, strings.Join(live, ", "), hint.JobExit.With("<job>")))
	}
	for _, id := range rep.Descendants {
		if !slices.ContainsFunc(declared, func(r job.Job) bool { return r.ID == id }) {
			v.Violations = append(v.Violations, fmt.Sprintf("the result names descendant %q and no job declares it,"+
				" so that branch of the plan is one nobody is tracking", id))
		}
	}

	v.Violations = append(v.Violations, ungradable(row)...)

	// ONE list, from EffectivePostconditions, so the primary check is graded by the same loop as
	// every other postcondition and lands in Gates like one. Grading it separately meant a job
	// declaring only `--check` reported no postconditions at all to anything that read Gates,
	// which is how `describe job` came to show an empty postcondition list on a job with a check.
	// The check is a postcondition here too, so verification_evidence may name it by its
	// id.
	integrated, err := integratorPostconditions(row)
	if err != nil {
		v.Violations = append(v.Violations, err.Error())
		return v
	}
	gates := append(row.EffectivePostconditions(), integrated...)
	owedRuns, err := owedPostconditions(row, declared, seen.tries, gates)
	if err != nil {
		v.Violations = append(v.Violations, err.Error())
		return v
	}
	gates = append(gates, owedRuns...)
	gateChecks, err := readPostconditionChecks(gates)
	if err != nil {
		v.Violations = append(v.Violations, fmt.Sprintf("job %s: %v", row.ID, err))
		return v
	}
	checkOf := make(map[string]types.LeaseCheck, len(gateChecks))
	for _, g := range gateChecks {
		checkOf[g.Postcondition.ID] = g.Check
	}
	declaredGates := make(map[string]job.Postcondition, len(gates))
	for _, gate := range gates {
		declaredGates[gate.ID] = gate
	}

	attemptByGate := make(map[string]job.CapturedRun, len(postconditionAttempts))
	for _, snapshot := range postconditionAttempts {
		if _, declared := declaredGates[snapshot.PostconditionID]; !declared {
			v.Violations = append(v.Violations, fmt.Sprintf("job %s carries an attempt snapshot for undeclared postcondition %q", row.ID, snapshot.PostconditionID))
			continue
		}
		if _, exists := attemptByGate[snapshot.PostconditionID]; exists {
			v.Violations = append(v.Violations, fmt.Sprintf("job %s carries duplicate attempt snapshots for postcondition %q", row.ID, snapshot.PostconditionID))
			continue
		}
		attemptByGate[snapshot.PostconditionID] = snapshot.Attempt
	}
	evidenceByGate := make(map[string]string, len(rep.VerificationEvidence))
	for _, evidence := range rep.VerificationEvidence {
		if _, declared := declaredGates[evidence.GateID]; !declared {
			v.Violations = append(v.Violations, fmt.Sprintf("the result carries evidence for undeclared postcondition %q", evidence.GateID))
			continue
		}
		if _, exists := evidenceByGate[evidence.GateID]; exists {
			v.Violations = append(v.Violations, fmt.Sprintf("the result carries duplicate evidence for postcondition %q", evidence.GateID))
			continue
		}
		evidenceByGate[evidence.GateID] = evidence.OutputRef
	}

	// validation.output_ref is the check's evidence unless the result filed
	// it only under verification_evidence. Two refs for one check leave no
	// run to grade.
	if filed, ok := evidenceByGate[job.PrimaryPostconditionID]; !ok || rep.Validation.OutputRef != "" {
		if ok && filed != rep.Validation.OutputRef {
			v.Violations = append(v.Violations, fmt.Sprintf("the result names output ref %q for postcondition %q in validation and %q in verification_evidence; name one run",
				rep.Validation.OutputRef, job.PrimaryPostconditionID, filed))
		}
		evidenceByGate[job.PrimaryPostconditionID] = rep.Validation.OutputRef
		attemptByGate[job.PrimaryPostconditionID] = att
	}

	owedByGate := map[string]string{}
	if rep.Validation.Owed != "" {
		owedByGate[job.PrimaryPostconditionID] = rep.Validation.Owed
	}
	for _, evidence := range rep.VerificationEvidence {
		if evidence.Owed != "" {
			owedByGate[evidence.GateID] = evidence.Owed
		}
	}

	unrunByGate := map[string]string{}
	if rep.Validation.Unrun != "" {
		if _, declared := declaredGates[job.PrimaryPostconditionID]; !declared {
			v.Violations = append(v.Violations, fmt.Sprintf("the result says the check did not run (%s), but job %s declares no check;"+
				" report each postcondition's run under verification_evidence", rep.Validation.Unrun, row.ID))
		}
		unrunByGate[job.PrimaryPostconditionID] = rep.Validation.Unrun
	}
	for _, evidence := range rep.VerificationEvidence {
		if evidence.Unrun != "" {
			unrunByGate[evidence.GateID] = evidence.Unrun
		}
	}

	if seen.InheritedReason != "" {
		v.Notes = append(v.Notes, fmt.Sprintf("what a merge of the base brought in could not be read (%s), so every changed file counts as the job's own", seen.InheritedReason))
	}
	statusByGate := map[string]job.VerificationStatus{}
	for _, gate := range gates {
		if strings.TrimSpace(evidenceByGate[gate.ID]) == "" && seen.owesNoRun(gate, checkOf[gate.ID]) {
			statusByGate[gate.ID] = job.VerificationStatus{ID: gate.ID, Verified: true}
			v.Notes = append(v.Notes, fmt.Sprintf("postcondition %q owes no run: the fork derived it, and this job changed no source in project %s", gate.ID, path.Clean(checkOf[gate.ID].Project)))
			continue
		}
		if cause, unrun := unrunByGate[gate.ID]; unrun && strings.TrimSpace(evidenceByGate[gate.ID]) == "" {
			statusByGate[gate.ID] = job.VerificationStatus{ID: gate.ID, Violations: []string{
				fmt.Sprintf("did not run: %s; it fails until the check runs where that is fixed", cause),
			}}
			continue
		}
		if reason, owed := owedByGate[gate.ID]; owed && strings.TrimSpace(evidenceByGate[gate.ID]) == "" {
			statusByGate[gate.ID] = owedGate(row, gate, reason)
			if len(statusByGate[gate.ID].Violations) == 0 {
				v.Notes = append(v.Notes, fmt.Sprintf("postcondition %q is owed (%s): the integration that merges %s runs it", gate.ID, reason, row.ID))
			}
			continue
		}
		check := checkOf[gate.ID]
		if note := seen.lintUnknown(check); note != "" {
			v.Notes = append(v.Notes, fmt.Sprintf("postcondition %q: %s", gate.ID, note))
		}
		statusByGate[gate.ID] = verifyCheckedGate(row, gate, check, evidenceByGate[gate.ID], attemptByGate[gate.ID], seen)
		if gate.Kind == job.PostconditionKindCheck && statusByGate[gate.ID].Verified {
			v.Notes = append(v.Notes, seen.scopeNotes(gate.ID, check, evidenceByGate[gate.ID], attemptByGate[gate.ID])...)
		}
	}
	v.Notes = append(v.Notes, regradeReadElsewhere(row, gates, checkOf, evidenceByGate, attemptByGate, seen, statusByGate)...)
	failDependents(gates, statusByGate)
	for _, gate := range gates {
		status := statusByGate[gate.ID]
		v.Gates = append(v.Gates, status)
		v.Violations = append(v.Violations, prefixedGateViolations(status)...)
	}
	for _, dependency := range row.DependsOn {
		i := slices.IndexFunc(declared, func(candidate job.Job) bool { return candidate.ID == dependency })
		switch {
		case i < 0:
			v.Violations = append(v.Violations, fmt.Sprintf("job %s depends_on %q, but no such job is declared", row.ID, dependency))
		case declared[i].State != job.StatePass:
			v.Violations = append(v.Violations, fmt.Sprintf("job %s depends_on %q, which is %s rather than pass", row.ID, dependency, declared[i].State))
		}
	}
	v.Verified = len(v.Violations) == 0
	return v
}

// failDependents unverifies, in statusByGate, each postcondition whose depends_on has not
// verified. A dependency may be declared after its consumer, so it repeats until no status
// changes. Declaration.Validate rejects cycles, so that fixed point is always reached.
func failDependents(gates []job.Postcondition, statusByGate map[string]job.VerificationStatus) {
	for changed := true; changed; {
		changed = false
		for _, gate := range gates {
			status := statusByGate[gate.ID]
			for _, dependency := range gate.DependsOn {
				dependencyStatus, ok := statusByGate[dependency]
				if ok && (dependencyStatus.Verified || dependencyStatus.Owed != "" && len(dependencyStatus.Violations) == 0) {
					continue
				}
				violation := fmt.Sprintf("depends_on postcondition %q has not verified", dependency)
				if !slices.Contains(status.Violations, violation) {
					status.Violations = append(status.Violations, violation)
				}
				if status.Verified {
					status.Verified = false
					changed = true
				}
			}
			statusByGate[gate.ID] = status
		}
	}
}

// netLines sums the lines each side of the footprint covers.
func netLines(regions []job.RegionChange) (added, deleted int) {
	for _, r := range regions {
		n := r.Lines[1] - r.Lines[0] + 1
		if n <= 0 {
			continue
		}
		if r.Side == job.RegionOld {
			deleted += n
		} else {
			added += n
		}
	}
	return added, deleted
}

// undeclaredExports are the added exports no symbol postcondition of row names, sorted. row already
// carries its ancestors' symbol postconditions (see inheritPostconditions), so an export the root declared
// two levels up is declared here. A postcondition names an export by its qualified form
// (`Postcondition#Signature`) or by its last segment.
func undeclaredExports(row job.Job, added []string) []string {
	named := map[string]bool{}
	for _, postcondition := range row.Postconditions {
		if postcondition.Resolve().Kind != job.PostconditionKindSymbol {
			continue
		}
		for _, name := range postcondition.Symbols {
			named[strings.TrimSpace(name)] = true
		}
	}
	var out []string
	for _, export := range added {
		last := export[strings.LastIndexAny(export, "#.")+1:]
		if !named[export] && !named[last] {
			out = append(out, export)
		}
	}
	return sortedCopy(out)
}

func sortedCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func checkDelivery(v *Status, row job.Job, rep job.Result, seen Observed) {
	switch {
	case row.Delivery == job.DeliveryFindings:
		v.Violations = append(v.Violations, findingsViolations(rep, seen)...)
	case row.ReadOnly && len(rep.ChangedPaths) > 0:
		v.Violations = append(v.Violations, fmt.Sprintf("job %s is read-only and the result claims %d changed path(s)", row.ID, len(rep.ChangedPaths)))
	case row.Integrating() && len(rep.ChangedPaths) == 0:
		switch {
		case !seen.ChangedKnown || len(seen.Changed) != 0:
			v.Violations = append(v.Violations, "integration row claims no changed paths without an observed empty diff")
		case !seen.IntegratedKnown:
			v.Violations = append(v.Violations, "integration reachability unknown: "+seen.IntegratedReason)
		default:
			reached := true
			for _, branch := range row.Integrates {
				if !slices.Contains(seen.Integrated, branch) {
					reached = false
					v.Violations = append(v.Violations, "integration branch not reached: "+branch)
				}
			}
			if reached {
				v.Notes = append(v.Notes, fmt.Sprintf("integration row changed nothing: %s were already in %s; its checks are the proof", strings.Join(row.Integrates, ", "), seen.ChangedFrom))
			}
		}
	case !row.ReadOnly && len(rep.ChangedPaths) == 0:
		// A holder that wrote nothing has not done the work or has not reported it, and
		// the two are the same thing to whoever is deciding whether to integrate. A job
		// that genuinely writes nothing is read_only, which is the declaration that says so.
		v.Violations = append(v.Violations, fmt.Sprintf("job %s is not read-only and the result claims no changed paths at all", row.ID))
	case row.Integrating():
		// The change is the merge range, and its write paths were computed from it at fork.
	default:
		for _, p := range rep.ChangedPaths {
			if _, ok := job.Matching(row.Paths.Write, p); ok {
				continue
			}
			// magus rewrites such a file beside a job's change (the merge driver writes
			// .gitattributes from the output globs), so no job declares it.
			if types.IsMagusMaintained(p) {
				v.Notes = append(v.Notes, fmt.Sprintf("changed path %q is outside the job's write paths and is one magus maintains itself,"+
					" regenerated beside the change, so it was not graded against them", p))
				continue
			}
			if seen.rekeyAllows(p) {
				v.Notes = append(v.Notes, fmt.Sprintf("changed path %q is outside the job's write paths and only re-keys or drops rows of files the job moved or deleted, so it was not graded against them", p))
				continue
			}
			if o, ok := seen.regeneratedAs(p); ok {
				v.Notes = append(v.Notes, fmt.Sprintf("changed path %q is outside the job's write paths and is an output %s regenerates from them (%s),"+
					" so it was not graded against them", p, o.Target, o.Output))
				continue
			}
			v.Violations = append(v.Violations, fmt.Sprintf("changed path %q is %s (%s)%s", p, outsideWritePaths, strings.Join(row.Paths.Write, ", "), seen.rekeyWhy(p)))
		}
	}
}

// unnamedLanded are the paths the branch committed that no claim covers.
func unnamedLanded(rep job.Result, seen Observed) []string {
	return slices.DeleteFunc(slices.Clone(seen.Landed), func(p string) bool {
		return slices.ContainsFunc(rep.ChangedPaths, func(claim string) bool { return job.Covers(claim, p) })
	})
}

// landedViolations grades what the branch committed and the result leaves out.
func landedViolations(row job.Job, unnamed []string, seen Observed) []string {
	var out []string
	for _, p := range unnamed {
		if _, ok := job.Matching(row.Paths.Write, p); ok || types.IsMagusMaintained(p) || seen.rekeyAllows(p) {
			continue
		}
		out = append(out, fmt.Sprintf("the branch committed %q since %s, the result leaves it out, and it is %s (%s)%s: take it off the branch, or ask your orchestrator to widen the row",
			p, cmp.Or(seen.ChangedFrom, "the job's checkpoint"), outsideWritePaths, strings.Join(row.Paths.Write, ", "), seen.rekeyWhy(p)))
	}
	return out
}

// diffViolations holds a writing job's claim to what magus observed since its checkpoint:
// every claimed path is in the diff, and something in the diff is inside the write paths.
// A diff nobody could read fails, since a claim checked against nothing is an attestation.
func diffViolations(row job.Job, rep job.Result, seen Observed) []string {
	if !seen.ChangedKnown {
		return []string{fmt.Sprintf("magus could not read what job %s changed since its checkpoint, so its changed_paths"+
			" cannot be checked against the tree; declare the job with a checkpoint (`%s`)", row.ID, hint.VCSCheckpoint.With("-o", "name"))}
	}
	from := seen.ChangedFrom
	if from == "" {
		from = "the job's checkpoint"
	}
	var out []string
	for _, p := range rep.ChangedPaths {
		if !slices.ContainsFunc(seen.Changed, func(c string) bool { return job.Covers(p, c) }) {
			out = append(out, fmt.Sprintf("the result claims %q changed, and the diff since %s does not show it", p, from))
		}
	}
	if !slices.ContainsFunc(seen.Changed, func(c string) bool { _, ok := job.Matching(row.Paths.Write, c); return ok }) {
		out = append(out, fmt.Sprintf("nothing in the diff since %s is inside its write paths (%s)", from, strings.Join(row.Paths.Write, ", ")))
	}
	return out
}

func prefixedGateViolations(status job.VerificationStatus) []string {
	if status.Verified {
		return nil
	}
	out := make([]string, 0, len(status.Violations))
	for _, violation := range status.Violations {
		out = append(out, fmt.Sprintf("postcondition %q: %s", status.ID, violation))
	}
	return out
}

// owedGate is the status of a postcondition its result files as owed for reason. A worker's
// check owed for a seat or to remote CI holds no violation; one the harness blocked holds
// one until the root runs it. It is never verified either way.
func owedGate(row job.Job, gate job.Postcondition, reason string) job.VerificationStatus {
	status := job.VerificationStatus{ID: gate.ID, Owed: reason}
	ref, blocked := blockedRef(reason)
	switch err := owedReasonError(reason); {
	case gate.Kind != job.PostconditionKindCheck:
		status.Violations = append(status.Violations, fmt.Sprintf("files a %s postcondition as owed, and only a check has a run to owe", gate.Kind))
	case row.Integrating():
		status.Violations = append(status.Violations, fmt.Sprintf("an integration runs the checks it owns: its check waits for a seat itself, so it raises budget_wait or frees a holder, or after %s, which no seat clears, frees memory and runs the check again",
			types.MemoryPressureHigh))
	case err != nil:
		status.Violations = append(status.Violations, fmt.Sprintf("files its run as owed because %q, and %v", reason, err))
	case blocked:
		status.Violations = append(status.Violations, fmt.Sprintf("is owed because the harness blocked its run (%s), which its worker cannot clear:"+
			" the root reads `%s`, runs the check where nothing blocks it, and grades that run with `%s`",
			ref, hint.QueryRef.With(ref), hint.JobReap.With(row.ID, "--evidence", gate.ID+"=<ref>")))
	}
	return status
}

func verifyGate(row job.Job, gate job.Postcondition, ref string, attempt job.CapturedRun, seen Observed) job.VerificationStatus {
	if gate.Kind != job.PostconditionKindCheck {
		return verifySubjectGate(gate, seen)
	}
	check, err := PostconditionCheck(gate)
	if err != nil {
		return job.VerificationStatus{ID: gate.ID, OutputRef: strings.TrimSpace(ref), Violations: []string{err.Error()}}
	}
	return verifyCheckedGate(row, gate, check, ref, attempt, seen)
}

// verifyCheckedGate is [verifyGate] with gate's check already read.
func verifyCheckedGate(row job.Job, gate job.Postcondition, check types.LeaseCheck, ref string, attempt job.CapturedRun, seen Observed) job.VerificationStatus {
	if kind := gate.Kind; kind != job.PostconditionKindCheck {
		return verifySubjectGate(gate, seen)
	}
	status := job.VerificationStatus{ID: gate.ID, OutputRef: strings.TrimSpace(ref)}
	if seen.GreenGate.covers(check) {
		status.Verified = true
		return status
	}
	if status.OutputRef == "" {
		status.Violations = append(status.Violations, "carries no output_ref, so there is no run to reopen")
		return status
	}
	if !attempt.Found {
		status.Violations = append(status.Violations, fmt.Sprintf("no run is recorded for output ref %q", status.OutputRef))
		return status
	}
	status.Scope = runScope(check, attempt, seen.namedFiles, seen.TestSelection)
	if row.Created > 0 {
		// Compared in whole seconds, the resolution the declaration is stamped in: a run in
		// the declaring second cannot be ordered against it either way, and a check run
		// straight after its fork is exactly that run.
		captured := attempt.TimestampMs / 1000
		switch {
		case attempt.TimestampMs == 0:
			status.Violations = append(status.Violations, "records no timestamp, so Magus cannot prove the evidence was captured after this job was declared")
		case captured < row.Created:
			status.Violations = append(status.Violations, fmt.Sprintf("was captured before job declaration (second %d < %d), so historical output cannot close this job", captured, row.Created))
		}
	}
	if why, ok := seen.Stale[attemptKey(attempt)]; ok {
		status.Violations = append(status.Violations, fmt.Sprintf("the run behind output ref %q cannot verify the current tree. It proves the work only if %s", status.OutputRef, why))
	}
	if check.Script != "" && !seen.anyLease && attempt.Lease == "" {
		status.Violations = append(status.Violations, fmt.Sprintf("the run behind output ref %q acted under no lease, so it is not this job's evidence: record the script under lease %q",
			status.OutputRef, row.ID))
	}
	// An unleased run is accepted: the orchestrator runs a check under no lease.
	if !seen.anyLease && attempt.Lease != "" && attempt.Lease != row.ID {
		status.Violations = append(status.Violations, fmt.Sprintf("the run behind output ref %q acted under lease %q, not this job's lease %q, so it is another job's evidence",
			status.OutputRef, attempt.Lease, row.ID))
	}
	changed := seen.lintable(check, seen.changedFiles)
	if !ranOver(check, attempt, seen.DefaultCharms, changed, seen.namedFiles, seen.TestSelection) {
		status.Violations = append(status.Violations, fmt.Sprintf("output ref %q records `%s` and this postcondition's check runs `%s`, so the evidence is from a different run%s",
			status.OutputRef, recordedCommand(attempt), expectedCommand(check, seen.DefaultCharms), runGap(check, attempt, changed, seen.namedFiles, seen.TestSelection)))
	}
	if attempt.Failed {
		status.Violations = append(status.Violations, runFailed(status.OutputRef, check, seen.namedFiles, seen.TestSelection))
	}
	status.Verified = len(status.Violations) == 0
	return status
}

// ranCheck reports whether a recorded run is a run of this check.
//
// The spell filter is compared only when BOTH sides name one. A row that names
// `go::go-test` and an attempt the store recorded under a bare target are the same run
// selected two ways, and rejecting that pair would make the rule fire on spelling rather
// than on identity. Target and project are compared always: those are what a run IS.
//
// A CHARM SET is part of that identity, so `generate` and `generate:rw` are two runs, not
// one spelled twice: charmless `generate` gates drift and fails on it, while
// `generate:rw` writes the output and cannot fail. The store records the charms a run
// actually executed under (cache.reproTarget renders `name:charm`), which in a workspace
// setting default_charms includes the defaults. So the check is resolved the way `magus
// run` resolves it, defaults stacked under its own charms, before the sets are compared:
// otherwise `magus run test .` records `test:rw` and can never satisfy its own check.
//
// The args past `--` are compared when the attempt records them, save the -run and -skip
// of a [scopedRun], which VerifyGates notes beside the grade. Nil args are not compared:
// the run forwarded none, or its record predates the field, and either way it narrowed
// nothing it can show.
func ranCheck(c types.LeaseCheck, a job.CapturedRun, defaults []string, selection testSelection) bool {
	if c.Script != "" {
		// A recorded script stores its argv, so absent means empty.
		if len(a.ExtraArgs) != len(c.Args) || (len(c.Args) > 0 && !slices.Equal(a.ExtraArgs, c.Args)) {
			return false
		}
		// `magus buzz --record` stores its run under `buzz <script>` and `magus buzz -t`
		// under `buzz -t <script>`, in the workspace project, with no charms.
		prefix := "buzz "
		if c.Test {
			prefix = "buzz -t "
		}
		script, ran := strings.CutPrefix(a.Target, prefix)
		return ran && path.Clean(script) == path.Clean(c.Script) && path.Clean(a.Project) == "."
	}
	if a.ExtraArgs != nil && !slices.Equal(a.ExtraArgs, c.Args) && !scopedRun(c, a, selection) {
		return false
	}
	spell, target, _ := strings.Cut(resolveCheck(c, defaults).Target, "::")
	if target == "" {
		spell, target = "", spell
	}
	if !sameRun(target, a.Target) || path.Clean(c.Project) != path.Clean(a.Project) {
		return false
	}
	return spell == "" || a.Spell == "" || spell == a.Spell
}

// ranOver is ranCheck for a job that changed the files in changed. A
// file-scoped check judges only the files it is handed, so its list is graded
// against changed and never compared verbatim.
func ranOver(c types.LeaseCheck, a job.CapturedRun, defaults, changed []string, named map[string]bool, selection testSelection) bool {
	if fileScoped(c, named, selection) && onlyFiles(a.ExtraArgs) && len(changed) > 0 {
		if len(unreadFiles(c, a, changed)) > 0 {
			return false
		}
		c.Args = a.ExtraArgs
	}
	return ranCheck(c, a, defaults, selection)
}

// isLintCheck reports whether c runs the lint target, charms and spell aside.
func isLintCheck(c types.LeaseCheck) bool {
	target := c.Target
	if _, unqualified, qualified := strings.Cut(target, "::"); qualified {
		target = unqualified
	}
	name, _ := splitCharms(target)
	return c.Script == "" && name == lintTarget
}

// fileScoped reports whether c's args name the files it judges. Lint reads
// them that way with or without a list. A script's args are its argv, and
// go-test's are packages and flags. Any other target's args must each
// be in named, or an argument like an environment name reads as a file list.
func fileScoped(c types.LeaseCheck, named map[string]bool, selection testSelection) bool {
	if c.Script != "" || selection.goTests(c) || !selection.known(c) {
		return false
	}
	if isLintCheck(c) {
		return true
	}
	return onlyFiles(c.Args) && !slices.ContainsFunc(c.Args, func(arg string) bool {
		return !named[path.Join(c.Project, arg)]
	})
}

// namedFiles holds each postcondition argument that names a file, as a path from tree.
// That is a regular file there now, or one of changed, so a deletion counts.
// It stats, so a caller reads it before the store's lock. A check that does not read names
// no file; VerifyGates refuses it.
func namedFiles(tree string, postconditions []job.Postcondition, changed []string) map[string]bool {
	touched := make(map[string]bool, len(changed))
	for _, p := range changed {
		touched[job.CleanPath(p)] = true
	}
	named := map[string]bool{}
	for _, g := range postconditions {
		if g.Kind != job.PostconditionKindCheck || g.Check.IsZero() {
			continue
		}
		check, err := PostconditionCheck(g)
		if err != nil || check.Script != "" {
			continue
		}
		for _, arg := range check.Args {
			p := path.Join(check.Project, arg)
			if !filepath.IsLocal(filepath.FromSlash(p)) {
				continue
			}
			if touched[p] {
				named[p] = true
			} else if info, err := os.Stat(filepath.Join(tree, filepath.FromSlash(p))); err == nil && info.Mode().IsRegular() {
				named[p] = true
			}
		}
	}
	return named
}

// onlyFiles reports whether args are paths and nothing else.
func onlyFiles(args []string) bool {
	return len(args) > 0 && !slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-") })
}

// unreadFiles are the files of changed under c's project that a's args leave
// out, relative to that project. A file outside it is not this postcondition's.
func unreadFiles(c types.LeaseCheck, a job.CapturedRun, changed []string) []string {
	return slices.DeleteFunc(filesIn(path.Clean(c.Project), changed), func(f string) bool {
		return slices.ContainsFunc(a.ExtraArgs, func(arg string) bool { return job.CoversPath(arg, f) })
	})
}

// leftOut says which changed files a's narrowed run of c did not read, or "".
func leftOut(c types.LeaseCheck, a job.CapturedRun, changed []string, named map[string]bool, selection testSelection) string {
	if !fileScoped(c, named, selection) || !onlyFiles(a.ExtraArgs) {
		return ""
	}
	unread := unreadFiles(c, a, changed)
	if len(unread) == 0 {
		return ""
	}
	return fmt.Sprintf(": it leaves out what this job changed: %s", strings.Join(unread, ", "))
}

// expectedCommand renders c as the run that satisfies it, charms resolved. The flag that
// drops default charms is left out: a recorded run shows none.
func expectedCommand(c types.LeaseCheck, defaults []string) string {
	resolved := resolveCheck(c, defaults)
	resolved.NoDefaultCharms = false
	return CheckCommand(resolved)
}

// runGap says how a's file list differs from c's: the changed files it leaves out, and
// the files it reads beyond the check's list.
func runGap(c types.LeaseCheck, a job.CapturedRun, changed []string, named map[string]bool, selection testSelection) string {
	gap := leftOut(c, a, changed, named, selection)
	if !onlyFiles(a.ExtraArgs) || !onlyFiles(c.Args) {
		return gap
	}
	extra := slices.DeleteFunc(slices.Clone(a.ExtraArgs), func(arg string) bool { return slices.Contains(c.Args, arg) })
	if len(extra) == 0 {
		return gap
	}
	if gap == "" {
		gap = ":"
	} else {
		gap += ";"
	}
	return fmt.Sprintf("%s the run reads %s beyond the check's list", gap, strings.Join(extra, ", "))
}

// ungradable is the violation of a row declaring nothing magus can grade. A
// read-only row's filed result is its grade (see [gradedByHolder]), so the
// wait that collects it reads the risks it names and passes it.
func ungradable(row job.Job) []string {
	if !row.Check.IsZero() || len(row.Postconditions) > 0 || row.Integrating() || gradedByHolder(row) {
		return nil
	}
	return []string{fmt.Sprintf("job %s declares no check and no postcondition, so nothing magus can grade says it is done."+
		" Declare one in the job record's check or postconditions; a fact no target checks can be shown by a script run with"+
		" `magus buzz --record`, whose printed ref is evidence anyone can reopen", row.ID)}
}

// regradeReadElsewhere grades each failed check among gates again without the
// changed files another verified file-scoped run read. Every changed file
// needs one run that read it, not one per check. It returns a note per
// regrade.
func regradeReadElsewhere(row job.Job, gates []job.Postcondition, checkOf map[string]types.LeaseCheck,
	refs map[string]string, attempts map[string]job.CapturedRun, seen Observed, statusByGate map[string]job.VerificationStatus,
) []string {
	var notes, graded []string
	for _, gate := range gates {
		if gate.Kind == job.PostconditionKindCheck {
			graded = append(graded, gate.ID)
		}
	}
	for again := true; again; {
		again = false
		for _, gate := range gates {
			if !slices.Contains(graded, gate.ID) || statusByGate[gate.ID].Verified {
				continue
			}
			check, attempt := checkOf[gate.ID], attempts[gate.ID]
			if !fileScoped(check, seen.namedFiles, seen.TestSelection) || !onlyFiles(attempt.ExtraArgs) {
				continue
			}
			var others []string
			for _, id := range graded {
				if id != gate.ID && statusByGate[id].Verified {
					others = append(others, id)
				}
			}
			narrowed, readBy := readElsewhere(seen.changedFiles, others, checkOf, attempts, seen)
			_, own := readElsewhere(slices.Collect(maps.Keys(readBy)), []string{gate.ID}, checkOf, attempts, seen)
			for f := range own {
				delete(readBy, f)
			}
			if len(readBy) == 0 {
				continue
			}
			regraded := seen
			regraded.changedFiles = narrowed
			if status := verifyCheckedGate(row, gate, check, refs[gate.ID], attempt, regraded); status.Verified {
				statusByGate[gate.ID], again = status, true
				readers := slices.Compact(slices.Sorted(maps.Values(readBy)))
				notes = append(notes, fmt.Sprintf("postcondition %q was graded on output ref %q without the changed files %s, which postcondition(s) %s read",
					gate.ID, refs[gate.ID], strings.Join(slices.Sorted(maps.Keys(readBy)), ", "), strings.Join(readers, ", ")))
			}
		}
	}
	return notes
}

// readElsewhere is changed without the files a file-scoped run of a check in
// ids read, and which postcondition read each file it dropped.
func readElsewhere(changed, ids []string, checkOf map[string]types.LeaseCheck, attempts map[string]job.CapturedRun, seen Observed) ([]string, map[string]string) {
	readBy := map[string]string{}
	kept := slices.DeleteFunc(slices.Clone(changed), func(f string) bool {
		for _, id := range ids {
			c, a := checkOf[id], attempts[id]
			if !fileScoped(c, seen.namedFiles, seen.TestSelection) || !onlyFiles(a.ExtraArgs) {
				continue
			}
			if slices.ContainsFunc(a.ExtraArgs, func(arg string) bool { return job.CoversPath(path.Join(c.Project, arg), f) }) {
				readBy[f] = id
				return true
			}
		}
		return false
	})
	return kept, readBy
}

// runFailed is the violation of a failed run. A file-scoped check's findings in
// other files are not this job's.
func runFailed(ref string, c types.LeaseCheck, named map[string]bool, selection testSelection) string {
	failed := fmt.Sprintf("the run behind output ref %q failed, so its check did not pass", ref)
	left := fmt.Sprintf("what is left goes under follow_ups with output ref %q", ref)
	if fileScoped(c, named, selection) {
		return fmt.Sprintf("%s: a finding in a file this job did not change is not this job's, so run it over the files it changed; %s", failed, left)
	}
	return fmt.Sprintf("%s; %s", failed, left)
}

// narrowedFiles reports whether a ran file-scoped c over another list of files.
func narrowedFiles(c types.LeaseCheck, a job.CapturedRun, named map[string]bool, selection testSelection) bool {
	return fileScoped(c, named, selection) && onlyFiles(a.ExtraArgs) && !slices.Equal(a.ExtraArgs, c.Args)
}

// scopedRun reports whether a ran c's go test with other -run or -skip patterns and the
// same args otherwise. Those flags select tests inside the packages go-test runs and leave
// the package set alone (a package argument does not scope go-test either), so the run
// covered every package the check covers. Target and project are ranCheck's to compare.
func scopedRun(c types.LeaseCheck, a job.CapturedRun, selection testSelection) bool {
	return a.ExtraArgs != nil && !slices.Equal(a.ExtraArgs, c.Args) && selection.goTests(c) &&
		slices.Equal(withoutTestSelection(a.ExtraArgs), withoutTestSelection(c.Args))
}

// runScope is the `--` args a's go test of c narrowed with, as `-- <args>`: a -run, a -skip
// or a package argument. It is "" for any other run, which ran every package and test c
// names.
func runScope(c types.LeaseCheck, a job.CapturedRun, named map[string]bool, selection testSelection) string {
	if narrowedFiles(c, a, named, selection) {
		return fmt.Sprintf("-- %s", strings.Join(a.ExtraArgs, " "))
	}
	if !selection.goTests(c) || len(a.ExtraArgs) == 0 {
		return ""
	}
	if len(withoutTestSelection(a.ExtraArgs)) == len(a.ExtraArgs) && len(goTestPackages(a.ExtraArgs)) == 0 {
		return ""
	}
	return fmt.Sprintf("-- %s", strings.Join(a.ExtraArgs, " "))
}

// withoutTestSelection is args with every -run and -skip flag and its value dropped, read
// in the spellings [goTestFlag] reads.
func withoutTestSelection(args []string) []string {
	out := []string{}
	for i := 0; i < len(args); i++ {
		flag := strings.TrimLeft(args[i], "-")
		if len(flag) == len(args[i]) || len(args[i])-len(flag) > 2 {
			out = append(out, args[i])
			continue
		}
		name, _, inline := strings.Cut(strings.TrimPrefix(flag, "test."), "=")
		if name != "run" && name != "skip" {
			out = append(out, args[i])
			continue
		}
		if !inline {
			i++
		}
	}
	return out
}

// resolveCheck is c with the charm set `magus run` would execute it under: defaults first
// unless the check opts out of them, the check's own charms stacked on top, duplicates
// dropped (cmd/magus withDefaultCharms), and the write-granting charms removed from ci,
// which RunCI never runs with (magus.CharmsForCI).
func resolveCheck(c types.LeaseCheck, defaults []string) types.LeaseCheck {
	if c.NoDefaultCharms {
		defaults = nil
	}
	spell, target, filtered := strings.Cut(c.Target, "::")
	if !filtered {
		spell, target = "", spell
	}
	name, named := splitCharms(target)
	charms := make([]string, 0, len(defaults)+len(named))
	for _, charm := range append(slices.Clone(defaults), named...) {
		if charm = types.NormalizeCharm(charm); !slices.Contains(charms, charm) {
			charms = append(charms, charm)
		}
	}
	if name == types.TargetCI {
		charms = slices.DeleteFunc(charms, func(charm string) bool {
			return charm == types.CharmReadWrite || charm == types.CharmUpdate
		})
	}
	if len(charms) > 0 {
		name += ":" + strings.Join(charms, ",")
	}
	if filtered {
		name = fmt.Sprintf("%s::%s", spell, name)
	}
	c.Target = name
	return c
}

// sameRun reports whether two `name[:charm,...]` targets name one target under one charm
// set. The order of the charms is not part of the identity.
func sameRun(a, b string) bool {
	nameA, charmsA := splitCharms(a)
	nameB, charmsB := splitCharms(b)
	if nameA != nameB || len(charmsA) != len(charmsB) {
		return false
	}
	for _, charm := range charmsA {
		if !slices.Contains(charmsB, charm) {
			return false
		}
	}
	return true
}

// splitCharms is a target's normalized name and charms, read the way types.ParseTarget
// reads them but without its validation: a recorded run was validated when it ran.
func splitCharms(target string) (string, []string) {
	name, list, ok := strings.Cut(target, ":")
	if !ok || list == "" {
		return types.Normalize(name), nil
	}
	charms := strings.Split(list, ",")
	for i, charm := range charms {
		charms[i] = types.NormalizeCharm(charm)
	}
	return types.Normalize(name), charms
}

// claimViolations holds a job that claims declarations (`run.go#executeStages`) to them: each
// unclaimed location of its footprint is a violation, and so is a footprint nobody could
// read, since a claim checked against nothing is an attestation. A job claiming no
// declaration gets none of this; its footprint is reported, not graded.
//
// Graded rather than reported because the footprint's placement measured 110 of 111
// placements correct on a held-out sample of 50 hunks (2026-09-25, after doc comments went
// to the declaration below them and Go var/const/type got a name), above the 80% a verdict
// needs.
func claimViolations(row job.Job, seen Observed, unclaimed []string) []string {
	if !slices.ContainsFunc(row.Paths.Write, func(p string) bool { _, d := job.SplitClaim(p); return d != "" }) {
		return nil
	}
	from := seen.ChangedFrom
	if from == "" {
		from = "the job's checkpoint"
	}
	if !seen.RegionsKnown {
		reason := seen.RegionsReason
		if reason == "" {
			reason = "nothing observed the tree"
		}
		return []string{fmt.Sprintf("job %s claims declarations and its footprint is not known (%s), so no claim could be checked", row.ID, reason)}
	}
	out := make([]string, 0, len(unclaimed))
	for _, loc := range unclaimed {
		file, _ := job.SplitClaim(loc)
		out = append(out, fmt.Sprintf("the diff since %s changed %s, outside every declaration the job claims in %s (%s)",
			from, loc, file, strings.Join(ClaimedDeclarations(row, file), ", ")))
	}
	return out
}

// unclaimedFootprint is every location of regions, as its String, that lands in a file the
// row claims only by declaration (see [ClaimedDeclarations]) and that none of those
// declarations names. A file some entry covers whole is claimed whole, a file no entry covers
// is the path rules' violation rather than this one's, and a Preamble region is exempt. A
// region no driver placed locates as its whole file, which no declaration names.
func unclaimedFootprint(row job.Job, regions []job.RegionChange) []string {
	var out []string
	for _, r := range regions {
		loc := r.Location()
		if loc.Declaration == job.Preamble {
			continue
		}
		claimed := ClaimedDeclarations(row, loc.Path)
		if len(claimed) == 0 || slices.ContainsFunc(claimed, func(d string) bool { return job.NamesDeclaration(d, loc.Declaration) }) {
			continue
		}
		if s := loc.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// denyViolations are the changes the job's deny paths exclude. A deny naming a declaration
// of a changed file (`run.go#A`) is graded against the footprint the way a declaration claim
// is, so a change elsewhere in the file is not one. A footprint nobody read, or a region no
// driver placed, cannot show the declaration untouched, and is one.
func denyViolations(row job.Job, rep job.Result, seen Observed) []string {
	var out []string
	for _, p := range rep.ChangedPaths {
		if d, ok := job.Matching(WholeFileDenies(row.Paths.Deny, p), p); ok {
			out = append(out, fmt.Sprintf("changed path %q is one the job is denied (%s)", p, d))
			continue
		}
		denied := DeniedDeclarations(row.Paths.Deny, p)
		if len(denied) == 0 {
			continue
		}
		entries := make([]string, len(denied))
		for i, d := range denied {
			entries[i] = fmt.Sprintf("%s#%s", path.Clean(p), d)
		}
		if !seen.RegionsKnown {
			reason := cmp.Or(seen.RegionsReason, "nothing observed the tree")
			out = append(out, fmt.Sprintf("changed path %q has declarations the job is denied (%s) and its footprint is not known (%s), so the deny could not be checked",
				p, strings.Join(entries, ", "), reason))
			continue
		}
		for _, r := range seen.Regions {
			loc := r.Location()
			if path.Clean(loc.Path) != path.Clean(p) {
				continue
			}
			if loc.Declaration != "" && !slices.ContainsFunc(denied, func(d string) bool { return job.NamesDeclaration(d, loc.Declaration) }) {
				continue
			}
			v := fmt.Sprintf("the diff since %s changed %s, which the job is denied (%s)",
				cmp.Or(seen.ChangedFrom, "the job's checkpoint"), loc.String(), strings.Join(entries, ", "))
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

// WholeFileDenies are the deny paths that exclude file at the path level: every entry but
// one naming a declaration of file itself, which excludes only that declaration. A
// declaration of a pattern or a directory stays, since no declaration of one file can be
// read from it.
func WholeFileDenies(denyPaths []string, file string) []string {
	return slices.DeleteFunc(slices.Clone(denyPaths), func(entry string) bool {
		p, decl := job.SplitClaim(entry)
		return decl != "" && p != "" && path.Clean(p) == path.Clean(file)
	})
}

// DeniedDeclarations are the declarations denyPaths exclude in file, the repository-relative
// path of one file.
func DeniedDeclarations(denyPaths []string, file string) []string {
	var decls []string
	for _, entry := range denyPaths {
		if p, decl := job.SplitClaim(entry); decl != "" && p != "" && path.Clean(p) == path.Clean(file) {
			decls = append(decls, decl)
		}
	}
	return decls
}

// ClaimedDeclarations are the declarations row's write paths claim in file, the
// repository-relative path of one file, or nil when some entry covers the file whole or none
// covers it at all. A file whose covering entries all stop short of it
// (see [job.ReleasedReach]) is held by its claims alone. With none, the answer
// is an empty slice: the row holds nothing of the file.
func ClaimedDeclarations(row job.Job, file string) []string {
	var decls []string
	stopped := false
	for _, entry := range row.Paths.Write {
		p, decl := job.SplitClaim(entry)
		switch {
		case decl == "" && job.CoversPath(p, file):
			if !job.ReleasedReach(row, entry, file) {
				return nil
			}
			stopped = true
		case decl != "" && p != "" && path.Clean(p) == path.Clean(file):
			decls = append(decls, decl)
		}
	}
	if decls == nil && stopped {
		return []string{}
	}
	return decls
}

// globMeta are the characters that make a declared path a glob, as job.LiteralPrefix
// reads them.
const globMeta = "*?[{"

// verifyPathsGate grades a gate against the DIFF, which is the half a holder cannot
// assert its way past.
//
// Every declared glob must be matched by something that actually changed, and a glob
// matched by nothing is named individually: told only that the gate failed, a reader has
// to re-derive which half of the gate is unmet, and a partial result is the common case
// (the migration landed, the test beside it did not).
//
// The diff NOT being available is a failure and never a pass. Absence of evidence is the
// one thing a gate must not read as evidence, and a caller that could not compute the diff
// says so through ChangedKnown rather than by handing back an empty list that looks like a
// job which changed nothing.
func verifySubjectGate(gate job.Postcondition, seen Observed) job.VerificationStatus {
	status := job.VerificationStatus{ID: gate.ID}
	kind, expect := gate.Kind, gate.Expect

	// The observation this pair needs, and whether magus actually made it. Asked once, up
	// front, because every arm below has the same answer for the same reason: a subject
	// nobody looked at is not a subject that satisfies anything.
	if why := seen.missing(kind, expect); why != "" {
		status.Violations = append(status.Violations, why)
		return status
	}
	graded := 0
	for _, declared := range gate.Subject() {
		if declared = strings.TrimSpace(declared); declared == "" {
			continue
		}
		graded++
		if held, why := seen.holds(kind, expect, declared, gate.Signature); !held {
			status.Violations = append(status.Violations, why)
		}
	}
	if graded == 0 {
		status.Violations = append(status.Violations, "names nothing to examine, so nothing could satisfy it")
	}
	status.Verified = len(status.Violations) == 0
	return status
}

// WaitIntegration grades job id's check and symbol postconditions against the runs in rep's
// evidence, checkout and symbols, then records the grade as the row's Integration. It is
// `magus job reap --integration`, run on the merged tree. A nil symbols leaves symbol
// postconditions unmet. Evidence naming a non-check postcondition is
// an error and records nothing.
func WaitIntegration(ctx context.Context, store *Store, id string, rep job.Result, resolve AttemptResolver, checkout string, symbols SymbolReader) (job.Integration, error) {
	if resolve == nil {
		return job.Integration{}, fmt.Errorf("jobs: no output resolver reads %s's runs", checkout)
	}
	rows, err := store.List(ctx, job.IncludingEnded())
	if err != nil {
		return job.Integration{}, err
	}
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id })
	if i < 0 {
		return job.Integration{}, fmt.Errorf("jobs: there is no job %q", id)
	}
	row := rows[i]
	if rep.Job != "" && rep.Job != id {
		return job.Integration{}, fmt.Errorf("jobs: the evidence is filed under job %q and this one is %q", rep.Job, id)
	}
	var checks, held []job.Postcondition
	for _, gate := range row.EffectivePostconditions() {
		switch {
		case gate.Kind == job.PostconditionKindCheck:
			checks = append(checks, gate)
		case gate.Kind == job.PostconditionKindSymbol && gate.Expect != job.ExpectChanged:
			held = append(held, gate)
		}
	}
	if len(checks) == 0 && len(held) == 0 {
		return job.Integration{}, fmt.Errorf("jobs: %s declares no check, no check postcondition and no symbol postcondition another tree can hold,"+
			" so nothing in another tree can grade it", id)
	}
	refs := map[string]string{}
	if ref := strings.TrimSpace(rep.Validation.OutputRef); ref != "" {
		refs[job.PrimaryPostconditionID] = ref
	}
	for _, evidence := range rep.VerificationEvidence {
		if !slices.ContainsFunc(checks, func(g job.Postcondition) bool { return g.ID == evidence.GateID }) {
			return job.Integration{}, fmt.Errorf("jobs: the evidence names postcondition %q, and %s holds no check postcondition by that id", evidence.GateID, id)
		}
		refs[evidence.GateID] = strings.TrimSpace(evidence.OutputRef)
	}
	grade := job.Integration{Checkout: checkout, Verified: true}
	for _, gate := range checks {
		ref := refs[gate.ID]
		var attempt job.CapturedRun
		if ref != "" {
			if attempt, err = resolve(ctx, ref); err != nil {
				return job.Integration{}, err
			}
		}
		status := verifyGate(row, gate, ref, attempt, Observed{anyLease: true, TestSelection: store.testSelection()})
		grade.Verified = grade.Verified && status.Verified
		grade.Gates = append(grade.Gates, status)
	}
	if len(held) > 0 {
		var seen Observed
		seen.readSymbols(ctx, held, symbols)
		for _, gate := range held {
			status := verifySubjectGate(gate, seen)
			grade.Verified = grade.Verified && status.Verified
			grade.Gates = append(grade.Gates, status)
		}
	}
	stored, err := store.Mutate(ctx, id, job.AsObservation, func(cur *job.Job, exists bool, now int64) error {
		if !exists {
			return fmt.Errorf("jobs: there is no job %q", id)
		}
		grade.At = now
		cur.Integration = &grade
		return nil
	})
	if err != nil {
		return job.Integration{}, err
	}
	return *stored.Integration, nil
}
