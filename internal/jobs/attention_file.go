package jobs

import (
	"context"
	"errors"

	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/job"
)

// AttentionCaller is who emitted, as the guard's hook envelope and the job store's
// binding say. Lease is the job the caller holds, empty for none, and LeaseFrom how
// magus learned it.
type AttentionCaller struct {
	Origin    job.Origin
	Lease     string
	LeaseFrom job.LeaseSource
}

var errFilingNotBuilt = errors.New("filing an emission is not built yet, so it stays listed as unverified")

// FileEmitted is to file the emission a nonce names on its caller's behalf. The function
// resolves the output refs a withdrawal cites. Every call is refused and leaves the
// emission listed.
//
// TODO: file it through raiseAttention and withdrawAttention.
func FileEmitted(_ context.Context, _ Location, _ string, _ AttentionCaller, _ func(context.Context, string) (job.CapturedRun, error)) (sessions.AttentionRequest, error) {
	return sessions.AttentionRequest{}, errFilingNotBuilt
}
