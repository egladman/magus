package forecast

import (
	"fmt"
	"slices"
	"testing"

	"github.com/egladman/magus/internal/sys/mem"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/suite"
)

type BudgetSuite struct{ suite.Suite }

func TestBudgetSuite(t *testing.T) { suite.Run(t, new(BudgetSuite)) }

func (s *BudgetSuite) TestAMachineBudgetLeavesHeadroom() {
	got := BudgetBytes(16384)
	s.Positive(got)
	s.Less(got, int64(16384)<<20)
	s.Equal(int64(float64(int64(16384)<<20)*mem.UsableFraction), got)
}

type ColdSuite struct{ suite.Suite }

func TestColdSuite(t *testing.T) { suite.Run(t, new(ColdSuite)) }

func (s *ColdSuite) TestNoMeasurementIsCold() {
	s.True(Model{}.Cold(unitList("a:test", "b:lint")))
}

func (s *ColdSuite) TestOneMeasuredUnitIsWarm() {
	h := measured(1, map[string]int64{"a:test": 60_000})
	s.False(Model{History: h}.Cold(unitList("a:test", "b:lint")))
}

func (s *ColdSuite) TestNoUnitsIsNotCold() {
	s.False(Model{}.Cold(nil))
}

func (s *ColdSuite) TestAColdPlanGivesEachTargetItsOwnShardWhenTheCapAllows() {
	us := unitList("kiln:fire", "kiln:glaze", "loom:weave", "mill:grind", "mill:sift")
	got := Model{Slots: 4, MemoryBudgetBytes: noBudget}.Plan(us, 8)
	s.Len(got, len(us), "four slots would otherwise run every guess on one shard")
	for _, shard := range got {
		s.Len(shard, 1)
	}
}

func (s *ColdSuite) TestAColdPlanHoldsAtMostItsShareOfTargetsPerShard() {
	us := unitList("p:quux", "q:quux", "r:zorp", "s:zorp", "t:blip")
	got := Model{Slots: 4, MemoryBudgetBytes: noBudget}.Plan(us, 2)
	s.Equal([][]string{{"p:quux", "r:zorp", "t:blip"}, {"q:quux", "s:zorp"}}, names(got), "ceil(5/2) is 3")
}

func (s *ColdSuite) TestAColdPlanKeepsAGroupOnOneShard() {
	shared := unit("base:forge")
	us := unitList("a:hammer", "b:anvil", "c:bellows")
	f := Model{
		Slots:             4,
		MemoryBudgetBytes: noBudget,
		Needs: func(u types.Unit) []types.Unit {
			if u.Project == "c" {
				return []types.Unit{u}
			}
			return []types.Unit{u, shared}
		},
	}
	s.Equal([][]string{{"a:hammer", "b:anvil"}, {"c:bellows"}}, names(f.Plan(us, 8)),
		"a and b share a prerequisite no shard may repeat")
}

func (s *ColdSuite) TestAColdPlanStagesNoSharedPrerequisite() {
	shared := unit("base:forge")
	f := Model{
		Slots:             4,
		MemoryBudgetBytes: noBudget,
		Needs: func(u types.Unit) []types.Unit {
			if u == shared {
				return []types.Unit{u}
			}
			return []types.Unit{u, shared}
		},
	}
	got := f.PlanStages(unitList("base:hammer", "base:anvil"), 8, 2)
	s.Empty(got.Prerequisites)
	s.Equal([][]string{{"base:anvil", "base:hammer"}}, names(got.Consumers))
}

func (s *ColdSuite) TestColdConsumersSplitWhenAnotherProjectAlreadyRequiresStageZero() {
	consumers := unitList("app:lint", "app:test")
	shared := unit("app:generate")
	crossing := unit("lib:build")
	model := Model{
		Slots:             4,
		MemoryBudgetBytes: noBudget,
		Needs: func(u types.Unit) []types.Unit {
			if slices.Contains(consumers, u) {
				return []types.Unit{u, shared, crossing}
			}
			return []types.Unit{u}
		},
	}
	stages := model.PlanStages(consumers, 2, 2)
	s.ElementsMatch([]string{"app:generate", "lib:build"}, slices.Concat(names(stages.Prerequisites[0])...))
	s.ElementsMatch([][]string{{"app:lint"}, {"app:test"}}, names(stages.Consumers))
}

func (s *ColdSuite) TestAColdFirstStageLeavesAPrerequisiteOneShardSharesWithItsConsumers() {
	consumers := unitList("app:lint", "app:test")
	shared := unit("app:generate")
	crossing := unit("lib:build")
	model := Model{
		Slots:             4,
		MemoryBudgetBytes: noBudget,
		Needs: func(u types.Unit) []types.Unit {
			if slices.Contains(consumers, u) {
				return []types.Unit{u, shared, crossing}
			}
			return []types.Unit{u}
		},
	}
	stages := model.PlanStages(consumers, 1, 2)
	s.Equal([][]string{{"lib:build"}}, names(stages.Prerequisites[0]), "one shard repeats nothing, so app:generate stays with its consumers")
	s.Equal([][]string{{"app:lint", "app:test"}}, names(stages.Consumers))
}

func (s *ColdSuite) TestAColdSetHasNoSufficientShardCount() {
	s.Zero(Model{}.SufficientShards(unitList("a:quux", "b:zorp"), 8))
}

type PlanSuite struct{ suite.Suite }

func TestPlanSuite(t *testing.T) { suite.Run(t, new(PlanSuite)) }

// noBudget pins an effectively infinite budget. Zero would read this
// host's memory, so the assertion would differ between machines.
const noBudget = int64(1) << 62

func unit(s string) types.Unit {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ':' {
			return types.Unit{Project: s[:i], Target: s[i+1:]}
		}
	}
	return types.Unit{Project: s}
}

func unitList(names ...string) []types.Unit {
	out := make([]types.Unit, len(names))
	for i, n := range names {
		out[i] = unit(n)
	}
	return out
}

// measured is a history with setupMs and each project:target at its ms.
func measured(setupMs int64, durations map[string]int64) History {
	h := History{Constants: Constants{SetupP50Ms: Millis(setupMs)}, Projects: map[string]map[string]Stats{}}
	for name, ms := range durations {
		u := unit(name)
		if h.Projects[u.Project] == nil {
			h.Projects[u.Project] = map[string]Stats{}
		}
		h.Projects[u.Project][u.Target] = Stats{P75Ms: ms, Samples: 50}
	}
	return h
}

func names(shards [][]types.Unit) [][]string {
	out := make([][]string, len(shards))
	for i, s := range shards {
		for _, u := range s {
			out[i] = append(out[i], u.String())
		}
	}
	return out
}

func closures(edges map[string][]string) func(types.Unit) []types.Unit {
	return func(u types.Unit) []types.Unit {
		return append([]types.Unit{u}, unitList(edges[u.String()]...)...)
	}
}

func seedPeak(h *History, project, target string, bytes int64) {
	s := h.Projects[project][target]
	s.RecentOutcomes = append(s.RecentOutcomes, Outcome{Result: OutcomePass, MaxRSSBytes: bytes})
	h.Projects[project][target] = s
}

// SharedPrerequisiteSuite holds a long lint and test sharing a short build,
// so splitting them is faster yet repeats the build.
type SharedPrerequisiteSuite struct {
	suite.Suite
	h     History
	needs func(types.Unit) []types.Unit
}

func TestSharedPrerequisiteSuite(t *testing.T) { suite.Run(t, new(SharedPrerequisiteSuite)) }

func (s *SharedPrerequisiteSuite) SetupTest() {
	s.h = measured(1_000, map[string]int64{".:build": 10_000, ".:lint": 200_000, ".:test": 200_000})
	s.needs = closures(map[string][]string{".:lint": {".:build"}, ".:test": {".:build"}})
}

func (s *PlanSuite) TestEmptyHistoryPlacesEveryUnitOnce() {
	us := unitList("a:test", "b:test", "c:lint", "d:test", "e:build")
	got := Model{MemoryBudgetBytes: noBudget}.Plan(us, 8)
	seen := map[types.Unit]int{}
	for _, shard := range got {
		for _, u := range shard {
			seen[u]++
		}
	}
	s.Len(seen, len(us))
	for _, u := range us {
		s.Equalf(1, seen[u], "%s placed once", u)
	}
}

func (s *PlanSuite) TestLongUnitsEachGetAShard() {
	h := measured(1_000, map[string]int64{".:test": 100_000, ".:lint": 100_000, ".:build": 100_000})
	got := Model{History: h, MemoryBudgetBytes: noBudget}.Plan(unitList(".:test", ".:lint", ".:build"), 3)
	s.Equal([][]string{{".:build"}, {".:lint"}, {".:test"}}, names(got))
}

func (s *PlanSuite) TestAUnitShorterThanSetupJoinsAShard() {
	h := measured(30_000, map[string]int64{"a:test": 100_000, "b:test": 10_000})
	got := Model{History: h, MemoryBudgetBytes: noBudget}.Plan(unitList("a:test", "b:test"), 8)
	s.Equal([][]string{{"a:test", "b:test"}}, names(got), "a 10s unit does not buy a 30s runner")
}

func (s *PlanSuite) TestASharedPrerequisiteKeepsItsUnitsTogether() {
	h := measured(10_000, map[string]int64{".:build": 200_000, ".:lint": 50_000, ".:test": 50_000})
	f := Model{History: h, MemoryBudgetBytes: noBudget, Needs: closures(map[string][]string{
		".:lint": {".:build"}, ".:test": {".:build"},
	})}
	got := f.Plan(unitList(".:lint", ".:test"), 8)
	s.Equal([][]string{{".:lint", ".:test"}}, names(got), "splitting saves 50s and repeats a 200s build")
}

func (s *PlanSuite) TestDisjointPrerequisitesSplit() {
	h := measured(10_000, map[string]int64{"a:build": 200_000, "b:build": 200_000, "a:test": 50_000, "b:test": 50_000})
	f := Model{History: h, MemoryBudgetBytes: noBudget, Needs: closures(map[string][]string{
		"a:test": {"a:build"}, "b:test": {"b:build"},
	})}
	got := f.Plan(unitList("a:test", "b:test"), 8)
	s.Equal([][]string{{"a:test"}, {"b:test"}}, names(got))
}

func (s *PlanSuite) TestTiesBreakOnProjectTarget() {
	h := measured(1, map[string]int64{"a:test": 60_000, "b:test": 60_000, "c:test": 60_000})
	got := Model{History: h, MemoryBudgetBytes: noBudget}.Plan(unitList("c:test", "b:test", "a:test"), 2)
	s.Equal([][]string{{"a:test", "c:test"}, {"b:test"}}, names(got))
}

func (s *PlanSuite) TestInputOrderDoesNotChangeThePlan() {
	h := measured(5_000, map[string]int64{"a:test": 90_000, "b:lint": 40_000, "c:test": 40_000, "d:build": 20_000})
	f := Model{History: h, MemoryBudgetBytes: noBudget}
	s.Equal(f.Plan(unitList("a:test", "b:lint", "c:test", "d:build"), 4),
		f.Plan(unitList("d:build", "c:test", "b:lint", "a:test"), 4))
}

func (s *PlanSuite) TestMaxShardsCapsTheFanOut() {
	h := measured(1_000, map[string]int64{"a:test": 100_000, "b:test": 100_000, "c:test": 100_000, "d:test": 100_000})
	got := Model{History: h, MemoryBudgetBytes: noBudget}.Plan(unitList("a:test", "b:test", "c:test", "d:test"), 2)
	s.Equal([][]string{{"a:test", "c:test"}, {"b:test", "d:test"}}, names(got))
}

func (s *PlanSuite) TestAMemoryBudgetSplitsAShardThatWouldNotFit() {
	h := measured(600_000, map[string]int64{"docs:ci": 60_000, ".:test": 60_000})
	seedPeak(&h, "docs", "ci", 7<<30)
	seedPeak(&h, ".", "test", 6<<30)
	us := unitList("docs:ci", ".:test")

	s.Len(Model{History: h, Slots: 2, MemoryBudgetBytes: noBudget}.Plan(us, 8), 1, "the time model consolidates these")
	s.Len(Model{History: h, Slots: 2, MemoryBudgetBytes: 12 << 30}.Plan(us, 8), 2, "13GB exceeds a 12GB budget")
}

func (s *PlanSuite) TestOneSlotPeaksAtTheLargestTarget() {
	h := measured(600_000, map[string]int64{"docs:ci": 60_000, ".:test": 60_000})
	seedPeak(&h, "docs", "ci", 7<<30)
	seedPeak(&h, ".", "test", 6<<30)
	s.Len(Model{History: h, Slots: 1, MemoryBudgetBytes: 12 << 30}.Plan(unitList("docs:ci", ".:test"), 8), 1,
		"run one at a time, 7GB fits a 12GB budget")
}

func (s *SharedPrerequisiteSuite) TestASharedPrerequisiteStaysOnOneShardEvenWhenSplittingIsFaster() {
	got := Model{History: s.h, MemoryBudgetBytes: noBudget, Needs: s.needs}.Plan(unitList(".:lint", ".:test"), 8)
	s.Equal([][]string{{".:lint", ".:test"}}, names(got))
}

func (s *SharedPrerequisiteSuite) TestARepeatablePrerequisiteLetsItsUnitsSplit() {
	f := Model{History: s.h, MemoryBudgetBytes: noBudget, Needs: s.needs,
		Repeatable: func(u types.Unit) bool { return u == unit(".:build") }}
	s.Equal([][]string{{".:lint"}, {".:test"}}, names(f.Plan(unitList(".:lint", ".:test"), 8)))
}

func (s *SharedPrerequisiteSuite) TestRepeatsNamesAPrerequisiteOnTwoShards() {
	shards := [][]types.Unit{unitList(".:lint"), unitList(".:test")}
	s.Equal(unitList(".:build"), Model{Needs: s.needs}.Repeats(shards))
}

func (s *SharedPrerequisiteSuite) TestRepeatsSkipsARepeatablePrerequisite() {
	shards := [][]types.Unit{unitList(".:lint"), unitList(".:test")}
	f := Model{Needs: s.needs, Repeatable: func(types.Unit) bool { return true }}
	s.Empty(f.Repeats(shards))
}

func (s *PlanSuite) TestSlotsLetAShardRunItsTargetsAtOnce() {
	h := measured(1_000, map[string]int64{"a:test": 100_000, "b:test": 100_000})
	us := unitList("a:test", "b:test")
	s.Len(Model{History: h, Slots: 1, MemoryBudgetBytes: noBudget}.Plan(us, 8), 2)
	s.Len(Model{History: h, Slots: 2, MemoryBudgetBytes: noBudget}.Plan(us, 8), 1)
}

func (s *PlanSuite) TestAPeakCountsThePrerequisites() {
	h := measured(1, map[string]int64{"a:test": 60_000, "a:build": 60_000})
	seedPeak(&h, "a", "build", 7<<30)
	seedPeak(&h, "a", "test", 6<<30)
	f := Model{History: h, Slots: 2, MemoryBudgetBytes: 8 << 30, Needs: closures(map[string][]string{"a:test": {"a:build"}})}
	s.Equal([]int{0}, f.OverBudget([][]types.Unit{unitList("a:test")}))
}

func (s *PlanSuite) TestUnmeasuredPeaksNamesUnitsAndPrerequisites() {
	h := measured(1, map[string]int64{".:test": 60_000, ".:generate": 1_000})
	seedPeak(&h, ".", "test", 1<<20)
	f := Model{History: h, Needs: closures(map[string][]string{".:test": {".:generate"}})}
	s.Equal(unitList(".:generate"), f.UnmeasuredPeaks(unitList(".:test")))
}

func (s *PlanSuite) TestAMemoryBudgetLeavesAFittingPlanAlone() {
	h := measured(600_000, map[string]int64{"a:test": 60_000, "b:test": 60_000})
	seedPeak(&h, "a", "test", 200<<20)
	seedPeak(&h, "b", "test", 300<<20)
	s.Len(Model{History: h, MemoryBudgetBytes: 16 << 30}.Plan(unitList("a:test", "b:test"), 8), 1)
}

func (s *PlanSuite) TestAUnitOverBudgetAloneStopsAtTheCap() {
	h := measured(600_000, map[string]int64{"huge:test": 60_000, "small:test": 60_000})
	seedPeak(&h, "huge", "test", 100<<30)
	seedPeak(&h, "small", "test", 1<<20)
	got := Model{History: h, MemoryBudgetBytes: 1 << 30}.Plan(unitList("huge:test", "small:test"), 8)
	s.Equal([][]string{{"huge:test"}, {"small:test"}}, names(got))
}

func (s *PlanSuite) TestOverBudgetNamesTheShardThatStillDoesNotFit() {
	h := measured(1, map[string]int64{"huge:test": 60_000})
	seedPeak(&h, "huge", "test", 100<<30)
	f := Model{History: h, MemoryBudgetBytes: 1 << 30}
	s.Equal([]int{0}, f.OverBudget(f.Plan(unitList("huge:test"), 8)))
}

func (s *PlanSuite) TestUnmeasuredNamesUnitsAndPrerequisites() {
	h := measured(1, map[string]int64{".:test": 60_000})
	f := Model{History: h, Needs: closures(map[string][]string{".:test": {".:generate"}})}
	s.Equal(unitList(".:generate", "b:lint"), f.Unmeasured(unitList(".:test", "b:lint")))
}

func (s *PlanSuite) TestSufficientShardsCountsTheShardsTheMakespanNeeds() {
	h := measured(1_000, map[string]int64{"a:test": 100_000, "b:test": 50_000, "c:test": 50_000})
	f := Model{History: h}
	us := unitList("a:test", "b:test", "c:test")
	s.Equal(2, f.SufficientShards(us, 3))
	s.Equal(1, f.SufficientShards(us, 1))
}

// benchModel is projects each with build, lint, test and vet, every unit
// needing its project's build and a shared generate that every shard may
// replay. Peaks force the memory loop to add shards.
func benchModel(projects int) (Model, []types.Unit) {
	h := History{Constants: Constants{SetupP50Ms: Millis(20_000)}, Projects: map[string]map[string]Stats{}}
	edges := map[types.Unit][]types.Unit{}
	gen := types.Unit{Project: ".", Target: "generate"}
	h.Projects["."] = map[string]Stats{"generate": {P75Ms: 30_000, Samples: 50}}
	var units []types.Unit
	for p := range projects {
		name := fmt.Sprintf("libs/p%04d", p)
		h.Projects[name] = map[string]Stats{}
		build := types.Unit{Project: name, Target: "build"}
		for t, target := range []string{"build", "lint", "test", "vet"} {
			ms := int64(5_000 + (p*7919+t*104729)%240_000)
			h.Projects[name][target] = Stats{P75Ms: ms, Samples: 50}
			seedPeak(&h, name, target, int64(1+(p+t)%6)<<30)
			u := types.Unit{Project: name, Target: target}
			units = append(units, u)
			edges[u] = []types.Unit{u, gen}
			if target != "build" {
				edges[u] = append(edges[u], build)
			}
		}
	}
	return Model{
		History:           h,
		Needs:             func(u types.Unit) []types.Unit { return edges[u] },
		Repeatable:        func(u types.Unit) bool { return u == gen },
		Slots:             4,
		MemoryBudgetBytes: 12 << 30,
	}, units
}

func BenchmarkPlan(b *testing.B) {
	for _, projects := range []int{100, 500} {
		f, units := benchModel(projects)
		b.Run(fmt.Sprintf("units=%d", len(units)), func(b *testing.B) {
			for b.Loop() {
				f.Plan(units, 256)
			}
		})
	}
}

func BenchmarkSufficientShards(b *testing.B) {
	for _, projects := range []int{100, 500} {
		f, units := benchModel(projects)
		b.Run(fmt.Sprintf("units=%d", len(units)), func(b *testing.B) {
			for b.Loop() {
				f.SufficientShards(units, 256)
			}
		})
	}
}

// PlanStagesSuite holds SharedPrerequisiteSuite's units, planned in stages.
type PlanStagesSuite struct {
	suite.Suite
	h     History
	needs func(types.Unit) []types.Unit
}

func TestPlanStagesSuite(t *testing.T) { suite.Run(t, new(PlanStagesSuite)) }

func (s *PlanStagesSuite) SetupTest() {
	s.h = measured(1_000, map[string]int64{".:build": 10_000, ".:lint": 200_000, ".:test": 200_000})
	s.needs = closures(map[string][]string{".:lint": {".:build"}, ".:test": {".:build"}})
}

func (s *PlanStagesSuite) TestWavesRespectProviderDepth() {
	f := Model{
		MemoryBudgetBytes: noBudget,
		History: measured(1_000, map[string]int64{
			".:seed": 1_000, ".:a": 100_000, ".:b": 100_000,
			".:c": 500_000, ".:d": 500_000, "app:test": 1_000,
		}),
		Needs: closures(map[string][]string{
			".:a":      {".:seed"},
			".:b":      {".:seed"},
			".:c":      {".:a", ".:b", ".:seed"},
			".:d":      {".:a", ".:b", ".:seed"},
			"app:test": {".:c", ".:d", ".:a", ".:b", ".:seed"},
		}),
	}
	units := unitList("app:test")
	plan := f.PlanStages(units, 8, 3)
	s.Require().Len(plan.Prerequisites, 3)
	s.Equal([][]string{{".:seed"}}, names(plan.Prerequisites[0]))
	s.Equal([][]string{{".:a"}, {".:b"}}, names(plan.Prerequisites[1]))
	s.Equal([][]string{{".:c"}, {".:d"}}, names(plan.Prerequisites[2]))
	s.Equal([][]string{{"app:test"}}, names(plan.Consumers))
	bounded := f.PlanStages(units, 8, 2)
	s.Require().Len(bounded.Prerequisites, 2)
	s.ElementsMatch([]string{".:a", ".:b", ".:seed"}, slices.Concat(names(bounded.Prerequisites[0])...))
	s.Equal(plan.Prerequisites[2], bounded.Prerequisites[1])
}

func BenchmarkPlanStages(b *testing.B) {
	for _, projects := range []int{100, 500} {
		f, units := benchModel(projects)
		b.Run(fmt.Sprintf("units=%d", len(units)), func(b *testing.B) {
			for b.Loop() {
				f.PlanStages(units, 256, 2)
			}
		})
	}
}

func (s *PlanStagesSuite) TestNestedProducers() {
	f := Model{History: s.h, MemoryBudgetBytes: noBudget, Needs: s.needs}
	units := unitList(".:build", ".:lint", ".:test")
	waves := f.prerequisiteWaves(units, 8, 2)
	s.Require().Len(waves, 2)
	s.Equal([][]string{{".:build"}}, names(waves[0]))
	s.Equal([][]string{{".:lint"}, {".:test"}}, names(waves[1]))
	s.Len(f.prerequisiteWaves(units, 1, 2), 1)
	f.History = measured(100_000, map[string]int64{".:build": 10_000, ".:lint": 50_000, ".:test": 50_000})
	s.Len(f.prerequisiteWaves(units, 8, 2), 1)
}

func (s *PlanStagesSuite) TestPlanStagesComputesTheSharedBuildOnceAhead() {
	f := Model{History: s.h, MemoryBudgetBytes: noBudget, Needs: s.needs}
	got := f.PlanStages(unitList(".:lint", ".:test"), 8, 2)
	s.Equal([][]string{{".:build"}}, names(got.Prerequisites[0]))
	s.Equal([][]string{{".:lint"}, {".:test"}}, names(got.Consumers))
}

func (s *PlanStagesSuite) TestPlanStagesKeepsUnitsTogetherWhenSplittingDoesNotPay() {
	h := measured(10_000, map[string]int64{".:build": 200_000, ".:lint": 50_000, ".:test": 50_000})
	f := Model{History: h, MemoryBudgetBytes: noBudget, Needs: s.needs}
	us := unitList(".:lint", ".:test")
	got := f.PlanStages(us, 8, 2)
	s.Empty(got.Prerequisites)
	s.Equal(f.Plan(us, 8), got.Consumers)
}

func (s *PlanStagesSuite) TestPlanStagesWithNoSharedPrerequisiteIsPlan() {
	f := Model{History: s.h, MemoryBudgetBytes: noBudget}
	us := unitList(".:lint", ".:test")
	got := f.PlanStages(us, 8, 2)
	s.Empty(got.Prerequisites)
	s.Equal(f.Plan(us, 8), got.Consumers)
}

func (s *PlanStagesSuite) TestPlanStagesComputesAPrerequisiteTwoProjectsNeedFirstWhenSplittingDoesNotPay() {
	h := measured(10_000, map[string]int64{".:build": 200_000, "docs:build": 50_000, "console:build": 50_000})
	needs := closures(map[string][]string{"docs:build": {".:build"}, "console:build": {".:build"}})
	f := Model{History: h, MemoryBudgetBytes: noBudget, Needs: needs}
	got := f.PlanStages(unitList("docs:build", "console:build"), 8, 2)
	s.Equal([][]string{{".:build"}}, names(got.Prerequisites[0]))
	s.Equal([][]string{{"console:build", "docs:build"}}, names(got.Consumers))
}

func (s *PlanStagesSuite) TestPlanStagesComputesAPrerequisiteOneOtherProjectNeedsFirst() {
	needs := closures(map[string][]string{"docs:build": {".:symbol-digest-generate"}})
	f := Model{History: s.h, MemoryBudgetBytes: noBudget, Needs: needs}
	got := f.PlanStages(unitList("docs:build"), 8, 2)
	s.Equal([][]string{{".:symbol-digest-generate"}}, names(got.Prerequisites[0]))
	s.Equal([][]string{{"docs:build"}}, names(got.Consumers))
}

func (s *PlanStagesSuite) TestPlanStagesTakesAUnitAnotherProjectNeedsOutOfStageOne() {
	needs := closures(map[string][]string{"docs:build": {".:build"}})
	f := Model{History: s.h, MemoryBudgetBytes: noBudget, Needs: needs}
	got := f.PlanStages(unitList(".:build", ".:lint", "docs:build"), 8, 2)
	s.Equal([][]string{{".:build"}}, names(got.Prerequisites[0]))
	s.ElementsMatch([]string{".:lint", "docs:build"}, slices.Concat(names(got.Consumers)...))
}

func (s *PlanStagesSuite) TestCrossingSkipsAPrerequisiteOfTheUnitsOwnProject() {
	s.Empty(Model{Needs: s.needs}.Crossing(unitList(".:lint", ".:test")))
}

func (s *PlanStagesSuite) TestCrossingSkipsAPrerequisiteThatReplays() {
	needs := closures(map[string][]string{"docs:build": {".:build"}})
	f := Model{Needs: needs}.Replaying(unitList(".:build"))
	s.Empty(f.Crossing(unitList("docs:build")))
}

func (s *PlanStagesSuite) TestCrossingNamesEachComputingPrerequisiteOfAnotherProjectOnce() {
	needs := closures(map[string][]string{
		"docs:build":    {".:build", ".:generate", "docs:install"},
		"console:build": {".:build"},
	})
	got := Model{Needs: needs}.Crossing(unitList("docs:build", "console:build"))
	s.Equal([]types.Unit{unit(".:build"), unit(".:generate")}, got)
}

func (s *PlanStagesSuite) TestReplayingLetsAStageRepeatWhatAnEarlierOneComputed() {
	f := Model{Needs: s.needs}.Replaying(unitList(".:build"))
	s.Empty(f.Repeats([][]types.Unit{unitList(".:lint"), unitList(".:test")}))
}

type DeclaredSuite struct{ suite.Suite }

func TestDeclaredSuite(t *testing.T) { suite.Run(t, new(DeclaredSuite)) }

// declaration is one target's slots and memory_mb.
type declaration struct{ Slots, MemoryMB int }

// declare is a Declared that gives each named project:target its declaration.
func declare(by map[string]declaration) func(types.Unit) (int, int) {
	return func(u types.Unit) (int, int) { return by[u.String()].Slots, by[u.String()].MemoryMB }
}

// fillsTheRunner declares each unit four slots and a race build's memory.
func fillsTheRunner(units ...string) func(types.Unit) (int, int) {
	by := map[string]declaration{}
	for _, u := range units {
		by[u] = declaration{Slots: 4, MemoryMB: 10240}
	}
	return declare(by)
}

func (s *DeclaredSuite) TestUnitsThatEachFillARunnerGetAShardEach() {
	h := measured(30_000, map[string]int64{"docs:build": 60_000})
	h.WorkspaceFallbackMs = 600_000
	races := []string{".:race-a", ".:race-b", ".:race-c", ".:race-d"}
	us := unitList(append([]string{"docs:build"}, races...)...)
	f := Model{History: h, Slots: 4, MemoryBudgetBytes: BudgetBytes(16384)}

	s.Len(f.Plan(us, 5), 1, "four one-slot guesses run at once, so one shard looks as fast")
	f.Declared = fillsTheRunner(races...)
	s.Equal([][]string{{".:race-a", "docs:build"}, {".:race-b"}, {".:race-c"}, {".:race-d"}}, names(f.Plan(us, 5)))
}

func (s *DeclaredSuite) TestASlotOverTheShardHoldsItAll() {
	f := Model{Slots: 4, Declared: declare(map[string]declaration{"a:test": {Slots: 16}, "b:test": {Slots: -1}})}
	s.Equal(int64(4), f.width(unit("a:test")))
	s.Equal(int64(1), f.width(unit("b:test")))
	s.Equal(int64(1), f.width(unit("c:test")), "undeclared holds one")
}

func (s *DeclaredSuite) TestDeclaredMemoryStandsInForAMissingPeak() {
	h := measured(600_000, map[string]int64{"a:test": 60_000, "b:test": 60_000})
	us := unitList("a:test", "b:test")
	f := Model{History: h, Slots: 2, MemoryBudgetBytes: 12 << 30}

	s.Len(f.Plan(us, 8), 1, "no peak and no declaration counts as zero")
	s.Equal(us, f.UnmeasuredPeaks(us))
	f.Declared = declare(map[string]declaration{"a:test": {MemoryMB: 7 << 10}, "b:test": {MemoryMB: 6 << 10}})
	s.Len(f.Plan(us, 8), 2, "13GB declared exceeds a 12GB budget")
	s.Empty(f.UnmeasuredPeaks(us))
}

func (s *DeclaredSuite) TestARecordedPeakOutranksTheDeclaration() {
	h := measured(1, map[string]int64{"a:test": 60_000})
	seedPeak(&h, "a", "test", 1<<30)
	f := Model{History: h, Slots: 1, MemoryBudgetBytes: 2 << 30, Declared: fillsTheRunner("a:test")}
	s.Empty(f.OverBudget([][]types.Unit{unitList("a:test")}), "the recorded 1GB, not the declared 10GB")
}

func (s *DeclaredSuite) TestTargetsThatEachFillTheSlotsPeakOneAtATime() {
	us := unitList(".:race-a", ".:race-b")
	f := Model{Slots: 4, MemoryBudgetBytes: 12 << 30, Declared: fillsTheRunner(".:race-a", ".:race-b")}
	s.Equal(int64(10240)<<20, f.peak(us))
	s.Empty(f.OverBudget([][]types.Unit{us}))
}

func (s *DeclaredSuite) TestAPeakCountsWhatFitsBesideTheLargest() {
	f := Model{Slots: 4, Declared: declare(map[string]declaration{
		"a:test": {Slots: 3, MemoryMB: 8 << 10},
		"b:test": {Slots: 2, MemoryMB: 4 << 10},
		"c:test": {Slots: 1, MemoryMB: 1 << 10},
	})}
	s.Equal(int64(9)<<30, f.peak(unitList("a:test", "b:test", "c:test")), "a leaves one slot, too few for b")
}

func (s *DeclaredSuite) TestAColdPlanCountsAWideTargetOncePerSlot() {
	us := unitList("a:race", "b:lint", "c:lint", "d:lint", "e:lint")
	f := Model{Slots: 4, MemoryBudgetBytes: noBudget}
	s.Equal([][]string{{"a:race", "c:lint", "e:lint"}, {"b:lint", "d:lint"}}, names(f.Plan(us, 2)))
	f.Declared = declare(map[string]declaration{"a:race": {Slots: 4}})
	s.Equal([][]string{{"a:race"}, {"b:lint", "c:lint", "d:lint", "e:lint"}}, names(f.Plan(us, 2)))
}
