package guard

import (
	"context"
	"errors"
	"fmt"
)

// errNoAcceptedJudge is a leased call whose authority records no build accepted to judge
// it.
var errNoAcceptedJudge = errors.New("no accepted build is recorded to judge this lease")

// acceptedJudge says why no accepted build judges a call under authority. It runs nothing.
//
// Reading the record is not built, so every lease answers [errNoAcceptedJudge]. The chunk
// that builds it adds the judge's path as a result.
func (e HookEnv) acceptedJudge(_ context.Context, authority CallAuthority) (missing error) {
	if authority.Lease == "" {
		return errors.New("a call under no lease has no accepted judge: the session's binary judges it")
	}
	return fmt.Errorf("lease %s at %q: %w", authority.Lease, authority.Revision, errNoAcceptedJudge)
}
