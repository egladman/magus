package doctor

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
)

const (
	// slotRunsFloor is how many runs one grant needs before it is judged: the count
	// admission asks before it sizes a claim from runs.
	slotRunsFloor = 3

	// overGrantRatio is how far past its grant a target's width reaches before its tool
	// is said to ignore the grant. A tool that follows one still starts a few threads
	// beside its workers.
	overGrantRatio = 1.25

	// looseCapRatio is the share of a cap its runs may use before the cap is called
	// loose. Above half, the slots a lower cap would free are few.
	looseCapRatio = 0.5
)

// checkSlotsDeclarations is MGS1085: a target whose `slots` cap and measured width
// disagree. Advice, never a failure. Each finding prints what the slots cost and what
// they bought, since a faster target is not a faster build.
func (r *runner) checkSlotsDeclarations(ctx context.Context, projects []*types.Project) check.Check {
	const name = "slots-declarations"

	var h forecast.History
	if err := h.Load(ctx, r.opts.cfg.HistoryPath); err != nil {
		return historyUnreadableCheck(name, err)
	}
	if len(h.Projects) == 0 {
		return check.Check{
			Name: name, Status: check.OK,
			Message: "no targets have run yet, so there is nothing to compare slots against",
		}
	}

	runs := h.MeasuredRuns()
	var details []string
	for _, p := range projects {
		label := types.ProjectDisplayName(p.Path, p.Name, p.Dir)
		for target, grants := range runs.Grants(p.Path) {
			if d := gradeSlots(label, target, p.TargetPolicies[target].Slots, grants); d != "" {
				details = append(details, d)
			}
		}
	}

	if len(details) == 0 {
		return check.Check{
			Name: name, Status: check.OK,
			Message: "every measured target's slots agree with the width its runs used",
		}
	}
	slices.Sort(details)
	return check.Check{
		Name:   name,
		Status: check.Advice,
		Message: fmt.Sprintf(
			"%d target(s) hold slots their runs do not match; a slot one target holds is a slot every other target waits for (see %s)",
			len(details), types.CodeURL(types.SlotsDeclarationDrift)),
		Details: details,
	}
}

// gradeSlots renders the finding for one target, or "" when its slots and its runs
// agree. It judges the widest grant enough runs held. A grant wider than the cap
// predates it, and is evidence only.
func gradeSlots(project, target string, declared int, grants []forecast.GrantRuns) string {
	// Fewer runs than admission sizes a claim from are no evidence, at any width.
	grants = slices.DeleteFunc(slices.Clone(grants), func(g forecast.GrantRuns) bool { return g.Runs < slotRunsFloor })
	var widest forecast.GrantRuns
	for _, g := range slices.Backward(grants) {
		if declared == 0 || g.Slots <= declared {
			widest = g
			break
		}
	}
	// A short run's CPU over wall time says more about process startup than width.
	if widest.Runs == 0 || time.Duration(widest.WallMs)*time.Millisecond < measuredFloor {
		return ""
	}
	verdict, advice := slotsVerdict(declared, widest, grants)
	if verdict == "" {
		return ""
	}
	return fmt.Sprintf("%s %s %s. %s. %s", project, target, verdict, slotsEvidence(grants), advice)
}

// slotsVerdict is what widest says about a cap of declared slots, 0 for none, and the
// direction it argues for. The advice names no figure to commit: one machine's width
// is not another's.
func slotsVerdict(declared int, widest forecast.GrantRuns, grants []forecast.GrantRuns) (verdict, advice string) {
	cores := float64(widest.CPUMilli) / 1000
	switch {
	case declared == 0 && cores > overGrantRatio*float64(widest.Slots):
		return fmt.Sprintf("declares no slots and its runs used %.1f cores on a grant of %d: its tool does not follow the grant", cores, widest.Slots),
			"Nothing to declare: admission sizes the next claim from what the runs used. To run it narrower, pass the grant to the tool"
	case declared == 0:
		return "", ""
	case cores > overGrantRatio*float64(declared):
		return fmt.Sprintf("declares slots: %d and its runs used %.1f cores: it exceeds its cap, which its tool does not follow", declared, cores),
			"Admission charges the cap and never more, so the machine carries the rest uncounted. Pass the grant to the tool, or remove the declaration so the charge follows what is measured"
	case widest.Slots == declared && widest.Saturated():
		return fmt.Sprintf("declares slots: %d and its runs kept %.1f cores busy: the cap is what holds it", declared, cores),
			raiseAdvice(widest, grants)
	case !widest.Saturated() && math.Ceil(cores) <= looseCapRatio*float64(declared):
		return fmt.Sprintf("declares slots: %d and its runs used %.1f cores of the %d they were granted: the cap is loose", declared, cores, widest.Slots),
			"Lower or remove the declaration: admission already charges what the runs used, so the cap bounds nothing they reach"
	}
	return "", ""
}

// raiseAdvice is the advice for a cap its runs saturate. It argues for a wider cap only
// from runs that held one, and says so when history has none.
func raiseAdvice(capped forecast.GrantRuns, grants []forecast.GrantRuns) string {
	wider := grants[len(grants)-1]
	switch {
	case wider.Slots <= capped.Slots:
		return "No run held more, so a wider cap is untested here. Keep it as a cap, or raise it to measure and keep the wider figure only if its slot-seconds do not rise"
	case wider.SlotSeconds() <= capped.SlotSeconds():
		return fmt.Sprintf("Runs that held %d slots cost no more slot-seconds, which is the case for a wider cap", wider.Slots)
	}
	return fmt.Sprintf("Runs that held %d slots cost more slot-seconds, so the time they saved was taken from every other target. Keep it as a cap", wider.Slots)
}

// slotsEvidence renders what each grant cost and bought, narrowest first. It never
// predicts a width history does not hold.
func slotsEvidence(grants []forecast.GrantRuns) string {
	rows := make([]string, len(grants))
	for i, g := range grants {
		wall := time.Duration(g.WallMs) * time.Millisecond
		rows[i] = fmt.Sprintf("%d slot(s) over %d run(s): %s wall, %.1f cores, %.0f slot-seconds",
			g.Slots, g.Runs, wall.Round(100*time.Millisecond), float64(g.CPUMilli)/1000, g.SlotSeconds())
	}
	if len(rows) == 1 {
		return "Every measured run held one width, so no other is compared: " + rows[0]
	}
	return "Measured side by side: " + strings.Join(rows, "; ")
}
