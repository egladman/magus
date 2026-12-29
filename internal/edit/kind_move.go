package edit

import (
	"cmp"
	"slices"

	"github.com/egladman/magus/types"
)

func (x *expander) move(c types.SpliceChange) {
	if len(c.Paths) != 0 || c.Old != "" || c.New != "" || templated(c) || c.Count != "" ||
		c.Syntax != "" || c.Mode != "" || c.Recursive || c.Diff != "" || len(c.Ops) != 0 {
		x.refuse(c, "a move takes only its source and destination")
		return
	}
	m, refusal := cleanMove(types.Move{From: c.Path, To: c.To})
	if refusal.Reason != "" {
		x.out.Refused = append(x.out.Refused, refusal)
		return
	}
	if x.sources == nil {
		x.sources = map[string]string{}
	}
	if x.sources[m.From] != "" || x.sources[m.To] != "" {
		x.refuse(c, "another move uses the source or destination of the move to "+m.To)
		return
	}
	x.sources[m.From], x.sources[m.To] = m.From, m.From
	x.out.Moves = append(x.out.Moves, m)
}

func cleanMove(m types.Move) (types.Move, types.Refusal) {
	from, ok := localPath(m.From)
	if !ok || from == "." {
		return types.Move{}, types.Refusal{Path: m.From, Reason: notLocal}
	}
	to, ok := localPath(m.To)
	if !ok || to == "." {
		return types.Move{}, types.Refusal{Path: m.To, Reason: notLocal}
	}
	if from == to {
		return types.Move{}, types.Refusal{Path: from, Reason: "a move needs a different destination"}
	}
	return types.Move{From: from, To: to}, types.Refusal{}
}

func (p *Plan) resolveMoves(moves []types.Move, byPath map[string][]Site, busy func(string) bool) {
	claimed := make(map[string]bool, 2*len(moves))
	for _, raw := range moves {
		m, refusal := cleanMove(raw)
		if refusal.Reason != "" {
			p.refuse(refusal)
			continue
		}
		if claimed[m.From] || claimed[m.To] || busy(m.From) || busy(m.To) {
			p.refuse(types.Refusal{Path: m.From, Reason: "another change uses the source or destination of the move to " + m.To})
			continue
		}
		claimed[m.From], claimed[m.To] = true, true
		sites := append(byPath[m.From], byPath[m.To]...)
		delete(byPath, m.From)
		delete(byPath, m.To)
		source := p.removeFile(m.From)
		if source == nil {
			continue
		}
		after := source.before
		if len(sites) > 0 {
			after = p.resolveSites(source, sites)
			if after == nil {
				continue
			}
		}
		if p.graded(source) == nil {
			continue
		}
		mode := types.FileRegular
		if source.mode&0o111 != 0 {
			mode = types.FileExecutable
		}
		dest := p.newFile(m.To, after, source.mode, mode)
		if dest == nil {
			continue
		}
		p.files = append(p.files, source, dest)
		p.moves = append(p.moves, m)
	}
	slices.SortFunc(p.moves, func(a, b types.Move) int { return cmp.Compare(a.From, b.From) })
}

// Moves are the moves [Resolve] accepted, sorted by source. Empty for a
// refused plan.
func (p *Plan) Moves() []types.Move {
	if len(p.refused) > 0 {
		return nil
	}
	return slices.Clone(p.moves)
}
