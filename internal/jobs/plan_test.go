package jobs

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type appliedChangeLinesSuite struct {
	suite.Suite
}

func TestAppliedChangeLines(t *testing.T) { suite.Run(t, new(appliedChangeLinesSuite)) }

// filedRow is a held row at generation 3 with a filed run of each check. Each run is
// stamped with the check it ran and the row's checkpoint.
func filedRow() job.Job {
	test := fixtureCheck(types.LeaseCheck{Target: "test", Project: "."})
	lint := fixtureCheck(types.LeaseCheck{Target: "lint", Project: ".", Args: []string{"a.go"}})
	unit := fixtureCheck(types.LeaseCheck{Target: "go::go-test", Project: "."})
	stamped := func(ref string, check job.Check) job.CapturedRun {
		return job.CapturedRun{Ref: ref, Check: check, Checkpoint: "abc123", ObservedGeneration: 3}
	}
	attempt := stamped("out1", test)
	return job.Job{ID: "w", State: job.StateRunning, Generation: 3, Checkpoint: "abc123",
		Paths: job.Paths{Write: []string{"a.go"}}, Check: test,
		Postconditions: []job.Postcondition{
			{ID: "lint", Kind: job.PostconditionKindCheck, Check: lint},
			{ID: "unit", Kind: job.PostconditionKindCheck, Check: unit},
		},
		Attempt: &attempt,
		PostconditionAttempts: []job.PostconditionAttempt{
			{PostconditionID: "lint", Attempt: stamped("out2", lint)},
			{PostconditionID: "unit", Attempt: stamped("out3", unit)},
		},
	}
}

// respecced is row at the next generation, declaring postconditions.
func respecced(row job.Job, postconditions ...job.Postcondition) job.Job {
	next := row.Clone()
	next.Generation++
	next.Postconditions = postconditions
	return next
}

// grownLint is filedRow's lint with one more file, as a widening derives it.
func grownLint() job.Postcondition {
	grown := fixtureCheck(types.LeaseCheck{Target: "lint", Project: ".", Args: []string{"a.go", "b.go"}})
	return job.Postcondition{ID: "lint", Kind: job.PostconditionKindCheck, Check: grown}
}

func (s *appliedChangeLinesSuite) TestAWideningThatKeepsEveryCheckSetsNothingAside() {
	prev := filedRow()
	next := respecced(prev, prev.Postconditions...)
	next.Paths.Write = []string{"a.go", "b.go"}

	s.Empty(Applied{Prev: prev, Next: next, Changed: []string{"paths.write"}}.SetAside())
}

// A derived lint whose file list grew asks another question, so its run alone is set aside.
func (s *appliedChangeLinesSuite) TestAChangedCheckNamesItsRunAlone() {
	prev := filedRow()
	a := Applied{Prev: prev, Next: respecced(prev, grownLint(), prev.Postconditions[1]), Changed: []string{"postconditions"}}

	var out strings.Builder
	PrintApply(&out, []Applied{a}, nil, false)

	s.Contains(out.String(), "the runs w's holder filed for lint (its check changed) answer an earlier spec than generation 4, so wait sets them aside")
	s.Equal(1, strings.Count(a.SetAside(), "("), "the runs whose checks held stay")
}

func (s *appliedChangeLinesSuite) TestARemovedPostconditionAndAMovedCheckpointSetRunsAside() {
	prev := filedRow()
	dropped := respecced(prev, prev.Postconditions[0])
	s.Contains(Applied{Prev: prev, Next: dropped}.SetAside(), "for unit (its postcondition was removed) answer")

	moved := respecced(prev, prev.Postconditions...)
	moved.Checkpoint = "def456"
	s.Contains(Applied{Prev: prev, Next: moved}.SetAside(),
		"for check (the checkpoint moved), lint (the checkpoint moved), unit (the checkpoint moved) answer")
}

func (s *appliedChangeLinesSuite) TestARunWithNoCheckStampIsSetAsideByAnySpecChange() {
	prev := filedRow()
	prev.PostconditionAttempts[0].Attempt.Check = job.Check{}
	a := Applied{Prev: prev, Next: respecced(prev, prev.Postconditions...)}

	s.Contains(a.SetAside(), "for lint (it records no check to compare) answer")
	s.Empty(Applied{Prev: prev, Next: prev.Clone(), Changed: []string{"timeout"}}.SetAside(), "a write that keeps the generation sets nothing aside")
}

func (s *appliedChangeLinesSuite) TestAListNamesWhatItGainedAndLost() {
	a := Applied{
		Prev:    job.Job{Breaks: []string{"legacy_key", "api.Open"}},
		Next:    job.Job{Breaks: []string{"api.Open", "ledger.json"}},
		Changed: []string{"breaks"},
	}

	s.Equal([]string{"breaks +ledger.json -legacy_key"}, a.ChangeLines())
}

func (s *appliedChangeLinesSuite) TestAValueNamesOnlyItsField() {
	s.Equal([]string{"criteria changed"}, Applied{Changed: []string{"criteria"}}.ChangeLines())
}

func (s *appliedChangeLinesSuite) TestAReorderedListNamesOnlyItsField() {
	a := Applied{
		Prev:    job.Job{Paths: job.Paths{Write: []string{"a", "b"}}},
		Next:    job.Job{Paths: job.Paths{Write: []string{"b", "a"}}},
		Changed: []string{"paths.write"},
	}

	s.Equal([]string{"paths.write changed"}, a.ChangeLines())
}

// applyCheckoutSuite pins a record that names a checkout.
type applyCheckoutSuite struct {
	suite.Suite
}

func TestApplyCheckout(t *testing.T) { suite.Run(t, new(applyCheckoutSuite)) }

func (s *applyCheckoutSuite) record(checkout string, write ...string) []job.Declaration {
	rec := spec(write...)
	rec.Checkout = checkout
	return []job.Declaration{rec}
}

func (s *applyCheckoutSuite) TestOwnCheckoutIsANoOp() {
	store, loc := appliedRow(s.T(), "a.go")

	applied, err := Apply(s.T().Context(), store, s.record(loc.Root, "a.go"), config.Jobs{}, nil, nil, false)

	s.Require().NoError(err)
	s.Empty(applied[0].Changed)
	s.Equal(applied[0].Prev.CheckoutRoot, applied[0].Next.CheckoutRoot)
}

func (s *applyCheckoutSuite) TestOwnCheckoutStillAppliesTheRestOfTheRecord() {
	store, loc := appliedRow(s.T(), "a.go")

	applied, err := Apply(s.T().Context(), store, s.record(loc.Root, "a.go", "b.go"), config.Jobs{}, nil, nil, false)

	s.Require().NoError(err)
	s.Equal([]string{"a.go", "b.go"}, applied[0].Next.Paths.Write)
}

func (s *applyCheckoutSuite) TestAnotherCheckoutIsRefusedNamingBoth() {
	store, loc := appliedRow(s.T(), "a.go")
	other := s.T().TempDir()

	_, err := Apply(s.T().Context(), store, s.record(other, "a.go"), config.Jobs{}, nil, nil, false)

	s.Require().Error(err)
	s.ErrorContains(err, other)
	s.ErrorContains(err, loc.Root)
}

func (s *applyCheckoutSuite) TestABoundWorktreeIsTheRowsCheckout() {
	store := NewStore(tempLocation(s.T(), loadableRepository(s.T())))
	own := s.T().TempDir()
	plant(s.T(), store, job.Job{ID: "w", Agent: job.Instructed("postcondition"), Paths: job.Paths{Write: []string{"a.go"}}, Check: forkCheck(), State: job.StateDeclared, Updated: time.Now().Unix(), Worktree: &job.Worktree{Root: own}})

	_, err := Apply(s.T().Context(), store, s.record(own, "a.go"), config.Jobs{}, nil, nil, false)

	s.NoError(err)
}

func (s *applyCheckoutSuite) TestANewJobNamingACheckoutIsLeftToAFork() {
	store := NewStore(tempLocation(s.T(), loadableRepository(s.T())))

	_, err := Apply(s.T().Context(), store, s.record(s.T().TempDir(), "a.go"), config.Jobs{}, nil, nil, false)

	s.ErrorContains(err, "which only a fork makes")
}

// resultShapeSuite pins the result a holder is shown and the runs it filed.
type resultShapeSuite struct {
	suite.Suite
}

func TestResultShape(t *testing.T) { suite.Run(t, new(resultShapeSuite)) }

func (s *resultShapeSuite) row() job.Job {
	return job.Job{
		ID:    "w",
		Paths: job.Paths{Write: []string{"a.go"}},
		Check: fixtureCheck(types.LeaseCheck{Target: "go-vet", Project: "."}),
		Postconditions: []job.Postcondition{
			{ID: "lint", Kind: job.PostconditionKindCheck, Check: fixtureCheck(types.LeaseCheck{Target: "lint", Project: "."})},
		},
	}
}

func (s *resultShapeSuite) TestTheShapeDecodesAsAResult() {
	shape, _, _ := strings.Cut(resultShape(s.row()), "\nA check")
	got, err := DecodeResult(strings.NewReader(shape))
	s.Require().NoError(err)
	s.Equal("w", got.Job)
	s.Equal("lint", got.VerificationEvidence[0].GateID)
}

func (s *resultShapeSuite) TestTheShapePrintsAnEmptyFollowUpsBesideTheRisks() {
	s.Contains(resultShape(s.row()), "\"unresolved\": {\n    \"risks\": []\n  },\n  \"follow_ups\": []\n}")
}

func (s *resultShapeSuite) TestTheShapeNamesTheOwedForm() {
	s.Contains(resultShape(s.row()), `"owed": "no seat"`)
}

func (s *resultShapeSuite) TestEveryPostconditionPrintsItsCommand() {
	var out strings.Builder
	RenderPostconditionCommands(&out, s.row())
	s.Contains(out.String(), "lint: magus run lint .")
}

func (s *resultShapeSuite) TestFiledRunsNameTheirAttempt() {
	row := s.row()
	row.Attempt = &job.CapturedRun{Ref: "outa", AttemptID: "out1", Failed: true}
	row.PostconditionAttempts = []job.PostconditionAttempt{{PostconditionID: "lint", Attempt: job.CapturedRun{Ref: "outb", AttemptID: "out2"}}}
	var out strings.Builder
	RenderFiled(&out, row)
	s.Equal("  check: outa is attempt out1, which failed\n  lint: outb is attempt out2, which passed\n", out.String())
}

func (s *resultShapeSuite) TestRewroteOutsideNamesOnlyDeclaredOutputsPastTheLease() {
	project := &types.Project{Path: "docs", TargetOutputs: map[string][]types.OutputRef{"gen": {{Glob: "gen/*.json"}, {Glob: "gen/*.svg"}}}}
	row := job.Job{Paths: job.Paths{Write: []string{"docs/gen/*.svg"}}}
	got := rewroteOutside(row, []*types.Project{project}, "gen", []string{"docs/gen/a.json", "docs/gen/a.svg", "docs/page.md"})
	s.Equal([]string{"docs/gen/a.json"}, got)
}

func (s *resultShapeSuite) TestAnIntegrationHoldsEveryDeclaredOutputSoftly() {
	project := &types.Project{Path: "docs", TargetOutputs: map[string][]types.OutputRef{"gen": {{Glob: "gen/*.json"}}}}
	write, soft := IntegrationOutputs(Workspace{Projects: []*types.Project{project}}, []string{"a.go"})
	s.Equal([]string{"a.go", "docs/gen/*.json"}, write)
	s.Equal([]string{"docs/gen/*.json"}, soft)
}

// ancestorDeviationSuite pins a row that permitted `test .` over a sub-project
// write before MGS3045 named the owner.
type ancestorDeviationSuite struct {
	suite.Suite
}

func TestAncestorDeviation(t *testing.T) { suite.Run(t, new(ancestorDeviationSuite)) }

func (s *ancestorDeviationSuite) deviation() []job.Deviation {
	return []job.Deviation{{Code: job.Code(types.GateNotRun), Subject: "test .", Reason: "the root runs it"}}
}

func (s *ancestorDeviationSuite) store() *Store {
	projects := []*types.Project{
		{
			Path:             ".",
			Sources:          types.MustParseGlobs("**/*.go"),
			MagusfileTargets: []string{"ci", "test", "go-test"},
			TargetChains:     map[string][]types.ChainStep{"ci": {{Target: "test"}}},
		},
		{Path: "libs/buzz", Sources: types.MustParseGlobs("**/*.go"), MagusfileTargets: []string{"test"}},
	}
	store := NewStore(tempLocation(s.T(), loadableRepository(s.T()))).InWorkspace(Workspace{Projects: projects})
	plant(s.T(), store, job.Job{
		ID: "w", Agent: job.Instructed("postcondition"), Paths: job.Paths{Write: []string{"libs/buzz/a.go"}}, Check: forkCheck(), Deviations: s.deviation(),
		State: job.StateRunning, Updated: time.Now().Unix(),
	})
	return store
}

func (s *ancestorDeviationSuite) record(write ...string) []job.Declaration {
	rec := spec(write...)
	rec.Deviations = s.deviation()
	return []job.Declaration{rec}
}

func (s *ancestorDeviationSuite) TestAReapplyAddingNoPathIsNotAsked() {
	applied, err := Apply(s.T().Context(), s.store(), s.record("libs/buzz/a.go"), config.Jobs{}, nil, nil, false)

	s.Require().NoError(err)
	s.Equal(job.StateRunning, applied[0].Next.State)
}

func (s *ancestorDeviationSuite) TestAWideningIsAskedForTheOwnersGate() {
	_, err := Apply(s.T().Context(), s.store(), s.record("libs/buzz/a.go", "libs/buzz/b.go"), config.Jobs{}, nil, nil, false)

	s.Require().ErrorIs(err, types.GateNotRun)
	s.ErrorContains(err, "test libs/buzz")
}

func TestDeclareStampsTheDeadlineFromTheTimeout(t *testing.T) {
	t.Parallel()

	now := time.Now().Unix()
	within := func(t *testing.T, got, want int64) {
		t.Helper()
		assert.InDelta(t, want, got, 5, "deadline %d, want about %d", got, want)
	}

	var timed job.Job
	Declare(job.Declaration{ID: "a", Timeout: "30m"}, time.Hour)(&timed)
	within(t, timed.Deadline, now+1800)

	var defaulted job.Job
	Declare(job.Declaration{ID: "a"}, time.Hour)(&defaulted)
	within(t, defaulted.Deadline, now+3600)

	unbound := job.Job{Deadline: now + 60}
	Declare(job.Declaration{ID: "a"}, 0)(&unbound)
	assert.Zero(t, unbound.Deadline, "a re-declaration with no timeout and no default carries no bound")
}

func TestMergeTimeoutStampsAndClearsTheDeadline(t *testing.T) {
	t.Parallel()

	now := time.Now().Unix()
	got := applyMerge(t, map[string]any{"timeout": "2h"}, job.Job{ID: "u1"})
	assert.InDelta(t, now+7200, got.Deadline, 5)

	kept := applyMerge(t, map[string]any{"state": "running"}, job.Job{ID: "u1", Deadline: 42})
	assert.Equal(t, int64(42), kept.Deadline, "a put naming no timeout keeps the bound")

	cleared := applyMerge(t, map[string]any{"timeout": ""}, job.Job{ID: "u1", Deadline: 42})
	assert.Zero(t, cleared.Deadline)

	_, err := DecodePut(map[string]any{"timeout": "soon"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout")

	_, err = DecodePut(map[string]any{"deadline": 5})
	require.Error(t, err, "the instant is the store's to stamp")
}

func TestJobListFlagsOverdueOrphansAndStaleJobs(t *testing.T) {
	t.Parallel()

	const now = 10_000
	rows := []job.Job{
		{ID: "root", State: job.StatePass, Updated: now},
		{ID: "root/orphan", Parent: "root", State: job.StateRunning, Updated: now},
		{ID: "live", State: job.StateRunning, Updated: now},
		{ID: "live/overdue", Parent: "live", State: job.StateRunning, Deadline: now - 1, Updated: now},
		{ID: "live/stale", Parent: "live", State: job.StateDeclared, Updated: now - 3600},
		{ID: "done", State: job.StateFail, Deadline: 1, Updated: 1},
	}

	got := job.NewList(rows).Flag(now, 30*time.Minute)
	want := job.NewList(rows)
	want.Overdue, want.Orphans, want.Stale = []string{"live/overdue"}, []string{"root/orphan"}, []string{"live/stale"}
	assert.Equal(t, want, got)

	unset := job.NewList(rows).Flag(now, 0)
	assert.Empty(t, unset.Stale, "an unset stale_after flags nothing")
}

func TestForkLimitProblemsNameTheKey(t *testing.T) {
	t.Parallel()

	rows := []job.Job{
		{ID: "root", State: job.StateRunning},
		{ID: "root/a", Parent: "root", State: job.StateRunning},
		{ID: "root/b", Parent: "root", State: job.StatePass},
		{ID: "other", State: job.StateRunning},
	}

	err := forkLimitProblems(rows, "root/a/deep", "root/a", config.Jobs{MaxDepth: 1}).Error()
	require.ErrorIs(t, err, types.JobForkLimitExceeded)
	assert.Contains(t, err.Error(), "jobs.max_depth")
	assert.Contains(t, err.Error(), "root/a/deep")
	assert.Empty(t, forkLimitProblems(rows, "root/c", "root", config.Jobs{MaxDepth: 1}))

	err = forkLimitProblems(rows, "root/c", "root", config.Jobs{MaxLive: 2}).Error()
	require.ErrorIs(t, err, types.JobForkLimitExceeded)
	assert.Contains(t, err.Error(), "jobs.max_live")
	assert.Empty(t, forkLimitProblems(rows, "root/c", "root", config.Jobs{MaxLive: 3}),
		"a finished job and another root's jobs do not count")
	assert.Empty(t, forkLimitProblems(rows, "root/a", "root", config.Jobs{MaxLive: 2}),
		"re-declaring a live job is not a new one")
	assert.Len(t, forkLimitProblems(rows, "root/a/deep", "root/a", config.Jobs{MaxDepth: 1, MaxLive: 2}), 2, "both limits at once")

	assert.Empty(t, forkLimitProblems(rows, "root/a/deep/deeper", "root/a/deep", config.Jobs{}), "unset is unlimited")
}

func TestForkLimitRefusesAClaimCapPastJobsMaxClaims(t *testing.T) {
	t.Parallel()

	limits := config.Jobs{MaxClaims: 4}
	assert.Empty(t, claimCeilingProblems(job.Job{ID: "w", MaxClaims: 4}, limits))
	err := claimCeilingProblems(job.Job{ID: "w", MaxClaims: 5}, limits).Error()
	require.ErrorIs(t, err, types.JobForkLimitExceeded)
	assert.Contains(t, err.Error(), "5 claims (max_claims on job w)")
	assert.Contains(t, err.Error(), "ceiling of 4 (jobs.max_claims in magus.yaml)")
}

func TestAmbiguousSymbolProblemsNameEveryDefinition(t *testing.T) {
	t.Parallel()

	read := func(_ context.Context, name, _ string) (SymbolFact, bool) {
		switch name {
		case "Validate":
			return SymbolFact{DefinedIn: []string{"types/job.go"}, SameNameDefinitions: []string{"internal/config/validate.go", "types/job.go"}}, true
		case "Cold":
			return SymbolFact{}, false
		}
		return SymbolFact{DefinedIn: []string{"internal/job/plan.go"}}, true
	}
	gate := func(names ...string) []job.Postcondition {
		return []job.Postcondition{
			{ID: "check", Check: fixtureCheck(types.LeaseCheck{Target: "test", Project: "."})},
			{ID: "sym", Kind: job.PostconditionKindSymbol, Symbols: names},
		}
	}

	ps := ambiguousSymbolProblems(t.Context(), gate("Declare", "Validate"), read)
	require.Len(t, ps, 1)
	p := ps[0]
	assert.Contains(t, p.Message, `"Validate"`)
	assert.Contains(t, p.Message, "internal/config/validate.go")
	assert.Contains(t, p.Message, "types/job.go")
	assert.Equal(t, types.JobProblem{Code: types.JobPostconditionInvalid, Field: "postconditions[1].symbols[1]", Message: p.Message,
		Hint: "name one by the symbol id `magus refs Validate` prints"}, p)

	assert.Empty(t, ambiguousSymbolProblems(t.Context(), gate("Declare", "Cold"), read), "a name the graph cannot read fails open at declaration")
	assert.Empty(t, ambiguousSymbolProblems(t.Context(), gate("Declare"), nil))
}

type cannedSymbolGraph struct {
	nodes []types.KnowledgeMatch
	defs  map[string]string
	// signatures are the indexed signatures by node id, matched as text.
	signatures map[string]string
}

func (g cannedSymbolGraph) SignatureMatches(id, declared string) (string, bool, bool) {
	indexed, ok := g.signatures[id]
	return indexed, ok && indexed == declared, ok
}

func (g cannedSymbolGraph) Refs(ref string) (types.KnowledgeRefsOutput, bool) {
	for _, n := range g.nodes {
		if n.ID == ref || n.Label == ref {
			return types.KnowledgeRefsOutput{Symbol: n.ID, Label: n.Label, Defs: []types.KnowledgeRefSite{{File: g.defs[n.ID]}}}, true
		}
	}
	return types.KnowledgeRefsOutput{}, false
}

func (g cannedSymbolGraph) Resolve(input string, _ int) []types.KnowledgeMatch {
	var out []types.KnowledgeMatch
	for _, n := range g.nodes {
		if strings.Contains(n.Label, input) {
			out = append(out, n)
		}
	}
	return out
}

func TestGraphSymbolsListsEveryDefinitionOfABareName(t *testing.T) {
	t.Parallel()

	g := cannedSymbolGraph{
		nodes: []types.KnowledgeMatch{
			{ID: "symbol:config/Validate().", Kind: types.KindSymbol, Label: "Validate"},
			{ID: "symbol:types/Declaration#Validate().", Kind: types.KindSymbol, Label: "Validate"},
			{ID: "symbol:types/ValidateAll().", Kind: types.KindSymbol, Label: "ValidateAll"},
		},
		defs: map[string]string{
			"symbol:config/Validate().":            "internal/config/validate.go",
			"symbol:types/Declaration#Validate().": "types/job.go",
			"symbol:types/ValidateAll().":          "types/all.go",
		},
	}
	fact, ok := GraphSymbols(g)(t.Context(), "Validate", "")
	require.True(t, ok)
	assert.Equal(t, []string{"internal/config/validate.go", "types/job.go"}, fact.SameNameDefinitions)

	exact, ok := GraphSymbols(g)(t.Context(), "symbol:types/Declaration#Validate().", "")
	require.True(t, ok)
	assert.Empty(t, exact.SameNameDefinitions, "a full symbol id names one definition")
}

func TestGraphSymbolsResolvesAPackageQualifiedName(t *testing.T) {
	t.Parallel()

	g := cannedSymbolGraph{
		nodes: []types.KnowledgeMatch{
			{ID: "symbol:internal/job Declare().", Kind: types.KindSymbol, Label: "Declare"},
			{ID: "symbol:types/Declare().", Kind: types.KindSymbol, Label: "Declare"},
			{ID: "symbol:types/Declaration#Validate().", Kind: types.KindSymbol, Label: "Validate"},
		},
		defs: map[string]string{
			"symbol:internal/job Declare().":       "internal/job/plan.go",
			"symbol:types/Declare().":              "types/declare.go",
			"symbol:types/Declaration#Validate().": "types/job.go",
		},
	}
	read := GraphSymbols(g)
	for name, want := range map[string][]string{
		"job.Declare":                {"internal/job/plan.go"},
		"types.Declare":              {"types/declare.go"},
		"types.Declaration#Validate": {"types/job.go"},
		"job.Missing":                nil,
		"types.Validate":             nil,
	} {
		fact, ok := read(t.Context(), name, "")
		require.True(t, ok, name)
		assert.Equal(t, want, fact.DefinedIn, name)
	}

	bare, ok := read(t.Context(), "Declare", "")
	require.True(t, ok)
	assert.Equal(t, []string{"internal/job/plan.go", "types/declare.go"}, bare.SameNameDefinitions, "a bare name is still ambiguous")
}

// A gate graded on a scoped run says so beside its mark, so an integration grade shows what
// the run covered.
func TestRenderGatesShowsTheScopeOfARun(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	RenderGates(&out, job.Status{Job: "unit", Gates: []job.VerificationStatus{
		{ID: "check", Verified: true, OutputRef: "out1", Scope: "-- ./internal/job -run Wait"},
		{ID: "lint", Verified: true, OutputRef: "out2"},
	}})
	assert.Equal(t, "unit: 2 of 2 postcondition(s) met\n  [met] check, a run scoped with `-- ./internal/job -run Wait`\n  [met] lint\n", out.String())
}

func TestRenderGatesSaysTheGraphWasStale(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	RenderGates(&out, job.Status{
		Job:          "unit",
		Gates:        []job.VerificationStatus{{ID: "sym", Verified: true}},
		StaleIndexes: []string{".", "console"},
	})
	assert.Contains(t, out.String(), "1 of 1 postcondition(s) met")
	assert.Contains(t, out.String(), "stale")
	assert.Contains(t, out.String(), "., console")
	assert.Contains(t, out.String(), "graph build")
	assert.Contains(t, out.String(), "symbol postconditions were not graded", "describe grades nothing over a stale index")
	assert.NotContains(t, out.String(), "graded against an index older")
}

func TestRenderGatesLabelsEvidenceOfAnEarlierSpec(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	RenderGates(&out, job.Status{
		Job:                "unit",
		Gates:              []job.VerificationStatus{{ID: "check"}},
		ObservedGeneration: 3,
		PriorGeneration:    2,
	})
	assert.Equal(t, "unit: 0 of 1 postcondition(s) met\n  [unmet] check\n"+
		"prior evidence: taken at generation 2, the spec is now generation 3; run it again\n", out.String())

	out.Reset()
	RenderGates(&out, job.Status{Job: "unit", Gates: []job.VerificationStatus{{ID: "check", Verified: true}}, ObservedGeneration: 3})
	assert.NotContains(t, out.String(), "prior evidence")
}

func TestRenderGatesReportsTheDelta(t *testing.T) {
	t.Parallel()

	render := func(status job.Status) string {
		var out strings.Builder
		RenderGates(&out, status)
		return out.String()
	}
	gates := []job.VerificationStatus{{ID: "check", Verified: true}}

	measured := job.Status{Job: "unit", Gates: gates, FootprintKnown: true, LinesAdded: 4, LinesDeleted: 9,
		SymbolDeltaKnown: true, UndeclaredExports: []string{"Alpha", "Postcondition#Extra"}}
	assert.Equal(t, "unit: 1 of 1 postcondition(s) met\n  [met] check\n"+
		"net lines: +4 -9 (-5)\n"+
		"exports no postcondition declares: 2\n  Alpha\n  Postcondition#Extra\n"+
		"left defined with no use: none\n", render(measured))
	assert.Equal(t, render(measured), render(measured), "two renders of one status are one text")

	closed := render(closedStatus(job.Job{ID: "unit", State: job.StatePass}, job.Result{}))
	assert.Contains(t, closed, "ended pass; that recorded verdict stands")
	assert.Contains(t, closed, "net lines: not measured, the job's checkout is unavailable")
	assert.NotContains(t, closed, "declares no check")

	unread := job.Status{Job: "unit", Gates: gates, FootprintReason: "the job was declared without a checkpoint"}
	assert.Equal(t, "unit: 1 of 1 postcondition(s) met\n  [met] check\n"+
		"net lines: not measured, the job was declared without a checkpoint\n"+
		"exports no postcondition declares: not measured, the symbol graph or the diff could not be read\n"+
		"left defined with no use: not measured, the symbol graph or the diff could not be read\n", render(unread))

	assert.Equal(t, "unit: 1 of 1 postcondition(s) met\n  [met] check\n", render(job.Status{Job: "unit", Gates: gates}),
		"a grade no diff was read for, such as an integration, measures nothing")
}

// symbolReader answers from facts by name, and false for a name it holds none for.
func symbolReader(facts map[string]SymbolFact) SymbolReader {
	return func(_ context.Context, name, _ string) (SymbolFact, bool) {
		fact, ok := facts[name]
		return fact, ok
	}
}

func TestResolveSymbolPostconditionsFreezesSignatures(t *testing.T) {
	t.Parallel()

	read := symbolReader(map[string]SymbolFact{
		"Api":   {DefinedIn: []string{"api.go"}, Signature: "func Api(ctx context.Context) error"},
		"Stub":  {},
		"Bare":  {DefinedIn: []string{"bare.go"}},
		"Twice": {DefinedIn: []string{"a.go"}, Signature: "func Twice()", SameNameDefinitions: []string{"a.go", "b.go"}},
	})
	postcondition := func(name, signature string) job.Postcondition {
		return job.Postcondition{ID: "shape", Kind: job.PostconditionKindSymbol, Expect: job.ExpectSignature, Symbols: []string{name}, Signature: signature}
	}
	row := func(g job.Postcondition) job.Job {
		return job.Job{ID: "j", ReadOnly: true, Postconditions: []job.Postcondition{g}}
	}

	frozen, claims, err := resolveSymbolPostconditions(t.Context(), row(postcondition("Api", "")), read)
	require.NoError(t, err)
	assert.Empty(t, claims)
	assert.Equal(t, "func Api(ctx context.Context) error", frozen.Postconditions[0].Signature, "an empty signature records the indexed one")

	declared, _, err := resolveSymbolPostconditions(t.Context(), row(postcondition("Api", "func Api() error")), read)
	require.NoError(t, err)
	assert.Equal(t, "func Api() error", declared.Postconditions[0].Signature, "a declared signature is the contract as written")
	_, _, err = resolveSymbolPostconditions(t.Context(), row(postcondition("New", "func New()")), nil)
	require.NoError(t, err, "a declared signature needs no graph, even for a symbol not written yet")

	for _, tc := range []struct {
		name, symbol string
		read         SymbolReader
		want         string
	}{
		{"no reader", "Api", nil, "this door reads no symbol graph"},
		{"an unreadable graph", "Cold", read, "the symbol graph could not be read"},
		{"a symbol the index does not define", "Stub", read, fmt.Sprintf("write the stub, run `%s`, and fork again", hint.GraphBuild.String())},
		{"a symbol with no indexed signature", "Bare", read, "holds none for it to record"},
		{"an ambiguous name", "Twice", read, "resolves to 2 definitions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := resolveSymbolPostconditions(t.Context(), row(postcondition(tc.symbol, "")), tc.read)
			require.Error(t, err, "a signature that cannot be frozen is refused, never skipped")
			assert.Contains(t, err.Error(), `postcondition "shape"`)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestResolveSymbolPostconditionsDerivesClaims(t *testing.T) {
	t.Parallel()

	read := symbolReader(map[string]SymbolFact{
		"Api":           {DefinedIn: []string{"api.go"}, Signature: "func Api()"},
		"Resolve":       {DefinedIn: []string{"types/job.go"}, Signature: "func (Postcondition).Resolve() Postcondition"},
		"Update":        {DefinedIn: []string{"store.go"}, Signature: "func (s *Store) Update(id string) error"},
		"Postcondition": {DefinedIn: []string{"types/job.go"}, Signature: "type Postcondition struct"},
		"Field":         {DefinedIn: []string{"types/job.go"}, Signature: "struct field Signature string"},
		"Split":         {DefinedIn: []string{"a.go", "b.go"}, Signature: "func Split()"},
		"Covered":       {DefinedIn: []string{"internal/job/plan.go"}, Signature: "func Covered()"},
		"Whole":         {DefinedIn: []string{"whole.go"}, Signature: "func Whole()"},
		"Unindexed":     {DefinedIn: []string{"x.go"}},
	})
	symbol := func(id string, expect job.PostconditionExpect, names ...string) job.Postcondition {
		return job.Postcondition{ID: id, Kind: job.PostconditionKindSymbol, Expect: expect, Symbols: names}
	}
	row := job.Job{ID: "j", Paths: job.Paths{Write: []string{"internal/job", "api.go#func Other", "whole.go"}}, Postconditions: []job.Postcondition{
		symbol("moved", job.ExpectChanged, "Api", "Resolve", "Split", "Covered", "Whole", "Unindexed", "Field"),
		symbol("gone", job.ExpectAbsent, "Update"),
		{ID: "shape", Kind: job.PostconditionKindSymbol, Expect: job.ExpectSignature, Symbols: []string{"Postcondition"}, Signature: "type Postcondition struct"},
		symbol("kept", job.ExpectPresent, "Api"),
		symbol("unused", job.ExpectUnreferenced, "Update"),
		{ID: "check", Check: fixtureCheck(types.LeaseCheck{Target: "test", Project: "."})},
	}}

	resolved, claims, err := resolveSymbolPostconditions(t.Context(), row, read)
	require.NoError(t, err)
	want := []string{"api.go#func Api", "store.go#Store) Update", "types/job.go#Postcondition) Resolve", "types/job.go#type Postcondition", "whole.go#func Whole"}
	assert.Equal(t, want, claims, "a literal whole-file entry is narrowed to the claim, a directory is not")
	assert.Equal(t, append([]string{"internal/job", "api.go#func Other", "whole.go"}, want...), resolved.Paths.Write)
	assert.Equal(t, []string{"internal/job", "api.go#func Other", "whole.go"}, row.Paths.Write, "the row handed in is not changed")

	readOnly := row
	readOnly.ReadOnly = true
	_, claims, err = resolveSymbolPostconditions(t.Context(), readOnly, read)
	require.NoError(t, err)
	assert.Empty(t, claims, "a read-only row claims nothing")

	_, claims, err = resolveSymbolPostconditions(t.Context(), row, nil)
	require.NoError(t, err, "only a signature postcondition needs a graph")
	assert.Empty(t, claims)
}

// A door that forks or applies holds a derived claim to the placement a declared one
// meets, and drops the one no diff driver places. A dry run computes the claims and writes
// nothing.
func TestApplyAndForkMergePlaceDerivedClaims(t *testing.T) {
	t.Parallel()

	root := testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "run.go": claimGo, "notes.txt": "func Notes()\n"}).Root()
	read := symbolReader(map[string]SymbolFact{
		"A":     {DefinedIn: []string{"run.go"}, Signature: "func A(ctx int)"},
		"Notes": {DefinedIn: []string{"notes.txt"}, Signature: "func Notes()"},
	})
	postconditions := []job.Postcondition{{ID: "moved", Kind: job.PostconditionKindSymbol, Symbols: []string{"A", "Notes"}}}
	record := job.Declaration{ID: "wave/job", Paths: job.Paths{Write: []string{"other.go"}}, Check: forkCheck(), Postconditions: postconditions}

	s := NewStore(tempLocation(t, root))
	plan, err := Apply(t.Context(), s, []job.Declaration{record}, config.Jobs{}, read, nil, true)
	require.NoError(t, err)
	require.Len(t, plan, 1)
	assert.Equal(t, []string{"other.go", "run.go#func A"}, plan[0].Next.Paths.Write)
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, rows, "a dry run writes nothing")

	stored, err := ForkMerge(t.Context(), s, "wave/job", func(u *job.Job) {
		u.Check, u.State, u.Paths.Write, u.Postconditions = forkCheck(), job.StateDeclared, []string{"other.go"}, postconditions
	}, config.Jobs{}, read)
	require.NoError(t, err)
	assert.Equal(t, []string{"other.go", "run.go#func A"}, stored.Paths.Write)
	assert.Equal(t, []string{"claim-declarations"}, stored.Requires, "an older magus reads a claim wrongly, so it may not write this row")

	unclaimed, err := ForkMerge(t.Context(), s, "wave/job", func(u *job.Job) {
		u.Paths.Write, u.Postconditions = []string{"other.go"}, nil
		u.Deviations = []job.Deviation{{Code: job.Code(types.JobRecordInvalid), Subject: types.DropsSubject + "postconditions", Reason: "the claim postcondition is dropped"}}
	}, config.Jobs{}, read)
	require.NoError(t, err)
	assert.Nil(t, unclaimed.Requires, "a row that drops its last claim is writable by an older magus again")
}

// A record applied again with its signature postcondition still undeclared keeps the signature the
// first apply froze, so a holder's edit to the symbol never becomes the contract.
func TestApplyKeepsAFrozenSignature(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	record := job.Declaration{ID: "wave/job", Paths: job.Paths{Write: []string{"*.go"}}, Check: forkCheck(), Postconditions: []job.Postcondition{
		{ID: "shape", Kind: job.PostconditionKindSymbol, Expect: job.ExpectSignature, Symbols: []string{"Api"}},
	}}
	before := symbolReader(map[string]SymbolFact{"Api": {DefinedIn: []string{"api.go"}, Signature: "func Api()"}})
	after := symbolReader(map[string]SymbolFact{"Api": {DefinedIn: []string{"api.go"}, Signature: "func Api(n int)"}})

	_, err := Apply(t.Context(), s, []job.Declaration{record}, config.Jobs{}, before, nil, false)
	require.NoError(t, err)
	plan, err := Apply(t.Context(), s, []job.Declaration{record}, config.Jobs{}, after, nil, false)
	require.NoError(t, err)
	assert.Equal(t, "func Api()", plan[0].Next.Postconditions[0].Signature)
	assert.Equal(t, []string{"signature-postconditions"}, plan[0].Next.Requires)
}

func TestWaitRefusesPassWhileADescendantIsLive(t *testing.T) {
	t.Parallel()

	row := acceptRow()
	child := job.Job{ID: row.ID + "/child", Parent: row.ID, State: job.StateRunning}
	grandchild := job.Job{ID: child.ID + "/leaf", Parent: child.ID, State: job.StateDeclared}
	finished := job.Job{ID: row.ID + "/done", Parent: row.ID, State: job.StatePass}
	rep := passingResult()
	seen := Observed{Changed: rep.ChangedPaths, ChangedKnown: true}

	status := VerifyGates(row, rep, passingRun, nil, []job.Job{row, child, grandchild, finished}, seen)
	assert.False(t, status.Verified)
	joined := strings.Join(status.Violations, "\n")
	assert.Contains(t, joined, child.ID)
	assert.Contains(t, joined, grandchild.ID)
	assert.NotContains(t, joined, finished.ID)
}

func TestGradeGatesInheritsAncestorSymbolGates(t *testing.T) {
	t.Parallel()

	parent := job.Job{
		ID: "rename", State: job.StateRunning, Paths: job.Paths{Write: []string{"."}},
		Postconditions: []job.Postcondition{
			{ID: "gone", Kind: job.PostconditionKindSymbol, Expect: job.ExpectAbsent, Symbols: []string{"OldName"}},
			{ID: "tests", Check: fixtureCheck(types.LeaseCheck{Target: "test", Project: "."})},
		},
	}
	child := job.Job{
		ID: "rename/api", Parent: "rename", State: job.StateRunning, Paths: job.Paths{Write: []string{"api"}},
		Postconditions: []job.Postcondition{{ID: "moved", Kind: job.PostconditionKindPaths, Expect: job.ExpectPresent, Paths: []string{"api"}}},
	}
	loc := declared(t, parent, child)
	read := func(_ context.Context, name, _ string) (SymbolFact, bool) {
		if name == "OldName" {
			return SymbolFact{DefinedIn: []string{"api/old.go"}}, true
		}
		return SymbolFact{}, true
	}

	status, _, err := GradeGates(t.Context(), NewStore(loc), child.ID, CheckpointObserver("", read))
	require.NoError(t, err)
	ids := make([]string, 0, len(status.Gates))
	for _, g := range status.Gates {
		ids = append(ids, g.ID)
	}
	assert.Contains(t, ids, "rename/gone", "a child is graded against its ancestors' symbol postconditions")
	assert.NotContains(t, ids, "rename/tests", "only symbol postconditions are inherited")
	assert.Contains(t, strings.Join(status.Violations, "\n"), `"OldName" is still defined in api/old.go`)
}

func TestVerifyHoldsTheClaimToTheObservedDiff(t *testing.T) {
	t.Parallel()

	row := acceptRow()
	rep := passingResult()

	t.Run("a claimed path the diff does not show", func(t *testing.T) {
		t.Parallel()
		seen := Observed{Changed: []string{"internal/ledger/report.go"}, ChangedKnown: true, ChangedFrom: "abc"}
		status := VerifyGates(row, rep, passingRun, nil, nil, seen)
		assert.False(t, status.Verified)
		assert.Contains(t, strings.Join(status.Violations, "\n"), `"cmd/magus/ledger.go"`)
	})
	t.Run("no observed change inside the write paths", func(t *testing.T) {
		t.Parallel()
		claim := rep
		claim.ChangedPaths = []string{"internal/ledger/report.go"}
		seen := Observed{Changed: []string{"internal/ledger/report.go", "README.md"}, ChangedKnown: true}
		assert.True(t, VerifyGates(row, claim, passingRun, nil, nil, seen).Verified)

		outside := Observed{Changed: []string{"README.md"}, ChangedKnown: true}
		claim.ChangedPaths = nil
		status := VerifyGates(row, claim, passingRun, nil, nil, outside)
		assert.False(t, status.Verified)
		assert.Contains(t, strings.Join(status.Violations, "\n"), "inside its write paths")
	})
	t.Run("a diff nobody could read", func(t *testing.T) {
		t.Parallel()
		status := VerifyGates(row, rep, passingRun, nil, nil, Observed{})
		assert.False(t, status.Verified)
		assert.Contains(t, strings.Join(status.Violations, "\n"), "could not read")
	})
	t.Run("a read-only job needs no diff", func(t *testing.T) {
		t.Parallel()
		ro := row
		ro.ReadOnly, ro.Paths.Write = true, nil
		claim := rep
		claim.ChangedPaths = nil
		assert.True(t, VerifyGates(ro, claim, passingRun, nil, nil, Observed{}).Verified)
	})
}

// TestForkMergeHoldsANewRowToTheLimits pins that magus\workspace().putJob forks
// under the scope, limits and timeout `magus job fork` applies.
// A merge that brings an ended row back does too.
// A merge onto a live row stays an update nothing refuses.
func TestForkMergeHoldsANewRowToTheLimits(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := NewStore(tempLocation(t, t.TempDir()))
	limits := config.Jobs{MaxDepth: 1, DefaultTimeout: time.Hour}
	merge := func(parent string) func(*job.Job) {
		return func(u *job.Job) { u.Parent, u.State, u.ReadOnly = parent, job.StateDeclared, true }
	}

	_, err := ForkMerge(ctx, s, "unscoped", func(u *job.Job) { u.State = job.StateDeclared }, limits, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "names no write paths and is not read-only")

	root, err := ForkMerge(ctx, s, "root", merge(""), limits, nil)
	require.NoError(t, err)
	assert.InDelta(t, time.Now().Add(time.Hour).Unix(), root.Deadline, 5, "a new row takes default_timeout")

	_, err = ForkMerge(ctx, s, "root/a", merge("root"), limits, nil)
	require.NoError(t, err)
	_, err = ForkMerge(ctx, s, "root/a/deep", merge("root/a"), limits, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "jobs.max_depth")

	updated, err := ForkMerge(ctx, s, "root/a", func(u *job.Job) { u.Agent = modelRequest("opus") }, config.Jobs{MaxLive: 1}, nil)
	require.NoError(t, err, "an update is not a fork")
	assert.Equal(t, job.Model{ID: "opus"}, updated.Agent.Model)

	_, err = ForkMerge(ctx, s, "root/a", func(u *job.Job) { u.State = job.StateFail }, limits, nil)
	require.NoError(t, err)
	_, err = ForkMerge(ctx, s, "root/a", merge("root"), config.Jobs{MaxLive: 1}, nil)
	require.Error(t, err, "a fork onto an ended row is a new fork")
	assert.Contains(t, err.Error(), "jobs.max_live")
}

// A merge that moves a live row's write paths recomputes the proof it was forked with:
// the one it held graded paths it no longer claims.
func TestForkMergeRecomputesTheWriteProofOfMovedPaths(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := NewStore(tempLocation(t, loadableRoot(t)))
	writes := func(paths ...string) func(*job.Job) {
		return func(u *job.Job) {
			u.Check, u.State, u.Paths.Write = forkCheck(), job.StateDeclared, paths
		}
	}

	_, err := ForkMerge(ctx, s, "wave/peer", writes("internal/guard/*.go"), config.Jobs{}, nil)
	require.NoError(t, err)
	row, err := ForkMerge(ctx, s, "wave/mine", writes("docs/x.md"), config.Jobs{}, nil)
	require.NoError(t, err)
	require.Equal(t, job.WriteProofDisjoint, row.WriteProof)

	row, err = ForkMerge(ctx, s, "wave/mine", func(u *job.Job) { u.Agent = modelRequest("opus") }, config.Jobs{}, nil)
	require.NoError(t, err)
	assert.Equal(t, job.WriteProofDisjoint, row.WriteProof, "paths that did not move keep their proof")

	row, err = ForkMerge(ctx, s, "wave/mine", writes("docs/x.md", "internal/guard/guard.go"), config.Jobs{}, nil)
	require.NoError(t, err)
	assert.Equal(t, job.WriteProofOverlapping, row.WriteProof)
}

// MGS3018 does not depend on which call wrote the path: a put that adds a directory to a
// row that exists is refused as a fork naming it would be, and writes nothing.
func TestForkMergeRefusesADirectoryAddedToARowThatExists(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := NewStore(tempLocation(t, loadableRoot(t)))
	_, err := ForkMerge(ctx, s, "wave/job", func(u *job.Job) {
		u.Check, u.State, u.Paths.Write = forkCheck(), job.StateDeclared, []string{"internal/job/store.go"}
	}, config.Jobs{}, nil)
	require.NoError(t, err)

	_, err = ForkMerge(ctx, s, "wave/job", func(u *job.Job) {
		u.Paths.Write = append(u.Paths.Write, "internal/**")
	}, config.Jobs{}, nil)
	require.ErrorIs(t, err, types.WritePathIsDirectory)
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, []string{"internal/job/store.go"}, rows[0].Paths.Write)
}

// MGS3031 holds for a deny path a put adds to a row that exists, as it does at fork: a
// declaration deny on a file no diff driver reads is refused and writes nothing.
func TestForkMergeRefusesAnUngradableDenyPathAddedToARowThatExists(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := NewStore(tempLocation(t, testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "run.go": "package run\n"}).Root()))
	_, err := ForkMerge(ctx, s, "wave/job", func(u *job.Job) {
		u.Check, u.State, u.Paths.Write = forkCheck(), job.StateDeclared, []string{"run.go", "notes.txt"}
	}, config.Jobs{}, nil)
	require.NoError(t, err)

	_, err = ForkMerge(ctx, s, "wave/job", func(u *job.Job) {
		u.Paths.Deny = append(u.Paths.Deny, "notes.txt#X")
	}, config.Jobs{}, nil)
	require.ErrorIs(t, err, types.WritePathClaimUngradable)
	assert.Contains(t, err.Error(), `deny path "notes.txt" has no diff driver`)
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, rows[0].Paths.Deny)

	_, err = ForkMerge(ctx, s, "wave/job", func(u *job.Job) {
		u.Paths.Deny = append(u.Paths.Deny, "run.go#Run")
	}, config.Jobs{}, nil)
	require.NoError(t, err)
}

// A job that writes is held to something wait can grade; one that writes nothing is not.
func TestUngradedProblemsHoldAWritingJobToACheckOrAPostcondition(t *testing.T) {
	t.Parallel()

	check := types.LeaseCheck{Target: "test", Project: "."}
	postcondition := job.Postcondition{ID: "done", Kind: job.PostconditionKindPaths, Paths: []string{"a.go"}}
	for name, tc := range map[string]struct {
		row     job.Job
		refused bool
	}{
		"a writing job with neither":         {row: job.Job{ID: "w", Paths: job.Paths{Write: []string{"a.go"}}}, refused: true},
		"a writing job with a check":         {row: job.Job{ID: "w", Paths: job.Paths{Write: []string{"a.go"}}, Check: fixtureCheck(check)}},
		"a writing job with a postcondition": {row: job.Job{ID: "w", Paths: job.Paths{Write: []string{"a.go"}}, Postconditions: []job.Postcondition{postcondition}}},
		"a read-only job":                    {row: job.Job{ID: "r", ReadOnly: true}},
		"a job declaring no write path":      {row: job.Job{ID: "r"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := ungradedProblems(tc.row).Error()
			if !tc.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, types.JobUngraded)
			assert.Contains(t, err.Error(), `declares neither a check nor a postcondition`)
			assert.Contains(t, err.Error(), `"postconditions"`, "the refusal names what to add")
		})
	}

	_, err := ForkMerge(t.Context(), NewStore(tempLocation(t, t.TempDir())), "w",
		func(u *job.Job) { u.Paths.Write = []string{"a.go"} }, config.Jobs{}, nil)
	require.ErrorContains(t, err, "declares neither a check nor a postcondition", "the tool's fork and job.put hold a new row to it")
}

// A forked row is read-only or handed write paths: an empty write set bounds nothing, and
// a check does not stand in for one.
func TestUnscopedProblemsHoldANewRowToABoundary(t *testing.T) {
	t.Parallel()

	check := types.LeaseCheck{Target: "test", Project: "."}
	script := types.LeaseCheck{Script: "probes/callers.buzz"}
	for name, tc := range map[string]struct {
		row     job.Job
		refused bool
	}{
		"no write paths and not read-only": {row: job.Job{ID: "s"}, refused: true},
		"a check and no write paths":       {row: job.Job{ID: "s", Check: fixtureCheck(check)}, refused: true},
		"a read-only job":                  {row: job.Job{ID: "s", ReadOnly: true}},
		"a read-only job with a script":    {row: job.Job{ID: "s", ReadOnly: true, Check: fixtureCheck(script)}},
		"a writing job":                    {row: job.Job{ID: "w", Paths: job.Paths{Write: []string{"a.go"}}, Check: fixtureCheck(check)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := unscopedProblems(tc.row).Error()
			if !tc.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, types.JobUngraded)
			assert.Contains(t, err.Error(), "s names no write paths and is not read-only")
			assert.Contains(t, err.Error(), `{"check": {"script": "<probe>.buzz"}}`, "the refusal names the check a scout passes by")
			assert.Contains(t, err.Error(), fmt.Sprintf("`%s`", hint.JobExit.With("s")), "and how a scout without one ends")
		})
	}
}

// appliedRow seeds w as a job a worker took, holding write and checked by forkCheck, in a
// root holding each path, the way `magus job apply` finds a live job.
// Each path is committed, so an exit finds no uncommitted work.
func appliedRow(t *testing.T, write ...string) (*Store, Location) {
	t.Helper()
	files := maps.Clone(loadableFiles)
	for _, p := range write {
		files[p] = p + "\n"
	}
	root := testkit.NewRepository(t, files).Root()
	loc := tempLocation(t, root)
	s := NewStore(loc)
	_, err := s.Update(t.Context(), "w", Declare(spec(write...), 0))
	require.NoError(t, err)
	_, err = s.Exec(t.Context(), "w")
	require.NoError(t, err)
	_, err = s.Update(t.Context(), "w", func(u *job.Job) { u.State = job.StateRunning })
	require.NoError(t, err)
	return s, loc
}

func spec(write ...string) job.Declaration {
	return job.Declaration{ID: "w", Agent: job.Instructed("postcondition"), Paths: job.Paths{Write: write}, Check: forkCheck()}
}

func storeBytes(t *testing.T, s *Store) string {
	t.Helper()
	path, err := s.Path()
	require.NoError(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(raw)
}

// Apply upserts the spec and leaves status alone: the holder keeps its job, its state and
// its registration, where a re-fork hands the job out again as declared.
func TestApplyClaimsALiveJobAndKeepsItsState(t *testing.T) {
	t.Parallel()

	s, _ := appliedRow(t, "a.go")
	before, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)

	got, err := Apply(t.Context(), s, []job.Declaration{spec("a.go", "b.go")}, config.Jobs{}, nil, nil, false)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.False(t, got[0].Created)
	assert.Equal(t, []string{"paths.write"}, got[0].Changed)

	want := before[0].Clone()
	want.Paths.Write = []string{"a.go", "b.go"}
	want.Updated = got[0].Next.Updated
	want.Widenings = 1
	want.WriteProof = job.WriteProofAlone // moved paths are proved again
	want.Generation = before[0].Generation
	assert.NotZero(t, got[0].Next.Validated, "a written record is stamped validated")
	want.Validated = got[0].Next.Validated
	assert.Equal(t, want, got[0].Next)
	assert.Equal(t, job.StateRunning, got[0].Next.State)
}

// The fork derives soft paths and integrator deviations, so a record projected without them
// widens or narrows the row and keeps them. One naming paths.soft for a held
// path decides.
func TestApplyKeepsDerivedFieldsTheRecordOmits(t *testing.T) {
	t.Parallel()

	deviation := job.Deviation{Code: job.Code(types.OutputOutsideWritePaths), Subject: "gen/a.go", Reason: job.ReasonIntegratorRegenerates}
	derived := func(t *testing.T) *Store {
		t.Helper()
		root := loadableRepository(t)
		rec := spec("a.go", "a_test.go", "b_test.go")
		rec.Paths.Soft, rec.Deviations = []string{"a_test.go", "b_test.go"}, []job.Deviation{deviation}
		s := NewStore(tempLocation(t, root))
		_, err := s.Update(t.Context(), "w", Declare(rec, 0))
		require.NoError(t, err)
		_, err = s.Exec(t.Context(), "w")
		require.NoError(t, err)
		_, err = s.Update(t.Context(), "w", func(u *job.Job) { u.State = job.StateRunning })
		require.NoError(t, err)
		return s
	}
	apply := func(t *testing.T, s *Store, rec job.Declaration) job.Job {
		t.Helper()
		got, err := Apply(t.Context(), s, []job.Declaration{rec}, config.Jobs{}, nil, nil, false)
		require.NoError(t, err)
		return got[0].Next
	}

	t.Run("widening", func(t *testing.T) {
		t.Parallel()
		s := derived(t)
		before, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
		require.NoError(t, err)
		got := apply(t, s, spec("a.go", "a_test.go", "b_test.go", "c.go"))

		want := before[0].Clone()
		want.Paths.Write = []string{"a.go", "a_test.go", "b_test.go", "c.go"}
		want.Updated = got.Updated
		want.Widenings = 1
		want.WriteProof = job.WriteProofAlone
		want.Validated = got.Validated
		assert.Equal(t, want, got, "the soft paths and the deviation stay")
	})
	t.Run("narrowing", func(t *testing.T) {
		t.Parallel()
		got := apply(t, derived(t), spec("a.go", "a_test.go"))
		assert.Equal(t, []string{"a_test.go"}, got.Paths.Soft, "a dropped path is no soft path, and the kept one stays soft")
	})
	t.Run("explicit soft paths outside the write paths drop", func(t *testing.T) {
		t.Parallel()
		rec := spec("a.go", "a_test.go")
		rec.Paths.Soft = []string{"a_test.go", "b_test.go"}
		got := apply(t, derived(t), rec)
		assert.Equal(t, [][]string{{"a_test.go"}, {"a.go", "a_test.go"}}, [][]string{got.Paths.Soft, got.Paths.Write})
	})
	t.Run("explicit soft paths win", func(t *testing.T) {
		t.Parallel()
		rec := spec("a.go", "a_test.go", "b_test.go")
		rec.Paths.Soft = []string{"a_test.go"}
		got := apply(t, derived(t), rec)
		assert.Equal(t, []string{"a_test.go"}, got.Paths.Soft)
		assert.Equal(t, []string{"a.go", "b_test.go"}, got.HardPaths())
	})
}

// A worker's own row takes only the release: a spec dropping some of its paths, recorded as
// its own release rather than a revocation. Anything else is refused.
func TestApplyLetsAWorkerOnlyReleaseItsOwnPaths(t *testing.T) {
	t.Parallel()

	s, loc := appliedRow(t, "a.go", "b.go")
	worker := boundStore(loc, "w")

	shrunk, err := Apply(t.Context(), worker, []job.Declaration{spec("a.go")}, config.Jobs{}, nil, nil, false)
	require.NoError(t, err, "a worker may shrink its own row")
	assert.Equal(t, []string{"a.go"}, shrunk[0].Next.Paths.Write)
	require.Len(t, shrunk[0].Next.Releases, 1)
	assert.False(t, shrunk[0].Next.Releases[0].Revoked, "giving up its own path is a release, not a revocation")

	var refused *job.RefusedError
	_, err = Apply(t.Context(), worker, []job.Declaration{spec("a.go", "c.go")}, config.Jobs{}, nil, nil, false)
	require.ErrorAs(t, err, &refused, "widening")
	criteria := spec("a.go")
	criteria.Agent = job.Instructed("another postcondition")
	_, err = Apply(t.Context(), worker, []job.Declaration{criteria}, config.Jobs{}, nil, nil, true)
	require.ErrorAs(t, err, &refused, "a dry run answers what the write would")

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	want := shrunk[0].Next.Clone()
	want.Paths.Write, want.Agent = []string{"a.go"}, job.Instructed("postcondition")
	assert.Equal(t, want, rows[0], "the refused writes left the shrunk row as it was")
}

func TestApplyDryRunWritesNothing(t *testing.T) {
	t.Parallel()

	s, _ := appliedRow(t, "a.go", "b.go")
	before := storeBytes(t, s)

	got, err := Apply(t.Context(), s, []job.Declaration{spec("b.go")}, config.Jobs{}, nil, nil, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"b.go"}, got[0].Next.Paths.Write, "the dry run returns the row the apply would write")
	require.Len(t, got[0].Next.Releases, 1)
	assert.Equal(t, "a.go", got[0].Next.Releases[0].Path)
	assert.True(t, got[0].Next.Releases[0].Revoked, "the orchestrator dropping a holder's path revokes it")
	assert.Equal(t, before, storeBytes(t, s))
}

// The stream is checked whole before any of it is written: a refusal at the second record
// (MGS3018) leaves the first unwritten too.
func TestApplyRefusalLeavesEveryRowUnchanged(t *testing.T) {
	t.Parallel()

	s, _ := appliedRow(t, "a.go")
	before := storeBytes(t, s)
	fresh := job.Declaration{ID: "x", Paths: job.Paths{Write: []string{"internal/**"}}, Check: forkCheck()}

	_, err := Apply(t.Context(), s, []job.Declaration{spec("a.go", "b.go"), fresh}, config.Jobs{}, nil, nil, false)
	require.ErrorIs(t, err, types.WritePathIsDirectory)
	assert.Equal(t, before, storeBytes(t, s))

	_, err = Apply(t.Context(), s, []job.Declaration{spec("a.go", "internal/**")}, config.Jobs{}, nil, nil, false)
	require.ErrorIs(t, err, types.WritePathIsDirectory, "a path added to a row that exists is held to the fork's rule")
	assert.Equal(t, before, storeBytes(t, s))
}

func TestApplyRefusesStatusAnEndedJobAndAnUnboundedOne(t *testing.T) {
	t.Parallel()

	s, _ := appliedRow(t, "a.go")
	withState := spec("a.go")
	withState.State = job.StatePass
	for name, tc := range map[string]struct {
		rec  job.Declaration
		want string
	}{
		"state":          {rec: withState, want: "which is status"},
		"no write paths": {rec: spec(), want: "`magus job exit w`"},
	} {
		_, err := Apply(t.Context(), s, []job.Declaration{tc.rec}, config.Jobs{}, nil, nil, false)
		require.ErrorContains(t, err, tc.want, name)
	}

	_, err := s.Update(t.Context(), "w", func(u *job.Job) { u.State = job.StateFail })
	require.NoError(t, err)
	_, err = Apply(t.Context(), s, []job.Declaration{spec("a.go")}, config.Jobs{}, nil, nil, false)
	require.ErrorContains(t, err, "w already ended fail")
}

// An integration row that exited red on a file outside its paths took the widening and
// stayed exited, so nobody could take it again; a widened ended row is handed back too.
func TestApplyWideningAnExitedOrEndedRowDeclaresItAgain(t *testing.T) {
	t.Parallel()

	for _, state := range []job.State{job.StateExited, job.StateFail} {
		s, _ := appliedRow(t, "a.go")
		_, err := s.Update(t.Context(), "w", func(u *job.Job) { u.State = state })
		require.NoError(t, err)

		got, err := Apply(t.Context(), s, []job.Declaration{spec("a.go", "b.go")}, config.Jobs{}, nil, nil, false)
		require.NoError(t, err, state)
		assert.Equal(t, []string{"a.go", "b.go"}, got[0].Next.Paths.Write, state)
		rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
		require.NoError(t, err)
		assert.Equal(t, job.StateDeclared, rows[0].State, "%s: the stored row is declared, not only the plan", state)
	}

	s, _ := appliedRow(t, "a.go")
	_, err := s.Update(t.Context(), "w", func(u *job.Job) { u.State = job.StateExited })
	require.NoError(t, err)
	kept, err := Apply(t.Context(), s, []job.Declaration{spec("a.go")}, config.Jobs{}, nil, nil, false)
	require.NoError(t, err)
	assert.Equal(t, job.StateExited, kept[0].Next.State, "an exited row changed without widening stays its holder's")
}

func TestApplyWideningAFileTheClaimsNarrowedDeclaresTheEndedRowAgain(t *testing.T) {
	t.Parallel()

	s, _ := appliedRow(t, "pkg/*.go")
	_, err := s.MutateSeeing(t.Context(), "w", job.AsNarrowing, func(cur *job.Job, _ bool, now int64, _ []job.Job) error {
		cur.Paths.Write = append(cur.Paths.Write, "pkg/a.go#Run")
		recordNarrowing(cur, "pkg/a.go", "", now, "digest")
		return nil
	})
	require.NoError(t, err)
	_, err = s.Update(t.Context(), "w", func(u *job.Job) { u.State = job.StateExited })
	require.NoError(t, err)
	held, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.True(t, job.Narrowed(held[0], "pkg/a.go"), "%+v", held[0].Releases)

	got, err := Apply(t.Context(), s, []job.Declaration{spec("pkg/*.go", "pkg/a.go")}, config.Jobs{}, nil, nil, false)
	require.NoError(t, err)
	assert.Equal(t, job.StateDeclared, got[0].Next.State, "naming the narrowed file whole declares the row again")
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, job.StateDeclared, rows[0].State)
}

// A new id is a fork: declared, with this checkout's checkpoint when the record names none.
func TestApplyCreatesANewJob(t *testing.T) {
	t.Parallel()

	s := NewStore(tempLocation(t, loadableRoot(t)))
	rec := job.Declaration{ID: "fresh", Paths: job.Paths{Write: []string{"internal/job/store.go"}}, Check: forkCheck()}
	got, err := Apply(t.Context(), s, []job.Declaration{rec}, config.Jobs{}, nil, func() string { return "rev-1" }, false)
	require.NoError(t, err)
	require.True(t, got[0].Created)
	assert.Equal(t, stamped(job.Job{
		ID:         "fresh",
		Checkpoint: "rev-1",
		Paths:      job.Paths{Write: []string{"internal/job/store.go"}},
		Check:      forkCheck(),
		Validation: CheckCommand(checkIn(t, forkCheck())),
		State:      job.StateDeclared,
		WriteProof: got[0].Next.WriteProof, // what the fork could prove is the plan's, not this record's
		Validated:  got[0].Next.Validated,
	}, got[0].Next), got[0].Next)
	assert.NotZero(t, got[0].Next.Validated, "a written record is stamped validated")
}

func TestApplyGradesEveryPostconditionCheckItAdds(t *testing.T) {
	t.Parallel()

	s, rec := needsApprovalGrader(t)
	lint := types.LeaseCheck{Target: "lint", Project: "."}
	bench := types.LeaseCheck{Target: "bench", Project: "."}
	_, err := ForkMerge(t.Context(), s, "w", func(u *job.Job) { u.Paths.Write, u.Check = []string{"pkg/b.go"}, fixtureCheck(lint) }, config.Jobs{}, nil)
	require.NoError(t, err)
	graded := len(rec.graded)
	before := storeBytes(t, s)

	paid := job.Declaration{ID: "w", Paths: job.Paths{Write: []string{"pkg/b.go"}}, Check: fixtureCheck(lint), Postconditions: []job.Postcondition{
		{ID: "paid", Kind: job.PostconditionKindCheck, Expect: job.ExpectPassed, Check: fixtureCheck(bench)},
	}}
	for _, dryRun := range []bool{true, false} {
		_, err = Apply(t.Context(), s, []job.Declaration{paid}, config.Jobs{}, nil, nil, dryRun)
		require.ErrorContains(t, err, "w's postcondition paid's check `magus run bench .` is a target that needs approval", "dry run %v", dryRun)
		assert.Equal(t, before, storeBytes(t, s), "a refused apply writes nothing, dry run %v", dryRun)
	}

	_, err = ForkMerge(t.Context(), s, "w", func(u *job.Job) {
		u.Postconditions = append(u.Postconditions, job.Postcondition{ID: "paid", Kind: job.PostconditionKindCheck, Expect: job.ExpectPassed, Check: fixtureCheck(bench)})
	}, config.Jobs{}, nil)
	require.ErrorContains(t, err, "w's postcondition paid's check", "a merge that adds a postcondition check is graded too")

	rec.graded = rec.graded[:graded]
	again := paid
	again.Postconditions = []job.Postcondition{{ID: "again", Kind: job.PostconditionKindCheck, Expect: job.ExpectPassed, Check: fixtureCheck(lint), Accept: []job.Basis{job.BasisWitnessed}}}
	_, err = Apply(t.Context(), s, []job.Declaration{again}, config.Jobs{}, nil, nil, false)
	require.NoError(t, err)
	assert.Len(t, rec.graded, graded, "a postcondition naming a check the row already holds is not graded again")
}

// Every door that forks by merge pins the rows it read for the guard's grading, creating a
// row or updating one, so grading a check never sweeps the store a second time.
func TestForkDoorsGradeAgainstTheRowsTheyRead(t *testing.T) {
	t.Parallel()

	var pinned [][]string
	loc := tempLocation(t, testRoot(t).Root())
	loc.Grader = func(ctx context.Context, _ string, row job.Job) CheckVerdict {
		snap, ok := SnapshotFromContext(ctx)
		if !assert.True(t, ok, "%s was graded with no rows pinned", row.ID) {
			return CheckVerdict{}
		}
		ids := make([]string, len(snap.Rows))
		for i, r := range snap.Rows {
			ids[i] = r.ID
		}
		pinned = append(pinned, ids)
		return CheckVerdict{}
	}
	s := NewStore(loc)
	lint := &types.LeaseCheck{Target: "lint", Project: "."}

	_, err := ForkMerge(t.Context(), s, "a", func(u *job.Job) { u.Paths.Write, u.Check = []string{"pkg/a.go"}, forkCheck() }, config.Jobs{}, nil)
	require.NoError(t, err)
	_, err = Apply(t.Context(), s, []job.Declaration{{ID: "b", Paths: job.Paths{Write: []string{"pkg/b.go"}}, Check: forkCheck()}}, config.Jobs{}, nil, nil, false)
	require.NoError(t, err)
	_, err = ForkMerge(t.Context(), s, "a", func(u *job.Job) { u.Check = fixtureCheck(*lint) }, config.Jobs{}, nil)
	require.NoError(t, err)
	_, err = Apply(t.Context(), s, []job.Declaration{{ID: "b", Paths: job.Paths{Write: []string{"pkg/b.go"}}, Check: fixtureCheck(*lint)}}, config.Jobs{}, nil, nil, false)
	require.NoError(t, err)

	assert.Equal(t, [][]string{{}, {"a"}, {"a", "b"}, {"a", "b"}}, pinned)
}

// leaseRewritesSuite pins what a run reports of its rewrites under a lease.
type leaseRewritesSuite struct {
	suite.Suite
}

func TestLeaseRewrites(t *testing.T) { suite.Run(t, new(leaseRewritesSuite)) }

func (s *leaseRewritesSuite) TestDisabledVersionControlIsAnErrorNotAPanic() {
	_, loc := appliedRow(s.T(), "a.go")
	s.T().Setenv("MAGUS_VCS_ENABLED", "false")
	ctx, err := job.WithLease(s.T().Context(), "w")
	s.Require().NoError(err)

	s.NotPanics(func() {
		lease, paths, err := LeaseRewrites(ctx, loc, "gen", nil)

		s.Equal("w", lease)
		s.Empty(paths)
		s.Require().Error(err)
		s.ErrorContains(err, "version control is disabled")
	})
}

// reapplySuite applies a declaration over a row an exit already touched.
type reapplySuite struct {
	suite.Suite
}

func TestReapply(t *testing.T) { suite.Run(t, new(reapplySuite)) }

// exitApplied files a result for appliedRow's job, whose check is `test .`.
func (s *reapplySuite) exitApplied(loc Location) job.Job {
	s.T().Helper()
	result := passingResult()
	result.Job, result.ChangedPaths = "w", []string{"a.go"}
	resolve := func(_ context.Context, ref string) (job.CapturedRun, error) {
		return job.CapturedRun{Found: true, Ref: ref, Target: "test", Project: ".", TimestampMs: 9_999_999_999_999}, nil
	}
	exited, err := Exit(s.T().Context(), boundStore(loc, "w"), "w", &result, resolve)
	s.Require().NoError(err)
	return exited
}

func (s *reapplySuite) TestWideningAppliedWhileRunningSurvivesExitAndRetake() {
	store, loc := appliedRow(s.T(), "a.go", "b.go")
	applied, err := Apply(s.T().Context(), store, []job.Declaration{spec("a.go", "b.go", "c.go")}, config.Jobs{}, nil, nil, false)
	s.Require().NoError(err)
	s.Require().Equal([]string{"a.go", "b.go", "c.go"}, applied[0].Next.Paths.Write)

	exited := s.exitApplied(loc)
	s.Equal([]string{"a.go", "b.go", "c.go"}, exited.Paths.Write)

	retaken, err := NewStore(loc).Exec(s.T().Context(), "w")
	s.Require().NoError(err)
	want := exited
	want.State, want.PostconditionAttempts = job.StateRunning, nil
	want.Registered, want.Updated = retaken.Registered, retaken.Updated
	s.Equal(want, retaken)
}

func (s *reapplySuite) TestApplyAfterExitWritesEveryPathAndHandsTheRowBack() {
	store, loc := appliedRow(s.T(), "a.go")
	want := s.exitApplied(loc)
	want.Paths.Write, want.State, want.Widenings, want.PostconditionAttempts = []string{"a.go", "b.go"}, job.StateDeclared, 1, nil

	applied, err := Apply(s.T().Context(), store, []job.Declaration{spec("a.go", "b.go")}, config.Jobs{}, nil, nil, false)
	s.Require().NoError(err)

	next := applied[0].Next
	want.Validated, want.WriteProof = next.Validated, next.WriteProof
	want.Registered, want.Updated = next.Registered, next.Updated
	s.Equal(want, next)
}

// narrowedAt plants w as an exit that cut b.go used to leave it.
func (s *reapplySuite) narrowedAt(state job.State) *Store {
	store := NewStore(tempLocation(s.T(), loadableRepository(s.T())))
	plant(s.T(), store, job.Job{
		ID: "w", Agent: job.Instructed("postcondition"), Paths: job.Paths{Write: []string{"a.go"}}, Check: forkCheck(), State: state, Updated: time.Now().Unix(),
		Releases: []job.Release{{Path: "b.go", Digest: job.DigestAbsent, ReleasedAt: 1}},
	})
	rows, err := store.List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.Require().NoError(err)
	s.Require().Len(rows[0].Releases, 1)
	return store
}

func (s *reapplySuite) TestReapplyRestoresAPathAnExitCutFromAnExitedRow() {
	s.reappliedIs(job.StateExited, job.StateDeclared)
}

func (s *reapplySuite) TestReapplyRestoresAPathAnExitCutFromARunningRow() {
	s.reappliedIs(job.StateRunning, job.StateRunning)
}

func (s *reapplySuite) reappliedIs(from, to job.State) {
	s.T().Helper()
	store := s.narrowedAt(from)
	rows, err := store.List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.Require().NoError(err)
	want := rows[0]
	want.Paths.Write, want.State, want.Widenings = []string{"a.go", "b.go"}, to, 1

	applied, err := Apply(s.T().Context(), store, []job.Declaration{spec("a.go", "b.go")}, config.Jobs{}, nil, nil, false)

	s.Require().NoError(err)
	next := applied[0].Next
	s.Empty(next.Releases)
	want.Releases, want.Generation = next.Releases, next.Generation
	want.Validation, want.Validated, want.WriteProof = next.Validation, next.Validated, next.WriteProof
	s.GreaterOrEqual(next.Updated, want.Updated)
	want.Updated = next.Updated
	s.Equal(want, next)
}

func (s *appliedChangeLinesSuite) TestIntegratesIsAReportedSpecChange() {
	prev := job.Job{ID: "integration"}
	next := prev.Clone()
	next.Integrates = []string{"worker"}
	changed, err := job.SpecChanges(prev, next, leaseChecks{})
	s.Require().NoError(err)
	a := Applied{Prev: prev, Next: next, Changed: changed}
	s.Equal([]string{"integrates"}, a.Changed)
	s.Equal([]string{"integrates +worker"}, a.ChangeLines())
}

func (s *appliedChangeLinesSuite) TestSoftPathsIsAReportedSpecChange() {
	prev := job.Job{ID: "integration", Paths: job.Paths{Soft: []string{"old.go"}}}
	next := prev.Clone()
	next.Paths.Soft = []string{"new.go"}
	changed, err := job.SpecChanges(prev, next, leaseChecks{})
	s.Require().NoError(err)
	a := Applied{Prev: prev, Next: next, Changed: changed}
	s.Equal([]string{"paths.soft"}, a.Changed)
	s.Equal([]string{"paths.soft +new.go -old.go"}, a.ChangeLines())
}

// resolveSymbolPostconditionsNarrowsSuite pins the claims derived on a file that a row
// holds whole by a literal entry, which the fork then narrows.
type resolveSymbolPostconditionsNarrowsSuite struct {
	suite.Suite
	read SymbolReader
}

func TestResolveSymbolPostconditionsNarrows(t *testing.T) {
	suite.Run(t, new(resolveSymbolPostconditionsNarrowsSuite))
}

func (s *resolveSymbolPostconditionsNarrowsSuite) SetupTest() {
	s.read = symbolReader(map[string]SymbolFact{
		"A": {DefinedIn: []string{"run.go"}, Signature: "func A(ctx int)"},
	})
}

func (s *resolveSymbolPostconditionsNarrowsSuite) resolve(paths ...string) []string {
	row := job.Job{ID: "j", Paths: job.Paths{Write: paths}, Postconditions: []job.Postcondition{
		{ID: "moved", Kind: job.PostconditionKindSymbol, Expect: job.ExpectChanged, Symbols: []string{"A"}},
	}}
	_, claims, err := resolveSymbolPostconditions(s.T().Context(), row, s.read)
	s.Require().NoError(err)
	return claims
}

func (s *resolveSymbolPostconditionsNarrowsSuite) TestALiteralWholeFileEntryYieldsTheDeclarationClaim() {
	s.Equal([]string{"run.go#func A"}, s.resolve("run.go"))
	s.Equal([]string{"run.go#func A"}, s.resolve("./run.go"), "a leading ./ names the same file")
}

func (s *resolveSymbolPostconditionsNarrowsSuite) TestAClaimAlreadyHeldIsNotDerivedAgain() {
	s.Empty(s.resolve("run.go", "run.go#func A"))
}

func (s *resolveSymbolPostconditionsNarrowsSuite) TestAPatternEntryYieldsNoClaim() {
	s.Empty(s.resolve("*.go"))
	s.Empty(s.resolve("**/*.go"))
}

func (s *resolveSymbolPostconditionsNarrowsSuite) TestAnEntryThatIsNotTheFileItselfYieldsNoClaim() {
	s.Empty(s.resolve("."))
}

func (s *resolveSymbolPostconditionsNarrowsSuite) TestWithoutIndexEvidenceTheFileStaysWhole() {
	s.read = symbolReader(map[string]SymbolFact{})
	s.Empty(s.resolve("run.go"), "a symbol the index cannot read claims nothing")
	s.read = nil
	s.Empty(s.resolve("run.go"), "a door with no symbol graph claims nothing")
}

func (s *resolveSymbolPostconditionsNarrowsSuite) TestAForkNarrowsTheWholeHoldToTheClaim() {
	root := testkit.NewRepository(s.T(), map[string]string{".gitattributes": "*.go diff=golang\n", "run.go": claimGo}).Root()
	store := NewStore(tempLocation(s.T(), root))
	postconditions := []job.Postcondition{{ID: "moved", Kind: job.PostconditionKindSymbol, Symbols: []string{"A"}}}

	stored, err := ForkMerge(s.T().Context(), store, "wave/job", func(u *job.Job) {
		u.Check, u.State, u.Paths.Write, u.Postconditions = forkCheck(), job.StateDeclared, []string{"run.go"}, postconditions
	}, config.Jobs{}, s.read)
	s.Require().NoError(err)
	s.Equal([]string{"run.go", "run.go#func A"}, stored.Paths.Write)

	narrowed, added, err := NarrowHold(s.T().Context(), store, stored.ID, "run.go", []string{"func A"}, "")
	s.Require().NoError(err)
	s.Empty(added, "the claim is already held, so the hold only records that it was narrowed")
	s.True(job.Narrowed(narrowed, "run.go"))
}

type applyDroppedPostconditionsSuite struct {
	suite.Suite
	store *Store
}

func TestApplyDroppedPostconditions(t *testing.T) { suite.Run(t, new(applyDroppedPostconditionsSuite)) }

func (s *applyDroppedPostconditionsSuite) SetupTest() {
	s.store, _ = validateWorkspace(s.T())
	_, err := Apply(s.T().Context(), s.store, []job.Declaration{s.record(
		[]string{"notes/a.txt", "notes/b.txt"}, "keep-a", "keep-b")}, config.Jobs{}, nil, nil, false)
	s.Require().NoError(err)
}

func (s *applyDroppedPostconditionsSuite) record(paths []string, postconditions ...string) job.Declaration {
	rec := job.Declaration{ID: "w", Paths: job.Paths{Write: paths}, Check: forkCheck()}
	for _, id := range postconditions {
		rec.Postconditions = append(rec.Postconditions, job.Postcondition{ID: id, Kind: job.PostconditionKindPaths, Paths: []string{"notes/a.txt"}})
	}
	return rec
}

func (s *applyDroppedPostconditionsSuite) apply(rec job.Declaration) error {
	_, err := Apply(s.T().Context(), s.store, []job.Declaration{rec}, config.Jobs{}, nil, nil, true)
	return err
}

func (s *applyDroppedPostconditionsSuite) TestANarrowingThatDropsPostconditionsIsRefused() {
	err := s.apply(s.record([]string{"notes/a.txt"}))

	s.Require().ErrorIs(err, types.JobRecordInvalid)
}

func (s *applyDroppedPostconditionsSuite) TestTheRefusalNamesEachDroppedPostcondition() {
	err := s.apply(s.record([]string{"notes/a.txt"}))

	s.Require().Error(err)
	s.Contains(err.Error(), `drops its postcondition "keep-a"`)
	s.Contains(err.Error(), `drops its postcondition "keep-b"`)
}

func (s *applyDroppedPostconditionsSuite) TestDroppingPostconditionsWithoutReleasingAPathIsKept() {
	s.Require().NoError(s.apply(s.record([]string{"notes/a.txt", "notes/b.txt"}, "keep-a")))
}

func (s *applyDroppedPostconditionsSuite) TestNarrowingWithThePostconditionsKeptIsAccepted() {
	s.Require().NoError(s.apply(s.record([]string{"notes/a.txt"}, "keep-a", "keep-b")))
}

type derivedNoticeSuite struct {
	suite.Suite
}

func TestDerivedNotice(t *testing.T) { suite.Run(t, new(derivedNoticeSuite)) }

func (s *derivedNoticeSuite) TestALintPostconditionReadsTheWrittenFiles() {
	got := derivedNotice(types.Postcondition{Postcondition: job.Postcondition{ID: "lint"}, Check: types.LeaseCheck{Target: "lint", Project: ".", Args: []string{"a.go", "b.go"}}}, "next")

	s.Equal(`added the postcondition "lint": the lint target of . reads 2 written file(s) (a.go b.go) and no check or postcondition runs it`, got)
}

func (s *derivedNoticeSuite) TestATestPostconditionTestsItsOperands() {
	got := derivedNotice(types.Postcondition{Postcondition: job.Postcondition{ID: "go-go-test-libs-kit"}, Check: types.LeaseCheck{Target: "go::go-test", Project: "libs/kit", Args: []string{"./session"}}}, "next")

	s.Equal(`added the postcondition "go-go-test-libs-kit": go::go-test tests 1 operand(s) of libs/kit (./session)`+
		` and no check or postcondition runs it over them unnarrowed`, got)
}

func (s *derivedNoticeSuite) TestATestPostconditionWithNoOperandsTestsTheWholeProject() {
	got := derivedNotice(types.Postcondition{Postcondition: job.Postcondition{ID: "go-go-test"}, Check: types.LeaseCheck{Target: "go::go-test", Project: "."}}, "next")

	s.Equal(`added the postcondition "go-go-test": go::go-test tests the whole of ., which owns a written file,`+
		` and no check or postcondition runs it unnarrowed`, got)
}

func (s *derivedNoticeSuite) TestALongListShowsFiveAndSaysHowManyAreNotShown() {
	args := make([]string, 468)
	for i := range args {
		args[i] = fmt.Sprintf("f%03d.go", i)
	}

	got := derivedNotice(types.Postcondition{Postcondition: job.Postcondition{ID: "lint"}, Check: types.LeaseCheck{Target: "lint", Project: ".", Args: args}}, "describe job x -o json")

	s.Less(len(got), 400)
	s.Contains(got, "reads 468 written file(s) (f000.go f001.go f002.go f003.go f004.go)")
	s.NotContains(got, "f005.go")
	s.Contains(got, "\n  463 more not shown\n  next: describe job x -o json")
}

func (s *derivedNoticeSuite) TestAListOfTwelveStaysWhole() {
	args := make([]string, 12)
	for i := range args {
		args[i] = fmt.Sprintf("f%d.go", i)
	}

	got := derivedNotice(types.Postcondition{Postcondition: job.Postcondition{ID: "lint"}, Check: types.LeaseCheck{Target: "lint", Project: ".", Args: args}}, "next")

	s.Contains(got, "f11.go")
	s.NotContains(got, "not shown")
}

const targetMagusfile = `import "magus";

magus\project({
    "name": "demo",
    "targets": {
        "lint": {"timeout": "5m"},
        "docs": {"timeout": "5m"},
    },
});

export fun lint(ctx: magus\Context, args: [str]) > void {
}
`

const (
	targetKey      = "magusfile.buzz#project.targets.lint"
	targetFunClaim = "magusfile.buzz#fun lint"
)

// TargetClaimSuite pins the claim a fork or a claim record derives on the function a
// claimed target runs.
type TargetClaimSuite struct {
	suite.Suite
	root  string
	store *Store
}

func TestTargetClaimSuite(t *testing.T) { suite.Run(t, new(TargetClaimSuite)) }

func (s *TargetClaimSuite) SetupTest() {
	s.root = testkit.NewRepository(s.T(), map[string]string{".gitattributes": "*.buzz diff=buzz\n", "magusfile.buzz": targetMagusfile}).Root()
	s.store = NewStore(tempLocation(s.T(), s.root))
}

func (s *TargetClaimSuite) fork(paths ...string) ([]string, []string) {
	merged, notices, err := resolveMerge(s.T().Context(), s.store, nil, "w", func(u *job.Job) {
		u.Paths.Write, u.Check = paths, forkCheck()
	}, nil)
	s.Require().NoError(err)
	var row job.Job
	merged(&row)
	return row.Paths.Write, notices
}

func (s *TargetClaimSuite) TestAForkClaimsTheFunctionTheTargetRunsAndSaysSo() {
	paths, notices := s.fork(targetKey)

	s.Equal([]string{targetKey, targetFunClaim}, paths)
	s.Equal([]string{"job: w: added the claim `" + targetFunClaim + "` beside `" + targetKey +
		"`: a target's settings and the function it runs change together"}, notices)
}

func (s *TargetClaimSuite) TestATargetWithNoFunctionOfItsNameDerivesNothing() {
	paths, notices := s.fork("magusfile.buzz#project.targets.docs")

	s.Equal([]string{"magusfile.buzz#project.targets.docs"}, paths)
	s.Empty(notices)
}

func (s *TargetClaimSuite) TestAFunctionClaimAlreadyHeldIsNotDerivedAgain() {
	for _, held := range []string{targetFunClaim, "magusfile.buzz#lint"} {
		paths, notices := s.fork(targetKey, held)

		s.Equal([]string{targetKey, held}, paths)
		s.Empty(notices)
	}
}

func (s *TargetClaimSuite) TestReapPassesAnEditToTheFunctionBody() {
	paths, _ := s.fork(targetKey)
	driver, _, err := claimDrivers(s.T().Context(), s.root, []string{"magusfile.buzz"})
	s.Require().NoError(err)
	edited := strings.Replace(targetMagusfile, "> void {\n}", "> void {\n    ctx.log(\"x\");\n}", 1)
	regions, err := driver.RegionsBetween(s.T().Context(), s.root, "magusfile.buzz", []byte(targetMagusfile), []byte(edited))
	s.Require().NoError(err)
	s.Require().NotEmpty(regions)

	grade := func(write []string) []string {
		row := job.Job{ID: "w", Paths: job.Paths{Write: write}}
		return claimViolations(row, Observed{RegionsKnown: true, Regions: regions}, unclaimedFootprint(row, regions))
	}
	s.NotEmpty(grade([]string{targetKey}), "the edit is outside the settings key")
	s.Empty(grade(paths))
}

func (s *TargetClaimSuite) TestAClaimRecordBringsTheFunctionOnTheSameProof() {
	reqs, err := expandCallerClaims(s.T().Context(), s.store, s.root, job.Job{ID: "w"},
		[]job.ClaimRequest{{Path: targetKey, Because: "output:.:generate"}}, ClaimEnv{})

	s.Require().NoError(err)
	s.Equal([]job.ClaimRequest{
		{Path: targetKey, Because: "output:.:generate"},
		{Path: targetFunClaim, Because: "output:.:generate"},
	}, reqs)
}
