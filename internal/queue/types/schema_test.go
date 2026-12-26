package types

import (
	"fmt"
	"testing"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

var dated = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

func green(id string) Verdict {
	return Verdict{BaseCommit: base, Change: change(id), Decision: DecisionMerge, Onto: base, CandidateCommit: head("c" + id), Method: MethodSquash, Result: ResultPassed}
}

// Two changes at one head each read as stacked on the other, which sent planning into
// unbounded recursion.
func TestChangesCheckRefusesTwoChangesAtOneHeadAndAnIDTwice(t *testing.T) {
	twin := change("2")
	twin.Head = head("1")
	require.EqualError(t, Changes{Base: "main", Changes: []Change{change("1"), twin}}.Check(), "changes[1]: #1 and #2 share head "+head("1"))

	merged := MergedChange{ID: "1", Head: head("m"), Commit: head("mc"), Method: MethodSquash}
	require.EqualError(t, Changes{Base: "main", Changes: []Change{change("1")}, Merged: []MergedChange{merged}}.Check(), `merged[0]: id "1" appears twice`)
	require.EqualError(t, Changes{Base: "main", Unqueued: []UnqueuedChange{{ID: "1", Head: "x"}}}.Check(), `unqueued[0]: #1: head "x" is not a full commit id`)
	require.ErrorContains(t, Changes{Base: "-main"}.Check(), "base:")
	require.NoError(t, Changes{Base: "main", Changes: []Change{change("1"), change("2")}}.Check())
}

// A code is how a provider and a workflow act on a verdict, so one that contradicts the
// decision it rides on is refused.
func TestVerdictCheckRefusesACodeThatContradictsItsDecision(t *testing.T) {
	merge := green("1")
	merge.Code = CodeKickRed
	for _, v := range []Verdict{
		{Change: change("1"), Decision: DecisionKick, Code: CodeWaitBehind},
		{Change: change("1"), Decision: DecisionWait, Code: CodeKickRed},
		{Change: change("1"), Decision: DecisionWait},
		{Change: change("1"), Decision: DecisionMerged, Code: CodeWaitBehind},
		merge,
	} {
		require.ErrorContains(t, v.Check(), "carries code", "%s %s", v.Decision, v.Code)
	}
	for _, v := range []Verdict{
		{Change: change("1"), Decision: DecisionKick, Code: CodeKickConflict},
		{Change: change("1"), Decision: DecisionWait, Code: CodeWaitUnqueuedBelow},
		{Change: change("1"), Decision: DecisionWait, Code: CodeWaitNoCommitter},
		{Change: change("1"), Decision: DecisionMerged},
		green("1"),
	} {
		require.NoError(t, v.Check(), "%s %s", v.Decision, v.Code)
	}
}

// Applying rebuilds a merge verdict's candidate onto what it names, so a merge verdict
// naming none of them is refused, as is a commit that is no commit id.
func TestVerdictCheckRefusesAMergeThatNamesNoCandidate(t *testing.T) {
	for name, edit := range map[string]func(*Verdict){
		"no candidate": func(v *Verdict) { v.CandidateCommit = "" },
		"no onto":      func(v *Verdict) { v.Onto = "" },
		"no base":      func(v *Verdict) { v.BaseCommit = "" },
	} {
		v := green("1")
		edit(&v)
		require.ErrorContains(t, v.Check(), "names no base commit, onto or candidate commit", name)
	}
	v := green("1")
	v.Onto = "HEAD"
	require.ErrorContains(t, v.Check(), `onto "HEAD" is not a commit id`)
	v = green("1")
	v.After = "../1"
	require.ErrorContains(t, v.Check(), "after:")
	v = green("1")
	v.Method = ""
	require.ErrorContains(t, v.Check(), `merge method ""`)
	require.ErrorContains(t, Verdict{Change: change("1"), Decision: 9}.Check(), "unknown decision Decision(9)")
	require.ErrorContains(t, Verdict{Change: change("1")}.Check(), "names no decision")
}

func TestDecisionTextRoundTrips(t *testing.T) {
	for d, name := range map[Decision]string{0: "", DecisionMerge: "merge", DecisionKick: "kick", DecisionWait: "wait", DecisionMerged: "merged"} {
		got, err := json.Marshal(Verdict{Decision: d})
		require.NoError(t, err)
		require.Contains(t, string(got), fmt.Sprintf(`"decision":%q`, name))
		var back Verdict
		require.NoError(t, json.Unmarshal(got, &back))
		require.Equal(t, d, back.Decision)
	}
}

func TestDecisionTextRefusesUnknown(t *testing.T) {
	var v Verdict
	require.ErrorContains(t, json.Unmarshal([]byte(`{"decision":"ship"}`), &v), `unknown decision "ship", want merge, kick, wait or merged`)
	_, err := Decision(9).MarshalText()
	require.EqualError(t, err, "queue decision 9 is not merge, kick, wait or merged")
}

func TestCommandAndResultBelongToValidationsVerdicts(t *testing.T) {
	v := green("1")
	v.ExitCode = new(0)
	require.ErrorContains(t, v.Check(), "names an exit code but no command")
	v.Argv = []string{"magus", "run", "ci", "--all"}
	require.NoError(t, v.Check())
	v.Result = ResultFailed
	require.ErrorContains(t, v.Check(), `merge verdict on #1 carries result "failed", want passed`)
	v.Result = "green"
	require.ErrorContains(t, v.Check(), `result "green", want passed, failed or untested`)

	kicked := Verdict{Change: change("1"), Decision: DecisionKick, Code: CodeKickConflict, Report: "conflicts", Argv: []string{"true"}}
	plan := Plan{Base: "main", BaseCommit: base, Depth: 1, Verdicts: []Verdict{kicked}}
	require.ErrorContains(t, plan.Check(), "planning's verdict on #1 names a command or a result, which only validation has")
}

func TestPlanCheckRefusesAChangeAheadOfWhatItIsStackedOnADuplicateAndAPlanningMerge(t *testing.T) {
	child := change("2")
	child.Below = "1"
	for _, p := range []Plan{
		{Base: "main", BaseCommit: base, Depth: 1, Partitions: [][]Change{{child, change("1")}}},
		{Base: "main", BaseCommit: base, Depth: 1, Partitions: [][]Change{{change("1")}, {child}}},
	} {
		require.ErrorContains(t, p.Check(), "is stacked on #1, which is not ahead of it in its partition")
	}
	dup := Plan{Base: "main", BaseCommit: base, Depth: 1, Partitions: [][]Change{{change("1")}, {change("1")}}}
	require.ErrorContains(t, dup.Check(), `change "1" appears twice`)
	merge := Plan{Base: "main", BaseCommit: base, Depth: 1, Verdicts: []Verdict{green("1")}}
	require.ErrorContains(t, merge.Check(), "planning decides merge for #1, which only validation decides")
	require.ErrorContains(t, Plan{Base: "main", BaseCommit: base}.Check(), "depth 0 is below 1")
	require.ErrorContains(t, Plan{Base: "main", BaseCommit: "tip", Depth: 1}.Check(), `base commit "tip" is not a commit id`)
	require.ErrorContains(t, Plan{Base: "main", BaseCommit: base, Depth: 1}.Check(), "the plan records no commit date")
	require.NoError(t, Plan{Base: "main", BaseCommit: base, Depth: 1, CommitDate: dated, Partitions: [][]Change{{change("1"), child}}}.Check())
}

// An applier clears the queued mark from an unqueued change, so the plan carries each
// one's mark from the listing and refuses a mark outside the set.
func TestAnUnqueuedChangeCarriesItsMarkIntoThePlan(t *testing.T) {
	for _, m := range []Mark{MarkNone, MarkQueued, MarkKickedBack, MarkNeedsRegeneration} {
		u := UnqueuedChange{ID: "4", Repo: "acme/acme", Head: head("4"), Mark: m}
		require.NoError(t, Changes{Base: "main", Unqueued: []UnqueuedChange{u}}.Check(), m)
		require.NoError(t, Plan{Base: "main", BaseCommit: base, Depth: 1, CommitDate: dated, Unqueued: []UnqueuedChange{u}}.Check(), m)
	}
	odd := UnqueuedChange{ID: "4", Head: head("4"), Mark: "rejected"}
	require.EqualError(t, Changes{Base: "main", Unqueued: []UnqueuedChange{odd}}.Check(), `unqueued[0]: #4: mark "rejected", want queued, kicked_back, needs_regeneration or none`)
	require.EqualError(t, Plan{Base: "main", BaseCommit: base, Depth: 1, Unqueued: []UnqueuedChange{odd}}.Check(), `unqueued: #4: mark "rejected", want queued, kicked_back, needs_regeneration or none`)
}

// A closed change names a directory-safe id and appears once, as every listed change does.
func TestAClosedChangeIsCheckedLikeEveryListedOne(t *testing.T) {
	closed := []ClosedChange{{ID: "9", Repo: "acme/acme"}}
	require.NoError(t, Changes{Base: "main", Closed: closed}.Check())
	require.NoError(t, Plan{Base: "main", BaseCommit: base, Depth: 1, CommitDate: dated, Closed: closed}.Check())
	require.ErrorContains(t, Changes{Base: "main", Closed: []ClosedChange{{ID: "../9"}}}.Check(), "closed[0]:")
	require.ErrorContains(t, Plan{Base: "main", BaseCommit: base, Depth: 1, Closed: []ClosedChange{{ID: "../9"}}}.Check(), "closed:")
	dup := Changes{Base: "main", Unqueued: []UnqueuedChange{{ID: "9", Head: head("9")}}, Closed: closed}
	require.EqualError(t, dup.Check(), `closed[0]: id "9" appears twice`)
}

// CoverSuite pins what a verdict may say about a fold: which changes its gate covered,
// and which change's gate covered it.
type CoverSuite struct{ suite.Suite }

func TestCoverSuite(t *testing.T) { suite.Run(t, new(CoverSuite)) }

func (s *CoverSuite) covered() Verdict {
	v := green("1")
	v.CoveredBy = "2"
	return v
}

func (s *CoverSuite) TestAGreenVerdictMayBeCoveredByAnother() {
	s.NoError(s.covered().Check())
}

func (s *CoverSuite) TestAGateMayCoverTheChangesBeneathIt() {
	v := green("3")
	v.Covers = []string{"1", "2"}
	s.NoError(v.Check())
}

func (s *CoverSuite) TestOnlyAMergeIsCovered() {
	v := Verdict{Change: change("1"), Decision: DecisionWait, Code: CodeWaitBehind, CoveredBy: "2"}
	s.EqualError(v.Check(), "wait verdict on #1 is covered by #2, and only a merge is")
}

func (s *CoverSuite) TestACoveredVerdictNamesNoGateOfItsOwn() {
	v := s.covered()
	v.Argv = []string{"gate"}
	s.EqualError(v.Check(), "verdict on #1 is covered by #2 and names a gate of its own")
	v = s.covered()
	v.Covers = []string{"3"}
	s.EqualError(v.Check(), "verdict on #1 is covered by #2 and names a gate of its own")
}

func (s *CoverSuite) TestNoVerdictCoversItself() {
	v := s.covered()
	v.CoveredBy = "1"
	s.EqualError(v.Check(), "verdict on #1 is covered by itself")
	v = green("1")
	v.Covers = []string{"1"}
	s.EqualError(v.Check(), "verdict on #1 covers #1 twice or covers itself")
}

func (s *CoverSuite) TestAGateCoversAChangeOnce() {
	v := green("3")
	v.Covers = []string{"1", "1"}
	s.EqualError(v.Check(), "verdict on #3 covers #1 twice or covers itself")
}

func (s *CoverSuite) TestACoverNamesValidIDs() {
	v := s.covered()
	v.CoveredBy = "x y"
	s.ErrorContains(v.Check(), "verdict on #1: covered by:")
	v = green("1")
	v.Covers = []string{"x y"}
	s.ErrorContains(v.Check(), "verdict on #1: covers:")
}

type MergedAndClosedSuite struct{ suite.Suite }

func TestMergedAndClosedSuite(t *testing.T) { suite.Run(t, new(MergedAndClosedSuite)) }

// A change merged by hand keeps its queue label, so a provider lists it as both.
func (s *MergedAndClosedSuite) TestAClosedChangeMayRepeatAMergedOne() {
	merged := []MergedChange{{ID: "9", Head: head("m"), Commit: head("mc"), Method: MethodSquash}}
	closed := []ClosedChange{{ID: "9", Repo: "acme/acme"}}
	s.Require().NoError(Changes{Base: "main", Merged: merged, Closed: closed}.Check())

	twice := Changes{Base: "main", Merged: merged, Closed: []ClosedChange{closed[0], closed[0]}}
	s.Require().EqualError(twice.Check(), `closed[1]: id "9" appears twice`)
	open := Changes{Base: "main", Changes: []Change{change("9")}, Closed: closed}
	s.Require().EqualError(open.Check(), `closed[0]: id "9" appears twice`)
}

// A kick-back that needs regeneration leaves its own mark, so the change reads as out of
// the queue for a reason no push alone fixes.
func TestAKickBackLeavesTheMarkItsCodeNames(t *testing.T) {
	require.Equal(t, MarkNeedsRegeneration, Kick{Code: CodeKickRegeneration}.Mark())
	for _, c := range []Code{CodeKickConflict, CodeKickRed, CodeKickRefused} {
		require.Equal(t, MarkKickedBack, Kick{Code: c}.Mark(), c)
	}
}

func TestCapabilitiesCheckRefusesAnUnknownStackMergeAndNoMethod(t *testing.T) {
	require.ErrorContains(t, Capabilities{StackMerge: "batch", Methods: []MergeMethod{MethodSquash}}.Check(), `provider describes stack merging as "batch"`)
	require.EqualError(t, Capabilities{StackMerge: StackMergeAtomic}.Check(), "provider allows no merge method")
	require.ErrorContains(t, Capabilities{StackMerge: StackMergeAtomic, Methods: []MergeMethod{"ff"}}.Check(), `merge method "ff"`)
	require.EqualError(t, Capabilities{StackMerge: StackMergeAtomic, Methods: []MergeMethod{MethodSquash}, RequiredApprovals: -1}.Check(),
		"provider says the base requires -1 approvals, which is negative")
	caps := Capabilities{StackMerge: StackMergeSequential, Methods: []MergeMethod{MethodSquash}}
	require.NoError(t, caps.Check())
	require.True(t, caps.Allows(MethodSquash))
	require.False(t, caps.Allows(MethodMerge))
}
