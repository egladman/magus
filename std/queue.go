//go:build !wasm

package std

import (
	"context"
	"errors"

	"github.com/egladman/magus/types"
)

// QueueValidate is the validation `magus queue validate` runs, bound by cmd/magus. std
// cannot import the VCS and workspace openers it needs without a cycle. It reads the
// plan at planFile and resolves target in the workspace at dir first. Then it gates
// each candidate with `magus run <target>`. Nil in a binary that does not bind it.
var QueueValidate func(ctx context.Context, dir, planFile, target string) ([]types.CandidateVerdict, error)

// Mergequeue is the "mergequeue" host module: the merge queue's validation, as
// `magus queue validate` runs it.
var Mergequeue = Module{
	Name: "mergequeue",
	Doc:  "Validate a merge queue plan: build each change's candidate, stacked, and gate it with a magus target.",
	Methods: []Method{
		{
			Name: "validate",
			Doc:  "Build every candidate plan names, gate each with `magus run <target>` in its sandboxed box, and return one verdict per decided change. target must name a target of the workspace; a typo fails before any candidate is built. The value is the verdicts; a run that could not judge, or an unknown target, is the error.",
			Args: []Arg{
				{Name: "plan"},
				{Name: "target"},
			},
			Returns: []Ret{{Object: `result\Result::<[CandidateVerdict]>`}},
			Impl:    MergequeueValidate,
		},
	},
}

// MergequeueValidate is mergequeue\validate. planFile resolves against the context's
// working directory, which is also the workspace validated. Its binding hands the error
// to Buzz as the Result's, a diagnostic's code kept.
func MergequeueValidate(ctx context.Context, planFile, target string) ([]types.CandidateVerdict, error) {
	if QueueValidate == nil {
		return nil, errors.New("mergequeue\\validate: this binary binds no merge queue validation")
	}
	if target == "" {
		return nil, errors.New("mergequeue\\validate: target is empty: name the gate each candidate runs, such as ci")
	}
	dir, err := EffectiveCurrentWorkingDirectory(ctx)
	if err != nil {
		return nil, err
	}
	return QueueValidate(ctx, dir, resolvePath(ctx, planFile), target)
}
