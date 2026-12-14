package knowledge

import (
	"cmp"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/types"
)

// The precedent miner counts, over the whole index, the shapes a later rule would measure a
// change against. It reads the same facts the conformance lens does (namespaces, defines and
// references edges, calls, the declaration shape a language's reader reports) and applies the
// same gates, so a row it calls established is one the lens would too.

// precedentCited caps the following cases a row names.
const precedentCited = 3

// PrecedentOptions scopes [Graph.Precedents].
type PrecedentOptions struct {
	// Generated holds the workspace-relative paths that are generated output. Generated and
	// test code is never counted.
	Generated map[string]bool
	// Conformance supplies the imported-packages ceilings and the gates that make a row established,
	// taken as given. A layer with no configured or committed imported-packages value gets no fan-out
	// row.
	Conformance types.ConformanceOptions
}

// Precedents mines the precedents g's cases establish; g must carry its symbols. Rows come
// back ordered by family, scope and key, so two runs over one graph agree byte for byte. A graph
// with no symbols yields no symbol rows, never an error.
// The needs-direction rows read the targets alone.
func (g *Graph) Precedents(o PrecedentOptions) []types.Precedent {
	x := newNamingIndex(g, ConformanceChange{Generated: o.Generated, Conformance: o.Conformance})
	m := precedentMiner{g: g, x: x, conformance: o.Conformance, fileNS: g.fileNamespaces()}
	pk := m.packages()
	rows := slices.Concat(m.depDirection(pk), m.importedPackages(pk), m.errorSentinelName(), m.testPackageName(pk),
		m.paramNameByType(), m.paramOrder(), m.contextFirst(), m.errorLast(), m.needsDirection())
	for i := range rows {
		r := &rows[i]
		if r.Cohort > 0 {
			r.Share = float64(r.Follow) / float64(r.Cohort)
		}
		// A fan-out ceiling is configured, not mined from the cohort, so how many packages sit
		// under it says how tight it is and gates nothing; only the cohort does.
		r.Established = r.Cohort >= x.gates.MinCohort && (r.Family == types.PrecedentImportedPackages || r.Share >= x.gates.MinShare)
	}
	slices.SortFunc(rows, func(a, b types.Precedent) int {
		return cmp.Or(
			cmp.Compare(a.Family, b.Family),
			cmp.Compare(a.Scope.Language, b.Scope.Language),
			slices.Compare(a.Scope.Layers, b.Scope.Layers),
			cmp.Compare(a.Key.Prefix, b.Key.Prefix),
			cmp.Compare(a.Key.Type, b.Key.Type),
			slices.Compare(a.Key.Order, b.Key.Order),
			cmp.Compare(a.Key.From, b.Key.From),
			cmp.Compare(a.Key.To, b.Key.To),
		)
	})
	return rows
}

type precedentMiner struct {
	g           *Graph
	x           *namingIndex
	conformance types.ConformanceOptions
	fileNS      map[string][]string
}

// precedentPackages places each workspace package: its directory and the top-level directory
// (its layer) that holds it.
type precedentPackages struct {
	// deps leaves out what generated files import: a generated package is imported like any
	// other, but what it imports is its generator's decision, even beside hand-written files.
	deps  packageGraph
	dir   map[string]string
	layer map[string]string
	// ns is each directory's first namespace, the node a dep case names.
	ns map[string]string
}

// packages takes each package's layer from its dir node's declared AttrLayer, else the
// first segment of its directory ("." for the root). The fallback reads the path alone:
// a top-level directory holding only nested projects may have no node.
func (m precedentMiner) packages() precedentPackages {
	pk := precedentPackages{
		deps: m.g.packageDepsExcept(m.x.generated), dir: map[string]string{}, layer: map[string]string{},
		ns: map[string]string{},
	}
	for id, nss := range m.fileNS {
		n := m.g.nodes[id]
		if n.Kind != types.KindFile || types.IsTestPath(n.Source) {
			continue
		}
		dir := path.Dir(n.Source)
		for _, ns := range nss {
			if cur, ok := pk.dir[ns]; !ok || dir < cur {
				pk.dir[ns] = dir
			}
		}
	}
	for ns, dir := range pk.dir {
		if cur, ok := pk.ns[dir]; !ok || ns < cur {
			pk.ns[dir] = ns
		}
		if declared := m.g.nodes[dirID(dir)].Attrs[types.AttrLayer]; declared != "" {
			pk.layer[ns] = declared
			continue
		}
		pk.layer[ns], _, _ = strings.Cut(dir, "/")
	}
	return pk
}

// depCase names the package in dir as a case importing imports.
func (pk precedentPackages) depCase(dir string, imports ...string) types.Case {
	return types.Case{Node: pk.ns[dir], Source: dir, Imports: imports}
}

type dirEdge struct{ from, to string }

// depDirection counts, for each pair of layers, the package imports running each way. The
// majority direction is the key and the minority edges are the departures. Imports within
// one layer say nothing about direction and are not counted.
func (m precedentMiner) depDirection(pk precedentPackages) []types.Precedent {
	edges := map[[2]string]map[dirEdge]bool{}
	for from, tos := range pk.deps {
		lf := pk.layer[from]
		if lf == "" {
			continue
		}
		for to := range tos {
			lt := pk.layer[to]
			if lt == "" || lt == lf {
				continue
			}
			k := [2]string{lf, lt}
			if edges[k] == nil {
				edges[k] = map[dirEdge]bool{}
			}
			edges[k][dirEdge{pk.dir[from], pk.dir[to]}] = true
		}
	}
	pairs := map[[2]string]bool{}
	for k := range edges {
		pairs[[2]string{min(k[0], k[1]), max(k[0], k[1])}] = true
	}
	out := make([]types.Precedent, 0, len(pairs))
	for p := range pairs {
		fwd, back := p, [2]string{p[1], p[0]}
		if len(edges[back]) > len(edges[fwd]) {
			fwd, back = back, fwd
		}
		follow := slices.SortedFunc(maps.Keys(edges[fwd]), compareDirEdges)
		depart := slices.SortedFunc(maps.Keys(edges[back]), compareDirEdges)
		row := types.Precedent{
			Family: types.PrecedentDepDirection,
			Scope:  types.PrecedentScope{Layers: []string{p[0], p[1]}},
			Key:    types.PrecedentKey{From: fwd[0], To: fwd[1]},
			Follow: len(follow),
			Cohort: len(follow) + len(depart),
		}
		for _, e := range follow[:min(len(follow), precedentCited)] {
			row.Cited = append(row.Cited, pk.depCase(e.from, e.to))
		}
		for _, e := range depart {
			row.Departures = append(row.Departures, pk.depCase(e.from, e.to))
		}
		out = append(out, row)
	}
	return out
}

func compareDirEdges(a, b dirEdge) int {
	return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to))
}

// importedPackages counts, per layer, how many of its packages each
// importer imports. The cohort is the packages that import the layer.
// The ceiling is the value Effective enforces, never the cohort's own
// percentile, which would rise as the code grows.
func (m precedentMiner) importedPackages(pk precedentPackages) []types.Precedent {
	// Keyed by directory, not namespace: a language that makes each file a module has many
	// namespaces per directory, and counting each would add one import per importing file.
	imports := map[string]map[string]map[string]bool{}
	for from, tos := range pk.deps {
		if pk.layer[from] == "" {
			continue
		}
		for to := range tos {
			lt := pk.layer[to]
			if lt == "" || pk.dir[to] == pk.dir[from] {
				continue
			}
			if imports[lt] == nil {
				imports[lt] = map[string]map[string]bool{}
			}
			if imports[lt][pk.dir[from]] == nil {
				imports[lt][pk.dir[from]] = map[string]bool{}
			}
			imports[lt][pk.dir[from]][pk.dir[to]] = true
		}
	}
	out := make([]types.Precedent, 0, len(imports))
	for layer, byDir := range imports {
		dirs := slices.SortedFunc(maps.Keys(byDir), func(a, b string) int {
			return cmp.Or(cmp.Compare(len(byDir[b]), len(byDir[a])), cmp.Compare(a, b))
		})
		bound, enforced := m.conformance.Effective(types.ConformanceKey{Metric: types.ConformanceImportedPackages, Population: types.ConformancePopSource, Scope: layer})
		if !enforced {
			continue
		}
		row := types.Precedent{
			Family: types.PrecedentImportedPackages,
			Scope:  types.PrecedentScope{Layers: []string{layer}},
			Key:    types.PrecedentKey{MaxImports: bound},
			Cohort: len(dirs),
		}
		for _, d := range dirs {
			c := pk.depCase(d, slices.Sorted(maps.Keys(byDir[d]))...)
			if len(c.Imports) > bound {
				row.Departures = append(row.Departures, c)
				continue
			}
			row.Follow++
			if len(row.Cited) < precedentCited {
				row.Cited = append(row.Cited, c)
			}
		}
		out = append(out, row)
	}
	return out
}

// errorSentinelName counts the values a language's reader types as error, by whether the
// name's first word starts with err. A value declared with no initializer is state a function
// assigns, a memo slot beside a sync.Once, not a sentinel, and is not counted.
func (m precedentMiner) errorSentinelName() []types.Precedent {
	byLang := map[string]*types.Precedent{}
	lines := map[string]fileRefLines{}
	for _, id := range slices.Sorted(maps.Keys(m.x.byID)) {
		d := m.x.byID[id]
		if d.shape.Kind != declValue || d.shape.Meaning != "error" || !m.initialized(d, lines) {
			continue
		}
		row := byLang[d.language]
		if row == nil {
			row = &types.Precedent{
				Family: types.PrecedentErrSentinelName,
				Scope:  types.PrecedentScope{Language: d.language},
				Key:    types.PrecedentKey{Prefix: "err"},
			}
			byLang[d.language] = row
		}
		row.Cohort++
		c := types.Case{Node: id, Source: d.source}
		if !strings.HasPrefix(d.folded[0], row.Key.Prefix) {
			row.Departures = append(row.Departures, c)
			continue
		}
		row.Follow++
		if len(row.Cited) < precedentCited {
			row.Cited = append(row.Cited, c)
		}
	}
	return derefPrecedents(byLang)
}

// fileRefLines is what one file's reference edges say about its lines.
type fileRefLines struct {
	// at holds the symbols referenced on each line.
	at map[int][]string
	// capped is set when some reference list stopped at the index's cap, which hides lines
	// in no order a reader can bound.
	capped bool
}

// initialized reports whether d's declaration line references anything but d itself: an
// initializer's call or literal. No indexer marks a write, and scip-go renders `var x error`
// with or without one, so the line's other references are the evidence. A capped reference
// list in the file leaves the line unknown, and unknown counts as initialized: the value
// stays judged.
func (m precedentMiner) initialized(d *namingDecl, cache map[string]fileRefLines) bool {
	file, at, ok := strings.Cut(d.source, ":")
	line, err := strconv.Atoi(at)
	if !ok || err != nil {
		return true
	}
	refs, seen := cache[file]
	if !seen {
		refs = fileRefLines{at: map[int][]string{}}
		for _, e := range m.g.outgoing(fileID(file)) {
			if e.Relation != types.RelationReferences {
				continue
			}
			count, ls, ok := parseRefProvenance(e.Provenance)
			if !ok {
				continue
			}
			refs.capped = refs.capped || count > len(ls)
			for _, l := range ls {
				refs.at[l] = append(refs.at[l], e.Target)
			}
		}
		cache[file] = refs
	}
	return refs.capped || slices.ContainsFunc(refs.at[line], func(target string) bool { return target != d.id })
}

// testPackageName counts test files by whether they declare the package their directory's
// other sources declare. Only a language that packages by directory is judged: one whose
// directories of several sources almost always share one namespace. A language that gives
// every file its own module has no package for a test to agree with. A test held out of its
// directory's package by an import cycle has no choice, and is not counted.
func (m precedentMiner) testPackageName(pk precedentPackages) []types.Precedent {
	type dirLang struct{ dir, lang string }
	sources := map[dirLang]map[string]bool{}
	files := map[dirLang]int{}
	var tests []string
	for id, nss := range m.fileNS {
		n := m.g.nodes[id]
		if n.Kind != types.KindFile || m.x.generated(n.Source) {
			continue
		}
		if types.IsTestPath(n.Source) {
			tests = append(tests, id)
			continue
		}
		for _, ns := range nss {
			k := dirLang{path.Dir(n.Source), m.g.nodes[ns].Attrs[AttrLanguage]}
			if sources[k] == nil {
				sources[k] = map[string]bool{}
			}
			sources[k][ns] = true
		}
		if len(nss) > 0 {
			files[dirLang{path.Dir(n.Source), m.g.nodes[nss[0]].Attrs[AttrLanguage]}]++
		}
	}
	shared, split := map[string]int{}, map[string]int{}
	for k, nss := range sources {
		switch {
		case files[k] < 2:
		case len(nss) == 1:
			shared[k.lang]++
		default:
			split[k.lang]++
		}
	}

	byLang := map[string]*types.Precedent{}
	slices.Sort(tests)
	for _, id := range tests {
		n := m.g.nodes[id]
		nss := m.fileNS[id]
		lang := m.g.nodes[nss[0]].Attrs[AttrLanguage]
		if shared[lang] <= split[lang] {
			continue
		}
		siblings := sources[dirLang{path.Dir(n.Source), lang}]
		if len(siblings) != 1 {
			continue
		}
		inPackage := slices.ContainsFunc(nss, func(ns string) bool { return siblings[ns] })
		if !inPackage && m.cycleForcesOut(id, siblings, pk.deps) {
			continue
		}
		row := byLang[lang]
		if row == nil {
			row = &types.Precedent{Family: types.PrecedentTestPackageName, Scope: types.PrecedentScope{Language: lang}}
			byLang[lang] = row
		}
		row.Cohort++
		c := types.Case{Node: id, Source: n.Source}
		if !inPackage {
			row.Departures = append(row.Departures, c)
			continue
		}
		row.Follow++
		if len(row.Cited) < precedentCited {
			row.Cited = append(row.Cited, c)
		}
	}
	return derefPrecedents(byLang)
}

// cycleForcesOut reports whether the test file id imports a package, other than its own
// directory's, that imports that package back: in-package, the test would close the cycle,
// so Go allows it only as an external test.
func (m precedentMiner) cycleForcesOut(id string, own map[string]bool, deps packageGraph) bool {
	for _, e := range m.g.outgoing(id) {
		if e.Relation != types.RelationReferences || own[e.Target] || !m.g.isNamespace(e.Target) {
			continue
		}
		reach := deps.closure(e.Target)
		for ns := range own {
			if reach[ns] {
				return true
			}
		}
	}
	return false
}

func derefPrecedents(m map[string]*types.Precedent) []types.Precedent {
	out := make([]types.Precedent, 0, len(m))
	for _, r := range m {
		out = append(out, *r)
	}
	return out
}

// needsPair is an ordered pair of target names.
type needsPair struct{ from, to string }

// needsDirection counts, per ordered pair of target names, the projects
// defining both by whether the first's needs reach the second. A
// cross-project need orders projects, not targets, so it is not followed.
// A pair no project follows makes no row.
func (m precedentMiner) needsDirection() []types.Precedent {
	m.g.ensureAdj()
	byProject := map[string][]string{}
	for _, n := range m.g.nodes {
		if n.Kind == types.KindTarget && n.Source != "" {
			byProject[n.Source] = append(byProject[n.Source], n.Label)
		}
	}
	follow, depart := map[needsPair][]string{}, map[needsPair][]string{}
	for project, names := range byProject {
		for _, a := range names {
			reach := m.needsReach(project, a)
			for _, b := range names {
				switch p := (needsPair{a, b}); {
				case a == b:
				case reach[b]:
					follow[p] = append(follow[p], project)
				default:
					depart[p] = append(depart[p], project)
				}
			}
		}
	}
	out := make([]types.Precedent, 0, len(follow))
	for _, p := range slices.SortedFunc(maps.Keys(follow), compareNeedsPairs) {
		f, d := slices.Sorted(slices.Values(follow[p])), slices.Sorted(slices.Values(depart[p]))
		row := types.Precedent{
			Family: types.PrecedentNeedsDirection,
			Key:    types.PrecedentKey{From: p.from, To: p.to},
			Follow: len(f),
			Cohort: len(f) + len(d),
		}
		for _, project := range f[:min(len(f), precedentCited)] {
			row.Cited = append(row.Cited, needsCase(project, p.from))
		}
		for _, project := range d {
			row.Departures = append(row.Departures, needsCase(project, p.from))
		}
		out = append(out, row)
	}
	return out
}

// needsReach is every target of project that name's needs reach, directly
// or through other targets of the same project.
func (m precedentMiner) needsReach(project, name string) map[string]bool {
	reach := map[string]bool{}
	queue := []string{targetID(project, name)}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, e := range m.g.outgoing(id) {
			to, ok := m.g.nodes[e.Target]
			if e.Relation != types.RelationDependsOn || !ok || to.Kind != types.KindTarget ||
				to.Source != project || reach[to.Label] {
				continue
			}
			reach[to.Label] = true
			queue = append(queue, e.Target)
		}
	}
	return reach
}

func needsCase(project, name string) types.Case {
	return types.Case{Node: targetID(project, name), Source: project}
}

func compareNeedsPairs(a, b needsPair) int {
	return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to))
}
