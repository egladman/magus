package builtin

import (
	"context"
	"slices"

	"github.com/egladman/magus/libs/safetyscissors/access"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// advanceRequest is one advance put to [AdvanceRules].
type advanceRequest = access.Request[job.Actor, job.Job, []job.Job]

// AdvanceRules are magus's rules for [job.ActAdvance]: the root advances any row, and an
// integrator each row its live row lists in Integrates. Any other caller is refused, since
// a worker moving its own authority approves its own work.
func AdvanceRules() (*access.RuleSet[job.Actor, job.Job, []job.Job], error) {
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
