package types

import (
	"maps"
	"slices"
	"strings"
)

// DeclaredProject is one project's declared footprint, every glob rooted at the workspace.
// A reader tells from it which targets read or write a path without evaluating anything.
type DeclaredProject struct {
	Path    string `json:"path"`
	Sources []Glob `json:"sources,omitempty"`
	// Magusfile is the targets the project's magusfile exports, in its order.
	Magusfile []string `json:"magusfile,omitempty"`
	// Targets is each target that declares inputs or outputs, sorted by name.
	Targets []DeclaredTarget `json:"targets,omitempty"`
}

// DeclaredTarget is one target's own declared inputs and outputs.
type DeclaredTarget struct {
	Name    string `json:"name"`
	Inputs  []Glob `json:"inputs,omitempty"`
	Outputs []Glob `json:"outputs,omitempty"`
}

// Target is name's declaration in p, false when p declares no inputs or outputs for it.
func (p DeclaredProject) Target(name string) (DeclaredTarget, bool) {
	i, ok := slices.BinarySearchFunc(p.Targets, name, func(t DeclaredTarget, n string) int {
		return strings.Compare(t.Name, n)
	})
	if !ok {
		return DeclaredTarget{}, false
	}
	return p.Targets[i], true
}

// Project is path's declaration, false when the index holds no such project.
func (ix TargetPolicyIndex) Project(path string) (DeclaredProject, bool) {
	for _, p := range ix.Declared {
		if p.Path == path {
			return p, true
		}
	}
	return DeclaredProject{}, false
}

// declareProject is p's footprint.
func declareProject(p *Project) DeclaredProject {
	out := DeclaredProject{Path: p.Path, Magusfile: slices.Clone(p.MagusfileTargets)}
	for _, g := range p.Sources {
		out.Sources = append(out.Sources, g.Root(p.Path))
	}
	names := map[string]bool{}
	for name := range p.TargetInputs {
		names[name] = true
	}
	for name := range p.TargetOutputs {
		names[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		t := DeclaredTarget{Name: name}
		for _, r := range p.TargetInputs[name] {
			t.Inputs = append(t.Inputs, r.Rooted(p.Path))
		}
		for _, r := range p.TargetOutputs[name] {
			t.Outputs = append(t.Outputs, r.Rooted(p.Path))
		}
		out.Targets = append(out.Targets, t)
	}
	return out
}
