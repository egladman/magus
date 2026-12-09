package types

import (
	"maps"
	"slices"
)

// TargetPolicy is one target's declared policy the guard reads without evaluating the
// workspace. It says whether the target needs approval and why, whether it is cached, the
// binary it relinks and why an integrator runs it. A needs_approval target also lists the
// targets that compose it.
type TargetPolicy struct {
	TargetRef
	NeedsApproval bool `json:"needs_approval,omitempty"`
	// Reason is the needs_approval reason, "" for a target that is not needs_approval.
	Reason    string `json:"reason,omitempty"`
	SkipCache bool   `json:"skip_cache,omitempty"`
	Relinks   string `json:"relinks,omitempty"`
	// Product is where a worker builds the Relinks binary, which no hook runs.
	// ProductTarget is the sibling target that writes it.
	Product       string `json:"product,omitempty"`
	ProductTarget string `json:"product_target,omitempty"`
	Integrates    string `json:"integrates,omitempty"`
	// ReachedBy is every target whose ctx.needs chain reaches this one at depth > 0
	// through no other needs_approval target. An approved run covers the chain under it.
	ReachedBy []TargetRef `json:"reached_by,omitempty"`
}

// TargetPolicyIndex is every target policy a workspace declares, resolved so a reader can
// tell what a run reaches without evaluating the workspace. Projects lists every project
// path in path order, even one declaring no policy, so an index naming no project came
// from no workspace. Targets holds each target that needs approval, relinks or integrates,
// sorted by TargetRef.Compare.
type TargetPolicyIndex struct {
	Projects []string       `json:"projects,omitempty"`
	Targets  []TargetPolicy `json:"targets,omitempty"`
	// Declared is each project's footprint, in Projects' order.
	Declared []DeclaredProject `json:"declared,omitempty"`
}

// Lookup is ref's declared policy, and false when ref declares none the index holds.
func (ix TargetPolicyIndex) Lookup(ref TargetRef) (TargetPolicy, bool) {
	for _, t := range ix.Targets {
		if t.TargetRef == ref {
			return t, true
		}
	}
	return TargetPolicy{}, false
}

// ProductBuild is the relinking policy whose product ref writes.
// It is false when no target in ref's project names ref as its product target.
func (ix TargetPolicyIndex) ProductBuild(ref TargetRef) (TargetPolicy, bool) {
	for _, t := range ix.Targets {
		if t.Project == ref.Project && t.ProductTarget != "" && t.ProductTarget == ref.Target {
			return t, true
		}
	}
	return TargetPolicy{}, false
}

// Products is every declared product path, workspace-relative, in index order.
func (ix TargetPolicyIndex) Products() []string {
	var out []string
	for _, t := range ix.Targets {
		if t.Product != "" {
			out = append(out, t.Product)
		}
	}
	return out
}

// NeedsApproval is the needs_approval targets of ix, in index order.
func (ix TargetPolicyIndex) NeedsApproval() []TargetPolicy {
	var out []TargetPolicy
	for _, t := range ix.Targets {
		if t.NeedsApproval {
			out = append(out, t)
		}
	}
	return out
}

// IndexTargetPolicies is what ws declares, in the form the knowledge store records. It
// holds every project path and each target with a policy the guard reads. A
// needs_approval target lists each composer whose ctx.needs chain reaches it, stopping at
// the first needs_approval target on a branch. A record and an opened workspace give the
// same index.
func IndexTargetPolicies(ws WorkspaceReader) TargetPolicyIndex {
	var ix TargetPolicyIndex
	projects := ws.All()
	at := map[TargetRef]int{}
	needsApproval := false
	for _, p := range projects {
		ix.Projects = append(ix.Projects, p.Path)
		ix.Declared = append(ix.Declared, declareProject(p))
		for _, name := range slices.Sorted(maps.Keys(p.TargetPolicies)) {
			pol := p.TargetPolicies[name]
			if !pol.NeedsApproval && pol.Relinks == "" && pol.Integrates == "" {
				continue
			}
			ref := TargetRef{Project: p.Path, Target: name}
			at[ref] = len(ix.Targets)
			needsApproval = needsApproval || pol.NeedsApproval
			ix.Targets = append(ix.Targets, TargetPolicy{
				TargetRef: ref, NeedsApproval: pol.NeedsApproval, Reason: pol.NeedsApprovalReason, SkipCache: pol.SkipCache,
				Relinks: pol.Relinks, Product: pol.Product, ProductTarget: pol.ProductTarget, Integrates: pol.Integrates,
			})
		}
	}
	if !needsApproval {
		return ix
	}
	// Only a target with a chain composes anything, so only those are walked.
	for _, p := range projects {
		for _, name := range slices.Sorted(maps.Keys(p.TargetChains)) {
			composer := TargetRef{Project: p.Path, Target: name}
			_ = WalkChain(p, name, ws.Get, func(v ChainVisit) error {
				if !v.Project.TargetPolicies[v.Target].NeedsApproval {
					return nil
				}
				if i, ok := at[TargetRef{Project: v.Project.Path, Target: v.Target}]; ok && v.Depth > 0 {
					ix.Targets[i].ReachedBy = append(ix.Targets[i].ReachedBy, composer)
				}
				return ErrSkipChain
			})
		}
	}
	return ix
}
