package jobs

import (
	"context"
	"fmt"
	"os"

	"github.com/egladman/magus/libs/safetyscissors/job"
)

// noteNoAuthority says a fork stored row with no authority. The guard refuses
// its holder's work, and the forker hears it before the worker does.
func (s *Store) noteNoAuthority(row job.Job) {
	if row.Authority != "" {
		return
	}
	out := s.notices
	if out == nil {
		out = os.Stderr
	}
	cause := fmt.Sprintf("the version control at %q names no committed revision", s.root)
	if actor := s.Actor(); actor.Bound() {
		cause = fmt.Sprintf("its forker's row %s records none", actor.Lease)
	}
	fmt.Fprintf(out, "job: %s records no authority, so the guard refuses its holder's work: %s\n", row.ID, cause)
}

// committedRevision is the authority a fork records: the checkout's HEAD, with
// a dirty-patch digest when the tree is dirty. It is "" where no checkout or
// version control answers.
func (s *Store) committedRevision(ctx context.Context) string {
	token, err := s.CheckoutToken(ctx)
	if err != nil {
		return ""
	}
	return token
}

// AdvanceAuthority moves row id's Authority to the store checkout's HEAD and
// returns the row. [Location.Authorizer] decides who may, and a store with none
// refuses every advance with a [*job.RefusedError]. It fails on an undeclared
// row and where version control names no HEAD.
func (s *Store) AdvanceAuthority(ctx context.Context, id string) (job.Job, error) {
	head := s.committedRevision(ctx)
	if head == "" {
		return job.Job{}, fmt.Errorf("jobs: %s's authority cannot advance: the version control at %q names no committed revision", id, s.root)
	}
	return s.Mutate(ctx, id, job.AsAdvance, func(cur *job.Job, exists bool, _ int64) error {
		if !exists {
			return fmt.Errorf("jobs: %s is not declared, so it has no authority to advance", id)
		}
		cur.Authority = head
		return nil
	})
}
