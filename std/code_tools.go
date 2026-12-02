//go:build !wasm

package std

import (
	"context"
	"errors"
	"strings"

	"github.com/egladman/magus/libs/safetyscissors/tool/code"
	"github.com/egladman/magus/spells"
	emit "github.com/egladman/magus/template"
	"github.com/egladman/magus/types"
)

type templateContent struct {
	template types.Template
	index    map[string]spells.LanguageEncodings
}

type templateFailure struct{ problems emit.Problems }

func (e templateFailure) Error() string { return strings.Join(e.problems.Lines("template"), "\n") }

func (t templateContent) Text(_ context.Context, target code.Target) (string, error) {
	out, problems := emit.Render(fromBuzz(t.template), target.Path, t.index)
	if len(problems) > 0 {
		return "", templateFailure{problems}
	}
	return out, nil
}

func prepareTemplateCreation(ctx context.Context, file types.EmitFile, index map[string]spells.LanguageEncodings) (types.EditChange, []types.EditRefusal) {
	change, err := code.PrepareFileCreation(ctx, code.FileCreation{
		Target:  code.Target{Path: file.Path},
		Content: templateContent{file.Template, index},
	})
	if err != nil {
		var failure templateFailure
		if errors.As(err, &failure) {
			return types.EditChange{}, renderRefusals(file, failure.problems)
		}
		return types.EditChange{}, []types.EditRefusal{{Path: file.Path, Reason: err.Error()}}
	}
	return editChange(change), nil
}

// EmitPatch renders a replacement for its destination and describes one literal replacement.
func EmitPatch(ctx context.Context, path, old string, replacement types.Template) (types.Result[types.EditChange], error) {
	index, missing := encodingIndex(ctx)
	if missing != nil {
		return types.Fail[types.EditChange](*missing), nil
	}
	change, err := code.PrepareFilePatch(ctx, code.FilePatch{
		Target: code.Target{Path: path}, Content: templateContent{replacement, index},
		Old: old, Count: 1,
	})
	if err != nil {
		var failure templateFailure
		if errors.As(err, &failure) {
			return types.Fail[types.EditChange](types.Diagnostic{
				Code: string(failure.problems[0].Code), URL: types.CodeURL(failure.problems[0].Code),
				Message: strings.Join(failure.problems.Lines(templateName(replacement)), "\n"),
			}), nil
		}
		return types.Fail[types.EditChange](types.Diagnostic{Message: err.Error()}), nil
	}
	return types.Ok(editChange(change)), nil
}

func editChange(c code.FileChange) types.EditChange {
	return types.EditChange{Path: c.Target.Path, New: c.Text, Old: c.Old, Count: c.Count, Create: c.Create, Regex: c.Regex}
}

func planLiteralChanges(ctx context.Context, changes []types.EditChange) types.EditPlan {
	files := make([]code.FileChange, 0, len(changes))
	for _, c := range changes {
		if c.Remove {
			// A removal renders no template, so the code planner has nothing to prepare.
			return resolveFileChanges(ctx, changes)
		}
		target := code.Target{Path: c.Path}
		var f code.FileChange
		var err error
		if c.Create {
			f, err = code.PrepareFileCreation(ctx, code.FileCreation{Target: target, Content: code.Text(c.New)})
			f.Old, f.Regex, f.Count = c.Old, c.Regex, c.Count
		} else {
			f, err = code.PrepareFilePatch(ctx, code.FilePatch{
				Target: target, Content: code.Text(c.New), Old: c.Old, Regex: c.Regex, Count: c.Count,
			})
		}
		if err != nil {
			// Literal content can only fail for a bad path or cancellation.
			// Let splice report that alongside its other batch diagnostics.
			return resolveFileChanges(ctx, changes)
		}
		files = append(files, f)
	}
	return resolvePreparedFiles(ctx, files)
}

type workspaceFilePlanner struct{}
type workspaceFilePlan struct{ plan types.EditPlan }

// The Buzz plan carries every refusal so callers can present them individually.
type refusedFilePlan struct{ plan types.EditPlan }

func (r refusedFilePlan) Error() string { return editRefused(r.plan.Refused).Message }

func resolvePreparedFiles(ctx context.Context, files []code.FileChange) types.EditPlan {
	var planner code.FilePlanner = workspaceFilePlanner{}
	result, err := planner.PlanFiles(ctx, files)
	if err != nil {
		var refusal refusedFilePlan
		if errors.As(err, &refusal) {
			return refusal.plan
		}
		return refusedPlan(nil, []types.EditRefusal{{Reason: err.Error()}})
	}
	preview, ok := result.(workspaceFilePlan)
	if !ok {
		return refusedPlan(nil, []types.EditRefusal{{Reason: "the workspace file planner returned an unknown plan"}})
	}
	return preview.plan
}

//nolint:ireturn // The shared FilePlanner contract lets each host own its prepared plan.
func (workspaceFilePlanner) PlanFiles(ctx context.Context, files []code.FileChange) (code.FilePlan, error) {
	changes := make([]types.EditChange, len(files))
	for i, file := range files {
		changes[i] = editChange(file)
	}
	plan := resolveFileChanges(ctx, changes)
	if len(plan.Refused) > 0 {
		return nil, refusedFilePlan{plan}
	}
	return workspaceFilePlan{plan}, nil
}

func (p workspaceFilePlan) Apply(ctx context.Context) error {
	result := applyPlan(ctx, p.plan)
	if result.Error != nil {
		return errors.New(result.Error.Message)
	}
	return nil
}
