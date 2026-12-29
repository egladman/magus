package doctor

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
)

// MGS1060 at load covers project sources. Compare each target input's
// declared owner with its directory. Expanding **/*.go against today's files
// would blame the reader for every nested project.
func checkImplicitProjectReads(projects []*types.Project) check.Check {
	const name = "implicit-project-reads"
	var dirs []string
	var root string
	for _, p := range projects {
		if p.Path == types.RootProject {
			root = p.Path
		} else {
			dirs = append(dirs, p.Path)
		}
	}

	type read struct{ project, target, owner string }
	groups := make(map[read][]string)
	for _, p := range projects {
		inspect := func(target string, ref types.InputRef) {
			// A trailing slash lets NestedOwner recognize an exact directory too.
			pattern := ref.Rooted(p.Path).Pattern
			owner := cmp.Or(types.NestedOwner(pattern+"/", dirs), root)
			if owner == "" || owner == cmp.Or(ref.Project, p.Path) {
				return
			}
			key := read{p.Path, target, owner}
			groups[key] = append(groups[key], ref.Glob)
		}
		for target, refs := range p.TargetInputs {
			for _, ref := range refs {
				inspect(target, ref)
			}
		}
		// An in-place edit also keys the target on the existing file.
		for target, refs := range p.TargetUpdates {
			for _, ref := range refs {
				inspect(target, types.InputRef(ref))
			}
		}
	}
	if len(groups) == 0 {
		return check.Check{Name: name, Status: check.OK, Message: "target reads name their owning projects"}
	}
	details := make([]string, 0, len(groups))
	for key, patterns := range groups {
		slices.Sort(patterns)
		details = append(details, fmt.Sprintf("%s:%s reads files owned by project %q through %q",
			key.project, key.target, key.owner, slices.Compact(patterns)))
	}
	slices.Sort(details)
	return check.Check{
		Name:    name,
		Status:  check.Advice,
		Message: fmt.Sprintf("%d target and owner pair(s) have file inputs naming the wrong project. "+
			"Run analysis in the owning project or import it and use alias.file(...) for shared files. "+
			"Order generated files with ctx.needs (see %s)", len(details), types.CodeURL(types.SourceGlobInAnotherProject)),
		Details: details,
	}
}

// A typed file input adds a project edge. Only a dependency on the target
// that writes this exact output also orders its production.
func orderedOutput(deps, producers []types.CrossTargetRef) bool {
	return slices.ContainsFunc(producers, func(producer types.CrossTargetRef) bool {
		return slices.Contains(deps, producer)
	})
}
