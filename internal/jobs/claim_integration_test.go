//go:build integration

package jobs

import (
	"strings"
	"testing"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An integration row holds every file its merges touch whole, so its hold on a file reaches
// only the declarations its merge changed there. A claim on another one passes. A claim on
// one it changed, a whole-file write path, or a merge nobody can read is refused (MGS3032).
func TestIntegrationHoldNarrowsToTheDeclarationsItsMergeChanged(t *testing.T) {
	t.Parallel()

	bRoot := testkit.NewRepository(t, claimFiles).Root()
	aRepo := testkit.NewRepository(t, claimFiles)
	aRev := aRepo.Head()
	aRepo.WriteTree(map[string]string{"run.go": strings.Replace(claimGo, "a()", "a2()", 1)})

	for _, tc := range []struct {
		name       string
		checkpoint string
		write      string
		refused    bool
	}{
		{name: "a declaration the merge left alone", checkpoint: aRev, write: "run.go#C"},
		{name: "a declaration the merge changed", checkpoint: aRev, write: "run.go#A", refused: true},
		{name: "the whole file", checkpoint: aRev, write: "run.go", refused: true},
		{name: "an unreadable merge", checkpoint: "not-a-revision", write: "run.go#C", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := NewStore(tempLocation(t, bRoot))
			seed(t, s, job.Job{ID: "A", State: job.StateRunning, Integrates: []string{"b1"}, Paths: job.Paths{Write: []string{"run.go"}}, Checkpoint: tc.checkpoint, CheckoutRoot: aRepo.Root()})
			rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
			require.NoError(t, err)

			err = unorderedFileShareProblems(t.Context(), s, rows, job.Job{ID: "B", Paths: job.Paths{Write: []string{tc.write}}}).Error()
			if !tc.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, types.WritePathFileShared)
		})
	}

	t.Run("a worker's whole-file hold grants a claim on a declaration it left alone", func(t *testing.T) {
		t.Parallel()
		s := NewStore(tempLocation(t, bRoot))
		seed(t, s, job.Job{ID: "A", State: job.StateRunning, Paths: job.Paths{Write: []string{"run.go"}}, Checkpoint: aRev, CheckoutRoot: aRepo.Root()})
		rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
		require.NoError(t, err)
		require.NoError(t, unorderedFileShareProblems(t.Context(), s, rows, job.Job{ID: "B", Paths: job.Paths{Write: []string{"run.go#C"}}}).Error())
		holder, err := s.stored(t.Context(), "A")
		require.NoError(t, err)
		assert.True(t, job.Narrowed(holder, "run.go"))
	})
}
