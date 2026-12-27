package vcs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs/vcstest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// jjForwardSuite holds two commits, with an empty working copy on the first.
type jjForwardSuite struct {
	suite.Suite
	dir           string
	first, second string
}

func TestJjForward(t *testing.T) { suite.Run(t, new(jjForwardSuite)) }

func (s *jjForwardSuite) SetupTest() {
	if _, err := exec.LookPath("jj"); err != nil {
		s.T().Skip("jj is not installed, so its fast-forward cannot run")
	}
	s.dir = s.T().TempDir()
	jjInitRepository(s.T(), s.dir, map[string]string{"a.txt": "one\n"})
	s.first = s.commitAt("@-")
	writeRepositoryFile(s.T(), s.dir, "a.txt", "two\n")
	vcsTestRun(s.T(), s.dir, "jj", "commit", "-m", "second")
	s.second = s.commitAt("@-")
	vcsTestRun(s.T(), s.dir, "jj", "new", s.first)
}

func (s *jjForwardSuite) commitAt(rev string) string {
	c, err := jjVCS{}.FindCommit(s.T().Context(), s.dir, rev)
	s.Require().NoError(err)
	return c.ID
}

func (s *jjForwardSuite) TestAnEmptyWorkingCopyMovesForward() {
	s.Require().NoError(jjVCS{}.FastForward(s.T().Context(), s.dir, s.second))

	s.Equal(s.second, s.commitAt("@-"))
}

func (s *jjForwardSuite) TestARevisionThatDoesNotDescendMovesNothing() {
	vcsTestRun(s.T(), s.dir, "jj", "new", s.second)

	s.Error(jjVCS{}.FastForward(s.T().Context(), s.dir, s.first))

	s.Equal(s.second, s.commitAt("@-"))
}

func (s *jjForwardSuite) TestALocalChangeOnAnotherLineMovesNothing() {
	writeRepositoryFile(s.T(), s.dir, "local.txt", "local\n")

	s.Error(jjVCS{}.FastForward(s.T().Context(), s.dir, s.second))

	s.Equal(s.first, s.commitAt("@-"))
	s.FileExists(filepath.Join(s.dir, "local.txt"))
}

func (s *jjForwardSuite) TestBranchHeadsListsLocalBookmarks() {
	vcsTestRun(s.T(), s.dir, "jj", "bookmark", "create", "job", "-r", s.second)

	got, err := jjVCS{}.BranchHeads(s.T().Context(), s.dir)

	s.Require().NoError(err)
	s.Equal(map[string]string{"job": s.second}, got)
}

// TestParseJJConflicts pins the `jj resolve --list` parse against output captured from
// jj 0.44.0. The "including 1 deletion" clause is load-bearing: it is the only signal
// that a side has no content, and getting it wrong would settle a modify/delete as a
// content conflict, which no regeneration can fix.
func TestParseJJConflicts(t *testing.T) {
	got := parseJJConflicts("f.txt       2-sided conflict\ngone.txt    2-sided conflict including 1 deletion\n")
	require.Len(t, got, 2)
	assert.Equal(t, types.Conflict{Path: "f.txt", Kind: types.ConflictKindContent}, got[0])
	assert.Equal(t, types.Conflict{Path: "gone.txt", Kind: types.ConflictKindDeleted}, got[1])

	t.Run("a path with spaces keeps them", func(t *testing.T) {
		got := parseJJConflicts("docs/my notes.md    2-sided conflict\n")
		require.Len(t, got, 1)
		assert.Equal(t, "docs/my notes.md", got[0].Path)
	})
	t.Run("clean tree yields none", func(t *testing.T) {
		assert.Empty(t, parseJJConflicts(""))
	})
	t.Run("higher arity still parses", func(t *testing.T) {
		got := parseJJConflicts("a.txt    3-sided conflict including 2 deletions\n")
		require.Len(t, got, 1)
		assert.Equal(t, types.ConflictKindDeleted, got[0].Kind)
	})
}

// TestConflictsDoesNotSwallowRealFailures pins the stderr-based discriminator.
//
// Reading `out` (STDOUT) cannot discriminate: vcsOutputRaw returns ("", err) on any
// failure, so `strings.Contains(out, "No conflicts") || out == ""` is unconditionally true on
// the error path and the real-failure branch below it is unreachable. jj missing from PATH, a
// directory that is not a jj repo, a cancelled context and a permission error would all report
// "no conflicts", and `magus vcs resolve` would then call the merge settled.
//
// A plain temp directory is the cheapest way to provoke a genuine failure; jj writes its
// "No conflicts found" notice to stderr, which is where the discriminator looks.
func TestConflictsDoesNotSwallowRealFailures(t *testing.T) {
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj not available")
	}
	_, err := jjVCS{}.Conflicts(t.Context(), t.TempDir())
	require.Error(t, err, "a directory that is not a jj repo must not report 'no conflicts'")
}

// jj keeps a repository's config under the user's config directory, so the registration is
// read back through jj rather than from the working copy. It routes jj resolve's
// arguments, the output file included, to the merge driver, leaves ui.merge-editor alone,
// and a second install changes nothing.
func TestJJMergeDriverRegistersTheToolInTheRepoConfig(t *testing.T) {
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj not available")
	}
	dir := t.TempDir()
	jjInitRepository(t, dir, map[string]string{"a.txt": "a\n"})
	ctx := t.Context()
	globs := types.MergeDriverGlobs{AutoResolve: []string{"CHANGELOG.md"}}

	changed, err := jjVCS{}.EnsureMergeDriver(ctx, dir, types.MergeDriverGlobs{Outputs: []string{"gen/**"}})
	require.NoError(t, err)
	assert.False(t, changed, "only auto-resolution has a use for the tool on jj")

	changed, err = jjVCS{}.EnsureMergeDriver(ctx, dir, globs)
	require.NoError(t, err)
	assert.True(t, changed)
	listed, err := vcsOutput(ctx, dir, "jj", "config", "list", "--repo")
	require.NoError(t, err)
	assert.Equal(t, `merge-tools.magus.program = "magus"`+"\n"+
		`merge-tools.magus.merge-args = ["vcs", "merge-driver", "$base", "$left", "$right", "$marker_length", "$path", "$output"]`+"\n"+
		`merge-tools.magus.merge-conflict-exit-codes = [1]`+"\n"+
		`merge-tools.magus.merge-tool-edits-conflict-markers = true`, listed)
	assert.NotContains(t, listed, "ui.merge-editor")

	registered, err := jjVCS{}.CheckMergeDriver(ctx, dir)
	require.NoError(t, err)
	assert.True(t, registered)
	command, err := jjVCS{}.MergeDriverCommand(ctx, dir)
	require.NoError(t, err)
	assert.Equal(t, "magus vcs merge-driver $base $left $right $marker_length $path $output", command)

	changed, err = jjVCS{}.EnsureMergeDriver(ctx, dir, globs)
	require.NoError(t, err)
	assert.False(t, changed, "installing twice is idempotent")
}

func TestJJHistoryFollowsPathsAndFirstParent(t *testing.T) {
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj not available")
	}
	dir := t.TempDir()
	run := func(args ...string) { vcsTestRun(t, dir, "jj", args...) }
	jjInitRepository(t, dir, map[string]string{"docs/a.md": "a\n", "x.txt": "x\n"})
	run("describe", "-r", "@-", "-m", "init")
	run("edit", "@-")
	run("new", "-m", "side adds docs")
	writeRepositoryFile(t, dir, "docs/b.md", "b\n")
	run("new", `subject(exact:"init")`, "-m", "main edits docs")
	writeRepositoryFile(t, dir, "docs/a.md", "a2\n")
	run("new", "@", `subject(exact:"side adds docs")`, "-m", "merge side")
	run("new", "-m", "main edits x")
	writeRepositoryFile(t, dir, "x.txt", "x2\n")

	assertHistoryScenario(t, jjVCS{}, dir)
}

// A path marker is only ever read after the fields, so a subject starting with "F" and a
// path starting with "F" both survive.
func TestParseJJHistory(t *testing.T) {
	rec := func(id string, files ...string) string {
		fields := []string{id, id[:2], "n", "e", "2026-01-02T03:04:05Z", "", "Fix the F key"}
		for _, f := range files {
			fields = append(fields, "F"+f)
		}
		return strings.Join(fields, commitDelim) + commitDelim
	}
	got := parseJJHistory(rec("abcd", "docs/a.md", "Fnamed") + rec("ef01"))
	require.Len(t, got, 2)
	assert.Equal(t, types.Commit{
		ID:      "abcd",
		Short:   "ab",
		Author:  types.Person{Name: "n", Email: "e"},
		Date:    got[0].Date, // the record's timestamp, parsed by parseCommit's own tests
		Subject: "Fix the F key",
		Files:   []string{"docs/a.md", "Fnamed"},
	}, got[0])
	assert.Equal(t, "ef01", got[1].ID)
	assert.Nil(t, got[1].Files)
}

func TestJJCheckoutIDReadsTheSharedOperationHead(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "primary")
	require.NoError(t, os.MkdirAll(filepath.Join(primary, "op_heads", "heads"), 0o755))
	for _, name := range []string{"b", "a"} {
		require.NoError(t, os.WriteFile(filepath.Join(primary, "op_heads", "heads", name), nil, 0o644))
	}
	secondary := filepath.Join(dir, "secondary")
	require.NoError(t, os.MkdirAll(filepath.Join(secondary, ".jj"), 0o755))
	rel, err := filepath.Rel(filepath.Join(secondary, ".jj"), primary)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(secondary, ".jj", "repo"), []byte(rel+"\n"), 0o644))

	id, ok := jjVCS{}.CheckoutID(secondary)
	require.True(t, ok)
	assert.Equal(t, "a,b", id)
}

func TestJJCheckoutIDSurvivesACleanDiff(t *testing.T) {
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj not available")
	}
	dir := t.TempDir()
	jjInitRepository(t, dir, map[string]string{"a.buzz": "one\n"})
	id, ok := jjVCS{}.CheckoutID(dir)
	require.True(t, ok)
	require.NotEmpty(t, id)

	vcsTestRun(t, dir, "jj", "diff", "--name-only")
	again, ok := jjVCS{}.CheckoutID(dir)
	require.True(t, ok)
	assert.Equal(t, id, again, "a clean diff writes no operation")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.buzz"), []byte("two\n"), 0o644))
	vcsTestRun(t, dir, "jj", "commit", "-m", "edit")
	committed, ok := jjVCS{}.CheckoutID(dir)
	require.True(t, ok)
	assert.NotEqual(t, id, committed)
}

func TestJJIgnoredFilesNamesWhatJJDoesNotTrack(t *testing.T) {
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj not available")
	}
	dir := t.TempDir()
	jjInitRepository(t, dir, map[string]string{
		".gitignore":     "installed/\n*.log\n",
		"kept.txt":       "k\n",
		"sub/also.txt":   "a\n",
		"installed/a.js": "x\n",
		"sub/stray.log":  "x\n",
	})
	writeRepositoryFile(t, dir, "fresh.txt", "new\n")

	got, err := jjVCS{}.IgnoredFiles(t.Context(), dir, []string{"installed", "kept.txt", "fresh.txt", "sub", "sub/stray.log", "missing.txt"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"installed", "sub/stray.log"}, got,
		"a file jj snapshots is not ignored, a directory holding a tracked file is not, and an absent path is not")
}

func TestJJIgnoredFilesAnswersInPathsRelativeToDir(t *testing.T) {
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj not available")
	}
	dir := t.TempDir()
	jjInitRepository(t, dir, map[string]string{".gitignore": "*.log\n", "sub/a.txt": "a\n", "sub/b.log": "b\n"})

	got, err := jjVCS{}.IgnoredFiles(t.Context(), filepath.Join(dir, "sub"), []string{"a.txt", "b.log"})
	require.NoError(t, err)
	assert.Equal(t, []string{"b.log"}, got)
}

type jjOperationCommandsSuite struct{ suite.Suite }

func TestJJOperationCommands(t *testing.T) { suite.Run(t, new(jjOperationCommandsSuite)) }

// jj answers that it never stops, rather than an empty list a caller could read as a
// list it failed to match.
func (s *jjOperationCommandsSuite) TestJJSaysItNeverStops() {
	cmds, stops := jjVCS{}.OperationCommands()
	s.False(stops)
	s.Empty(cmds)
}

func (s *jjOperationCommandsSuite) TestASquashFoldsIntoTheTip() {
	cmd, ok := jjVCS{}.FoldCommand("kxyz", true)
	s.True(ok)
	s.Equal("jj squash --into kxyz", cmd)
}

func (s *jjOperationCommandsSuite) TestASquashFoldsBelowTheTip() {
	cmd, ok := jjVCS{}.FoldCommand("kxyz", false)
	s.True(ok)
	s.Equal("jj squash --into kxyz", cmd)
}

func TestJJRegisteredCheckoutsListsThePrimaryFirstAndDropsAGoneWorkspace(t *testing.T) {
	parent := t.TempDir()
	main, second := filepath.Join(parent, "main"), filepath.Join(parent, "second")
	require.NoError(t, os.Mkdir(main, 0o755))
	vcstest.Init(t, "jj", main, map[string]string{"a.txt": "a\n"})
	vcstest.AddCheckout(t, "jj", main, second)

	all, err := jjVCS{}.RegisteredCheckouts(t.Context(), second)

	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.True(t, all[0].Primary)
	assert.False(t, all[1].Primary)
	assert.Equal(t, "second", filepath.Base(all[1].Root))

	require.NoError(t, os.RemoveAll(second))
	all, err = jjVCS{}.RegisteredCheckouts(t.Context(), main)

	require.NoError(t, err)
	assert.Len(t, all, 1)
}
