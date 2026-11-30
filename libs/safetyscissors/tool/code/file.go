package code

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/egladman/magus/libs/safetyscissors/tool"
)

type FileCreation struct {
	Target  Target
	Content Content
}

type FilePatch struct {
	Target  Target
	Content Content
	Old     string
	Regex   bool
	Count   int
}

// FileChange carries rendered text to the planner. Create distinguishes an
// absent destination from a replacement that happens to have empty text.
type FileChange struct {
	Target Target
	Text   string
	Create bool
	Old    string
	Regex  bool
	Count  int
}

// FilePlan applies the entire batch or reports a failure. The destination is
// responsible for defending against changes between planning and application.
type FilePlan interface {
	Apply(context.Context) error
}

// FilePlanner prepares one batch without writing. It owns destination
// validation, authorization of the before and after states, and rollback.
type FilePlanner interface {
	PlanFiles(context.Context, []FileChange) (FilePlan, error)
}

// PrepareFileCreation renders one creation for a mixed batch.
func PrepareFileCreation(ctx context.Context, file FileCreation) (FileChange, error) {
	text, err := Render(ctx, file.Target, file.Content)
	if err != nil {
		return FileChange{}, err
	}
	return FileChange{Target: file.Target, Text: text, Create: true}, nil
}

// PrepareFilePatch renders one patch for a mixed batch.
func PrepareFilePatch(ctx context.Context, file FilePatch) (FileChange, error) {
	text, err := Render(ctx, file.Target, file.Content)
	if err != nil {
		return FileChange{}, err
	}
	return FileChange{
		Target: file.Target,
		Text:   text,
		Old:    file.Old,
		Regex:  file.Regex,
		Count:  file.Count,
	}, nil
}

type FileCreator struct {
	name    string
	planner FilePlanner
}

func NewFileCreator(name string, planner FilePlanner) (FileCreator, error) {
	if err := validateTool(name, planner); err != nil {
		return FileCreator{}, err
	}
	return FileCreator{name: name, planner: planner}, nil
}

func (creator FileCreator) Spec() tool.Spec {
	return tool.Spec{
		Name:        creator.name,
		Description: "Create a batch of files with the supplied content.",
		Effects:     []tool.Effect{"read", "write"},
	}
}

func (creator FileCreator) Plan(ctx context.Context, files []FileCreation) (FilePlan, error) {
	changes := make([]FileChange, 0, len(files))
	var problems []error
	for _, file := range files {
		change, err := PrepareFileCreation(ctx, file)
		if err != nil {
			problems = append(problems, fmt.Errorf("render %q: %w", file.Target.Path, err))
			continue
		}
		changes = append(changes, change)
	}
	return planFiles(ctx, creator.planner, changes, problems)
}

func (creator FileCreator) Handle(ctx context.Context, call tool.Call) (tool.Result, error) {
	files, ok := call.Input.([]FileCreation)
	if !ok {
		return tool.Result{}, fmt.Errorf("%s: expected []code.FileCreation, received %T", creator.name, call.Input)
	}
	plan, err := creator.Plan(ctx, files)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{}, plan.Apply(ctx)
}

type FilePatcher struct {
	name    string
	planner FilePlanner
}

func NewFilePatcher(name string, planner FilePlanner) (FilePatcher, error) {
	if err := validateTool(name, planner); err != nil {
		return FilePatcher{}, err
	}
	return FilePatcher{name: name, planner: planner}, nil
}

func (patcher FilePatcher) Spec() tool.Spec {
	return tool.Spec{
		Name:        patcher.name,
		Description: "Patch a batch of existing files with the supplied content.",
		Effects:     []tool.Effect{"read", "write"},
	}
}

func (patcher FilePatcher) Plan(ctx context.Context, files []FilePatch) (FilePlan, error) {
	changes := make([]FileChange, 0, len(files))
	var problems []error
	for _, file := range files {
		change, err := PrepareFilePatch(ctx, file)
		if err != nil {
			problems = append(problems, fmt.Errorf("render %q: %w", file.Target.Path, err))
			continue
		}
		changes = append(changes, change)
	}
	return planFiles(ctx, patcher.planner, changes, problems)
}

func (patcher FilePatcher) Handle(ctx context.Context, call tool.Call) (tool.Result, error) {
	files, ok := call.Input.([]FilePatch)
	if !ok {
		return tool.Result{}, fmt.Errorf("%s: expected []code.FilePatch, received %T", patcher.name, call.Input)
	}
	plan, err := patcher.Plan(ctx, files)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{}, plan.Apply(ctx)
}

var (
	_ tool.Handler = FileCreator{}
	_ tool.Handler = FilePatcher{}
)

func validateTool(name string, planner FilePlanner) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("tool name is required")
	}
	if planner == nil {
		return errors.New("file planner is required")
	}
	return nil
}

func planFiles(ctx context.Context, planner FilePlanner, changes []FileChange, problems []error) (FilePlan, error) {
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if planner == nil {
		return nil, errors.New("file planner is required")
	}
	plan, err := planner.PlanFiles(ctx, changes)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, errors.New("file planner returned no plan")
	}
	return plan, nil
}
