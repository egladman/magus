//go:build !wasm

package std

import (
	"context"
	"errors"
	"strings"

	"github.com/egladman/magus/libs/safetyscissors/tool/code"
	"github.com/egladman/magus/libs/spell"
	emit "github.com/egladman/magus/template"
	"github.com/egladman/magus/types"
)

type templateContent struct {
	template types.Template
	index    map[string]spell.LanguageEncodings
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

// renderedText renders c's template as the text of c.Path, through the
// code tool that prepares the same creation or patch for any host.
func renderedText(ctx context.Context, c types.SpliceChange, index map[string]spell.LanguageEncodings) (string, []types.Refusal) {
	target := code.Target{Path: c.Path}
	content := templateContent{c.Template, index}
	var prepared code.FileChange
	var err error
	if c.Kind == types.ChangeCreate {
		prepared, err = code.PrepareFileCreation(ctx, code.FileCreation{Target: target, Content: content})
	} else {
		prepared, err = code.PrepareFilePatch(ctx, code.FilePatch{Target: target, Content: content, Old: c.Old, Count: 1})
	}
	if err != nil {
		var failure templateFailure
		if errors.As(err, &failure) {
			return "", renderRefusals(c.Path, c.Template, failure.problems)
		}
		return "", []types.Refusal{{Path: c.Path, Reason: err.Error()}}
	}
	return prepared.Text, nil
}

// spliceChange reads a prepared file change as a creation or a
// replacement. The code tool counts 1 or -1 and flags a pattern.
func spliceChange(c code.FileChange) types.SpliceChange {
	if c.Create {
		return types.SpliceChange{Kind: types.ChangeCreate, Path: c.Target.Path, New: c.Text}
	}
	out := types.SpliceChange{
		Kind: types.ChangeReplace, Path: c.Target.Path, Old: c.Old, New: c.Text,
		Count: types.ReplaceOnce, Syntax: types.MatchLiteral,
	}
	if c.Count == -1 {
		out.Count = types.ReplaceEvery
	}
	if c.Regex {
		out.Syntax = types.MatchRegex
	}
	return out
}

// preparable reports a change the code tool's file changes can carry:
// a plain creation, or a valid replacement in one file.
func preparable(c types.SpliceChange) bool {
	switch c.Kind {
	case types.ChangeCreate:
		return c.Mode == "" && c.Old == "" && c.Count == "" && c.Syntax == ""
	case types.ChangeReplace:
		return len(c.Paths) == 0 &&
			(c.Count == types.ReplaceOnce || c.Count == types.ReplaceEvery) &&
			(c.Syntax == types.MatchLiteral || c.Syntax == types.MatchRegex)
	case types.ChangeRemove, types.ChangeMove, types.ChangeRename, types.ChangePatch, types.ChangeFix, types.ChangeJSONPatch:
	}
	return false
}

func planLiteralChanges(ctx context.Context, changes []types.SpliceChange) types.Plan {
	files := make([]code.FileChange, 0, len(changes))
	for _, c := range changes {
		if !preparable(c) {
			// The planner places or refuses every other change itself.
			return resolveFileChanges(ctx, changes)
		}
		target := code.Target{Path: c.Path}
		var f code.FileChange
		var err error
		if c.Kind == types.ChangeCreate {
			f, err = code.PrepareFileCreation(ctx, code.FileCreation{Target: target, Content: code.Text(c.New)})
		} else {
			count := 1
			if c.Count == types.ReplaceEvery {
				count = -1
			}
			f, err = code.PrepareFilePatch(ctx, code.FilePatch{
				Target: target, Content: code.Text(c.New), Old: c.Old, Regex: c.Syntax == types.MatchRegex, Count: count,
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
type workspaceFilePlan struct{ plan types.Plan }

// The Buzz plan carries every refusal so callers can present them individually.
type refusedFilePlan struct{ plan types.Plan }

func (r refusedFilePlan) Error() string { return editRefused(r.plan.Refused).Message }

func resolvePreparedFiles(ctx context.Context, files []code.FileChange) types.Plan {
	var planner code.FilePlanner = workspaceFilePlanner{}
	result, err := planner.PlanFiles(ctx, files)
	if err != nil {
		var refusal refusedFilePlan
		if errors.As(err, &refusal) {
			return refusal.plan
		}
		return refusedPlan(nil, []types.Refusal{{Reason: err.Error()}})
	}
	preview, ok := result.(workspaceFilePlan)
	if !ok {
		return refusedPlan(nil, []types.Refusal{{Reason: "the workspace file planner returned an unknown plan"}})
	}
	return preview.plan
}

//nolint:ireturn // The shared FilePlanner contract lets each host own its prepared plan.
func (workspaceFilePlanner) PlanFiles(ctx context.Context, files []code.FileChange) (code.FilePlan, error) {
	changes := make([]types.SpliceChange, len(files))
	for i, file := range files {
		changes[i] = spliceChange(file)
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
