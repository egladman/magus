package job

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/egladman/magus/libs/safetyscissors/access"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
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

// advanceRequest is one advance put to [authorityRules].
type advanceRequest = access.Request[job.Actor, job.Job, []job.Job]

// authorityRules are magus's rules for [job.ActAdvance]: the root advances any row, and
// an integrator each row its live row lists in Integrates. Any other caller is refused,
// since a worker moving its own authority approves its own work.
func authorityRules() (*access.RuleSet[job.Actor, job.Job, []job.Job], error) {
	root := func(_ context.Context, r advanceRequest) (bool, error) { return !r.Principal.Bound(), nil }
	integrator := func(_ context.Context, r advanceRequest) (bool, error) {
		return integrates(r.Principal, r.Target.ID, r.Detail), nil
	}
	neither := func(_ context.Context, r advanceRequest) (bool, error) {
		return r.Principal.Bound() && !integrates(r.Principal, r.Target.ID, r.Detail), nil
	}
	return access.New(access.Scope[job.Actor, job.Job, []job.Job]{
		Name: "magus",
		Acts: []access.Act{job.ActAdvance},
		Rules: []access.Rule[job.Actor, job.Job, []job.Job]{
			access.Permit("root-advances", job.ActAdvance, "the caller is the root, bound to no lease", root),
			access.Permit("integrator-advances", job.ActAdvance, "the caller's live row lists the row in integrates", integrator),
			access.Forbid("worker-advances", job.ActAdvance, verdict.Deny,
				"only the root advances a row's authority, or the integrator that lands it, and a worker that moved its own would approve its own work",
				neither).WithHint("ask your orchestrator to make this write"),
		},
	})
}

// integrates reports whether actor holds a live row whose Integrates lists id.
func integrates(actor job.Actor, id string, rows []job.Job) bool {
	if actor.Unstamped || actor.Lease == "" {
		return false
	}
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == actor.Lease })
	return i >= 0 && rows[i].State.Live() && slices.Contains(rows[i].Integrates, id)
}

// AdvanceAuthority moves row id's Authority to the store checkout's HEAD and
// returns the row. The root advances a row once it merges into the row's
// checkout, and the integrator each row it lands, from its landing checkout.
// Any other bound caller gets a [*job.RefusedError] (see [authorityRules]). It
// fails on an undeclared row and where version control names no HEAD.
func (s *Store) AdvanceAuthority(ctx context.Context, id string) (job.Job, error) {
	head := s.committedRevision(ctx)
	if head == "" {
		return job.Job{}, fmt.Errorf("job: %s's authority cannot advance: the version control at %q names no committed revision", id, s.root)
	}
	return s.Mutate(ctx, id, job.AsAdvance, func(cur *job.Job, exists bool, _ int64) error {
		if !exists {
			return fmt.Errorf("job: %s is not declared, so it has no authority to advance", id)
		}
		cur.Authority = head
		return nil
	})
}
