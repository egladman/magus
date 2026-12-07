package agent

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/types"
)

func writeToolFiles(t *testing.T, root string, files []types.AgentFile) {
	t.Helper()
	for _, f := range files {
		path := filepath.Join(root, f.Path)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(f.Content), 0o644))
	}
}

func shellRow() []types.HarnessTool {
	return []types.HarnessTool{{Name: "Shell", Capability: types.ToolRuns}}
}

// The directory is one file per capability that has a row, a tool name a line in sorted
// order, and the version, which marks the directory installed.
func TestHarnessToolsFilesAreOneFilePerCapability(t *testing.T) {
	tools := types.HarnessTools{Dir: "host/magus/tools", Tools: []types.HarnessTool{
		{Name: "Shell", Capability: types.ToolRuns},
		{Name: "Read", Capability: types.ToolReads},
		{Name: "Glob", Capability: types.ToolReads},
		{Name: "Todo", Capability: types.ToolInert},
	}}
	assert.Equal(t, []types.AgentFile{
		{Path: "host/magus/tools/runs", Content: "Shell\n"},
		{Path: "host/magus/tools/reads", Content: "Glob\nRead\n"},
		{Path: "host/magus/tools/inert", Content: "Todo\n"},
		{Path: "host/magus/tools/version", Content: "magus.tool-rows/v1alpha1\n"},
	}, ToolFiles(tools, nil))
}

// Holds names every file install writes, including a capability file this table has no row
// for, and nothing else, in this directory or beside it.
func TestHarnessToolsHoldsEveryFileInstallWrites(t *testing.T) {
	tools := types.HarnessTools{Dir: "host/magus/tools", Tools: shellRow()}
	for _, f := range ToolFiles(types.HarnessTools{Dir: tools.Dir}, &ModelFacts{}) {
		assert.True(t, tools.Holds(f.Path), f.Path)
	}
	for _, c := range types.ToolCapabilities() {
		assert.True(t, tools.Holds(path.Join(tools.Dir, string(c))), c)
	}
	for _, other := range []string{
		"host/magus/tools/notes",
		"host/magus/tools/runs/extra",
		"host/magus/runs",
		"other/tools/runs",
		"runs",
		"host/magus/tools",
	} {
		assert.False(t, tools.Holds(other), other)
	}
}

func TestReadToolRowsReadsBackWhatFilesWrote(t *testing.T) {
	root := t.TempDir()
	writeToolFiles(t, root, ToolFiles(types.HarnessTools{Dir: "tools", Tools: []types.HarnessTool{
		{Name: "Shell", Capability: types.ToolRuns},
		{Name: "Browse", Capability: types.ToolNetwork},
	}}, nil))

	rows := readToolRows(root, "tools")
	require.NoError(t, rows.Err)
	assert.Equal(t, types.ToolRuns, rows.Capability("Shell"))
	assert.Equal(t, types.ToolNetwork, rows.Capability("Browse"))
	assert.Empty(t, rows.Capability("Stranger"))
}

type StaleToolRowsSuite struct{ suite.Suite }

func TestStaleToolRowsSuite(t *testing.T) {
	suite.Run(t, new(StaleToolRowsSuite))
}

func (s *StaleToolRowsSuite) TestRefusesVersionOneRows() {
	root := s.T().TempDir()
	files := ToolFiles(types.HarnessTools{Dir: "tools", Tools: shellRow()}, nil)
	for i, f := range files {
		if path.Base(f.Path) == types.ToolVersionFile {
			files[i].Content = "1\n"
		}
	}
	writeToolFiles(s.T(), root, files)

	rows := readToolRows(root, "tools")
	s.ErrorContains(rows.Err, "the tool rows at tools: record is 1, and this reader reads only magus.tool-rows/v1alpha1")
	s.Empty(rows.Capability("Shell"))
}

func testModelFacts(t testing.TB) *ModelFacts {
	t.Helper()
	tiers, err := tier.NewSet(tier.Declaration{
		Enum: "Tier", Site: "magusfile.buzz:7", Cases: []string{"economy", "standard"}, Default: 1,
		Bounds: []tier.Bounds{{MaxLive: 4}, {MaxContext: 150_000}},
		Skills: []tier.SkillVariant{tier.SkillVariantShort, tier.SkillVariantFull},
		Hosts:  map[string][]string{"host": {"small", "large"}},
	})
	require.NoError(t, err)
	return &ModelFacts{Tiers: tiers, Rows: []model.Row{
		{ID: "small-1", Tier: "economy", Alias: "small", Window: 200_000, Price: budget.Price{Input: 1, Output: 5}},
		{ID: "large-1", Tier: "standard", Alias: "large", Window: 1_000_000, Price: budget.Price{Input: 3, CacheWrite5m: 3.75, CacheWrite1h: 6, CacheRead: 0.3, Output: 15, LongContext: &budget.PriceStep{Above: 200_000, Multiplier: 2}}},
	}}
}

func TestToolRowsModelsReadBackWhatFilesWrote(t *testing.T) {
	root := t.TempDir()
	want := testModelFacts(t)
	writeToolFiles(t, root, ToolFiles(types.HarnessTools{Dir: "tools", Tools: shellRow()}, want))

	got, err := readToolRows(root, "tools").Models()
	require.NoError(t, err)
	assert.Equal(t, want.Rows, got.Rows)
	require.NotNil(t, got.Tiers)
	assert.Equal(t, encodeTiers(want.Tiers), encodeTiers(got.Tiers), "every field of the declaration survives")
	_, err = got.Tiers.Parse("premium")
	assert.EqualError(t, err, `"premium" is not a model tier: enum Tier at magusfile.buzz:7 declares economy, standard`)
}

// A workspace that declares no tiers writes an empty tiers file, which reads back as none
// rather than as a missing file.
func TestToolRowsModelsWithoutTiersReadAsNone(t *testing.T) {
	root := t.TempDir()
	files := ToolFiles(types.HarnessTools{Dir: "tools"}, &ModelFacts{})
	for _, f := range files {
		plan, err := planWholeFile(root, f.Path, f.Content)
		require.NoError(t, err)
		require.NotEmpty(t, plan.Changes, "a missing %s must be installed even when empty", f.Path)
	}
	writeToolFiles(t, root, files)
	for _, f := range files {
		plan, err := planWholeFile(root, f.Path, f.Content)
		require.NoError(t, err)
		assert.Empty(t, plan.Changes, "reinstalling %s must be a no-op", f.Path)
	}

	got, err := readToolRows(root, "tools").Models()
	require.NoError(t, err)
	assert.Equal(t, ModelFacts{}, got)
}

// Every way to have no model facts says why and names the install that rewrites them.
func TestToolRowsModelsSayWhyThereAreNone(t *testing.T) {
	root := t.TempDir()
	writeToolFiles(t, root, ToolFiles(types.HarnessTools{Dir: "bare", Tools: shellRow()}, nil))
	broken := ToolFiles(types.HarnessTools{Dir: "broken"}, testModelFacts(t))
	for i, f := range broken {
		if path.Base(f.Path) == types.ToolTiersFile {
			broken[i].Content = "{\n{\n"
		}
	}
	writeToolFiles(t, root, broken)

	for name, tc := range map[string]struct{ dir, says string }{
		"no rows":          {"missing", "no tool rows at missing"},
		"written before":   {"bare", "no model rows at bare"},
		"a malformed file": {"broken", "the model tiers at broken do not read"},
	} {
		_, err := readToolRows(root, tc.dir).Models()
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), tc.says, name)
		assert.Contains(t, err.Error(), "magus agent harness install", name)
	}
	_, err := ToolRows{}.Models()
	assert.EqualError(t, err, "no tool rows were read")
}

// BenchmarkToolRowsModels is what a hook pays for the model facts once a judgment asks for
// them: the two files install writes, read and decoded, in place of loading the workspace
// to ask each harness spell for its rows and the magusfile for its tiers.
func BenchmarkToolRowsModels(b *testing.B) {
	root := b.TempDir()
	for _, f := range ToolFiles(types.HarnessTools{Dir: "tools", Tools: shellRow()}, testModelFacts(b)) {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(f.Path)), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f.Path), []byte(f.Content), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	rows := readToolRows(root, "tools")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := rows.Models(); err != nil {
			b.Fatal(err)
		}
	}
}

// Every way to have no table names the install that writes one, and knows no tool.
func TestReadToolRowsSaysWhyThereAreNone(t *testing.T) {
	root := t.TempDir()
	stale := ToolFiles(types.HarnessTools{Dir: "stale", Tools: shellRow()}, nil)
	stale[len(stale)-1].Content = "0\n"
	writeToolFiles(t, root, stale)

	for name, tc := range map[string]struct{ dir, says string }{
		"no directory named": {"", "no tool rows directory was named"},
		"never installed":    {"missing", "no tool rows at missing"},
		"another layout":     {"stale", "is 0, and this reader reads only magus.tool-rows/v1alpha1"},
	} {
		rows := readToolRows(root, tc.dir)
		require.Error(t, rows.Err, name)
		assert.Contains(t, rows.Err.Error(), tc.says, name)
		assert.Contains(t, rows.Err.Error(), "magus agent harness install", name)
		assert.Empty(t, rows.Capability("Shell"), name)
	}
}

func TestValidateHarnessToolsRefusesWhatTheGuardCannotRead(t *testing.T) {
	row := func(name string, c types.ToolCapability) types.HarnessTool {
		return types.HarnessTool{Name: name, Capability: c}
	}
	for name, tc := range map[string]struct {
		tools types.HarnessTools
		err   string
	}{
		"absolute dir":       {types.HarnessTools{Dir: "/abs"}, "dir must be a workspace-relative path"},
		"unknown capability": {types.HarnessTools{Dir: "d", Tools: []types.HarnessTool{row("X", "flies")}}, `row 1 (X): capability "flies" is none of runs, reads, writes, spawns, continues, network, inert`},
		"no capability":      {types.HarnessTools{Dir: "d", Tools: []types.HarnessTool{row("X", "")}}, `row 1 (X): capability "" is none of runs, reads, writes, spawns, continues, network, inert`},
		"two rows":           {types.HarnessTools{Dir: "d", Tools: []types.HarnessTool{row("X", types.ToolRuns), row("X", types.ToolInert)}}, "row 2: X is declared twice"},
		"a name with a line": {types.HarnessTools{Dir: "d", Tools: []types.HarnessTool{row("X\nY", types.ToolRuns)}}, "row 1: name must be one non-empty line"},
	} {
		assert.EqualError(t, validateHarnessTools(tc.tools), tc.err, name)
	}
	assert.NoError(t, validateHarnessTools(types.HarnessTools{Dir: "d", Tools: shellRow()}))
}

// The hook names only its host: the rows are the directory whose host file names it, and
// the limits are the ones install wrote beside them.
func TestFindToolRowsByHost(t *testing.T) {
	root := t.TempDir()
	limits := types.Limits{ForegroundDefaultMs: 120000, ResumesOnBackgroundFrom: "2.1.299", ObservesSkillLoads: true}
	for _, host := range []string{"claude-code", "codex"} {
		tools := types.HarnessTools{Dir: filepath.Join("."+host, "magus", "tools"), Tools: shellRow()}
		writeToolFiles(t, root, append(ToolFiles(tools, nil), hostFiles(tools.Dir, host, limits)...))
	}

	rows := FindToolRows(root, "claude-code")
	require.NoError(t, rows.Err)
	assert.Equal(t, ".claude-code/magus/tools", rows.Dir)
	got, err := rows.Limits()
	require.NoError(t, err)
	assert.Equal(t, limits, got)

	missing := FindToolRows(root, "cursor")
	require.Error(t, missing.Err)
	assert.Contains(t, missing.Err.Error(), "no tool rows are installed for cursor")
	_, err = missing.Limits()
	require.Error(t, err)
}

// installedPrimary is a primary checkout with claude-code tool rows installed and a linked
// worktree of it that holds none, as a fresh .claude/worktrees/agent-* checkout does.
func installedPrimary(t *testing.T) (primary, worktree string) {
	t.Helper()
	primary = t.TempDir()
	tools := types.HarnessTools{Dir: ".claude/magus/tools", Tools: shellRow()}
	writeToolFiles(t, primary, append(ToolFiles(tools, nil), hostFiles(tools.Dir, "claude-code", types.Limits{})...))
	worktree = filepath.Join(primary, ".claude", "worktrees", "agent-1")
	gitdir := filepath.Join(primary, ".git", "worktrees", "agent-1")
	require.NoError(t, os.MkdirAll(worktree, 0o755))
	require.NoError(t, os.MkdirAll(gitdir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(worktree, ".git"), fmt.Appendf(nil, "gitdir: %s\n", gitdir), 0o644))
	return primary, worktree
}

func TestFindToolRowsFallsBackToThePrimaryCheckoutAndSaysSo(t *testing.T) {
	primary, worktree := installedPrimary(t)

	rows := FindToolRows(worktree, "claude-code")
	require.NoError(t, rows.Err)
	assert.Equal(t, primary, rows.FellBackTo)
	assert.NotEmpty(t, rows.Capability("Shell"))
}

func TestFindToolRowsPrefersTheCheckoutsOwnRows(t *testing.T) {
	_, worktree := installedPrimary(t)
	tools := types.HarnessTools{Dir: ".claude/magus/tools", Tools: shellRow()}
	writeToolFiles(t, worktree, append(ToolFiles(tools, nil), hostFiles(tools.Dir, "claude-code", types.Limits{})...))

	rows := FindToolRows(worktree, "claude-code")
	require.NoError(t, rows.Err)
	assert.Empty(t, rows.FellBackTo)
}

func TestFindToolRowsStillFailsWhenNeitherCheckoutInstalledThem(t *testing.T) {
	primary, worktree := installedPrimary(t)
	require.NoError(t, os.RemoveAll(filepath.Join(primary, ".claude", "magus")))

	rows := FindToolRows(worktree, "claude-code")
	require.Error(t, rows.Err)
	assert.Empty(t, rows.FellBackTo)
	assert.Equal(t, "claude-code", rows.Host)
}
