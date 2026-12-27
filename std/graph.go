//go:build !wasm

package std

import (
	"context"
	"errors"
	"fmt"
	"github.com/egladman/magus/types/diff"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/workspace/graph"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

func graphsFromContext(ctx context.Context, member string) (graph.Source, error) { //nolint:ireturn // The workspace supplies the graph.
	if types.WorkspaceFromContext(ctx) == nil {
		return nil, errorNoWorkspace(member)
	}
	return graph.FromContext(ctx, member)
}

// graphCoverage reports what a lookup could consult, for knowledge.Answer to judge. The
// gap probe stats one file per declared index, so it runs only when the input could
// have named a code symbol.
func graphCoverage(ctx context.Context, g graph.Source, input string, seeded bool) knowledge.Coverage {
	cov := knowledge.Coverage{Seeded: seeded}
	if knowledge.CouldMatchLazyLayer(input) {
		cov.Gaps, cov.Probed = g.SymbolGaps(ctx)
	}
	return cov
}

// MagusQuery backs magus\graph().query: ranked matches plus their neighborhood.
// It is the record `magus query -o json` prints.
// A query seeding the symbol layer reads the symbol shards too.
func MagusQuery(ctx context.Context, query types.KnowledgeQuery, opts types.KnowledgeQueryOptions) (types.KnowledgeQueryOutput, error) {
	if types.WorkspaceFromContext(ctx) == nil {
		return types.KnowledgeQueryOutput{}, errorNoWorkspace("query")
	}
	return graph.QuerySelection(ctx, query, opts, nil)
}

// MagusExplain backs magus\graph().explain: one node's context card.
// It is the record `magus explain -o json` prints.
// A path between two nodes is magus\graph().path.
func MagusExplain(ctx context.Context, node string) (types.KnowledgeExplainOutput, error) {
	if node == "" {
		return types.KnowledgeExplainOutput{}, errors.New("magus\\graph().explain: needs a node ID or a name that resolves to one")
	}
	g, err := graphsFromContext(ctx, "explain")
	if err != nil {
		return types.KnowledgeExplainOutput{}, err
	}
	seeded := knowledge.SeedsLazyLayer(node)
	kg, err := loadGraph(ctx, g, seeded)
	if err != nil {
		return types.KnowledgeExplainOutput{}, err
	}
	out, ok := kg.Explain(node)
	if !ok {
		// A bare name reads the symbol-free graph, so a miss on a name that could be a
		// code symbol is a blind spot, not an absence.
		if knowledge.Answer(node, false, graphCoverage(ctx, g, node, seeded)).Verdict == types.VerdictUnknown {
			return types.KnowledgeExplainOutput{}, fmt.Errorf("magus\\graph().explain: no node matches %q in the domain graph, code symbols are not loaded here, so ask magus\\graph().refs", node)
		}
		return types.KnowledgeExplainOutput{}, fmt.Errorf("magus\\graph().explain: no node matches %q", node)
	}
	return out, nil
}

// loadGraph reads the domain graph, with the symbol shards merged when seeded.
func loadGraph(ctx context.Context, g graph.Source, seeded bool) (*knowledge.Graph, error) {
	var req types.GraphRequest
	if seeded {
		req.Symbols = types.AllSymbols
	}
	return g.KnowledgeGraph(ctx, req)
}

// MagusPath backs magus\graph().path: the shortest chain from node to to.
// It is the record `magus explain <a> --to <b> -o json` prints.
// opts is a PathOptions; relations narrows the hops.
// A resolved pair with no connection is an answer (found is false); only an endpoint
// that resolves to nothing, or an option that names nothing, raises.
func MagusPath(ctx context.Context, node, to string, opts types.KnowledgePathOptions) (types.KnowledgePathOutput, error) {
	if node == "" || to == "" {
		return types.KnowledgePathOutput{}, errors.New("magus\\graph().path: needs both endpoints")
	}
	g, err := graphsFromContext(ctx, "path")
	if err != nil {
		return types.KnowledgePathOutput{}, err
	}
	kg, err := loadGraph(ctx, g, knowledge.SeedsLazyLayer(node) || knowledge.SeedsLazyLayer(to))
	if err != nil {
		return types.KnowledgePathOutput{}, err
	}
	out, ok := kg.PathWith(node, to, opts)
	if !ok {
		return types.KnowledgePathOutput{}, fmt.Errorf("magus\\graph().path: could not resolve %q or %q to a node", node, to)
	}
	return out, nil
}

// MagusRefs backs magus\graph().refs: a symbol's definition and its users.
// It is the record `magus refs -o json` prints, and it takes the command line's rule for a
// bare name: one that labels more than one symbol raises, naming each, and a caller asks
// again with a symbol ID. A symbol nothing defines is an answer carrying a verdict, never a
// raise: absent and unknown are different facts and a caller branches on answer.verdict to
// tell them apart.
func MagusRefs(ctx context.Context, symbol string, opts types.KnowledgeRefsOptions) (types.KnowledgeRefsOutput, error) {
	if symbol == "" {
		return types.KnowledgeRefsOutput{}, errors.New("magus\\graph().refs: needs a symbol ID or a name that resolves to one")
	}
	if err := graph.NonNegative("refs", map[string]int{"limit": opts.Limit, "offset": opts.Offset}); err != nil {
		return types.KnowledgeRefsOutput{}, err
	}
	g, err := graphsFromContext(ctx, "refs")
	if err != nil {
		return types.KnowledgeRefsOutput{}, err
	}
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{Symbols: types.SymbolsMentioning(symbol)})
	if err != nil {
		return types.KnowledgeRefsOutput{}, err
	}
	if named := kg.SymbolsNamed(symbol); len(named) > 1 {
		quoted := make([]string, len(named))
		for i, id := range named {
			quoted[i] = strconv.Quote(id)
		}
		return types.KnowledgeRefsOutput{}, fmt.Errorf("magus\\graph().refs: %q names %d symbols defined in this workspace, so ask for one by id: %s", symbol, len(named), strings.Join(quoted, ", "))
	}
	out, ok := kg.Refs(symbol)
	if !ok {
		out = types.KnowledgeRefsOutput{
			Definition: types.KnowledgeRefsDefinition,
			APIVersion: types.KnowledgeAPIVersion,
			Symbol:     symbol,
		}
	}
	out.Answer = knowledge.Answer(symbol, len(out.Refs) > 0, graphCoverage(ctx, g, symbol, true))
	// fileCount and refCount keep describing the whole set; only refs is windowed.
	if opts.Offset >= len(out.Refs) {
		out.Refs = nil
	} else {
		out.Refs = out.Refs[opts.Offset:]
	}
	if opts.Limit > 0 && len(out.Refs) > opts.Limit {
		out.Refs = out.Refs[:opts.Limit]
	}
	return out, nil
}

// MagusStats backs magus\graph().stats: the shape `magus graph stats` prints.
// kind scopes every section to one node kind; empty is the whole graph.
func MagusStats(ctx context.Context, kind string) (types.KnowledgeStats, error) {
	g, err := graphsFromContext(ctx, "stats")
	if err != nil {
		return types.KnowledgeStats{}, err
	}
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{})
	if err != nil {
		return types.KnowledgeStats{}, err
	}
	return kg.Stats(kind), nil
}

// MagusImportGraph backs magus\graph().imports(): which package imports which.
// Indexed says whether a symbol index was there to read at all.
func MagusImportGraph(ctx context.Context) (types.ImportGraph, error) {
	g, err := graphsFromContext(ctx, "importGraph")
	if err != nil {
		return types.ImportGraph{}, err
	}
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{Symbols: types.AllSymbols})
	if err != nil {
		return types.ImportGraph{}, err
	}
	return kg.ImportGraph(), nil
}

// precedentWorkspace is the part of *magus.Magus the graph's precedents read.
// That is an index freshen, the status verdict and the declared outputs.
// knowledge.conformance's gates and ceilings judge the precedents.
type precedentWorkspace interface {
	FreshenSymbolIndexes(ctx context.Context, projects, languages []string) error
	SymbolIndexStatusByStamp(ctx context.Context) []types.SymbolIndexStatus
	ClassifyFiles(ctx context.Context, paths []string) ([]types.FileEntry, error)
	ConformanceOptions() (types.ConformanceOptions, error)
}

// indexedGraph is what a member judging the symbol indexes reads: the workspace, the graph
// with its symbols, each declared index's freshness, and the files that are declared outputs.
type indexedGraph struct {
	ws        precedentWorkspace
	kg        *knowledge.Graph
	indexes   []types.SymbolIndexStatus
	generated map[string]bool
}

// judgedGraph freshens the indexes of languages in the projects at scope; empty is all.
// An index it cannot make current reads as stale, with the freshen's error.
// Freshness is judged first, so it covers the index the answer came from.
func judgedGraph(ctx context.Context, member string, languages, scope []string) (indexedGraph, error) {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return indexedGraph{}, errorNoWorkspace(member)
	}
	pw, ok := ws.(precedentWorkspace)
	if !ok {
		return indexedGraph{}, fmt.Errorf("magus\\%s: this workspace cannot judge its symbol indexes", member)
	}
	g, err := graphsFromContext(ctx, member)
	if err != nil {
		return indexedGraph{}, err
	}
	start := time.Now()
	freshErr := pw.FreshenSymbolIndexes(ctx, scope, languages)
	indexes := pw.SymbolIndexStatusByStamp(ctx)
	if len(scope) > 0 {
		indexes = slices.DeleteFunc(slices.Clone(indexes), func(idx types.SymbolIndexStatus) bool { return !slices.Contains(scope, idx.Project.Path) })
	}
	if freshErr != nil {
		for i := range indexes {
			if idx := &indexes[i]; idx.Freshness != types.SymbolIndexFresh {
				idx.Detail = strings.TrimSpace(fmt.Sprintf(`%s
%s`, idx.Detail, freshErr.Error()))
			}
		}
	}
	freshened := time.Now()
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{Symbols: symbolScope(scope)})
	loaded := time.Now()
	if err != nil {
		return indexedGraph{}, err
	}
	files := graphFiles(kg, len(scope) > 0)
	if len(scope) > 0 {
		owner := projectOwner(ctx)
		files = slices.DeleteFunc(files, func(f string) bool { return !slices.Contains(scope, owner(f)) })
	}
	slices.Sort(files)
	files = slices.Compact(files)
	entries, err := pw.ClassifyFiles(ctx, files)
	if err != nil {
		return indexedGraph{}, fmt.Errorf("magus\\%s: %w", member, err)
	}
	generated := map[string]bool{}
	for _, e := range entries {
		if e.Role == diff.RoleOutput {
			generated[e.Path] = true
		}
	}
	// Counting nodes copies and sorts them all, so only a debug run pays for it.
	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		slog.DebugContext(ctx, "built the judged graph", slog.String("member", member),
			slog.Duration("freshen", freshened.Sub(start)), slog.Duration("load", loaded.Sub(freshened)),
			slog.Duration("classify", time.Since(loaded)),
			slog.Int("nodes", len(kg.Nodes())), slog.Int("files", len(files)))
	}
	return indexedGraph{ws: pw, kg: kg, indexes: indexes, generated: generated}, nil
}

// graphFiles lists the files kg's file nodes name. A scoped graph lacks the file nodes
// another project's index keeps, so scoped adds the files symbols and edges name.
func graphFiles(kg *knowledge.Graph, scoped bool) []string {
	var files []string
	for _, n := range kg.Nodes() {
		switch {
		case n.Kind == types.KindFile:
			files = append(files, n.Source)
		case scoped && n.Kind == types.KindSymbol && n.Source != "":
			file, _, _ := strings.Cut(n.Source, ":")
			files = append(files, file)
		}
	}
	if scoped {
		for _, e := range kg.Edges() {
			if file, ok := strings.CutPrefix(e.Source, types.KindFile+":"); ok {
				files = append(files, file)
			}
		}
	}
	return files
}

// symbolScope is the symbol shards a Graph scoped to the projects at scope loads, every
// shard when scope is empty.
func symbolScope(scope []string) types.SymbolScope {
	if len(scope) == 0 {
		return types.AllSymbols
	}
	return types.SymbolsOfProjects(scope)
}

// projectOwner maps a workspace path to the project owning it, among the workspace's.
func projectOwner(ctx context.Context) func(string) string {
	paths := workspaceProjectPaths(ctx)
	return func(p string) string { return types.OwningProject(paths, p) }
}

// workspaceProjectPaths is every project path of the workspace on ctx, sorted.
func workspaceProjectPaths(ctx context.Context) []string {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return nil
	}
	var paths []string
	for _, p := range ws.All() {
		paths = append(paths, p.Path)
	}
	slices.Sort(paths)
	return paths
}

// outsideScope is the error for a path no project of scope owns, or nil when one does or
// scope is empty.
func outsideScope(ctx context.Context, member, path string, scope []string) error {
	if len(scope) == 0 {
		return nil
	}
	owner := projectOwner(ctx)(path)
	if slices.Contains(scope, owner) {
		return nil
	}
	return fmt.Errorf("magus\\Graph.%s: %q is in project %s, outside this Graph's projects %s, so ask magus\\graph() with that project or without projects",
		member, path, owner, strings.Join(scope, ", "))
}

// MagusPrecedents backs magus\graph().precedents from the symbol indexes.
// knowledge.conformance's gates and ceilings apply.
// Each index's freshness is judged as judgedGraph describes.
func MagusPrecedents(ctx context.Context, languages []string) (types.Holds, error) {
	ig, err := judgedGraph(ctx, "Graph.precedents", languages, nil)
	if err != nil {
		return types.Holds{}, err
	}
	conformance, err := ig.ws.ConformanceOptions()
	if err != nil {
		return types.Holds{}, fmt.Errorf("magus\\Graph.precedents: %w", err)
	}
	conformance.Generated = ig.generated
	return types.Holds{
		Holds:   ig.kg.Precedents(knowledge.PrecedentOptions{Generated: ig.generated, Conformance: conformance}),
		Indexes: ig.indexes,
	}, nil
}

// baseWorkspace is the part of *magus.Magus that measures a change's base revision.
type baseWorkspace interface {
	ConformanceBase(ctx context.Context, base string) (types.ConformanceBase, error)
	MeasureConformanceBase(ctx context.Context, base string) (string, error)
}

// MagusConformanceBase backs magus\change(base).mergeBase().
// It measures the merge base under this workspace's configuration.
// It keeps the measure for Change.conformanceBase and returns the commit.
// Run it from a target, so the indexing is declared work.
func MagusConformanceBase(ctx context.Context, base string) (string, error) {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return "", errorNoWorkspace("conformanceBase")
	}
	cw, ok := ws.(baseWorkspace)
	if !ok {
		return "", errors.New("magus\\change().mergeBase: this workspace cannot measure a base revision")
	}
	commit, err := cw.MeasureConformanceBase(ctx, base)
	if err != nil {
		return "", fmt.Errorf("magus\\change().mergeBase: %w", err)
	}
	return commit, nil
}

// MagusKeptConformanceBase backs magus\change(base).conformanceBase(): the
// measure mergeBase kept of base, with the files changed since it.
func MagusKeptConformanceBase(ctx context.Context, base string) (types.ConformanceBase, error) {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return types.ConformanceBase{}, errorNoWorkspace("conformanceBase")
	}
	cw, ok := ws.(baseWorkspace)
	if !ok {
		return types.ConformanceBase{}, errors.New("magus\\change().conformanceBase: this workspace cannot measure a base revision")
	}
	out, err := cw.ConformanceBase(ctx, base)
	if err != nil {
		return types.ConformanceBase{}, fmt.Errorf("magus\\change().conformanceBase: %w", err)
	}
	return out, nil
}

// MagusConformance backs magus\change().conformance over the symbol indexes.
// Each index's freshness is judged as judgedGraph describes.
// Generated files are never counted. It writes nothing in the workspace. The answer is a
// Conformance with an indexes list, as a map.
func MagusConformance(ctx context.Context) (types.ConformanceReport, error) {
	ig, err := judgedGraph(ctx, "Change.conformance", nil, nil)
	if err != nil {
		return types.ConformanceReport{}, err
	}
	opts, err := ig.ws.ConformanceOptions()
	if err != nil {
		return types.ConformanceReport{}, fmt.Errorf("magus\\Change.conformance: %w", err)
	}
	opts.Generated = ig.generated
	out := ig.kg.Conformance(opts)
	out.Definition = types.ConformanceDefinition
	return types.ConformanceReport{Conformance: out, Indexes: ig.indexes}, nil
}

// MagusSymbols backs magus\graph().symbols: every declaration with its doc.
// Each index's freshness is judged as judgedGraph describes. Test and
// generated files are never listed. A scope keeps its projects' declarations and indexes.
func MagusSymbols(ctx context.Context, languages, scope []string) (types.Symbols, error) {
	ig, err := judgedGraph(ctx, "Graph.symbols", languages, scope)
	if err != nil {
		return types.Symbols{}, err
	}
	decls := ig.kg.SymbolDecls(knowledge.SymbolDeclOptions{Generated: ig.generated})
	if len(scope) > 0 {
		owner := projectOwner(ctx)
		decls = slices.DeleteFunc(decls, func(d types.SymbolDecl) bool {
			file, _, _ := strings.Cut(d.Source, ":")
			return !slices.Contains(scope, owner(file))
		})
	}
	if decls == nil {
		// No symbols reads as an empty list, never null.
		decls = []types.SymbolDecl{}
	}
	return types.Symbols{Symbols: decls, Indexes: ig.indexes}, nil
}

// MagusDir backs magus\graph().dir: one workspace directory as a Dir.
// dir nodes for Go packages
// live in the symbol shards, so this reads the graph with them merged. A path with no dir
// node raises DirNotInGraph: a typo must not come back as an empty Dir.
func MagusDir(ctx context.Context, dir string) (types.Dir, error) {
	return scopedDir(ctx, nil, dir)
}

// scopedDir is MagusDir on a Graph scoped to the projects at scope. A dir no project of
// scope owns raises rather than answering from shards it never loaded.
func scopedDir(ctx context.Context, scope []string, dir string) (types.Dir, error) {
	if strings.TrimSpace(dir) == "" {
		return types.Dir{}, errors.New("magus\\graph().dir: needs a workspace-relative directory, such as \"internal/httpx\"")
	}
	if err := outsideScope(ctx, "dir", dir, scope); err != nil {
		return types.Dir{}, err
	}
	g, err := graphsFromContext(ctx, "dir")
	if err != nil {
		return types.Dir{}, err
	}
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{Symbols: symbolScope(scope)})
	if err != nil {
		return types.Dir{}, err
	}
	d, err := kg.Dir(dir, workspaceLayers(ctx))
	if err != nil {
		return types.Dir{}, fmt.Errorf("magus\\graph().dir: %w", err)
	}
	return d, nil
}

// MagusDirs backs magus\graph().dirs: every dir matching glob, sorted by path.
// opts is a DirsOptions; a layer it names that nothing declares raises
// LayerNotDeclared.
func MagusDirs(ctx context.Context, glob string, opts types.DirsOptions) ([]types.Dir, error) {
	return scopedDirs(ctx, nil, glob, opts)
}

// scopedDirs is MagusDirs listing only the dirs the projects at scope own. A glob whose
// fixed leading directory holds none of them raises.
func scopedDirs(ctx context.Context, scope []string, glob string, opts types.DirsOptions) ([]types.Dir, error) {
	if strings.TrimSpace(glob) == "" {
		return nil, errors.New("magus\\graph().dirs: needs a glob over workspace paths, such as \"internal/**\"")
	}
	if err := graph.NonNegative("dirs", map[string]int{"depth": opts.Depth}); err != nil {
		return nil, err
	}
	if base := globBase(glob); base != "" && !slices.ContainsFunc(scope, func(p string) bool { return strings.HasPrefix(p, base+"/") }) {
		if err := outsideScope(ctx, "dirs", base, scope); err != nil {
			return nil, err
		}
	}
	g, err := graphsFromContext(ctx, "dirs")
	if err != nil {
		return nil, err
	}
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{Symbols: symbolScope(scope)})
	if err != nil {
		return nil, err
	}
	dirs, err := kg.Dirs(glob, opts, workspaceLayers(ctx))
	if err != nil {
		return nil, fmt.Errorf("magus\\graph().dirs: %w", err)
	}
	if len(scope) > 0 {
		owner := projectOwner(ctx)
		dirs = slices.DeleteFunc(dirs, func(d types.Dir) bool { return !slices.Contains(scope, owner(d.Path)) })
	}
	return dirs, nil
}

// globBase is the directory glob names before its first wildcard, "" when it starts with one.
func globBase(glob string) string {
	i := strings.IndexAny(glob, "*?[{")
	if i < 0 {
		return strings.TrimSuffix(glob, "/")
	}
	j := strings.LastIndex(glob[:i], "/")
	if j < 0 {
		return ""
	}
	return glob[:j]
}

// MagusLayer backs magus\graph().layer: a declared layer and every dir in it.
// A name no
// magus.project "layers" entry declares raises LayerNotDeclared.
func MagusLayer(ctx context.Context, name string) (types.Layer, error) {
	if strings.TrimSpace(name) == "" {
		return types.Layer{}, errors.New("magus\\graph().layer: needs a layer name, such as \"handler\"")
	}
	g, err := graphsFromContext(ctx, "layer")
	if err != nil {
		return types.Layer{}, err
	}
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{Symbols: types.AllSymbols})
	if err != nil {
		return types.Layer{}, err
	}
	l, err := kg.Layer(name, workspaceLayers(ctx))
	if err != nil {
		return types.Layer{}, fmt.Errorf("magus\\graph().layer: %w", err)
	}
	return l, nil
}

// MagusNeighborhood backs magus\graph().neighborhood around focus.
// opts is a NeighborhoodOptions: depth, relations, direction and collapse.
func MagusNeighborhood(ctx context.Context, focus string, opts types.KnowledgeNeighborhoodOptions) (types.KnowledgeNeighborhoodOutput, error) {
	if strings.TrimSpace(focus) == "" {
		return types.KnowledgeNeighborhoodOutput{}, errors.New("magus\\graph().neighborhood: needs a focus node ID, path or name")
	}
	if err := graph.NonNegative("neighborhood", map[string]int{"depth": opts.Depth}); err != nil {
		return types.KnowledgeNeighborhoodOutput{}, err
	}
	no := opts
	g, err := graphsFromContext(ctx, "neighborhood")
	if err != nil {
		return types.KnowledgeNeighborhoodOutput{}, err
	}
	kg, err := g.KnowledgeGraph(ctx, types.GraphRequest{Symbols: types.AllSymbols})
	if err != nil {
		return types.KnowledgeNeighborhoodOutput{}, err
	}
	out, ok := kg.FocusNeighborhood(focus, no)
	if !ok {
		return types.KnowledgeNeighborhoodOutput{}, fmt.Errorf("magus\\graph().neighborhood: no node matches %q", focus)
	}
	matched := len(out.Nodes) > 1
	if !walksSymbolLayer(no.Relations) {
		out.Answer = types.ClassifyAnswer(matched, "", nil)
		return out, nil
	}
	// The shards were merged, but a graph holding no symbol read no index at all, and a
	// thin imports walk over it is unknown rather than absent.
	cov := knowledge.Coverage{Seeded: kg.HasSymbols()}
	cov.Gaps, cov.Probed = g.SymbolGaps(ctx)
	// The walk, not a query string, decides relevance; "" leaves the layer in scope.
	out.Answer = knowledge.Answer("", matched, cov)
	return out, nil
}

// symbolLayerRelations are the relations whose edges the symbol shards hold.
var symbolLayerRelations = []types.RelationID{
	types.RelationImports, types.RelationDefines, types.RelationReferences, types.RelationCalls, types.RelationContains,
	types.RelationImplements,
}

func walksSymbolLayer(rels []types.RelationID) bool {
	return len(rels) == 0 || slices.ContainsFunc(rels, func(r types.RelationID) bool {
		return slices.Contains(symbolLayerRelations, r)
	})
}

// workspaceLayers merges every project's magus.project "layers" declarations. Their keys
// are workspace-relative, so one map holds them all.
func workspaceLayers(ctx context.Context) map[string]string {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return nil
	}
	layers := map[string]string{}
	for _, p := range ws.All() {
		maps.Copy(layers, p.Layers)
	}
	return layers
}

// MagusOutput backs magus\output: one run's output by ref, from this checkout's store, else
// as a verified job row recorded it. A guard rule reads what the guard pinned.
func MagusOutput(ctx context.Context, ref string) (types.OutputRecord, error) {
	if !cache.LooksLikeRef(ref) {
		return types.OutputRecord{}, fmt.Errorf("magus\\output: %q is not an output ref (expected out<hex>, such as out1a2b3c)", ref)
	}
	cacheDir, err := checkoutCacheDir(ctx, "output")
	if err != nil {
		return types.OutputRecord{}, err
	}
	data, desc, err := cache.NewOutputStore(cacheDir).ByRef(ref)
	if errors.Is(err, fs.ErrNotExist) {
		return rowOutput(ctx, ref)
	}
	if err != nil {
		return types.OutputRecord{}, fmt.Errorf("magus\\output: %w", err)
	}
	return types.OutputRecord{
		Ref:        desc.Ref,
		Project:    desc.Project,
		Target:     desc.Target,
		Failed:     desc.Failed,
		DurationMs: desc.DurationMs,
		Output:     string(data),
	}, nil
}

// rowOutput answers a ref the store lacks. Unread rows are an error, not MGS8001: they say
// nothing about the run. A row keeps no log, so Output names the row.
func rowOutput(ctx context.Context, ref string) (types.OutputRecord, error) {
	rows, err := outputRows(ctx)
	if err != nil {
		return types.OutputRecord{}, fmt.Errorf("magus\\output: no stored output for ref %q in this checkout, and the job rows that could record it are unread: %w", ref, err)
	}
	for _, r := range verifiedRowRuns(rows) {
		if r.Run.Ref != ref {
			continue
		}
		return types.OutputRecord{
			Ref: ref, Project: r.Run.Project, Target: r.Run.Target, DurationMs: r.Run.DurationMs,
			Output: fmt.Sprintf("job row `%s` recorded this run passing at %s; its log stayed in the store of the checkout that ran it\n", r.Job, r.Run.Revision),
		}, nil
	}
	return types.OutputRecord{}, types.DiagnosticErrorf(types.OutputRefMissing, "magus\\output: no stored output for ref %q in this checkout, and no verified job row records it", ref)
}

// outputRows are the job rows a guard pinned, or else the workspace store's.
func outputRows(ctx context.Context) ([]jobtypes.Job, error) {
	if snap, pinned := jobs.SnapshotFromContext(ctx); pinned {
		return snap.Rows, snap.Err
	}
	store, err := jobStoreFromContext(ctx, "output")
	if err != nil {
		return nil, err
	}
	return store.List(ctx, jobtypes.IncludingEnded())
}

// rowRun is one run a verified job row recorded, with the row's id.
type rowRun struct {
	Job string
	Run jobtypes.CapturedRun
}

// verifiedRowRuns are the passing runs that pass rows recorded, once per attempt. A run
// with no revision or over uncommitted edits names no commit and is left out.
//
// TODO: copy of job.VerifiedRuns on push-generated-integrate; fold once that lands.
func verifiedRowRuns(rows []jobtypes.Job) []rowRun {
	var out []rowRun
	seen := map[[2]string]bool{}
	add := func(id string, run jobtypes.CapturedRun) {
		key := [2]string{run.AttemptID, run.Ref}
		if !run.Found || run.Failed || run.Dirty || run.Revision == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, rowRun{Job: id, Run: run})
	}
	for _, row := range rows {
		if row.State != jobtypes.StatePass {
			continue
		}
		if row.Attempt != nil {
			add(row.ID, *row.Attempt)
		}
		for _, p := range row.PostconditionAttempts {
			add(row.ID, p.Attempt)
		}
	}
	return out
}
