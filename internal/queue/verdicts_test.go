package queue

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/libs/codec/json"
)

// newStream creates a verdict stream at dir/name, closed when the test ends.
func newStream(t *testing.T, dir, name string) *VerdictStream {
	t.Helper()
	s, err := CreateVerdictStream(filepath.Join(dir, name))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestPollHandsOutAStreamOnlyOnceItHasEnded(t *testing.T) {
	path := t.TempDir()
	ctx := context.Background()
	reader := &VerdictDir{Path: path, Follow: true}
	batch, err := reader.Poll(ctx)
	require.NoError(t, err)
	assert.Empty(t, batch.Verdicts)
	assert.False(t, batch.Done)

	one := newStream(t, path, "one.jsonl")
	two := newStream(t, filepath.Join(path, "2"), "verdicts.jsonl")
	require.NoError(t, one.Record(green("pr-1"), ""))
	require.NoError(t, two.Record(waiting("2"), ""))
	batch, err = reader.Poll(ctx)
	require.NoError(t, err)
	assert.Empty(t, batch.Verdicts, "neither stream has ended")
	assert.False(t, batch.Done)

	require.NoError(t, one.End(base))
	batch, err = reader.Poll(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"pr-1"}, changeIDs(batch.Verdicts))
	assert.False(t, batch.Done, "the stream one level down is still open")

	require.NoError(t, two.End(base))
	batch, err = reader.Poll(ctx)
	require.NoError(t, err)
	assert.True(t, batch.Done)
	assert.Equal(t, []string{"2"}, changeIDs(batch.Verdicts), "only what ended since the last poll")
}

// Each line is one verdict record carrying the candidate and base commits, the argv,
// its exit status and the result. The end record closes the stream with the count.
func TestTheStreamIsVerdictRecordsThenAnEndRecord(t *testing.T) {
	var out bytes.Buffer
	s := NewVerdictStream(&out)
	v := green("1")
	v.Argv, v.ExitCode = []string{"magus", "run", "ci", "app"}, new(0)
	red := waiting("2")
	red.Decision, red.Code, red.BaseCommit = types.DecisionKick, types.CodeKickRed, base
	red.Argv, red.ExitCode, red.Result = []string{"magus", "run", "ci", "lib"}, new(1), types.ResultFailed
	require.NoError(t, s.Record(v, ""))
	require.NoError(t, s.Record(red, ""))
	require.NoError(t, s.End(base))

	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	require.Len(t, lines, 3)
	var first map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &first))
	assert.Equal(t, types.SchemaVerdict, first["schema"])
	assert.Equal(t, base, first["base_commit"])
	assert.Equal(t, head("c1"), first["candidate_commit"])
	assert.Equal(t, []any{"magus", "run", "ci", "app"}, first["argv"])
	assert.InDelta(t, 0, first["exit_code"], 0)
	assert.Equal(t, "passed", first["result"])
	var second map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &second))
	assert.InDelta(t, 1, second["exit_code"], 0)
	assert.Equal(t, "failed", second["result"])
	assert.JSONEq(t, fmt.Sprintf(`{"schema":%q,"end":{"base_commit":%q,"count":2}}`, types.SchemaVerdict, base), lines[2])
	assert.Equal(t, 1, s.Failed())
}

func TestAnEndedStreamTakesNoMoreRecords(t *testing.T) {
	s := NewVerdictStream(&bytes.Buffer{})
	require.NoError(t, s.End(base))
	require.ErrorContains(t, s.Record(waiting("1"), ""), "has ended")
}

func TestCreateVerdictStreamPreservesAnActiveOrIncompatibleStream(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "verdicts.jsonl")
	s := newStream(t, dir, "verdicts.jsonl")
	require.NoError(t, s.Record(waiting("1"), ""))
	_, err := CreateVerdictStream(path)
	require.ErrorContains(t, err, "no end record")
	require.NoError(t, s.End(base))
	require.NoError(t, s.Close())

	complete, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, future := range [][]byte{
		bytes.Replace(complete, []byte(types.SchemaVerdict), []byte("mergequeue.verdict/v2"), 1),
		bytes.Replace(complete, []byte(`"end":{`), []byte(`"end":{"future":true,`), 1),
	} {
		require.NoError(t, os.WriteFile(path, future, 0o600))
		_, err := CreateVerdictStream(path)
		require.Error(t, err)
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, future, got)
	}

	require.NoError(t, os.WriteFile(path, complete, 0o600))
	next := newStream(t, dir, "verdicts.jsonl")
	require.NoError(t, next.End(base))
}

func TestChangedStreamRefusesVerdictBundleAndEnd(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "verdicts.jsonl")
	s := newStream(t, dir, "verdicts.jsonl")
	require.NoError(t, s.Record(waiting("1"), ""))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	future := bytes.Replace(before, []byte("v1alpha1"), []byte("v2alpha1"), 1)
	require.NotEqual(t, before, future)
	require.NoError(t, os.WriteFile(path, future, 0o600))
	bundle := filepath.Join(dir, "candidate")
	require.NoError(t, os.WriteFile(bundle, []byte("candidate"), 0o600))
	require.Error(t, s.Record(waiting("2"), bundle))
	require.Error(t, s.End(base))
	assert.NoFileExists(t, filepath.Join(dir, "2.bundle"))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, future, got)
}

func TestAStreamOnAPlainWriterRefusesABundle(t *testing.T) {
	s := NewVerdictStream(&bytes.Buffer{})
	require.ErrorContains(t, s.Record(waiting("1"), "x.bundle"), "nowhere to keep it")
}

func TestRecordRefusesAnIDThatEscapesTheDirectory(t *testing.T) {
	s := newStream(t, filepath.Join(t.TempDir(), "verdicts"), "verdicts.jsonl")
	require.ErrorContains(t, s.Record(waiting(".."), ""), `change id ".."`)
}

// A complete directory refuses a stream with no end record, a miscounted one, and one
// decided against another base than the plan's. Each change such a stream names is
// rejected, so it waits; a sound stream beside them is read.
func TestACompleteDirectoryRefusesAnUnfinishedOrInconsistentStream(t *testing.T) {
	path := t.TempDir()
	good := newStream(t, path, "good.jsonl")
	require.NoError(t, good.WritePlan(planWith(t, "1", "2", "3", "4")))
	require.NoError(t, good.Record(waiting("1"), ""))
	require.NoError(t, good.End(base))

	unended := newStream(t, path, "unended.jsonl")
	require.NoError(t, unended.Record(waiting("2"), ""))

	miscounted := newStream(t, path, "miscounted.jsonl")
	require.NoError(t, miscounted.Record(waiting("3"), ""))
	require.NoError(t, miscounted.append(fmt.Appendf(nil, `{"schema":%q,"end":{"base_commit":%q,"count":2}}`, types.SchemaVerdict, base)))

	moved := newStream(t, path, "moved.jsonl")
	require.NoError(t, moved.Record(waiting("4"), ""))
	require.NoError(t, moved.End(head("elsewhere")))

	d := &VerdictDir{Path: path}
	_, ok, err := d.Plan(context.Background())
	require.NoError(t, err)
	require.True(t, ok)
	batch, err := d.Poll(context.Background())
	require.NoError(t, err)
	assert.True(t, batch.Done)
	assert.Equal(t, []string{"1"}, changeIDs(batch.Verdicts))
	why := map[string]string{}
	for _, r := range batch.Rejected {
		why[r.Change] = r.Reason
	}
	assert.Contains(t, why["2"], "has no end record")
	assert.Contains(t, why["3"], "ends saying 2 verdicts and holds 1")
	assert.Contains(t, why["4"], "the plan's base is")
}

// One unreadable stream holds what it names alone.
func TestPollRejectsAnUnreadableStreamForItsChangesAlone(t *testing.T) {
	path := t.TempDir()
	good := newStream(t, path, "a.jsonl")
	require.NoError(t, good.Record(waiting("1"), ""))
	require.NoError(t, good.End(base))
	bad := newStream(t, path, "b.jsonl")
	require.NoError(t, bad.Record(waiting("2"), ""))
	require.NoError(t, bad.append([]byte("{")))

	batch, err := (&VerdictDir{Path: path}).Poll(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"1"}, changeIDs(batch.Verdicts))
	require.Len(t, batch.Rejected, 1)
	assert.Equal(t, "2", batch.Rejected[0].Change)
}

// Two rungs regenerate a change they both cover. Apply keeps the first merge it reads,
// so the bundle handed out is the first stream's too.
func TestPollHandsOutTheFirstStreamsBundleOfAChangeTwoRungsCover(t *testing.T) {
	path := t.TempDir()
	for _, rung := range []string{"1", "2"} {
		bundle := filepath.Join(t.TempDir(), "pr-1.bundle")
		require.NoError(t, os.WriteFile(bundle, []byte("rung "+rung), 0o600))
		s := newStream(t, filepath.Join(path, rung), "verdicts.jsonl")
		require.NoError(t, s.Record(green("pr-1"), bundle))
		require.NoError(t, s.End(base))
	}
	batch, err := (&VerdictDir{Path: path}).Poll(context.Background())
	require.NoError(t, err)
	got, err := os.ReadFile(batch.Bundles["pr-1"])
	require.NoError(t, err)
	assert.Equal(t, "rung 1", string(got))
}

func planWith(t *testing.T, ids ...string) types.Plan {
	t.Helper()
	p, err := ReadPlan(bytes.NewReader(planBytes(t, ids...)))
	require.NoError(t, err)
	return p
}

func TestWritePlanIsIdempotentAndRefusesADifferentPlan(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "verdicts")
	s := newStream(t, dir, "verdicts.jsonl")
	require.NoError(t, s.WritePlan(planWith(t, "1", "2")))
	require.NoError(t, s.WritePlan(planWith(t, "1", "2")), "every --only job of one run writes the same plan")
	require.ErrorContains(t, s.WritePlan(planWith(t, "3")), "holds a different plan")

	got, ok, err := (&VerdictDir{Path: dir}).Plan(context.Background())
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, planWith(t, "1", "2"), got)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.ElementsMatch(t, []string{"verdicts.jsonl", PlanFile}, names)
}

func TestPlanWithoutFollowReadsOnce(t *testing.T) {
	_, ok, err := (&VerdictDir{Path: t.TempDir()}).Plan(context.Background())
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestPlanWhileFollowingWaitsForThePlanOrEveryStreamToEnd(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir()
	plan := planWith(t, "1")
	s := newStream(t, path, "verdicts.jsonl")
	written := make(chan error, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		written <- s.WritePlan(plan)
	}()
	got, ok, err := (&VerdictDir{Path: path, Follow: true, Interval: time.Millisecond}).Plan(ctx)
	require.NoError(t, err)
	require.NoError(t, <-written)
	require.True(t, ok)
	assert.Equal(t, plan, got)

	empty := t.TempDir()
	require.NoError(t, newStream(t, empty, "verdicts.jsonl").End(base))
	_, ok, err = (&VerdictDir{Path: empty, Follow: true, Interval: time.Millisecond}).Plan(ctx)
	require.NoError(t, err)
	assert.False(t, ok, "complete without a plan")
}

type faultWaitsSuite struct{ suite.Suite }

func TestVerdictFaultWaitsSuite(t *testing.T) { suite.Run(t, new(faultWaitsSuite)) }

func (s *faultWaitsSuite) stream() *VerdictStream {
	return newStream(s.T(), s.T().TempDir(), "verdicts.jsonl")
}

func (s *faultWaitsSuite) TestAnUnseenChangeHasNoWaits() {
	n, err := s.stream().FaultWaits(types.Change{ID: "1", Head: "h"})
	s.Require().NoError(err)
	s.Zero(n)
}

func (s *faultWaitsSuite) TestEachWaitAddsOne() {
	d, c := s.stream(), types.Change{ID: "1", Head: "h"}
	for range 3 {
		s.Require().NoError(d.NoteFaultWait(context.Background(), c, true))
	}
	n, err := d.FaultWaits(c)
	s.Require().NoError(err)
	s.Equal(3, n)
}

func (s *faultWaitsSuite) TestConcurrentWaitsKeepEveryIncrement() {
	d, c := s.stream(), types.Change{ID: "1", Head: "h"}
	other := newStream(s.T(), d.dir, "other.jsonl")
	done := make(chan error, 2)
	ctx := s.T().Context()
	for _, writer := range []*VerdictStream{d, other} {
		go func() { done <- writer.NoteFaultWait(ctx, c, true) }()
	}
	s.Require().NoError(<-done)
	s.Require().NoError(<-done)
	n, err := d.FaultWaits(c)
	s.Require().NoError(err)
	s.Equal(2, n)
}

func (s *faultWaitsSuite) TestAnUnknownWaitPreventsAnAppend() {
	d, c := s.stream(), types.Change{ID: "1", Head: "h"}
	path := filepath.Join(d.dir, faultWaitsFile)
	future := []byte(`{"change":"1","head":"h","count":3,"future":true}` + "\n")
	s.Require().NoError(os.WriteFile(path, future, 0o600))
	s.Require().ErrorContains(d.NoteFaultWait(s.T().Context(), c, true), "future")
	got, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.Equal(future, got)
}

func (s *faultWaitsSuite) TestAnEndedStreakStartsAgain() {
	d, c := s.stream(), types.Change{ID: "1", Head: "h"}
	s.Require().NoError(d.NoteFaultWait(context.Background(), c, true))
	s.Require().NoError(d.NoteFaultWait(context.Background(), c, false))
	n, err := d.FaultWaits(c)
	s.Require().NoError(err)
	s.Zero(n)
}

func (s *faultWaitsSuite) TestANewHeadStartsAgain() {
	d := s.stream()
	s.Require().NoError(d.NoteFaultWait(context.Background(), types.Change{ID: "1", Head: "old"}, true))
	n, err := d.FaultWaits(types.Change{ID: "1", Head: "new"})
	s.Require().NoError(err)
	s.Zero(n)
}

func (s *faultWaitsSuite) TestChangesCountApart() {
	d := s.stream()
	s.Require().NoError(d.NoteFaultWait(context.Background(), types.Change{ID: "1", Head: "h"}, true))
	n, err := d.FaultWaits(types.Change{ID: "2", Head: "h"})
	s.Require().NoError(err)
	s.Zero(n)
}

func (s *faultWaitsSuite) TestTheStoreIsJSONLinesWhoseLastLinePerChangeWins() {
	d, c := s.stream(), types.Change{ID: "1", Head: "h"}
	for range 2 {
		s.Require().NoError(d.NoteFaultWait(context.Background(), c, true))
	}
	raw, err := os.ReadFile(filepath.Join(d.dir, faultWaitsFile))
	s.Require().NoError(err)
	s.Equal("{\"change\":\"1\",\"head\":\"h\",\"count\":1}\n{\"change\":\"1\",\"head\":\"h\",\"count\":2}\n", string(raw))
}

func (s *faultWaitsSuite) TestTheStoreIsNoVerdict() {
	d, c := s.stream(), types.Change{ID: "1", Head: "h"}
	s.Require().NoError(d.NoteFaultWait(context.Background(), c, true))
	s.Require().NoError(d.End(base))
	batch, err := (&VerdictDir{Path: d.dir}).Poll(context.Background())
	s.Require().NoError(err)
	s.Empty(batch.Verdicts)
	s.Empty(batch.Rejected)
}
