package magus

import (
	"context"
	"log/slog"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/workspace/lock"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/daemon"
)

// MachineClaims is what a run of targets, under charms and with extraArgs forwarded,
// would ask the machine budget for. `magus doctor` reads one claim per admitted step.
//
// The steps are the selected targets and every ctx.needs member they reach, in
// any project, transitively. A cacheable composer's members name it as Under.
func (m *Magus) MachineClaims(ctx context.Context, targets []types.Target, charms, extraArgs []string) []budget.Claim {
	size := newClaimSizer(m.measuredRuns(m.loadHistory(ctx)), forecast.NewShape(charms, extraArgs), m.chainReadsCharm)
	capacity := m.limiter().Capacity()
	out := make([]budget.Claim, 0, len(targets))
	seen := map[types.TargetRef]bool{}
	var claim func(p *types.Project, target string, composer *cache.Step)
	claim = func(p *types.Project, target string, composer *cache.Step) {
		ref := types.TargetRef{Project: p.Path, Target: target}
		if seen[ref] {
			return
		}
		seen[ref] = true
		var step cache.Step
		var under string
		if composer != nil && !composer.NoCache {
			step = m.inlineStep(p, target, size)
			under = types.TargetRef{Project: composer.ProjectPath, Target: composer.Target}.Ref()
		} else {
			step = m.buildStep(p, target)
			if size != nil {
				if m.sizeClaim(ctx, &step, p, target, size); step.ClaimErr != nil {
					slog.WarnContext(ctx, "slot claim unresolved; the run fails this step at admission",
						slog.String("project", p.Path), slog.String("target", target), attr.Error(step.ClaimErr))
				}
			}
		}
		slots := max(step.Slots, 1)
		if capacity > 0 {
			slots = min(slots, capacity)
		}
		out = append(out, budget.Claim{
			Project: p.Path, Target: target, DeclaredBy: step.MemoryDeclaredBy, Under: under,
			MemoryMB: step.MemoryMB, Profile: step.MemoryProfile, Sizing: step.MemorySizing, Slots: slots,
			SlotsFloor: min(step.SlotsFloor, slots),
		})
		for _, member := range p.TargetChains[target] {
			owner := p
			if member.Project != "" {
				owner = m.Get(member.Project)
			}
			if owner != nil {
				claim(owner, member.Target, &step)
			}
		}
	}
	for _, t := range targets {
		if p := m.Get(t.Path); p != nil {
			claim(p, t.Name, nil)
		}
	}
	return out
}

// PipeWaits reports every run in this workspace waiting, before taking its locks, on the
// magus upstream of it in a pipe. A record whose waiter has exited is swept.
func (m *Magus) PipeWaits() []daemon.PipeWait {
	return lock.PipeWaits(resolveCacheDir(m.ws.Root, m.cfg), m.ws.Root)
}

// HeldLocks reports the workspace project locks with readable owner records.
func (m *Magus) HeldLocks() []daemon.Lock {
	return lock.Held(resolveCacheDir(m.ws.Root, m.cfg), m.ws.Root)
}
