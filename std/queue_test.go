//go:build !wasm

package std

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	queuetypes "github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/types"
)

// bindQueueValidate binds fn as the validation for one test.
func bindQueueValidate(t *testing.T, fn func(ctx context.Context, dir, planFile, target string) ([]queuetypes.Verdict, error)) {
	t.Helper()
	was := QueueValidate
	QueueValidate = fn
	t.Cleanup(func() { QueueValidate = was })
}

func TestMergequeueValidateCallsTheBoundValidation(t *testing.T) {
	dir := t.TempDir()
	want := []queuetypes.Verdict{{Change: queuetypes.Change{ID: "7"}, Result: queuetypes.ResultPassed}}
	var gotDir, gotPlan, gotTarget string
	bindQueueValidate(t, func(_ context.Context, dir, planFile, target string) ([]queuetypes.Verdict, error) {
		gotDir, gotPlan, gotTarget = dir, planFile, target
		return want, nil
	})

	got, err := MergequeueValidate(WithCurrentWorkingDirectory(context.Background(), dir), "plan.json", "ci")
	require.NoError(t, err)
	assert.Equal(t, []queuetypes.CandidateVerdict{{Change: "7", Result: queuetypes.ResultPassed}}, got)
	assert.Equal(t, dir, gotDir, "the workspace is the working directory")
	assert.Equal(t, filepath.Join(dir, "plan.json"), gotPlan, "the plan resolves against the working directory")
	assert.Equal(t, "ci", gotTarget)
}

// The binding turns the error into the Result's, keeping a diagnostic's code.
func TestMergequeueValidateKeepsAnUnknownTargetsCode(t *testing.T) {
	bindQueueValidate(t, func(context.Context, string, string, string) ([]queuetypes.Verdict, error) {
		return nil, types.DiagnosticErrorf(types.UnknownTarget, "no project has target %q", "cii")
	})

	got, err := MergequeueValidate(context.Background(), "plan.json", "cii")
	require.ErrorIs(t, err, types.UnknownTarget)
	assert.ErrorContains(t, err, `"cii"`)
	assert.Nil(t, got)
}

func TestMergequeueValidateRefusesAnEmptyTargetBeforeValidating(t *testing.T) {
	bindQueueValidate(t, func(context.Context, string, string, string) ([]queuetypes.Verdict, error) {
		return nil, errors.New("validation ran")
	})

	_, err := MergequeueValidate(context.Background(), "plan.json", "")
	require.ErrorContains(t, err, "target is empty")
}

func TestMergequeueValidateFailsLoudlyWhenNothingIsBound(t *testing.T) {
	bindQueueValidate(t, nil)

	_, err := MergequeueValidate(context.Background(), "plan.json", "ci")
	require.ErrorContains(t, err, "binds no merge queue validation")
}
