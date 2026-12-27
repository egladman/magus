package doctor

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
)

// widthRuns is n full passing runs that each held slots and kept cores busy for wallMs.
func widthRuns(n, slots int, cores float64, wallMs int64) []forecast.Outcome {
	shape := forecast.NewShape(nil, nil)
	return slices.Repeat([]forecast.Outcome{{
		Result: forecast.OutcomePass, CPUMs: int64(cores * float64(wallMs)), DurationMs: wallMs,
		Slots: slots, Charms: shape.Charms, ArgsHash: shape.ArgsHash,
	}}, n)
}

// slotsCheck runs the check over the root project's build target, which declares
// slots, against a history of runs.
func slotsCheck(t *testing.T, slots int, runs ...[]forecast.Outcome) check.Check {
	t.Helper()
	h := forecast.History{
		Version:  forecast.HistoryVersion,
		Projects: map[string]map[string]forecast.Stats{".": {"magusfile/build": {RecentOutcomes: slices.Concat(runs...)}}},
	}
	return newRunner(writeHistory(t, h)).checkSlotsDeclarations(t.Context(), []*types.Project{
		projectWith(".", map[string]types.Target{"build": {Slots: slots}}),
	})
}

// The whole finding, since its job is the trade-off. Two widths sit side by side with
// what each cost, and the direction names no figure.
func TestSlotsDeclarationsReportsALooseCap(t *testing.T) {
	got := slotsCheck(t, 4, widthRuns(5, 2, 1.5, 40_000), widthRuns(12, 4, 2, 31_000))

	assert.Equal(t, check.Check{
		Name:    "slots-declarations",
		Status:  check.Advice,
		Message: fmt.Sprintf("1 target(s) hold slots their runs do not match; a slot one target holds is a slot every other target waits for (see %s)", types.CodeURL(types.SlotsDeclarationDrift)),
		Details: []string{fmt.Sprintf("%s build declares slots: 4 and its runs used 2.0 cores of the 4 they were granted: the cap is loose. Measured side by side: 2 slot(s) over 5 run(s): 40s wall, 1.5 cores, 80 slot-seconds; 4 slot(s) over 12 run(s): 31s wall, 2.0 cores, 124 slot-seconds. Lower or remove the declaration: admission already charges what the runs used, so the cap bounds nothing they reach", types.ProjectDisplayName(".", ".", ""))},
	}, got)
}

// A cap its runs keep busy is doing its job. With one width on record the check says
// a wider cap is untested, and predicts nothing.
func TestSlotsDeclarationsSaysAWiderCapIsUntested(t *testing.T) {
	got := slotsCheck(t, 2, widthRuns(6, 2, 2, 20_000))

	require.Len(t, got.Details, 1)
	assert.Contains(t, got.Details[0], "declares slots: 2 and its runs kept 2.0 cores busy: the cap is what holds it")
	assert.Contains(t, got.Details[0], "Every measured run held one width, so no other is compared: 2 slot(s) over 6 run(s): 20s wall, 2.0 cores, 40 slot-seconds")
	assert.Contains(t, got.Details[0], "No run held more, so a wider cap is untested here")
}

// Runs from before the cap show what more slots bought. A wider cap is argued for only
// where they cost the rest of the machine no more.
func TestSlotsDeclarationsWeighsWiderRunsBySlotSeconds(t *testing.T) {
	worth := slotsCheck(t, 2, widthRuns(4, 2, 2, 40_000), widthRuns(3, 4, 3.9, 18_000))
	require.Len(t, worth.Details, 1)
	assert.Contains(t, worth.Details[0], "the cap is what holds it")
	assert.Contains(t, worth.Details[0], "2 slot(s) over 4 run(s): 40s wall, 2.0 cores, 80 slot-seconds; 4 slot(s) over 3 run(s): 18s wall, 3.9 cores, 72 slot-seconds")
	assert.Contains(t, worth.Details[0], "Runs that held 4 slots cost no more slot-seconds, which is the case for a wider cap")

	costly := slotsCheck(t, 2, widthRuns(4, 2, 2, 40_000), widthRuns(3, 4, 3.9, 31_000))
	require.Len(t, costly.Details, 1)
	assert.Contains(t, costly.Details[0], "4 slot(s) over 3 run(s): 31s wall, 3.9 cores, 124 slot-seconds")
	assert.Contains(t, costly.Details[0], "Runs that held 4 slots cost more slot-seconds, so the time they saved was taken from every other target. Keep it as a cap")
}

// A width too few runs held is no evidence. It is neither printed beside the others
// nor argued from.
func TestSlotsDeclarationsLeavesOutAWidthTooFewRunsHeld(t *testing.T) {
	undeclared := slotsCheck(t, 0, widthRuns(22, 1, 4.8, 38_400), widthRuns(2, 2, 0.2, 8_600))
	require.Len(t, undeclared.Details, 1)
	assert.Contains(t, undeclared.Details[0], "Every measured run held one width, so no other is compared: 1 slot(s) over 22 run(s): 38.4s wall, 4.8 cores, 38 slot-seconds")
	assert.NotContains(t, undeclared.Details[0], "2 slot(s)")

	capped := slotsCheck(t, 2, widthRuns(4, 2, 2, 40_000), widthRuns(2, 4, 3.9, 18_000))
	require.Len(t, capped.Details, 1)
	assert.Contains(t, capped.Details[0], "No run held more, so a wider cap is untested here")
	assert.NotContains(t, capped.Details[0], "4 slot(s)")
}

// A tool that ignores its grant runs wider than its cap. Admission charges the cap, so
// the check is where the rest shows.
func TestSlotsDeclarationsReportsATargetPastItsCap(t *testing.T) {
	got := slotsCheck(t, 1, widthRuns(10, 1, 2, 30_000))

	require.Len(t, got.Details, 1)
	assert.Contains(t, got.Details[0], "declares slots: 1 and its runs used 2.0 cores: it exceeds its cap, which its tool does not follow")
	assert.Contains(t, got.Details[0], "remove the declaration so the charge follows what is measured")
}

func TestSlotsDeclarationsReportsAnUndeclaredTargetWiderThanItsGrant(t *testing.T) {
	got := slotsCheck(t, 0, widthRuns(5, 2, 4.5, 30_000))

	require.Len(t, got.Details, 1)
	assert.Contains(t, got.Details[0], "declares no slots and its runs used 4.5 cores on a grant of 2: its tool does not follow the grant")
	assert.Contains(t, got.Details[0], "Nothing to declare")
}

// Silence is the common answer, and each case here would be noise as a finding.
func TestSlotsDeclarationsStaysSilent(t *testing.T) {
	silent := func(why string, got check.Check) {
		t.Helper()
		assert.Equal(t, check.OK, got.Status, why)
		assert.Empty(t, got.Details, why)
	}
	silent("a cap its runs use most of", slotsCheck(t, 4, widthRuns(5, 4, 3, 30_000)))
	silent("an undeclared target inside its grant", slotsCheck(t, 0, widthRuns(5, 4, 3, 30_000)))
	silent("too few runs at any one width", slotsCheck(t, 4, widthRuns(2, 4, 1, 30_000), widthRuns(2, 2, 1, 30_000)))
	silent("runs too short to read a width from", slotsCheck(t, 4, widthRuns(5, 4, 1, 900)))
	silent("a cap narrower than every grant on record", slotsCheck(t, 2, widthRuns(5, 4, 3.9, 30_000)))
	silent("a climb still below the cap", slotsCheck(t, 8, widthRuns(5, 5, 4.8, 30_000)))
}

func TestSlotsDeclarationsWithNoHistory(t *testing.T) {
	got := newRunner(writeHistory(t, forecast.History{Version: forecast.HistoryVersion})).checkSlotsDeclarations(t.Context(), nil)

	assert.Equal(t, check.OK, got.Status)
	assert.Contains(t, got.Message, "no targets have run yet")
}
