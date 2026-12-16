package edit

import (
	"fmt"

	"github.com/egladman/magus/internal/describe"
	"github.com/egladman/magus/types"
)

// LoadRule is the rule a refusal from [LoadRefusals] carries.
const LoadRule = "workspace-load"

// LoadRefusals refuses a plan whose moves or removals take away a file a load file still
// imports after it, as [describe.ImportsAfter] reads it. edits holds each
// written file's planned bytes, nil for a removal. Each refusal names the import and the
// file whose edit belongs in the same plan. It is nil when nothing breaks.
func LoadRefusals(root string, moves []types.Move, removes []string, edits map[string][]byte) []types.Refusal {
	broken := describe.ImportsAfter(root, moves, removes, edits)
	if len(broken) == 0 {
		return nil
	}
	out := make([]types.Refusal, 0, len(broken))
	for _, b := range broken {
		out = append(out, loadRefusal(b))
	}
	return out
}

func loadRefusal(b describe.BrokenImport) types.Refusal {
	if b.Reason != "" {
		return types.Refusal{Path: b.File, Rule: LoadRule, Reason: fmt.Sprintf(
			"%s, so whether it imports a file this plan moves or removes, and the workspace stops loading, is unknown: fix it first, or plan its edit with this one", b.Reason)}
	}
	taken := "removes"
	if b.MovedTo != "" {
		taken = "moves to " + b.MovedTo
	}
	return types.Refusal{Path: b.File, Line: b.Line, Column: b.Column, Rule: LoadRule, Reason: fmt.Sprintf(
		"import %q reads %s, which this plan %s, and nothing else answers it, so the workspace would stop loading: add the splice\\replace of this import in %s to the same plan",
		b.Import, b.Source, taken, b.File)}
}
