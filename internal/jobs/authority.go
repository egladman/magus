package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// RevisionHook is the checkout.bootstrap the magus.yaml at authority declares, read from that
// revision and never from the disk. A patch digest on authority is ignored. It is "" when
// none is declared, and an error when the revision does not hold the declared script.
func (s *Store) RevisionHook(ctx context.Context, authority string) (string, error) {
	rev, _ := types.ParseCheckpointToken(authority)
	switch {
	case rev == "":
		return "", errors.New("jobs: no authority to read the bootstrap hook at")
	case s.root == "":
		return "", errors.New("jobs: this job store has no checkout to read a revision in")
	}
	driver, why := resolveDriver(ctx, s.root)
	if driver == nil {
		return "", errors.New(why)
	}
	for _, name := range []string{config.Filename, config.DottedFilename} {
		data, err := driver.ReadFileAt(ctx, s.root, rev, name)
		if errors.Is(err, vcs.ErrObjectMissing) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("jobs: read %s at %s: %w", name, ShortRevision(rev), err)
		}
		hook := config.ParseCheckout([]byte(data)).Bootstrap
		if hook == "" {
			return "", nil
		}
		if _, err := driver.ReadFileAt(ctx, s.root, rev, hook); err != nil {
			return "", fmt.Errorf("jobs: %s at %s declares checkout.bootstrap %s, which that revision does not hold: %w", name, ShortRevision(rev), hook, err)
		}
		return hook, nil
	}
	return "", nil
}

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
	return committedRevisionAt(ctx, s.root)
}

// committedRevisionAt is [Store.committedRevision] for the checkout at dir.
func committedRevisionAt(ctx context.Context, dir string) string {
	token, err := (&Store{storeConfig: storeConfig{root: dir}}).CheckoutToken(ctx)
	if err != nil {
		return ""
	}
	return token
}

// advanceToCheckout moves row's Authority to the committed revision of dir. Where that
// cannot be read, or the advance is refused, the row keeps its own and a notice says why.
func (s *Store) advanceToCheckout(ctx context.Context, row job.Job, dir string) (job.Job, error) {
	head := committedRevisionAt(ctx, dir)
	switch head {
	case "":
		s.noteKeptAuthority(row, dir, "the version control there names no committed revision")
		return row, nil
	case row.Authority:
		return row, nil
	}
	advanced, err := s.writeAuthority(ctx, row.ID, head)
	var refused *job.RefusedError
	switch {
	case errors.As(err, &refused):
		s.noteKeptAuthority(row, dir, refused.Verdict.Reason)
		return row, nil
	case err != nil:
		return row, err
	}
	return advanced, nil
}

func (s *Store) noteKeptAuthority(row job.Job, dir, cause string) {
	out := s.notices
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintf(out, "job: %s is bound to %s and keeps the authority %q, not that checkout's: %s\n", row.ID, dir, row.Authority, cause)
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
	return s.writeAuthority(ctx, id, head)
}

func (s *Store) writeAuthority(ctx context.Context, id, head string) (job.Job, error) {
	return s.Mutate(ctx, id, job.AsAdvance, func(cur *job.Job, exists bool, _ int64) error {
		if !exists {
			return fmt.Errorf("jobs: %s is not declared, so it has no authority to advance", id)
		}
		cur.Authority = head
		return nil
	})
}
