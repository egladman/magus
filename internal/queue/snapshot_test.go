package queue

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/queue/types"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

func fetchedSnapshot(base string, at int64) Snapshot {
	return Snapshot{
		Fetched: jobs.InflightFetch{Provider: "github", Host: "github.com", Base: base, At: at, ElapsedMS: 3},
		Changes: types.Changes{Schema: types.SchemaChanges, Base: base, Changes: []types.Change{
			{ID: "7", Head: head("7"), Base: base, Branch: "feat", Author: "ann", Method: types.MethodSquash},
		}},
	}
}

func TestSnapshotRoundTripsPerBaseAndTheNewestWins(t *testing.T) {
	root := t.TempDir()

	_, ok, err := NewestSnapshot(root)
	require.NoError(t, err)
	assert.False(t, ok, "nothing was ever fetched")

	require.NoError(t, WriteSnapshot(root, fetchedSnapshot("main", 200)))
	require.NoError(t, WriteSnapshot(root, fetchedSnapshot("release/1.x", 100)))

	got, ok, err := ReadSnapshot(root, "release/1.x")
	require.NoError(t, err)
	require.True(t, ok, "a base with a separator keys a file of its own")
	want := fetchedSnapshot("release/1.x", 100)
	want.Schema = SchemaSnapshot
	assert.Equal(t, want, got)

	newest, ok, err := NewestSnapshot(root)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "main", newest.Fetched.Base)
}

func TestSnapshotRefusesAnotherSchema(t *testing.T) {
	root := t.TempDir()
	dir, err := snapshotDir(root)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, snapshotName("main")), []byte(`{"schema":"mergequeue.snapshot/v2"}`), 0o644))

	_, _, err = NewestSnapshot(root)
	require.ErrorContains(t, err, `document is "mergequeue.snapshot/v2", want "mergequeue.snapshot/v1alpha1"`)
}

type PreFoldSnapshotSuite struct {
	suite.Suite
	root string
}

func TestPreFoldSnapshotSuite(t *testing.T) {
	suite.Run(t, new(PreFoldSnapshotSuite))
}

func (s *PreFoldSnapshotSuite) SetupTest() {
	s.root = s.T().TempDir()
	dir, err := snapshotDir(s.root)
	s.Require().NoError(err)
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	older := `{"schema":"mergequeue.snapshot/v1","fetched":{"provider":"github","base":"main","at":200},` +
		`"changes":{"schema":"mergequeue.changes/v1","base":"main","changes":[]},` +
		`"plan":{"schema":"mergequeue.plan/v1","base":"main","verdicts":[{"schema":"mergequeue.verdict/v1"}]}}`
	s.Require().NoError(os.WriteFile(filepath.Join(dir, snapshotName("main")), []byte(older), 0o644))
}

func (s *PreFoldSnapshotSuite) TestReadsAsV1alpha1() {
	got, ok, err := NewestSnapshot(s.root)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Equal(SchemaSnapshot, got.Schema)
	s.Equal(types.SchemaChanges, got.Changes.Schema)
	s.Require().NotNil(got.Plan)
	s.Equal(types.SchemaPlan, got.Plan.Schema)
	s.Require().Len(got.Plan.Verdicts, 1)
	s.Equal(types.SchemaVerdict, got.Plan.Verdicts[0].Schema)
}

func (s *PreFoldSnapshotSuite) TestRewriteWritesTheNewNames() {
	s.Require().NoError(RecordPlan(s.root, types.Plan{Schema: types.SchemaPlan, Base: "main"}))
	dir, err := snapshotDir(s.root)
	s.Require().NoError(err)
	b, err := os.ReadFile(filepath.Join(dir, snapshotName("main")))
	s.Require().NoError(err)
	s.NotContains(string(b), `/v1"`)
}

// A plan lands on its base's snapshot and nowhere else: without the changes there is
// nothing for it to place.
func TestSnapshotRecordPlan(t *testing.T) {
	root := t.TempDir()
	plan := types.Plan{Base: "main", BaseCommit: head("base"), Depth: 1}

	require.NoError(t, RecordPlan(root, plan))
	_, ok, err := ReadSnapshot(root, "main")
	require.NoError(t, err)
	assert.False(t, ok, "no snapshot was made for the plan")

	require.NoError(t, WriteSnapshot(root, fetchedSnapshot("main", 200)))
	require.NoError(t, RecordPlan(root, plan))
	got, _, err := ReadSnapshot(root, "main")
	require.NoError(t, err)
	assert.Equal(t, &plan, got.Plan)
	assert.Len(t, got.Changes.Changes, 1, "the changes stay")
}

func TestSnapshotJoinInflight(t *testing.T) {
	root := t.TempDir()
	list := jobtypes.List{Jobs: []jobtypes.Job{{ID: "a", State: jobtypes.StateRunning}}}

	got, err := JoinInflight(t.Context(), root, list, jobs.Identity{Login: "ann"})
	require.NoError(t, err)
	assert.Equal(t, jobs.InflightList{List: list}, got, "never fetched joins nothing")

	require.NoError(t, WriteSnapshot(root, fetchedSnapshot("main", 200)))
	got, err = JoinInflight(t.Context(), root, list, jobs.Identity{Login: "ann"})
	require.NoError(t, err)
	// The attention type is internal/job's own, so its value is read as the string it carries.
	require.Len(t, got.Changes, 1)
	assert.Equal(t, "queue", string(got.Changes[0].Attention))
	want := jobs.InflightList{
		List:    list,
		Fetched: &jobs.InflightFetch{Provider: "github", Host: "github.com", Base: "main", At: 200, ElapsedMS: 3},
		Changes: []jobs.InflightChange{{
			ID: "7", Head: head("7"), Base: "main", Branch: "feat", Author: "ann", Intent: "squash", Mine: true,
		}},
	}
	want.Changes[0].Attention = got.Changes[0].Attention
	assert.Equal(t, want, got)
}
