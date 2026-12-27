package magus

import (
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/broker"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/sys/mem"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// TestSlotPressureNudge pins every reason the nudge stays silent, beside the one case
// where it speaks.
func TestSlotPressureNudge(t *testing.T) {
	pressured := slotPressure{
		waited: 41*time.Second + 300*time.Millisecond, width: 8, aggressiveWidth: 16,
		profile: types.ProfileBalanced,
	}
	with := func(edit func(*slotPressure)) slotPressure {
		p := pressured
		edit(&p)
		return p
	}
	got := map[string]string{
		"pressured":        pressured.nudge(),
		"explicit":         with(func(p *slotPressure) { p.explicitConcurrency = true }).nudge(),
		"aggressive":       with(func(p *slotPressure) { p.profile = types.ProfileAggressive }).nudge(),
		"no idle cores":    with(func(p *slotPressure) { p.aggressiveWidth = 8 }).nudge(),
		"under the floor":  with(func(p *slotPressure) { p.waited = slotWaitFloor - time.Millisecond }).nudge(),
		"at the floor":     with(func(p *slotPressure) { p.waited = slotWaitFloor }).nudge(),
		"conservative too": with(func(p *slotPressure) { p.profile = types.ProfileConservative; p.width = 4 }).nudge(),
	}
	assert.Equal(t, map[string]string{
		"pressured":        "this run waited 41s for slots; concurrency_profile: aggressive would have given it 16",
		"explicit":         "",
		"aggressive":       "",
		"no idle cores":    "",
		"under the floor":  "",
		"at the floor":     "this run waited 15s for slots; concurrency_profile: aggressive would have given it 16",
		"conservative too": "this run waited 41s for slots; concurrency_profile: aggressive would have given it 16",
	}, got)
}

// The memory budget and slot width these tests pin. slotsForPolicy takes both as
// arguments, so nothing here depends on the machine running the suite: 16384 MiB over
// 4 slots is 4096 MiB a slot.
const (
	testBudget   = 4
	testBudgetMB = 16384
	perSlotMB    = 4096
)

// The cases that must behave exactly as they did before memory was declarable.
// This is the whole safety argument for converting in buildStep rather than only
// where someone opted in: an undeclared target, an unmeasurable host, and an
// unlimited budget all keep the caller's own Slots untouched.
func TestSlotsForPolicyIsInertWithoutADeclaration(t *testing.T) {
	assert.Equal(t, 0, slotsForPolicy(0, 0, testBudget, testBudgetMB, false), "nothing declared")
	assert.Equal(t, 3, slotsForPolicy(3, 0, testBudget, testBudgetMB, false), "slots declared, memory not")
	assert.Equal(t, 2, slotsForPolicy(2, 8192, 0, testBudgetMB, false), "unlimited budget has nothing to throttle against")
	assert.Equal(t, 2, slotsForPolicy(2, -1, testBudget, testBudgetMB, false), "a negative declaration is not a claim")
	assert.Equal(t, 2, slotsForPolicy(2, 8192, testBudget, 0, false), "an unmeasurable host is not a budget")
}

// The broker holds memory in megabytes beside its own slots, so a brokered claim's
// slots are its CPU and never grow with its memory.
func TestSlotsForPolicyLeavesSlotsAloneUnderTheBroker(t *testing.T) {
	assert.Equal(t, 0, slotsForPolicy(0, perSlotMB*3, testBudget, testBudgetMB, true), "memory alone takes one slot")
	assert.Equal(t, 2, slotsForPolicy(2, 160_000, testBudget, testBudgetMB, true), "declared slots stand")
}

// One slot is worth the memory budget over the width, not the host over the width:
// 24 GiB usable is an 18432 MiB balanced budget, 2304 MiB a slot at width 8, where the
// host would make it 3072.
func TestSlotsForPolicyDividesTheBudgetNotTheHost(t *testing.T) {
	budgetMB := mem.BudgetMB(24<<30, types.ProfileBalanced)
	assert.Equal(t, 2, slotsForPolicy(0, 3072, 8, budgetMB, false))
	assert.Equal(t, 1, slotsForPolicy(0, 2304, 8, budgetMB, false))
}

// The conversion itself, against a pinned budget.
func TestSlotsForPolicyConvertsMemoryToShares(t *testing.T) {
	assert.Equal(t, 1, slotsForPolicy(0, perSlotMB, testBudget, testBudgetMB, false), "exactly one share")
	assert.Equal(t, 2, slotsForPolicy(0, perSlotMB*2, testBudget, testBudgetMB, false), "exactly two shares")
	assert.Equal(t, 3, slotsForPolicy(0, perSlotMB*2+1, testBudget, testBudgetMB, false),
		"a share and a megabyte must round UP: rounding down admits a peer against memory already claimed")
	assert.Equal(t, 1, slotsForPolicy(0, 1, testBudget, testBudgetMB, false), "a small claim is still one slot")
}

// Both spellings given: the larger wins, because they are claims about the same
// resource and the safe reading of a disagreement is the conservative one.
func TestSlotsForPolicyTakesTheLargerClaim(t *testing.T) {
	assert.Equal(t, 3, slotsForPolicy(3, perSlotMB, testBudget, testBudgetMB, false), "slots=3 beats memory worth 1")
	assert.Equal(t, 3, slotsForPolicy(1, perSlotMB*3, testBudget, testBudgetMB, false), "memory worth 3 beats slots=1")
}

// A declaration larger than the whole budget resolves to more slots than exist.
// Deliberately not clamped here: the limiter already clamps to its capacity, and
// clamping twice would hide a target that cannot fit at all.
func TestSlotsForPolicyDoesNotClampAnImpossibleClaim(t *testing.T) {
	assert.Greater(t, slotsForPolicy(0, 160_000, testBudget, testBudgetMB, false), testBudget,
		"a claim bigger than the budget must not silently look satisfiable")
}

// chainProject builds a project whose targets carry policies and ctx.needs chains.
func chainProject(path string, policies map[string]types.Target, chains map[string][]types.ChainStep) *types.Project {
	return &types.Project{Path: path, TargetPolicies: policies, TargetChains: chains}
}

// A declaration bounds the target's own body. Each ctx.needs member claims
// for itself while its composer lends, so no member's figure reaches it.
func TestDeclaredClaimIsTheTargetsOwn(t *testing.T) {
	p := chainProject(".",
		map[string]types.Target{"test": {MemoryMB: 10240}, "ci": {MemoryMB: 512}},
		map[string][]types.ChainStep{"ci": types.Needs("lint", "test"), "check": types.Needs("test")})

	mb, from := declaredClaim(t, p, "ci")
	assert.Equal(t, 512, mb)
	assert.Equal(t, "ci", from)

	mb, from = declaredClaim(t, p, "check")
	assert.Zero(t, mb, "check composes test and declares nothing itself")
	assert.Empty(t, from)
}

// declaredClaim is the claim buildStep gives a step before a run sizes it.
func declaredClaim(t *testing.T, p *types.Project, target string) (int, string) {
	t.Helper()
	var step cache.Step
	(&Magus{}).sizeClaim(t.Context(), &step, p, target, nil)
	require.NoError(t, step.ClaimErr)
	return step.MemoryMB, step.MemoryDeclaredBy
}

// builtinSlots is the built-in default's claim under a budget of capacity slots.
func builtinSlots(capacity int) int {
	return min(max(2, runtime.NumCPU()/4), capacity)
}

const mib = int64(1) << 20

func TestSizeMemoryClaim(t *testing.T) {
	cases := []struct {
		name       string
		declaredMB int
		same, all  forecast.Measurement
		wantMB     int
		wantSizing budget.Sizing
	}{
		{
			name:       "measured runs of this shape undercut the declaration",
			declaredMB: 10240,
			same:       forecast.Measurement{Value: 4703 * mib, Runs: 54},
			all:        forecast.Measurement{Value: 5000 * mib, Runs: 80},
			wantMB:     4703, // the highest peak, with no margin
			wantSizing: budget.Sizing{Samples: 54},
		},
		{
			name:       "the declaration caps a measurement above it",
			declaredMB: 4096,
			same:       forecast.Measurement{Value: 5000 * mib, Runs: 10},
			wantMB:     4096,
		},
		{
			name:       "a shape never run falls back to every run of the target",
			declaredMB: 10240,
			all:        forecast.Measurement{Value: 4000 * mib, Runs: 10},
			wantMB:     4000,
			wantSizing: budget.Sizing{Samples: 10, AnyShape: true},
		},
		{
			name:       "a shape with too few runs falls back too, even to a larger peak",
			declaredMB: 10240,
			same:       forecast.Measurement{Value: 100 * mib, Runs: minMeasuredRuns - 1},
			all:        forecast.Measurement{Value: 4000 * mib, Runs: 10},
			wantMB:     4000,
			wantSizing: budget.Sizing{Samples: 10, AnyShape: true},
		},
		{
			name:       "too few runs of any shape keeps the declaration",
			declaredMB: 10240,
			same:       forecast.Measurement{Value: 100 * mib, Runs: 1},
			all:        forecast.Measurement{Value: 100 * mib, Runs: minMeasuredRuns - 1},
			wantMB:     10240,
		},
		{
			name:       "no history keeps the declaration",
			declaredMB: 10240,
			wantMB:     10240,
		},
		{
			name:       "an undeclared target claims its measured peak, with no ceiling",
			same:       forecast.Measurement{Value: 9000 * mib, Runs: minMeasuredRuns},
			wantMB:     9000,
			wantSizing: budget.Sizing{Samples: minMeasuredRuns},
		},
		{
			name: "an undeclared target with too few runs claims nothing",
			same: forecast.Measurement{Value: 9000 * mib, Runs: minMeasuredRuns - 1},
			all:  forecast.Measurement{Value: 9000 * mib, Runs: minMeasuredRuns - 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			curve := budget.Profile{Runs: minMeasuredRuns}
			mb, sizing, _ := sizeMemoryClaim("test", tc.declaredMB, tc.same, tc.all, forecast.Measurement{}, curve)
			assert.Equal(t, tc.wantMB, mb)
			assert.Equal(t, tc.wantSizing, sizing)
		})
	}
}

// A measured claim whose shape has too few curves is its peak held flat, and says so
// in the words a refusal prints. One with enough carries its curve, every
// bucket under the declaration ceiling.
func TestSizeMemoryClaimSaysItFellBackToPeak(t *testing.T) {
	measured := forecast.Measurement{Value: 5788 * mib, Runs: 13}
	short := budget.Profile{Runs: minMeasuredRuns - 1}
	mb, sizing, profile := sizeMemoryClaim("test", 0, measured, measured, forecast.Measurement{}, short)
	assert.Equal(t, 5788, mb, "the highest peak")
	assert.Equal(t, budget.Profile{}, profile)
	assert.Equal(t, "test: no memory curve for this shape (2 of 3 runs); claimed the 5.7 GiB peak", sizing.Fallback)
	assert.Equal(t, "measured over 13 runs; test: no memory curve for this shape (2 of 3 runs); claimed the 5.7 GiB peak", sizing.String())

	curve := budget.Profile{D10Ms: 40_000, D90Ms: 60_000, Runs: minMeasuredRuns}
	curve.Curve[0], curve.Curve[19] = 1000, 5788
	mb, sizing, profile = sizeMemoryClaim("test", 5000, measured, measured, forecast.Measurement{}, curve)
	assert.Equal(t, 5000, mb, "the declaration caps the peak")
	assert.Equal(t, budget.Sizing{}, sizing, "nothing fell back")
	want := curve
	want.Curve[19] = 5000
	assert.Equal(t, want, profile, "each bucket as measured, the last capped at the 5000 MiB declaration")
}

// The whole path a run takes, from recorded outcomes to the claim. test claims
// its own sized figure, without the failed run that peaked higher. Its
// composer ci claims none of it.
func TestSizeClaimSizesOnlyTheTargetsOwnFigure(t *testing.T) {
	shape := forecast.NewShape([]string{"rw"}, nil)
	outcome := func(result forecast.OutcomeResult, mb int64) forecast.Outcome {
		return forecast.Outcome{Result: result, MaxRSSBytes: mb * mib, Charms: shape.Charms, ArgsHash: shape.ArgsHash}
	}
	h := forecast.History{Projects: map[string]map[string]forecast.Stats{
		".": {"magusfile/test": {RecentOutcomes: []forecast.Outcome{
			outcome(forecast.OutcomePass, 3000),
			outcome(forecast.OutcomeVolatile, 4000),
			outcome(forecast.OutcomePass, 3500),
			outcome(forecast.OutcomeFail, 9000),
		}}},
	}}
	x := h.MeasuredRuns()
	p := chainProject(".",
		map[string]types.Target{"test": {MemoryMB: 10240}, "lint": {MemoryMB: 1024}},
		map[string][]types.ChainStep{"ci": types.Needs("lint", "test")})

	// A host with memory to spare per slot, so the memory claim adds no slots of its own.
	m := &Magus{}
	m.limOnce.Do(func() { m.lim = cache.NewLimiter(8) })
	m.hostMemOnce.Do(func() { m.hostMemBytes = 1 << 40 })
	size := newClaimSizer(&x, shape, m.chainReadsCharm)
	var step cache.Step
	sizing := m.sizeClaim(t.Context(), &step, p, "test", size)
	require.NoError(t, step.ClaimErr)
	want := budget.Sizing{Samples: 3, Slots: budget.SlotSizing{Source: budget.SlotsUnmeasured},
		Fallback: "test: no memory curve for this shape (0 of 3 runs); claimed the 3.9 GiB peak"}
	assert.Equal(t, cache.Step{MemoryMB: 4000, MemoryDeclaredBy: "test", MemorySizing: want, Slots: builtinSlots(8), SlotsFloor: builtinSlots(8)}, step,
		"the highest passing peak, under the declaration, and the built-in default's slots")
	assert.Equal(t, want, sizing)

	step = cache.Step{}
	m.sizeClaim(t.Context(), &step, p, "ci", size)
	require.NoError(t, step.ClaimErr)
	assert.Zero(t, step.MemoryMB, "ci declares nothing and has no runs; lint and test claim for themselves")
	assert.Empty(t, step.MemoryDeclaredBy)

	assert.Nil(t, newClaimSizer(nil, shape, m.chainReadsCharm), "no history, no sizer: declarations stand as written")
}

// A target that declares neither memory nor slots claims what its runs measured once it
// has minMeasuredRuns of them, and nothing before. Declared memory caps the measured
// peak, and declared slots cap the measured width.
func TestSizeClaimMeasuresAnUndeclaredTarget(t *testing.T) {
	shape := forecast.NewShape(nil, nil)
	// 1.6 GiB peaks and three of four claimed cores busy over wall time, the shape of a
	// scip build.
	run := forecast.Outcome{Result: forecast.OutcomePass, MaxRSSBytes: 1600 * mib, CPUMs: 3000, DurationMs: 1000, Slots: 4, Charms: shape.Charms, ArgsHash: shape.ArgsHash}
	history := func(runs int) *forecast.MeasuredRuns {
		h := forecast.History{Projects: map[string]map[string]forecast.Stats{
			".": {"magusfile/scip": {RecentOutcomes: slices.Repeat([]forecast.Outcome{run}, runs)}},
		}}
		x := h.MeasuredRuns()
		return &x
	}
	// A host with memory to spare per slot, so the memory claim adds no slots of its own.
	m := &Magus{}
	m.limOnce.Do(func() { m.lim = cache.NewLimiter(8) })
	m.hostMemOnce.Do(func() { m.hostMemBytes = 1 << 40 })
	claim := func(policy types.Target, runs int) cache.Step {
		var step cache.Step
		m.sizeClaim(t.Context(), &step, chainProject(".", map[string]types.Target{"scip": policy}, nil), "scip", newClaimSizer(history(runs), shape, m.chainReadsCharm))
		require.NoError(t, step.ClaimErr)
		return step
	}

	floor := builtinSlots(8)
	measuredSlots := budget.SlotSizing{Source: budget.SlotsMeasured, Samples: minMeasuredRuns}
	declaredSlots := budget.SlotSizing{Source: budget.SlotsDeclared}
	flat := "scip: no memory curve for this shape (0 of 3 runs); claimed the 1.6 GiB peak"
	assert.Equal(t, cache.Step{MemoryMB: 1600, MemoryDeclaredBy: "scip", MemorySizing: budget.Sizing{Samples: minMeasuredRuns, Slots: measuredSlots, Fallback: flat}, Slots: max(floor, 3), SlotsFloor: max(floor, 3)},
		claim(types.Target{}, minMeasuredRuns), "the 1600 MiB peak, and the three slots its runs used as floor and ceiling, never below the built-in floor")
	assert.Equal(t, cache.Step{MemorySizing: budget.Sizing{Slots: budget.SlotSizing{Source: budget.SlotsUnmeasured}}, Slots: floor, SlotsFloor: floor},
		claim(types.Target{}, minMeasuredRuns-1), "too few runs claim no memory and the built-in default's slots")
	assert.Equal(t, cache.Step{MemoryMB: 1600, MemoryDeclaredBy: "scip", MemorySizing: budget.Sizing{Samples: minMeasuredRuns, Slots: declaredSlots, Fallback: flat}, Slots: 1, SlotsFloor: 1},
		claim(types.Target{Slots: 1}, minMeasuredRuns), "a cap below the measured width is charged, and says it was the declaration")
	assert.Equal(t, cache.Step{MemoryMB: 1600, MemoryDeclaredBy: "scip", MemorySizing: budget.Sizing{Samples: minMeasuredRuns, Slots: measuredSlots, Fallback: flat}, Slots: 3, SlotsFloor: 3},
		claim(types.Target{Slots: 6}, minMeasuredRuns), "a cap above the measured width charges the width, exactly, and says it was measured")
	assert.Equal(t, cache.Step{MemorySizing: budget.Sizing{Slots: declaredSlots}, Slots: 6, SlotsFloor: 6},
		claim(types.Target{Slots: 6}, minMeasuredRuns-1), "too few runs charge the cap")
	assert.Equal(t, cache.Step{MemorySizing: budget.Sizing{Slots: declaredSlots}, Slots: 8, SlotsFloor: 8},
		claim(types.Target{Slots: 16}, minMeasuredRuns-1), "a cap wider than the machine charges the machine, so the step seats alone")
	capped := "scip: no memory curve for this shape (0 of 3 runs); claimed the 1.0 GiB peak"
	assert.Equal(t, cache.Step{MemoryMB: 1024, MemoryDeclaredBy: "scip", MemorySizing: budget.Sizing{Slots: measuredSlots, Fallback: capped}, Slots: max(floor, 3), SlotsFloor: max(floor, 3)},
		claim(types.Target{MemoryMB: 1024}, minMeasuredRuns), "declared memory caps the measured peak")

	measures, _, _ := slotMeasures(chainProject(".", map[string]types.Target{"scip": {Slots: 6}}, nil), "scip", nil, 8)
	assert.Equal(t, 6, measures.DeclaredSlots, "the measures record names the cap")
}

// A policy that decides fewer slots than the target's runs used is raised to them, and
// stands while the target is unmeasured.
func TestSizeClaimNeverChargesBelowTheUsedWidth(t *testing.T) {
	shape := forecast.NewShape(nil, nil)
	// Two cores busy on a one-slot grant: a tool that ignores what it was granted.
	run := forecast.Outcome{Result: forecast.OutcomePass, CPUMs: 2000, DurationMs: 1000, Slots: 1, Charms: shape.Charms, ArgsHash: shape.ArgsHash}
	h := forecast.History{Projects: map[string]map[string]forecast.Stats{
		".": {"typescript/index": {RecentOutcomes: slices.Repeat([]forecast.Outcome{run}, minMeasuredRuns)}},
	}}
	x := h.MeasuredRuns()
	m := &Magus{}
	m.limOnce.Do(func() { m.lim = cache.NewLimiter(8) })
	m.hostMemOnce.Do(func() { m.hostMemBytes = 1 << 40 })
	p := chainProject(".", map[string]types.Target{"index": {}}, nil)
	p.TargetSpellOps = map[string][]types.TargetSpellUse{"index": {{Spell: "typescript", Ops: []string{"scip"}}}}
	p.SlotPolicy = func(context.Context, types.SlotMeasures) (types.SlotClaim, error) {
		return types.SlotClaim{Floor: 1, Ceiling: 1}, nil
	}

	var step cache.Step
	sizing := m.sizeClaim(t.Context(), &step, p, "index", newClaimSizer(&x, shape, m.chainReadsCharm))
	require.NoError(t, step.ClaimErr)
	measured := budget.Sizing{Slots: budget.SlotSizing{Source: budget.SlotsMeasured, Samples: minMeasuredRuns}}
	assert.Equal(t, measured, sizing)
	assert.Equal(t, cache.Step{Slots: 2, SlotsFloor: 2, SlotOps: []string{"typescript::scip"}, MemorySizing: measured}, step,
		"the two slots it used where its policy decided one, and no fewer while others wait")

	step = cache.Step{}
	m.sizeClaim(t.Context(), &step, p, "index", nil)
	require.NoError(t, step.ClaimErr)
	assert.Equal(t, cache.Step{Slots: 1, SlotsFloor: 1, SlotOps: []string{"typescript::scip"}, MemorySizing: budget.Sizing{Slots: budget.SlotSizing{Source: budget.SlotsUnmeasured}}}, step,
		"an unmeasured target keeps its policy's claim")
}

// A memory claim worth more slots than the target's own count says so, since a reader
// sent to its slots or its runs would find nothing that explains the figure. Under the
// broker the claim keeps its declared slots, so there is nothing to name.
func TestSizeClaimNamesSlotsTakenForMemory(t *testing.T) {
	m := &Magus{}
	m.limOnce.Do(func() { m.lim = cache.NewLimiter(8) })
	m.hostMemOnce.Do(func() { m.hostMemBytes = 12 << 30 }) // a 9216 MiB budget, 1152 MiB a slot
	p := chainProject(".", map[string]types.Target{"test": {MemoryMB: 3072, Slots: 2}}, nil)
	var step cache.Step
	sizing := m.sizeClaim(t.Context(), &step, p, "test", nil)
	require.NoError(t, step.ClaimErr)
	assert.Equal(t, 3, step.Slots)
	assert.Equal(t, budget.SlotSizing{Source: budget.SlotsForMemory}, sizing.Slots)

	c, err := cache.Open(t.Context(), filepath.Join(t.TempDir(), ".magus"),
		cache.WithMachineAdmission(broker.NewClient("unix:///nonexistent/broker.sock"), 0))
	require.NoError(t, err)
	m.cache = c
	step = cache.Step{}
	sizing = m.sizeClaim(t.Context(), &step, p, "test", nil)
	require.NoError(t, step.ClaimErr)
	assert.Equal(t, cache.Step{Slots: 2, SlotsFloor: 2, MemoryMB: 3072, MemoryDeclaredBy: "test",
		MemorySizing: budget.Sizing{Slots: budget.SlotSizing{Source: budget.SlotsDeclared}}}, step,
		"a declared width is its floor too")
	assert.Equal(t, budget.SlotSizing{Source: budget.SlotsDeclared}, sizing.Slots)
}

// A Go target runs only as wide as its claim, so a claim its runs saturate doubles, up
// to the budget, rather than settling at what the cap let them measure. Only the
// ceiling doubles: the step starts once the slots it used are free.
func TestSizeClaimGrowsASaturatedClaim(t *testing.T) {
	shape := forecast.NewShape(nil, nil)
	m := &Magus{}
	m.limOnce.Do(func() { m.lim = cache.NewLimiter(8) })
	m.hostMemOnce.Do(func() { m.hostMemBytes = 1 << 40 })
	claim := func(claimed int, cores float64) cache.Step {
		run := forecast.Outcome{Result: forecast.OutcomePass, CPUMs: int64(cores * 1000), DurationMs: 1000, Slots: claimed, Charms: shape.Charms, ArgsHash: shape.ArgsHash}
		h := forecast.History{Projects: map[string]map[string]forecast.Stats{
			".": {"go/test": {RecentOutcomes: slices.Repeat([]forecast.Outcome{run}, minMeasuredRuns)}},
		}}
		x := h.MeasuredRuns()
		var step cache.Step
		m.sizeClaim(t.Context(), &step, chainProject(".", map[string]types.Target{"test": {}}, nil), "test", newClaimSizer(&x, shape, m.chainReadsCharm))
		require.NoError(t, step.ClaimErr)
		return step
	}
	floor := builtinSlots(8)
	assert.Equal(t, max(floor, 2), claim(1, 1).Slots, "one slot kept busy claims two, never below the built-in floor")
	measured := budget.Sizing{Slots: budget.SlotSizing{Source: budget.SlotsMeasured, Samples: minMeasuredRuns}}
	assert.Equal(t, cache.Step{Slots: 8, SlotsFloor: max(floor, 4), MemorySizing: measured}, claim(4, 4),
		"four slots kept busy claim eight, and start once the four they used are free")
	assert.Equal(t, 8, claim(8, 8).Slots, "the budget caps the doubling")
	assert.Equal(t, cache.Step{Slots: max(floor, 5), SlotsFloor: max(floor, 5), MemorySizing: measured}, claim(1, 4.5),
		"a tool that ignores a one-slot grant claims the five it used, not twice the grant")
}

// shapedRun is a passing run of shape that peaked at peakMB.
func shapedRun(shape forecast.Shape, peakMB int64) forecast.Outcome {
	return forecast.Outcome{Result: forecast.OutcomePass, MaxRSSBytes: peakMB * mib, Charms: shape.Charms, ArgsHash: shape.ArgsHash}
}

// Narrowed runs of any args pool to size a narrowed run, and only ever lower its claim:
// the full runs' trusted peak caps it, and with too few full runs to trust, the
// narrowed peak stands.
func TestNarrowedClaimIsCappedByTheFullRunPeak(t *testing.T) {
	p := chainProject(".", map[string]types.Target{"test": {}}, nil)
	narrowed := func(arg string) forecast.Shape {
		return forecast.NewShape([]string{types.CharmReadWrite}, []string{"-run", arg})
	}
	full := forecast.NewShape(nil, nil)
	claim := func(runs ...forecast.Outcome) (int, budget.Sizing) {
		h := forecast.History{Projects: map[string]map[string]forecast.Stats{".": {"go/test": {RecentOutcomes: runs}}}}
		x := h.MeasuredRuns()
		mb, sizing, _ := newClaimSizer(&x, narrowed("X"), func(*types.Project, string, string) bool { return false }).memory(p, "test", 0)
		return mb, sizing
	}

	mb, sizing := claim(shapedRun(narrowed("A"), 6000), shapedRun(narrowed("B"), 6000), shapedRun(narrowed("C"), 6000),
		shapedRun(full, 4000), shapedRun(full, 4000), shapedRun(full, 4000))
	assert.Equal(t, 4000, mb, "the 4000 MiB full-run peak, not the 6000 MiB narrowed one")
	assert.Equal(t, 3, sizing.Samples, "sized from the narrowed runs, across three arg hashes")
	assert.False(t, sizing.AnyShape)

	mb, _ = claim(shapedRun(narrowed("A"), 2000), shapedRun(narrowed("B"), 2000), shapedRun(narrowed("C"), 2000),
		shapedRun(full, 4000), shapedRun(full, 4000), shapedRun(full, 4000))
	assert.Equal(t, 2000, mb, "a narrowed peak below the full one lowers the claim")

	mb, _ = claim(shapedRun(narrowed("A"), 6000), shapedRun(narrowed("B"), 6000), shapedRun(narrowed("C"), 6000),
		shapedRun(full, 4000), shapedRun(full, 4000))
	assert.Equal(t, 6000, mb, "two full runs are too few to cap anything")
}

// A full run is sized from full runs only. Narrowed runs, however many, neither make its
// own shape trusted nor reach its any-shape fallback.
func TestNarrowedRunsNeverSizeAFullRun(t *testing.T) {
	p := chainProject(".", map[string]types.Target{"test": {MemoryMB: 10240}}, nil)
	full := forecast.NewShape(nil, nil)
	narrowed := forecast.NewShape(nil, []string{"-run", "TestOne"})
	h := forecast.History{Projects: map[string]map[string]forecast.Stats{".": {"go/test": {RecentOutcomes: []forecast.Outcome{
		shapedRun(narrowed, 300), shapedRun(narrowed, 300), shapedRun(narrowed, 300), shapedRun(narrowed, 300),
		shapedRun(full, 4000), shapedRun(full, 4000),
	}}}}}
	x := h.MeasuredRuns()

	mb, sizing, _ := newClaimSizer(&x, full, func(*types.Project, string, string) bool { return false }).memory(p, "test", 10240)
	assert.Equal(t, 10240, mb, "two full runs are too few, and the narrowed runs do not make up the count")
	assert.Equal(t, budget.Sizing{}, sizing)
}

func TestSizeSlotClaim(t *testing.T) {
	cases := []struct {
		name      string
		same, all forecast.Measurement
		capacity  int
		want      int
	}{
		{name: "runs of this shape", same: forecast.Measurement{Value: 3, Runs: minMeasuredRuns}, all: forecast.Measurement{Value: 6, Runs: 10}, capacity: 8, want: 3},
		{name: "too few of this shape falls back to every run", same: forecast.Measurement{Value: 1, Runs: minMeasuredRuns - 1}, all: forecast.Measurement{Value: 6, Runs: 10}, capacity: 8, want: 6},
		{name: "capped at the budget", same: forecast.Measurement{Value: 12, Runs: minMeasuredRuns}, capacity: 8, want: 8},
		{name: "an unlimited budget caps nothing", same: forecast.Measurement{Value: 12, Runs: minMeasuredRuns}, want: 12},
		{name: "too few runs claim no width", all: forecast.Measurement{Value: 6, Runs: minMeasuredRuns - 1}, capacity: 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := sizeSlotClaim(tc.same, tc.all, tc.capacity)
			assert.Equal(t, tc.want, got)
		})
	}
}

// Every member a composer lends to claims for itself, sized on its own. A
// cacheable composer's members run inline and name it as Under.
func TestMachineClaimsCoverTheMembersAComposerLends(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile(`import "magus";
magus\project({"targets": {
    "ci": {"skip_cache": "composes the gates"},
    "check": {"skip_cache": "composes the suite"},
    "test": {"memory_mb": 4096, "slots": 3},
    "lint": {"memory_mb": 512},
    "vet": {"slots": 2},
    "inline": {"slots": 5},
    "folded": {"memory_mb": 1024},
}});
export fun test(ctx: magus\Context, args: [str]) > void {}
export fun lint(ctx: magus\Context, args: [str]) > void {}
export fun vet(ctx: magus\Context, args: [str]) > void {}
export fun inline(ctx: magus\Context, args: [str]) > void {}
export fun folded(ctx: magus\Context, args: [str]) > void { ctx.needs(inline); }
export fun check(ctx: magus\Context, args: [str]) > void { ctx.needs(test, vet); }
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(lint, check, folded); }
`)
	m, err := Open(t.Context(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	claims := m.MachineClaims(t.Context(), []types.Target{{Path: ".", Name: "ci"}}, nil, nil)
	got, under := map[string][2]int{}, map[string]string{}
	for _, c := range claims {
		got[c.Target] = [2]int{c.MemoryMB, c.Slots}
		if c.Under != "" {
			under[c.Target] = c.Under
		}
	}
	capped := func(n int) int { return min(n, m.limiter().Capacity()) }
	builtin := builtinSlots(m.limiter().Capacity())
	assert.Equal(t, map[string][2]int{
		"ci": {0, builtin}, "lint": {512, builtin}, "check": {0, builtin}, "test": {4096, capped(3)}, "vet": {0, capped(2)}, "folded": {1024, builtin}, "inline": {0, capped(5)},
	}, got, "a target with no pin and no op claims the built-in default")
	assert.Equal(t, map[string]string{"inline": ".:folded"}, under,
		"folded caches, so inline runs in its body; the skip_cache composers' members are steps")
}
