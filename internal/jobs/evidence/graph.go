package evidence

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// Graph is one command's knowledge graph, loaded once, or nil on failure.
// One Graph serves one row: the first read naming write paths scopes every later one.
//
// A read that must not build skips a stale index that could miss write paths.
// Otherwise it reads the graph as built, so it and `job reap` grade alike.
type Graph struct {
	rebuild bool
	// workspace opens the workspace this graph reads.
	workspace func(context.Context) (*magus.Magus, error)
	stale     func(context.Context) []types.KnowledgeStaleIndex
	build     func(context.Context) (*knowledge.Graph, error)
	// domain loads the graph without its symbol shards, the graph whose blast radius
	// `magus explain` prints.
	domain func(context.Context) (*knowledge.Graph, error)

	staleOnce   sync.Once
	staleIdx    []types.KnowledgeStaleIndex
	scopeOnce   sync.Once
	scope       []string
	graph       lazyGraph
	domainGraph lazyGraph
}

// lazyGraph is one graph loaded on the first get and handed to every later one, or the
// same nil when skip declined the load or it failed, so a failure is not retried per ask.
type lazyGraph struct {
	once sync.Once
	g    *knowledge.Graph
}

func (l *lazyGraph) get(ctx context.Context, skip func(context.Context) bool, build func(context.Context) (*knowledge.Graph, error)) *knowledge.Graph {
	l.once.Do(func() {
		if skip(ctx) {
			return
		}
		if loaded, err := build(ctx); err == nil {
			l.g = loaded
		}
	})
	return l.g
}

// New is the graph of the workspace at root.
func New(root string, rebuild bool, env Env) *Graph {
	return &Graph{
		rebuild: rebuild,
		workspace: func(ctx context.Context) (*magus.Magus, error) {
			return env.LoadMagus(ctx, root)
		},
		stale: func(ctx context.Context) []types.KnowledgeStaleIndex {
			return rootStaleIndexes(ctx, root, env)
		},
		build: func(ctx context.Context) (*knowledge.Graph, error) {
			return env.RootRefsGraph(ctx, root)
		},
		domain: func(ctx context.Context) (*knowledge.Graph, error) {
			return env.RootDomainGraph(ctx, root)
		},
	}
}

// rootStaleIndexes judges afresh from the opened workspace, which names the
// changed files a recorded verdict does not carry.
func rootStaleIndexes(ctx context.Context, root string, env Env) []types.KnowledgeStaleIndex {
	m, err := env.LoadMagus(ctx, root)
	if err != nil {
		return env.RootStale(ctx, root)
	}
	return env.FindStale(ctx, m)
}

// newTree is New for a checkout the process did not open at startup. It
// opens tree's own workspace, once, beside the process-wide singleton rather than through
// it, which names a single workspace and panics on a second. The settings are the process's:
// a checkout reads the config the invoking tree loaded.
func newTree(tree string, rebuild bool, env Env) *Graph {
	var (
		once sync.Once
		m    *magus.Magus
		err  error
	)
	open := func(ctx context.Context) (*magus.Magus, error) {
		once.Do(func() {
			var root string
			if root, err = workspace.FindRoot(tree); err != nil {
				return
			}
			opts := append(slices.Clone(env.Options), workspace.WithLoadedConfig(env.Config), magus.WithVersion(env.Version))
			m, err = magus.Open(ctx, root, opts...)
		})
		return m, err
	}
	return &Graph{
		rebuild:   rebuild,
		workspace: open,
		stale: func(ctx context.Context) []types.KnowledgeStaleIndex {
			m, err := open(ctx)
			if err != nil {
				return nil
			}
			return env.FindStale(ctx, m)
		},
		build: func(ctx context.Context) (*knowledge.Graph, error) {
			m, err := open(ctx)
			if err != nil {
				return nil, err
			}
			return env.RefsGraph(ctx, m)
		},
		domain: func(ctx context.Context) (*knowledge.Graph, error) {
			m, err := open(ctx)
			if err != nil {
				return nil, err
			}
			return env.DomainGraph(ctx, m)
		},
	}
}

// Load is the symbol graph, or nil when it would not load or must not be read.
func (r *Graph) Load(ctx context.Context) *knowledge.Graph {
	return r.graph.get(ctx, r.mustNotRead, announcedLoad("the symbol graph", r.build))
}

// announcedLoad says what a load waits on, then what it took. The load
// rebuilds a stale index for minutes, and lazyGraph hides its failure.
func announcedLoad(what string, load func(context.Context) (*knowledge.Graph, error)) func(context.Context) (*knowledge.Graph, error) {
	return func(ctx context.Context) (*knowledge.Graph, error) {
		slog.InfoContext(ctx, fmt.Sprintf("loading %s; a missing or stale symbol index is rebuilt first, which can take minutes", what), attr.Notice("note"))
		began := time.Now()
		g, err := load(ctx)
		took := cache.FormatDuration(time.Since(began))
		if err != nil {
			slog.InfoContext(ctx, fmt.Sprintf("could not load %s after %s", what, took), attr.Error(err), attr.Notice("note"))
			return g, err
		}
		slog.InfoContext(ctx, fmt.Sprintf("loaded %s in %s", what, took), attr.Notice("note"))
		return g, nil
	}
}

// LoadScoped is Load for a row writing paths.
func (r *Graph) LoadScoped(paths []string) func(context.Context) *knowledge.Graph {
	return func(ctx context.Context) *knowledge.Graph {
		r.setScope(paths)
		return r.Load(ctx)
	}
}

// LoadDomain is LoadScoped for the domain graph, under the same rule.
func (r *Graph) LoadDomain(ctx context.Context, paths []string) *knowledge.Graph {
	r.setScope(paths)
	return r.domainGraph.get(ctx, r.mustNotRead, announcedLoad("the domain graph", r.domain))
}

func (r *Graph) setScope(paths []string) {
	r.scopeOnce.Do(func() { r.scope = paths })
}

// mustNotRead reports whether a read that must not build faces a stale symbol index that
// could hold a change inside the write paths.
func (r *Graph) mustNotRead(ctx context.Context) bool {
	return !r.rebuild && len(r.StaleIndexes(ctx)) > 0
}

// StaleIndexes is the stale symbol indexes that keep a read from the graph, judged once
// against the write paths the first scoped read named; with none named, every stale index.
func (r *Graph) StaleIndexes(ctx context.Context) []types.KnowledgeStaleIndex {
	r.staleOnce.Do(func() {
		r.setScope(nil)
		for _, s := range r.stale(ctx) {
			if staleIndexHits(s, r.scope) {
				r.staleIdx = append(r.staleIdx, s)
			}
		}
	})
	return slices.Clone(r.staleIdx)
}

// staleIndexHits reports whether s could hold a change inside paths: it names no changed
// file or only some, paths is empty, or a file it names falls inside one of them.
func staleIndexHits(s types.KnowledgeStaleIndex, paths []string) bool {
	if len(paths) == 0 || s.ChangedCount == 0 || len(s.Changed) < s.ChangedCount {
		return true
	}
	return slices.ContainsFunc(s.Changed, func(file string) bool {
		return slices.ContainsFunc(paths, func(p string) bool { return jobtypes.PathsIntersect(p, file) })
	})
}

// jobWorkspace is the workspace this graph reads as a job record's checks read it,
// Unavailable when there is none or it will not load.
func (r *Graph) jobWorkspace(ctx context.Context, root string) jobs.Workspace {
	if r == nil || r.workspace == nil {
		return jobs.Workspace{Unavailable: "no workspace is open to read declared outputs from"}
	}
	m, err := r.workspace(ctx)
	return jobs.NewWorkspace(ctx, root, m, err, func(err error) string { return jobs.LoadFailureText(err, "") })
}

// ExtendedFootprint adds to rec's write paths the tests beside what it writes.
// It permits the outputs they regenerate as the integrator's. Each kind gets a
// count line. It skips a bound caller and a workspace that did not load.
func ExtendedFootprint(ctx context.Context, store *jobs.Store, graph *Graph, root string, rec jobtypes.Declaration, ws jobs.Workspace) (jobtypes.Declaration, []string) {
	if store.Actor().Bound() || ws.Unavailable != "" {
		return rec, nil
	}
	declared := jobtypes.Job{ID: rec.ID}
	rec.Apply(&declared)
	// Placement and footprint extension share one lazy load of the symbol shards.
	var referrers func(file, declaration string) map[string]int
	if jobs.FootprintMayExtend(root, declared) {
		if g := graph.LoadScoped(declared.Paths.Write)(ctx); g != nil && g.HasSymbols() {
			referrers = g.Referrers
		}
	}
	paths, _ := jobs.ExtendFootprint(root, declared, ws.Projects, referrers)
	rec.Paths.Write = append(rec.Paths.Write, paths...)
	rec.Paths.Soft = append(rec.Paths.Soft, paths...)
	declared.Paths.Write = append(declared.Paths.Write, paths...)
	deviations := jobs.IntegratorDeviations(root, declared, ws.Projects, ws.Ignored)
	rec.Deviations = append(rec.Deviations, deviations...)
	notes := placementNotes(ctx, store, graph, root, declared, ws)
	if len(paths) > 0 {
		notes = append(notes, fmt.Sprintf("%d test file(s) beside the write paths were added to them: -o json lists each", len(paths)))
	}
	if len(deviations) > 0 {
		notes = append(notes, fmt.Sprintf("%d regenerated output(s) outside the write paths are permitted as deviations: wait notes one in the diff instead of refusing it, and the integrator regenerates it again", len(deviations)))
	}
	return rec, notes
}

// placementNotes runs at fork and apply, outside the repeated merge grader. It
// reports indexed neighbors, never a reason to change or refuse a write path.
func placementNotes(ctx context.Context, store *jobs.Store, graph *Graph, root string, row jobtypes.Job, ws jobs.Workspace) []string {
	if row.ReadOnly || row.Integrating() {
		return nil
	}
	var proposed []string
	for _, entry := range row.Paths.Write {
		file, _ := jobtypes.SplitClaim(entry)
		file = path.Clean(file)
		if !fs.ValidPath(file) || types.IsGlobMeta(file) || skipPlacement(file) || slices.Contains(proposed, file) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(file))); errors.Is(err, fs.ErrNotExist) {
			proposed = append(proposed, file)
		}
	}
	if len(proposed) == 0 {
		return nil
	}
	rows, err := store.List(ctx)
	if err != nil {
		return []string{fmt.Sprintf("placement unknown, could not read existing assignments: %v", err)}
	}
	for _, live := range rows {
		if live.ID == row.ID {
			proposed = slices.DeleteFunc(proposed, func(file string) bool {
				return slices.ContainsFunc(live.Paths.Write, func(held string) bool { return jobtypes.PathWithin(file, held) })
			})
			break
		}
	}
	if len(proposed) > 0 && ws.Ignored != nil {
		ignored, err := ws.Ignored(proposed)
		if err != nil {
			return []string{fmt.Sprintf("placement unknown, could not check ignored paths: %v", err)}
		}
		proposed = slices.DeleteFunc(proposed, func(file string) bool { return slices.Contains(ignored, file) })
	}
	if len(proposed) == 0 {
		return nil
	}
	var inputs, outputs []types.Glob
	for _, p := range ws.Projects {
		inputs = append(inputs, p.DeclaredGlobs()...)
		for _, output := range p.AllOutputs() {
			outputs = append(outputs, output.Root(p.Path))
		}
	}
	proposed = slices.DeleteFunc(proposed, func(file string) bool {
		return types.MatchGlobs(outputs, file) || !types.MatchGlobs(inputs, file)
	})
	if len(proposed) == 0 {
		return nil
	}
	g := graph.LoadScoped(row.Paths.Write)(ctx)
	if g == nil {
		return []string{fmt.Sprintf("placement unknown for %s, graph unavailable (try %s)", proposed[0], hint.GraphBuild)}
	}
	// One pure session per proposal. Only embedded code runs, and every
	// graph value crosses the boundary as data, including untrusted paths.
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithoutFileImports(), buzz.WithoutFFI())
	defer sess.Close()
	code, err := agent.PlacementDecision()
	if err == nil {
		err = sess.Exec(ctx, code)
	}
	if err != nil {
		return []string{fmt.Sprintf("placement unknown, embedded test design failed: %v", err)}
	}
	const limit = 3
	var notes []string
	seen := map[string]bool{}
	type subject struct {
		source string
		test   bool
	}
	decisions := map[subject]string{}
	for _, file := range proposed {
		facts, source := placementNote(g, file, outputs, ws.Projects)
		if source != "" {
			s := subject{source, types.IsTestPath(file)}
			if _, ok := decisions[s]; !ok {
				decisions[s] = placementTest(ctx, sess, g, source, s.test)
			}
			facts += ", " + decisions[s]
		}
		key := fmt.Sprintf("%s:%s", path.Dir(file), facts)
		if !seen[key] && len(notes) < limit {
			notes = append(notes, fmt.Sprintf("placement for %s: %s", file, facts))
		}
		seen[key] = true
	}
	if len(seen) > limit {
		notes = append(notes, fmt.Sprintf("%d more distinct placement results", len(seen)-limit))
	}
	return notes
}

// Keep the fixture exclusions in step with the direct creation advice in internal/guard/dir.go.
func skipPlacement(file string) bool {
	for part := range strings.SplitSeq(file, "/") {
		if strings.HasPrefix(part, ".") || part == "testdata" || part == "fixtures" || part == "__snapshots__" {
			return true
		}
	}
	return false
}

// A project contains its top-level files directly. Walk only one hop from
// each exact parent, so a large directory cannot hide a later sibling.
func placementNote(g *knowledge.Graph, file string, outputs []types.Glob, projects []*types.Project) (string, string) {
	opts := types.KnowledgeNeighborhoodOptions{Depth: 1, Relations: []types.RelationID{types.RelationContains, types.RelationOwns}}
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		ids := []string{types.KindDir + ":" + dir}
		if slices.ContainsFunc(projects, func(p *types.Project) bool { return p.Path == dir }) {
			ids = append(ids, types.KindProject+":"+dir)
		}
		var links []types.KnowledgeEdge
		found := false
		for _, id := range ids {
			if near, ok := g.FocusNeighborhood(id, opts); ok && near.Focus == id {
				found = true
				links = append(links, near.Links...)
			}
		}
		if found {
			return placementNeighbors(file, dir, ids, links, outputs)
		}
		if dir == "." {
			return "no indexed parent, source and paired test unknown", ""
		}
	}
}

// Only direct neighbors describe this parent. A containment walk can also
// reach its siblings or grandchildren.
func placementNeighbors(file, dir string, ids []string, edges []types.KnowledgeEdge, outputs []types.Glob) (string, string) {
	var source, child, owner string
	for _, edge := range edges {
		if edge.Relation == types.RelationOwns && slices.Contains(ids, edge.Target) && owner == "" {
			owner = fmt.Sprintf("%s owned by %s", edge.Target, strings.TrimPrefix(edge.Source, types.KindOwner+":"))
		}
		if edge.Relation != types.RelationContains || !slices.Contains(ids, edge.Source) {
			continue
		}
		if strings.HasPrefix(edge.Target, types.KindDir+":") && child == "" && !slices.Contains(ids, edge.Target) {
			child = edge.Target
		}
		other, ok := strings.CutPrefix(edge.Target, types.KindFile+":")
		if ok && path.Ext(other) == path.Ext(file) && !types.IsTestPath(other) && !types.MatchGlobs(outputs, other) && !skipPlacement(other) {
			source = nearerSource(file, source, other)
		}
	}
	if owner == "" {
		owner = dir + " (owner unknown)"
	}
	if source != "" {
		return fmt.Sprintf("%s, nearby %s", owner, source), source
	}
	if child != "" {
		owner += ", child " + child
	}
	return owner + ", nearby source and paired test unknown", ""
}

// Only suggest a test for a source whose stem the proposal extends.
func nearerSource(file, current, other string) string {
	score := func(candidate string) int {
		stem := strings.TrimSuffix(path.Base(candidate), path.Ext(candidate))
		if rest, ok := strings.CutPrefix(path.Base(file), stem); ok && len(rest) > 0 && strings.ContainsAny(rest[:1], "._-") {
			return len(stem)
		}
		return 0
	}
	if score(other) > score(current) {
		return other
	}
	return current
}

// A split is a filename relationship. A reference is a use of a definition.
// Neither shows which behavior a test asserts.
func placementTest(ctx context.Context, sess *buzz.Session, g *knowledge.Graph, source string, addingTest bool) string {
	card, _ := g.Explain(fmt.Sprintf("%s:%s", types.KindFile, source))
	var splits []vm.Value
	paired := map[string]bool{}
	for _, edge := range card.In {
		other, ok := strings.CutPrefix(edge.Other, types.KindFile+":")
		if !ok || edge.Relation != types.RelationSplits {
			continue
		}
		class := edge.Attrs["class"]
		paired[other] = class == "test" || class == "" && types.IsTestPath(other)
		if paired[other] {
			splits = append(splits, vm.StringValue(other))
		}
	}
	uses := vm.NewMap()
	for _, edge := range card.Out {
		if edge.Relation != types.RelationDefines {
			continue
		}
		refs, ok := g.Refs(edge.Other)
		if !ok {
			continue
		}
		for _, ref := range refs.Refs {
			if test, known := paired[ref.File]; test || !known && types.IsTestPath(ref.File) {
				uses.MapSet(ref.File, vm.StringValue(refs.Label))
			}
		}
	}
	answer, err := sess.CallValue(ctx, sess.GetGlobal("placement"), []vm.Value{
		vm.ListValue(splits), uses, vm.BoolValue(addingTest),
	})
	if err != nil {
		return fmt.Sprintf("paired test unknown, embedded test design failed: %v", err)
	}
	if !answer.IsString() || answer.AsString() == "" {
		return "paired test unknown, embedded test design returned no decision"
	}
	for _, edge := range card.Out {
		if root, ok := strings.CutPrefix(edge.Other, types.KindFile+":"); ok && edge.Relation == types.RelationSplits {
			return fmt.Sprintf("split from %s, %s", root, answer.AsString())
		}
	}
	return answer.AsString()
}

// ByTree answers a graph per checkout, root's being rootGraph and any other built on
// first ask under the same rebuild rule.
func ByTree(root string, rootGraph *Graph, rebuild bool, env Env) func(tree string) *Graph {
	g := &treeGraphs{root: filepath.Clean(root), rootGraph: rootGraph, rebuild: rebuild, env: env, others: map[string]*Graph{}}
	return g.in
}

type treeGraphs struct {
	root      string
	rootGraph *Graph
	rebuild   bool
	env       Env
	mu        sync.Mutex
	others    map[string]*Graph
}

func (t *treeGraphs) in(tree string) *Graph {
	tree = filepath.Clean(tree)
	if tree == t.root {
		return t.rootGraph
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.others[tree]; !ok {
		t.others[tree] = newTree(tree, t.rebuild, t.env)
	}
	return t.others[tree]
}
