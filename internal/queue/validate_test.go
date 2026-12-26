package queue

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/internal/sys/mem"
	magustypes "github.com/egladman/magus/types"
)

func newPlan(groups ...[]types.Change) types.Plan {
	return types.Plan{Schema: types.SchemaPlan, Base: "main", BaseCommit: base, CommitDate: when, Depth: 3, Partitions: groups}
}

// everyUnit is what the magus workspace answers, which the client package's tests pin.
var everyUnit = []string{"--all"}

// validating wires a Validator to d, answering each change's fetch.
func validating(t *testing.T, d doubles, plan types.Plan) (*Validator, validationOut) {
	t.Helper()
	d.noCheckouts()
	for _, g := range plan.Partitions {
		for _, c := range g {
			d.vcs.EXPECT().FetchCommit(mock.Anything, clone.Root, clone.Remote, c.Head).Return(nil).Maybe()
		}
	}
	d.facts.EXPECT().AllUnits(mock.Anything).Return(everyUnit, nil).Maybe()
	path := t.TempDir()
	out := newStream(t, path, "verdicts.jsonl")
	v, err := NewValidator(d.vcs, clone, d.gate, out, d.facts, t.TempDir())
	require.NoError(t, err)
	return v, validationOut{out, &VerdictDir{Path: path}}
}

// validationOut is the stream a validation writes and the directory apply reads it from.
type validationOut struct {
	*VerdictStream
	*VerdictDir
}

// gated records the gate runs as "id@commit", id naming the change whose candidate was
// gated, or "base" for the commit a red candidate was built onto, and the units each
// run was handed.
type gated struct {
	mu    sync.Mutex
	runs  []string
	units map[string][]string
	all   []string // the ids gated on every unit
}

func (g *gated) count(id string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, r := range g.runs {
		if strings.HasPrefix(r, id+"@") {
			n++
		}
	}
	return n
}

func (g *gated) gatedUnits(run string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.units[run]
}

// gates answers every gate run with result for what it gated: a change's id, or "base".
func (d doubles) gates(result func(id string) types.GateResult) *gated {
	g := &gated{units: map[string][]string{}}
	d.gate.EXPECT().Validate(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, cand types.Candidate, units []string) (types.GateResult, error) {
			id := cmp.Or(cand.Change, "base")
			run := fmt.Sprintf("%s@%s", id, cand.Commit)
			g.mu.Lock()
			g.runs = append(g.runs, run)
			g.units[run] = units
			if cand.AllUnits {
				g.all = append(g.all, id)
			}
			g.mu.Unlock()
			return result(id), nil
		}).Maybe()
	return g
}

func allGreen(string) types.GateResult { return types.GateResult{Green: true} }

func failingGates(ids ...string) func(string) types.GateResult {
	return func(id string) types.GateResult {
		if slices.Contains(ids, id) {
			return types.GateResult{Summary: "the gate exited 1"}
		}
		return types.GateResult{Green: true}
	}
}

func recorded(t *testing.T, out validationOut) map[string]types.Verdict {
	t.Helper()
	got := map[string]types.Verdict{}
	for _, v := range out.Verdicts() {
		got[v.Change.ID] = v
	}
	return got
}

// recordedAs is want with what every recorded verdict carries beyond the decision: the
// plan's base commit, the record's schema stamp and the gate's measured wall time. A
// want naming no result takes the recorded one.
func recordedAs(want, got types.Verdict) types.Verdict {
	want.BaseCommit, want.Schema, want.DurationMS = base, got.Schema, got.DurationMS
	want.Result = cmp.Or(want.Result, got.Result)
	return want
}

func TestNewValidatorRefusesAMissingPart(t *testing.T) {
	d := newDoubles(t)
	dir := NewVerdictStream(&bytes.Buffer{})
	for name, tc := range map[string]struct {
		build func() (*Validator, error)
		want  string
	}{
		"vcs":      {func() (*Validator, error) { return NewValidator(nil, clone, d.gate, dir, d.facts, "/s") }, "validator needs a VCS, a gate, a verdict stream and build facts"},
		"gate":     {func() (*Validator, error) { return NewValidator(d.vcs, clone, nil, dir, d.facts, "/s") }, "validator needs a VCS, a gate, a verdict stream and build facts"},
		"dir":      {func() (*Validator, error) { return NewValidator(d.vcs, clone, d.gate, nil, d.facts, "/s") }, "validator needs a VCS, a gate, a verdict stream and build facts"},
		"facts":    {func() (*Validator, error) { return NewValidator(d.vcs, clone, d.gate, dir, nil, "/s") }, "validator needs a VCS, a gate, a verdict stream and build facts"},
		"clone":    {func() (*Validator, error) { return NewValidator(d.vcs, Clone{}, d.gate, dir, d.facts, "/s") }, "clone needs a root and a remote"},
		"relative": {func() (*Validator, error) { return NewValidator(d.vcs, clone, d.gate, dir, d.facts, "scratch") }, `scratch directory "scratch" is not absolute`},
	} {
		_, err := tc.build()
		require.EqualError(t, err, tc.want, name)
	}
}

func TestValidatorReportsHostPressureBeforeTheGateReturns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	log := slog.New(slog.NewTextHandler(&stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	gateStarted, reported, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	d := newDoubles(t)
	d.builds(building{touched: []string{"a/x.go"}})
	d.gates(func(id string) types.GateResult {
		close(gateStarted)
		select {
		case <-ctx.Done():
			t.Error("the gate received no pressure warning")
		case <-reported:
			assert.Contains(t, stderr.String(), "level=WARN")
			assert.Contains(t, stderr.String(), "available_bytes=10 total_bytes=100 swap_used_bytes=7 swap_growth_bytes=5")
		}
		return allGreen(id)
	})
	watch := func(ctx context.Context, report func(mem.Reading)) {
		defer close(stopped)
		select {
		case <-ctx.Done():
			return
		case <-gateStarted:
		}
		report(mem.Reading{AvailableBytes: 10, TotalBytes: 100, SwapUsedBytes: 7, SwapGrowthBytes: 5})
		close(reported)
		<-ctx.Done()
	}
	plan := newPlan([]types.Change{change("1", "a")})
	v, dir := validating(t, d, plan)
	require.NoError(t, v.runPlan(ctx, plan, log, watch))
	select {
	case <-stopped:
	default:
		t.Fatal("the memory watcher outlived validation")
	}
	stream, err := readStream(filepath.Join(dir.Path, "verdicts.jsonl"))
	require.NoError(t, err)
	require.Len(t, stream.verdicts, 1)
	assert.Equal(t, types.DecisionMerge, stream.verdicts[0].Decision)
	assert.Equal(t, &types.VerdictEnd{BaseCommit: base, Count: 1}, stream.end)
}

func TestValidatorSkipsTheMemoryWatcherAtDefaultVerbosity(t *testing.T) {
	plan := newPlan()
	v, _ := validating(t, newDoubles(t), plan)
	watch := func(context.Context, func(mem.Reading)) { t.Error("default logging started the memory watcher") }
	require.NoError(t, v.runPlan(t.Context(), plan, slog.New(slog.DiscardHandler), watch))
}

// Candidates build onto each other, base+1, base+1+2, base+1+2+3, and gate side by side.
func TestSpeculativeCandidatesStackOntoEachOther(t *testing.T) {
	d := newDoubles(t)
	one, two, three := change("1", "a"), change("2", "a"), change("3", "a")
	d.builds(building{touched: []string{"a/x.go"}})
	g := d.gates(allGreen)
	v, dir := validating(t, d, newPlan([]types.Change{one, two, three}))
	require.NoError(t, v.Run(t.Context(), newPlan([]types.Change{one, two, three})))

	c1 := candidateID(base, one.Head)
	c2 := candidateID(c1, two.Head)
	c3 := candidateID(c2, three.Head)
	got := recorded(t, dir)
	for id, want := range map[string]types.Verdict{
		"1": {Change: one, After: "", Onto: base, CandidateCommit: c1, Depth: 1},
		"2": {Change: two, After: "1", Onto: c1, CandidateCommit: c2, Depth: 2},
		"3": {Change: three, After: "2", Onto: c2, CandidateCommit: c3, Depth: 3},
	} {
		v := got[id]
		want.Decision, want.BaseCommit, want.Method = types.DecisionMerge, base, want.Change.Method
		want.Schema, want.DurationMS, want.Result = v.Schema, v.DurationMS, types.ResultPassed // stamped on record and measured by the gate
		assert.Equal(t, want, v, id)
	}
	assert.ElementsMatch(t, []string{"1@" + c1, "2@" + c2, "3@" + c3}, g.runs, "a green candidate costs no gate of its base")
	assert.Equal(t, []string{"a"}, g.gatedUnits("3@"+c3), "a gate runs its change's affected set")
}

// Every head is in the store before the first hook runs: git fetches no object the store
// already holds, so a head fetched after one candidate's hook wrote there could be the
// hook's object.
func TestEveryHeadIsFetchedBeforeAnyHookRuns(t *testing.T) {
	d := newDoubles(t)
	changes := []types.Change{change("1", "gen"), change("2", "gen"), change("3", "gen")}
	var events trail
	for _, c := range changes {
		d.vcs.EXPECT().FetchCommit(mock.Anything, clone.Root, clone.Remote, c.Head).RunAndReturn(func(context.Context, string, string, string) error {
			events.add("fetch " + c.ID)
			return nil
		}).Once()
	}
	touched := []string{"gen/x.go"}
	d.builds(building{touched: touched})
	d.facts.EXPECT().Classify(mock.Anything, touched).Return(map[string]types.Writes{"gen/x.go": {Output: true}}, nil)
	d.vcs.EXPECT().DirtyFiles(mock.Anything, mock.Anything, []string(nil)).Return(nil, nil)
	d.gate.EXPECT().Validate(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, cand types.Candidate, _ []string) (types.GateResult, error) {
			events.add("gate " + cand.Change)
			return types.GateResult{Green: true}, nil
		})
	plan := newPlan(changes)
	v, _ := validating(t, d, plan)
	v.Regenerate = func(_ context.Context, r types.Regeneration) error {
		events.add("regenerate " + r.Change.ID)
		return nil
	}
	require.NoError(t, v.Run(t.Context(), plan))

	got := events.entries()
	require.Len(t, got, 9)
	assert.Equal(t, []string{"fetch 1", "fetch 2", "fetch 3"}, got[:3])
}

// A candidate auto-resolution settled is gated like any other, and its verdict names
// what was settled: the reason of a merge, and a line of a kick-back's report.
func TestAVerdictNamesWhatAutoResolutionSettled(t *testing.T) {
	for name, red := range map[string]bool{"green": false, "red": true} {
		t.Run(name, func(t *testing.T) {
			d := newDoubles(t)
			one := change("1", "a")
			d.builds(building{touched: []string{"CHANGELOG.md"}, files: map[string]string{"CHANGELOG.md": "<<<<<<< markers\n"},
				conflicts: map[string][]magustypes.Conflict{one.Head: {{Path: "CHANGELOG.md", Kind: magustypes.ConflictKindContent}}}})
			d.facts.EXPECT().Classify(mock.Anything, []string{"CHANGELOG.md"}).Return(genOutput, nil)
			d.sides(base, one.Head, "CHANGELOG.md", "a\nz\n", "a\np\nz\n", "a\nq\nz\n")
			d.allows("CHANGELOG.md", "a\nz\n", "a\np\nq\nz\n", chVerdict, true)
			d.vcs.EXPECT().MarkResolved(mock.Anything, mock.Anything, []string{"CHANGELOG.md"}).Return(nil)
			result := allGreen
			if red {
				result = failingGates("1")
			}
			g := d.gates(result)
			plan := newPlan([]types.Change{one})
			v, dir := validating(t, d, plan)
			var events bytes.Buffer
			v.Events = NewEvents(&events)
			require.NoError(t, v.Run(t.Context(), plan))

			cand := candidateID(base, one.Head)
			assert.Equal(t, 1, g.count("1"), "a resolution never skips the gate")
			assert.Contains(t, events.String(), fmt.Sprintf("\"kind\":\"resolved\",\"change\":\"1\",\"reason\":%s,\"commit\":\"%s\"", jsonString(t, chNote), cand))
			got := recorded(t, dir)["1"]
			want := types.Verdict{Change: one, Onto: base, CandidateCommit: cand, Method: one.Method, Depth: 1}
			if !red {
				want.Decision, want.Reason = types.DecisionMerge, chNote
			} else {
				want.Decision, want.Code, want.Reason = types.DecisionKick, types.CodeKickRed, "the gate exited 1"
				want.Report = fmt.Sprintf("The merge queue built this change at `%s` onto `main` at `%s`, and the gate exited 1.\n\nBuilding the candidate %s; the gate ran on that merge.\n", short(one.Head), short(base), chNote)
			}
			assert.Equal(t, recordedAs(want, got), got)
		})
	}
}

// A red candidate on a green base is its change's own (everything beneath it validated),
// and what was built onto it is built again onto what did validate.
func TestARedCandidateIsKickedAndWhatWasBuiltOnItIsRebuilt(t *testing.T) {
	d := newDoubles(t)
	one, two, three := change("1", "a"), change("2", "a"), change("3", "a")
	d.builds(building{touched: []string{"a/x.go"}})
	g := d.gates(failingGates("2"))
	plan := newPlan([]types.Change{one, two, three})
	v, dir := validating(t, d, plan)
	require.NoError(t, v.Run(t.Context(), plan))
	c1 := candidateID(base, one.Head)
	assert.Equal(t, 1, g.count("base"))
	assert.Equal(t, []string{"a"}, g.gatedUnits("base@"+c1), "the base is gated on the red change's units, onto what it was built onto")

	got := recorded(t, dir)
	assert.Equal(t, recordedAs(types.Verdict{
		Change: one, Onto: base, CandidateCommit: c1, Method: one.Method, Depth: got["1"].Depth,
		Decision: types.DecisionMerge, Result: types.ResultPassed,
	}, got["1"]), got["1"])
	// What failed on which commits.
	assert.Equal(t, recordedAs(types.Verdict{
		Change: two, After: "1", Onto: c1, CandidateCommit: candidateID(c1, two.Head), Method: two.Method, Depth: 2,
		Decision: types.DecisionKick, Code: types.CodeKickRed, Reason: "the gate exited 1", Result: types.ResultFailed,
		Report: fmt.Sprintf("The merge queue built this change at `%s` onto the candidate of #1 (`%s`), and the gate exited 1.\n", short(two.Head), short(c1)),
	}, got["2"]), got["2"])
	// Rebuilt onto what validated.
	assert.Equal(t, recordedAs(types.Verdict{
		Change: three, After: "1", Onto: c1, CandidateCommit: candidateID(c1, three.Head), Method: three.Method, Depth: got["3"].Depth,
		Decision: types.DecisionMerge, Result: types.ResultPassed,
	}, got["3"]), got["3"])
}

// The verdict carries the argv the gate ran and its exit status, and the stream ends
// with the count once every change is decided.
func TestAVerdictRecordsTheArgvAndExitCodeAndTheStreamEnds(t *testing.T) {
	d := newDoubles(t)
	one, two := change("1", "a"), change("2", "b")
	d.builds(building{touched: []string{"a/x.go"}})
	d.gates(func(id string) types.GateResult {
		if id == "2" {
			return types.GateResult{Summary: "the gate exited 1", Argv: []string{"magus", "run", "ci", "b"}, ExitCode: new(1)}
		}
		return types.GateResult{Green: true, Argv: []string{"magus", "run", "ci", id}, ExitCode: new(0)}
	})
	plan := newPlan([]types.Change{one}, []types.Change{two})
	v, out := validating(t, d, plan)
	require.NoError(t, v.Run(t.Context(), plan))

	got := recorded(t, out)
	assert.Equal(t, recordedAs(types.Verdict{
		Change: one, Onto: base, CandidateCommit: candidateID(base, one.Head), Method: one.Method, Depth: got["1"].Depth,
		Decision: types.DecisionMerge, Result: types.ResultPassed, Argv: []string{"magus", "run", "ci", "1"}, ExitCode: new(0),
	}, got["1"]), got["1"])
	assert.Equal(t, recordedAs(types.Verdict{
		Change: two, Onto: base, CandidateCommit: candidateID(base, two.Head), Method: two.Method, Depth: got["2"].Depth,
		Decision: types.DecisionKick, Code: types.CodeKickRed, Reason: "the gate exited 1", Result: types.ResultFailed,
		Argv: []string{"magus", "run", "ci", "b"}, ExitCode: new(1), Report: got["2"].Report,
	}, got["2"]), got["2"])
	assert.Equal(t, 1, out.Failed())
	batch, err := out.Poll(t.Context())
	require.NoError(t, err)
	assert.True(t, batch.Done, "the stream ended")
	assert.Len(t, batch.Verdicts, 2)
}

// A gate that could not judge its candidate stops the whole validation: no verdict
// condemns the candidate, and the stream gets no end record.
func TestAnUnjudgedGateStopsValidationWithoutCondemning(t *testing.T) {
	d := newDoubles(t)
	one := change("1", "a")
	d.builds(building{touched: []string{"a/x.go"}})
	d.gate.EXPECT().Validate(mock.Anything, mock.Anything, mock.Anything).
		Return(types.GateResult{}, &unjudgedError{Commit: head("c"), Argv: []string{"magus", "run", "ci"}, Why: "exited 127: the command was not found"}).Maybe()
	plan := newPlan([]types.Change{one})
	v, out := validating(t, d, plan)
	err := v.Run(t.Context(), plan)
	var unjudged *unjudgedError
	require.ErrorAs(t, err, &unjudged)
	for _, vd := range out.Verdicts() {
		assert.NotEqual(t, types.DecisionKick, vd.Decision, "an unjudged run condemns nothing")
	}
	batch, err := out.Poll(t.Context())
	require.NoError(t, err)
	assert.Empty(t, batch.Verdicts, "a stream without its end record is not read")
}

// A plan whose provider builds candidates in its own merge queue is refused by name.
func TestValidateRefusesAProviderThatBuildsCandidates(t *testing.T) {
	d := newDoubles(t)
	plan := newPlan([]types.Change{change("1", "a")})
	plan.NativeQueue = "github"
	// Refused before any checkout: the doubles expect no call.
	v, err := NewValidator(d.vcs, clone, d.gate, newStream(t, t.TempDir(), "verdicts.jsonl"), d.facts, t.TempDir())
	require.NoError(t, err)
	err = v.Run(t.Context(), plan)
	var native *nativeQueueError
	require.ErrorAs(t, err, &native)
	assert.ErrorContains(t, err, `provider "github" builds candidates`)
	assert.ErrorContains(t, err, "magus run ci")
}

// What is stacked on a red change waits for it and is never gated as though it could
// merge without it.
func TestAChangeStackedOnARedOneWaitsWithoutBlame(t *testing.T) {
	d := newDoubles(t)
	one := change("1", "a")
	two := stacked("2", one, "a")
	d.builds(building{touched: []string{"a/x.go"}})
	// The candidate beneath carries the stack base, so the natural merge base serves.
	d.vcs.EXPECT().IsAncestor(mock.Anything, clone.Root, one.Head, mock.Anything).Return(true, nil).Maybe()
	d.gates(failingGates("1"))
	plan := newPlan([]types.Change{one, two})
	v, dir := validating(t, d, plan)
	require.NoError(t, v.Run(t.Context(), plan))

	got := recorded(t, dir)
	assert.Equal(t, types.CodeKickRed, got["1"].Code)
	assert.Equal(t, recordedAs(types.Verdict{
		Change: two, Decision: types.DecisionWait, Code: types.CodeWaitBelowKicked,
		Reason: "#1 was kicked back; this stays queued and is validated again once it returns",
	}, got["2"]), got["2"])
}

// A red the base carries is nobody's in the queue: every change it reddens waits, what
// is stacked on one waits beneath it, and one gate of the base answers them all.
func TestARedBaseKicksNobodyBackAndIsGatedOnce(t *testing.T) {
	d := newDoubles(t)
	one, two := change("1", "a"), change("2", "a")
	three := stacked("3", one, "a")
	d.builds(building{touched: []string{"a/x.go"}})
	d.vcs.EXPECT().IsAncestor(mock.Anything, clone.Root, one.Head, mock.Anything).Return(true, nil).Maybe()
	g := d.gates(failingGates("1", "2", "base"))
	plan := newPlan([]types.Change{one, two, three})
	v, dir := validating(t, d, plan)
	require.NoError(t, v.Run(t.Context(), plan))

	got := recorded(t, dir)
	for _, id := range []string{"1", "2"} {
		assert.Equal(t, types.DecisionWait, got[id].Decision, id)
		assert.Equal(t, types.CodeWaitBaseRed, got[id].Code, id)
		assert.Equal(t, fmt.Sprintf("the gate failed on it and on `main` at `%s` without it; retried once that is green", short(base)), got[id].Reason, id)
		assert.Empty(t, got[id].Report, "nothing is reported to an author who did nothing: %s", id)
		assert.Equal(t, base, got[id].Onto, "rebuilt onto the base once the change beneath waited: %s", id)
	}
	assert.Equal(t, types.CodeWaitBelow, got["3"].Code, "stacked on a change that waits, not one kicked back")
	assert.Equal(t, 1, g.count("base"), "one gate of the base answers every change it reddens")
	assert.Equal(t, []string{"a"}, g.gatedUnits("base@"+base))
}

func faultyGates(candidate, base types.Fault, ids ...string) func(string) types.GateResult {
	return func(id string) types.GateResult {
		switch {
		case id == "base":
			return types.GateResult{Summary: "the gate exited 1", Fault: base}
		case slices.Contains(ids, id):
			return types.GateResult{Summary: "the gate exited 1", Fault: candidate}
		}
		return types.GateResult{Green: true}
	}
}

func machineFaultVerdict(t *testing.T, candidate, base types.Fault) types.Verdict {
	t.Helper()
	d := newDoubles(t)
	one := change("1", "a")
	d.builds(building{touched: []string{"a/x.go"}})
	d.gates(faultyGates(candidate, base, "1"))
	plan := newPlan([]types.Change{one})
	v, dir := validating(t, d, plan)
	require.NoError(t, v.Run(t.Context(), plan))
	return recorded(t, dir)["1"]
}

type machineFaultSuite struct{ suite.Suite }

func TestQueueMachineFaultSuite(t *testing.T) { suite.Run(t, new(machineFaultSuite)) }

func (s *machineFaultSuite) TestFullDiskOnBothGatesWaits() {
	got := machineFaultVerdict(s.T(), types.FaultDisk, types.FaultDisk)
	one := change("1", "a")
	s.Equal(recordedAs(types.Verdict{
		Change: one, Onto: base, CandidateCommit: candidateID(base, one.Head), Method: one.Method, Depth: got.Depth,
		Decision: types.DecisionWait, Code: types.CodeWaitMachineFault,
		Reason: fmt.Sprintf("the gate failed on it and on `main` at `%s` without it, and the machine was at fault (the disk is full, MGS3052); run it again", short(base)),
	}, got), got)
}

func (s *machineFaultSuite) TestTemporaryFailureOnBothGatesWaits() {
	got := machineFaultVerdict(s.T(), types.FaultTempFail, types.FaultTempFail)
	s.Equal(types.CodeWaitMachineFault, got.Code)
	s.Contains(got.Reason, "a temporary failure")
}

func (s *machineFaultSuite) TestKilledGateOnBothGatesWaits() {
	got := machineFaultVerdict(s.T(), types.FaultKilled, types.FaultKilled)
	s.Equal(types.CodeWaitMachineFault, got.Code)
	s.Contains(got.Reason, "killed by SIGKILL")
}

func (s *machineFaultSuite) TestFaultOnTheBaseGateAloneWaits() {
	got := machineFaultVerdict(s.T(), types.FaultNone, types.FaultDisk)
	s.Equal(types.CodeWaitMachineFault, got.Code)
}

func (s *machineFaultSuite) TestFaultOnTheCandidateGateAloneWaits() {
	got := machineFaultVerdict(s.T(), types.FaultKilled, types.FaultNone)
	s.Equal(types.CodeWaitMachineFault, got.Code)
}

func (s *machineFaultSuite) TestRedOnBothGatesWithoutAFaultWaitsOnTheBase() {
	got := machineFaultVerdict(s.T(), types.FaultNone, types.FaultNone)
	s.Equal(types.CodeWaitBaseRed, got.Code)
}

// onGreenBase validates change 1 with fault on its gate and a green base, after
// priorWaits earlier machine-fault waits.
func onGreenBase(t *testing.T, fault types.Fault, priorWaits int) (types.Verdict, validationOut) {
	t.Helper()
	d := newDoubles(t)
	one := change("1", "a")
	d.builds(building{touched: []string{"a/x.go"}})
	d.gates(func(id string) types.GateResult {
		if id == "1" {
			return types.GateResult{Summary: "the gate was killed", Fault: fault}
		}
		return types.GateResult{Green: true}
	})
	plan := newPlan([]types.Change{one})
	v, dir := validating(t, d, plan)
	for range priorWaits {
		require.NoError(t, dir.NoteFaultWait(t.Context(), one, true))
	}
	require.NoError(t, v.Run(t.Context(), plan))
	return recorded(t, dir)["1"], dir
}

func (s *machineFaultSuite) TestFaultOnTheCandidateWithAGreenBaseWaits() {
	got, _ := onGreenBase(s.T(), types.FaultKilled, 0)
	s.Equal(types.CodeWaitMachineFault, got.Code)
	s.Contains(got.Reason, "green without it")
}

func (s *machineFaultSuite) TestAWaitOnAFaultCountsTowardTheBound() {
	_, dir := onGreenBase(s.T(), types.FaultKilled, 1)
	waits, err := dir.FaultWaits(change("1", "a"))
	s.Require().NoError(err)
	s.Equal(2, waits)
}

func (s *machineFaultSuite) TestTheLastAllowedWaitStillWaits() {
	got, _ := onGreenBase(s.T(), types.FaultKilled, maxFaultWaits-1)
	s.Equal(types.CodeWaitMachineFault, got.Code)
}

func (s *machineFaultSuite) TestAFaultPastTheBoundKicksBackNamingIt() {
	got, _ := onGreenBase(s.T(), types.FaultKilled, maxFaultWaits)
	s.Equal(types.CodeKickRed, got.Code)
	s.Contains(got.Reason, "killed by SIGKILL")
	s.Contains(got.Reason, fmt.Sprintf("%d runs in a row", maxFaultWaits+1))
}

func (s *machineFaultSuite) TestAFaultOnBothGatesPastTheBoundKicksBack() {
	t := s.T()
	d := newDoubles(t)
	one := change("1", "a")
	d.builds(building{touched: []string{"a/x.go"}})
	d.gates(faultyGates(types.FaultDisk, types.FaultDisk, "1"))
	plan := newPlan([]types.Change{one})
	v, dir := validating(t, d, plan)
	for range maxFaultWaits {
		s.Require().NoError(dir.NoteFaultWait(t.Context(), one, true))
	}
	s.Require().NoError(v.Run(t.Context(), plan))
	got := recorded(t, dir)["1"]
	s.Equal(types.CodeKickRed, got.Code)
	s.Contains(got.Reason, "the disk is full")
}

func (s *machineFaultSuite) TestAKickEndsTheStreak() {
	_, dir := onGreenBase(s.T(), types.FaultKilled, maxFaultWaits)
	waits, err := dir.FaultWaits(change("1", "a"))
	s.Require().NoError(err)
	s.Zero(waits)
}

func (s *machineFaultSuite) TestAGreenRunEndsTheStreak() {
	t := s.T()
	d := newDoubles(t)
	one := change("1", "a")
	d.builds(building{touched: []string{"a/x.go"}})
	d.gates(func(string) types.GateResult { return types.GateResult{Green: true} })
	plan := newPlan([]types.Change{one})
	v, dir := validating(t, d, plan)
	s.Require().NoError(dir.NoteFaultWait(t.Context(), one, true))
	s.Require().NoError(v.Run(t.Context(), plan))
	waits, err := dir.FaultWaits(one)
	s.Require().NoError(err)
	s.Zero(waits)
}

type faultCauseSuite struct{ suite.Suite }

func TestFaultCauseSuite(t *testing.T) { suite.Run(t, new(faultCauseSuite)) }

func (s *faultCauseSuite) TestEachFaultSaysItsCause() {
	for _, f := range []types.Fault{types.FaultDisk, types.FaultTempFail, types.FaultKilled} {
		cause, err := f.Cause()
		s.Require().NoError(err, string(f))
		s.NotEmpty(cause, string(f))
	}
}

func (s *faultCauseSuite) TestNoFaultHasNoCause() {
	_, err := types.FaultNone.Cause()
	s.Error(err)
}

func (s *faultCauseSuite) TestAnUnknownFaultHasNoCause() {
	_, err := types.Fault("oom").Cause()
	s.ErrorContains(err, `"oom"`)
}

// A set that is no proof, unknown or unbounded, reaches every hook as the build tool
// spells every unit; a proven empty set gates nothing.
func TestAChangeWhoseSetIsNoProofIsGatedOnEveryUnit(t *testing.T) {
	d := newDoubles(t)
	unknown := change("1")
	unbounded := change("2", "a")
	unbounded.UnboundedBy = "edits the declarations"
	none := change("3")
	none.Affected = []string{}
	named := change("4", "b")
	d.builds(building{touched: []string{"a/x.go"}})
	g := d.gates(failingGates("2", "4"))
	plan := newPlan([]types.Change{unknown}, []types.Change{unbounded}, []types.Change{none}, []types.Change{named})
	v, dir := validating(t, d, plan)
	require.NoError(t, v.Run(t.Context(), plan))

	assert.Equal(t, everyUnit, g.gatedUnits("1@"+candidateID(base, unknown.Head)))
	assert.Equal(t, everyUnit, g.gatedUnits("2@"+candidateID(base, unbounded.Head)))
	assert.Zero(t, g.count("3"), "no unit, nothing to gate")
	assert.ElementsMatch(t, []string{"1", "2", "base"}, g.all, "the base is gated on every unit for 2 and on b alone for 4")
	got := recorded(t, dir)
	for id, want := range map[string]types.Decision{"1": types.DecisionMerge, "2": types.DecisionKick, "3": types.DecisionMerge, "4": types.DecisionKick} {
		assert.Equal(t, want, got[id].Decision, id)
	}
}

// Planning proved the change merges onto the base alone, so a conflict building it onto
// the change ahead is that change's to settle first; nobody is kicked.
func TestAChangeConflictingWithOneAheadWaitsAndTheRestStackPastIt(t *testing.T) {
	d := newDoubles(t)
	one, two, three := change("1", "a"), change("2", "a"), change("3", "a")
	d.builds(building{touched: []string{"a/x.go"}, conflicts: map[string][]magustypes.Conflict{two.Head: {{Path: "a/x.go", Kind: magustypes.ConflictKindContent}}}})
	d.facts.EXPECT().Classify(mock.Anything, []string{"a/x.go"}).Return(map[string]types.Writes{}, nil)
	c1 := candidateID(base, one.Head)
	d.sides(c1, two.Head, "a/x.go", "package a\n", "package a1\n", "package a2\n")
	d.vcs.EXPECT().RangeCommits(mock.Anything, clone.Root, two.Head, c1, []string{"a/x.go"}).Return(nil, nil)
	d.gates(allGreen)
	plan := newPlan([]types.Change{one, two, three})
	v, dir := validating(t, d, plan)
	require.NoError(t, v.Run(t.Context(), plan))

	got := recorded(t, dir)
	// The reason names the location auto-resolution could not settle.
	assert.Equal(t, recordedAs(types.Verdict{
		Change: two, Decision: types.DecisionWait, Code: types.CodeWaitConflictAhead,
		Reason: "conflicts with #1 ahead of it in `a/x.go`; retried once it merges; not auto-resolved: a/x.go#(preamble): not settled",
		Paths:  []string{"a/x.go"},
	}, got["2"]), got["2"])
	// Stacked past the change that waits.
	assert.Equal(t, recordedAs(types.Verdict{
		Change: three, After: "1", Onto: c1, CandidateCommit: candidateID(c1, three.Head), Method: three.Method, Depth: got["3"].Depth,
		Decision: types.DecisionMerge,
	}, got["3"]), got["3"])
}

// A regeneration the change's own code broke refuses the candidate, which is that
// change's red verdict, with the paths at issue and what to do.
func TestARefusedCandidateIsKickedBackAndTheRestValidate(t *testing.T) {
	d := newDoubles(t)
	one, two := change("1", "a"), change("2", "b")
	d.builds(building{touched: []string{"gen/x.go"}})
	d.facts.EXPECT().Classify(mock.Anything, []string{"gen/x.go"}).Return(map[string]types.Writes{"gen/x.go": {Output: true}}, nil)
	d.vcs.EXPECT().DirtyFiles(mock.Anything, mock.Anything, []string(nil)).Return(nil, nil).Maybe()
	g := d.gates(failingGates("base"))
	plan := newPlan([]types.Change{one}, []types.Change{two})
	v, dir := validating(t, d, plan)
	v.Regenerate = func(_ context.Context, r types.Regeneration) error {
		assert.Equal(t, r.Change.Affected, r.Units, "validation regenerates by the change's own units")
		if r.Change.ID == "1" {
			return &types.RefusedError{Reason: "`make gen` exited 2", Paths: []string{"gen/x.go"}, Remedy: "Run `make gen` and push."}
		}
		return nil
	}
	require.NoError(t, v.Run(t.Context(), plan))

	got := recorded(t, dir)
	assert.Equal(t, recordedAs(types.Verdict{
		Change: one, Onto: base, Method: one.Method, Depth: got["1"].Depth,
		Decision: types.DecisionKick, Code: types.CodeKickRefused,
		Reason: "building its candidate failed: `make gen` exited 2",
		Paths:  []string{"gen/x.go"},
		Report: fmt.Sprintf("The merge queue built this change at `%s` onto `main` at `%s`, and building its candidate failed: `make gen` exited 2.\n\nRun `make gen` and push.\n", short(one.Head), short(base)),
	}, got["1"]), got["1"])
	assert.Equal(t, types.DecisionMerge, got["2"].Decision)
	assert.Zero(t, g.count("base"), "a refusal is about the change, whatever the base does")
}

// No hook run on one candidate can plant anything where another's will look.
func TestEveryCandidateGetsABoxOfItsOwn(t *testing.T) {
	d := newDoubles(t)
	one, two := change("1", "a"), change("2", "a")
	d.builds(building{touched: []string{"gen/x.go"}})
	d.facts.EXPECT().Classify(mock.Anything, []string{"gen/x.go"}).Return(map[string]types.Writes{"gen/x.go": {Output: true}}, nil)
	d.vcs.EXPECT().DirtyFiles(mock.Anything, mock.Anything, []string(nil)).Return(nil, nil)
	d.gates(allGreen)
	plan := newPlan([]types.Change{one, two})
	v, _ := validating(t, d, plan)
	var mu sync.Mutex
	boxes := map[string]string{}
	v.Regenerate = func(_ context.Context, r types.Regeneration) error {
		box := filepath.Dir(r.Dir)
		assert.Equal(t, []string{filepath.Join(box, "home"), filepath.Join(box, "tmp")}, []string{r.Home, r.TempDir}, "beside its own checkout")
		assert.DirExists(t, r.Home)
		assert.DirExists(t, r.TempDir)
		mu.Lock()
		defer mu.Unlock()
		boxes[r.Change.ID] = box
		return nil
	}
	require.NoError(t, v.Run(t.Context(), plan))
	require.Len(t, boxes, 2)
	assert.NotEqual(t, boxes["1"], boxes["2"])
	for _, box := range boxes {
		assert.True(t, strings.HasPrefix(box, v.scratch), "%s is under the validator's scratch", box)
		assert.NoDirExists(t, box, "removed with its checkout")
	}
}

// Validation regenerates a candidate's stale outputs whatever code the regeneration
// runs, the change's own generator included, and gates what that commits. What it
// committed travels beside the verdict as a bundle on the merge beneath it, for an
// Applier that cannot reproduce it to check instead.
func TestValidationRegeneratesStaleOutputsAndGatesTheResult(t *testing.T) {
	touched := []string{"gen/gen.go", "gen/x.go"}
	regenerated := head("regenerated")
	for name, tc := range map[string]struct {
		written []string
	}{
		"a generator change whose outputs are fresh": {},
		"a generator change whose outputs are stale": {written: []string{"gen/x.go"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDoubles(t)
			c := change("1", "gen")
			merged := candidateID(base, c.Head)
			want := merged
			if len(tc.written) > 0 {
				want = regenerated
				d.vcs.EXPECT().Commit(mock.Anything, mock.Anything, magustypes.CheckoutCommit{CommitMeta: queueMeta("regenerate generated files", when), Paths: tc.written}).
					Return(regenerated, nil).Once()
				d.facts.EXPECT().Classify(mock.Anything, tc.written).Return(map[string]types.Writes{"gen/x.go": {Output: true}}, nil)
				d.vcs.EXPECT().Bundle(mock.Anything, clone.Root, mock.Anything, magustypes.BundleRange{Base: merged, Head: regenerated}).
					RunAndReturn(func(_ context.Context, _, file string, _ magustypes.BundleRange) error {
						return os.WriteFile(file, []byte("the bundle"), 0o644)
					}).Once()
			}
			d.builds(building{touched: touched})
			d.facts.EXPECT().Classify(mock.Anything, touched).Return(map[string]types.Writes{"gen/x.go": {Output: true}}, nil)
			d.vcs.EXPECT().DirtyFiles(mock.Anything, mock.Anything, []string(nil)).Return(tc.written, nil)
			g := d.gates(allGreen)
			plan := newPlan([]types.Change{c})
			v, dir := validating(t, d, plan)
			var got types.Regeneration
			v.Regenerate = func(_ context.Context, r types.Regeneration) error {
				got = r
				return nil
			}
			require.NoError(t, v.Run(t.Context(), plan))

			batch, err := dir.Poll(t.Context())
			require.NoError(t, err)
			require.Len(t, batch.Verdicts, 1)
			verdict := batch.Verdicts[0]
			assert.Equal(t, recordedAs(types.Verdict{
				Change: c, Onto: base, CandidateCommit: want, Method: c.Method, Depth: 1, Decision: types.DecisionMerge,
			}, verdict), verdict, "the gate ran on what the regeneration committed")
			assert.Equal(t, 1, g.count("1"))
			assert.Equal(t, []string{"gen/x.go"}, got.Paths)
			assert.Equal(t, []string{"gen"}, got.Units, "the change's own affected set")
			if len(tc.written) == 0 {
				assert.Empty(t, batch.Bundles, "nothing regenerated, nothing to carry")
				return
			}
			bundle := filepath.Join(dir.Path, "1"+bundleSuffix)
			assert.Equal(t, map[string]string{"1": bundle}, batch.Bundles)
			content, err := os.ReadFile(bundle)
			require.NoError(t, err)
			assert.Equal(t, "the bundle", string(content))
		})
	}
}

// A failure the queue can prove is the machine's stops its partition; the others'
// verdicts stand.
func TestAMachineFailureStopsItsPartitionAlone(t *testing.T) {
	d := newDoubles(t)
	one, two := change("1", "a"), change("2", "b")
	d.builds(building{touched: []string{"a/x.go"}, fail: map[string]error{one.Head: errors.New("disk full")}})
	d.gates(allGreen)
	plan := newPlan([]types.Change{one}, []types.Change{two})
	v, dir := validating(t, d, plan)
	err := v.Run(t.Context(), plan)
	require.ErrorContains(t, err, fmt.Sprintf("build the candidate of #1 onto %s: disk full", base[:12]))
	got := recorded(t, dir)
	assert.NotContains(t, got, "1")
	assert.Equal(t, types.DecisionMerge, got["2"].Decision)
}

// onlySuite runs one rung: Only builds the chain beneath its change and gates the top
// once, on every unit the chain reaches.
type onlySuite struct {
	suite.Suite
	one, two types.Change
	g        *gated
	got      map[string]types.Verdict
}

func TestOnlySuite(t *testing.T) { suite.Run(t, new(onlySuite)) }

func (s *onlySuite) SetupTest() { s.one, s.two = change("1", "a"), change("2", "b") }

func (s *onlySuite) rung(gate func(string) types.GateResult) {
	d := newDoubles(s.T())
	d.builds(building{touched: []string{"a/x.go"}})
	s.g = d.gates(gate)
	plan := newPlan([]types.Change{s.one, s.two})
	v, dir := validating(s.T(), d, plan)
	v.Only = "2"
	s.Require().NoError(v.Run(s.T().Context(), plan))
	s.got = recorded(s.T(), dir)
}

func (s *onlySuite) candidates() (string, string) {
	c1 := candidateID(base, s.one.Head)
	return c1, candidateID(c1, s.two.Head)
}

func (s *onlySuite) TestTheTopIsGatedOnceOnTheUnitsOfTheWholeChain() {
	s.rung(allGreen)
	_, c2 := s.candidates()
	s.Equal([]string{"a", "b"}, s.g.gatedUnits("2@"+c2))
	s.Zero(s.g.count("1"))
	s.Equal(1, s.g.count("2"))
}

func (s *onlySuite) TestAChainHoldingAnUnprovenChangeIsGatedOnEveryUnit() {
	s.one.UnboundedBy = "edits the declarations"
	s.rung(allGreen)
	_, c2 := s.candidates()
	s.Equal(everyUnit, s.g.gatedUnits("2@"+c2))
	s.Equal([]string{"2"}, s.g.all)
}

func (s *onlySuite) TestGreenCoversEveryChangeBeneath() {
	s.rung(allGreen)
	c1, c2 := s.candidates()
	s.Require().Len(s.got, 2)
	top := types.Verdict{Change: s.two, After: "1", Onto: c1, CandidateCommit: c2, Method: s.two.Method, Depth: 2,
		Decision: types.DecisionMerge, Covers: []string{"1"}}
	s.Equal(recordedAs(top, s.got["2"]), s.got["2"])
	covered := types.Verdict{Change: s.one, Onto: base, CandidateCommit: c1, Method: s.one.Method, Depth: 1,
		Decision: types.DecisionMerge, CoveredBy: "2"}
	s.Equal(recordedAs(covered, s.got["1"]), s.got["1"])
}

// Red on a chain gated only together cannot be pinned on the top change.
func (s *onlySuite) TestRedAboveTheFirstRungKicksNobody() {
	s.rung(failingGates("2"))
	c1, c2 := s.candidates()
	s.Require().Len(s.got, 1)
	want := types.Verdict{Change: s.two, After: "1", Onto: c1, CandidateCommit: c2, Method: s.two.Method, Depth: 2,
		Decision: types.DecisionWait, Code: types.CodeWaitBehind, Covers: []string{"1"},
		Reason: "the gate failed on top of #1, which no gate validated alone; retried once one does"}
	s.Equal(recordedAs(want, s.got["2"]), s.got["2"])
}

func TestOnlyAChangeThePlanDidNotAdmitIsAnError(t *testing.T) {
	d := newDoubles(t)
	plan := newPlan([]types.Change{change("1", "a")})
	v, _ := validating(t, d, plan)
	v.Only = "9"
	require.EqualError(t, v.Run(t.Context(), plan), "9 is not an admitted change of the plan")
}

// Parallel caps the gates across every partition, not per partition.
func TestParallelCapsCandidatesAcrossPartitions(t *testing.T) {
	d := newDoubles(t)
	var groups [][]types.Change
	for _, id := range []string{"1", "2", "3", "4"} {
		groups = append(groups, []types.Change{change(id, id)})
	}
	d.builds(building{touched: []string{"x"}})
	var running, peak atomic.Int32
	d.gates(func(string) types.GateResult {
		n := running.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		return types.GateResult{Green: true}
	})
	plan := newPlan(groups...)
	v, dir := validating(t, d, plan)
	v.Parallel = 2
	require.NoError(t, v.Run(t.Context(), plan))
	assert.LessOrEqual(t, peak.Load(), int32(2))
	assert.Len(t, recorded(t, dir), 4)
}
