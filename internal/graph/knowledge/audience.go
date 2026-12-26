package knowledge

import (
	"slices"
	"strings"

	"github.com/egladman/magus/types"
)

// generatedSegment marks a directory whose code a target writes. Its imports say what a
// generator reaches for, not who reads the unit, so it never joins an audience.
const generatedSegment = "gen"

// placement measures where p's importers say it belongs, with no verdict. reachSegments
// are the path segments a spell declares as narrowing who may import. Callers hold
// ensureAdj.
func (g *Graph) placement(p string, reachSegments []string) types.DirPlacement {
	out := types.DirPlacement{Audience: g.audience(p)}
	out.Owner = g.owner(out.Audience)
	out.Reach, out.ReachDeclared = pathReach(p, reachSegments)
	return out
}

// audience is every hand-written directory outside p's subtree that imports p, sorted.
func (g *Graph) audience(p string) []string {
	out := []string{}
	for _, e := range g.incoming(dirID(p)) {
		from, ok := strings.CutPrefix(e.Source, types.KindDir+":")
		if !ok || e.Relation != types.RelationImports || from == p || within(from, p) || slices.Contains(strings.Split(from, "/"), generatedSegment) {
			continue
		}
		out = append(out, from)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// owner is the member of audience that every other member is, sits under, or imports
// directly. Audience is sorted, so when several qualify the outermost wins. "" means no
// member owns the whole audience.
func (g *Graph) owner(audience []string) string {
	imports := map[string]map[string]bool{}
	importsOf := func(d string) map[string]bool {
		if set, ok := imports[d]; ok {
			return set
		}
		set := map[string]bool{}
		for _, e := range g.outgoing(dirID(d)) {
			if to, ok := strings.CutPrefix(e.Target, types.KindDir+":"); ok && e.Relation == types.RelationImports {
				set[to] = true
			}
		}
		imports[d] = set
		return set
	}
	for _, candidate := range audience {
		if !slices.ContainsFunc(audience, func(a string) bool {
			return a != candidate && !within(a, candidate) && !importsOf(a)[candidate]
		}) {
			return candidate
		}
	}
	return ""
}

// pathReach is the parent of p's last segment that segments names, "." when none does.
// declared is false for empty segments: nobody said, which is not "anyone may import".
func pathReach(p string, segments []string) (reach string, declared bool) {
	if len(segments) == 0 {
		return "", false
	}
	parts := strings.Split(p, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if slices.Contains(segments, parts[i]) {
			if i == 0 {
				return ".", true
			}
			return strings.Join(parts[:i], "/"), true
		}
	}
	return ".", true
}

// within reports whether child sits strictly under parent; every directory but the root
// sits under ".".
func within(child, parent string) bool {
	if parent == "." {
		return child != "."
	}
	return strings.HasPrefix(child, parent+"/")
}
