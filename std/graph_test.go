package std

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/egladman/magus/types/diff"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// dirContext is a workspace whose graph holds two Go packages, mcp importing httpx and
// httpx declaring one http call into mcp, and whose root project declares two layers.
func dirContext(t *testing.T) context.Context {
	g := knowledge.NewGraph()
	for _, p := range []string{"internal/httpx", "internal/handler/mcp"} {
		g.AddNode(types.KnowledgeNode{ID: "dir:" + p, Kind: types.KindDir, Label: p, Source: p, Attrs: map[string]string{types.AttrLanguage: "go"}})
	}
	g.AddNode(types.KnowledgeNode{ID: "target:.:mcp-tools-generate", Kind: types.KindTarget, Label: "mcp-tools-generate"})
	g.AddNode(types.KnowledgeNode{ID: "file:internal/httpx/a.go", Kind: types.KindFile, Label: "internal/httpx/a.go", Source: "internal/httpx/a.go"})
	g.AddNode(types.KnowledgeNode{ID: "marker:internal/httpx/a.go:12", Kind: types.KindMarker, Source: "internal/httpx/a.go:12", Attrs: map[string]string{
		types.AttrMarkerFamily: string(types.MarkerCalls), types.AttrMarkerArgs: "internal/handler/mcp http", types.AttrLine: "12",
	}})
	edge := func(s, t string, rel types.RelationID, attrs map[string]string) {
		g.AddEdge(types.KnowledgeEdge{Source: s, Target: t, Relation: rel, Confidence: types.ConfidenceExtracted, Score: 1, Attrs: attrs})
	}
	edge("dir:internal/handler/mcp", "dir:internal/httpx", types.RelationImports, nil)
	edge("dir:internal/httpx", "dir:internal/handler/mcp", types.RelationCalls, map[string]string{types.AttrTransport: "http"})
	edge("marker:internal/httpx/a.go:12", "dir:internal/handler/mcp", types.RelationReferences, nil)
	ws := &builtGraphWorkspace{g: g, cacheDir: t.TempDir(), projects: []*types.Project{
		{Path: ".", Layers: map[string]string{"internal/httpx": "transport"}},
		{Path: "internal/handler", Layers: map[string]string{"internal/handler/**": "handler"}},
	}}
	return types.WithWorkspace(t.Context(), ws)
}

func TestDirReturnsTheTypedRecord(t *testing.T) {
	t.Parallel()
	d, err := MagusDir(dirContext(t), "internal/httpx")
	require.NoError(t, err)
	assert.Equal(t, types.Dir{
		Path: "internal/httpx", ID: "dir:internal/httpx", Layer: "transport", Language: "go",
		Imports: []string{}, ImportedBy: []string{"internal/handler/mcp"}, ImportsIndexed: true,
		Calls: []types.DirCall{{
			Dir: "internal/handler/mcp", Transport: "http",
			Marker: "marker:internal/httpx/a.go:12", Source: "internal/httpx/a.go:12",
		}},
		CalledBy: []types.DirCall{}, Children: []string{}, Files: 1,
		Placement: types.DirPlacement{Audience: []string{"internal/handler/mcp"}, Owner: "internal/handler/mcp"},
	}, d)
}

func TestDirAndLayerRaiseTheirCodes(t *testing.T) {
	t.Parallel()
	ctx := dirContext(t)

	_, err := MagusDir(ctx, "internal/htpx")
	require.ErrorIs(t, err, types.DirNotInGraph)
	assert.ErrorContains(t, err, "magus\\graph().dir")

	_, err = MagusLayer(ctx, "service")
	require.ErrorIs(t, err, types.LayerNotDeclared)
	_, err = MagusDirs(ctx, "**", types.DirsOptions{Layer: "service"})
	require.ErrorIs(t, err, types.LayerNotDeclared, "a DirsOptions layer is held to the declarations too")
}

func TestDirsAndLayerReadEveryProjectsDeclarations(t *testing.T) {
	t.Parallel()
	ctx := dirContext(t)

	dirs, err := MagusDirs(ctx, "internal/**", types.DirsOptions{Layer: "handler", Language: "go"})
	require.NoError(t, err)
	require.Len(t, dirs, 1)
	assert.Equal(t, types.Dir{
		Path: "internal/handler/mcp", ID: "dir:internal/handler/mcp", Layer: "handler", Language: "go",
		Imports: []string{"internal/httpx"}, ImportedBy: []string{}, ImportsIndexed: true,
		Calls: []types.DirCall{},
		CalledBy: []types.DirCall{{
			Dir: "internal/httpx", Transport: "http",
			Marker: "marker:internal/httpx/a.go:12", Source: "internal/httpx/a.go:12",
		}},
		Children: []string{}, Placement: types.DirPlacement{Audience: []string{}},
	}, dirs[0])

	l, err := MagusLayer(ctx, "transport")
	require.NoError(t, err)
	assert.Equal(t, []string{"internal/httpx"}, l.Declared)
	require.Len(t, l.Dirs, 1)
	assert.Equal(t, "dir:internal/httpx", l.Dirs[0].ID)
}

func TestExplainSaysHowItResolved(t *testing.T) {
	t.Parallel()
	ctx := dirContext(t)

	byPath, err := MagusExplain(ctx, "internal/handler/mcp")
	require.NoError(t, err)
	assert.Equal(t, "dir:internal/handler/mcp", byPath.Node.ID, "the path wins over the similarly named target")
	assert.Equal(t, types.ResolvedPath, byPath.Resolution)

	fuzzy, err := MagusExplain(ctx, "mcp-tools")
	require.NoError(t, err)
	assert.Equal(t, types.ResolvedFuzzy, fuzzy.Resolution)
}

func TestPathFiltersRelations(t *testing.T) {
	t.Parallel()
	ctx := dirContext(t)

	p, err := MagusPath(ctx, "internal/handler/mcp", "internal/httpx", types.KnowledgePathOptions{Relations: []types.RelationID{types.RelationImports}})
	require.NoError(t, err)
	assert.True(t, p.Found)

	none, err := MagusPath(ctx, "internal/handler/mcp", "internal/httpx", types.KnowledgePathOptions{Relations: []types.RelationID{types.RelationDependsOn}})
	require.NoError(t, err)
	assert.False(t, none.Found, "no path of those relations is an answer")
}

func TestNeighborhoodDecodesItsOptions(t *testing.T) {
	t.Parallel()
	ctx := dirContext(t)

	out, err := MagusNeighborhood(ctx, "internal/httpx", types.KnowledgeNeighborhoodOptions{
		Depth: 1, Relations: []types.RelationID{types.RelationCalls}, Direction: types.EdgeOut, Collapse: []string{"internal/handler"},
	})
	require.NoError(t, err)
	// The node list is the walk's own rendering of the graph and the answer is asserted by its
	// verdict below, so both are taken from out.
	assert.Equal(t, types.KnowledgeNeighborhoodOutput{
		Definition: types.KnowledgeNeighborhoodDefinition,
		APIVersion: types.KnowledgeAPIVersion,
		Focus:      "dir:internal/httpx",
		Resolution: types.ResolvedPath,
		Options: types.KnowledgeNeighborhoodOptions{
			Depth: 1, Relations: []types.RelationID{types.RelationCalls}, Direction: types.EdgeOut, Collapse: []string{"internal/handler"},
		},
		Nodes: out.Nodes,
		Links: []types.KnowledgeEdge{{
			Source: "dir:internal/httpx", Target: "dir:internal/handler", Relation: types.RelationCalls,
			Confidence: types.ConfidenceExtracted, Score: 1, Attrs: map[string]string{types.AttrTransport: "http"},
		}},
		Folds:  []types.KnowledgeFold{{Prefix: "internal/handler", Node: "dir:internal/handler", Folded: 1}},
		Answer: out.Answer,
	}, out)
	assert.Equal(t, types.VerdictUnknown, out.Answer.Verdict, "calls lives beside the symbol layer, and no index was loaded")

	declared, err := MagusNeighborhood(ctx, "target:.:mcp-tools-generate", types.KnowledgeNeighborhoodOptions{Relations: []types.RelationID{types.RelationDependsOn}})
	require.NoError(t, err)
	assert.Equal(t, types.VerdictAbsent, declared.Answer.Verdict, "a depends_on walk never needed an index")
}

// The members refuse what the generated option records cannot: a negative depth, a bad
// glob, an empty or unresolvable name.
func TestDirLayerAndNeighborhoodRefuseBadInput(t *testing.T) {
	t.Parallel()
	ctx := dirContext(t)

	for name, call := range map[string]func() error{
		"negative depth": func() error { _, err := MagusDirs(ctx, "**", types.DirsOptions{Depth: -1}); return err },
		"bad glob":       func() error { _, err := MagusDirs(ctx, "[", types.DirsOptions{}); return err },
		"negative neighborhood depth": func() error {
			_, err := MagusNeighborhood(ctx, "internal/httpx", types.KnowledgeNeighborhoodOptions{Depth: -1})
			return err
		},
		"unresolvable focus": func() error {
			_, err := MagusNeighborhood(ctx, "nonesuch-xyz", types.KnowledgeNeighborhoodOptions{})
			return err
		},
		"empty dir":        func() error { _, err := MagusDir(ctx, " "); return err },
		"empty layer name": func() error { _, err := MagusLayer(ctx, ""); return err },
		"empty dirs glob":  func() error { _, err := MagusDirs(ctx, "", types.DirsOptions{}); return err },
		"empty neighborhood": func() error {
			_, err := MagusNeighborhood(ctx, "", types.KnowledgeNeighborhoodOptions{})
			return err
		},
	} {
		assert.Error(t, call(), name)
	}
}

// countingGraphs counts the graph builds a sequence of members asks for.
type countingGraphs struct {
	*builtGraphWorkspace
	builds int
	reqs   []types.GraphRequest
}

func (c *countingGraphs) KnowledgeGraph(ctx context.Context, req types.GraphRequest) (*knowledge.Graph, error) {
	c.builds++
	c.reqs = append(c.reqs, req)
	return c.builtGraphWorkspace.KnowledgeGraph(ctx, req)
}

// One evaluation builds the graph once however many members it calls; the next
// evaluation builds its own.
func TestGraphMembersShareOneBuildPerEvaluation(t *testing.T) {
	t.Parallel()
	ws := &countingGraphs{builtGraphWorkspace: types.WorkspaceFromContext(dirContext(t)).(*builtGraphWorkspace)}
	eval := types.WithEvalOnce(types.WithWorkspace(t.Context(), ws))
	for range 3 {
		_, err := MagusDir(eval, "internal/httpx")
		require.NoError(t, err)
	}
	_, err := MagusDirs(eval, "internal/**", types.DirsOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, ws.builds, "four members in one evaluation")

	_, err = MagusDir(types.WithEvalOnce(eval), "internal/httpx")
	require.NoError(t, err)
	assert.Equal(t, 2, ws.builds, "a new evaluation rebuilds")
}

// Inside an evaluation refs reads the all-symbols graph, the one a seeded query
// reads, so two symbols and a query are one build.
func TestRefsReadsTheEvaluationsSymbolGraph(t *testing.T) {
	t.Parallel()
	ws := &countingGraphs{builtGraphWorkspace: types.WorkspaceFromContext(dirContext(t)).(*builtGraphWorkspace)}
	eval := types.WithEvalOnce(types.WithWorkspace(t.Context(), ws))
	for _, sym := range []string{graphSymbol, "symbol:example.com/x Bar#"} {
		_, err := MagusRefs(eval, sym, types.KnowledgeRefsOptions{})
		require.NoError(t, err)
	}
	_, err := MagusQuery(eval, types.KnowledgeQuery{Kinds: []string{types.KindSymbol}, Text: graphSymbol}, types.KnowledgeQueryOptions{})
	require.NoError(t, err)
	assert.Equal(t, []types.GraphRequest{{Symbols: types.AllSymbols}}, ws.reqs)
}

// A context with no evaluation, such as the MCP worker's or the REPL's, keeps the
// by-reference scope and builds each time.
func TestRefsWithoutAnEvaluationKeepsTheReferenceScope(t *testing.T) {
	t.Parallel()
	ws := &countingGraphs{builtGraphWorkspace: types.WorkspaceFromContext(dirContext(t)).(*builtGraphWorkspace)}
	ctx := types.WithWorkspace(t.Context(), ws)
	_, err := MagusRefs(ctx, graphSymbol, types.KnowledgeRefsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []types.GraphRequest{{Symbols: types.SymbolsMentioning(graphSymbol)}}, ws.reqs)
}

// An evaluation that has ended behaves as a nil holder does: refs builds the by-reference
// scope instead of paying a full merge.
func TestRefsAfterTheEvaluationEndedKeepsTheReferenceScope(t *testing.T) {
	t.Parallel()
	ws := &countingGraphs{builtGraphWorkspace: types.WorkspaceFromContext(dirContext(t)).(*builtGraphWorkspace)}
	eval := types.WithEvalOnce(types.WithWorkspace(t.Context(), ws))
	types.EvalOnceFromContext(eval).End()
	_, err := MagusRefs(eval, graphSymbol, types.KnowledgeRefsOptions{})
	require.NoError(t, err)
	assert.Equal(t, []types.GraphRequest{{Symbols: types.SymbolsMentioning(graphSymbol)}}, ws.reqs)
}

// definedSymbols is a workspace whose graph holds one symbol per id, each labeled name and
// defined by its own file.
func definedSymbols(t *testing.T, name string, ids ...string) context.Context {
	g := knowledge.NewGraph()
	for i, id := range ids {
		file := fmt.Sprintf("file:pkg/%d.go", i)
		g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindSymbol, Label: name})
		g.AddEdge(types.KnowledgeEdge{Source: file, Target: id, Relation: types.RelationDefines, Confidence: types.ConfidenceExtracted, Score: 1})
	}
	return types.WithWorkspace(t.Context(), &builtGraphWorkspace{g: g, cacheDir: t.TempDir()})
}

const (
	decideRuntime = "symbol:example.com/x `example.com/x/volatility`/Runtime#Decide()."
	decideVerdict = "symbol:example.com/x `example.com/x/queue`/CarryVerdict#Decide()."
)

func TestRefsRefusesANameSharedByTwoSymbols(t *testing.T) {
	t.Parallel()
	ctx := definedSymbols(t, "Decide", decideRuntime, decideVerdict)

	_, err := MagusRefs(ctx, "Decide", types.KnowledgeRefsOptions{})
	require.Error(t, err)
	assert.ErrorContains(t, err, `magus\graph().refs: "Decide" names 2 symbols defined in this workspace`)
	assert.ErrorContains(t, err, decideRuntime)
	assert.ErrorContains(t, err, decideVerdict)
}

func TestRefsResolvesAnExactIDOfASharedName(t *testing.T) {
	t.Parallel()
	ctx := definedSymbols(t, "Decide", decideRuntime, decideVerdict)

	got, err := MagusRefs(ctx, decideVerdict, types.KnowledgeRefsOptions{})
	require.NoError(t, err)
	assert.Equal(t, decideVerdict, got.Symbol)
}

func TestRefsResolvesANameWithOneMatch(t *testing.T) {
	t.Parallel()
	ctx := definedSymbols(t, "Open", decideRuntime)

	got, err := MagusRefs(ctx, "Open", types.KnowledgeRefsOptions{})
	require.NoError(t, err)
	assert.Equal(t, decideRuntime, got.Symbol)
}

// precedentGraphs is a workspace whose indexes have the given freshness and whose declared
// outputs are the given paths. Its freshen fails with freshenErr and records whether it ran
// before the freshness was read. Its knowledge.conformance is the shipped one unless conformance
// names another, and conformanceErr fails reading it.
type precedentGraphs struct {
	*builtGraphWorkspace
	indexes    []types.SymbolIndexStatus
	outputs    map[string]bool
	freshenErr error
	freshened  bool
	readAfter  bool
	// freshenedProjects are the projects the last freshen named.
	freshenedProjects []string
	conformance       *types.ConformanceOptions
	conformanceErr    error
}

func (p *precedentGraphs) ConformanceOptions() (types.ConformanceOptions, error) {
	if p.conformance != nil {
		return *p.conformance, p.conformanceErr
	}
	return config.Defaults().Knowledge.Conformance.Options(), p.conformanceErr
}

func TestPrecedentsAreJudgedByTheWorkspacesConformance(t *testing.T) {
	t.Parallel()
	g := knowledge.NewGraph()
	for i, name := range []string{"ErrA", "ErrB", "ErrC", "ErrD", "ErrE", "ErrF"} {
		errorValue(g, fmt.Sprintf("internal/a/e%d.go", i), 3, name)
	}
	raised := config.Defaults().Knowledge.Conformance.Options()
	raised.Gates.MinCohort = 7
	ws := &precedentGraphs{builtGraphWorkspace: &builtGraphWorkspace{g: g, cacheDir: t.TempDir()}, conformance: &raised}

	got, err := MagusPrecedents(types.WithWorkspace(t.Context(), ws), nil)
	require.NoError(t, err)
	b, err := json.Marshal(got)
	require.NoError(t, err)
	var report types.Holds
	require.NoError(t, json.Unmarshal(b, &report))
	require.Len(t, report.Holds, 1)
	assert.False(t, report.Holds[0].Established, "six cases are under the workspace's cohort gate of seven")

	ws.conformanceErr = errors.New("conformance.json: line 1: schema 2: want 1")
	_, err = MagusPrecedents(types.WithWorkspace(t.Context(), ws), nil)
	assert.ErrorContains(t, err, "schema 2", "a record that cannot be read is an error, never the shipped gates")
}

func (p *precedentGraphs) FreshenSymbolIndexes(_ context.Context, projects, _ []string) error {
	p.freshened = true
	p.freshenedProjects = projects

	return p.freshenErr
}

func (p *precedentGraphs) SymbolIndexStatusByStamp(context.Context) []types.SymbolIndexStatus {
	p.readAfter = p.freshened
	return p.indexes
}

func (p *precedentGraphs) ClassifyFiles(_ context.Context, paths []string) ([]types.FileEntry, error) {
	out := make([]types.FileEntry, len(paths))
	for i, path := range paths {
		out[i] = types.FileEntry{Path: path, Role: diff.RoleSource}
		if p.outputs[path] {
			out[i].Role = diff.RoleOutput
		}
	}
	return out, nil
}

// errorValue declares `var name = errors.New(...)` on line of file in package internal/a, as
// scip-go indexes it.
func errorValue(g *knowledge.Graph, file string, line int, name string) string {
	ns := "symbol:gomod example.com/m `example.com/m/internal/a`/"
	id := fmt.Sprintf("%s%s.", ns, name)
	g.AddNode(types.KnowledgeNode{ID: ns, Kind: types.KindSymbol, Label: "a", Source: "internal/a/a.go:1",
		Attrs: map[string]string{"namespace": ns, types.AttrLanguage: "go", "symbol_kind": "Package"}})
	g.AddNode(types.KnowledgeNode{ID: "file:" + file, Kind: types.KindFile, Label: file, Source: file})
	g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindSymbol, Label: name, Source: fmt.Sprintf("%s:%d", file, line),
		Attrs: map[string]string{"namespace": ns, types.AttrLanguage: "go", "symbol_kind": "Variable", knowledge.AttrSignature: fmt.Sprintf("var %s error", name)}})
	g.AddEdge(types.KnowledgeEdge{Source: "file:" + file, Target: "symbol:gomod std `errors`/New().", Relation: types.RelationReferences,
		Confidence: types.ConfidenceExtracted, Score: 1, Provenance: fmt.Sprintf("scip count=1 lines=%d", line)})
	return id
}

func TestPrecedentsReportRowsBesideIndexFreshness(t *testing.T) {
	t.Parallel()
	g := knowledge.NewGraph()
	var cited []types.Case
	for i, name := range []string{"ErrA", "ErrB", "ErrC", "ErrD", "ErrE"} {
		id := errorValue(g, fmt.Sprintf("internal/a/e%d.go", i), 3, name)
		if i < 3 {
			cited = append(cited, types.Case{Node: id, Source: fmt.Sprintf("internal/a/e%d.go:3", i)})
		}
	}
	bad := errorValue(g, "internal/a/z.go", 4, "badInput")
	errorValue(g, "internal/a/gen.go", 2, "generatedFailure")
	stale := types.SymbolIndexStatus{Project: types.ProjectRef{Path: "libs/x"}, Op: "scip", Language: "go", Freshness: types.SymbolIndexStale}
	ws := &precedentGraphs{
		builtGraphWorkspace: &builtGraphWorkspace{g: g, cacheDir: t.TempDir()},
		indexes:             []types.SymbolIndexStatus{stale},
		outputs:             map[string]bool{"internal/a/gen.go": true},
	}

	got, err := MagusPrecedents(types.WithWorkspace(t.Context(), ws), nil)
	require.NoError(t, err)
	b, err := json.Marshal(got)
	require.NoError(t, err)
	var report types.Holds
	require.NoError(t, json.Unmarshal(b, &report))
	assert.Equal(t, types.Holds{
		Holds: []types.Precedent{{
			Family: types.PrecedentErrSentinelName, Scope: types.PrecedentScope{Language: "go"}, Key: types.PrecedentKey{Prefix: "err"},
			Follow: 5, Cohort: 6, Share: 5.0 / 6, Established: true, Cited: cited,
			Departures: []types.Case{{Node: bad, Source: "internal/a/z.go:4"}},
		}},
		Indexes: []types.SymbolIndexStatus{stale},
	}, report, "a declared output's departure is not counted, and the index verdict rides beside the rows")

	_, err = MagusPrecedents(graphContext(t), nil)
	assert.ErrorContains(t, err, "cannot judge its symbol indexes", "a workspace that cannot say whether its index is current gets no rows")
}

func TestPrecedentsFreshenEveryIndexBeforeJudgingIt(t *testing.T) {
	t.Parallel()
	fresh := types.SymbolIndexStatus{Project: types.ProjectRef{Path: "."}, Op: "scip", Language: "go", Freshness: types.SymbolIndexFresh}
	stale := types.SymbolIndexStatus{Project: types.ProjectRef{Path: "docs"}, Op: "scip-buzz", Language: "buzz",
		Freshness: types.SymbolIndexStale, Detail: "docs changed"}
	ws := &precedentGraphs{
		builtGraphWorkspace: &builtGraphWorkspace{g: knowledge.NewGraph(), cacheDir: t.TempDir()},
		indexes:             []types.SymbolIndexStatus{fresh, stale},
		freshenErr:          errors.New("scip-buzz is not on PATH"),
	}

	got, err := MagusPrecedents(types.WithWorkspace(t.Context(), ws), nil)
	require.NoError(t, err, "a failed freshen is a verdict on its index, not an error")
	assert.True(t, ws.readAfter, "freshness is read after the freshen, so it judges the rebuilt index")
	b, err := json.Marshal(got)
	require.NoError(t, err)
	var report types.Holds
	require.NoError(t, json.Unmarshal(b, &report))
	stale.Detail = "docs changed\nscip-buzz is not on PATH"
	assert.Equal(t, []types.SymbolIndexStatus{fresh, stale}, report.Indexes,
		"the freshen's error rides on the index it left stale, and a current index carries none")
}

// Not parallel: slog.SetDefault is global.
func TestJudgedGraphLogsItsPhasesAtDebug(t *testing.T) {
	g := knowledge.NewGraph()
	documentedFunc(g, "internal/a/open.go", "Open", "Open reads the file.")
	ctx := types.WithWorkspace(t.Context(), &precedentGraphs{builtGraphWorkspace: &builtGraphWorkspace{g: g, cacheDir: t.TempDir()}})

	var buf bytes.Buffer
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	read := func(level slog.Level) types.Symbols {
		buf.Reset()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))
		got, err := MagusSymbols(ctx, nil, nil)
		require.NoError(t, err)
		return got
	}

	quiet := read(slog.LevelInfo)
	assert.Empty(t, buf.String())
	assert.Equal(t, quiet, read(slog.LevelDebug), "logging changes no answer")

	var record map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &record), "one line: %s", buf.String())
	assert.Equal(t, "built the judged graph", record["msg"])
	assert.Equal(t, "DEBUG", record["level"])
	assert.Equal(t, "Graph.symbols", record["member"])
	assert.EqualValues(t, 2, record["nodes"])
	assert.EqualValues(t, 1, record["files"])
	for _, phase := range []string{"freshen", "load", "classify"} {
		assert.Contains(t, record, phase)
	}
}

// documentedFunc declares func name in file, package internal/a, with doc as its doc comment.
func documentedFunc(g *knowledge.Graph, file, name, doc string) string {
	ns := "symbol:gomod example.com/m `example.com/m/internal/a`/"
	id := fmt.Sprintf("%s%s().", ns, name)
	g.AddNode(types.KnowledgeNode{ID: "file:" + file, Kind: types.KindFile, Label: file, Source: file})
	g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindSymbol, Label: name, Source: file + ":3",
		Attrs: map[string]string{"namespace": ns, types.AttrLanguage: "go", "symbol_kind": "Function",
			knowledge.AttrSignature: fmt.Sprintf("func %s()", name), knowledge.AttrDoc: doc}})
	return id
}

func TestSymbolsBesideIndexFreshness(t *testing.T) {
	t.Parallel()
	g := knowledge.NewGraph()
	open := documentedFunc(g, "internal/a/open.go", "Open", "Open reads the file.")
	documentedFunc(g, "internal/a/gen.go", "Generated", "Generated exists.")
	stale := types.SymbolIndexStatus{Project: types.ProjectRef{Path: "console"}, Op: "scip", Language: "typescript", Freshness: types.SymbolIndexStale}
	ws := &precedentGraphs{
		builtGraphWorkspace: &builtGraphWorkspace{g: g, cacheDir: t.TempDir()},
		indexes:             []types.SymbolIndexStatus{stale},
		outputs:             map[string]bool{"internal/a/gen.go": true},
	}

	got, err := MagusSymbols(types.WithWorkspace(t.Context(), ws), nil, nil)
	require.NoError(t, err)
	b, err := json.Marshal(got)
	require.NoError(t, err)
	var report types.Symbols
	require.NoError(t, json.Unmarshal(b, &report))
	assert.Equal(t, types.Symbols{
		Symbols: []types.SymbolDecl{{
			Node: open, Source: "internal/a/open.go:3", Language: "go", Name: "Open",
			Kind: "function", Doc: "Open reads the file.",
		}},
		Indexes: []types.SymbolIndexStatus{stale},
	}, report, "a declared output is not listed, and the index verdict rides beside the symbols")

	_, err = MagusSymbols(graphContext(t), nil, nil)
	assert.ErrorContains(t, err, "magus\\Graph.symbols: this workspace cannot judge its symbol indexes")
}

func TestSymbolsReportsNoSymbolsAsAnEmptyList(t *testing.T) {
	t.Parallel()
	ws := &precedentGraphs{builtGraphWorkspace: &builtGraphWorkspace{g: knowledge.NewGraph(), cacheDir: t.TempDir()}}

	got, err := MagusSymbols(types.WithWorkspace(t.Context(), ws), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, []types.SymbolDecl{}, got.Symbols, "an empty workspace reads as an empty list, never null")
}

// scopedGraphs is a workspace of three projects that records the symbol scope each read asks for.
type scopedGraphs struct {
	*precedentGraphs
	asked []types.SymbolScope
}

func (s *scopedGraphs) KnowledgeGraph(_ context.Context, req types.GraphRequest) (*knowledge.Graph, error) {
	s.asked = append(s.asked, req.Symbols)
	return s.g, nil
}

type ScopedGraphSuite struct {
	suite.Suite
	ws *scopedGraphs
}

func TestScopedGraphSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ScopedGraphSuite))
}

func (s *ScopedGraphSuite) SetupTest() {
	g := knowledge.NewGraph()
	documentedFunc(g, "internal/x/open.go", "Open", "Open reads the file.")
	documentedFunc(g, "libs/a/alpha.go", "Alpha", "Alpha starts.")
	documentedFunc(g, "libs/b/beta.go", "Beta", "Beta follows.")
	index := func(project string) types.SymbolIndexStatus {
		return types.SymbolIndexStatus{Project: types.ProjectRef{Path: project}, Op: "scip", Language: "go", Freshness: types.SymbolIndexFresh}
	}
	s.ws = &scopedGraphs{precedentGraphs: &precedentGraphs{
		builtGraphWorkspace: &builtGraphWorkspace{g: g, cacheDir: s.T().TempDir(), projects: []*types.Project{{Path: "."}, {Path: "libs/a"}, {Path: "libs/b"}}},
		indexes:             []types.SymbolIndexStatus{index("."), index("libs/a"), index("libs/b")},
	}}
}

func (s *ScopedGraphSuite) ctx() context.Context {
	return types.WithWorkspace(s.T().Context(), s.ws)
}

func (s *ScopedGraphSuite) open(projects ...string) types.SymbolIndexDigest {
	g, err := MagusGraphOpen(s.ctx(), nil, projects)
	s.Require().NoError(err)
	return g
}

func (s *ScopedGraphSuite) TestAScopedGraphReadsOnlyItsProjectsShards() {
	g := s.open("libs/a")
	s.Equal([]string{"libs/a"}, g.Scope)

	_, err := MagusGraphSymbols(s.ctx(), g)
	s.Require().NoError(err)
	s.Equal([]string{"libs/a"}, s.ws.freshenedProjects, "only the scope's indexes are freshened")
	s.Contains(s.ws.asked, types.SymbolsOfProjects([]string{"libs/a"}))
	s.NotContains(s.ws.asked, types.AllSymbols, "no read of a scoped Graph loads every shard")
}

func (s *ScopedGraphSuite) TestAScopedGraphRefusesAWholeGraphQuestion() {
	g := s.open("libs/a")
	s.ws.asked = nil
	_, err := MagusGraphRefs(s.ctx(), g, "Alpha", types.KnowledgeRefsOptions{})

	s.ErrorContains(err, "magus\\Graph.refs: this Graph is scoped to projects libs/a")
	s.ErrorContains(err, "ask magus\\graph() without projects")
	_, err = MagusGraphPrecedents(s.ctx(), g)
	s.ErrorContains(err, "magus\\Graph.precedents: this Graph is scoped to projects libs/a")
	s.Empty(s.ws.asked, "a refused member reads nothing")
}

func (s *ScopedGraphSuite) TestADirOutsideTheScopeRaises() {
	g := s.open("libs/a")
	_, err := MagusGraphDir(s.ctx(), g, "libs/b/internal")
	s.ErrorContains(err, `magus\Graph.dir: "libs/b/internal" is in project libs/b, outside this Graph's projects libs/a`)
	_, err = MagusGraphDirs(s.ctx(), g, "libs/b/**", types.DirsOptions{})
	s.ErrorContains(err, `magus\Graph.dirs: "libs/b" is in project libs/b`)
}

func (s *ScopedGraphSuite) TestAnUnknownProjectRaisesAtOpen() {
	_, err := MagusGraphOpen(s.ctx(), nil, []string{"libs/zz"})
	s.ErrorContains(err, `magus\graph: no project is at "libs/zz", the projects are ., libs/a, libs/b`)
}

func (s *ScopedGraphSuite) TestNoProjectsIsTheWholeGraph() {
	s.Nil(s.open().Scope)
	s.Nil(s.open([]string{}...).Scope)
}

func (s *ScopedGraphSuite) TestSymbolsOfAScopeEqualTheWholeGraphsFilteredToIt() {
	whole, err := MagusSymbols(s.ctx(), nil, nil)
	s.Require().NoError(err)
	scoped, err := MagusSymbols(s.ctx(), nil, []string{"libs/a"})
	s.Require().NoError(err)

	var want []types.SymbolDecl
	for _, d := range whole.Symbols {
		if strings.HasPrefix(d.Source, "libs/a/") {
			want = append(want, d)
		}
	}
	s.Require().Len(want, 1, "the fixture declares one documented function in libs/a")
	s.Equal(types.Symbols{Symbols: want, Indexes: []types.SymbolIndexStatus{s.ws.indexes[1]}}, scoped)
}

// sizedGoFile declares a Go file of lines lines in g, as the index ingestion sizes one.
func sizedGoFile(g *knowledge.Graph, file string, lines int) {
	g.AddNode(types.KnowledgeNode{ID: "file:" + file, Kind: types.KindFile, Label: file, Source: file,
		Attrs: map[string]string{types.AttrLanguage: "go", knowledge.AttrLines: fmt.Sprint(lines)}})
}

// conformanceAtAnchor is the shipped knowledge.conformance with source files held to an anchor of 100 lines.
func conformanceAtAnchor() *types.ConformanceOptions {
	o := config.Defaults().Knowledge.Conformance.Options()
	o.Limits[types.ConformanceKey{Metric: types.ConformanceFileLines, Population: types.ConformancePopSource}] =
		types.ConformanceLimit{Percentile: 95, Anchor: 100}
	return &o
}

func decodeConformanceReport(t *testing.T, got types.ConformanceReport) types.ConformanceReport {
	t.Helper()
	b, err := json.Marshal(got)
	require.NoError(t, err)
	var report types.ConformanceReport
	require.NoError(t, json.Unmarshal(b, &report))
	return report
}

func TestConformanceReportsRowsBesideIndexFreshness(t *testing.T) {
	t.Parallel()
	g := knowledge.NewGraph()
	errorValue(g, "internal/a/e0.go", 3, "ErrA")
	sizedGoFile(g, "internal/a/big.go", 300)
	sizedGoFile(g, "internal/a/small.go", 10)
	sizedGoFile(g, "internal/a/gen.go", 900)
	stale := types.SymbolIndexStatus{Project: types.ProjectRef{Path: "libs/x"}, Op: "scip", Language: "go", Freshness: types.SymbolIndexStale}
	ws := &precedentGraphs{
		builtGraphWorkspace: &builtGraphWorkspace{g: g, cacheDir: t.TempDir()},
		indexes:             []types.SymbolIndexStatus{stale},
		outputs:             map[string]bool{"internal/a/gen.go": true},
		conformance:         conformanceAtAnchor(),
	}

	got, err := MagusConformance(types.WithWorkspace(t.Context(), ws))
	require.NoError(t, err)
	report := decodeConformanceReport(t, got)
	wantReport := report
	wantReport.Definition = types.ConformanceDefinition
	wantReport.Indexes = []types.SymbolIndexStatus{stale} // the index verdict rides beside the rows
	assert.Equal(t, wantReport, report)
	assert.True(t, ws.readAfter, "freshness is read after the freshen")
	lines := types.ConformanceKey{Metric: types.ConformanceFileLines, Population: types.ConformancePopSource}
	i := slices.IndexFunc(report.Distributions, func(r types.ConformanceDistribution) bool { return r.Key == lines })
	require.GreaterOrEqual(t, i, 0, "rows: %v", report.Distributions)
	row := report.Distributions[i]
	wantRow := row
	wantRow.N = 2 // a declared output is never counted
	wantRow.Value = 100
	wantRow.Violations = []types.ConformanceItem{{ID: "internal/a/big.go", Source: "internal/a/big.go:1", Measure: 300}}
	assert.Equal(t, wantRow, row)
	assert.Zero(t, row.Propose, "a live percentile above the enforced value is never proposed")
}

func TestConformanceWithoutSymbolsIsUnknownNotAPass(t *testing.T) {
	t.Parallel()
	ws := &precedentGraphs{builtGraphWorkspace: &builtGraphWorkspace{g: knowledge.NewGraph(), cacheDir: t.TempDir()}}
	got, err := MagusConformance(types.WithWorkspace(t.Context(), ws))
	require.NoError(t, err)
	answer := decodeConformanceReport(t, got).Answer
	wantAnswer := answer
	wantAnswer.Verdict, wantAnswer.Reason = types.VerdictUnknown, types.ReasonSymbolIndexMissing
	assert.Equal(t, wantAnswer, answer)
}

func TestConformanceMisconfigurationIsAnError(t *testing.T) {
	t.Parallel()
	g := knowledge.NewGraph()
	errorValue(g, "internal/a/e0.go", 3, "ErrA")
	ws := &precedentGraphs{builtGraphWorkspace: &builtGraphWorkspace{g: g, cacheDir: t.TempDir()}}

	ws.conformanceErr = errors.New("min_sample 0: want at least 1")
	_, err := MagusConformance(types.WithWorkspace(t.Context(), ws))
	assert.ErrorContains(t, err, "min_sample", "a policy the workspace refuses is an error")
}

// magus\graph().query and the MCP query tool both answer through MagusQuery.
func TestMagusQueryRefusesAnUnknownKind(t *testing.T) {
	for _, query := range []types.KnowledgeQuery{{Expression: "kind=func build"}, {Text: "build", Kinds: []string{"func"}}} {
		_, err := MagusQuery(graphContext(t), query, types.KnowledgeQueryOptions{})
		require.ErrorIs(t, err, types.KindNotInGraph)
		require.ErrorContains(t, err, "MGS7007")
	}
}

// Every query names the weights it ranked under, and a reader context that could not be
// read is stated beside the answer rather than dropped.
func TestMagusQueryCarriesItsRanking(t *testing.T) {
	q, err := MagusQuery(graphContext(t), types.KnowledgeQuery{Text: "build", Kinds: []string{types.KindTarget}}, types.KnowledgeQueryOptions{})
	require.NoError(t, err)
	require.NotNil(t, q.Ranking)
	assert.Equal(t, knowledge.ShippedWeights().Digest(), q.Ranking.Weights)
	assert.Contains(t, q.Ranking.Skipped, "reader: graph: no root magus package linked to read the reader context")
	require.NotEmpty(t, q.Matches)
	for _, m := range q.Matches {
		assert.NotNilf(t, m.Why, "match %s says why it ranked", m.ID)
	}
}

type diskGraphWorkspace struct {
	types.WorkspaceRepository
	root     string
	cacheDir string
}

func (w *diskGraphWorkspace) KnowledgeGraph(ctx context.Context, _ types.GraphRequest) (*knowledge.Graph, error) {
	return knowledge.Build(ctx, w.cacheDir, knowledge.BuildOptions{Root: w.root}, knowledge.Inputs{Root: w.root}, slog.Default())
}

func (w *diskGraphWorkspace) SymbolGaps(context.Context) ([]types.KnowledgeSymbolGap, bool) {
	return nil, true
}

func (w *diskGraphWorkspace) CacheDir() string { return w.cacheDir }

type GraphWorkspacesSuite struct {
	suite.Suite
	root      string
	neighbour string
}

func TestGraphWorkspacesSuite(t *testing.T) {
	suite.Run(t, new(GraphWorkspacesSuite))
}

func (s *GraphWorkspacesSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.neighbour = s.T().TempDir()
	s.write(s.root, "docs/own-guide.md", "# own guide\n")
	s.write(s.neighbour, "docs/buzzed-guide.md", "# buzzed guide\n")
	s.write(s.neighbour, "buzzed_editor/editor.go", "package buzzededitor\n")
}

func (s *GraphWorkspacesSuite) write(root, rel, body string) {
	p := filepath.Join(root, filepath.FromSlash(rel))
	s.Require().NoError(os.MkdirAll(filepath.Dir(p), 0o755))
	s.Require().NoError(os.WriteFile(p, []byte(body), 0o644))
}

func (s *GraphWorkspacesSuite) query(q string) types.KnowledgeQueryOutput {
	ws := &diskGraphWorkspace{root: s.root, cacheDir: s.T().TempDir()}
	out, err := MagusQuery(types.WithWorkspace(s.T().Context(), ws), types.KnowledgeQuery{Expression: q}, types.KnowledgeQueryOptions{})
	s.Require().NoError(err)
	return out
}

func (s *GraphWorkspacesSuite) ids(out types.KnowledgeQueryOutput) []string {
	var ids []string
	for _, m := range out.Matches {
		ids = append(ids, m.ID)
	}
	return ids
}

func (s *GraphWorkspacesSuite) link() {
	if runtime.GOOS == "windows" {
		s.T().Skip("symlink creation is restricted on Windows")
	}
	link := filepath.Join(s.root, ".magus", "workspaces", "buzzed")
	s.Require().NoError(os.MkdirAll(filepath.Dir(link), 0o755))
	s.Require().NoError(os.Symlink(s.neighbour, link))
}

func (s *GraphWorkspacesSuite) TestQueryAnswersTheSameWithTheNeighbourLinked() {
	before := s.query("kind=doc")
	s.Require().NotEmpty(s.ids(before), "the fixture must index its own doc")

	s.link()
	after := s.query("kind=doc")

	s.Equal(s.ids(before), s.ids(after))
	s.Equal(before.MatchCount, after.MatchCount)
}

func (s *GraphWorkspacesSuite) TestQueryNeverNamesTheNeighbour() {
	s.link()

	s.Zero(s.query("buzzed").MatchCount)
	s.Zero(s.query("buzzed_editor").MatchCount)
}
