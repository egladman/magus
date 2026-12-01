package code

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/egladman/magus/libs/safetyscissors/tool"
)

type recordingPlanner struct {
	calls   int
	applied int
	changes []FileChange
	err     error
}

func (planner *recordingPlanner) PlanFiles(_ context.Context, changes []FileChange) (FilePlan, error) {
	planner.calls++
	planner.changes = slices.Clone(changes)
	if planner.err != nil {
		return nil, planner.err
	}
	return planner, nil
}

func (planner *recordingPlanner) Apply(context.Context) error {
	planner.applied++
	return nil
}

type contentFunc func(context.Context, Target) (string, error)

func (fn contentFunc) Text(ctx context.Context, target Target) (string, error) {
	return fn(ctx, target)
}

func TestFileCreatorPlansBeforeWriting(t *testing.T) {
	planner := &recordingPlanner{}
	creator, err := NewFileCreator("emit", planner)
	if err != nil {
		t.Fatal(err)
	}
	template := contentFunc(func(_ context.Context, target Target) (string, error) {
		return "destination " + target.Path, nil
	})
	plan, err := creator.Plan(t.Context(), []FileCreation{
		{Target: Target{Path: "a.go"}, Content: template},
		{Target: Target{Path: "b.md"}, Content: template},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []FileChange{
		{Target: Target{Path: "a.go"}, Text: "destination a.go", Create: true},
		{Target: Target{Path: "b.md"}, Text: "destination b.md", Create: true},
	}
	if planner.calls != 1 || planner.applied != 0 || !slices.Equal(planner.changes, want) {
		t.Fatalf("after planning: calls = %d, applied = %d, changes = %+v", planner.calls, planner.applied, planner.changes)
	}
	if err := plan.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if planner.applied != 1 {
		t.Fatalf("applied = %d, want 1", planner.applied)
	}
}

func TestFilePatcherDoesNotApplyRefusedBatch(t *testing.T) {
	refused := errors.New("destination refused the second file")
	planner := &recordingPlanner{err: refused}
	patcher, err := NewFilePatcher("splice", planner)
	if err != nil {
		t.Fatal(err)
	}
	input := []FilePatch{
		{Target: Target{Path: "a.go"}, Content: Text("new"), Old: "old", Count: 1},
		{Target: Target{Path: "b.md"}, Content: Text(""), Old: "^old$", Regex: true, Count: -1},
	}
	_, err = patcher.Handle(t.Context(), tool.Call{Input: input})
	if !errors.Is(err, refused) {
		t.Fatalf("Handle error = %v, want %v", err, refused)
	}
	want := []FileChange{
		{Target: Target{Path: "a.go"}, Text: "new", Old: "old", Count: 1},
		{Target: Target{Path: "b.md"}, Text: "", Old: "^old$", Regex: true, Count: -1},
	}
	if planner.calls != 1 || planner.applied != 0 || !slices.Equal(planner.changes, want) {
		t.Fatalf("after refusal: calls = %d, applied = %d, changes = %+v", planner.calls, planner.applied, planner.changes)
	}
}

func TestFileCreatorCollectsRenderingFailures(t *testing.T) {
	planner := &recordingPlanner{}
	creator, err := NewFileCreator("emit", planner)
	if err != nil {
		t.Fatal(err)
	}
	first := errors.New("first template failed")
	second := errors.New("second template failed")
	_, err = creator.Plan(t.Context(), []FileCreation{
		{Target: Target{Path: "a"}, Content: contentFunc(func(context.Context, Target) (string, error) {
			return "partial output", first
		})},
		{Target: Target{Path: "b"}, Content: Text("rendered")},
		{Target: Target{Path: "c"}, Content: contentFunc(func(context.Context, Target) (string, error) {
			return "", second
		})},
	})
	if !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("Plan error = %v, want both failures", err)
	}
	if planner.calls != 0 || planner.applied != 0 {
		t.Fatalf("after rendering failed: calls = %d, applied = %d", planner.calls, planner.applied)
	}
}

func TestFileToolsRejectInvalidConstructionAndCall(t *testing.T) {
	planner := &recordingPlanner{}
	if _, err := NewFileCreator("", planner); err == nil {
		t.Fatal("NewFileCreator accepted an empty name")
	}
	if _, err := NewFilePatcher("splice", nil); err == nil {
		t.Fatal("NewFilePatcher accepted a nil planner")
	}
	creator, err := NewFileCreator("emit", planner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := creator.Handle(t.Context(), tool.Call{Input: []FilePatch{}}); err == nil {
		t.Fatal("Handle accepted input for another tool")
	}
	if planner.calls != 0 {
		t.Fatalf("planner calls after invalid input = %d", planner.calls)
	}
}
