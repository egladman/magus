package types

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Schema names. Each document carries its own under "schema"; a reader refuses any
// other, so a format change is a new name rather than a silent misread.
const (
	SchemaChanges = "mergequeue.changes/v1alpha1"
	SchemaPlan    = "mergequeue.plan/v1alpha1"
	SchemaVerdict = "mergequeue.verdict/v1alpha1"
	// SchemaCapabilities names what `magus queue describe` prints: a provider's
	// [Capabilities] on one base.
	SchemaCapabilities = "mergequeue.capabilities/v1alpha1"
	// SchemaReviews names what `magus queue reviews` prints: a [ReviewReport].
	SchemaReviews = "mergequeue.reviews/v1alpha1"
)

// Changes is the queue's input: the changes carrying merge intent, in queue order.
type Changes struct {
	Schema    string   `json:"schema"`
	Base      string   `json:"base"`                 // branch the queue merges into
	RemoteURL string   `json:"remote_url,omitempty"` // URL of the remote the provider was asked about
	Changes   []Change `json:"changes"`
	// Merged are merged changes: those an open one may be stacked on, and the latest
	// merges into the base, which place a job's squashed work. Planning checks each
	// one's commit is on the base, and stacks a change only on one whose head it carries.
	Merged []MergedChange `json:"merged,omitempty"`
	// Unqueued are the open changes carrying no merge intent.
	Unqueued []UnqueuedChange `json:"unqueued,omitempty"`
	// Closed are the closed changes still showing a queue label.
	Closed []ClosedChange `json:"closed,omitempty"`
}

// Check reports whether c is a document the queue can plan: a valid base, every record
// valid, no two changes at one head, and no id twice, except that a closed id may repeat
// a merged one.
func (c Changes) Check() error {
	if err := checkBranch(c.Base); err != nil {
		return fmt.Errorf("base: %w", err)
	}
	seen := make(map[string]bool, len(c.Changes)+len(c.Merged)+len(c.Unqueued))
	heads := make(map[string]string, len(c.Changes))
	for i, ch := range c.Changes {
		if err := ch.Check(); err != nil {
			return fmt.Errorf("changes[%d]: %w", i, err)
		}
		if seen[ch.ID] {
			return fmt.Errorf("changes[%d]: id %q appears twice", i, ch.ID)
		}
		seen[ch.ID] = true
		// Two changes at one head would each read as stacked on the other.
		if other, ok := heads[ch.Head]; ok {
			return fmt.Errorf("changes[%d]: #%s and #%s share head %s", i, other, ch.ID, ch.Head)
		}
		heads[ch.Head] = ch.ID
	}
	merged := make(map[string]bool, len(c.Merged))
	for i, m := range c.Merged {
		if err := m.check(); err != nil {
			return fmt.Errorf("merged[%d]: %w", i, err)
		}
		if seen[m.ID] {
			return fmt.Errorf("merged[%d]: id %q appears twice", i, m.ID)
		}
		seen[m.ID] = true
		merged[m.ID] = true
	}
	for i, u := range c.Unqueued {
		if err := u.check(); err != nil {
			return fmt.Errorf("unqueued[%d]: %w", i, err)
		}
		if seen[u.ID] {
			return fmt.Errorf("unqueued[%d]: id %q appears twice", i, u.ID)
		}
		seen[u.ID] = true
	}
	closed := make(map[string]bool, len(c.Closed))
	for i, cl := range c.Closed {
		if err := CheckID(cl.ID); err != nil {
			return fmt.Errorf("closed[%d]: %w", i, err)
		}
		// A change merged by hand keeps its queue label, so both lists carry it.
		if closed[cl.ID] || seen[cl.ID] && !merged[cl.ID] {
			return fmt.Errorf("closed[%d]: id %q appears twice", i, cl.ID)
		}
		closed[cl.ID] = true
	}
	return nil
}

// Decision is what the queue decided for one change. The zero value is unset, which
// [Verdict.Check] refuses.
type Decision int

const (
	// DecisionMerge: validated green; merge once every change beneath it has.
	DecisionMerge Decision = iota + 1
	// DecisionKick: a real conflict, a red gate, or a refusal; kick back with the report.
	DecisionKick
	// DecisionWait: not approved, or held behind a conflicting change; retried next run.
	DecisionWait
	// DecisionMerged: its head is already on the base, so nothing is left to do.
	DecisionMerged
)

var decisionNames = [...]string{DecisionMerge: "merge", DecisionKick: "kick", DecisionWait: "wait", DecisionMerged: "merged"}

// String is d's wire name, or "unset" for the zero value.
func (d Decision) String() string {
	switch {
	case d == 0:
		return "unset"
	case d.valid():
		return decisionNames[d]
	}
	return fmt.Sprintf("Decision(%d)", int(d))
}

// MarshalText writes d's wire name, or empty text when unset. A value outside the
// constants is an error.
func (d Decision) MarshalText() ([]byte, error) {
	switch {
	case d == 0:
		return []byte{}, nil
	case d.valid():
		return []byte(decisionNames[d]), nil
	}
	return nil, fmt.Errorf("queue decision %d is not merge, kick, wait or merged", int(d))
}

// UnmarshalText sets d from its wire name. Empty text is unset; any other name than
// merge, kick, wait or merged is an error.
func (d *Decision) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*d = 0
		return nil
	}
	i := slices.Index(decisionNames[:], string(text))
	if i <= 0 {
		return fmt.Errorf("unknown decision %q, want merge, kick, wait or merged", text)
	}
	*d = Decision(i)
	return nil
}

func (d Decision) valid() bool { return d >= DecisionMerge && d <= DecisionMerged }

// Code says why a change waits or was kicked back, from a closed set a provider and a
// workflow can act on. A CodeWait constant goes with [DecisionWait] and a CodeKick
// constant with [DecisionKick].
type Code string

const (
	CodeWaitNotApproved     Code = "WAIT_NOT_APPROVED"     // no approval at the commit a review of its head covers
	CodeWaitHeadMoved       Code = "WAIT_HEAD_MOVED"       // its head moved since it was listed or validated
	CodeWaitBehind          Code = "WAIT_BEHIND"           // a change validated beneath it did not merge, or it was not validated this run
	CodeWaitConflictAhead   Code = "WAIT_CONFLICT_AHEAD"   // it conflicts with a change ahead of it, which merges first
	CodeWaitRevalidate      Code = "WAIT_REVALIDATE"       // what it was validated on is no longer what it would merge onto
	CodeWaitBranchMoved     Code = "WAIT_BRANCH_MOVED"     // its branch moved or was deleted before an update commit could be pushed
	CodeWaitProviderRefused Code = "WAIT_PROVIDER_REFUSED" // the provider refused the merge
	CodeWaitBelow           Code = "WAIT_BELOW"            // the change it is stacked on has not merged
	CodeWaitBelowKicked     Code = "WAIT_BELOW_KICKED"     // the change it is stacked on was kicked back
	CodeWaitRestack         Code = "WAIT_RESTACK"          // it is not built on the head of the change it says it is stacked on
	CodeWaitRetarget        Code = "WAIT_RETARGET"         // it targets another branch than the queue's base
	CodeWaitMethodChanged   Code = "WAIT_METHOD_CHANGED"   // its merge method changed since validation
	CodeWaitWithdrawn       Code = "WAIT_WITHDRAWN"        // its merge intent was withdrawn since it was listed
	CodeWaitUnqueuedBelow   Code = "WAIT_UNQUEUED_BELOW"   // it carries the commits of an open change nobody queued
	CodeWaitNoCommitter     Code = "WAIT_NO_COMMITTER"     // it needs an update commit, and nothing names who commits it
	CodeWaitBaseRed         Code = "WAIT_BASE_RED"         // the gate was red on its candidate and on what that was built onto
	CodeWaitMachineFault    Code = "WAIT_MACHINE_FAULT"    // the machine failed the gate; run it again
	CodeWaitChecks          Code = "WAIT_CHECKS"           // the base's required checks are running on its head, or run again on the base

	CodeKickConflict Code = "KICK_CONFLICT" // a real conflict with the base in files that are not generated
	CodeKickRed      Code = "KICK_RED"      // the gate, or a required check on a head carrying the base, was red
	CodeKickRefused  Code = "KICK_REFUSED"  // something the author has to fix that is neither
	// CodeKickRegeneration: its own code changes what regenerates generated files it
	// needs regenerated, so the queue cannot prove that regeneration runs none of it, and
	// validation left no regenerated candidate applying can check.
	CodeKickRegeneration Code = "KICK_REGENERATION"
)

// decision is the decision c goes with, or unset for a code outside the set.
func (c Code) decision() Decision {
	switch c {
	case CodeWaitNotApproved, CodeWaitHeadMoved, CodeWaitBehind, CodeWaitConflictAhead, CodeWaitRevalidate,
		CodeWaitBranchMoved, CodeWaitProviderRefused, CodeWaitBelow, CodeWaitBelowKicked, CodeWaitRestack,
		CodeWaitRetarget, CodeWaitMethodChanged, CodeWaitWithdrawn, CodeWaitUnqueuedBelow, CodeWaitNoCommitter,
		CodeWaitBaseRed, CodeWaitMachineFault, CodeWaitChecks:
		return DecisionWait
	case CodeKickConflict, CodeKickRed, CodeKickRefused, CodeKickRegeneration:
		return DecisionKick
	}
	return 0
}

// Plan is what validation builds candidates for and an applier merges against.
type Plan struct {
	Schema     string `json:"schema"`
	Base       string `json:"base"`
	RemoteURL  string `json:"remote_url,omitempty"` // URL of the remote the provider names its repository by
	BaseCommit string `json:"base_commit"`          // tip of Base every candidate is built on
	// CommitDate dates every commit the queue writes: the newest commit date of the base
	// commit and each admitted head. It is read from the commits rather than a clock, so
	// the same queue plans the same candidates and nothing a cache keys on moves, and no
	// admitted commit is newer, so a build reading HEAD's date as "now" finds none ahead.
	CommitDate time.Time `json:"commit_date"`
	// Depth is how many candidates of one partition validate at once.
	Depth int `json:"depth"`
	// Partitions hold the admitted changes in queue order, every change after the one
	// it is stacked on. Changes in one partition stack; separate partitions share no
	// affected unit and never wait on each other.
	Partitions [][]Change `json:"partitions"`
	// Verdicts are the changes planning settled without validating them.
	Verdicts []Verdict `json:"verdicts,omitempty"`
	// Merged are the merged changes planning checked against the base, and Unqueued the
	// open changes carrying no intent, which an applier reads again when a rebased
	// head's approval has to be carried over.
	Merged   []MergedChange   `json:"merged,omitempty"`
	Unqueued []UnqueuedChange `json:"unqueued,omitempty"`
	// Closed are the listing's closed changes still showing a queue label, for an applier
	// to clear.
	Closed []ClosedChange `json:"closed,omitempty"`
	// NativeQueue names the provider when it builds candidates in a merge queue of its
	// own ([Capabilities.BuildsCandidates]). Validation refuses such a plan: the
	// provider's candidate is the one to check, with plain `magus run ci`.
	NativeQueue string `json:"native_queue,omitempty"`
}

// Check reports whether p is a plan the queue can validate and apply: a valid base and
// base commit, every change once, each after the change it is stacked on, and planning's
// verdicts deciding anything but merge, with no gate, and a commit date.
func (p Plan) Check() error {
	if err := checkBranch(p.Base); err != nil {
		return fmt.Errorf("base: %w", err)
	}
	if !IsObjectID(p.BaseCommit) {
		return fmt.Errorf("base commit %q is not a commit id", p.BaseCommit)
	}
	if p.Depth < 1 {
		return fmt.Errorf("depth %d is below 1", p.Depth)
	}
	seen := map[string]bool{}
	add := func(c Change) error {
		if err := c.Check(); err != nil {
			return err
		}
		if seen[c.ID] {
			return fmt.Errorf("change %q appears twice", c.ID)
		}
		seen[c.ID] = true
		return nil
	}
	for _, g := range p.Partitions {
		ahead := make(map[string]bool, len(g))
		for _, c := range g {
			// A change merges after the one it is stacked on, so that one is earlier in
			// the same partition.
			if c.Below != "" && !ahead[c.Below] {
				return fmt.Errorf("%s is stacked on #%s, which is not ahead of it in its partition", c.Label(), c.Below)
			}
			if err := add(c); err != nil {
				return err
			}
			ahead[c.ID] = true
		}
	}
	for _, v := range p.Verdicts {
		if err := add(v.Change); err != nil {
			return err
		}
		switch {
		case v.Decision == DecisionMerge:
			return fmt.Errorf("planning decides merge for %s, which only validation decides", v.Change.Label())
		case len(v.Argv) > 0 || v.Result != "":
			return fmt.Errorf("planning's verdict on %s names a command or a result, which only validation has", v.Change.Label())
		}
		if err := v.Check(); err != nil {
			return err
		}
	}
	for _, m := range p.Merged {
		if err := m.check(); err != nil {
			return fmt.Errorf("merged: %w", err)
		}
	}
	for _, u := range p.Unqueued {
		if err := u.check(); err != nil {
			return fmt.Errorf("unqueued: %w", err)
		}
	}
	for _, cl := range p.Closed {
		if err := CheckID(cl.ID); err != nil {
			return fmt.Errorf("closed: %w", err)
		}
	}
	if p.CommitDate.IsZero() {
		return errors.New("the plan records no commit date")
	}
	return nil
}

// Verdict is what the queue decided for one change. Validation writes one per admitted
// change as a document of its own; planning's ride in [Plan.Verdicts].
type Verdict struct {
	Schema     string   `json:"schema,omitempty"`
	BaseCommit string   `json:"base_commit,omitempty"`
	Change     Change   `json:"change"`
	Decision   Decision `json:"decision"`
	Code       Code     `json:"code,omitempty"` // set on every wait and kick
	Reason     string   `json:"reason,omitempty"`
	Report     string   `json:"report,omitempty"` // kick-back body
	Paths      []string `json:"paths,omitempty"`  // the files a kick-back is about
	With       []string `json:"with,omitempty"`   // base-branch commits touching Paths
	// After is the change validated beneath this one, empty at the bottom of its
	// partition. An applier holds a change whose After did not merge.
	After string `json:"after,omitempty"`
	// Onto is the commit the candidate was built onto: BaseCommit at the bottom of a
	// partition, else After's candidate.
	Onto string `json:"onto,omitempty"`
	// CandidateCommit is the validated merge commit: base plus every change beneath this
	// one plus this one, generated files regenerated. An applier builds it again from
	// the change's head and the base's own regeneration, and merges only what matches.
	CandidateCommit string      `json:"candidate_commit,omitempty"`
	Method          MergeMethod `json:"method,omitempty"` // the merge method it was validated under
	// Depth is the candidate's speculation depth when its gate started: 1 ran on
	// validated commits alone, 2 on top of one unvalidated candidate, and so on.
	Depth      int   `json:"depth,omitempty"`
	DurationMS int64 `json:"duration_ms,omitempty"` // gate wall time
	// Argv is the command validation ran on the candidate, the units included, exactly
	// as it was executed; empty when nothing ran. ExitCode is its status, nil when it
	// did not run. A job running the change's code wrote both: they are a claim.
	Argv     []string `json:"argv,omitempty"`
	ExitCode *int     `json:"exit_code,omitempty"`
	// Result is what running Argv on the candidate said; validation sets it on every
	// verdict it writes, and planning's verdicts carry none.
	Result Result `json:"result,omitempty"`
	// Covers are the changes beneath this one, lowest first, that its gate gated with it.
	// A green gate here vouches for each of them.
	Covers []string `json:"covers,omitempty"`
	// CoveredBy names the change whose green gate vouched for this one. It was built in
	// that change's chain and not gated alone.
	CoveredBy string `json:"covered_by,omitempty"`
}

// Result is what checking a candidate said, apart from what the queue decided for its
// change. A failed candidate can wait rather than be kicked when the red is not its own.
type Result string

const (
	ResultPassed   Result = "passed"   // Argv exited 0, or the change reaches no unit
	ResultFailed   Result = "failed"   // Argv exited non-zero, or the candidate did not build
	ResultUntested Result = "untested" // decided without running anything on a candidate
)

// Valid reports whether r is one of the three results.
func (r Result) Valid() bool {
	return r == ResultPassed || r == ResultFailed || r == ResultUntested
}

// VerdictEnd is the last record of a verdict stream: Count verdicts came before it,
// every one decided against BaseCommit. A stream without it is a validation that did
// not finish, and an applier reads none of it.
type VerdictEnd struct {
	BaseCommit string `json:"base_commit"`
	Count      int    `json:"count"`
}

// Check reports whether v is a verdict an applier can act on: a valid change, commit ids
// where it names commits, a known result, an exit code only beside a command, a code of
// its decision's class on every wait and kick, and what a merge needs rebuilt on a merge.
func (v Verdict) Check() error {
	if err := v.Change.Check(); err != nil {
		return err
	}
	for _, id := range []struct{ name, v string }{{"base commit", v.BaseCommit}, {"onto", v.Onto}, {"candidate commit", v.CandidateCommit}} {
		if id.v != "" && !IsObjectID(id.v) {
			return fmt.Errorf("verdict on %s: %s %q is not a commit id", v.Change.Label(), id.name, id.v)
		}
	}
	switch {
	case v.Result != "" && !v.Result.Valid():
		return fmt.Errorf("verdict on %s: result %q, want passed, failed or untested", v.Change.Label(), v.Result)
	case v.ExitCode != nil && len(v.Argv) == 0:
		return fmt.Errorf("verdict on %s names an exit code but no command", v.Change.Label())
	case v.Decision == DecisionMerge && v.Result != ResultPassed:
		return fmt.Errorf("merge verdict on %s carries result %q, want passed", v.Change.Label(), v.Result)
	}
	if v.After != "" {
		if err := CheckID(v.After); err != nil {
			return fmt.Errorf("verdict on %s: after: %w", v.Change.Label(), err)
		}
	}
	if err := v.checkCover(); err != nil {
		return err
	}
	switch v.Decision {
	case DecisionMerge:
		switch {
		case v.Code != "":
			return fmt.Errorf("merge verdict on %s carries code %q", v.Change.Label(), v.Code)
		case v.BaseCommit == "" || v.Onto == "" || v.CandidateCommit == "":
			return fmt.Errorf("merge verdict on %s names no base commit, onto or candidate commit", v.Change.Label())
		case !v.Method.Valid():
			return fmt.Errorf("merge verdict on %s: merge method %q", v.Change.Label(), v.Method)
		}
		return nil
	case DecisionMerged:
		if v.Code != "" {
			return fmt.Errorf("merged verdict on %s carries code %q", v.Change.Label(), v.Code)
		}
		return nil
	case DecisionKick, DecisionWait:
		if got := v.Code.decision(); got != v.Decision {
			return fmt.Errorf("%s verdict on %s carries code %q", v.Decision, v.Change.Label(), v.Code)
		}
		return nil
	}
	if v.Decision == 0 {
		return fmt.Errorf("verdict on %s names no decision", v.Change.Label())
	}
	return fmt.Errorf("verdict on %s: unknown decision %s", v.Change.Label(), v.Decision)
}

// checkCover refuses a covered verdict that is not a merge or names a gate of its own.
// A verdict covers no change twice, nor itself.
func (v Verdict) checkCover() error {
	if v.CoveredBy != "" {
		if err := CheckID(v.CoveredBy); err != nil {
			return fmt.Errorf("verdict on %s: covered by: %w", v.Change.Label(), err)
		}
		switch {
		case v.CoveredBy == v.Change.ID:
			return fmt.Errorf("verdict on %s is covered by itself", v.Change.Label())
		case v.Decision != DecisionMerge:
			return fmt.Errorf("%s verdict on %s is covered by #%s, and only a merge is", v.Decision, v.Change.Label(), v.CoveredBy)
		case len(v.Argv) > 0 || len(v.Covers) > 0:
			return fmt.Errorf("verdict on %s is covered by #%s and names a gate of its own", v.Change.Label(), v.CoveredBy)
		}
	}
	seen := map[string]bool{v.Change.ID: true}
	for _, id := range v.Covers {
		if err := CheckID(id); err != nil {
			return fmt.Errorf("verdict on %s: covers: %w", v.Change.Label(), err)
		}
		if seen[id] {
			return fmt.Errorf("verdict on %s covers #%s twice or covers itself", v.Change.Label(), id)
		}
		seen[id] = true
	}
	return nil
}

// ReviewReport is what `magus queue reviews` prints: whether each approval standing on a
// change still covers its head, by the classifier the queue admits changes by.
type ReviewReport struct {
	Schema string `json:"schema"`
	Change string `json:"change"`
	Head   string `json:"head"`
	// Moved is the head the change moved to before anything was dismissed; nothing was,
	// since the run on that head decides. Empty when it stayed.
	Moved string `json:"moved,omitempty"`
	// RegenerationOwed are the merges of the base into the change, beneath Head, that
	// differ from their plain merge only in generated files. They are peeled as plan peels
	// them, and an approval carried over them stands once the base's regeneration
	// reproduces them, which apply proves before merging; each such carry's reason says so.
	RegenerationOwed []string `json:"regeneration_owed,omitempty"`
	// Reviews are the approvals given at an older commit than the one a review of Head
	// covers; an approval given there needs no verdict.
	Reviews []ReviewVerdict `json:"reviews"`
}

// ReviewVerdict is one approval and whether the change since it leaves it standing.
type ReviewVerdict struct {
	Reviewer string `json:"reviewer"`
	ReviewID string `json:"review_id"`
	Commit   string `json:"commit"`
	Carry    bool   `json:"carry"`
	// Tier, Changed and Reason are the [CarryVerdict]'s.
	Tier    CarryTier        `json:"tier"`
	Changed []ClassifiedPath `json:"changed"`
	Reason  string           `json:"reason"`
	// Dismissed says this run dismissed the review.
	Dismissed bool `json:"dismissed"`
}
