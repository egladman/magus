package magus

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/spell"
	"github.com/egladman/magus/internal/sys/mem"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// slotWaitFloor is the least slot wait worth a nudge. It is the cadence at which magus
// already treats a wait as worth telling the reader about (the machine budget and the
// project lock both heartbeat at 15s); below it the win from a wider pool is inside the
// variance of an ordinary run.
const slotWaitFloor = 15 * time.Second

// slotPressure is what a run knows, once it ends, about whether its width held it back.
type slotPressure struct {
	waited              time.Duration
	width               int
	aggressiveWidth     int
	explicitConcurrency bool
	profile             types.ConcurrencyProfile
}

// nudge returns the one line suggesting the aggressive profile, or "" when the run
// has no case for it.
func (p slotPressure) nudge() string {
	switch {
	case p.explicitConcurrency, p.profile == types.ProfileAggressive:
		// The user chose a width; second-guessing that choice is noise.
		return ""
	case p.aggressiveWidth <= p.width, p.waited < slotWaitFloor:
		return ""
	}
	return fmt.Sprintf("this run waited %s for slots; concurrency_profile: aggressive would have given it %d",
		p.waited.Round(time.Second), p.aggressiveWidth)
}

// ConcurrencyNudge returns a one-line suggestion to raise concurrency_profile when this
// Magus's targets queued for slots while cores the aggressive profile would use sat
// idle, and "" otherwise. The caller decides whether and how often to print it.
//
// Silent when concurrency was set explicitly and when the profile is already
// aggressive. A caller whose limiter spans other invocations' runs (the server's) does
// not ask: a wait there is not this invocation's profile.
func (m *Magus) ConcurrencyNudge() string {
	if m.cache == nil {
		return ""
	}
	aggressiveWidth, _ := cache.ClampConcurrency(cache.ProfileConcurrency(types.ProfileAggressive))
	return slotPressure{
		waited:              m.slotWaits.Waited(),
		width:               m.limiter().Capacity(),
		aggressiveWidth:     aggressiveWidth,
		explicitConcurrency: m.cfg.Concurrency > 0,
		profile:             m.cfg.ConcurrencyProfile,
	}.nudge()
}

// hostUsableBytes is the memory this process may commit, read once. buildStep
// consults it per target, and the answer cannot change while the process runs.
//
// Usable rather than total: in a memory-limited container the machine's own figure
// is memory this build can never have, and sizeClaim sizes real work against it.
func (m *Magus) hostUsableBytes() int64 {
	m.hostMemOnce.Do(func() { m.hostMemBytes = mem.UsableBytes(context.Background()) })
	return m.hostMemBytes
}

// sizeClaim sets step's memory and slot claim and how each was sized, and returns that
// sizing. size is nil to claim the declarations as written, or newClaimSizer's answer.
// A failing policy sets the step's ClaimErr, leaving slots unset.
func (m *Magus) sizeClaim(ctx context.Context, step *cache.Step, p *types.Project, target string, size *claimSizer) budget.Sizing {
	mb := p.TargetPolicies[target].MemoryMB
	var sizing budget.Sizing
	var profile budget.Profile
	if size != nil {
		mb, sizing, profile = size.memory(p, target, mb)
	}
	capacity := m.limiter().Capacity()
	slots, err := m.claimSlots(ctx, p, target, size, capacity)
	step.SlotOps, step.SlotFoldUnread = slots.ops, slots.unread
	if err != nil {
		step.ClaimErr = err
		return sizing
	}
	budgetMB := mem.BudgetMB(m.hostUsableBytes(), m.cfg.ConcurrencyProfile)
	step.Slots = slotsForPolicy(slots.claim.Ceiling, mb, capacity, budgetMB, m.cache.MachineArbitrated())
	sizing.Slots = slots.sizing
	if step.Slots > slots.claim.Ceiling {
		sizing.Slots = budget.SlotSizing{Source: budget.SlotsForMemory}
	}
	step.SlotsFloor = min(slots.claim.Floor, step.Slots)
	step.MemoryMB, step.MemorySizing, step.MemoryProfile, step.MemoryDeclaredBy = max(mb, 0), sizing, profile, ""
	if mb > 0 {
		step.MemoryDeclaredBy = target
	}
	return sizing
}

// slotClaim is a target's resolved slot claim and what it folded.
type slotClaim struct {
	claim  types.SlotClaim
	sizing budget.SlotSizing
	// ops are the "spell::op" ops whose policies the claim folds.
	ops []string
	// unread reports a call the static read could not name.
	unread bool
}

// claimSlots resolves target's slot claim. A `slots` cap answers alone. Each reached op
// asks its project's, spell's and workspace's policies, then the built-in default.
// Answers fold by the larger floor and ceiling. An unread fold asks the workspace's.
func (m *Magus) claimSlots(ctx context.Context, p *types.Project, target string, size *claimSizer, capacity int) (slotClaim, error) {
	measures, builtin, measured := slotMeasures(p, target, size, capacity)
	if measures.DeclaredSlots > 0 {
		return slotClaim{claim: builtin, sizing: measured.sizing}, nil
	}
	ops := targetSlotOps(p, target)
	out := slotClaim{sizing: measured.sizing, unread: slices.Contains(p.DynamicSpellTargets, target)}
	for _, op := range ops {
		out.ops = append(out.ops, fmt.Sprintf("%s::%s", op.spellName, op.name))
		measures.Ops = append(measures.Ops, op.name)
	}
	var workspace types.SlotPolicy
	if m.ws != nil {
		if root := m.ws.Get("."); root != nil {
			workspace = root.WorkspaceSlotPolicy
		}
	}
	if len(ops) == 0 || out.unread {
		claim, err := answerSlots(ctx, measures, builtin, workspace)
		out.claim = clampClaim(measured.widen(claim), capacity)
		return out, err
	}
	var folded types.SlotClaim
	for _, op := range ops {
		var spellPolicy types.SlotPolicy
		if op.spell != nil && op.spell.SlotPolicy() != nil {
			var err error
			if spellPolicy, err = spellSlotPolicy(ctx, op.spell); err != nil {
				return out, err
			}
		}
		opMeasures := measures
		opMeasures.Op = op.name
		claim, err := answerSlots(ctx, opMeasures, builtin, p.SlotPolicy, spellPolicy, workspace)
		if err != nil {
			return out, err
		}
		folded = types.SlotClaim{Floor: max(folded.Floor, claim.Floor), Ceiling: max(folded.Ceiling, claim.Ceiling)}
	}
	out.claim = clampClaim(measured.widen(folded), capacity)
	return out, nil
}

// answerSlots is the first of layers that answers, else builtin. A nil layer does not
// answer.
func answerSlots(ctx context.Context, m types.SlotMeasures, builtin types.SlotClaim, layers ...types.SlotPolicy) (types.SlotClaim, error) {
	for _, policy := range layers {
		if policy != nil {
			return policy(ctx, m)
		}
	}
	return builtin, nil
}

// clampClaim clamps both ends of c to capacity, unless the budget is unlimited.
func clampClaim(c types.SlotClaim, capacity int) types.SlotClaim {
	if capacity > 0 {
		c.Floor, c.Ceiling = min(c.Floor, capacity), min(c.Ceiling, capacity)
	}
	return c
}

// slotMeasures is what core hands target's policies, the built-in claim, and what its
// runs measured. A cap's claim is exact: the measured width, never above the cap, or
// the cap when unmeasured.
func slotMeasures(p *types.Project, target string, size *claimSizer, capacity int) (types.SlotMeasures, types.SlotClaim, slotWidth) {
	declared := p.TargetPolicies[target].Slots
	measures := types.SlotMeasures{Cores: runtime.NumCPU(), BudgetSlots: capacity, DeclaredSlots: declared, Target: target}
	measured := slotWidth{sizing: budget.SlotSizing{Source: budget.SlotsUnmeasured}}
	if size != nil {
		measured = size.slots(p, target, capacity)
	}
	if measured.claim > 0 {
		measures.History = types.SlotHistory{Runs: measured.sizing.Samples, P75CPUPerWall: float64(measured.claim)}
	}
	if declared > 0 {
		charge := measured.claim
		if charge == 0 || charge > declared {
			charge, measured.sizing = declared, budget.SlotSizing{Source: budget.SlotsDeclared}
		}
		// A cap wider than the machine still seats when the step runs alone.
		if capacity > 0 {
			charge = min(charge, capacity)
		}
		return measures, types.SlotClaim{Floor: charge, Ceiling: charge}, measured
	}
	// Two slots, or a quarter of the cores when that is more: a step never starts at one
	// slot unless a policy says so.
	floor := max(2, runtime.NumCPU()/4)
	return measures, types.SlotClaim{Floor: floor, Ceiling: floor}, measured
}

// slotWidth is what a target's runs measured, in slots. The zero value is too few runs.
type slotWidth struct {
	// claim is the width the runs argue for: what they used, or twice a claim they
	// saturated. It is never below used.
	claim int
	// used is the width the runs kept busy.
	used   int
	sizing budget.SlotSizing
}

// widen raises c to the runs. The floor rises to what they used, so a queue never
// seats the target below it. The ceiling alone takes a doubled claim, so seating never
// waits for it.
func (w slotWidth) widen(c types.SlotClaim) types.SlotClaim {
	return types.SlotClaim{Floor: max(c.Floor, w.used), Ceiling: max(c.Ceiling, w.claim)}
}

// slotOp is one op a target's body reaches. spell is nil when no spell bound to the
// project carries it, so its claim asks past the spell layer.
type slotOp struct {
	spell     *spells.Spell
	spellName string
	name      string
}

// targetSlotOps is the ops target's body statically reaches (Project.TargetSpellOps).
// A target that is itself a spell op, with no body to walk, reaches that op.
func targetSlotOps(p *types.Project, target string) []slotOp {
	resolved := func(name string) *spells.Spell {
		i := slices.IndexFunc(p.ResolvedSpells, func(s *spells.Spell) bool { return s.Name() == name })
		if i < 0 {
			return nil
		}
		return p.ResolvedSpells[i]
	}
	var ops []slotOp
	for _, use := range p.TargetSpellOps[target] {
		sp := resolved(use.Spell)
		for _, name := range use.Ops {
			ops = append(ops, slotOp{spell: sp, spellName: use.Spell, name: name})
		}
	}
	if len(ops) > 0 {
		return ops
	}
	for _, s := range p.ResolvedSpells {
		if _, ok := s.Op(target); ok {
			ops = append(ops, slotOp{spell: s, spellName: s.Name(), name: target})
		}
	}
	return ops
}

// spellPolicies holds each spell's loaded slot policy, keyed by *spells.Spell. A
// policy's session is costly, and every step built asks for it.
var spellPolicies sync.Map

type loadedSpellPolicy struct {
	policy types.SlotPolicy
	err    error
}

// spellSlotPolicy loads sp's slot policy, which sp declares, once per process, reading a
// module beside the spell from its assets. The session outlives ctx, so it drops ctx's
// cancellation.
func spellSlotPolicy(ctx context.Context, sp *spells.Spell) (types.SlotPolicy, error) {
	if v, ok := spellPolicies.Load(sp); ok {
		if l, isLoaded := v.(loadedSpellPolicy); isLoaded {
			return l.policy, l.err
		}
	}
	src := sp.SlotPolicy()
	label, module := "spell "+sp.Name(), src.Source
	var err error
	if module == "" {
		file := strings.TrimPrefix(src.Module, "./") + ".buzz"
		label = fmt.Sprintf("spell %s: %s", sp.Name(), file)
		var data []byte
		if data, err = sp.ReadAsset(file); err == nil {
			module = string(data)
		}
	}
	var policy types.SlotPolicy
	if err == nil {
		policy, err = spell.LoadSlotPolicy(context.WithoutCancel(ctx), label, module, src.Func)
	}
	if err != nil {
		err = fmt.Errorf("%s: slot policy: %w", label, err)
	}
	spellPolicies.Store(sp, loadedSpellPolicy{policy: policy, err: err})
	return policy, err
}

// minMeasuredRuns is how many successful measured runs a claim needs before it is
// sized from them: the floor forecast already sets before trusting a duration
// percentile. One or two runs may both be narrow or warm-cached ones; a third that
// agrees makes the figure worth sizing a machine against.
const minMeasuredRuns = 3

// claimSizer sizes claims from the measured runs of one shape: the charms and forwarded
// args an invocation runs every target with. reads says which of those charms a target's
// chain reads; each target is sized with only those, so a charm it never reads does not
// split its runs.
type claimSizer struct {
	runs  *forecast.MeasuredRuns
	shape forecast.Shape
	reads func(p *types.Project, target, charm string) bool
}

// newClaimSizer is nil when there is no history to read, which leaves every claim at
// its declaration.
func newClaimSizer(runs *forecast.MeasuredRuns, shape forecast.Shape, reads func(p *types.Project, target, charm string) bool) *claimSizer {
	if runs == nil {
		return nil
	}
	return &claimSizer{runs: runs, shape: shape, reads: reads}
}

// readShape is the sizer's shape keeping the charms target's chain reads. The predicate
// also filters every recorded run's charms, so each answer is walked once.
func (s *claimSizer) readShape(proj *types.Project, target string) forecast.Shape {
	read := map[string]bool{}
	return s.shape.Reading(func(charm string) bool {
		r, ok := read[charm]
		if !ok {
			r = s.reads(proj, target, charm)
			read[charm] = r
		}
		return r
	})
}

// memory sizes target's memory claim; declaredMB is 0 when it declares none. See
// sizeMemoryClaim.
func (s *claimSizer) memory(proj *types.Project, target string, declaredMB int) (int, budget.Sizing, budget.Profile) {
	shape := s.readShape(proj, target)
	same, all := s.runs.Peak(proj.Path, target, shape)
	var full forecast.Measurement
	if shape.Narrowed {
		full, _, _ = trustedMeasurement(s.runs.Peak(proj.Path, target, shape.Full()))
	}
	return sizeMemoryClaim(target, declaredMB, same, all, full, s.runs.Profile(proj.Path, target, shape))
}

// slots is the width target's runs measured, each figure capped at capacity. See
// sizeSlotClaim.
func (s *claimSizer) slots(proj *types.Project, target string, capacity int) slotWidth {
	shape := s.readShape(proj, target)
	same, all := s.runs.Width(proj.Path, target, shape)
	claim, sizing := sizeSlotClaim(same, all, capacity)
	same, all = s.runs.UsedWidth(proj.Path, target, shape)
	used, _ := sizeSlotClaim(same, all, capacity)
	// A tool that ignores its grant can use more than twice the claim it saturated.
	return slotWidth{claim: max(claim, used), used: used, sizing: sizing}
}

// trustedMeasurement picks what a claim is sized from: the runs of this shape, else
// every run of the target, and neither when fewer than minMeasuredRuns measured it.
func trustedMeasurement(sameShape, anyShape forecast.Measurement) (forecast.Measurement, budget.Sizing, bool) {
	switch {
	case sameShape.Runs >= minMeasuredRuns:
		return sameShape, budget.Sizing{Samples: sameShape.Runs}, true
	case anyShape.Runs >= minMeasuredRuns:
		return anyShape, budget.Sizing{Samples: anyShape.Runs, AnyShape: true}, true
	}
	return forecast.Measurement{}, budget.Sizing{}, false
}

// sizeMemoryClaim is the highest measured peak in MiB, capped by a
// declaration; too few runs claim the declaration. fullPeak caps a narrowed
// shape. A curve short of minMeasuredRuns runs is held flat, said in Fallback.
func sizeMemoryClaim(target string, declaredMB int, sameShape, anyShape, fullPeak forecast.Measurement, profile budget.Profile) (int, budget.Sizing, budget.Profile) {
	peak, sizing, ok := trustedMeasurement(sameShape, anyShape)
	if !ok {
		return declaredMB, budget.Sizing{}, budget.Profile{}
	}
	if !sizing.AnyShape && fullPeak.Runs > 0 {
		peak.Value = min(peak.Value, fullPeak.Value)
	}
	mb := int(math.Ceil(float64(peak.Value) / (1 << 20)))
	if declaredMB > 0 && mb >= declaredMB {
		mb, sizing = declaredMB, budget.Sizing{}
	}
	if profile.Runs < minMeasuredRuns {
		sizing.Fallback = fmt.Sprintf("%s: no memory curve for this shape (%d of %d runs); claimed the %s peak",
			target, profile.Runs, minMeasuredRuns, budget.FormatMB(mb))
		return mb, sizing, budget.Profile{}
	}
	if declaredMB > 0 {
		for i, bucket := range profile.Curve {
			profile.Curve[i] = min(bucket, uint32(declaredMB))
		}
	}
	return mb, sizing, profile
}

// sizeSlotClaim is a width forecast.MeasuredRuns measured, capped at capacity, or 0
// when too few runs measured it. Its Width doubles a claim the runs saturated, so a
// target held to its slots (spawn.SeatJobserver) measures its way wider.
func sizeSlotClaim(sameShape, anyShape forecast.Measurement, capacity int) (int, budget.SlotSizing) {
	width, measured, ok := trustedMeasurement(sameShape, anyShape)
	if !ok {
		return 0, budget.SlotSizing{Source: budget.SlotsUnmeasured}
	}
	sizing := budget.SlotSizing{Source: budget.SlotsMeasured, Samples: measured.Samples, AnyShape: measured.AnyShape}
	if capacity > 0 {
		return min(int(width.Value), capacity), sizing
	}
	return int(width.Value), sizing
}

// slotsForPolicy resolves a target's declared policy to the number of concurrency
// slots it holds.
//
// With no broker the local pool is the only arbiter, so memory is converted at
// budgetMB (mem.BudgetMB) over the pool's width per slot and the larger spelling wins:
// they describe the same resource, and the safe reading of a disagreement is the more
// conservative one. See types.Target.MemoryMB for why memory is usually the one known.
//
// A brokered claim keeps slots as given: the broker holds megabytes and slots apart,
// and converting would count the memory twice in two units.
//
// Returns slots unchanged when memory is undeclared, when the host is
// unmeasurable (budgetMB 0), or when the slot budget is unlimited.
func slotsForPolicy(slots, memoryMB, slotBudget, budgetMB int, brokered bool) int {
	if brokered || memoryMB <= 0 || slotBudget <= 0 || budgetMB <= 0 {
		return slots
	}
	perSlotMB := budgetMB / slotBudget
	if perSlotMB <= 0 {
		return slots
	}
	// Round up: rounding down would admit a peer against memory this target has
	// already claimed.
	need := (memoryMB + perSlotMB - 1) / perSlotMB
	if need > slots {
		return need
	}
	return slots
}
