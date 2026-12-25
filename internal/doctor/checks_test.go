package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/proc"
	"github.com/egladman/magus/internal/proc/endpoint"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// writeJournal fabricates the run journal StalledTargets reads: one JSONL record per
// target result, with "pass" meaning it executed and "cached" meaning it replayed. root
// is the workspace root, so the journal lands under .magus/runs where runner.cacheDir
// looks for it.
func writeJournal(t *testing.T, root string, records []map[string]any) {
	t.Helper()
	dir := filepath.Join(root, ".magus", cache.RunsDir)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	var b strings.Builder
	for _, rec := range records {
		line, err := codecjson.Marshal(rec)
		require.NoError(t, err)
		b.Write(line)
		b.WriteByte('\n')
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "run-1.jsonl"), []byte(b.String()), 0o644))
}

func ranNTimes(project, target string, n int) []map[string]any {
	out := make([]map[string]any, 0, n)
	for range n {
		out = append(out, map[string]any{
			"kind": "result", "project": project, "target": target,
			"status": "pass", "duration_ms": 3000, // above MinAvgMsForYield
		})
	}
	return out
}

// TestCacheYieldExemptsSkipCacheTargets is the MGS1009 fix. A drift gate declares
// skip_cache precisely so it always runs, so "0 cached" is the designed outcome and
// reporting it fails a workspace for being correct.
func TestCacheYieldExemptsSkipCacheTargets(t *testing.T) {
	dir := t.TempDir()
	writeJournal(t, dir, ranNTimes(".", "generate:rw", 12))

	projects := []*types.Project{{
		Path: ".",
		TargetPolicies: map[string]types.Target{
			"generate": {SkipCache: true, SkipCacheReason: "is the drift gate itself"},
		},
	}}
	r := &runner{root: dir, ws: detectingWorkspace{}}

	got := r.checkCacheYield(projects)

	assert.Equal(t, check.Check{
		Name:    "cache-yield",
		Status:  check.OK,
		Message: "no target is running uncached (1 declared skip_cache)",
	}, got, "the charm suffix must not defeat the policy lookup, and the exemption stays visible")
}

// TestCacheYieldStillReportsUndeclaredTargets keeps the teeth: a target that never
// replays and never claimed it would is the finding the check exists for.
func TestCacheYieldStillReportsUndeclaredTargets(t *testing.T) {
	dir := t.TempDir()
	records := append(ranNTimes(".", "generate:rw", 12), ranNTimes("docs", "build", 9)...)
	writeJournal(t, dir, records)

	projects := []*types.Project{{
		Path:           ".",
		TargetPolicies: map[string]types.Target{"generate": {SkipCache: true, SkipCacheReason: "drift gate"}},
	}, {Path: "docs"}}
	r := &runner{root: dir, ws: detectingWorkspace{}}

	got := r.checkCacheYield(projects)

	require.Equal(t, check.Fail, got.Status)
	require.Len(t, got.Details, 2, "one finding plus the advice line")
	assert.Contains(t, got.Details[0], "docs build: 9 runs, 0 cached")
	assert.NotContains(t, strings.Join(got.Details, "\n"), "generate",
		"the skip_cache target is excluded, not merely sorted below")
}

// TestCacheYieldAdviceNamesBothCauses pins the wording. The old line asserted a wide
// footprint, which is wrong for a version-stamped binary: go-build embeds `git describe`
// and the commit hash, so every commit mints a new key and no footprint change fixes it.
func TestCacheYieldAdviceNamesBothCauses(t *testing.T) {
	dir := t.TempDir()
	writeJournal(t, dir, ranNTimes(".", "go-build:rw", 9))

	r := &runner{root: dir, ws: detectingWorkspace{}}
	got := r.checkCacheYield(nil)

	require.Equal(t, check.Fail, got.Status)
	advice := got.Details[len(got.Details)-1]
	assert.Contains(t, advice, "wider than it reads", "the footprint cause")
	assert.Contains(t, advice, "volatile state", "the version-stamp cause")
}

// deadOutputRepository builds the shape that broke CI: a project declaring two generated trees as
// outputs, one COMMITTED (src/gen, written by buf-generate) and one untracked (gen/, written by
// the build). built controls whether the build has run.
func deadOutputRepository(t *testing.T, built bool) string {
	t.Helper()
	repo := testkit.NewRepository(t, map[string]string{
		// Anchored, as the real one is (`console/gen/`). A bare `gen/` matches at any
		// depth and would swallow src/gen too, collapsing the two cases this fixture exists
		// to keep apart.
		".gitignore": "/gen/\n",
		// Nested exactly as console/src/gen is, so `src/gen/*` globs to a DIRECTORY. That is
		// the case the tracked lookup has to survive: ls-files echoes the files underneath a
		// directory argument, never the directory itself.
		"src/gen/magus/activity/v1alpha1/activity_pb.ts": "// generated, committed\n",
	})
	if built {
		repo.Write("gen/index.html", "<html></html>")
	}
	return repo.Root()
}

func deadOutputProject(dir string) *types.Project {
	return &types.Project{Path: "console", Name: "console", Dir: dir, Outputs: types.MustParseGlobs("gen/**", "src/gen/**")}
}

// TestDeadOutputGlobsIgnoresCommittedOutputs is the regression. On a fresh clone src/gen/**
// matches (it is committed) while gen/** does not (it is gitignored and unbuilt), and reading
// that as "the project was built, so gen/** is dead" failed `magus doctor` on every CI runner
// while passing on every developer machine, where gen/ had already been built.
func TestDeadOutputGlobsIgnoresCommittedOutputs(t *testing.T) {
	repo := deadOutputRepository(t, false)
	r := &runner{root: repo, ws: detectingWorkspace{}}

	got := r.checkDeadOutputGlobs(t.Context(), []*types.Project{deadOutputProject(repo)})

	assert.Equal(t, check.Check{
		Name:    "dead-output-globs",
		Status:  check.OK,
		Message: "no dead output globs",
	}, got, "a committed generated tree is not evidence the project was built")
}

// TestDeadOutputGlobsReportsOnceBuilt keeps the teeth. Once an UNTRACKED output exists the
// project really has been built, so a sibling glob still matching nothing is the genuine
// finding the check exists for: a target inheriting it fails its snapshot on a cold cache.
func TestDeadOutputGlobsReportsOnceBuilt(t *testing.T) {
	repo := deadOutputRepository(t, true)
	p := deadOutputProject(repo)
	p.Outputs = types.MustParseGlobs("gen/**", "src/gen/**", "dist/**")
	r := &runner{root: repo, ws: detectingWorkspace{}}

	got := r.checkDeadOutputGlobs(t.Context(), []*types.Project{p})

	assert.Equal(t, check.Check{
		Status:  check.Fail,
		Details: []string{`console: output glob "dist/**" matched no files while the project's other outputs did`},
	}, withoutWording(got), "only dist/** is dead; gen/** is built and src/gen/** is committed")
}

// TestDeadOutputGlobsWithoutTrackedReporter pins the degrade path: with no VCS to ask, presence
// is the only signal there is, so the check keeps its pre-existing behavior rather than
// silently reporting nothing.
func TestDeadOutputGlobsWithoutTrackedReporter(t *testing.T) {
	dir := t.TempDir() // not a repository, so vcs.Resolve finds nothing
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "src", "gen"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src", "gen", "a.ts"), []byte("x"), 0o644))
	r := &runner{root: dir, ws: detectingWorkspace{}}

	got := r.checkDeadOutputGlobs(t.Context(), []*types.Project{deadOutputProject(dir)})

	assert.Equal(t, check.Check{
		Status:  check.Fail,
		Details: []string{`console: output glob "gen/**" matched no files while the project's other outputs did`},
	}, withoutWording(got))
}

// TestDeadOutputGlobsJudgesAGlobByWhatItsExclusionsLeave: an exclusion matches nothing by
// design and is never itself dead, while a glob whose every match is excluded produces
// nothing a snapshot keeps, which is the dead shape.
func TestDeadOutputGlobsJudgesAGlobByWhatItsExclusionsLeave(t *testing.T) {
	dir := t.TempDir() // not a repository, so presence is the evidence
	for _, rel := range []string{"src/gen/a.ts", "gen/hand.ts"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte("x"), 0o644))
	}
	p := deadOutputProject(dir)
	p.Outputs = types.MustParseGlobs("src/gen/**", "gen/*.ts", "!gen/hand.ts")
	r := &runner{root: dir, ws: detectingWorkspace{}}

	got := r.checkDeadOutputGlobs(t.Context(), []*types.Project{p})

	assert.Equal(t,
		[]string{`console: output glob "gen/*.ts" matched no files while the project's other outputs did`},
		got.Details)
}

// TestOutputOwnedByTwoTargets is MGS1020. The failing shape is a generator and a formatter
// both declaring a gen/ tree: no ordering resolves it, so it has to be reported rather than
// scheduled around.
func TestOutputOwnedByTwoTargets(t *testing.T) {
	var r *runner

	t.Run("two targets on one glob is reported", func(t *testing.T) {
		got := r.checkOutputOwnedByTwoTargets([]*types.Project{{
			Path: "docs", Name: "docs",
			TargetOutputs: map[string][]types.OutputRef{
				"generate": {{Glob: "gen/**"}},
				"format":   {{Glob: "gen/**"}},
			},
		}})
		assert.Equal(t, check.Check{
			Status:  check.Fail,
			Details: []string{`docs: output glob "gen/**" is declared by format and generate`},
		}, withoutWording(got), "owners are sorted so the message is stable")
	})

	t.Run("one owner per glob is fine", func(t *testing.T) {
		got := r.checkOutputOwnedByTwoTargets([]*types.Project{{
			Path: "docs", Name: "docs",
			TargetOutputs: map[string][]types.OutputRef{
				"generate":     {{Glob: "gen/**"}},
				"build-assets": {{Glob: "gen/assets/app.js"}},
			},
		}})
		assert.Equal(t, check.Check{
			Name:    "output-ownership",
			Status:  check.OK,
			Message: "every declared output has one owning target",
		}, got, "distinct globs are not an overlap, even nested ones")
	})

	t.Run("two targets excluding one file do not own it", func(t *testing.T) {
		got := r.checkOutputOwnedByTwoTargets([]*types.Project{{
			Path: "docs", Name: "docs",
			TargetOutputs: map[string][]types.OutputRef{
				"generate": {{Glob: "gen/*.go", Except: []string{"gen/runtime.go"}}},
				"format":   {{Glob: "gen/*.md", Except: []string{"gen/runtime.go"}}},
			},
		}})
		assert.Equal(t, check.OK, got.Status)
	})

	t.Run("one target repeating a glob is not two owners", func(t *testing.T) {
		got := r.checkOutputOwnedByTwoTargets([]*types.Project{{
			Path: "docs", Name: "docs",
			TargetOutputs: map[string][]types.OutputRef{
				"generate": {{Glob: "gen/**"}, {Glob: "gen/**"}},
			},
		}})
		assert.Equal(t, check.OK, got.Status)
	})
}

// TestGlobOutputs_CrossesDirectories pins the reason this uses doublestar. filepath.Glob's
// `*` does not cross separators, so the previous `**` -> `*` rewrite silently matched
// nothing two levels deep and reported a live output as a dead glob.
func TestGlobOutputs_CrossesDirectories(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "gen", "a", "b"), 0o755))
	deep := filepath.Join(dir, "gen", "a", "b", "c.js")
	require.NoError(t, os.WriteFile(deep, []byte("x"), 0o644))
	shallow := filepath.Join(dir, "gen", "top.js")
	require.NoError(t, os.WriteFile(shallow, []byte("x"), 0o644))

	hits, err := globOutputs(dir, "gen/**/*.js")
	require.NoError(t, err)
	assert.Contains(t, hits, deep, "a file two directories deep must match gen/**/*.js")

	hits, err = globOutputs(dir, "gen/*.js")
	require.NoError(t, err)
	assert.Contains(t, hits, shallow)
	assert.NotContains(t, hits, deep, "a single star must still not cross a separator")
}

// The guard probe scripts stand in for the real ./magus: the probe only cares that
// `magus shell -o name` prints a decision on stdout and exits accordingly, never about
// actual guard rules.
const denyingProbeScript = "#!/bin/sh\necho deny\nexit 2\n"

// testProbeBudget is far above the shipped guardProbeBudget on purpose.
// These subtests exec a real child process, and this repo is developed across
// many concurrent worktrees: a machine busy enough to push a trivial exec
// past the production budget would make this suite flaky for a reason that
// says nothing about the check. The production value stays 5s; only the test
// waits longer.
const testProbeBudget = 60 * time.Second

func TestCheckGuardWiring(t *testing.T) {
	t.Run("no binary resolves at all -> fail", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("PATH", t.TempDir()) // empty: no magus anywhere
		c := checkGuardWiring(harnessProbeContext(), root, testProbeBudget)
		require.Equal(t, check.Fail, c.Status)
		assert.Contains(t, c.Message, "no ./magus and no magus on PATH")
	})

	t.Run("probe does not return a deny -> fail with observed output", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		w.WriteExecutable("magus", "#!/bin/sh\nexit 0\n")

		c := checkGuardWiring(harnessProbeContext(), w.Root(), testProbeBudget)
		require.Equal(t, check.Fail, c.Status)
		assert.Contains(t, c.Message, "did not return a deny")
		joined := strings.Join(c.Details, "\n")
		assert.Contains(t, joined, "rebuild: magus run build .")
	})

	t.Run("probe passes, descriptor exposes a missing adapter -> fail", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		w.WriteExecutable("magus", denyingProbeScript)
		writeCheckpointHarness(t, w, `{"hooks":{"before":[{"match":"run","commands":[{"type":"command","command":"other hook"}]}]}}`)

		c := checkGuardWiring(harnessProbeContext(), w.Root(), testProbeBudget, "test-host")
		require.Equal(t, check.Fail, c.Status)
		joined := strings.Join(c.Details, "\n")
		assert.Contains(t, c.Message, "harness wiring is incomplete")
		assert.Contains(t, joined, "missing managed entry")
	})
}

// writeModHarness wires a skills-only harness that enables a Claude Code plugin, the shape
// of the magus mod, and merges its settings into the workspace when enable is set. The
// plugin store sits under a temp CLAUDE_CONFIG_DIR holding installed.
func writeModHarness(t *testing.T, w *testkit.Workspace, enable bool, installed string) {
	t.Helper()
	var descriptor agent.HarnessDescriptor
	require.NoError(t, codecjson.Unmarshal([]byte(`{
  "api_version": "magus.harness/v1alpha1",
  "id": "mod-host",
  "display": {"name": "Mod Host"},
  "skills": {"paths": []},
  "settings": [
    {"path": ".claude/settings.json", "key": ["extraKnownMarketplaces", "magus"], "value": {"source": {"source": "github", "repo": "egladman/magus"}}},
    {"path": ".claude/settings.json", "key": ["enabledPlugins", "magus@magus"], "value": true}
  ]
}`), &descriptor))
	fixture.WireHarness(t, descriptor)
	if enable {
		w.Write(".claude/settings.json", `{"enabledPlugins": {"magus@magus": true}}`)
	}
	store := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", store)
	require.NoError(t, os.MkdirAll(filepath.Join(store, "plugins"), 0o755))
	if installed != "" {
		require.NoError(t, os.WriteFile(filepath.Join(store, "plugins", "installed_plugins.json"), []byte(installed), 0o644))
	}
}

// modPluginSuite runs the guard wiring check over a workspace enabling
// the magus mod.
type modPluginSuite struct {
	suite.Suite
	w *testkit.Workspace
}

func TestModPluginSuite(t *testing.T) { suite.Run(t, new(modPluginSuite)) }

const modHead = "971497a65ff397184686fb3e1168586c73ea2c30"

func (s *modPluginSuite) SetupTest() {
	s.w = testkit.NewWorkspace(s.T())
	s.w.WriteExecutable("magus", denyingProbeScript)
}

// marketplace clones the magus marketplace with its branch at modHead.
func (s *modPluginSuite) marketplace() {
	plugins := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "plugins")
	clone := filepath.Join(plugins, "marketplaces", "magus")
	s.write(filepath.Join(clone, ".git", "HEAD"), "ref: refs/heads/main\n")
	s.write(filepath.Join(clone, ".git", "refs", "heads", "main"), modHead+"\n")
	s.write(filepath.Join(clone, ".claude-plugin", "marketplace.json"), `{"plugins": [{"name": "magus", "source": "./mod"}]}`)
	s.write(filepath.Join(plugins, "known_marketplaces.json"), fmt.Sprintf(`{"magus": {"installLocation": %q}}`, clone))
}

func (s *modPluginSuite) write(path, body string) {
	s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
	s.Require().NoError(os.WriteFile(path, []byte(body), 0o644))
}

func (s *modPluginSuite) check() check.Check {
	return checkGuardWiring(harnessProbeContext(), s.w.Root(), testProbeBudget, "mod-host")
}

func (s *modPluginSuite) TestUninstalledModFailsNamingTheInstallLine() {
	writeModHarness(s.T(), s.w, true, "")
	c := s.check()
	s.Equal(check.Fail, c.Status)
	s.Contains(strings.Join(c.Details, "\n"), "claude plugin install magus@magus")
}

func (s *modPluginSuite) TestModBehindTheMarketplaceFailsNamingTheUpdateLine() {
	writeModHarness(s.T(), s.w, true, `{"version": 2, "plugins": {"magus@magus": [{"scope": "user", "gitCommitSha": "0e683071aaaabbbb"}]}}`)
	s.marketplace()
	c := s.check()
	s.Equal(check.Fail, c.Status)
	s.Contains(strings.Join(c.Details, "\n"), "claude plugin update magus@magus")
}

func (s *modPluginSuite) TestModWithAnUnknownCurrencyIsAdvice() {
	writeModHarness(s.T(), s.w, true, `{"version": 2, "plugins": {"magus@magus": [{"scope": "user"}]}}`)
	c := s.check()
	s.Equal(check.Advice, c.Status)
	s.Contains(strings.Join(c.Details, "\n"), "unknown")
}

func (s *modPluginSuite) TestModAtTheMarketplaceHeadIsNoProblem() {
	writeModHarness(s.T(), s.w, true, fmt.Sprintf(`{"version": 2, "plugins": {"magus@magus": [{"scope": "user", "gitCommitSha": %q}]}}`, modHead))
	s.marketplace()
	c := s.check()
	s.NotEqual(check.Fail, c.Status)
	s.NotContains(strings.Join(c.Details, "\n"), "plugin")
}

func (s *modPluginSuite) TestModTheWorkspaceDoesNotEnableIsSilent() {
	writeModHarness(s.T(), s.w, false, "")
	c := s.check()
	s.NotEqual(check.Fail, c.Status)
	s.NotContains(strings.Join(c.Details, "\n"), "plugin")
}

func (s *modPluginSuite) TestMachineWhereTheHostNeverRanIsSilent() {
	writeModHarness(s.T(), s.w, true, "")
	s.T().Setenv("CLAUDE_CONFIG_DIR", filepath.Join(s.T().TempDir(), "absent"))
	c := s.check()
	s.NotEqual(check.Fail, c.Status)
	s.NotContains(strings.Join(c.Details, "\n"), "plugin")
}

// TestLanguageCoverageRespectsNoLanguage covers both halves of the opt-out: a declared reason
// exempts a spell-less project, and a project that never declared one is still reported. The
// exempt count is in the OK message on purpose, so an exemption stays visible rather than
// disappearing into a green check.
func TestLanguageCoverageRespectsNoLanguage(t *testing.T) {
	var r *runner

	t.Run("a declared reason exempts", func(t *testing.T) {
		got := r.checkLanguageCoverage([]*types.Project{
			{Path: "evals", NoLanguage: "polyglot harness; no single pack describes it"},
			{Path: "api", Spell: "go"},
		})
		assert.Equal(t, check.Check{
			Name:    "language-coverage",
			Status:  check.OK,
			Message: "every project matched a spell or declared no_language (1 exempt)",
		}, got)
	})

	t.Run("an undeclared gap is still reported", func(t *testing.T) {
		got := r.checkLanguageCoverage([]*types.Project{
			{Path: "evals", NoLanguage: "polyglot harness; no single pack describes it"},
			{Path: "forgot-the-import"},
		})
		assert.Equal(t, check.Check{
			Status:  check.Advice,
			Details: []string{"forgot-the-import"},
		}, withoutWording(got))
	})
}

const (
	testFullHash  = "4cfedce2aa7a510f5fcbd4fd530e8d220edd36be"
	testShortHash = "4cfedce2"
)

func testMeta() types.VCSMeta {
	return types.VCSMeta{ID: testFullHash, Short: testShortHash}
}

// TestContainsShortHash pins the token rule. An abbreviated hash is only a match when it
// stands alone: without the boundary test, every file holding ANY longer hex id whose middle
// happens to spell the abbreviation would report as self-staling, and long hex ids are
// everywhere (lockfile digests, SRI hashes, test fixtures).
func TestContainsShortHash(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"standalone token", "built from " + testShortHash + " today", true},
		{"at end of file", "commit " + testShortHash, true},
		{"inside a longer hash", "sha256:" + testShortHash + "aa99bb00cc11dd22", false},
		{"preceded by hex", "ff" + testShortHash, false},
		{"absent", "no identifiers here at all", false},
		{"empty body", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, containsShortHash([]byte(tc.body), testShortHash))
		})
	}
}

// TestFileRecordsCommit covers what the scan will and will not read. The skips are the
// difference between a health check and a build step on a workspace with thousands of
// declared outputs.
func TestFileRecordsCommit(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, body, 0o644))
		return p
	}

	t.Run("full hash matches", func(t *testing.T) {
		p := write("full.html", []byte("<small>Last updated ("+testFullHash+")</small>"))
		assert.True(t, fileRecordsCommit(p, testMeta()))
	})

	t.Run("short hash matches", func(t *testing.T) {
		p := write("short.html", []byte("<small>built "+testShortHash+"</small>"))
		assert.True(t, fileRecordsCommit(p, testMeta()))
	})

	t.Run("a different repository's commit does not match", func(t *testing.T) {
		p := write("lock.json", []byte(`{"rev":"0123456789abcdef0123456789abcdef01234567"}`))
		assert.False(t, fileRecordsCommit(p, testMeta()))
	})

	t.Run("binary content is skipped", func(t *testing.T) {
		p := write("bundle.wasm", append([]byte{0x00, 0x61, 0x73, 0x6d, 0x00}, []byte(testFullHash)...))
		assert.False(t, fileRecordsCommit(p, testMeta()), "a NUL in the first KiB means do not search it")
	})

	t.Run("oversized files are skipped", func(t *testing.T) {
		big := make([]byte, selfStalingMaxFileSize+1)
		for i := range big {
			big[i] = 'a'
		}
		copy(big, []byte(testFullHash))
		p := write("huge.js", big)
		assert.False(t, fileRecordsCommit(p, testMeta()), "past the size cap it is a bundle, not a page")
	})

	t.Run("a missing file is not a finding", func(t *testing.T) {
		assert.False(t, fileRecordsCommit(filepath.Join(dir, "absent.html"), testMeta()))
	})

	t.Run("no commit yet means nothing matches", func(t *testing.T) {
		p := write("empty-meta.html", []byte("Last updated ("+testFullHash+")"))
		assert.False(t, fileRecordsCommit(p, types.VCSMeta{}))
	})
}

// TestDeclaredOutputFiles proves the expansion reads AllOutputs (project-wide PLUS
// per-target), since this workspace declares almost everything per-target with
// ctx.writesFiles; reading only p.Outputs would scan nothing here and report clean.
func TestDeclaredOutputFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "gen"), 0o755))
	for _, name := range []string{"gen/a.html", "gen/b.html", "untouched.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte("x"), 0o644))
	}

	p := &types.Project{
		Path: ".", Dir: dir,
		TargetOutputs: map[string][]types.OutputRef{
			"site-generate": {{Glob: "gen/**"}},
		},
	}
	got := declaredOutputFiles(p)
	assert.Equal(t, []string{"gen/a.html", "gen/b.html"}, got,
		"per-target outputs are expanded; undeclared files are not")

	t.Run("a directory is not a file to scan", func(t *testing.T) {
		p := &types.Project{Path: ".", Dir: dir, Outputs: types.MustParseGlobs("gen")}
		assert.Empty(t, declaredOutputFiles(p))
	})
}

// TestSelfStalingSkipsWithoutTrackedReporter is the guard that keeps this check honest on a
// backend that cannot answer "is this tracked?". Reporting on those would flag the FIXED
// state (a generator still writes the same hash into the same files once they are
// untracked), so the check has to skip instead of guess.
func TestSelfStalingSkipsWithoutTrackedReporter(t *testing.T) {
	// A non-git tree resolves no VCS, which is the same degrade path.
	r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}
	got := r.checkSelfStalingOutputs(t.Context(), nil)
	assert.Equal(t, check.EvidenceUnknown, got.Evidence, "a skip is counted unknown, never a pass")
	assert.Contains(t, got.Message, "skipped")
}

type detectingWorkspace struct{ types.WorkspaceReader }

func (detectingWorkspace) VCSOptions() types.VCSOptions { return types.VCSOptions{} }

// seedingRepository commits one declared source, one config nothing declares, and one
// untracked build product. The third is the case the check must NOT report: a fresh
// clone does not have it, so reporting it would make doctor's answer depend on
// whether somebody had built the tree.
func seedingRepository(t *testing.T) string {
	t.Helper()
	repo := testkit.NewRepository(t, map[string]string{
		"main.go":       "package main\n",
		".golangci.yml": "linters:\n",
	})
	repo.Write("coverage.out", "mode: set\n") // untracked
	return repo.Root()
}

func seedingProject() *types.Project {
	return &types.Project{Path: ".", Name: "root", Sources: types.MustParseGlobs("**/*.go")}
}

// TestUndeclaredSeedingFilesReportsTheStandingSet is MGS1028 asked of the whole tree
// rather than of one changeset. The affected-set diagnostic only ever sees the files
// somebody happened to touch, so the declaration that is missing surfaces one pull
// request at a time; this answers it in one pass.
func TestUndeclaredSeedingFilesReportsTheStandingSet(t *testing.T) {
	repo := seedingRepository(t)
	r := &runner{root: repo, ws: detectingWorkspace{}}

	got := r.checkUndeclaredSeedingFiles(t.Context(), []*types.Project{seedingProject()})

	require.Equal(t, check.Check{
		Status:  check.Advice,
		Details: []string{".golangci.yml"},
	}, withoutWording(got), "main.go is declared, and the untracked coverage.out is a different problem")
	assert.Contains(t, got.Message, "MGS1028")
}

// TestUndeclaredSeedingFilesIsAdviceNotFailure pins the doctrine at types/doctor.go:
// which files are build inputs is the workspace's judgement. A LICENSE nobody's cache
// key reads is CORRECTLY undeclared, and a check that failed on it would be dictating
// a layout rather than reporting a cost.
func TestUndeclaredSeedingFilesIsAdviceNotFailure(t *testing.T) {
	repo := seedingRepository(t)
	r := &runner{root: repo, ws: detectingWorkspace{}}

	got := r.checkUndeclaredSeedingFiles(t.Context(), []*types.Project{seedingProject()})

	assert.NotEqual(t, check.Fail, got.Status, "this check must never gate a build")
}

// TestUndeclaredSeedingFilesClearsOnceDeclared is the other half of the fix line:
// declaring the file is what makes the check go quiet, so the advice can honestly say
// so.
func TestUndeclaredSeedingFilesClearsOnceDeclared(t *testing.T) {
	repo := seedingRepository(t)
	p := seedingProject()
	p.Sources = types.MustParseGlobs("**/*.go", ".golangci.yml")
	r := &runner{root: repo, ws: detectingWorkspace{}}

	got := r.checkUndeclaredSeedingFiles(t.Context(), []*types.Project{p})

	assert.Equal(t, check.OK, got.Status, got.Message)
}

// TestUndeclaredSeedingFilesWithoutVCS degrades rather than guesses: with nothing to
// enumerate committed files with, the check has no candidate set at all, and a walk of
// the working tree would answer a different question (it would count build residue).
func TestUndeclaredSeedingFilesWithoutVCS(t *testing.T) {
	dir := t.TempDir() // not a repository
	r := &runner{root: dir, ws: detectingWorkspace{}}

	got := r.checkUndeclaredSeedingFiles(t.Context(), []*types.Project{seedingProject()})

	assert.Equal(t, check.EvidenceUnknown, got.Evidence, "a check with nothing to enumerate did not run, so it is no pass")
	assert.Contains(t, got.Message, "skipped")
}

// TestUnmatchableSourceGlobsReportsPatternsIntoPrunedDirs is MGS1029: the expansion
// walk skips gen/vendor/node_modules/target wholesale, so a PATTERN aimed inside one
// matches nothing and keys nothing, and the target replays while those files change.
func TestUnmatchableSourceGlobsReportsPatternsIntoPrunedDirs(t *testing.T) {
	r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}
	p := &types.Project{Path: "docs", Name: "docs", Dir: "docs", Sources: types.MustParseGlobs(
		"proto/gen/*.binpb",
		"src/**/*.ts",
	)}

	got := r.checkUnmatchableSourceGlobs([]*types.Project{p})

	require.Equal(t, check.Fail, got.Status, got.Message)
	require.Len(t, got.Details, 1, "only the glob reaching into gen/ is unmatchable")
	assert.Contains(t, got.Details[0], "proto/gen/*.binpb")
	assert.Contains(t, got.Details[0], `prunes "gen"`)
	assert.Contains(t, got.Message, "MGS1029")
}

// TestUnmatchableSourceGlobsIgnoresExactPaths is the half that must not regress. A
// wildcard-free declaration names ONE file and is resolved by stat rather than the
// walk, so it reaches the cache key from inside a pruned tree normally; reporting it
// would tell the author to fix something that already works.
func TestUnmatchableSourceGlobsIgnoresExactPaths(t *testing.T) {
	r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}
	p := &types.Project{Path: "docs", Name: "docs", Dir: "docs", Sources: types.MustParseGlobs(
		"proto/gen/descriptor.binpb",
		"node_modules/pkg/index.js",
	)}

	got := r.checkUnmatchableSourceGlobs([]*types.Project{p})

	assert.Equal(t, check.OK, got.Status, got.Message)
	assert.Empty(t, got.Details)
}

// TestCheckAgentSkills pins what doctor DOES with the answer; grading an installed copy
// against the binary belongs to internal/agent and is tested there.
func TestCheckAgentSkills(t *testing.T) {
	t.Run("no catalog supplied -> skipped, not a finding", func(t *testing.T) {
		r := &runner{ws: rootedWorkspace{root: t.TempDir()}}

		got := r.checkAgentSkills(t.Context())

		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "skipped")
	})

	t.Run("nothing installed -> advice naming the install command", func(t *testing.T) {
		r := &runner{ws: boundWorkspace(t, t.TempDir())}
		r.opts.skills = agent.NewCatalog(fstest.MapFS{}, "", "magus.knowledge/v1alpha1")

		got := r.checkAgentSkills(t.Context())

		require.Equal(t, check.Advice, got.Status)
		assert.Contains(t, strings.Join(got.Details, "\n"), "magus agent install")
		assert.Empty(t, got.Hint, "install into WHICH directory is the developer's choice, so there is nothing to apply")
	})

	t.Run("descriptor install -> fix through harness installer", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		writeDoctorHarness(t, w)
		w.Write(".agents/skills/magus-query/SKILL.md", "---\nname: magus-query\n---\nold generated body\n")
		r := &runner{ws: boundWorkspace(t, w.Root(), "test-host")}
		r.opts.skills = agent.Default(types.KnowledgeAPIVersion)

		got := r.checkAgentSkills(t.Context())

		want := check.Check{
			Status: check.Fail,
			// One line per install location; what they say is internal/agent's to test.
			Details: got.Details,
			Hint:    []string{"agent", "harness", "install", "--id", "test-host"},
		}
		require.Equal(t, want, withoutWording(got))
	})

	t.Run("installed copy missing a switch -> stale, naming the switch", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		writeDoctorHarness(t, w)
		catalog := agent.Default(types.KnowledgeAPIVersion)
		_, _, err := catalog.WriteSkillTree(w.Root(), ".agents/skills", false)
		require.NoError(t, err)
		path := w.Path(".agents/skills/magus-query/SKILL.md")
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, bytes.Replace(body, []byte("disable-model-invocation: true\n"), nil, 1), 0o644))
		r := &runner{ws: boundWorkspace(t, w.Root(), "test-host")}
		r.opts.skills = catalog

		got := r.checkAgentSkills(t.Context())

		assert.Equal(t, check.Fail, got.Status)
		assert.Contains(t, strings.Join(got.Details, "\n"),
			"magus-query lacks front matter disable-model-invocation: true, so a host may load it when its description matches")
		assert.Equal(t, []string{"agent", "harness", "install", "--id", "test-host"}, got.Hint)
	})

	t.Run("stamped orphan -> the reinstall is the fix, since install prunes it", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		writeDoctorHarness(t, w)
		catalog := agent.Default(types.KnowledgeAPIVersion)
		_, _, err := catalog.WriteSkillTree(w.Root(), ".agents/skills", false)
		require.NoError(t, err)
		w.Write(".agents/skills/magus-retired/SKILL.md",
			string(catalog.StampSkill("magus-retired", []byte("---\nname: magus-retired\n---\n\n# gone\n"), tier.SkillVariantShort)))
		r := &runner{ws: boundWorkspace(t, w.Root(), "test-host")}
		r.opts.skills = catalog

		got := r.checkAgentSkills(t.Context())

		want := check.Check{
			Name:    "agent-skills",
			Status:  check.Fail,
			Message: "installed skills are behind this binary: .agents/skills",
			// One line per install location; what they say is internal/agent's to test.
			Details: got.Details,
			Hint:    []string{"agent", "harness", "install", "--id", "test-host"},
		}
		assert.Equal(t, want, got)
	})

	t.Run("empty leftover directory -> stale, named with the command that removes it", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		writeDoctorHarness(t, w)
		catalog := agent.Default(types.KnowledgeAPIVersion)
		_, _, err := catalog.WriteSkillTree(w.Root(), ".agents/skills", false)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(w.Path(".agents/skills/magus-retired"), 0o755))
		r := &runner{ws: boundWorkspace(t, w.Root(), "test-host")}
		r.opts.skills = catalog

		got := r.checkAgentSkills(t.Context())

		// Misconfiguration is a failure, not a warning, and a reinstall changes nothing here,
		// so there is no remedy command to print.
		assert.Equal(t, check.Check{
			Name:    "agent-skills",
			Status:  check.Fail,
			Message: "installed skills are behind this binary: .agents/skills; a reinstall leaves these directories, remove them by hand: .agents/skills/magus-retired",
			Details: []string{".agents/skills: magus-retired: empty directory left behind by a skill this magus does not ship; a reinstall leaves it, so remove it: rmdir .agents/skills/magus-retired"},
		}, got)
	})
}

// The case this was written for: the root claims **/*.md through the markdown spell, which sweeps
// in a nested project's generated MAGUS.md. Harmless until the content changes, and then the root
// reports the nested project's own generate as an undeclared source mutation.
func TestOutputIsAnotherProjectsSourceReportsTheOverlap(t *testing.T) {
	r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}
	projects := []*types.Project{
		{Path: ".", Name: "root", Sources: types.MustParseGlobs("**/*.md")},
		{Path: "libs/leaf", Name: "leaf", Outputs: types.MustParseGlobs("MAGUS.md")},
	}

	got := r.checkOutputIsAnotherProjectsSource(projects)

	require.Equal(t, check.Check{
		Status:  check.Advice,
		Details: []string{"libs/leaf/MAGUS.md is libs/leaf's output and .'s source"},
	}, withoutWording(got), got.Message)
}

// A project claiming its OWN output is not the finding: writing what you declared you write is what
// generate is for, and reporting it would make the check fire on every project in the workspace.
func TestOutputIsAnotherProjectsSourceIgnoresAProjectsOwnOutput(t *testing.T) {
	r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}
	projects := []*types.Project{
		{Path: "docs", Name: "docs", Sources: types.MustParseGlobs("**/*.md"), Outputs: types.MustParseGlobs("MAGUS.md")},
	}

	got := r.checkOutputIsAnotherProjectsSource(projects)

	assert.Equal(t, check.OK, got.Status, got.Message)
}

// A pattern output is not reported, which is the decidability line MGS4002 draws: whether two globs
// can overlap is undecidable in general, whether a glob matches one literal path is not.
func TestOutputIsAnotherProjectsSourceSkipsPatternOutputs(t *testing.T) {
	r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}
	projects := []*types.Project{
		{Path: ".", Name: "root", Sources: types.MustParseGlobs("**/*.md")},
		{Path: "libs/leaf", Name: "leaf", Outputs: types.MustParseGlobs("docs/**")},
	}

	got := r.checkOutputIsAnotherProjectsSource(projects)

	assert.Equal(t, check.OK, got.Status, got.Message)
}

// loadOneEvent puts a single event into the session store for root, dated at.
func loadOneEvent(t *testing.T, root string, at time.Time) {
	t.Helper()
	dir, err := sessions.Dir(root)
	require.NoError(t, err)
	_, err = session.LoadEvents(t.Context(), sessions.StoreConfig(dir, "", session.InvocationStart{}), []session.LoadEvent{{
		Session: "s1",
		Event: session.AgentEvent{
			Host: "h1", Kind: session.EventFileRead, Ref: "r1", AtMs: at.UnixMilli(), Text: "a.go",
		},
	}})
	require.NoError(t, err)
}

func TestCheckSessionLoadStates(t *testing.T) {
	t.Run("never loaded", func(t *testing.T) {
		testkit.Isolate(t)

		got := (&runner{root: t.TempDir()}).checkSessionLoad(t.Context())

		assert.Equal(t, check.Advice, got.Status)
		assert.Contains(t, got.Message, "has ever been loaded")
		assert.Contains(t, got.Details[len(got.Details)-1], "magus session load")
	})

	t.Run("stale", func(t *testing.T) {
		testkit.Isolate(t)
		root := t.TempDir()
		loadOneEvent(t, root, time.Now().Add(-30*24*time.Hour))

		got := (&runner{root: root}).checkSessionLoad(t.Context())

		assert.Equal(t, check.Advice, got.Status)
		assert.Contains(t, got.Message, "30 days old")
	})

	t.Run("current", func(t *testing.T) {
		testkit.Isolate(t)
		root := t.TempDir()
		loadOneEvent(t, root, time.Now().Add(-time.Hour))

		got := (&runner{root: root}).checkSessionLoad(t.Context())

		assert.Equal(t, check.OK, got.Status)
	})
}

// HookConfigs answers for a CHECKOUT, which is the difference that matters to a
// caller reporting on a tree: a machine-wide config in the reader's home says
// nothing about whether the next clone of this repository is wired.
func TestHookConfigsCoversTheCheckoutOnly(t *testing.T) {
	w := testkit.NewWorkspace(t)
	writeCheckpointHarness(t, w, guardedHarnessConfig())
	wired := w.Path("host", "hooks.json")

	assert.Equal(t, []string{wired}, HookConfigs(harnessProbeContext(), w.Root(), "test-host"))

	// A config that names magus without running a hook of its own is not wiring: the
	// same two markers the guard-wiring check reads, so neither can count a file the
	// other would not.
	w.Write("host/hooks.json", `{"note":"magus lives here"}`)
	assert.Empty(t, HookConfigs(harnessProbeContext(), w.Root(), "test-host"))
}

// sameStepFixture is the 2026-09-10 gate stall as a workspace declares it: `ci` composes a
// generator that writes Go files and a badge that reads every Go file. ordered says whether
// the badge declares the ctx.needs edge that was the fix.
func sameStepFixture(ordered bool) *types.Project {
	var badgeChain types.Chain
	if ordered {
		badgeChain = types.Needs("generate")
	}
	return &types.Project{
		Path: ".", Name: "root",
		TargetChains: map[string][]types.ChainStep{
			"ci":             types.Needs("generate", "coverage-badge"),
			"generate":       types.Needs("mocks-generate"),
			"coverage-badge": badgeChain,
		},
		TargetInputs: map[string][]types.InputRef{
			"coverage-badge": {{Project: ".", Glob: "**/*.go"}},
		},
		TargetOutputs: map[string][]types.OutputRef{
			// Not under gen/: a pattern read never hashes a pruned dir, so a file there
			// would witness nothing and the fixture would read as ordered.
			"mocks-generate": {{Project: ".", Glob: "**/mocks/*.go"}},
			"coverage-badge": {{Project: ".", Glob: "assets/coverage.svg"}},
		},
	}
}

// TestSameStepWritesCheck is MGS4008 standing still. A reader that shares a step with the
// writer of the files it reads has to be met at `magus doctor`, where the fix is a line in
// a magusfile, rather than at a gate twenty minutes in.
func TestSameStepWritesCheck(t *testing.T) {
	// A runner with no workspace, not a nil one: the check resolves cross-project chain
	// steps through r.ws, and a fixture that never exercises that would hide the deref.
	// It does have a root, holding one file both globs match: the check refuses only an
	// overlap a file on disk witnesses, so a fixture with no tree would read as clean.
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal", "mocks"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "internal", "mocks", "store.go"), []byte("package mocks\n"), 0o644))
	r := &runner{root: root}

	t.Run("an unordered reader fails", func(t *testing.T) {
		got := r.checkSameStepWrites([]*types.Project{sameStepFixture(false)})
		assert.Equal(t, check.Fail, got.Status)
		require.Len(t, got.Details, 1)
		assert.Equal(t,
			`root: ci runs . coverage-badge, which reads "**/*.go", alongside . mocks-generate, which writes "**/mocks/*.go", and needs neither from the other (refused at run time)`,
			got.Details[0])
		assert.Contains(t, got.Message, "MGS4008", "the reader gets somewhere to look it up")
	})

	t.Run("the ctx.needs edge silences it", func(t *testing.T) {
		got := r.checkSameStepWrites([]*types.Project{sameStepFixture(true)})
		assert.Equal(t, check.Check{
			Name:    "same-step-writes",
			Status:  check.OK,
			Message: "no composed target runs a reader and a writer of the same files unordered",
		}, got)
	})

	t.Run("a baseline-fallback reader says nothing", func(t *testing.T) {
		p := sameStepFixture(false)
		// No ctx.readsFiles: the badge falls back to the project's source baseline, a
		// whole-project over-approximation, and an overlap through a guess is not a
		// finding a FAIL may rest on.
		p.TargetInputs = nil
		assert.Equal(t, check.OK, r.checkSameStepWrites([]*types.Project{p}).Status)
	})

	t.Run("a project with no composed target is not a project with no answer", func(t *testing.T) {
		got := r.checkSameStepWrites([]*types.Project{{Path: "docs", Name: "docs"}})
		assert.Equal(t, check.OK, got.Status)
	})
}

// TestSameStepWritesCheckIsRegistered pins the wiring, not the predicate: a check nothing
// runs reports on nothing, and the failure mode is silence.
func TestSameStepWritesCheckIsRegistered(t *testing.T) {
	var def *checkDef
	for i := range allChecks {
		if allChecks[i].Name == "same-step-writes" {
			def = &allChecks[i]
		}
	}
	require.NotNil(t, def)
	assert.Equal(t, types.UnorderedSameStepWrite, def.Code)
	assert.True(t, def.NeedsWorkspace, "it reads declarations, which only exist once the workspace loads")
}

// spellWithTool builds a project binding one spell that declares one tool, which is the
// only input MGS1037 reads.
func spellWithTool(tool string, t spell.Tool) []*types.Project {
	return []*types.Project{{Path: ".", Name: "root",
		ResolvedSpells: []*spell.Spell{spell.New("go", spell.WithTools(map[string]spell.Tool{tool: t}))}}}
}

// TestObservationKeyedAsVersion is MGS1037. The four cases are the four declaration
// shapes that exist in-tree, so each one names the spell it is standing in for.
func TestObservationKeyedAsVersion(t *testing.T) {
	probe := spell.Command{Bin: "govulncheck", Args: []string{"-version"}}

	t.Run("same command, no key -> fail", func(t *testing.T) {
		r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}

		got := r.checkObservationKeyedAsVersion(spellWithTool("govulncheck",
			spell.Tool{Probe: probe, Observe: probe}))

		require.Equal(t, check.Fail, got.Status, got.Message)
		require.Len(t, got.Details, 1)
		assert.Contains(t, got.Details[0], "govulncheck -version")
		assert.Contains(t, got.Message, "MGS1037")
	})

	t.Run("different args -> ok", func(t *testing.T) {
		// spells/docker: `trivy version` keys the cache, `trivy version --format json`
		// is the observation. One binary, two commands, no leak.
		r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}

		got := r.checkObservationKeyedAsVersion(spellWithTool("trivy", spell.Tool{
			Probe:   spell.Command{Bin: "trivy", Args: []string{"version"}},
			Observe: spell.Command{Bin: "trivy", Args: []string{"version", "--format", "json"}},
		}))

		assert.Equal(t, check.OK, got.Status, got.Message)
	})

	t.Run("same command with a key -> ok", func(t *testing.T) {
		r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}

		got := r.checkObservationKeyedAsVersion(spellWithTool("govulncheck", spell.Tool{
			Probe: probe, Observe: probe, Key: spell.VersionKey{UpTo: spell.VersionPatch},
		}))

		assert.Equal(t, check.OK, got.Status, got.Message)
	})

	t.Run("observe with no probe -> ok", func(t *testing.T) {
		// The shape the go spell carries today, and the one a check reading only
		// Observe would misreport.
		r := &runner{root: t.TempDir(), ws: detectingWorkspace{}}

		got := r.checkObservationKeyedAsVersion(spellWithTool("govulncheck",
			spell.Tool{Observe: probe}))

		assert.Equal(t, check.OK, got.Status, got.Message)
	})
}

func TestCheckJSONCodec(t *testing.T) {
	got := (&runner{}).checkJSONCodec()
	assert.Equal(t, check.OK, got.Status)
	assert.True(t, strings.HasPrefix(got.Message, "encoding/json "), got.Message)
}

// graphErrorWorkspace answers Graph() with a fixed error, which is the only thing
// checkGraphCycles reads.
type graphErrorWorkspace struct {
	types.WorkspaceReader
	err error
}

func (g graphErrorWorkspace) Graph() (*types.Graph, error) { return nil, g.err }

func TestCheckGraphCycles(t *testing.T) {
	ok := (&runner{ws: graphErrorWorkspace{}}).checkGraphCycles()
	assert.Equal(t, check.Check{Name: "dependency-graph", Status: check.OK, Message: "no cycles detected"}, ok)

	// The graph builder is what detects a cycle, so its error IS the finding and has
	// to reach the report rather than being replaced with a generic message.
	bad := (&runner{ws: graphErrorWorkspace{err: errors.New("cycle: a -> b -> a")}}).checkGraphCycles()
	assert.Equal(t, check.Check{Name: "dependency-graph", Status: check.Fail, Message: "cycle: a -> b -> a"}, bad)
}

// TestCheckConcurrencySizing pins the machine's size through MAGUS_CONCURRENCY so the
// verdict does not depend on the CPU count of whoever runs the suite.
func TestCheckConcurrencySizing(t *testing.T) {
	t.Setenv("MAGUS_CONCURRENCY", "4")

	sized := func(n int) check.Check {
		return (&runner{opts: options{cfg: config.Config{Concurrency: n}}}).checkConcurrencySizing()
	}

	t.Run("unset", func(t *testing.T) {
		got := sized(0)
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "unset; sized to this machine (4)")
	})

	t.Run("matches the machine", func(t *testing.T) {
		got := sized(4)
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "4, which is what this machine sizes to")
	})

	// Advice, not fail: a deliberately small value is a legitimate choice and magus
	// cannot tell it apart from a stale one.
	t.Run("undersized", func(t *testing.T) {
		got := sized(2)
		assert.Equal(t, check.Check{
			Status:  check.Advice,
			Details: []string{fmt.Sprintf("%d cpu(s) detected", runtime.NumCPU())},
			Hint:    []string{"config", "set", "key=concurrency,value=4"},
		}, withoutWording(got))
		assert.Contains(t, got.Message, "undersized")
		assert.Contains(t, got.Message, "leaves capacity idle")
	})

	// The worse direction: the work still completes, just slower, so nothing ever
	// points at the cause.
	t.Run("oversized", func(t *testing.T) {
		got := sized(16)
		assert.Equal(t, check.Check{
			Status:  check.Advice,
			Details: []string{fmt.Sprintf("%d cpu(s) detected", runtime.NumCPU())},
			Hint:    []string{"config", "set", "key=concurrency,value=4"},
		}, withoutWording(got))
		assert.Contains(t, got.Message, "oversized")
		assert.Contains(t, got.Message, "contend rather than finish sooner")
	})
}

func TestCheckWorkspaceRegistration(t *testing.T) {
	loaded := time.Now().Add(-90 * time.Second)

	t.Run("no server", func(t *testing.T) {
		got := (&runner{}).checkWorkspaceRegistration()
		assert.Equal(t, check.Check{
			Name: "workspace-registration", Status: check.OK,
			Message: "no loaded workspaces in server",
		}, got)
	})

	t.Run("server reachable but holding nothing", func(t *testing.T) {
		r := &runner{opts: options{serverInfo: &ServerInfo{Reachable: true}}}
		assert.Equal(t, "no loaded workspaces in server", r.checkWorkspaceRegistration().Message)
	})

	t.Run("unreachable server", func(t *testing.T) {
		r := &runner{opts: options{serverInfo: &ServerInfo{
			Workspaces: []loadedWorkspace{{Root: "/repo", LastAccess: loaded}},
		}}}
		assert.Equal(t, "no loaded workspaces in server", r.checkWorkspaceRegistration().Message)
	})

	t.Run("registered", func(t *testing.T) {
		r := &runner{root: "/repo", opts: options{serverInfo: &ServerInfo{
			Reachable:  true,
			Workspaces: []loadedWorkspace{{Root: "/repo", LastAccess: loaded}, {Root: "/other", LastAccess: loaded}},
		}}}
		got := r.checkWorkspaceRegistration()
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "loaded in server")
		assert.Contains(t, got.Message, "(2 workspace(s) total)")
		require.Len(t, got.Details, 2)
		assert.Contains(t, got.Details[0], "/repo")
		assert.Contains(t, got.Details[0], "idle ")
	})

	// Not yet loaded is normal (a workspace loads on first use), so this stays OK
	// and only says what it sees.
	t.Run("not registered", func(t *testing.T) {
		r := &runner{root: "/repo", opts: options{serverInfo: &ServerInfo{
			Reachable:  true,
			Workspaces: []loadedWorkspace{{Root: "/elsewhere", LastAccess: loaded}},
		}}}
		got := r.checkWorkspaceRegistration()
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "not yet loaded in server")
	})

	// The server passes the workspace through r.ws, leaving r.root empty on that path.
	t.Run("root comes from the workspace when set", func(t *testing.T) {
		r := &runner{ws: rootedWorkspace{root: "/repo"}, opts: options{serverInfo: &ServerInfo{
			Reachable:  true,
			Workspaces: []loadedWorkspace{{Root: "/repo", LastAccess: loaded}},
		}}}
		assert.Contains(t, r.checkWorkspaceRegistration().Message, "loaded in server")
	})
}

func TestSockDirOrDefault(t *testing.T) {
	var absent *ServerInfo
	assert.Equal(t, "", absent.sockDirOrDefault())
	assert.Equal(t, "", (&ServerInfo{}).sockDirOrDefault())
	assert.Equal(t, "/run/magus", (&ServerInfo{SockDir: "/run/magus"}).sockDirOrDefault())
}

// listenUnix opens a real socket so the dial probe has something live to find. macOS
// caps a Unix socket path near 104 bytes and a temp dir can exceed it, so a failure to
// bind is reported as an environment skip rather than as a defect in the check.
func listenUnix(t *testing.T, path string) {
	t.Helper()
	ln, err := endpoint.ListenUnix(path)
	if err != nil {
		t.Skipf("cannot bind a unix socket at %s: %v", path, err)
	}
	t.Cleanup(func() { _ = ln.Close(); _ = os.Remove(path) })
}

func TestIsSocketAlive(t *testing.T) {
	dir := t.TempDir()

	dead := filepath.Join(dir, "dead.sock")
	require.NoError(t, os.WriteFile(dead, nil, 0o644))
	assert.False(t, isSocketAlive(context.Background(), dead), "a plain file is not a listener")
	assert.False(t, isSocketAlive(context.Background(), filepath.Join(dir, "absent.sock")))

	live := filepath.Join(dir, "live.sock")
	listenUnix(t, live)
	assert.True(t, isSocketAlive(context.Background(), live))
}

func TestCheckStaleSockets(t *testing.T) {
	t.Run("no socket directory configured", func(t *testing.T) {
		got := (&runner{}).checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{Name: "sockets", Status: check.OK, Message: "no socket directory"}, got)
	})

	t.Run("socket directory does not exist", func(t *testing.T) {
		r := &runner{opts: options{serverInfo: &ServerInfo{SockDir: filepath.Join(t.TempDir(), "absent")}}}
		got := r.checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{Name: "sockets", Status: check.OK, Message: "no socket directory"}, got)
	})

	// named is a ServerInfo carrying the socket names the CLI passes, over dir.
	named := func(dir string) *ServerInfo {
		return &ServerInfo{SockDir: dir, ServerSocket: "server.sock", BrokerSocket: "broker.sock"}
	}

	t.Run("empty directory", func(t *testing.T) {
		got := (&runner{opts: options{serverInfo: named(t.TempDir())}}).checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{
			Name: "sockets", Status: check.OK,
			Message: "server not running, broker not running, 0 per-process pool(s)",
		}, got)
	})

	// The regression: the check globbed magus-*.sock only, so the server and the broker,
	// on their fixed names, were invisible to it.
	t.Run("the server and the broker are reported by role", func(t *testing.T) {
		dir := t.TempDir()
		listenUnix(t, filepath.Join(dir, "server.sock"))
		listenUnix(t, filepath.Join(dir, "broker.sock"))
		listenUnix(t, filepath.Join(dir, "magus-41221-abc.sock"))

		got := (&runner{opts: options{serverInfo: named(dir)}}).checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{
			Name: "sockets", Status: check.OK,
			Message: "server live, broker live, 1 per-process pool(s)",
		}, got)
	})

	// Leftover dead sockets are harmless cruft (each is reclaimed on the next bind), so
	// they are context rather than a failure. Anything not named magus-*.sock or one of the
	// well-known names, and any directory, is not ours.
	t.Run("stale sockets are reported, not failed", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"magus-a.sock", "server.sock", "broker.sock", "other.sock", "magus-notasocket"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o644))
		}
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "magus-dir.sock"), 0o755))

		got := (&runner{opts: options{serverInfo: named(dir)}}).checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{
			Name: "sockets", Status: check.OK,
			Message: "server stale, broker stale, 0 per-process pool(s), 3 stale socket(s)",
			Details: []string{
				"stale: " + filepath.Join(dir, "broker.sock"),
				"stale: " + filepath.Join(dir, "magus-a.sock"),
				"stale: " + filepath.Join(dir, "server.sock"),
			},
		}, got)
	})

	// Two live servers is a real conflict, and the only shape that fails: one on
	// server.sock and one on a configured address inside the same directory.
	t.Run("two live servers", func(t *testing.T) {
		dir := t.TempDir()
		listenUnix(t, filepath.Join(dir, "server.sock"))
		listenUnix(t, filepath.Join(dir, "magus-custom.sock"))

		got := (&runner{opts: options{serverInfo: named(dir)}}).checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{
			Name: "sockets", Status: check.Fail,
			Message: "2 live server sockets: more than one server is running",
			Details: []string{
				"live: " + filepath.Join(dir, "server.sock"),
				"live: " + filepath.Join(dir, "magus-custom.sock"),
			},
		}, got)
	})

	// A server plus a run in flight is the ORDINARY state: a run hosts its own pool for
	// its children. Counting the pool as a server reported that state as a conflict.
	t.Run("a live per-process pool beside the server is not a conflict", func(t *testing.T) {
		dir := t.TempDir()
		listenUnix(t, filepath.Join(dir, "server.sock"))
		listenUnix(t, filepath.Join(dir, "magus-41221-abc.sock"))

		got := (&runner{opts: options{serverInfo: named(dir)}}).checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{
			Name: "sockets", Status: check.OK,
			Message: "server live, broker not running, 1 per-process pool(s)",
		}, got)
	})

	// A live pool that answers with another build is the leftover magus mcp case:
	// sockets used to count it as OK, and server-version deliberately skips non-persistent
	// parents. Fail with the same Fix server stop --pools runs.
	t.Run("skewed pool parent fails with fix", func(t *testing.T) {
		dir, err := os.MkdirTemp("", "mg_")
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		addr := "unix://" + filepath.Join(dir, "magus-424242-deadbeef.sock")
		srv, err := proc.New(t.Context(), proc.Options{
			Limiter: cache.NewLimiter(4),
			Address: addr,
			Version: "stale-build",
			Handler: func(context.Context, []string) error { return nil },
		})
		require.NoError(t, err)
		t.Cleanup(func() { srv.Close() })
		require.NoError(t, srv.Start(t.Context()))

		si := named(dir)
		si.ClientVersion = "current-build"
		got := (&runner{opts: options{serverInfo: si}}).checkStaleSockets(t.Context())
		assert.Equal(t, check.Check{
			Status: check.Fail,
			// The pool's pid, version and address, which the proc package owns.
			Details: got.Details,
			Hint:    []string{"server", "stop", "--pools"},
		}, withoutWording(got))
		assert.Contains(t, got.Message, "from another build")
	})
}

func TestCheckStaleShadowAcks(t *testing.T) {
	acks := config.Config{Spells: config.SpellsConfig{AllowShadow: []config.ShadowAck{
		{Name: "spells/hello", Reason: "the nested copy is deliberate"},
		{Name: "spells/world", Reason: "ditto"},
	}}}

	t.Run("nothing acknowledged", func(t *testing.T) {
		got := (&runner{}).checkStaleShadowAcks()
		assert.Equal(t, check.Check{
			Name: "stale-spell-shadow-acknowledgments", Status: check.OK,
			Message: "no allow_shadow entries",
		}, got)
	})

	t.Run("workspace not loaded", func(t *testing.T) {
		got := (&runner{opts: options{cfg: acks}}).checkStaleShadowAcks()
		assert.Equal(t, check.Check{
			Name: "stale-spell-shadow-acknowledgments", Status: check.OK,
			Message: "workspace not loaded",
		}, got)
	})

	// An acknowledgment whose shadow is gone is dead config: the reason it carries no
	// longer describes anything, which is what keeps the opt-out list meaningful.
	t.Run("every ack is stale", func(t *testing.T) {
		r := &runner{ws: rootedWorkspace{root: t.TempDir()}, opts: options{cfg: acks}}
		got := r.checkStaleShadowAcks()
		assert.Equal(t, check.Fail, got.Status)
		assert.Contains(t, got.Message, "2 allow_shadow entr(ies) no longer match a real shadow")
		require.Len(t, got.Details, 2)
		// Sorted, so the report does not reorder between runs over the same config.
		assert.Contains(t, got.Details[0], `"spells/hello" no longer shadows anything`)
		assert.Contains(t, got.Details[0], "the nested copy is deliberate")
		assert.Contains(t, got.Details[1], `"spells/world"`)
	})
}

// touchAt backdates or advances a path's mtime, which is the whole input to the
// staleness comparison.
func touchAt(t *testing.T, path string, at time.Time) {
	t.Helper()
	require.NoError(t, os.Chtimes(path, at, at))
}

// withoutPathMagus empties PATH so exec.LookPath("magus") cannot resolve, which is what
// makes "no guard at all" reachable on a developer machine that has one installed.
func withoutPathMagus(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

func TestNewestGoSource(t *testing.T) {
	w := testkit.NewWorkspace(t)
	base := time.Now().Add(-24 * time.Hour)

	touchAt(t, w.Write("old.go", "package a\n"), base)
	newest := w.Write("sub/new.go", "package b\n")
	touchAt(t, newest, base.Add(time.Hour))
	// Not Go source, so its mtime must not win.
	touchAt(t, w.Write("README.md", "hi\n"), base.Add(10*time.Hour))
	// The directories that never hold guard sources, each planted with a file newer
	// than everything else so a missing skip shows up as the wrong answer.
	for _, dir := range []string{".git", "node_modules", "gen", ".claude"} {
		touchAt(t, w.Write(dir+"/skipped.go", "package c\n"), base.Add(20*time.Hour))
	}

	at, path := newestGoSource(w.Root())
	assert.Equal(t, filepath.FromSlash("sub/new.go"), path)
	assert.WithinDuration(t, base.Add(time.Hour), at, time.Second)
}

func TestNewestGoSourceWithoutGoFiles(t *testing.T) {
	at, path := newestGoSource(t.TempDir())
	assert.True(t, at.IsZero())
	assert.Equal(t, "", path)
}

func TestCheckGuardBinary(t *testing.T) {
	// A stale guard is worse than an absent one: an absent guard is noticed within a
	// command or two, a stale one is trusted indefinitely.
	t.Run("older than the working tree", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		now := time.Now()
		touchAt(t, w.Write("main.go", "package main\n"), now)
		bin := w.WriteExecutable("magus", "#!/bin/sh\n")
		touchAt(t, bin, now.Add(-time.Hour))

		got := (&runner{ws: boundWorkspace(t, w.Root())}).checkGuardBinary(t.Context())
		assert.Equal(t, check.Fail, got.Status)
		assert.Contains(t, got.Message, "stale rules")
		require.Len(t, got.Details, 3)
		assert.Contains(t, got.Details[1], filepath.FromSlash("main.go"))
		assert.Contains(t, got.Details[2], "rebuild:")
	})

	t.Run("newer than every tracked Go source", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		now := time.Now()
		touchAt(t, w.Write("main.go", "package main\n"), now.Add(-time.Hour))
		bin := w.WriteExecutable("magus", "#!/bin/sh\n")
		touchAt(t, bin, now)

		got := (&runner{ws: boundWorkspace(t, w.Root())}).checkGuardBinary(t.Context())
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "hook would run ./magus")
	})

	// The resolved path is reported always, not only on failure: "which binary is
	// judging me?" has no other way to be asked.
	t.Run("falls back to PATH", func(t *testing.T) {
		bin := testkit.NewWorkspace(t)
		onPath := bin.WriteExecutable("magus", "#!/bin/sh\n")
		t.Setenv("PATH", bin.Root())

		got := (&runner{ws: boundWorkspace(t, t.TempDir())}).checkGuardBinary(t.Context())
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "no ./magus built")
		assert.Contains(t, got.Message, onPath)
	})

	t.Run("no binary anywhere", func(t *testing.T) {
		withoutPathMagus(t)
		got := (&runner{ws: boundWorkspace(t, t.TempDir())}).checkGuardBinary(t.Context())
		assert.Equal(t, check.Check{
			Status:  check.Fail,
			Details: []string{"build one: magus run build ."},
		}, withoutWording(got))
		assert.Contains(t, got.Message, "a guard hook is unenforced")
	})

	// A non-executable ./magus is not a binary a hook can run, so resolution has to
	// carry on to PATH rather than stopping at the name.
	t.Run("non-executable ./magus", func(t *testing.T) {
		withoutPathMagus(t)
		w := testkit.NewWorkspace(t)
		w.Write("magus", "not a binary\n")

		got := (&runner{ws: boundWorkspace(t, w.Root())}).checkGuardBinary(t.Context())
		assert.Equal(t, check.Fail, got.Status)
		assert.Contains(t, got.Message, "no ./magus and no magus on PATH")
	})
}

// TestResolveGuardBinaryForWiring is kept separate from checkGuardBinary on purpose, so
// a change to one check's resolution order cannot silently retarget the other's probe.
func TestResolveGuardBinaryForWiring(t *testing.T) {
	t.Run("prefers ./magus", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		bin := w.WriteExecutable("magus", "#!/bin/sh\n")

		got, ok := resolveGuardBinaryForWiring(w.Root())
		require.True(t, ok)
		assert.Equal(t, bin, got)
	})

	t.Run("falls back to PATH", func(t *testing.T) {
		bin := testkit.NewWorkspace(t)
		onPath := bin.WriteExecutable("magus", "#!/bin/sh\n")
		t.Setenv("PATH", bin.Root())

		got, ok := resolveGuardBinaryForWiring(t.TempDir())
		require.True(t, ok)
		assert.Equal(t, onPath, got)
	})

	t.Run("nothing to resolve", func(t *testing.T) {
		withoutPathMagus(t)
		_, ok := resolveGuardBinaryForWiring(t.TempDir())
		assert.False(t, ok)
	})

	t.Run("a directory named magus is not a binary", func(t *testing.T) {
		withoutPathMagus(t)
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, "magus"), 0o755))

		_, ok := resolveGuardBinaryForWiring(root)
		assert.False(t, ok)
	})
}

// observerSuite judges tallies of hosts that do and do not wire a read hook.
type observerSuite struct{ suite.Suite }

func TestObserverSuite(t *testing.T) { suite.Run(t, new(observerSuite)) }

func (s *observerSuite) TestHostWithNoReadHookIsAdviceNotFailure() {
	got := observerCheck(map[string]recorder.ObservedTally{"blind": {Writes: 40, Shell: 60}}, map[string]bool{"blind": true})

	s.Equal(check.Check{
		Name:    "agent-observer",
		Status:  check.Advice,
		Message: "read telemetry unavailable for blind: its harness wires no read hook, so 100 command(s) from it carry no reading trail",
	}, got)
}

func (s *observerSuite) TestWiredHostWithNoReadsFailsBesideAnUnwiredOne() {
	got := observerCheck(map[string]recorder.ObservedTally{
		"blind":   {Shell: 100},
		"sighted": {Shell: observerMinSample},
	}, map[string]bool{"blind": true})

	s.Equal(check.Fail, got.Status)
	s.Contains(got.Message, fmt.Sprintf("sighted: %d observed commands and NOT ONE read", observerMinSample))
	s.NotContains(got.Message, "blind")
	s.Contains(strings.Join(got.Details, "\n"), "read telemetry unavailable for blind")
}

func (s *observerSuite) TestOneHostsReadsDoNotCoverAnother() {
	got := observerCheck(map[string]recorder.ObservedTally{
		"loud":   {Reads: 500},
		"silent": {Shell: observerMinSample},
	}, nil)

	s.Equal(check.Fail, got.Status)
	s.Contains(got.Message, "silent: ")
}

func (s *observerSuite) TestSamplesTooSmallPerHostAreNotJudged() {
	got := observerCheck(map[string]recorder.ObservedTally{"a": {Shell: 1}, "b": {Shell: 1}}, nil)

	s.Equal(check.Check{
		Name:    "agent-observer",
		Status:  check.OK,
		Message: "2 observation(s) so far, too few to judge whether the read hook is firing",
	}, got)
}

func (s *observerSuite) TestSparseReadsAreAdvice() {
	got := observerCheck(map[string]recorder.ObservedTally{"a": {Reads: 1, Writes: observerReadRatio + observerMinSample}}, nil)

	s.Equal(check.Advice, got.Status)
	s.Contains(got.Message, "too sparse")
}

func (s *observerSuite) TestNothingRecordedIsOK() {
	got := observerCheck(nil, nil)

	s.Equal(check.OK, got.Status)
	s.Contains(got.Message, "no agent activity recorded yet")
}

func (s *observerSuite) TestHostWhoseHarnessDoesNotLoadIsJudgedAndSaid() {
	unwired, errs := hostsWithoutReadHook(context.Background(), s.T().TempDir(), []string{"", "no-such-host"})

	s.Empty(unwired)
	s.Require().Len(errs, 1)
	s.ErrorContains(errs[0], "no-such-host is judged as wiring a read hook")
}

func (s *observerSuite) TestLoadedHarnessDeclaringNoReadHookIsUnwired() {
	w := testkit.NewWorkspace(s.T())
	writeDoctorHarness(s.T(), w)

	unwired, errs := hostsWithoutReadHook(context.Background(), w.Root(), []string{"test-host"})

	s.Empty(errs)
	s.Equal(map[string]bool{"test-host": true}, unwired)
}

func TestHarnessConfigCandidates(t *testing.T) {
	w := testkit.NewWorkspace(t)
	writeDoctorHarness(t, w)

	got, err := harnessConfigCandidates(w.Root(), "test-host")
	require.NoError(t, err)
	assert.Equal(t, []string{w.Path("host", "hooks.json")}, got)
}

func TestGuardReferencedTemplates(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root, configDir := w.Root(), w.Path(".claude")

	fromRoot := w.Write("docs/guides/magus-command.buzz", "import \"std\";\n")
	besideConfig := w.Write(".claude/magus-path.buzz", "import \"std\";\n")

	t.Run("resolves against the root and against the config dir", func(t *testing.T) {
		body := []byte(`{"command": "magus buzz -s docs/guides/magus-command.buzz", "other": "magus-path.buzz"}`)
		found, missing := guardReferencedTemplates(root, configDir, body)
		assert.Equal(t, []string{fromRoot, besideConfig}, found)
		assert.Empty(t, missing)
	})

	// A shell expansion is not a path, and doctor resolves nothing it would have to run.
	t.Run("does not resolve a shell expansion from the root", func(t *testing.T) {
		body := []byte(`{"command": "magus buzz -s \"$(magus version)/docs/guides/magus-command.buzz\""}`)
		found, missing := guardReferencedTemplates(root, configDir, body)
		assert.Empty(t, found)
		assert.NotEmpty(t, missing)
	})

	// A config whose hook points at a template that is not there runs nothing;
	// reporting only what resolved would grade exactly that case as healthy.
	t.Run("an unresolvable token is the finding", func(t *testing.T) {
		body := []byte(`{"command": "magus buzz -s hooks/cursor-hook.buzz"}`)
		found, missing := guardReferencedTemplates(root, configDir, body)
		assert.Empty(t, found)
		assert.Equal(t, []string{"hooks/cursor-hook.buzz"}, missing, "the token is reported as the config wrote it")
	})

	t.Run("a config naming no template", func(t *testing.T) {
		found, missing := guardReferencedTemplates(root, configDir, []byte(`{"hooks": []}`))
		assert.Empty(t, found)
		assert.Empty(t, missing)
	})

	// The token starts at the nearest quote, space, tab, newline or '=', so a bare
	// basename is taken whole rather than swallowing the word before it.
	t.Run("a bare basename", func(t *testing.T) {
		bare := w.Write("cursor-hook.buzz", "import \"std\";\n")
		found, missing := guardReferencedTemplates(root, configDir, []byte("hook=cursor-hook.buzz\n"))
		assert.Equal(t, []string{bare}, found)
		assert.Empty(t, missing)
	})
}

func TestGuardTemplateMarkerProblem(t *testing.T) {
	marker := agent.GuardTemplateMarker

	t.Run("current", func(t *testing.T) {
		body := []byte(fmt.Sprintf("#!/bin/sh\n# %s %s\n", marker, agent.GuardTemplateVersion))
		assert.Equal(t, "", guardTemplateMarkerProblem(body))
	})

	t.Run("ahead of this binary", func(t *testing.T) {
		body := []byte(fmt.Sprintf("# %s magus.guard-template/v1alpha2\n", marker))
		assert.Equal(t, "", guardTemplateMarkerProblem(body))
	})

	// A MISSING marker is a finding, not a pass: the marker postdates the templates,
	// so a copy carrying none is older than versioning. Measured on a real machine, a
	// plugin still calling a removed subcommand graded healthy without this.
	t.Run("no marker at all", func(t *testing.T) {
		got := guardTemplateMarkerProblem([]byte("#!/bin/sh\necho hi\n"))
		assert.Contains(t, got, fmt.Sprintf("carries no %s line", marker))
		assert.Contains(t, got, "predates template versioning")
	})

	// A numeric marker is the form before api versions: refused, with the remedy.
	t.Run("numeric version", func(t *testing.T) {
		got := guardTemplateMarkerProblem([]byte(fmt.Sprintf("# %s 39\n", marker)))
		assert.Contains(t, got, `template marker "39" is not an api version`)
		assert.Contains(t, got, "re-download it")
	})

	// The marker on the last line, with no newline after it.
	t.Run("marker at end of file", func(t *testing.T) {
		assert.Equal(t, "", guardTemplateMarkerProblem([]byte(fmt.Sprintf("# %s %s", marker, agent.GuardTemplateVersion))))
	})
}

func TestCheckObserverRecording(t *testing.T) {
	// observe appends n hook observations of one tool into the workspace's trail.
	observe := func(t *testing.T, root, tool string, n int) {
		t.Helper()
		base := (&runner{root: root}).cacheDir()
		for i := range n {
			recorder.AppendAgentCommand(withSecrets(context.Background()), base, recorder.AgentCommand{
				Host: "test",
				Tool: tool,
				Path: fmt.Sprintf("file-%d.go", i),
			})
		}
	}

	// A workspace no agent has run in is the ordinary case, and failing it would train
	// people to ignore the check.
	t.Run("nothing recorded", func(t *testing.T) {
		got := (&runner{root: t.TempDir()}).checkObserverRecording(t.Context())
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "no agent activity recorded yet")
	})

	// Below the sample floor a handful of events with no reads is what a fixture or
	// one session looks like; judging it would be this check making the exact mistake
	// it exists to catch.
	t.Run("too few to judge", func(t *testing.T) {
		root := t.TempDir()
		observe(t, root, "file.write", observerMinSample-1)

		got := (&runner{root: root}).checkObserverRecording(t.Context())
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "too few to judge")
		assert.Contains(t, got.Message, strconv.Itoa(observerMinSample-1)+" observation(s)")
	})

	// Commands with no reads is the diagnostic pattern: wiring correct, doctor green,
	// and the story behind a change unreconstructable.
	t.Run("not one read", func(t *testing.T) {
		root := t.TempDir()
		observe(t, root, "file.write", 20)
		observe(t, root, "shell.command", 40)

		got := (&runner{root: root}).checkObserverRecording(t.Context())
		assert.Equal(t, check.Fail, got.Status)
		assert.Contains(t, got.Message, "NOT ONE read")
		require.NotEmpty(t, got.Details)
		assert.Contains(t, got.Details[0], "writes: 20")
		assert.Contains(t, got.Details[0], "shell: 40")
		assert.Contains(t, got.Details[0], "reads: 0")
	})

	// Wired, recording, and still useless for its purpose: a diff can name the agent
	// that wrote a file but not what it had just read.
	t.Run("sparse reading trail", func(t *testing.T) {
		root := t.TempDir()
		observe(t, root, "file.read", 5)
		observe(t, root, "file.write", 60)

		got := (&runner{root: root}).checkObserverRecording(t.Context())
		assert.Equal(t, check.Advice, got.Status)
		assert.Contains(t, got.Message, "too sparse to explain a change")
		assert.Contains(t, got.Message, "5 read(s) against 60 write(s)")
	})

	t.Run("recording healthily", func(t *testing.T) {
		root := t.TempDir()
		observe(t, root, "file.read", 60)
		observe(t, root, "file.write", 10)

		got := (&runner{root: root}).checkObserverRecording(t.Context())
		assert.Equal(t, check.OK, got.Status)
		assert.Contains(t, got.Message, "recording: 60 read(s), 10 write(s)")
	})
}

func TestCacheDir(t *testing.T) {
	assert.Equal(t, filepath.Join("/repo", ".magus"), (&runner{root: "/repo"}).cacheDir())

	abs := &runner{root: "/repo", opts: options{cfg: config.Config{Cache: config.Cache{Dir: "/var/cache/magus/"}}}}
	assert.Equal(t, filepath.FromSlash("/var/cache/magus"), abs.cacheDir())

	rel := &runner{root: "/repo", opts: options{cfg: config.Config{Cache: config.Cache{Dir: "build/cache"}}}}
	assert.Equal(t, filepath.Join("/repo", "build", "cache"), rel.cacheDir())
}

func TestFirstExistingConfig(t *testing.T) {
	assert.Equal(t, "", firstExistingConfig(t.TempDir()))

	dotted := testkit.NewWorkspace(t)
	want := dotted.Write(".magus.yaml", "log:\n")
	assert.Equal(t, want, firstExistingConfig(dotted.Root()))

	// magus.yaml wins when both exist, matching the loader's own order.
	both := testkit.NewWorkspace(t)
	plain := both.Write("magus.yaml", "log:\n")
	both.Write(".magus.yaml", "log:\n")
	assert.Equal(t, plain, firstExistingConfig(both.Root()))
}

func TestConfigFilePaths(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	w := testkit.NewWorkspace(t)
	want := w.Write("magus.yaml", "log:\n")

	got := configFilePaths(w.Root())
	assert.Contains(t, got, want)
	// Only files that exist: every path returned is handed straight to config.LoadFile,
	// and a missing one would be reported as a config problem the user does not have.
	for _, p := range got {
		_, err := os.Stat(p)
		require.NoError(t, err, p)
	}

	// An empty root is the server's path, where the workspace arrives through r.ws.
	assert.NotPanics(t, func() { configFilePaths("") })
}

func TestNameConvention(t *testing.T) {
	cases := []struct{ name, want string }{
		{"build", ""},
		{"", ""},
		{"no_cache", "snake_case"},
		{"buildAll", "camelCase"},
		{"BuildAll", "PascalCase"},
		{"Build", "PascalCase"},
		// A delimiter wins over casing: snake_case is the stronger signal.
		{"Build_All", "snake_case"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, nameConvention(c.name), "nameConvention(%q)", c.name)
	}
}

func TestEscapesRoot(t *testing.T) {
	assert.False(t, escapesRoot(""), "many node kinds put a name rather than a path here")
	assert.False(t, escapesRoot("internal/doctor/checks.go"))
	assert.False(t, escapesRoot("a..b"), "a name containing dots is not a parent segment")
	assert.True(t, escapesRoot("../elsewhere/x.go"))
	assert.True(t, escapesRoot("a/../../b"))
}

func TestToSlashRel(t *testing.T) {
	root := filepath.FromSlash("/repo")
	assert.Equal(t, "internal/doctor/checks.go",
		toSlashRel(root, filepath.Join(root, "internal", "doctor", "checks.go")))
	// filepath.Rel fails against an empty root, and the absolute path is better than
	// a detail naming no file at all.
	assert.Equal(t, filepath.FromSlash("/repo/x.go"), toSlashRel("", filepath.FromSlash("/repo/x.go")))
}

func TestSymlinkEscapes(t *testing.T) {
	// Both roots come resolved: an unresolved one makes every in-tree target read as an
	// escape.
	inside, away := testkit.NewWorkspace(t), testkit.NewWorkspace(t)
	inside.Write("inside.txt", "hi\n")
	away.Write("outside.txt", "hi\n")
	root, outside := inside.Root(), away.Root()

	t.Run("in-tree", func(t *testing.T) {
		link := filepath.Join(root, "in.link")
		require.NoError(t, os.Symlink(filepath.Join(root, "inside.txt"), link))
		_, escapes := symlinkEscapes(root, link)
		assert.False(t, escapes)
	})

	// The sandbox-escape vector this check exists for, where landlock is unavailable.
	t.Run("escaping", func(t *testing.T) {
		link := filepath.Join(root, "out.link")
		require.NoError(t, os.Symlink(filepath.Join(outside, "outside.txt"), link))
		target, escapes := symlinkEscapes(root, link)
		assert.True(t, escapes)
		assert.Contains(t, target, "outside.txt")
	})

	// EvalSymlinks fails on a dangling link, so direction is judged lexically instead
	// of the link being waved through.
	t.Run("dangling relative link", func(t *testing.T) {
		link := filepath.Join(root, "dangling.link")
		require.NoError(t, os.Symlink("../gone.txt", link))
		_, escapes := symlinkEscapes(root, link)
		assert.True(t, escapes)
	})

	t.Run("dangling in-tree link", func(t *testing.T) {
		link := filepath.Join(root, "dangling-inside.link")
		require.NoError(t, os.Symlink("gone.txt", link))
		_, escapes := symlinkEscapes(root, link)
		assert.False(t, escapes)
	})
}

func TestPrunedPrefix(t *testing.T) {
	// Nobody writes "gen/*.binpb" hoping it matches nothing.
	for _, glob := range []string{"gen/*.binpb", "./gen/**/*.go", "node_modules/**/*.js", "vendor/*"} {
		_, ok := prunedPrefix(glob)
		assert.True(t, ok, "prunedPrefix(%q)", glob)
	}
	dir, ok := prunedPrefix("gen/*.binpb")
	require.True(t, ok)
	assert.Equal(t, "gen", dir)

	// A wildcard-free path names one file and is resolved by stat, so it reaches the
	// key from inside a pruned tree normally.
	for _, glob := range []string{"gen/knowledge-graph.json", "**/*.go", "internal/**/*.go", "src/*.ts"} {
		_, ok := prunedPrefix(glob)
		assert.False(t, ok, "prunedPrefix(%q)", glob)
	}
}

// TestPrunedPrefixIgnoresARelativePrefix keeps "." and ".." out of the segment scan,
// which would otherwise never match an ignore dir but would cost a lookup each.
func TestPrunedPrefixIgnoresARelativePrefix(t *testing.T) {
	dir, ok := prunedPrefix("../gen/*.go")
	require.True(t, ok)
	assert.Equal(t, "gen", dir)
}

// TestGuardTemplateBasenamesAreShipped pins the list against the templates that actually
// exist, because for the whole life of one rename it named magus-pause, a file the same
// commit had renamed to magus-checkpoint.
//
// The cost of that is total and silent: guardReferencedTemplates only inspects a config
// for basenames in this list, so the one check written to catch a silently stale hook
// could not match the only name a config ever carries. A wired host graded healthy while
// running a script that invoked a subcommand magus no longer has.
//
// Membership is deliberately NOT asserted in the other direction: a template a host
// discovers by placing it in a directory is graded in checkGuardWiring's directory
// branch and correctly absent here.
func TestGuardTemplateBasenamesAreShipped(t *testing.T) {
	dir := filepath.Join("..", "..", "docs", "guides", "integrations", "agents")
	for _, base := range guardTemplateBasenames {
		assert.FileExistsf(t, filepath.Join(dir, base),
			"guardTemplateBasenames names %q, which this repo does not ship; a config can never carry that name, so the check silently matches nothing", base)
	}
}

// withoutWording blanks the name and message of c, the two fields a test leaves to the check or
// pins by substring, so the rest of the Check compares whole and a field added later is covered.
func withoutWording(c check.Check) check.Check {
	c.Name, c.Message = "", ""
	return c
}
