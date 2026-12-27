package jobs

import (
	"context"
	"fmt"

	"github.com/egladman/magus/types"
)

// authorityWorkspace is the workspace model recorded for authority with its judge. It holds the
// projects, targets and declared outputs a tree the judge cannot load is judged on.
//
// Recording it is not built, so every authority is refused.
func authorityWorkspace(_ context.Context, _ *Store, authority string) (types.WorkspaceRepository, error) { //nolint:ireturn // the workspace backing is chosen at runtime
	return nil, fmt.Errorf("jobs: no workspace model is recorded for %s", ShortRevision(authority))
}
