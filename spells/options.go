package spells

import (
	"maps"
	"slices"
)

// Options describes the sources and operations of a spell.
type Options struct {
	Sources    []string
	Operations map[string]Op
}

func (opts Options) apply(s *Spell) {
	s.sources = append(s.sources, opts.Sources...)
	if len(opts.Operations) == 0 {
		return
	}
	if s.ops == nil {
		s.ops = make(map[string]Op, len(opts.Operations))
	}
	for name, op := range opts.Operations {
		s.ops[name] = op.clone()
	}
}

// With derives a spell without changing the receiver. The callback can
// edit or remove existing operations and add new ones.
func (s *Spell) With(edit func(*Options)) *Spell {
	opts := Options{Sources: slices.Clone(s.sources), Operations: make(map[string]Op, len(s.ops))}
	for name, op := range s.ops {
		opts.Operations[name] = op.clone()
	}
	edit(&opts)
	next := *s
	next.sources, next.ops = nil, nil
	opts.apply(&next)
	return &next
}

func (op Op) clone() Op {
	op.Command = op.Command.clone()
	op.ModeArgs = slices.Clone(op.ModeArgs)
	if op.Service != nil {
		s := *op.Service
		s.Command = s.Command.clone()
		s.Start = s.Start.clone()
		s.Readiness = s.Readiness.clone()
		s.Stop = s.Stop.clone()
		op.Service = &s
	}
	if op.Install != nil {
		spec := *op.Install
		spec.Manifests = slices.Clone(spec.Manifests)
		for i := range spec.Manifests {
			m := &spec.Manifests[i]
			m.LockCandidates = slices.Clone(m.LockCandidates)
			m.Installs = maps.Clone(m.Installs)
			for lock, install := range m.Installs {
				install.Command = install.Command.clone()
				install.Stamps = slices.Clone(install.Stamps)
				install.Inputs = slices.Clone(install.Inputs)
				install.Tools = slices.Clone(install.Tools)
				m.Installs[lock] = install
			}
		}
		op.Install = &spec
	}
	return op
}

func (c Command) clone() Command {
	c.TestScope = slices.Clone(c.TestScope)
	c.PathScope = slices.Clone(c.PathScope)
	c.PathScopeFiles = slices.Clone(c.PathScopeFiles)
	c.Args = slices.Clone(c.Args)
	c.DefaultArgs = slices.Clone(c.DefaultArgs)
	c.TrailingArgs = slices.Clone(c.TrailingArgs)
	c.Charms = maps.Clone(c.Charms)
	for name, charm := range c.Charms {
		charm.Ops = slices.Clone(charm.Ops)
		c.Charms[name] = charm
	}
	c.Sources = slices.Clone(c.Sources)
	c.Secrets = maps.Clone(c.Secrets)
	c.EnvKeys = slices.Clone(c.EnvKeys)
	c.SlotsEnv = slices.Clone(c.SlotsEnv)
	c.Edits = slices.Clone(c.Edits)
	c.Hints = slices.Clone(c.Hints)
	c.Joins = maps.Clone(c.Joins)
	c.Groups = slices.Clone(c.Groups)
	return c
}
