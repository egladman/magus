package magus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/edit"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/graph/knowledge/warm"
	"github.com/egladman/magus/internal/readlog"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/internal/symbols"
	"github.com/egladman/magus/internal/workspace/graph"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/oci"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	spellpkg "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
	"github.com/rogpeppe/go-internal/txtar"
	"github.com/scip-code/scip/bindings/go/scip"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
)

// mkGlobalWS writes a single-project workspace with one target and returns its root.
func mkGlobalWS(t *testing.T, target string) string {
	t.Helper()
	w := testkit.NewWorkspace(t)
	w.Magusfile(fmt.Sprintf("import \"magus\";\n\nexport fun %s(ctx: magus\\Context, args: [str]) > void {}\n", target))
	return w.Root()
}

// GlobalKnowledgeGraphSuite pins how --global unions user.knowledge_workspaces.
type GlobalKnowledgeGraphSuite struct {
	suite.Suite
	rootA, rootB string
	wsA          types.WorkspaceRepository
}

func TestGlobalKnowledgeGraphSuite(t *testing.T) { suite.Run(t, new(GlobalKnowledgeGraphSuite)) }

func (s *GlobalKnowledgeGraphSuite) SetupTest() {
	s.rootA, s.rootB = mkGlobalWS(s.T(), "build"), mkGlobalWS(s.T(), "deploy")
	ws, err := Inspect(context.Background(), s.rootA, WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.wsA = ws
}

func (s *GlobalKnowledgeGraphSuite) build(entries ...config.KnowledgeWorkspace) (*knowledge.Graph, error) {
	cfg := config.Config{User: config.User{KnowledgeWorkspaces: entries}}
	return buildGlobalKnowledgeGraph(context.Background(), s.wsA, cfg, false, slog.Default())
}

func (s *GlobalKnowledgeGraphSuite) TestEveryEntryIsQualifiedByItsName() {
	g, err := s.build(config.KnowledgeWorkspace{Name: "alpha", Path: s.rootA}, config.KnowledgeWorkspace{Name: "beta", Path: s.rootB})
	s.Require().NoError(err)
	var haveA, haveB bool
	for _, n := range g.Output().Nodes {
		haveA = haveA || strings.HasPrefix(n.ID, "alpha//")
		haveB = haveB || strings.HasPrefix(n.ID, "beta//")
	}
	s.True(haveA, "the current workspace's nodes carry its entry name")
	s.True(haveB, "the other workspace's nodes carry its entry name")
	s.NotEmpty(g.Resolve("build", 1))
	s.NotEmpty(g.Resolve("deploy", 1))
}

func (s *GlobalKnowledgeGraphSuite) TestAnEntryThatFailsToOpenFailsTheQuery() {
	missing := filepath.Join(s.T().TempDir(), "does-not-exist")
	_, err := s.build(config.KnowledgeWorkspace{Name: "alpha", Path: s.rootA},
		config.KnowledgeWorkspace{Name: "gone", Path: missing, File: "magus.yaml", Line: 4})
	s.Require().Error(err)
	s.Contains(err.Error(), "user.knowledge_workspaces entry gone at magus.yaml:4")
}

func (s *GlobalKnowledgeGraphSuite) TestAnUnlistedWorkspaceRefuses() {
	_, err := s.build(config.KnowledgeWorkspace{Name: "beta", Path: s.rootB})
	s.Require().Error(err)
	s.Contains(err.Error(), "is not listed")
}

// ingest builds the symbolIngestInputs the loaders take, with a default logger.
func ingest(cfg config.Config, root, cacheDir string, projects types.ProjectsOutput, spells []types.Spell) symbolIngestInputs {
	return symbolIngestInputs{cfg: cfg, root: root, cacheDir: cacheDir, projects: projects, spells: spells, log: slog.Default()}
}

// goIndexPath is where the go spell's (or any bare scip op's) index for the project at
// project lives under cacheDir. A helper because most tests here bind a local named spells.
func goIndexPath(cacheDir, project string) string {
	return symbols.IndexPath(cacheDir, project, spellpkg.DefaultSymbolIndexOp)
}

// writeSCIP writes a minimal one-definition index to path (creating parent dirs).
func writeSCIP(t *testing.T, path string) {
	t.Helper()
	writeIndexFile(t, path, &scip.Index{Documents: []*scip.Document{{
		RelativePath: "pkg/a/a.go",
		Occurrences: []*scip.Occurrence{
			{Symbol: "scip-go gomod example.com/a v1 Foo#", SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 3}},
		},
	}}})
}

// writeIndexFile writes idx to path as an indexer op stores it, a pack, or as SCIP
// protobuf for any path that is not one: a knowledge.symbols override names the user's
// own SCIP output.
func writeIndexFile(t *testing.T, path string, idx *scip.Index) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	data, err := proto.Marshal(idx)
	require.NoError(t, err)
	if filepath.Ext(path) != ".pack" {
		require.NoError(t, os.WriteFile(path, data, 0o644))
		return
	}
	src := filepath.Join(t.TempDir(), "index.scip")
	require.NoError(t, os.WriteFile(src, data, 0o644))
	require.NoError(t, symbols.PackFromSCIP(src, path, "test"))
}

// goWorkspace describes a workspace whose "go" spell is symbol-capable (it declares a
// symbol indexer) and one project bound to it: the auto-enable inputs, no config.
func goWorkspace(project string) (types.ProjectsOutput, []types.Spell) {
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{
		{Path: project, Spell: "go", Spells: []string{"go"}},
	}}
	spells := []types.Spell{
		{Name: "go", Targets: []string{"go-build"}, SymbolFormat: "scip"},
	}
	return projects, spells
}

func TestLoadKnowledgeSymbolsAutoDerives(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	// The index lives in the cache at the derived path, never in the project tree.
	writeSCIP(t, goIndexPath(cacheDir, "pkg/a"))

	projects, spells := goWorkspace("pkg/a")
	got := loadKnowledgeSymbols(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells))

	require.Len(t, got["pkg/a"], 1, "a project bound to a symbol-capable spell is ingested with no config")
	assert.Equal(t, "gomod example.com/a Foo#", got["pkg/a"][0].Key)
}

func TestLoadKnowledgeSymbolsSkipsUnbuilt(t *testing.T) {
	root := t.TempDir()
	projects, spells := goWorkspace("pkg/a") // no index written yet
	got := loadKnowledgeSymbols(t.Context(), ingest(config.Config{}, root, filepath.Join(root, ".magus"), projects, spells))
	assert.Empty(t, got, "a derived index whose scip target has not run is skipped")
}

// A project that declares an index which was never built is the gap that makes an empty
// lookup unknown rather than absent. loadKnowledgeSymbols skips it silently by design;
// this is what recovers the fact so a reader is told.
func TestSymbolGapsReportsUnbuiltIndex(t *testing.T) {
	root := t.TempDir()
	projects, spells := goWorkspace("pkg/a") // no index written
	got := symbolGaps(t.Context(), ingest(config.Config{}, root, filepath.Join(root, ".magus"), projects, spells))

	require.Len(t, got, 1)
	assert.Equal(t, "pkg/a", got[0].Project.Path)
	assert.Equal(t, types.SymbolIndexNotBuilt, got[0].State)
	assert.Empty(t, got[0].Detail, "never built needs no qualifier")
}

// A readable index is no gap, which is what lets an empty result be reported as a
// verified absence.
func TestSymbolGapsEmptyWhenBuilt(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	writeSCIP(t, goIndexPath(cacheDir, "pkg/a"))

	projects, spells := goWorkspace("pkg/a")
	assert.Empty(t, symbolGaps(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells)))
}

// A present-but-corrupt index reads as COVERED, and that is a deliberate trade rather
// than an oversight. Detecting it means a full protobuf unmarshal plus symbol
// accumulation per lookup, on a path taken every time a query comes back empty, to catch
// a case that barely occurs, while a never-built index, the case that occurs constantly,
// costs one Stat. The graph build logs the corrupt one when it tries to ingest it.
//
// This test exists so the trade is a decision on the record: if the probe ever grows a
// decode check, it should be because the cost changed, not because nobody noticed.
func TestSymbolGapsTreatsCorruptIndexAsPresent(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	path := goIndexPath(cacheDir, "pkg/a")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("not a protobuf"), 0o644))

	projects, spells := goWorkspace("pkg/a")
	assert.Empty(t, symbolGaps(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells)))
}

// TestSymbolGapsLogsWhenTheProbeCannotRun pins that the package-level SymbolGaps
// (the (nil, false) probe-failed path) no longer discards the underlying error
// from ListSpells/ListProjects: it must at least be logged, since (nil, false) on
// its own gives a caller no way to learn WHY the probe could not run.
func TestSymbolGapsLogsWhenTheProbeCannotRun(t *testing.T) {
	root := t.TempDir()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))

	// A cancelled context makes ListSpells fail on its first cancellation check
	// (describe.go's describeCancelled), which is the same failure shape a real
	// caller sees when its ctx times out mid-probe.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	gaps, ok := workspaceSymbolGaps(ctx, nil, root, config.Config{}, log)
	assert.Nil(t, gaps)
	assert.False(t, ok, "a probe that could not run must not read as \"no gaps\"")
	assert.Contains(t, buf.String(), "cancelled", "the underlying error must be surfaced, not swallowed")
}

// A workspace whose spells name no language and declare no indexer has no code-symbol
// layer to miss, so there is nothing outside coverage and an unmatched name is a verified
// absence.
func TestSymbolGapsNoneCapable(t *testing.T) {
	root := t.TempDir()
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{{Path: "web", Spell: "ts", Spells: []string{"ts"}}}}
	spells := []types.Spell{{Name: "ts", Targets: []string{"tsc"}}} // no scip op
	assert.Empty(t, symbolGaps(t.Context(), ingest(config.Config{}, root, filepath.Join(root, ".magus"), projects, spells)))
}

// A language nothing indexes is a gap of its own: an unmatched name could be one of its
// symbols, so the lookup is unknown and says which language it could not search.
func TestSymbolGapsNamesALanguageNothingIndexes(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	writeSCIP(t, goIndexPath(cacheDir, "pkg/a"))
	projects, spells := goWorkspace("pkg/a")
	projects.Projects = append(projects.Projects, types.ProjectEntry{Path: "web", Spell: "ts", Spells: []string{"ts"}})
	spells = append(spells, types.Spell{Name: "ts", Targets: []string{"tsc"}, Language: "typescript"})

	got := symbolGaps(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells))
	require.Len(t, got, 1, "the built go index is no gap")
	assert.Equal(t, "web (typescript index has no indexer)", got[0].Describe())
}

// A knowledge.symbols entry is its project's whole index set, so the project's spells'
// languages are not reported as unindexed beside it.
func TestSymbolGapsLeaveAnOverriddenProjectToItsEntries(t *testing.T) {
	root := t.TempDir()
	writeSCIP(t, filepath.Join(root, "web", "index.scip"))
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{{Path: "web", Spell: "ts", Spells: []string{"ts"}}}}
	spells := []types.Spell{{Name: "ts", Targets: []string{"tsc"}, Language: "typescript"}}
	cfg := config.Config{Knowledge: config.Knowledge{Symbols: []config.SymbolIndex{{Project: "web", Index: "web/index.scip"}}}}
	assert.Empty(t, symbolGaps(t.Context(), ingest(cfg, root, filepath.Join(root, ".magus"), projects, spells)))
}

// The declared language reaches ingestion, so an indexer that reports none still yields
// labelled symbols. Without it `magus query language:buzz` is empty while
// `language:go` works, and the graph looks like it has no Buzz at all.
func TestLoadKnowledgeSymbolsCarriesDeclaredLanguage(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	writeSCIP(t, symbols.IndexPath(cacheDir, "web", "scip-buzz"))

	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{
		{Path: "web", Spell: "buzz", Spells: []string{"buzz"}},
	}}
	spells := []types.Spell{
		{Name: "buzz", Language: "buzz", SymbolFormat: "scip"},
	}
	got := loadKnowledgeSymbols(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells))

	require.Len(t, got["web"], 1)
	assert.Equal(t, "buzz", got["web"][0].Language,
		"writeSCIP's fixture sets no Document.Language, as an indexer may not")
}

func TestLoadKnowledgeSymbolsNoneCapable(t *testing.T) {
	root := t.TempDir()
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{{Path: "web", Spell: "ts", Spells: []string{"ts"}}}}
	spells := []types.Spell{{Name: "ts", Targets: []string{"tsc"}}} // no scip op
	got := loadKnowledgeSymbols(t.Context(), ingest(config.Config{}, root, filepath.Join(root, ".magus"), projects, spells))
	assert.Nil(t, got, "a project whose spell exposes no scip op is not ingested")
}

func TestLoadKnowledgeSymbolsSkipsCorrupt(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	idx := goIndexPath(cacheDir, "pkg/a")
	require.NoError(t, os.MkdirAll(filepath.Dir(idx), 0o755))
	require.NoError(t, os.WriteFile(idx, []byte("not a protobuf"), 0o644))

	projects, spells := goWorkspace("pkg/a")
	got := loadKnowledgeSymbols(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells))
	assert.Empty(t, got, "an undecodable index is skipped, not fatal")
}

func TestLoadKnowledgeSymbolsExplicitOverride(t *testing.T) {
	root := t.TempDir()
	// The override points at a tree path; the index lives there, not in the cache.
	writeSCIP(t, filepath.Join(root, "build/custom.scip"))
	cfg := config.Config{Knowledge: config.Knowledge{Symbols: []config.SymbolIndex{
		{Project: "pkg/a", Index: "build/custom.scip"},
	}}}
	got := loadKnowledgeSymbols(t.Context(), ingest(cfg, root, filepath.Join(root, ".magus"), types.ProjectsOutput{}, nil))

	require.Len(t, got["pkg/a"], 1, "an explicit override is read from its tree path")
	assert.Equal(t, "gomod example.com/a Foo#", got["pkg/a"][0].Key)
}

func TestSymbolIndexDeclarationsOverrideWinsOverDerived(t *testing.T) {
	root := t.TempDir()
	projects, spells := goWorkspace("pkg/a")
	cfg := config.Config{Knowledge: config.Knowledge{Symbols: []config.SymbolIndex{
		{Project: "pkg/a", Index: "build/custom.scip"},
	}}}
	decls := symbolIndexDeclarations(t.Context(), ingest(cfg, root, filepath.Join(root, ".magus"), projects, spells))

	require.Len(t, decls, 1, "one project yields one declaration, not two")
	assert.Equal(t, filepath.Join(root, "build/custom.scip"), decls[0].path, "the override path wins over the derived cache path")
}

func TestSymbolIndexDeclarationsDerivesCachePath(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	projects, spells := goWorkspace("pkg/a")
	decls := symbolIndexDeclarations(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells))

	require.Len(t, decls, 1)
	assert.Equal(t, goIndexPath(cacheDir, "pkg/a"), decls[0].path, "the derived index lives under the cache dir")
}

func TestSymbolIndexDeclarationsRejectsPathEscape(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{Knowledge: config.Knowledge{Symbols: []config.SymbolIndex{
		{Project: "pkg/a", Index: "../outside.scip"},
	}}}
	decls := symbolIndexDeclarations(t.Context(), ingest(cfg, root, filepath.Join(root, ".magus"), types.ProjectsOutput{}, nil))
	assert.Empty(t, decls, "an override path that escapes the workspace is rejected")
}

// registerIndexer registers a spell declaring a symbol indexer under op ("" for the
// default) for the test's life, and returns how ListSpells would describe it.
func registerIndexer(t *testing.T, name, language, op, bin string) types.Spell {
	t.Helper()
	sp := spellpkg.New(name, spellpkg.WithLanguage(language),
		spellpkg.WithSymbolIndexer(&spellpkg.SymbolIndexer{Format: spellpkg.SymbolFormatSCIP, Op: op, Command: spellpkg.Command{Bin: bin}}))
	project.DefaultSpellRegistry().RegisterSpell(sp)
	t.Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell(name) })
	return types.Spell{Name: name, Language: language, SymbolFormat: "scip"}
}

// optIn is a workspace config that runs the external SCIP indexers of the spells named.
func optIn(names ...string) config.Config {
	return config.Config{Spells: config.SpellsConfig{SymbolIndexers: names}}
}

// Ingestion reads the index the run writes: the op the spell declares, and the default
// for one that declares none, whatever the spell is called. A third-party indexer was
// read from scip-<name>.scip while its run wrote index.scip, so its symbols never arrived.
// Two spells under one op share its index, and the first bound names its language.
func TestSymbolIndexDeclarationsReadTheOpTheSpellDeclares(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	spells := []types.Spell{
		registerIndexer(t, "zzz-third-party", "kotlin", "", "scip-kotlin"),
		registerIndexer(t, "zzz-also-default", "java", "", "scip-java"),
		registerIndexer(t, "zzz-own-op", "buzz", "scip-own", "scip-own"),
	}
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{
		{Path: ".", Spells: []string{"zzz-third-party", "zzz-also-default", "zzz-own-op"}},
	}}

	decls := symbolIndexDeclarations(t.Context(), ingest(optIn("zzz-third-party", "zzz-also-default", "zzz-own-op"), root, cacheDir, projects, spells))

	assert.Equal(t, []resolvedSymbolIndex{
		{project: ".", op: "scip", bin: "scip-kotlin", path: symbols.IndexPath(cacheDir, ".", "scip"), language: "kotlin"},
		{project: ".", op: "scip-own", bin: "scip-own", path: symbols.IndexPath(cacheDir, ".", "scip-own"), language: "buzz"},
	}, decls)
}

// An index's verdict is keyed by its project and op, so two indexes of one project in one
// language keep their own; keying on the language gave both the verdict of whichever
// status came last. An override, whose index magus never builds, gets none.
func TestSymbolIndexDeclarationRecordsKeyVerdictsByOp(t *testing.T) {
	root := t.TempDir()
	spells := []types.Spell{
		registerIndexer(t, "zzz-go-a", "go", "", "scip-go"),
		registerIndexer(t, "zzz-go-b", "go", "scip-alt", "scip-alt"),
	}
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{{Path: ".", Spells: []string{"zzz-go-a", "zzz-go-b"}}}}
	freshness := map[indexRef]types.SymbolIndexStatus{
		{project: ".", op: "scip"}:     {Op: "scip", Language: "go", Freshness: types.SymbolIndexFresh},
		{project: ".", op: "scip-alt"}: {Op: "scip-alt", Language: "go", Freshness: types.SymbolIndexStale},
	}

	recs := symbolIndexDeclarationRecords(t.Context(), ingest(optIn("zzz-go-a", "zzz-go-b"), root, filepath.Join(root, ".magus"), projects, spells), freshness)

	require.Len(t, recs, 2)
	assert.Equal(t, []string{"scip", "scip-alt"}, []string{recs[0].Op, recs[1].Op})
	assert.Equal(t, []string{string(types.SymbolIndexFresh), string(types.SymbolIndexStale)}, []string{recs[0].Freshness, recs[1].Freshness})

	cfg := config.Config{Knowledge: config.Knowledge{Symbols: []config.SymbolIndex{{Project: ".", Index: "build/go.scip"}}}}
	recs = symbolIndexDeclarationRecords(t.Context(), ingest(cfg, root, filepath.Join(root, ".magus"), projects, spells), freshness)
	require.Len(t, recs, 1)
	assert.Empty(t, recs[0].Op)
	assert.Empty(t, recs[0].Freshness, "an override is judged by nothing magus built")
}

// A project's override entries are one per index, each in its own language: taking the
// project's for every entry labeled a Go and a Buzz index alike.
func TestSymbolIndexDeclarationsOverrideEntriesCarryTheirLanguage(t *testing.T) {
	root := t.TempDir()
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{{Path: "pkg/a", Spells: []string{"go"}}}}
	spells := []types.Spell{{Name: "go", Language: "go", SymbolFormat: "scip"}}
	cfg := config.Config{Knowledge: config.Knowledge{Symbols: []config.SymbolIndex{
		{Project: "pkg/a", Index: "build/go.scip"},
		{Project: "pkg/a", Index: "build/buzz.scip", Language: "buzz"},
	}}}

	decls := symbolIndexDeclarations(t.Context(), ingest(cfg, root, filepath.Join(root, ".magus"), projects, spells))

	require.Len(t, decls, 2)
	assert.Equal(t, []string{"go", "buzz"}, []string{decls[0].language, decls[1].language})
}

// The time a project's index was written is read from the indexes it declares and nothing
// else: an index an unbound spell left in the same cache dir is not one that covers it.
func TestSymbolIndexTimesReadsOnlyDeclaredIndexes(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	dir := "pkg/a"
	projects, spells := goWorkspace("pkg/a")
	write := func(path string, at time.Time) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, nil, 0o644))
		require.NoError(t, os.Chtimes(path, at, at))
	}
	built := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	write(goIndexPath(cacheDir, dir), built)
	write(symbols.IndexPath(cacheDir, dir, "scip-unbound"), built.Add(-time.Hour))

	times := symbolIndexTimes(symbolIndexDeclarations(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells)))

	assert.Equal(t, map[string]time.Time{"pkg/a": built}, normalizeTimes(times))
}

func (s *magusSuite) TestAnExternalIndexerNotOptedInIsNotIngested() {
	t := s.T()
	root := t.TempDir()
	spells := []types.Spell{registerIndexer(t, "zzz-ts", "typescript", "", "scip-typescript")}
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{{Path: ".", Spells: []string{"zzz-ts"}}}}

	s.Empty(symbolIndexDeclarations(t.Context(), ingest(config.Config{}, root, filepath.Join(root, ".magus"), projects, spells)))
	s.Len(symbolIndexDeclarations(t.Context(), ingest(optIn("zzz-ts"), root, filepath.Join(root, ".magus"), projects, spells)), 1)
}

func (s *magusSuite) TestAnExternalIndexerNotOptedInNamesTheSettingInItsGap() {
	t := s.T()
	root := t.TempDir()
	spells := []types.Spell{registerIndexer(t, "zzz-ts", "typescript", "", "scip-typescript")}
	projects := types.ProjectsOutput{Projects: []types.ProjectEntry{{Path: ".", Spells: []string{"zzz-ts"}}}}

	gaps := symbolGaps(t.Context(), ingest(config.Config{}, root, filepath.Join(root, ".magus"), projects, spells))

	s.Require().Len(gaps, 1)
	s.True(gaps[0].Unindexable)
	s.Equal("no symbol index for typescript: scip-typescript is an external SCIP indexer and runs only when opted in; add zzz-ts to spells.symbol_indexers in magus.yaml", gaps[0].Detail)
}

func normalizeTimes(in map[string]time.Time) map[string]time.Time {
	out := make(map[string]time.Time, len(in))
	for k, v := range in {
		out[k] = v.UTC()
	}
	return out
}

func writeCommit(t *testing.T, repo *testkit.Repo, file, content string) {
	t.Helper()
	repo.Commit("c", map[string]string{file: content})
}

// TestLoadKnowledgeVCSHistory drives the whole opt-in path against a real repo (routed
// through the VCS abstraction): per-file commit counts, most-recent-commit, and, locking
// in the core.quotePath fix, a non-ASCII filename that must come through raw to match.
func TestLoadKnowledgeVCSHistory(t *testing.T) {
	repo := testkit.NewRepository(t, nil)
	root := repo.Root()
	writeCommit(t, repo, "a.buzz", "one\n")  // a: commit 1
	writeCommit(t, repo, "b.buzz", "one\n")  // b: commit 1
	writeCommit(t, repo, "a.buzz", "two\n")  // a: commit 2 (most recent for a)
	writeCommit(t, repo, "café.buzz", "u\n") // non-ASCII path

	cfg := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}}}
	entries, _ := loadKnowledgeVCS(context.Background(), cfg, root, slog.Default())
	require.NotEmpty(t, entries)

	byPath := map[string]int{}
	last := map[string]string{}
	for _, e := range entries {
		byPath[e.Path] = e.Commits
		last[e.Path] = e.LastCommit
		assert.NotEmpty(t, e.LastCommit, "every entry has a last commit")
		assert.False(t, e.LastModified.IsZero(), "every entry has an author time")
		assert.Equal(t, "magus test", e.LastAuthor, "the last commit's author is captured (user.name)")
	}
	assert.Equal(t, 2, byPath["a.buzz"], "a.buzz was touched by two commits")
	assert.Equal(t, 1, byPath["b.buzz"], "b.buzz was touched by one commit")
	assert.Contains(t, byPath, "café.buzz", "non-ASCII path comes through raw (quotePath=false), not git-quoted")

	// a.buzz's recorded last commit is the most recent one (HEAD), abbreviated.
	head := repo.Head()
	assert.True(t, strings.HasPrefix(head, last["café.buzz"]), "last commit is an abbreviation of HEAD")
}

func TestLoadKnowledgeVCSDisabledAndNonGit(t *testing.T) {
	// Disabled: no scan, nil result, even in a git repo.
	repo := testkit.NewRepository(t, nil)
	writeCommit(t, repo, "a.buzz", "x\n")
	entries, couplings := loadKnowledgeVCS(context.Background(), config.Config{}, repo.Root(), slog.Default())
	assert.Nil(t, entries)
	assert.Nil(t, couplings)

	// Enabled but not a git repo: best-effort nil, no error.
	enabled := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}}}
	entries, couplings = loadKnowledgeVCS(context.Background(), enabled, t.TempDir(), slog.Default())
	assert.Nil(t, entries)
	assert.Nil(t, couplings)
}

// TestBuildKnowledgeGraphChurnIsStableAcrossBuilds pins the property that makes caching the
// scan safe: a cache HIT and a cache MISS must be indistinguishable downstream.
//
// The first build walks history, the second reads the cached scan, and the graph they
// publish has to be identical. When the cache sat on the @vcs shard instead of on the scan,
// it was not: the second build handed the two derived consumers an empty history, so every
// directory published dir_commits 0 and no prose was measured, while the reused shard kept
// the graph looking complete. That is why this asserts the second build AGREES with the
// first rather than merely asserting the first is right.
func TestBuildKnowledgeGraphChurnIsStableAcrossBuilds(t *testing.T) {
	ctx := context.Background()
	repo := testkit.NewRepository(t, nil)
	root := repo.Root()
	repo.Magusfile("import \"magus\";\n\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n")
	writeCommit(t, repo, "pkg/a.buzz", "export fun a(args: [str]) > void {}\n")
	writeCommit(t, repo, "pkg/a.buzz", "export fun a(args: [str]) > void { }\n")

	ws, err := Inspect(ctx, root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	cfg := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}}}

	churn := func() map[string]string {
		g, err := buildKnowledgeGraph(ctx, ws, root, cfg, false, slog.Default())
		require.NoError(t, err)
		got := map[string]string{}
		for _, n := range g.Output().Nodes {
			if v, ok := n.Attrs["dir_commits"]; ok {
				got[n.ID] = v
			}
		}
		return got
	}

	first := churn()
	require.NotEmpty(t, first, "the fixture has a committed subdirectory, so some dir reports churn")
	assert.Contains(t, slices.Collect(maps.Values(first)), "2", "pkg/ holds a file with two commits")
	assert.Equal(t, first, churn(), "a cached scan must publish what the walk published")

	// And the second build really did take the cached path, rather than agreeing by walking
	// twice: otherwise this test would still pass with the cache silently broken.
	assert.FileExists(t, filepath.Join(root, ".magus", "knowledge", "inputs", "vcs.json"))
}

// TestLoadKnowledgeVCSCached covers the three ways the cache must yield to the walk. Each
// one is a case where serving what is on disk would publish a history that is not the
// workspace's, and the cost of being wrong (a graph that disagrees with itself) is far
// higher than the 0.41s walk it saves.
func TestLoadKnowledgeVCSCached(t *testing.T) {
	ctx := context.Background()
	repo := testkit.NewRepository(t, nil)
	root := repo.Root()
	// The cache dir sits OUTSIDE the fixture repo: this test commits between calls, and a
	// cache written under root would be swept into the very history it is caching.
	cacheDir := t.TempDir()
	writeCommit(t, repo, "a.buzz", "x\n")
	cfg := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}}}
	path := filepath.Join(cacheDir, "knowledge", "inputs", "vcs.json")

	first, firstCouplings := loadKnowledgeVCSCached(ctx, cfg, root, cacheDir, false, slog.Default())
	require.NotEmpty(t, first)
	require.FileExists(t, path)
	hit, hitCouplings := loadKnowledgeVCSCached(ctx, cfg, root, cacheDir, false, slog.Default())
	assert.Equal(t, first, hit, "a hit returns the scan verbatim")
	assert.Equal(t, firstCouplings, hitCouplings, "a hit returns the couplings verbatim")

	// A new commit is new history, so the key moves and the walk re-runs.
	writeCommit(t, repo, "b.buzz", "y\n")
	moved, _ := loadKnowledgeVCSCached(ctx, cfg, root, cacheDir, false, slog.Default())
	assert.NotEqual(t, first, moved, "a moved HEAD is a different history")
	assert.Len(t, moved, 2)

	// A widened window is a different history too, even where the result would coincide.
	widened := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true, MaxCommits: 1}}}
	narrowed, _ := loadKnowledgeVCSCached(ctx, widened, root, cacheDir, false, slog.Default())
	assert.Len(t, narrowed, 1, "a narrowed window re-walks")

	// Garbage on disk degrades to a walk rather than to an empty history. Reading a
	// corrupt file as "no commits" would be the same silent-zero failure in a new place.
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o644))
	recovered, _ := loadKnowledgeVCSCached(ctx, cfg, root, cacheDir, false, slog.Default())
	assert.Equal(t, moved, recovered, "a corrupt cache is not an answer")

	// --refresh distrusts the cache even on a matching key, and repairs it on the way out,
	// so the distrust costs one walk rather than every walk.
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o644))
	refreshed, _ := loadKnowledgeVCSCached(ctx, cfg, root, cacheDir, true, slog.Default())
	assert.Equal(t, moved, refreshed)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "not json", "a refresh rewrites the cache it bypassed")
}

// TestLoadKnowledgeVCSCachedWritesNothingWhenReadOnly: an immutable cache means the run may
// read what is there but must not leave anything behind, and a workspace with no resolvable
// history must not persist "no history" as a fact about it.
func TestLoadKnowledgeVCSCachedWritesNothingWhenReadOnly(t *testing.T) {
	ctx := context.Background()
	repo := testkit.NewRepository(t, nil)
	root := repo.Root()
	cacheDir := t.TempDir()
	writeCommit(t, repo, "a.buzz", "x\n")
	path := filepath.Join(cacheDir, "knowledge", "inputs", "vcs.json")

	no := false
	ro := config.Config{
		Cache:     config.Cache{Write: config.CacheWrite{Enabled: &no}},
		Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}},
	}
	entries, _ := loadKnowledgeVCSCached(ctx, ro, root, cacheDir, false, slog.Default())
	require.NotEmpty(t, entries)
	assert.NoFileExists(t, path, "a read-only cache is never written")

	// Not a git repo: nothing to key on, so nothing is cached.
	bare, bareCache := t.TempDir(), t.TempDir()
	rw := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}}}
	entries, couplings := loadKnowledgeVCSCached(ctx, rw, bare, bareCache, false, slog.Default())
	assert.Nil(t, entries)
	assert.Nil(t, couplings)
	assert.NoFileExists(t, filepath.Join(bareCache, "knowledge", "inputs", "vcs.json"))
}

// TestLoadKnowledgeVCSNestedWorkspace confirms the prefix strip: when the workspace root
// is a subdir of the git root, ChangesByCommit's VCS-root-relative paths are re-rooted to
// workspace-relative so they line up with file-node Sources.
func TestLoadKnowledgeVCSNestedWorkspace(t *testing.T) {
	repo := testkit.NewRepository(t, nil)
	writeCommit(t, repo, "other.buzz", "root\n") // outside the sub-workspace
	sub := repo.Path("sub", "proj")
	writeCommit(t, repo, "sub/proj/app.buzz", "nested\n")

	cfg := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}}}
	entries, _ := loadKnowledgeVCS(context.Background(), cfg, sub, slog.Default())
	require.NotEmpty(t, entries)

	paths := map[string]bool{}
	for _, e := range entries {
		paths[e.Path] = true
	}
	assert.True(t, paths["app.buzz"], "sub/proj/app.buzz is re-rooted to app.buzz")
	assert.False(t, paths["sub/proj/app.buzz"], "the vcs-root prefix is stripped")
	assert.False(t, paths["other.buzz"], "files outside the workspace subtree are excluded")
}

// TestShortRevision covers both branches: a revision longer than the 12-hex-digit
// convention is truncated, and one already at or under that length passes through
// unchanged rather than being padded or otherwise altered.
func TestShortRevision(t *testing.T) {
	cases := []struct {
		name string
		id   string
		want string
	}{
		{"full 40-char sha1 truncates to 12", "a62ac9b158086b887f03c6f8f9c6545bd9eb1614", "a62ac9b15808"},
		{"already-short id passes through unchanged", "abc123", "abc123"},
		{"exactly 12 chars passes through unchanged", "abc123def456", "abc123def456"},
		{"empty id passes through unchanged", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, ShortRevision(c.id))
		})
	}
}

// TestSymbolOccurrencesReportsACorruptIndexAsAGap is the completeness half of the
// occurrence read. An index that exists but will not decode contributes no sites, and
// dropping it quietly would present a short list under a verdict saying magus searched
// everywhere: the exact failure a rewrite driven off that list cannot survive.
//
// Note what this does NOT change: TestSymbolGapsTreatsCorruptIndexAsPresent still pins the
// probe's Stat-only behavior. The trade recorded there is about not paying a full decode on
// every empty query; this path has already decoded, so recording the failure here costs
// nothing the probe was protecting.
func TestSymbolOccurrencesReportsACorruptIndexAsAGap(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	path := goIndexPath(cacheDir, "pkg/a")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("not a protobuf"), 0o644))

	projects, spells := goWorkspace("pkg/a")
	foo := "gomod example.com/a Foo#"
	got := symbolsOccurrences(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells), []string{foo})[foo]

	assert.Empty(t, got.Files, "a corrupt index yields no sites")
	require.Len(t, got.Unreadable, 1, "and the hole must be recorded, not swallowed")
	assert.Equal(t, "pkg/a", got.Unreadable[0].Project.Path)
	assert.Equal(t, "does not decode", got.Unreadable[0].Detail)
}

// TestSymbolOccurrencesLeavesAnUnbuiltIndexToTheProbe keeps the two reports from
// double-counting. A never-built index is the constant case, and SymbolGaps already names
// it from its own Stat; reporting it here as well would show the same project twice in one
// verdict.
func TestSymbolOccurrencesLeavesAnUnbuiltIndexToTheProbe(t *testing.T) {
	root := t.TempDir()
	projects, spells := goWorkspace("pkg/a") // no index written
	foo := "gomod example.com/a Foo#"
	got := symbolsOccurrences(t.Context(), ingest(config.Config{}, root, filepath.Join(root, ".magus"), projects, spells), []string{foo})[foo]

	assert.Empty(t, got.Files)
	assert.Empty(t, got.Unreadable, "not-built belongs to SymbolGaps, which reports it already")
}

// TestSymbolOccurrencesReadsAGoodIndex is the contrast that keeps the two tests above
// honest: a decodable index reports its sites and no gap at all.
func TestSymbolOccurrencesReadsAGoodIndex(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	// The source tree is created BEFORE the index: IndexPath resolves symlinks, and on a
	// platform where the temp root is one (macOS /var -> /private/var) a project dir that
	// springs into existence between two IndexPath calls hashes to two different locations,
	// so the read would look for the index somewhere it was never written.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "pkg/a/pkg/a"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "pkg/a/pkg/a/a.go"), []byte("Foo\n"), 0o644))
	writeSCIP(t, goIndexPath(cacheDir, "pkg/a"))

	projects, spells := goWorkspace("pkg/a")
	foo := "gomod example.com/a Foo#"
	got := symbolsOccurrences(t.Context(), ingest(config.Config{}, root, cacheDir, projects, spells), []string{foo})[foo]

	assert.Empty(t, got.Unreadable)
	require.Len(t, got.Files, 1)
	require.Len(t, got.Files[0].Occurrences, 1)
	assert.Equal(t, types.SymbolOccurrenceVerified, got.Files[0].Occurrences[0].Status,
		"the range holds Foo, so the site is editable")
}

func (s *magusSuite) TestAPlatformTwinReadsItsBaseKeysOccurrences() {
	root := s.T().TempDir()
	cacheDir := filepath.Join(root, ".magus")
	s.Require().NoError(os.MkdirAll(filepath.Join(root, "pkg/a/pkg/a"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(root, "pkg/a/pkg/a/a.go"), []byte("Foo\n"), 0o644))
	writeSCIP(s.T(), goIndexPath(cacheDir, "pkg/a"))

	projects, spells := goWorkspace("pkg/a")
	foo, twin := "gomod example.com/a Foo#", "gomod example.com/a@pkg/a/pkg/a/a_linux.go Foo#"
	got := symbolsOccurrences(s.T().Context(), ingest(config.Config{}, root, cacheDir, projects, spells), []string{twin, foo})

	s.Require().Len(got[twin].Files, 1, "never silently empty: the twin shares Foo's sites")
	s.Equal(got[foo], got[twin])
	s.Len(got, 2, "one read per key asked")
}

// TestVCSHistoryFormatKeysTheCache: a shape change is invisible to the rest of the key
// (the same HEAD and window hash the same), so without the format version an old file would
// match, decode with the renamed field absent, and hand every consumer a zero timestamp.
// That is the exact silent-zero failure this cache was rebuilt to eliminate, arriving
// through the cache's own front door.
func TestVCSHistoryFormatKeysTheCache(t *testing.T) {
	ctx := context.Background()
	repo := testkit.NewRepository(t, nil)
	root, cacheDir := repo.Root(), t.TempDir()
	writeCommit(t, repo, "a.buzz", "x\n")
	cfg := config.Config{Knowledge: config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}}}
	path := filepath.Join(cacheDir, "knowledge", "inputs", "vcs.json")

	want, _ := loadKnowledgeVCSCached(ctx, cfg, root, cacheDir, false, slog.Default())
	require.NotEmpty(t, want)
	require.False(t, want[0].LastModified.IsZero())

	// A file in the PREVIOUS shape, written under the previous format's key.
	prev := sha256.New()
	fmt.Fprintf(prev, "f%s\x00%s\x00%d\x00", "magus.vcs-history/v1alpha0", repo.Head(), vcsDefaultMaxCommits)
	stale := fmt.Sprintf(`{"fingerprint":%q,"entries":[{"path":"a.buzz","last_unix":1700000000}]}`,
		hex.EncodeToString(prev.Sum(nil)))
	require.NoError(t, os.WriteFile(path, []byte(stale), 0o644))

	got, _ := loadKnowledgeVCSCached(ctx, cfg, root, cacheDir, false, slog.Default())
	assert.Equal(t, want, got, "a file in the old shape must miss, not decode as zeros")
}

// unreachableRegistry is a host nothing listens on, so a fetch fails at connect. Port 1 is
// reserved and never bound; the .invalid TLD would resolve differently per resolver.
const unreachableRegistry = "127.0.0.1:1"

// TestPublishedShardsTreatEveryFailureAsAMiss is the constraint that keeps a registry out
// of a command's exit code: a workspace that names a published graph must build exactly as
// it would have if the registry were never mentioned.
func TestPublishedShardsTreatEveryFailureAsAMiss(t *testing.T) {
	ref := oci.Reference{Registry: unreachableRegistry, Repository: "team/graph", Tag: "latest"}
	p := graph.PublishedShards(&oci.Client{HTTP: &http.Client{Timeout: time.Second}}, ref, "application/vnd.magus.test.v1+json", slog.New(slog.DiscardHandler))

	rc, err := p.GetShard(t.Context(), "fp-anything")
	assert.Nil(t, rc)
	assert.ErrorIs(t, err, knowledge.ErrShardMiss)

	// The artifact is opened once, so a second ask still reports a miss rather than
	// paying the connect timeout again.
	_, err = p.GetShard(t.Context(), "fp-other")
	assert.ErrorIs(t, err, knowledge.ErrShardMiss)
}

// TestPublishedShardsRefuseToWrite pins the honest half of the read-only adapter: a
// registry has no per-blob append, so reporting a successful write would be a lie.
func TestPublishedShardsRefuseToWrite(t *testing.T) {
	p := graph.PublishedShards(&oci.Client{}, oci.Reference{Registry: unreachableRegistry, Repository: "team/graph", Tag: "latest"}, "", slog.New(slog.DiscardHandler))
	err := p.PutShard(t.Context(), "fp-anything", bytes.NewReader([]byte("{}")))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "graph push")
}

// fixedShards answers from a fixed map, for the chain's ordering properties.
type fixedShards struct {
	blobs map[string]string
	puts  map[string]string
}

func (s fixedShards) GetShard(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := s.blobs[key]
	if !ok {
		return nil, knowledge.ErrShardMiss
	}
	return io.NopCloser(strings.NewReader(b)), nil
}

func (s fixedShards) PutShard(_ context.Context, key string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.puts[key] = string(b)
	return nil
}

func TestShardChainReadsInOrderAndWritesToTheFirst(t *testing.T) {
	first := fixedShards{blobs: map[string]string{"shared": "from-cache"}, puts: map[string]string{}}
	second := fixedShards{blobs: map[string]string{"shared": "from-registry", "only-published": "published"}, puts: map[string]string{}}
	chain := shardChain{first, second}

	assert.Equal(t, "from-cache", readShard(t, chain, "shared"), "the first backing wins a key both hold")
	assert.Equal(t, "published", readShard(t, chain, "only-published"), "a miss falls through to the next backing")

	_, err := chain.GetShard(t.Context(), "nowhere")
	assert.ErrorIs(t, err, knowledge.ErrShardMiss)

	require.NoError(t, chain.PutShard(t.Context(), "new", strings.NewReader("body")))
	assert.Equal(t, map[string]string{"new": "body"}, first.puts)
	assert.Empty(t, second.puts, "a published artifact is republished whole, never one shard at a time")
}

func readShard(t *testing.T, s knowledge.RemoteShards, key string) string {
	t.Helper()
	rc, err := s.GetShard(t.Context(), key)
	require.NoError(t, err)
	defer rc.Close()
	b, err := io.ReadAll(rc)
	require.NoError(t, err)
	return string(b)
}

// extractDepsFixture writes one of internal/deps's txtar fixtures into dir.
func extractDepsFixture(t *testing.T, name, dir string) {
	t.Helper()
	archive, err := txtar.ParseFile(filepath.Join("internal", "deps", "testdata", name))
	require.NoError(t, err)
	for _, f := range archive.Files {
		path := filepath.Join(dir, f.Name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, f.Data, 0o644))
	}
}

// TestLoadKnowledgePackagesReadsEveryEcosystem pins the table-driven load: each
// project's manifest is read with the lockfile resolved for it, joined from the
// workspace root, and a project whose manifests need a lock they did not get is named
// once in the log rather than once per manifest.
func TestLoadKnowledgePackagesReadsEveryEcosystem(t *testing.T) {
	root := t.TempDir()
	extractDepsFixture(t, "npm/pnpm.txtar", filepath.Join(root, "web"))
	extractDepsFixture(t, "python/uv.txtar", filepath.Join(root, "py"))
	extractDepsFixture(t, "cargo/cargo.txtar", filepath.Join(root, "rs"))
	bun := filepath.Join(root, "bun")
	require.NoError(t, os.MkdirAll(bun, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bun, "package.json"), []byte(`{"dependencies": {"left-pad": "^1.3.0"}}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(bun, "bun.lockb"), []byte("\x00bun"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(bun, "pyproject.toml"), []byte("[project]\ndependencies = [\"requests\"]\n"), 0o644))

	projects := types.ProjectsOutput{Workspace: root, Projects: []types.ProjectEntry{
		{Path: "web", Dir: filepath.Join(root, "web"), Manifests: []string{"package.json"}, Lockfiles: []string{"web/pnpm-lock.yaml"}},
		{Path: "py", Dir: filepath.Join(root, "py"), Manifests: []string{"pyproject.toml"}, Lockfiles: []string{"py/uv.lock"}},
		{Path: "rs", Dir: filepath.Join(root, "rs"), Manifests: []string{"Cargo.toml"}, Lockfiles: []string{"rs/Cargo.lock"}},
		{Path: "bun", Dir: bun, Manifests: []string{"package.json", "pyproject.toml"}, Lockfiles: []string{"bun/bun.lockb"}},
	}}
	var buf bytes.Buffer
	got := graph.LoadPackages(t.Context(), projects, slog.New(slog.NewTextHandler(&buf, nil)))

	pkg := func(manager, name, version string) types.KnowledgePackage {
		return types.KnowledgePackage{Manager: manager, Name: name, Version: version}
	}
	serde := pkg("cargo", "serde", "1.0.217")
	serde.Replaced = true
	assert.Equal(t, map[string][]types.KnowledgePackage{
		"web": {
			pkg("npm", "@connectrpc/connect", "2.1.2"),
			pkg("npm", "d3-drag", "3.0.0"),
			pkg("npm", "highlight.js", "11.11.1"),
			pkg("npm", "typescript", "5.8.3"),
		},
		"py": {
			pkg("python", "pydantic-core", "2.27.1"),
			pkg("python", "pytest", "8.3.4"),
			pkg("python", "pyyaml", "6.0.2"),
			pkg("python", "requests", "2.32.3"),
			pkg("python", "ruff", "0.8.4"),
		},
		"rs": {
			pkg("cargo", "cc", "1.2.5"),
			pkg("cargo", "rand", "0.8.5"),
			pkg("cargo", "rand", "0.9.0"),
			pkg("cargo", "regex", "1.11.1"),
			serde,
			pkg("cargo", "tempfile", "3.14.0"),
			pkg("cargo", "winapi", "0.3.9"),
		},
	}, got, "the bun project contributes nothing and no key")

	logged := buf.String()
	assert.Equal(t, 1, strings.Count(logged, `msg="a manifest yielded no package versions"`), logged)
	assert.Contains(t, logged, "project=bun")
	assert.Contains(t, logged, "package.json read, no lockfile it understands (pnpm-lock.yaml, package-lock.json, npm-shrinkwrap.json, yarn.lock); no npm nodes for bun")
	assert.Contains(t, logged, "pyproject.toml read, no lockfile it understands (uv.lock, poetry.lock, pdm.lock, Pipfile.lock); no python nodes for bun")
}

// TestKnowledgeStampsInvalidateExactlyTheirClasses pins the contract the stored-graph read
// rests on: each kind of input change moves the stamp of every class that reads it, and
// of no other. A class that missed a move would be served stale from the store.
func TestKnowledgeStampsInvalidateExactlyTheirClasses(t *testing.T) {
	// The session class reads the per-repository state directory; a store other tests in
	// this process wrote would move it under the assertions below.
	testkit.Isolate(t)
	ctx := context.Background()
	repo := testkit.NewRepository(t, nil)
	root := repo.Root()
	cacheDir := filepath.Join(t.TempDir(), "cache")
	// Every write is backdated past the racy window, so a stamp computed a moment later
	// does not change merely because a file aged out of it between two computations.
	settled := time.Now().Add(-time.Hour)
	write := func(path, body string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
		settled = settled.Add(time.Second)
		require.NoError(t, os.Chtimes(path, settled, settled))
	}
	write(filepath.Join(root, "pkg", "a", "a.go"), "package a\n")
	repo.Git("add", "-A")
	repo.Git("commit", "-q", "-m", "c")
	// git init wrote this ignore source, which the domain stamp folds, at the real time.
	exclude := filepath.Join(root, ".git", "info", "exclude")
	if _, err := os.Stat(exclude); err == nil {
		require.NoError(t, os.Chtimes(exclude, settled, settled))
	}

	projects, spells := goWorkspace("pkg/a")
	cfg := config.Config{
		HistoryPath: filepath.Join(t.TempDir(), "history.json"),
		Knowledge:   config.Knowledge{VCS: config.KnowledgeVCSConfig{Enabled: true}},
	}
	store := knowledge.NewStore(cacheDir, true, 0, nil, nil)
	targetPolicies := types.TargetPolicyIndex{Projects: []string{"pkg/a"}}
	stamps := func() knowledge.Stamps {
		src := knowledgeSources{
			cfg: cfg, root: root, cacheDir: cacheDir, spells: spells, projects: projects, targetPolicies: targetPolicies,
			tree: knowledge.WalkTree(root), log: slog.New(slog.DiscardHandler),
		}
		return knowledgeStamps(ctx, src, store, knowledge.AllClasses)
	}
	first := stamps()
	for _, c := range knowledge.AllClasses {
		require.NotEmptyf(t, first[c], "class %s has a stamp", c)
	}
	require.Equal(t, first, stamps(), "unchanged inputs stamp alike")

	tree := []knowledge.ShardClass{knowledge.ClassDomain, knowledge.ClassSymbols, knowledge.ClassSession}
	for _, step := range []struct {
		name   string
		change func()
		moved  []knowledge.ShardClass
	}{
		{"a source edit", func() { write(filepath.Join(root, "pkg", "a", "a.go"), "package a // edited\n") }, tree},
		{"a new file", func() { write(filepath.Join(root, "pkg", "a", "b.go"), "package a\n") }, tree},
		{"a HEAD move", func() {
			repo.Git("add", "-A")
			repo.Git("commit", "-q", "-m", "c2")
		}, tree},
		{"an untracked file", func() { write(filepath.Join(root, "pkg", "a", "c.go"), "package a\n") }, tree},
		// Staging changes no walked file: only the tracked set the domain stamp folds sees it.
		{"a staged file", func() { repo.Git("add", "pkg/a/c.go") },
			[]knowledge.ShardClass{knowledge.ClassDomain, knowledge.ClassSession}},
		{"an unstaged file", func() { repo.Git("rm", "-q", "--cached", "pkg/a/c.go") },
			[]knowledge.ShardClass{knowledge.ClassDomain, knowledge.ClassSession}},
		{"a new SCIP index", func() {
			path := goIndexPath(cacheDir, "pkg/a")
			writeSCIP(t, path)
			settled = settled.Add(time.Second)
			require.NoError(t, os.Chtimes(path, settled, settled))
		}, []knowledge.ShardClass{knowledge.ClassSymbols, knowledge.ClassCoverage, knowledge.ClassSession}},
		{"a run record", func() { write(knowledge.RuntimeRecordsPath(cacheDir), "[]") },
			[]knowledge.ShardClass{knowledge.ClassRuntime}},
		{"a timing sample", func() { write(cfg.HistoryPath, "{}") },
			[]knowledge.ShardClass{knowledge.ClassRuntime}},
		{"a coverage profile", func() { write(filepath.Join(root, ".magus", "coverage.out"), "mode: set\n") },
			[]knowledge.ShardClass{knowledge.ClassCoverage, knowledge.ClassSession}},
		// The graph and projects carry no target policy: a needs_approval flip changing no
		// tree byte moves the domain stamp through the record alone.
		{"a needs_approval declaration", func() {
			targetPolicies.Targets = []types.TargetPolicy{{TargetRef: types.TargetRef{Project: "pkg/a", Target: "bench"}, NeedsApproval: true, Reason: "spends"}}
		}, []knowledge.ShardClass{knowledge.ClassDomain, knowledge.ClassSession}},
		// No walk sees .git, but the tree scans drop what its rules ignore.
		{"an ignore rule outside the tree", func() { write(filepath.Join(root, ".git", "info", "exclude"), "docs/\n") },
			[]knowledge.ShardClass{knowledge.ClassDomain, knowledge.ClassSession}},
	} {
		before := stamps()
		step.change()
		after := stamps()
		var moved []knowledge.ShardClass
		for _, c := range knowledge.AllClasses {
			if before[c] != after[c] {
				moved = append(moved, c)
			}
		}
		assert.ElementsMatchf(t, step.moved, moved, "%s moved the wrong classes", step.name)
	}
}

// A domain rebuild reads no SCIP index, however many are declared; only a symbol class
// rebuild does.
func TestGatherKnowledgeInputsReadsSymbolsOnlyForTheirClasses(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	writeSCIP(t, goIndexPath(cacheDir, "pkg/a"))
	projects, spells := goWorkspace("pkg/a")
	src := knowledgeSources{cfg: config.Config{}, root: root, cacheDir: cacheDir, spells: spells, projects: projects,
		tree: knowledge.WalkTree(root), log: slog.New(slog.DiscardHandler)}

	domain := gatherKnowledgeInputs(ctx, src, false, knowledge.DefaultClasses)
	assert.Nil(t, domain.Symbols)
	assert.NoDirExists(t, filepath.Join(knowledge.StoreDir(cacheDir), "inputs", "scip"), "nothing parsed, so nothing cached")

	lazy := gatherKnowledgeInputs(ctx, src, false, []knowledge.ShardClass{knowledge.ClassSymbols})
	assert.Contains(t, lazy.Symbols, "pkg/a")
}

// TestParseSymbolIndexCachedReparsesOnlyAMovedIndex: the parse is reused while the index
// file's identity holds, and redone the moment it moves.
func TestParseSymbolIndexCachedReparsesOnlyAMovedIndex(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cacheDir := filepath.Join(root, ".magus")
	index := goIndexPath(cacheDir, "pkg/a")
	writeSCIP(t, index)
	settled := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(index, settled, settled))
	projects, spells := goWorkspace("pkg/a")
	in := ingest(config.Config{}, root, cacheDir, projects, spells)
	decl := symbolIndexDeclarations(ctx, in)[0]

	first, err := parseSymbolIndexCached(ctx, in, decl)
	require.NoError(t, err)
	require.NotEmpty(t, first)

	// Same size and mtime, different bytes: only a reparse could notice, so a match proves
	// the parse came from the cache.
	good, err := os.ReadFile(index)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(index, bytes.Repeat([]byte{0xff}, len(good)), 0o644))
	require.NoError(t, os.Chtimes(index, settled, settled))
	cached, err := parseSymbolIndexCached(ctx, in, decl)
	require.NoError(t, err)
	assert.Equal(t, first, cached)

	moved := settled.Add(time.Minute)
	require.NoError(t, os.Chtimes(index, moved, moved))
	_, err = parseSymbolIndexCached(ctx, in, decl)
	var decodeErr symbolDecodeError
	assert.ErrorAs(t, err, &decodeErr, "a moved index is parsed again, and this one no longer decodes")
}

// indexedWorkspace is a one-project workspace whose SCIP index is declared in config, so
// its symbols are ingested without a symbol-capable spell bound.
func indexedWorkspace(t *testing.T) (string, types.WorkspaceRepository, config.Config) { //nolint:ireturn // the workspace backing is chosen at runtime
	t.Helper()
	w := testkit.NewWorkspace(t)
	w.Magusfile("import \"magus\";\n\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n")
	root := w.Root()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "pkg", "a"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "pkg", "a", "a.go"), []byte("package a\n\ntype Foo struct{}\n"), 0o644))
	writeSCIP(t, filepath.Join(root, "idx", "index.scip"))
	ws, err := Inspect(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	cfg := config.Config{Knowledge: config.Knowledge{Symbols: []config.SymbolIndex{{Project: ".", Index: "idx/index.scip"}}}}
	return root, ws, cfg
}

// The session store grows with every agent event while anyone works. A symbol read does
// not rebuild @session, so an append costs it nothing: the store is not re-stamped, and
// nothing is reassembled or rewritten.
func TestSymbolReadIgnoresSessionStoreAppends(t *testing.T) {
	ctx := context.Background()
	root, ws, cfg := indexedWorkspace(t)
	log := slog.New(slog.DiscardHandler)
	dir, err := sessions.Dir(root)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	events := filepath.Join(dir, "s1.jsonl")
	require.NoError(t, os.WriteFile(events, []byte("{}\n"), 0o644))
	read := func() {
		t.Helper()
		g, err := buildKnowledgeGraph(ctx, ws, root, cfg, false, log)
		require.NoError(t, err)
		require.NoError(t, mergeWorkspaceSymbols(ctx, ws, root, cfg, g, log))
	}
	manifest := filepath.Join(root, ".magus", "knowledge", "manifest.json")
	read()
	before, err := os.ReadFile(manifest)
	require.NoError(t, err)

	f, err := os.OpenFile(events, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("{}\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	read()

	after, err := os.ReadFile(manifest)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "an append to the session store reassembled nothing")
}

// QueryKnowledgeGraph is a faster route to the answer the CLI's symbol query used to give,
// and nothing else: it must equal building the graph, merging every symbol shard and
// querying, byte for byte.
func TestQueryKnowledgeGraphEqualsTheMergedQuery(t *testing.T) {
	ctx := context.Background()
	root, ws, cfg := indexedWorkspace(t)
	log := slog.New(slog.DiscardHandler)

	for _, input := range []string{"Foo", "Foo kind=symbol", "kind=symbol", "kind=file", "absentname kind=symbol"} {
		g, err := buildKnowledgeGraph(ctx, ws, root, cfg, false, log)
		require.NoError(t, err)
		require.NoError(t, mergeWorkspaceSymbols(ctx, ws, root, cfg, g, log))
		require.True(t, g.HasSymbols(), "the fixture's index is ingested")
		merged, err := g.Query(input, 0)
		require.NoError(t, err)
		want, err := codecjson.Marshal(merged)
		require.NoError(t, err)

		out, ranked, err := queryKnowledgeGraph(ctx, ws, root, cfg, false, input, 0, log)
		require.NoError(t, err)
		got, err := codecjson.Marshal(out)
		require.NoError(t, err)
		assert.Equalf(t, string(want), string(got), "query %q", input)
		assert.Equal(t, g.NearestNode(input), ranked.NearestNode(input), "a near miss is found among the same nodes")
	}
}

// TestBuildKnowledgeGraphAnswersFromTheStore drives the read path end to end: a second
// build with nothing changed reads the store and agrees with the first, and an edit is
// seen by the next build rather than served stale.
func TestBuildKnowledgeGraphAnswersFromTheStore(t *testing.T) {
	ctx := context.Background()
	w := testkit.NewWorkspace(t)
	w.Magusfile("import \"magus\";\n\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n")
	root := w.Root()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "guide.md"), []byte("# Guide\n"), 0o644))
	ws, err := Inspect(ctx, root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	build := func() string {
		t.Helper()
		g, err := buildKnowledgeGraph(ctx, ws, root, config.Config{}, false, slog.New(slog.DiscardHandler))
		require.NoError(t, err)
		b, err := codecjson.Marshal(g.Output())
		require.NoError(t, err)
		return string(b)
	}
	manifest := filepath.Join(root, ".magus", "knowledge", "manifest.json")

	first := build()
	stat, err := os.Stat(manifest)
	require.NoError(t, err)
	assert.Equal(t, first, build(), "the stored graph is the built one")
	again, err := os.Stat(manifest)
	require.NoError(t, err)
	assert.Equal(t, stat.ModTime(), again.ModTime(), "a matching stamp writes nothing")

	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "setup.md"), []byte("# Setup\n"), 0o644))
	assert.Contains(t, build(), "doc:docs/setup.md", "a new doc reaches the next read")
}

// fastStampsOver computes the domain fast stamp of a tree with VCS history disabled, the
// configuration a fast read of a repository with no git would see.
func fastStampsOver(t *testing.T, root, cacheDir string, reads readlog.Reads, known bool) string {
	t.Helper()
	cfg := config.Config{}
	stamps := knowledgeFastStamps(t.Context(), cfg, root, cacheDir, knowledge.WalkTree(root), knowledge.DefaultClasses, reads, known)
	require.NotEmpty(t, stamps[knowledge.ClassDomain])
	return stamps[knowledge.ClassDomain]
}

// TestKnowledgeFastStampsFoldWhatTheEvaluationRead pins the contract that makes a
// fast-settled read exact: every input the last evaluation consulted beyond the tree
// moves the fast stamp, and nothing else does.
func TestKnowledgeFastStampsFoldWhatTheEvaluationRead(t *testing.T) {
	// No VCS: the stamp's VCS inputs are pinned by TestKnowledgeStampsInvalidateExactlyTheirClasses,
	// and a temp dir no repository claims would otherwise ask git about one.
	t.Setenv("MAGUS_VCS_ENABLED", "false")
	w := testkit.NewWorkspace(t)
	root := w.Root()
	cacheDir := filepath.Join(t.TempDir(), "cache")
	w.Magusfile("// empty\n")
	outside := filepath.Join(t.TempDir(), "site.toml")
	require.NoError(t, os.WriteFile(outside, []byte("region = \"eu\"\n"), 0o644))
	settled := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(outside, settled, settled))

	const name = "MAGUS_TEST_FAST_STAMP_REGION"
	t.Setenv(name, "eu")
	reads := readlog.Reads{Env: []string{name}, Files: []string{outside}}

	base := fastStampsOver(t, root, cacheDir, reads, true)
	assert.Equal(t, base, fastStampsOver(t, root, cacheDir, reads, true), "unchanged inputs stamp alike")

	t.Setenv("MAGUS_TEST_FAST_STAMP_OTHER", "x")
	assert.Equal(t, base, fastStampsOver(t, root, cacheDir, reads, true), "a variable the evaluation never read does not move it")

	t.Setenv(name, "us")
	moved := fastStampsOver(t, root, cacheDir, reads, true)
	assert.NotEqual(t, base, moved, "a variable the evaluation read moves it")
	t.Setenv(name, "eu")
	assert.Equal(t, base, fastStampsOver(t, root, cacheDir, reads, true), "and moving it back restores it")

	require.NoError(t, os.Unsetenv(name))
	assert.NotEqual(t, base, fastStampsOver(t, root, cacheDir, reads, true), "unset is a value of its own")
	t.Setenv(name, "eu")

	require.NoError(t, os.WriteFile(outside, []byte("region = \"us\"\n"), 0o644))
	assert.NotEqual(t, base, fastStampsOver(t, root, cacheDir, reads, true), "a file outside the tree the evaluation read moves it")

	assert.NotEqual(t, fastStampsOver(t, root, cacheDir, readlog.Reads{}, true), fastStampsOver(t, root, cacheDir, readlog.Reads{}, false),
		"an evaluation known to have read nothing and a manifest that never recorded its reads stamp apart")

	all := readlog.Reads{EnvAll: true}
	whole := fastStampsOver(t, root, cacheDir, all, true)
	t.Setenv("MAGUS_TEST_FAST_STAMP_ANY", "1")
	assert.NotEqual(t, whole, fastStampsOver(t, root, cacheDir, all, true), "after a read of the whole environment, every variable moves it")
}

// TestRecordedStaleIndexesAnswerWhileTheirEvidenceHolds pins the other half: a read that
// never opens the workspace reports the stale indexes the last evaluation judged, exactly
// while the sources and the judged index files are unchanged, and refuses to answer the
// moment either moved.
func TestRecordedStaleIndexesAnswerWhileTheirEvidenceHolds(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "false") // see TestKnowledgeFastStampsFoldWhatTheEvaluationRead
	w := testkit.NewWorkspace(t)
	root := w.Root()
	cacheDir := filepath.Join(t.TempDir(), "cache")
	w.Magusfile("// empty\n")
	settled := time.Now().Add(-time.Hour)
	index := filepath.Join(cacheDir, "symbols", "a", "index.scip")
	require.NoError(t, os.MkdirAll(filepath.Dir(index), 0o755))
	require.NoError(t, os.WriteFile(index, []byte("scip"), 0o644))
	require.NoError(t, os.Chtimes(index, settled, settled))
	info, err := os.Stat(index)
	require.NoError(t, err)

	// The read resolves the cache dir from the configuration, as the CLI does, so the
	// configuration must name the store this test builds.
	cfg := config.Config{Cache: config.Cache{Dir: cacheDir}}
	reads := readlog.Reads{}
	decls := []knowledge.SymbolIndexDeclaration{
		{Project: "pkg/a", Dir: filepath.Join(root, "pkg/a"), Op: "scip", Language: "go", Path: index,
			Freshness: string(types.SymbolIndexStale), Size: info.Size(), ModTime: info.ModTime().UnixNano()},
		{Project: "pkg/b", Dir: filepath.Join(root, "pkg/b"), Op: "scip", Language: "go", Path: filepath.Join(cacheDir, "symbols", "b", "index.scip"),
			Freshness: string(types.SymbolIndexNotBuilt)},
		// An override no evaluation judges: it neither counts as stale nor sends a read
		// back to the workspace for want of a verdict.
		{Project: "pkg/c", Dir: filepath.Join(root, "pkg/c"), Language: "go", Path: filepath.Join(root, "build", "c.scip")},
	}
	// The sync an evaluating read performs, with what it records: the declarations with
	// their verdicts, the reads, and fast stamps over them.
	ctx := context.Background()
	in := knowledge.Inputs{
		Graph:   types.TargetGraphOutput{Projects: []types.TargetGraphProject{{Path: "pkg/a"}, {Path: "pkg/b"}}},
		Root:    root,
		Indexes: decls,
		Reads:   &reads,
	}
	_, err = knowledge.Ensure(ctx, cacheDir, knowledge.BuildOptions{
		Root: root,
		FastStampsFunc: func(ctx context.Context, reads readlog.Reads, known bool) knowledge.Stamps {
			return knowledgeFastStamps(ctx, cfg, root, cacheDir, knowledge.WalkTree(root), knowledge.DefaultClasses, reads, known)
		},
		StampsFunc: func(context.Context) (knowledge.Stamps, error) {
			return knowledge.Stamps{knowledge.ClassDomain: "v1", knowledge.ClassRuntime: "v1"}, nil
		},
	}, knowledge.DefaultClasses, func([]knowledge.ShardClass) (knowledge.Inputs, error) { return in, nil }, nil)
	require.NoError(t, err)

	opens := 0
	lw := NewLazyWorkspace(root, func(context.Context) (*Magus, error) {
		opens++
		return nil, errors.New("a fast read must not open the workspace")
	})
	stale, ok := recordedStaleIndexes(ctx, lw, cfg)
	require.True(t, ok, "the recorded verdicts hold: sources and index files are as they were")
	assert.Equal(t, []types.KnowledgeStaleIndex{{Project: "pkg/a", Language: "go", Op: "scip"}}, stale,
		"the index, with the language that says which of a project's indexes it is")
	assert.Equal(t, 0, opens)

	// The judged index was rebuilt: the verdict is no longer evidence.
	require.NoError(t, os.WriteFile(index, []byte("scip, rebuilt"), 0o644))
	_, ok = recordedStaleIndexes(ctx, lw, cfg)
	assert.False(t, ok, "a changed index file sends the read back to the workspace")
	require.NoError(t, os.Chtimes(index, settled, settled))
	require.NoError(t, os.WriteFile(index, []byte("scip"), 0o644))
	require.NoError(t, os.Chtimes(index, settled, settled))
	_, ok = recordedStaleIndexes(ctx, lw, cfg)
	require.True(t, ok, "restored, the verdict holds again")

	// The sources moved: the domain fast stamp no longer matches, so nothing recorded is
	// vouched for. A LazyWorkspace is one read's view of the tree (it walks once), so the
	// next read, like every CLI read, holds a new one.
	before := fastStampsOver(t, root, cacheDir, reads, true)
	w.Magusfile("// edited\n")
	require.NotEqual(t, before, fastStampsOver(t, root, cacheDir, reads, true), "an edited source moves the domain fast stamp")
	next := NewLazyWorkspace(root, func(context.Context) (*Magus, error) {
		opens++
		return nil, errors.New("a fast read must not open the workspace")
	})
	_, ok = recordedStaleIndexes(ctx, next, cfg)
	assert.False(t, ok, "changed sources send the read back to the workspace")
	assert.Equal(t, 0, opens, "RecordedStaleIndexes itself never opens; the caller decides")
}

// fixtureOccurrence places one occurrence of a top-level fun's symbol on a 0-based line of
// its document; the column is wherever the fun's name sits on that line, so the range is
// one verification accepts.
type fixtureOccurrence struct {
	symbol string
	line   int
	def    bool
}

// writeSCIPIndex writes a SCIP index of docs (by project-relative path) to path.
func writeSCIPIndex(t *testing.T, root, path, language string, docs map[string][]fixtureOccurrence) {
	t.Helper()
	idx := &scip.Index{}
	for _, rel := range slices.Sorted(maps.Keys(docs)) {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		require.NoError(t, err)
		lines := strings.Split(string(src), "\n")
		doc := &scip.Document{RelativePath: rel, Language: language}
		for _, occ := range docs[rel] {
			name := strings.TrimSuffix(occ.symbol[strings.LastIndex(occ.symbol, "/")+1:], "().")
			col := strings.Index(lines[occ.line], name)
			require.GreaterOrEqual(t, col, 0, "%s is not on line %d of %s", name, occ.line, rel)
			o := &scip.Occurrence{Symbol: occ.symbol, TypedRange: scip.NewRangeUnchecked([]int32{int32(occ.line), int32(col), int32(col + len(name))}).AsTypedRange()}
			if occ.def {
				o.SymbolRoles = int32(scip.SymbolRole_Definition)
			}
			doc.Occurrences = append(doc.Occurrences, o)
		}
		idx.Documents = append(idx.Documents, doc)
	}
	writeIndexFile(t, path, idx)
}

// The end-to-end shape of a project bound to a Go and a Buzz indexing spell: each declares
// its own index at its own cache path, and the graph, refs, the occurrence read and a
// rename all union them. The indexes stand in for scip-go's and scip-buzz's output, so
// nothing here needs an indexer installed. The Go stand-in is not named go so the test
// leaves the registry's go alone; the Buzz one is buzz, whose op name is under test.
func TestBuzzIndexBesideGoIndexOnOneProject(t *testing.T) {
	ctx := t.Context()
	// Neither is the built-in go or buzz spell, which the linked engine registers.
	const goSpell, buzzSpell = "zzz-buzz-beside-go-spell", "zzz-go-beside-buzz-spell"
	for _, sp := range []*spellpkg.Spell{
		spellpkg.New(goSpell, spellpkg.WithLanguage("go"), spellpkg.Options{Sources: []string{"**/*.go"}},
			spellpkg.WithSymbolIndexer(&spellpkg.SymbolIndexer{Format: spellpkg.SymbolFormatSCIP, Command: spellpkg.Command{Bin: "scip-go"}})),
		spellpkg.New(buzzSpell, spellpkg.WithLanguage("buzz"), spellpkg.Options{Sources: []string{"**/*.buzz"}},
			spellpkg.WithSymbolIndexer(&spellpkg.SymbolIndexer{Format: spellpkg.SymbolFormatSCIP, Op: "scip-buzz", Command: spellpkg.Command{Bin: "scip-buzz"}}),
			spellpkg.Options{Operations: map[string]spellpkg.Op{"scip-buzz": {Kind: spellpkg.OpKindSymbolIndex, Command: spellpkg.Command{Bin: "scip-buzz"}}}}),
	} {
		project.DefaultSpellRegistry().RegisterSpell(sp)
		t.Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell(sp.Name()) })
	}
	root := t.TempDir()
	files := map[string]string{
		"magusfile.buzz": "",
		"go.mod":         "module example.com/m\n\ngo 1.25\n",
		"main.go":        "package main\n\nfunc Main() {}\n",
		"hack/ci/pull-requests.buzz": "export fun parsePull(raw: str) > str {\n" +
			"    // NOTE: the API pages at 100\n" +
			"    return raw;\n}\n",
		"hack/ci/run.buzz": "import \"hack/ci/pull-requests\" as pr;\n\nexport fun run() > str {\n    return pr\\parsePull(\"x\");\n}\n",
	}
	for rel, body := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644))
	}
	// Both stand-ins are external SCIP indexers, which ingestion reads only when opted in.
	cfg := optIn(goSpell, buzzSpell)
	cacheDir := resolveCacheDir(root, cfg)
	const (
		parsePull = "scip-buzz buzz . . `hack/ci/pull-requests.buzz`/parsePull()."
		run       = "scip-buzz buzz . . `hack/ci/run.buzz`/run()."
		goMain    = "scip-go gomod example.com/m v1 `example.com/m`/Main()."
	)
	writeSCIPIndex(t, root, symbols.IndexPath(cacheDir, ".", spellpkg.DefaultSymbolIndexOp), "go", map[string][]fixtureOccurrence{
		"main.go": {{goMain, 2, true}},
	})
	writeSCIPIndex(t, root, symbols.IndexPath(cacheDir, ".", "scip-buzz"), "buzz", map[string][]fixtureOccurrence{
		"hack/ci/pull-requests.buzz": {{parsePull, 0, true}},
		"hack/ci/run.buzz":           {{run, 2, true}, {parsePull, 3, false}},
	})

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(goSpell), WithSpell(buzzSpell))
	ws, err := Open(ctx, root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })
	log := slog.New(slog.DiscardHandler)
	gaps, ok := workspaceSymbolGaps(ctx, ws, root, cfg, log)
	require.True(t, ok)
	assert.Empty(t, gaps, "both indexes are declared and both are built")

	g, err := buildKnowledgeGraph(ctx, ws, root, cfg, false, log)
	require.NoError(t, err)
	domainHasFunction := false
	for _, n := range g.Output().Nodes {
		domainHasFunction = domainHasFunction || n.ID == "function:hack/ci/pull-requests.buzz:parsePull"
	}
	require.True(t, domainHasFunction, "the committed domain graph keeps @buzz function nodes whatever the cache holds")
	require.NoError(t, mergeWorkspaceSymbols(ctx, ws, root, cfg, g, log))

	parsePullID := ""
	for _, n := range g.Output().Nodes {
		switch {
		case n.Kind == types.KindFunction && strings.HasPrefix(n.ID, "function:hack/ci/"):
			t.Errorf("%s duplicates a Buzz symbol the index defines", n.ID)
		case n.Kind == types.KindSymbol && n.Label == "parsePull":
			parsePullID = n.ID
		}
	}
	require.NotEmpty(t, parsePullID, "the Buzz index reached the graph")
	explained := false
	for _, e := range g.Output().Links {
		explained = explained || (e.Relation == types.RelationRationaleFor && e.Target == parsePullID)
	}
	assert.True(t, explained, "the NOTE explains parsePull's symbol")

	buzzRefs, ok := g.Refs("parsePull")
	require.True(t, ok)
	assert.Equal(t, []types.KnowledgeRefSite{{File: "hack/ci/pull-requests.buzz", Lines: []int{1}}}, buzzRefs.Defs)
	require.Len(t, buzzRefs.Refs, 1)
	assert.Equal(t, "hack/ci/run.buzz", buzzRefs.Refs[0].File)
	goRefs, ok := g.Refs("Main")
	require.True(t, ok, "the Go index sits beside the Buzz one")
	require.NotEmpty(t, goRefs.Defs)
	assert.Equal(t, "main.go", goRefs.Defs[0].File)

	read, ok := workspaceSymbolOccurrences(ctx, ws, root, cfg, log, strings.TrimPrefix(parsePullID, types.KindSymbol+":"))
	require.True(t, ok)
	require.Empty(t, read.Unreadable)
	for _, refused := range []string{"fun", "final"} {
		_, refusals := edit.RenameSites(read.Files, "parsePull", refused)
		assert.Equal(t, []types.Refusal{{Reason: fmt.Sprintf("%q is a Buzz keyword", refused)}}, refusals)
	}
	sites, refusals := edit.RenameSites(read.Files, "parsePull", "pullOf")
	assert.Empty(t, refusals)
	assert.Len(t, sites, 2, "the definition and the call in run.buzz")

	// The index holds no locals, so the parameter raw is seen only by reading the files the
	// rename writes.
	readFile := func(file string) ([]byte, error) { return os.ReadFile(filepath.Join(root, file)) }
	noImporters := func(string) []string { return nil }
	assert.Empty(t, edit.BuzzNameCaptures("pullOf", sites, noImporters, readFile))
	assert.Empty(t, edit.BuzzLabelUses("parsePull", []string{"hack/ci/pull-requests.buzz"}, sites, noImporters, readFile))
	captured, _ := edit.RenameSites(read.Files, "parsePull", "raw")
	assert.Equal(t, []types.Refusal{{Path: "hack/ci/pull-requests.buzz",
		Reason: `already uses "raw" as an identifier, which the symbol index does not record, so a renamed site could bind to it`}},
		edit.BuzzNameCaptures("raw", captured, noImporters, readFile))
}

func newCommit(id string, paths ...string) types.CommitChange {
	c := types.CommitChange{ID: id}
	for _, p := range paths {
		c.Files = append(c.Files, job.FileChange{Path: p})
	}
	return c
}

// repeatCommits repeats the same file set as n commits with distinct ids.
func repeatCommits(tag string, n int, paths ...string) []types.CommitChange {
	out := make([]types.CommitChange, n)
	for i := range out {
		out[i] = newCommit(fmt.Sprintf("%s%d", tag, i), paths...)
	}
	return out
}

func TestAggregateFileCouplingThresholds(t *testing.T) {
	var changes []types.CommitChange
	// a and b share two commits: the minimum support, and full confidence.
	changes = append(changes, repeatCommits("ab", 2, "a.go", "b.go")...)
	// c and d share one commit: coincidence.
	changes = append(changes, newCommit("cd", "c.go", "d.go"))
	// e and f each change 10 times and share 2 of them: confidence 0.2, below the floor.
	changes = append(changes, repeatCommits("ef", 2, "e.go", "f.go")...)
	changes = append(changes, repeatCommits("e", 8, "e.go")...)
	changes = append(changes, repeatCommits("f", 8, "f.go")...)
	// g and h each change 10 times and share 3 of them: confidence 0.3, exactly the floor.
	changes = append(changes, repeatCommits("gh", 3, "g.go", "h.go")...)
	changes = append(changes, repeatCommits("g", 7, "g.go")...)
	changes = append(changes, repeatCommits("h", 7, "h.go")...)

	assert.Equal(t, []types.KnowledgeCoChange{
		{A: "a.go", B: "b.go", Support: 2, Confidence: 1},
		{A: "g.go", B: "h.go", Support: 3, Confidence: 0.3},
	}, aggregateFileCoupling(changes, ""))
}

func TestAggregateFileCouplingConfidenceUsesTheRarerFile(t *testing.T) {
	var changes []types.CommitChange
	changes = append(changes, repeatCommits("ab", 2, "hot.go", "rare.go")...)
	changes = append(changes, repeatCommits("hot", 18, "hot.go")...)

	assert.Equal(t, []types.KnowledgeCoChange{
		{A: "hot.go", B: "rare.go", Support: 2, Confidence: 1},
	}, aggregateFileCoupling(changes, ""), "2 of rare.go's 2 commits, though only 2 of hot.go's 20")
}

func TestAggregateFileCouplingSkipsBulkCommits(t *testing.T) {
	var bulk []string
	for i := range coChangeMaxFiles + 1 {
		bulk = append(bulk, fmt.Sprintf("gen/f%02d.go", i))
	}
	atLimit := bulk[:coChangeMaxFiles]

	// Two bulk commits would give every pair in them support 2.
	changes := []types.CommitChange{newCommit("b1", bulk...), newCommit("b2", bulk...)}
	assert.Empty(t, aggregateFileCoupling(changes, ""), "a commit over the limit is mechanical")

	changes = []types.CommitChange{newCommit("l1", atLimit...), newCommit("l2", atLimit...)}
	assert.NotEmpty(t, aggregateFileCoupling(changes, ""), "a commit at the limit still counts")
}

func TestAggregateFileCouplingBulkCommitsDoNotDiluteConfidence(t *testing.T) {
	var bulk []string
	for i := range coChangeMaxFiles + 1 {
		bulk = append(bulk, fmt.Sprintf("gen/f%02d.go", i))
	}
	bulk = append(bulk, "a.go")
	changes := repeatCommits("ab", 2, "a.go", "b.go")
	changes = append(changes, repeatCommits("bulk", 20, bulk...)...)

	assert.Equal(t, []types.KnowledgeCoChange{
		{A: "a.go", B: "b.go", Support: 2, Confidence: 1},
	}, aggregateFileCoupling(changes, ""))
}

func TestAggregateFileCouplingStripsPrefix(t *testing.T) {
	changes := repeatCommits("c", 2, "sub/proj/a.go", "sub/proj/b.go", "other/c.go")

	assert.Equal(t, []types.KnowledgeCoChange{
		{A: "a.go", B: "b.go", Support: 2, Confidence: 1},
	}, aggregateFileCoupling(changes, "sub/proj/"), "a path outside the workspace subtree is dropped")
}

func TestAggregateFileCouplingIgnoresOrderAndDuplicates(t *testing.T) {
	changes := []types.CommitChange{
		newCommit("1", "b.go", "a.go", "b.go"),
		newCommit("2", "c.go", "a.go"),
		newCommit("3", "a.go", "c.go", "b.go"),
		newCommit("4", "b.go", "c.go"),
	}
	want := aggregateFileCoupling(changes, "")
	require.Equal(t, []types.KnowledgeCoChange{
		{A: "a.go", B: "b.go", Support: 2, Confidence: 2.0 / 3},
		{A: "a.go", B: "c.go", Support: 2, Confidence: 2.0 / 3},
		{A: "b.go", B: "c.go", Support: 2, Confidence: 2.0 / 3},
	}, want, "a path listed twice in one commit counts once; pairs have A < B and are sorted")

	slices.Reverse(changes)
	assert.Equal(t, want, aggregateFileCoupling(changes, ""))
}

func TestAggregateFileCouplingEmpty(t *testing.T) {
	assert.Empty(t, aggregateFileCoupling(nil, ""))
}

func TestRootModuleGapsDropsNestedModuleDirectories(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "libs", "xdg", "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "libs", "xdg", "go.mod"), []byte("module x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module y\n"), 0o644))

	got := rootModuleGaps(root, []string{"internal/guard", "libs/xdg", "libs/xdg/sub"})

	assert.Equal(t, []string{"internal/guard"}, got)
}

func TestRootModuleGapsDropsDirectoryExcludedByBuildConstraint(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cmd", "buzz-playground")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("//go:build js && wasm\n\npackage main\n\nfunc main() {}\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal", "built"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "internal", "built", "a.go"), []byte("package built\n"), 0o644))

	got := rootModuleGaps(root, []string{"cmd/buzz-playground", "internal/built"})

	assert.Equal(t, []string{"internal/built"}, got)
}

// evaluationKnowledgeGraphSuite counts the warm graph's rebuilds, which a
// one-shot CLI pays on every Get.
type evaluationKnowledgeGraphSuite struct {
	suite.Suite
	m        *Magus
	rebuilds int
}

func TestEvaluationKnowledgeGraphSuite(t *testing.T) {
	suite.Run(t, new(evaluationKnowledgeGraphSuite))
}

func (s *evaluationKnowledgeGraphSuite) SetupTest() {
	s.rebuilds = 0
	s.m = &Magus{}
	s.m.warmGraphOnce.Do(func() {})
	s.m.warmGraph = warm.New(func(context.Context, bool) (*knowledge.Graph, error) {
		s.rebuilds++
		return knowledge.NewGraph(), nil
	}, slog.New(slog.DiscardHandler))
}

func (s *evaluationKnowledgeGraphSuite) read(ctx context.Context, refresh bool) *knowledge.Graph {
	g, err := s.m.evaluationKnowledgeGraph(ctx, refresh)
	s.Require().NoError(err)
	return g
}

func (s *evaluationKnowledgeGraphSuite) TestOneEvaluationReadsTheWarmGraphOnce() {
	ctx := types.WithEvalOnce(s.T().Context())
	first := s.read(ctx, false)
	s.Same(first, s.read(ctx, false))
	s.Equal(1, s.rebuilds)
}

func (s *evaluationKnowledgeGraphSuite) TestANewEvaluationReadsItAgain() {
	s.read(types.WithEvalOnce(s.T().Context()), false)
	s.read(types.WithEvalOnce(s.T().Context()), false)
	s.Equal(2, s.rebuilds)
}

func (s *evaluationKnowledgeGraphSuite) TestARefreshRebuildsInsideAnEvaluation() {
	ctx := types.WithEvalOnce(s.T().Context())
	s.read(ctx, false)
	s.read(ctx, true)
	s.Equal(2, s.rebuilds)
}

func (s *evaluationKnowledgeGraphSuite) TestAReadOutsideAnEvaluationReadsEveryTime() {
	s.read(s.T().Context(), false)
	s.read(s.T().Context(), false)
	s.Equal(2, s.rebuilds)
}

// cloneWithSymbolsSuite merges symbols into a clone of the default graph
// as the warm graph publishes it, which other readers hold.
type cloneWithSymbolsSuite struct {
	suite.Suite
	root string
	ws   types.WorkspaceRepository
	cfg  config.Config
	log  *slog.Logger
	base *knowledge.Graph
}

func TestCloneWithSymbolsSuite(t *testing.T) {
	suite.Run(t, new(cloneWithSymbolsSuite))
}

func (s *cloneWithSymbolsSuite) SetupTest() {
	s.root, s.ws, s.cfg = indexedWorkspace(s.T())
	s.log = slog.New(slog.DiscardHandler)
	var err error
	s.base, err = ensureKnowledgeGraph(s.T().Context(), s.ws, s.root, s.cfg, false, knowledge.AllClasses, s.log)
	s.Require().NoError(err)
	s.base.MarkShared()
}

func (s *cloneWithSymbolsSuite) output(g *knowledge.Graph) string {
	b, err := codecjson.Marshal(g.Output())
	s.Require().NoError(err)
	return string(b)
}

func (s *cloneWithSymbolsSuite) TestAMergeLeavesTheSharedGraphUnchanged() {
	before := s.output(s.base)
	merged, err := cloneWithSymbols(s.T().Context(), s.ws, s.root, s.cfg, s.base, types.AllSymbols, s.log)
	s.Require().NoError(err)
	s.True(merged.HasSymbols(), "the fixture's index is merged into the clone")
	s.False(s.base.HasSymbols())
	s.Equal(before, s.output(s.base))
}

func (s *cloneWithSymbolsSuite) TestTheMergedCloneEqualsAFreshMerge() {
	want, err := buildKnowledgeGraph(s.T().Context(), s.ws, s.root, s.cfg, false, s.log)
	s.Require().NoError(err)
	s.Require().NoError(mergeWorkspaceSymbols(s.T().Context(), s.ws, s.root, s.cfg, want, s.log))
	got, err := cloneWithSymbols(s.T().Context(), s.ws, s.root, s.cfg, s.base, types.AllSymbols, s.log)
	s.Require().NoError(err)
	s.Equal(s.output(want), s.output(got))
	s.Equal(s.root, got.Root())
}

func (s *cloneWithSymbolsSuite) TestARefScopeEqualsAFreshRefMerge() {
	want, err := buildKnowledgeGraph(s.T().Context(), s.ws, s.root, s.cfg, false, s.log)
	s.Require().NoError(err)
	s.Require().NoError(mergeWorkspaceSymbolsForRef(s.T().Context(), s.ws, s.root, s.cfg, want, "Foo", s.log))
	got, err := cloneWithSymbols(s.T().Context(), s.ws, s.root, s.cfg, s.base, types.SymbolsMentioning("Foo"), s.log)
	s.Require().NoError(err)
	s.Equal(s.output(want), s.output(got))
}
