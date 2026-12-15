package doctor

import (
	"fmt"

	"github.com/egladman/magus/internal/service/identity"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// collectMembers returns one detector Member per service target, named "path:target".
// Targets whose spell cannot render a command are skipped.
//
// The distinct reason comes from the static ServiceView, not the render:
// the rendered argv carries no trace of the opt-out.
func collectMembers(projects []*types.Project, charms []string) []identity.Member {
	var members []identity.Member
	for _, p := range projects {
		for _, s := range p.ResolvedSpells {
			for _, target := range s.Targets() {
				if !s.IsServiceTarget(target) {
					continue
				}
				cmd, ok := s.Command(target)
				if !ok {
					continue
				}
				args, err := cmd.PreviewArgs(charms)
				if err != nil {
					continue
				}
				svc := spell.Service{Command: spell.Command{Bin: cmd.Bin, Args: args}}
				if view, vok := s.ServiceView(target); vok && view != nil {
					svc.Distinct = view.Distinct
				}
				members = append(members, identity.Member{
					Name:    fmt.Sprintf("%s:%s", p.Path, target),
					Service: svc,
				})
			}
		}
	}
	return members
}

// NearDuplicates returns the near-duplicate clusters among the service targets
// of projects, over their rendered commands (see identity.NearDuplicates).
func NearDuplicates(projects []*types.Project, charms []string) []identity.Cluster {
	return identity.NearDuplicates(collectMembers(projects, charms))
}
