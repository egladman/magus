package knowledge

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// conformanceNS is the key of package pkg ("" for the root) in module example.com/m.
func conformanceNS(pkg string) string {
	return fmt.Sprintf("gomod example.com/m `example.com/m%s`/", pkg)
}

// conformanceSym is one Go symbol record defined at file:start..end in package pkg.
func conformanceSym(pkg, desc, file string, start, end, lines int, shape string, tokens int, refs ...string) types.KnowledgeSymbol {
	s := types.KnowledgeSymbol{
		Key: conformanceNS(pkg) + desc, Language: "go", Namespace: conformanceNS(pkg),
		Source: fmt.Sprintf("%s:%d", file, start), DefEndLine: end, SourceLines: lines,
		BodyShape: shape, BodyTokens: tokens, Defs: []string{file},
	}
	for _, r := range refs {
		s.Refs = append(s.Refs, types.KnowledgeSymbolRef{Path: r, Count: 1})
	}
	return s
}

// conformancePkg is package pkg's namespace record: every file defines it, and each importer
// references it.
func conformancePkg(pkg string, files []string, importers ...string) types.KnowledgeSymbol {
	s := types.KnowledgeSymbol{Key: conformanceNS(pkg), Language: "go", Namespace: conformanceNS(pkg), Source: files[0] + ":1", Defs: files}
	for _, r := range importers {
		s.Refs = append(s.Refs, types.KnowledgeSymbolRef{Path: r, Count: 1})
	}
	return s
}

// lensFixture is a module with a library pair under internal/, a command, a test, a
// platform-twin pair, a generated package, a declared output and an excluded tree.
func lensFixture() *Graph {
	return assembleLens(lensSymbols())
}

// lensSymbols are lensFixture's records, for a test that edits one before assembling.
func lensSymbols() []types.KnowledgeSymbol {
	const (
		a, b, gen, tool, third      = "/internal/a", "/internal/b", "/internal/a/gen", "/cmd/tool", "/third"
		aGo, aTest, linux, darwin   = "internal/a/a.go", "internal/a/a_test.go", "internal/a/fs_linux.go", "internal/a/fs_darwin.go"
		bGo, bString, genGo, mainGo = "internal/b/b.go", "internal/b/b_string.go", "internal/a/gen/gen.go", "cmd/tool/main.go"
	)
	return []types.KnowledgeSymbol{
		conformancePkg("", []string{"root.go"}),
		conformancePkg(a, []string{aGo, aTest, linux, darwin}, mainGo),
		conformancePkg(b, []string{bGo, bString}, aGo, mainGo),
		conformancePkg(gen, []string{genGo}, bGo),
		conformancePkg(tool, []string{mainGo}),
		conformancePkg(third, []string{"third/t.go"}),

		conformanceSym("", "Root().", "root.go", 3, 4, 10, "", 0),
		conformanceSym(a, "F().", aGo, 3, 12, 40, "S1", 90, mainGo),
		conformanceSym(a, "T#", aGo, 14, 16, 40, "", 0, aTest),
		conformanceSym(a, "T#M1().", aGo, 18, 19, 40, "", 0),
		conformanceSym(a, "T#M2().", aGo, 20, 21, 40, "", 0),
		conformanceSym(a, "T#M3().", aGo, 22, 23, 40, "", 0),
		conformanceSym(a, "linuxStat().", linux, 3, 5, 10, "S2", 85),
		conformanceSym(a, "darwinStat().", darwin, 3, 5, 10, "S2", 85),
		conformanceSym(a, "TestF().", aTest, 3, 12, 30, "S1", 90),
		conformanceSym(b, "G().", bGo, 3, 12, 20, "S1", 90, aGo),
		conformanceSym(b, "Str().", bString, 1, 3, 5, "S3", 90),
		conformanceSym(gen, "Gen().", genGo, 3, 12, 50, "S1", 90),
		conformanceSym(tool, "main().", mainGo, 5, 30, 60, "S4", 200),
		conformanceSym(tool, "Run().", mainGo, 32, 34, 60, "", 0),
		conformanceSym(third, "Third().", "third/t.go", 3, 12, 15, "S1", 90),
	}
}

// assembleLens is a graph of syms, the records lensSymbols returns after a test's edit.
func assembleLens(syms []types.KnowledgeSymbol) *Graph {
	return mergeAll([]Shard{assembleSymbols(".", syms, nil)})
}

func lensFixtureOptions() types.ConformanceOptions {
	limit := func(m types.ConformanceMetric, p types.ConformancePopulation, scope string, pct float64, anchor int) (types.ConformanceKey, types.ConformanceLimit) {
		return types.ConformanceKey{Metric: m, Population: p, Scope: scope}, types.ConformanceLimit{Percentile: pct, Anchor: anchor}
	}
	o := types.ConformanceOptions{
		Limits:    map[types.ConformanceKey]types.ConformanceLimit{},
		MinSample: 1,
		Step:      0.05,
		Exclude:   []string{"third/**"},
		Generated: map[string]bool{"internal/b/b_string.go": true},
	}
	for _, l := range []struct {
		m      types.ConformanceMetric
		p      types.ConformancePopulation
		scope  string
		pct    float64
		anchor int
	}{
		{types.ConformanceFileLines, types.ConformancePopSource, "", 95, 30},
		{types.ConformanceFileLines, types.ConformancePopMain, "", 95, 100},
		{types.ConformanceFileLines, types.ConformancePopTest, "", 99, 100},
		{types.ConformanceFuncLines, types.ConformancePopSource, "", 95, 8},
		{types.ConformanceTypeMethods, types.ConformancePopSource, "", 95, 49},
		{types.ConformanceFileSymbols, types.ConformancePopSource, "", 95, 82},
		{types.ConformanceImportedPackages, types.ConformancePopSource, "", 95, 62},
		{types.ConformanceImportedPackages, types.ConformancePopMain, "cmd/tool", 0, 89},
		{types.ConformanceCloneTokens, types.ConformancePopSource, "", 50, 80},
		{types.ConformanceExportScope, types.ConformancePopSource, "", 0, 0},
		{types.ConformanceExportScope, types.ConformancePopMain, "", 0, 0},
	} {
		k, v := limit(l.m, l.p, l.scope, l.pct, l.anchor)
		o.Limits[k] = v
	}
	return o
}

func findConformanceRow(t *testing.T, out types.Conformance, m types.ConformanceMetric, p types.ConformancePopulation, scope string) types.ConformanceDistribution {
	t.Helper()
	for _, r := range out.Distributions {
		if r.Key == (types.ConformanceKey{Metric: m, Population: p, Scope: scope}) {
			return r
		}
	}
	require.Failf(t, "no row", "%s %s %q", m, p, scope)
	return types.ConformanceDistribution{}
}

func TestConformanceMeasuresEveryMetricAndPopulation(t *testing.T) {
	out := lensFixture().Conformance(lensFixtureOptions())

	var keys []string
	for _, r := range out.Distributions {
		keys = append(keys, fmt.Sprintf("%s %s %s", r.Key.Metric, r.Key.Population, r.Key.Scope))
	}
	assert.Equal(t, []string{
		"clone-tokens source ", "clone-tokens test ",
		"export-scope main ", "export-scope source ",
		"file-lines main ", "file-lines source ", "file-lines test ",
		"file-symbols main ", "file-symbols source ", "file-symbols test ",
		"func-lines main ", "func-lines source ", "func-lines test ",
		"imported-packages main cmd/tool", "imported-packages source .", "imported-packages source internal",
		"main-logic main ",
		"mode-knobs source ", "shared-reach source ",
		"type-methods source ",
	}, keys, "generated, excluded and fixture files form no row and add no sample")
	assert.Equal(t, types.VerdictFound, out.Answer.Verdict)
	assert.Equal(t, 1, out.Excluded, "third/t.go")

	// The anchor 30 is enforced, not the live p95 40.
	lines := findConformanceRow(t, out, types.ConformanceFileLines, types.ConformancePopSource, "")
	assert.Equal(t, types.ConformanceDistribution{
		Key: lines.Key, N: 5, P50: 10, P90: 40, P95: 40, P99: 40, Live: 40, Value: 30,
		Violations: []types.ConformanceItem{{ID: "internal/a/a.go", Source: "internal/a/a.go:1", Measure: 40}},
	}, lines)
	assert.Equal(t, 60, findConformanceRow(t, out, types.ConformanceFileLines, types.ConformancePopMain, "").P99)
	assert.Equal(t, 30, findConformanceRow(t, out, types.ConformanceFileLines, types.ConformancePopTest, "").P99)

	funcs := findConformanceRow(t, out, types.ConformanceFuncLines, types.ConformancePopSource, "")
	wantFuncs := funcs
	wantFuncs.N = 8 // F, G, the twins, three methods and Root
	wantFuncs.Violations = []types.ConformanceItem{
		{ID: "internal/a/a.go#F", Source: "internal/a/a.go:3", Measure: 10},
		{ID: "internal/b/b.go#G", Source: "internal/b/b.go:3", Measure: 10},
	}
	assert.Equal(t, wantFuncs, funcs)
	assert.Equal(t, 26, findConformanceRow(t, out, types.ConformanceFuncLines, types.ConformancePopMain, "").P99)

	methods := findConformanceRow(t, out, types.ConformanceTypeMethods, types.ConformancePopSource, "")
	wantMethods := methods
	wantMethods.N = 1
	wantMethods.P50 = 3 // T declares M1, M2 and M3
	assert.Equal(t, wantMethods, methods)

	assert.Equal(t, 2, findConformanceRow(t, out, types.ConformanceFileSymbols, types.ConformancePopSource, "").P99, "a.go: F and T")
	assert.Equal(t, 2, findConformanceRow(t, out, types.ConformanceFileSymbols, types.ConformancePopMain, "").P50, "main and Run")

	// A package is keyed by its own directory when that directory has a value, else its layer.
	tool := findConformanceRow(t, out, types.ConformanceImportedPackages, types.ConformancePopMain, "cmd/tool")
	assert.Equal(t, []int{1, 2, 89}, []int{tool.N, tool.P50, tool.Value})
	internal := findConformanceRow(t, out, types.ConformanceImportedPackages, types.ConformancePopSource, "internal")
	assert.Equal(t, []int{2, 1, 62}, []int{internal.N, internal.P99, internal.Value},
		"b importing the generated package counts; what gen imports would not")

	clones := findConformanceRow(t, out, types.ConformanceCloneTokens, types.ConformancePopSource, "")
	wantClones := clones
	wantClones.N = 5 // main's body counts with source
	wantClones.Violations = []types.ConformanceItem{
		{ID: "internal/a/a.go#F, internal/b/b.go#G", Source: "internal/a/a.go:3", Measure: 90},
	}
	assert.Equal(t, wantClones, clones)
	testClones := findConformanceRow(t, out, types.ConformanceCloneTokens, types.ConformancePopTest, "")
	assert.Equal(t, 1, testClones.N)
	assert.Empty(t, testClones.Violations, "no value is configured for test clones")

	assert.Equal(t, []types.ConformanceItem{{ID: "internal/a/a.go#T", Source: "internal/a/a.go:14", Measure: 1, Digest: "a.go#T"}},
		findConformanceRow(t, out, types.ConformanceExportScope, types.ConformancePopSource, "").Violations,
		"F is used from cmd/tool; T only from its own test")
	assert.Equal(t, []types.ConformanceItem{{ID: "cmd/tool/main.go#Run", Source: "cmd/tool/main.go:32", Measure: 1, Digest: "main.go#Run"}},
		findConformanceRow(t, out, types.ConformanceExportScope, types.ConformancePopMain, "").Violations)
}

// A new copy joining a clone group makes the whole group one violation, located at its first
// member, a file the new copy did not touch.
func TestConformanceNewCopyJoinsACloneGroupAtItsFirstMember(t *testing.T) {
	syms := append(lensSymbols(), conformanceSym("/internal/b", "H().", "internal/b/b.go", 14, 23, 20, "S1", 90))
	clones := findConformanceRow(t, assembleLens(syms).Conformance(lensFixtureOptions()), types.ConformanceCloneTokens, types.ConformancePopSource, "")
	assert.Equal(t, []types.ConformanceItem{
		{ID: "internal/a/a.go#F, internal/b/b.go#G, internal/b/b.go#H", Source: "internal/a/a.go:3", Measure: 90},
	}, clones.Violations, "H was added to b.go; the finding points at a.go")
}

func TestCloneGroupsSkipsPlatformTwins(t *testing.T) {
	groups := cloneGroups(lensFixture(), lensFixtureOptions())
	assert.Equal(t, [][]types.ConformanceItem{{
		{ID: "internal/a/a.go#F", Source: "internal/a/a.go:3", Measure: 90},
		{ID: "internal/b/b.go#G", Source: "internal/b/b.go:3", Measure: 90},
	}}, groups, "the S2 twins form none; test, generated and excluded copies of S1 join none")
}

func TestExportScope(t *testing.T) {
	assert.Equal(t, []types.ConformanceItem{
		{ID: "cmd/tool/main.go#Run", Source: "cmd/tool/main.go:32", Measure: 1, Digest: "main.go#Run"},
		{ID: "internal/a/a.go#T", Source: "internal/a/a.go:14", Measure: 1, Digest: "a.go#T"},
	}, exportScope(lensFixture(), lensFixtureOptions()), "methods, the root package and test files are out of scope")
}

// ExportScopeSuite pins what counts as use of an export. Each case is named
// for a real finding in internal/config or internal/agent.
type ExportScopeSuite struct {
	suite.Suite
}

func TestExportScopeSuite(t *testing.T) {
	suite.Run(t, new(ExportScopeSuite))
}

const (
	exportReader     = "cmd/tool/main.go"
	exportTestReader = "cmd/tool/main_test.go"
	exportBinder     = "internal/cfg/gen/bind.go"
)

// exportSym is a symbol of package internal/cfg with that rendering.
func exportSym(desc, signature string, refs ...string) types.KnowledgeSymbol {
	s := conformanceSym("/internal/cfg", desc, "internal/cfg/cfg.go", 1, 1, 1, "", 0, refs...)
	s.Signature = signature
	return s
}

// flagged is what export-scope reports over syms, within internal/cfg.
func (s *ExportScopeSuite) flagged(syms ...types.KnowledgeSymbol) []string {
	all := append([]types.KnowledgeSymbol{
		conformancePkg("/internal/cfg", []string{"internal/cfg/cfg.go"}),
		conformancePkg("/internal/cfg/gen", []string{exportBinder}),
		conformancePkg("/cmd/tool", []string{exportReader}),
		conformanceSym("/cmd/tool", "main().", exportReader, 1, 2, 2, "", 0),
	}, syms...)
	var out []string
	for _, it := range exportScope(assembleLens(all), lensFixtureOptions()) {
		if name, ok := strings.CutPrefix(it.ID, "internal/cfg/cfg.go#"); ok {
			out = append(out, name)
		}
	}
	return out
}

func (s *ExportScopeSuite) TestFieldReadOutsideUsesItsType() {
	s.Empty(s.flagged(
		exportSym("VCS#", "type VCS struct"),
		exportSym("VCS#BaseRef.", "struct field BaseRef string", exportReader),
	))
}

func (s *ExportScopeSuite) TestMethodReadOutsideUsesItsType() {
	s.Empty(s.flagged(
		exportSym("CarryApprovals#", "type CarryApprovals CarryPolicy"),
		exportSym("CarryApprovals#Policy().", "func (c CarryApprovals) Policy() queuetypes.CarryPolicy", exportReader),
	))
}

func (s *ExportScopeSuite) TestReadFieldCarriesItsType() {
	s.Empty(s.flagged(
		exportSym("Config#", "type Config struct", exportReader),
		exportSym("Config#Queue.", "struct field Queue Queue", exportReader),
		exportSym("Queue#", "type Queue struct"),
	))
}

func (s *ExportScopeSuite) TestReadFieldCarriesItsMapValueType() {
	s.Empty(s.flagged(
		exportSym("ConformanceConfig#", "type ConformanceConfig struct", exportReader),
		exportSym("ConformanceConfig#Checks.",
			"struct field Checks map[types.ConformanceMetric]map[types.ConformancePopulation]ConformanceLimitConfig", exportReader),
		exportSym("ConformanceLimitConfig#", "type ConformanceLimitConfig struct"),
	))
}

func (s *ExportScopeSuite) TestUsedSignatureCarriesItsTypes() {
	s.Empty(s.flagged(
		exportSym("RegisterHarnessSpellLoader().", "func RegisterHarnessSpellLoader(fn HarnessSpellLoader) (previous HarnessSpellLoader)", exportReader),
		exportSym("HarnessSpellLoader#", "type HarnessSpellLoader func(ctx context.Context) error"),
	))
}

func (s *ExportScopeSuite) TestUnreadFieldCarriesNothing() {
	s.Equal([]string{"Source"}, s.flagged(
		exportSym("Config#", "type Config struct", exportReader),
		exportSym("Config#Sources.", "struct field Sources []Source"),
		exportSym("Source#", "type Source struct"),
	))
}

func (s *ExportScopeSuite) TestAFieldNameIsNotItsType() {
	s.Equal([]string{"Diff"}, s.flagged(
		exportSym("Report#", "type Report struct", exportReader),
		exportSym("Report#Diff.", "struct field Diff string", exportReader),
		exportSym("Diff#", "type Diff struct"),
	))
}

func (s *ExportScopeSuite) TestAConstGroupIsOneUnit() {
	s.Empty(s.flagged(
		exportSym("HarnessStatus#", "type HarnessStatus string"),
		exportSym("HarnessVerified.", `const HarnessVerified HarnessStatus = "verified"`, exportReader),
		exportSym("HarnessUncovered.", `const HarnessUncovered HarnessStatus = "uncovered"`),
	))
}

func (s *ExportScopeSuite) TestAConstGroupNoOneReadsStaysAFinding() {
	s.Equal([]string{"SourceCaveat", "SourceFollow", "SourceVerdict"}, s.flagged(
		exportSym("SourceVerdict#", "type SourceVerdict string"),
		exportSym("SourceFollow.", `const SourceFollow SourceVerdict = "follow"`, exportTestReader),
		exportSym("SourceCaveat.", `const SourceCaveat SourceVerdict = "caveat"`),
	))
}

func (s *ExportScopeSuite) TestConstsOfAnotherPackagesTypeAreNoGroup() {
	s.Equal([]string{"DefaultShutdownGrace"}, s.flagged(
		exportSym("DefaultShutdownGrace.", "const DefaultShutdownGrace time.Duration = 300000000000"),
		exportSym("DefaultPoll.", "const DefaultPoll time.Duration = 1000000000", exportReader),
	))
}

func (s *ExportScopeSuite) TestATestReadIsNoUse() {
	s.Equal([]string{"ConformanceGatesConfig"}, s.flagged(
		exportSym("ConformanceGatesConfig#", "type ConformanceGatesConfig struct", exportTestReader),
		exportSym("ConformanceGatesConfig#Bar.", "struct field Bar float64", exportTestReader),
	))
}

func (s *ExportScopeSuite) TestAGeneratedReadIsNoUse() {
	s.Equal([]string{"Diff"}, s.flagged(
		exportSym("Diff#", "type Diff struct"),
		exportSym("Diff#Tui.", "struct field Tui *bool", exportBinder),
	))
}

func TestConformanceSamplesDropGeneratedAndExcluded(t *testing.T) {
	samples := conformanceSamples(lensFixture(), lensFixtureOptions())
	for key, items := range samples {
		for _, it := range items {
			assert.NotContains(t, []string{"internal/b/b_string.go", "internal/a/gen/gen.go", "third/t.go"}, itemFile(it.ID), "%v", key)
		}
	}
}

// A file carrying the generated-code header is generated wherever it sits and whatever
// declares it.
func TestConformanceSamplesDropAHeaderMarkedFile(t *testing.T) {
	hand := conformanceSym("/pkg", "Hand().", "pkg/hand.go", 1, 1, 40, "", 0)
	made := conformanceSym("/pkg", "Made().", "pkg/made.go", 1, 1, 40, "", 0)
	made.SourceGenerated = true
	g := mergeAll([]Shard{assembleSymbols(".", []types.KnowledgeSymbol{hand, made}, nil)})

	key := types.ConformanceKey{Metric: types.ConformanceFileLines, Population: types.ConformancePopSource}
	var files []string
	for _, it := range conformanceSamples(g, types.ConformanceOptions{})[key] {
		files = append(files, itemFile(it.ID))
	}
	assert.Equal(t, []string{"pkg/hand.go"}, files)
}

// conformanceSizedFiles is a graph of one package whose files have the given line counts.
func conformanceSizedFiles(lines ...int) *Graph {
	var syms []types.KnowledgeSymbol
	for i, n := range lines {
		syms = append(syms, conformanceSym("/pkg", fmt.Sprintf("F%d().", i), fmt.Sprintf("pkg/f%02d.go", i), 1, 1, n, "", 0))
	}
	return mergeAll([]Shard{assembleSymbols(".", syms, nil)})
}

// ProposalSuite pins the proposal rule over files of 1 through 30 lines: a proposal is the
// live p95, offered only when a large enough sample sits a full step under the anchor. A live
// value looser than the anchor yields violations instead.
type ProposalSuite struct {
	suite.Suite
	g *Graph
}

func TestProposalSuite(t *testing.T) {
	suite.Run(t, new(ProposalSuite))
}

func (s *ProposalSuite) SetupSuite() {
	var lines []int
	for i := 1; i <= 30; i++ {
		lines = append(lines, i)
	}
	s.g = conformanceSizedFiles(lines...)
}

// row is the file-lines source row under anchor with minSample.
func (s *ProposalSuite) row(anchor, minSample int) types.ConformanceDistribution {
	key := types.ConformanceKey{Metric: types.ConformanceFileLines, Population: types.ConformancePopSource}
	o := types.ConformanceOptions{
		Limits:    map[types.ConformanceKey]types.ConformanceLimit{key: {Percentile: 95, Anchor: anchor}},
		MinSample: minSample, Step: 0.05,
	}
	row := findConformanceRow(s.T(), s.g.Conformance(o), types.ConformanceFileLines, types.ConformancePopSource, "")
	s.Equal(29, row.Live)
	return row
}

func (s *ProposalSuite) TestAnAnchorFarAboveTheLivePercentileProposesIt() {
	row := s.row(100, 30)
	s.Equal(29, row.Propose)
	s.Empty(row.Violations)
}

func (s *ProposalSuite) TestTooFewSamplesProposeNothing() {
	s.Zero(s.row(100, 31).Propose)
}

func (s *ProposalSuite) TestAnAnchorWithinOneStepProposesNothing() {
	row := s.row(30, 30)
	s.Zero(row.Propose)
	s.Empty(row.Violations)
}

func (s *ProposalSuite) TestALiveValueLooserThanTheAnchorViolates() {
	row := s.row(25, 30)
	s.Zero(row.Propose)
	s.Len(row.Violations, 5)
}

func TestConformanceIsDeterministic(t *testing.T) {
	g, o := lensFixture(), lensFixtureOptions()
	first := g.Conformance(o)
	for range 10 {
		assert.Equal(t, first, lensFixture().Conformance(o))
	}
}

func TestConformanceWithoutSymbolsIsUnknown(t *testing.T) {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: fileID("a.go"), Kind: types.KindFile, Source: "a.go"})
	out := g.Conformance(lensFixtureOptions())
	assert.Equal(t, types.VerdictUnknown, out.Answer.Verdict)
	assert.Empty(t, out.Distributions)
}

// nearestRank's float form agrees with the integer form precedent.go's importedPackages inlines.
func TestNearestRankMatchesTheIntegerForm(t *testing.T) {
	for n := 1; n <= 500; n++ {
		sorted := make([]int, n)
		for i := range sorted {
			sorted[i] = i
		}
		require.Equal(t, sorted[(95*n+99)/100-1], nearestRank(sorted, 95), "n=%d", n)
	}
	assert.Zero(t, nearestRank(nil, 95))
	assert.Equal(t, 1, nearestRank([]int{1, 2, 3}, 0))
	assert.Equal(t, 3, nearestRank([]int{1, 2, 3}, 100))
}

func TestPlatformTwin(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"x/fs_linux.go", "x/fs_darwin.go", true},
		{"x/fs_linux_amd64.go", "x/fs_darwin_arm64.go", true},
		{"x/fs_unix.go", "x/fs_other.go", true},
		{"x/fs_linux_test.go", "x/fs_windows_test.go", true},
		{"x/fs.go", "x/fs_linux.go", false},
		{"x/fs_linux.go", "x/fs_linux.go", false},
		{"x/fs_linux.go", "y/fs_darwin.go", false},
		{"x/fs_linux.go", "x/fs_darwin_test.go", false},
		{"x/fs_linux.go", "x/io_darwin.go", false},
		{"x/linux.go", "x/darwin.go", false},
		{"x/fs_linux.go", "x/fs_darwin.ts", false},
	} {
		assert.Equal(t, tc.want, platformTwin(tc.a, tc.b), "%s %s", tc.a, tc.b)
	}
}

func TestModuleRoot(t *testing.T) {
	assert.True(t, moduleRoot(symbolID(conformanceNS(""))))
	assert.False(t, moduleRoot(symbolID(conformanceNS("/internal/a"))))
	assert.False(t, moduleRoot(symbolID(conformanceNS("")+"Root().")))
}

// callSeqSamples feeds one call-sequence row per population: each callable's longest run
// shared with another, judged against the anchor like any metric.
func TestConformanceCallSequenceRow(t *testing.T) {
	s, _, _ := pipelinePair(8, "internal/b/b.go")
	g := s.graph()
	o := callSeqOptions()
	o.MinSample, o.Step = 1, 0.05

	row := findConformanceRow(t, g.Conformance(o), types.ConformanceCallSequence, types.ConformancePopSource, "")
	assert.Equal(t, []int{3, 8, 7}, []int{row.N, row.Live, row.Value},
		"A and B share eight steps, C shares one; the steps call nothing and the wrapper is no step")
	assert.Equal(t, []types.ConformanceItem{
		{ID: "internal/a/a.go#A", Source: "internal/a/a.go:1", Measure: 8},
		{ID: "internal/b/b.go#B", Source: "internal/b/b.go:1", Measure: 8},
	}, row.Violations)
}

// boundarySymbols is a command beside a library, an interface, a store writing through
// internal/file, and a package that exports a path but keeps no state.
func boundarySymbols() []types.KnowledgeSymbol {
	const (
		lib, ifc, file, store, plain, tool = "/internal/lib", "/internal/ifc", "/internal/file", "/internal/store", "/internal/plain", "/cmd/tool"
		libGo, ifcGo, fileGo, storeGo      = "internal/lib/lib.go", "internal/ifc/ifc.go", "internal/file/file.go", "internal/store/store.go"
		storeTest, plainGo, mainGo         = "internal/store/store_test.go", "internal/plain/plain.go", "cmd/tool/main.go"
	)
	fn := func(pkg, name, file, kind, sig string, line, tokens int, refs ...string) types.KnowledgeSymbol {
		s := conformanceSym(pkg, name, file, line, line+5, 40, "S"+name, tokens, refs...)
		s.Label, s.SymbolKind, s.Signature = strings.TrimRight(name, "().#"), kind, sig
		return s
	}
	delegate := fn(tool, "delegate().", mainGo, "Function", "func delegate() error", 20, 150)
	delegate.Calls = []types.KnowledgeSymbolCall{{Key: conformanceNS(lib) + "Do().", Count: 1}}
	return []types.KnowledgeSymbol{
		conformancePkg(lib, []string{libGo}, mainGo),
		conformancePkg(ifc, []string{ifcGo}, mainGo),
		conformancePkg(file, []string{fileGo}, storeGo),
		conformancePkg(store, []string{storeGo, storeTest}, mainGo, libGo),
		conformancePkg(plain, []string{plainGo}, mainGo),
		conformancePkg(tool, []string{mainGo}),

		fn(lib, "Do().", libGo, "Function", "func Do() error", 3, 40, mainGo),
		fn(lib, "Name().", libGo, "Function", "func Name() string", 10, 40, mainGo),
		fn(ifc, "Store#", ifcGo, "Interface", "type Store interface", 3, 20, mainGo),
		fn(file, "WriteFileAtomic().", fileGo, "Function", "func WriteFileAtomic(path string) error", 3, 40, storeGo),
		fn(store, "LogPath.", storeGo, "Constant", "const LogPath untyped string = \"log.jsonl\"", 3, 0, mainGo, libGo, storeTest),
		fn(store, "AnchorFile.", storeGo, "Constant", "const AnchorFile Kind = \"file\"", 5, 0, libGo),
		fn(store, "IsDir().", storeGo, "Function", "func IsDir(p string) bool", 7, 40, libGo),
		fn(store, "StoreDir().", storeGo, "Function", "func StoreDir() string", 10, 40, storeTest),
		fn(store, "Open().", storeGo, "Function", "func Open() error", 20, 40, mainGo),
		fn(plain, "QueueDir.", plainGo, "Constant", "const QueueDir untyped string = \"queue\"", 3, 0, mainGo),

		fn(tool, "main().", mainGo, "Function", "func main()", 3, 300),
		fn(tool, "compute().", mainGo, "Function", "func compute(n int) int", 10, 150),
		delegate,
		fn(tool, "parse().", mainGo, "Function", "func parse(args []string) error", 30, 150),
		fn(tool, "print().", mainGo, "Function", "func print(w io.Writer, rows []string)", 40, 150),
		fn(tool, "viaStore().", mainGo, "Function", "func viaStore(s ifc.Store, n int) error", 50, 150),
		fn(tool, "small().", mainGo, "Function", "func small(a, b string) string", 60, 50),
	}
}

func boundaryOptions() types.ConformanceOptions {
	return types.ConformanceOptions{MinSample: 1, Step: 0.05, Limits: map[types.ConformanceKey]types.ConformanceLimit{
		{Metric: types.ConformanceMainLogic, Population: types.ConformancePopMain}:         {Anchor: 119},
		{Metric: types.ConformanceStorePathExport, Population: types.ConformancePopSource}: {Anchor: 0},
	}}
}

func TestConformanceMainLogic(t *testing.T) {
	out := assembleLens(boundarySymbols()).Conformance(boundaryOptions())
	row := findConformanceRow(t, out, types.ConformanceMainLogic, types.ConformancePopMain, "")
	row.P50, row.P90, row.P95, row.P99, row.Live = 0, 0, 0, 0, 0
	assert.Equal(t, types.ConformanceDistribution{
		Key: row.Key, N: 7, Value: 119,
		Violations: []types.ConformanceItem{
			{ID: "cmd/tool/main.go#compute", Source: "cmd/tool/main.go:10", Measure: 150, Home: "internal/lib"},
		},
	}, row, "every callable of the command is sampled; main, a delegate, an args parser, a writer, an interface user and a small helper pass")
}

func TestConformanceStorePathExport(t *testing.T) {
	out := assembleLens(boundarySymbols()).Conformance(boundaryOptions())
	row := findConformanceRow(t, out, types.ConformanceStorePathExport, types.ConformancePopSource, "")
	row.P50, row.P90, row.P95, row.P99, row.Live = 0, 0, 0, 0, 0
	assert.Equal(t, types.ConformanceDistribution{
		Key: row.Key, N: 2,
		Violations: []types.ConformanceItem{
			{ID: "internal/store/store.go#LogPath", Source: "internal/store/store.go:3", Measure: 2, Home: "internal/store"},
		},
	}, row, "LogPath and StoreDir: Open, a typed constant and a predicate are no paths, and QueueDir's package keeps no state"+
		"; the test file and the store's own files do not count")
}

func TestConformanceFileSplitBuzz(t *testing.T) {
	t.Parallel()

	ws := testkit.NewWorkspace(t)
	const main = "fun main(args: [str]) > void {}\n"
	ws.Write("run.buzz", main)
	ws.Write("run_batch.buzz", main)
	ws.Write("run_tools.buzz", "fun helper() > void {}\n")
	ws.Write("build.buzz", `import "magus";
magus\project({});
`)
	ws.Write("build_all.buzz", `import "magus" as m;
m\project({});
`)
	ws.Write("build_foreign.buzz", `import "other" as magus;
magus\project({});
`)
	ws.Write("build_nested.buzz", `import "magus";
export fun helper() > void { magus\project({}); }
`)
	ws.Write("build_run.buzz", main)

	sh := assembleBuzz(ws.Root())
	g := mergeAll([]Shard{sh})
	g.Merge(nil, splitEdges(sh.Nodes, sh.Edges))
	var measured []string
	newConformanceIndex(g, types.ConformanceOptions{}).fileSplitSamples(func(_ types.ConformanceMetric, _ types.ConformancePopulation, _ string, item types.ConformanceItem) {
		measured = append(measured, item.ID)
	})
	assert.ElementsMatch(t, []string{"run_tools.buzz", "build_foreign.buzz", "build_nested.buzz", "build_run.buzz"}, measured)
}

func BenchmarkFileSplitSamples(b *testing.B) {
	sh := assembleSymbols(".", splitNameSymbols(), nil)
	g := mergeAll([]Shard{sh})
	g.Merge(nil, splitEdges(sh.Nodes, sh.Edges))
	x := newConformanceIndex(g, types.ConformanceOptions{})
	add := func(types.ConformanceMetric, types.ConformancePopulation, string, types.ConformanceItem) {}
	b.ReportAllocs()
	for b.Loop() {
		x.fileSplitSamples(add)
	}
}

func TestConformanceFileSplit(t *testing.T) {
	t.Parallel()

	sh := assembleSymbols(".", splitSymbols(), nil)
	g := assembleLens(splitSymbols())
	g.Merge(nil, splitEdges(sh.Nodes, sh.Edges))
	options := func(value int) types.ConformanceOptions {
		key := types.ConformanceKey{Metric: types.ConformanceFileSplit, Population: types.ConformancePopSource}
		return types.ConformanceOptions{MinSample: 1, Step: 0.05,
			Limits: map[types.ConformanceKey]types.ConformanceLimit{key: {Anchor: value}}}
	}

	row := findConformanceRow(t, g.Conformance(options(1500)), types.ConformanceFileSplit, types.ConformancePopSource, "")
	row.P50, row.P90, row.P95, row.P99, row.Live = 0, 0, 0, 0, 0
	assert.Equal(t, types.ConformanceDistribution{
		Key: row.Key, N: 2, Value: 1500,
		Violations: []types.ConformanceItem{
			{ID: "internal/r/r_tasks.go", Source: "internal/r/r_tasks.go:1", Measure: 1100, Own: 500, Home: "internal/r/r.go", Unshared: true, Digest: "r.go>r_tasks.go"},
			{ID: "internal/r/r_cache.go", Source: "internal/r/r_cache.go:1", Measure: 900, Own: 300, Home: "internal/r/r.go", Digest: "r.go>r_cache.go"},
		},
	}, row, "only the concept siblings, both of which would fit in r.go; a floor proposes nothing")

	row = findConformanceRow(t, g.Conformance(options(1000)), types.ConformanceFileSplit, types.ConformancePopSource, "")
	require.Len(t, row.Violations, 1)
	assert.Equal(t, "internal/r/r_cache.go", row.Violations[0].ID, "r.go with r_tasks.go would pass 1000 lines, so that split is owed")
}

// splitNameSymbols is two packages whose job.go is past 1500 lines. internal/a has no
// job_claim.go; internal/b has one, beside a test and a platform build that each name two
// concepts after job.go.
func splitNameSymbols() []types.KnowledgeSymbol {
	const (
		a, b                    = "/internal/a", "/internal/b"
		aRoot, aCallers         = "internal/a/job.go", "internal/a/job_claim_callers.go"
		bRoot, bClaim, bCallers = "internal/b/job.go", "internal/b/job_claim.go", "internal/b/job_claim_callers.go"
		bTest, bLinux           = "internal/b/job_lease_cache_test.go", "internal/b/job_lease_linux.go"
	)
	return []types.KnowledgeSymbol{
		conformancePkg(a, []string{aRoot, aCallers}),
		conformancePkg(b, []string{bRoot, bClaim, bCallers, bTest, bLinux}),
		conformanceSym(a, "Run().", aRoot, 3, 12, 2900, "S1", 90, aCallers),
		conformanceSym(a, "callers().", aCallers, 3, 12, 100, "S2", 90),
		conformanceSym(b, "Run().", bRoot, 3, 12, 2900, "S3", 90, bClaim),
		conformanceSym(b, "claim().", bClaim, 3, 12, 200, "S4", 90, bCallers),
		conformanceSym(b, "callers().", bCallers, 3, 12, 100, "S5", 90),
		conformanceSym(b, "TestLease().", bTest, 3, 12, 50, "S6", 90),
		conformanceSym(b, "lease().", bLinux, 3, 12, 40, "S7", 90),
	}
}

func TestConformanceFileSplitNamesOneConcept(t *testing.T) {
	t.Parallel()

	sh := assembleSymbols(".", splitNameSymbols(), nil)
	g := assembleLens(splitNameSymbols())
	g.Merge(nil, splitEdges(sh.Nodes, sh.Edges))
	key := types.ConformanceKey{Metric: types.ConformanceFileSplit, Population: types.ConformancePopSource}
	o := types.ConformanceOptions{MinSample: 1, Step: 0.05,
		Limits: map[types.ConformanceKey]types.ConformanceLimit{key: {Anchor: 1500}},
	}

	row := findConformanceRow(t, g.Conformance(o), types.ConformanceFileSplit, types.ConformancePopSource, "")
	// The distribution is the population's, which other tests pin; this one judges names.
	row.N, row.P50, row.P90, row.P95, row.P99, row.Live, row.Value, row.Propose = 0, 0, 0, 0, 0, 0, 0, 0
	assert.Equal(t, types.ConformanceDistribution{Key: key, Violations: []types.ConformanceItem{
		{ID: "internal/a/job_claim_callers.go", Source: "internal/a/job_claim_callers.go:1", Measure: 3000, Own: 100,
			Home: "internal/a/job.go", Rename: "internal/a/job_claim.go", Digest: "job.go>job_claim_callers.go"},
		{ID: "internal/b/job_claim_callers.go", Source: "internal/b/job_claim_callers.go:1", Measure: 300, Own: 100,
			Home: "internal/b/job_claim.go", Digest: "job_claim.go>job_claim_callers.go"},
	}}, row, "a root past 1500 passes a split by size, never a name splitting two concepts off it"+
		"; beside job_claim.go, job_claim_callers.go splits job_claim.go and would fit in it"+
		"; the test and the linux build are never findings")
}

// MainLogicReachSuite pins which references in a command's body count as a
// call into another package. compute in cmd/tool/main.go spans lines 10-15.
type MainLogicReachSuite struct {
	suite.Suite
}

func TestMainLogicReachSuite(t *testing.T) {
	suite.Run(t, new(MainLogicReachSuite))
}

const kitGo = "libs/kit/kit.go"

// kitSym is a symbol of module example.com/kit that main.go references on
// line.
func kitSym(desc, kind string, line int) types.KnowledgeSymbol {
	ns := "gomod example.com/kit `example.com/kit`/"
	return types.KnowledgeSymbol{
		Key: ns + desc, Language: "go", Namespace: ns, SymbolKind: kind,
		Source: kitGo + ":3", DefEndLine: 8, SourceLines: 10, Defs: []string{kitGo},
		Refs: []types.KnowledgeSymbolRef{{Path: "cmd/tool/main.go", Count: 1, Lines: []int{line}}},
	}
}

// flagged lists the main-logic violations beside extra.
func (s *MainLogicReachSuite) flagged(extra ...types.KnowledgeSymbol) []string {
	syms := append(boundarySymbols(), extra...)
	row := findConformanceRow(s.T(), assembleLens(syms).Conformance(boundaryOptions()),
		types.ConformanceMainLogic, types.ConformancePopMain, "")
	var out []string
	for _, v := range row.Violations {
		out = append(out, v.ID)
	}
	return out
}

func (s *MainLogicReachSuite) TestACallIntoAnotherModuleIsAPackageCall() {
	s.Empty(s.flagged(kitSym("Say().", "Function", 12)))
}

func (s *MainLogicReachSuite) TestACallOutsideTheBodyIsNotItsCall() {
	s.Equal([]string{"cmd/tool/main.go#compute"}, s.flagged(kitSym("Say().", "Function", 5)))
}

func (s *MainLogicReachSuite) TestATypeOfAnotherModuleIsNoCall() {
	s.Equal([]string{"cmd/tool/main.go#compute"}, s.flagged(kitSym("Writer#", "Struct", 12)))
}

func (s *MainLogicReachSuite) TestACallOutsideTheWorkspaceIsNoPackageCall() {
	dep := kitSym("Say().", "Function", 12)
	dep.Source, dep.Defs = "", nil
	s.Equal([]string{"cmd/tool/main.go#compute"}, s.flagged(dep))
}

// ConformanceIdentitySuite pins that a violation keeps its declaration's
// identity, so a base and a head measure of one move agree on it.
type ConformanceIdentitySuite struct {
	suite.Suite
}

func TestConformanceIdentitySuite(t *testing.T) {
	suite.Run(t, new(ConformanceIdentitySuite))
}

func withDigest(sym types.KnowledgeSymbol, digest string) types.KnowledgeSymbol {
	sym.BodyDigest = digest
	return sym
}

// packageSplitSymbols is a module where internal/w imports lib and types and
// references Set and its method M. When moved, Set lives in types/agent.
func packageSplitSymbols(moved bool, mDigest string) []types.KnowledgeSymbol {
	const w, wGo, lib, libGo, typesGo = "/internal/w", "internal/w/w.go", "/lib", "lib/l.go", "types/t.go"
	home, homeGo := "/types", typesGo
	if moved {
		home, homeGo = "/types/agent", "types/agent/t.go"
	}
	syms := []types.KnowledgeSymbol{
		conformancePkg(w, []string{wGo}),
		conformancePkg(lib, []string{libGo}, wGo),
		conformancePkg("/types", []string{typesGo}, wGo),
		conformanceSym(w, "W().", wGo, 3, 4, 10, "", 0),
		withDigest(conformanceSym(lib, "L().", libGo, 3, 4, 10, "", 0, wGo), "dL"),
		withDigest(conformanceSym("/types", "Keep().", typesGo, 40, 41, 50, "", 0, wGo), "dKeep"),
		withDigest(conformanceSym(home, "Set#", homeGo, 3, 5, 40, "", 0, wGo), "dSet"),
		withDigest(conformanceSym(home, "Set#M().", homeGo, 7, 30, 40, "", 0, wGo), mDigest),
	}
	if moved {
		syms = append(syms, conformancePkg(home, []string{homeGo}, wGo))
	}
	return syms
}

func splitOptions() types.ConformanceOptions {
	return types.ConformanceOptions{MinSample: 1, Limits: map[types.ConformanceKey]types.ConformanceLimit{
		{Metric: types.ConformanceImportedPackages, Population: types.ConformancePopSource}: {Anchor: 2},
		{Metric: types.ConformanceFuncLines, Population: types.ConformancePopSource}:        {Anchor: 8},
	}}
}

func (s *ConformanceIdentitySuite) TestAViolationCarriesItsBodyDigest() {
	out := assembleLens(packageSplitSymbols(true, "dM")).Conformance(splitOptions())
	s.Equal([]types.ConformanceItem{
		{ID: "types/agent/t.go#Set.M", Source: "types/agent/t.go:7", Measure: 24, Digest: "dM"},
	}, findConformanceRow(s.T(), out, types.ConformanceFuncLines, types.ConformancePopSource, "").Violations)
}

func (s *ConformanceIdentitySuite) TestAnImportCarriesTheDigestsItReaches() {
	out := assembleLens(packageSplitSymbols(true, "dM")).Conformance(splitOptions())
	s.Equal([]types.ConformanceItem{{ID: "internal/w", Source: "internal/w", Measure: 3, Digest: "imports:lib,types,types/agent", Imports: []types.ConformanceImport{
		{Dir: "lib", Digests: []string{"dL"}},
		{Dir: "types", Digests: []string{"dKeep"}},
		{Dir: "types/agent", Digests: []string{"dSet"}},
	}}}, findConformanceRow(s.T(), out, types.ConformanceImportedPackages, types.ConformancePopSource, "internal").Violations,
		"a reference to M reaches Set, the declaration that owns it")
}

// The ceiling pairs base and head items by digest first. An export keeps its digest when
// its package is renamed, and only its ID moves.
func (s *ConformanceIdentitySuite) TestARenamedPackageKeepsAnExportsDigest() {
	exported := func(dir string) []types.ConformanceItem {
		file := dir + "/plan.go"
		return exportScope(assembleLens([]types.KnowledgeSymbol{
			conformancePkg("/"+dir, []string{file}),
			conformanceSym("/"+dir, "Resolve().", file, 1, 2, 2, "", 0),
		}), lensFixtureOptions())
	}
	s.Equal([]types.ConformanceItem{{ID: "internal/job/plan.go#Resolve", Source: "internal/job/plan.go:1", Measure: 1, Digest: "plan.go#Resolve"}}, exported("internal/job"))
	s.Equal([]types.ConformanceItem{{ID: "internal/jobs/plan.go#Resolve", Source: "internal/jobs/plan.go:1", Measure: 1, Digest: "plan.go#Resolve"}}, exported("internal/jobs"))
}

func (s *ConformanceIdentitySuite) TestAnImportReachingNoDigestIsUnknown() {
	syms := packageSplitSymbols(true, "dM")
	syms[len(syms)-3].BodyDigest = ""
	out := assembleLens(syms).Conformance(splitOptions())
	row := findConformanceRow(s.T(), out, types.ConformanceImportedPackages, types.ConformancePopSource, "internal")
	s.Equal(types.ConformanceImport{Dir: "types/agent"}, row.Violations[0].Imports[2])
}

func (s *ConformanceIdentitySuite) TestPackagesKeepImportsAndTopLevelDigests() {
	s.Equal([]types.ConformancePackage{
		{Dir: "internal/w", Imports: []string{"lib", "types"}},
		{Dir: "lib", Digests: []string{"dL"}},
		{Dir: "types", Digests: []string{"dKeep", "dSet"}},
	}, assembleLens(packageSplitSymbols(false, "dM")).ConformancePackages(splitOptions()),
		"M is a member of Set, not a top-level declaration")
}

func (s *ConformanceIdentitySuite) TestACloneGroupCarriesItsMembersDigests() {
	syms := lensSymbols()
	for i := range syms {
		switch syms[i].Key {
		case conformanceNS("/internal/a") + "F().":
			syms[i].BodyDigest = "dF"
		case conformanceNS("/internal/b") + "G().":
			syms[i].BodyDigest = "dG"
		}
	}
	out := assembleLens(syms).Conformance(lensFixtureOptions())
	clones := findConformanceRow(s.T(), out, types.ConformanceCloneTokens, types.ConformancePopSource, "")
	s.Equal("dF,dG", clones.Violations[0].Digest)
}
