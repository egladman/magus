package magus

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/egladman/magus/internal/workspace/tool"
	"github.com/egladman/magus/types"
)

// Tools reports the tools of the projects at the given paths, or of every project when none
// is given: each probed version, the window it is held to, and where its release cycle
// stands according to the wired lifecycle provider. `magus describe tools` and
// magus\describe.tool() both return it.
//
// It forks every tool's version probe, memoized per (spell, dir, bin), and the lifecycle
// provider fetches (see Lifecycles). A tool without a probe is skipped: a constant-keyed
// tool's token was typed by an author, not read off anything installed.
func (m *Magus) Tools(ctx context.Context, projects ...string) (types.ToolReport, error) {
	type reading struct {
		raw string
		err error
	}
	memo := map[string]reading{}
	var tools []types.ToolStatus
	for _, p := range m.ws.All() {
		if len(projects) > 0 && !slices.Contains(projects, p.Path) {
			continue
		}
		for _, sp := range p.ResolvedSpells {
			for _, bin := range sp.ToolNames() {
				t, _ := sp.Tool(bin) // ToolNames ranges the same map Tool reads
				if t.Probe.Bin == "" {
					continue
				}
				// Probing forks. An abandoned call stops rather than reporting failures
				// that only mean it was interrupted.
				if err := ctx.Err(); err != nil {
					return types.ToolReport{}, err
				}
				k := fmt.Sprintf("%s\x00%s\x00%s", sp.Name(), p.Dir, bin)
				r, hit := memo[k]
				if !hit {
					r.raw, r.err = sp.ProbeVersion(ctx, bin, p.Dir)
					memo[k] = r
				}
				tools = append(tools, tool.Status(p.Path, bin, sp.Name(), t, p.ToolBounds[bin], r.raw, r.err))
			}
		}
	}
	status, lifecycles, err := m.Lifecycles(ctx, tools...)
	if err != nil {
		return types.ToolReport{}, err
	}
	now := time.Now()
	for i := range tools {
		tool.JoinLifecycle(&tools[i], status.State, lifecycles, now)
	}
	tool.Sort(tools)
	return types.ToolReport{
		Definition: types.ToolDefinition,
		Workspace:  m.ws.Root,
		Count:      len(tools),
		Lifecycle:  status,
		Tools:      tools,
	}, nil
}
