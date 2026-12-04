//go:build !wasm

package std

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/edit"
	"github.com/egladman/magus/types"
)

// SpliceDiff is splice\diff. It renders the tree as it reads now, so
// a file changed since the plan diffs as it would be written.
func SpliceDiff(ctx context.Context, plan types.Plan, opts types.DiffOptions) (types.Result[string], error) {
	if len(plan.Refused) > 0 {
		return types.Fail[string](editRefused(plan.Refused)), nil
	}
	if len(opts.Paths) > 0 {
		// TODO: not built. The preview becomes a summary, with the full
		// patch of each path named here.
		return types.Fail[string](editRefused([]types.Refusal{{
			Path: opts.Paths[0], Reason: "DiffOptions.paths is not built yet; leave paths unset to diff every file"}})), nil
	}
	contextLines := 3
	if opts.Context != nil {
		contextLines = *opts.Context
	}
	type contents struct{ before, after []byte }
	seen := map[string]contents{}
	capture := func(string) []edit.Option {
		return []edit.Option{edit.WithGrade(func(rel string, before, after []byte) (string, string) {
			seen[rel] = contents{before, after}
			return "", ""
		})}
	}
	if run := planEdits(ctx, plan.Changes, capture); len(run.refused) > 0 {
		return types.Fail[string](editRefused(run.refused)), nil
	}
	var b strings.Builder
	for _, rel := range slices.Sorted(maps.Keys(seen)) {
		c := seen[rel]
		patch, err := DiffUnified(ctx, string(c.before), string(c.after), rel, "edited", contextLines)
		if err != nil {
			return types.Fail[string](types.Diagnostic{Message: fmt.Sprintf("%s: no diff: %v", rel, err)}), nil
		}
		b.WriteString(patch)
	}
	return types.Ok(b.String()), nil
}
