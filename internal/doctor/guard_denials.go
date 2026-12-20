package doctor

import (
	"context"
	"fmt"
	"slices"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/types/check"
)

// recurringGuardDenialLimit bounds the activity window this reads. Doctor runs often and
// the trail is append-only, so an unbounded walk would grow without limit; a recurring
// pattern shows up well inside a window this size, and one that does not is not recurring.
const recurringGuardDenialLimit = 500

// checkRecurringGuardDenials reports guard denials an agent hit repeatedly, so the friction
// a workspace keeps causing is visible where every other workspace verdict already is.
//
// ADVICE, never a failure. A denial is the guard doing its job, and a recurring one may
// still be correct: the same wrong instinct repeated is a reader's habit, not a workspace
// defect. What is reportable is that it KEEPS happening, because that is the part no single
// session can see. This states the evidence only; choosing a destination is a human's job,
// and the magus-workspace-rules skill carries the method for choosing it.
func (r *runner) checkRecurringGuardDenials(ctx context.Context) check.Check {
	const name = "recurring-guard-denials"
	feedback, err := recorder.RecentGuardFeedback(ctx, r.cacheDir(), "", recurringGuardDenialLimit)
	if err != nil {
		return check.Check{
			Name:     name,
			Status:   check.OK,
			Evidence: check.EvidenceUnknown,
			Message:  "no readable activity trail, so nothing can be said about recurring denials",
		}
	}
	recurring := make([]recorder.GuardFeedback, 0, len(feedback))
	for _, item := range feedback {
		if item.NeedsReview() {
			recurring = append(recurring, item)
		}
	}
	if len(recurring) == 0 {
		return check.Check{Name: name, Status: check.OK, Message: "no guard denial has recurred across sessions"}
	}
	details := make([]string, 0, len(recurring))
	for _, c := range recurring {
		detail := fmt.Sprintf("%s on %s: %d denial(s) across %d session(s)", c.Rule, c.Tool, c.Denied, c.Sessions)
		if c.Rule == "raw-tool" {
			detail += fmt.Sprintf(", later magus run request observed in %d/%d sessions", c.FollowedSessions, c.Sessions)
		}
		details = append(details, detail)
	}
	slices.Sort(details)
	return check.Check{
		Name:     name,
		Status:   check.Advice,
		Evidence: check.EvidenceInferred,
		Message: fmt.Sprintf("%d guard rule(s) denied the same shape more than once; the friction is real whether the rule is right or the reader is",
			len(recurring)),
		Details: details,
	}
}
