package job

import (
	"context"

	"github.com/egladman/magus/libs/safetyscissors/access"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// Authorizer decides the acts a store leaves to its caller, as [log/slog.Handler] does
// for a Logger's output. [*access.RuleSet] satisfies it. The store refuses an act with
// no Authorizer given; see [WithAuthorizer].
type Authorizer interface {
	// Authorize answers whether r's Principal may do r's Act to its Target, the stored
	// row, with Detail holding every stored row. A deny or an ask refuses the write, and
	// an error fails it.
	Authorize(ctx context.Context, r access.Request[Actor, Job, []Job]) (verdict.Verdict, error)
}

// ActAdvance is the [AsAdvance] write: moving a row's Authority after a fork.
const ActAdvance access.Act = "advance-authority"

// authorizeAdvance asks the store's Authorizer whether actor may advance row id, which
// prev is.
func (s *Store) authorizeAdvance(ctx context.Context, actor Actor, id string, prev Job, rows []Job) error {
	if s.authorizer == nil {
		return &RefusedError{Lease: id, Actor: actor, Verdict: verdict.Verdict{
			Decision: verdict.Deny,
			Reason:   "no Authorizer grades an advance on this store, so none is accepted",
			Hint:     "open the store with WithAuthorizer",
		}}
	}
	v, err := s.authorizer.Authorize(ctx, access.Request[Actor, Job, []Job]{Principal: actor, Act: ActAdvance, Target: prev, Detail: rows})
	if err != nil {
		return err
	}
	if v.Decision == "" || v.Decision == verdict.Defer || v.Decision == verdict.Advise {
		return nil
	}
	return &RefusedError{Lease: id, Actor: actor, Verdict: v}
}
