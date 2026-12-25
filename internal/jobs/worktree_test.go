package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type FollowCheckpointSuite struct {
	suite.Suite
	store *Store
	loc   Location
	repo  *testkit.Repo
	row   job.Job
	start string
}

func TestFollowCheckpointSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FollowCheckpointSuite))
}

func (s *FollowCheckpointSuite) SetupTest() {
	s.store, s.loc, s.repo = worktreeStore(s.T())
	s.row = forkInto(s.T(), s.store, "w1", "")
	s.start = s.row.Worktree.Base
}

func (s *FollowCheckpointSuite) advance() string {
	s.repo.Git("commit", "-q", "--allow-empty", "-m", "newer")
	return s.repo.Head()
}

func (s *FollowCheckpointSuite) fork(checkpoint string) (job.Worktree, error) {
	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w1", s.row.Worktree.Root, checkpoint, "")
	s.False(made)
	return wt, err
}

func (s *FollowCheckpointSuite) head() string {
	return s.repo.Git("-C", s.row.Worktree.Root, "rev-parse", "HEAD")
}

func (s *FollowCheckpointSuite) TestACleanCheckoutFastForwardsToADescendant() {
	newer := s.advance()
	wt, err := s.fork(newer)
	s.Require().NoError(err)
	s.Equal(newer, wt.Base)
	s.Equal(newer, s.head())
	s.Equal("w1", s.repo.Git("-C", wt.Root, "symbolic-ref", "--short", "HEAD"))
}

func (s *FollowCheckpointSuite) TestADirtyCheckoutIsRefusedNamingThePathAndStays() {
	newer := s.advance()
	s.Require().NoError(os.WriteFile(filepath.Join(s.row.Worktree.Root, "a.txt"), []byte("work\n"), 0o644))
	_, err := s.fork(newer)
	s.Require().ErrorContains(err, s.row.Worktree.Root)
	s.ErrorContains(err, "uncommitted work (a.txt)")
	s.Equal(s.start, s.head())
}

func (s *FollowCheckpointSuite) TestACheckpointThatLeavesCommitsBehindIsRefused() {
	newer := s.advance()
	s.repo.Git("-C", s.row.Worktree.Root, "commit", "-q", "--allow-empty", "-m", "the job's own")
	mine := s.head()
	_, err := s.fork(newer)
	s.Require().ErrorContains(err, "stays at")
	s.Equal(mine, s.head())
}

func (s *FollowCheckpointSuite) TestForkingAtItsOwnBaseKeepsItsCommits() {
	s.repo.Git("-C", s.row.Worktree.Root, "commit", "-q", "--allow-empty", "-m", "the job's own")
	mine := s.head()
	wt, err := s.fork(s.start)
	s.Require().NoError(err)
	s.Equal(s.start, wt.Base)
	s.Equal(mine, s.head())
}

// The re-fork keeps its checkpoint, so wait reads the job's own commits as
// its work, and exec reads them as a match, not a divergence.
func (s *FollowCheckpointSuite) TestAReforkOverTheJobsOwnCommitsKeepsItsCheckpoint() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.row.Worktree.Root, "mine.txt"), []byte("work\n"), 0o644))
	s.repo.Git("-C", s.row.Worktree.Root, "add", "mine.txt")
	s.repo.Git("-C", s.row.Worktree.Root, "commit", "-q", "-m", "the job's own")
	wt, err := s.fork(s.start)
	s.Require().NoError(err)

	checkpoint := StartCheckpoint(s.T().Context(), s.start, wt)

	s.Equal(s.start, checkpoint)
	_, err = s.store.Update(s.T().Context(), "w1", func(u *job.Job) { u.Checkpoint = checkpoint })
	s.Require().NoError(err)
	taken, err := NewStore(Location{StateBase: s.loc.StateBase, CacheDir: s.loc.CacheDir, Root: wt.Root}).Exec(s.T().Context(), "w1")
	s.Require().NoError(err)
	s.Equal(job.BaseMatch, taken.BaseVerdict)
	seen, err := CheckpointObserver(wt.Root, nil)(s.T().Context(), taken)
	s.Require().NoError(err)
	s.True(seen.ChangedKnown)
	s.Contains(seen.Changed, "mine.txt")
}

func (s *FollowCheckpointSuite) TestAForkNamingNoCheckpointStartsAtTheHead() {
	s.repo.Git("-C", s.row.Worktree.Root, "commit", "-q", "--allow-empty", "-m", "the job's own")
	mine := s.head()
	wt, err := s.fork("")
	s.Require().NoError(err)

	s.Equal(mine, StartCheckpoint(s.T().Context(), "", wt))
}

func (s *FollowCheckpointSuite) TestAnUnknownCheckpointIsRefused() {
	_, err := s.fork("0123456789abcdef0123456789abcdef01234567")
	s.Require().ErrorContains(err, "cannot find")
	s.Equal(s.start, s.head())
}

// JJFollowCheckpointSuite holds a jj checkout, whose head is usually an
// empty commit on top of the revision it stands at.
type JJFollowCheckpointSuite struct {
	suite.Suite
	store *Store
	root  string
	row   job.Job
}

func TestJJFollowCheckpointSuite(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj not available")
	}
	suite.Run(t, new(JJFollowCheckpointSuite))
}

func (s *JJFollowCheckpointSuite) jj(dir string, args ...string) string {
	cmd := exec.Command("jj", append([]string{"--config", "user.name=t", "--config", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	s.Require().NoError(err, "jj %v", args)
	return strings.TrimSpace(string(out))
}

// commit closes a new file at dir's working copy, returning that commit.
func (s *JJFollowCheckpointSuite) commit(dir, name string) string {
	s.Require().NoError(os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644))
	s.jj(dir, "commit", "-m", name)
	return s.parent(dir)
}

func (s *JJFollowCheckpointSuite) parent(dir string) string {
	return s.jj(dir, "log", "-r", "@-", "--no-graph", "-T", "commit_id")
}

func (s *JJFollowCheckpointSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.jj(s.root, "git", "init")
	base := s.commit(s.root, "a.txt")
	s.store = NewStore(Location{StateBase: s.T().TempDir(), CacheDir: s.T().TempDir(), Root: s.root})
	dir := filepath.Join(s.T().TempDir(), "w1")
	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w1", dir, base, "")
	s.Require().NoError(err)
	s.Require().True(made)
	seed(s.T(), s.store, job.Job{ID: "w1", State: job.StateDeclared, Paths: job.Paths{Write: []string{"a.txt"}}})
	s.row, err = s.store.RecordWorktree(s.T().Context(), "w1", wt)
	s.Require().NoError(err)
}

func (s *JJFollowCheckpointSuite) fork(checkpoint string) (job.Worktree, error) {
	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w1", s.row.Worktree.Root, checkpoint, "")
	s.False(made)
	return wt, err
}

func (s *JJFollowCheckpointSuite) TestAHeldCheckoutFastForwardsToADescendant() {
	newer := s.commit(s.root, "b.txt")
	wt, err := s.fork(newer)
	s.Require().NoError(err)
	s.Equal(newer, wt.Base)
	s.Equal(newer, s.parent(wt.Root))
}

func (s *JJFollowCheckpointSuite) TestACheckpointThatLeavesCommitsBehindIsRefused() {
	newer := s.commit(s.root, "b.txt")
	mine := s.commit(s.row.Worktree.Root, "c.txt")
	_, err := s.fork(newer)
	s.Require().ErrorContains(err, "stays at")
	s.Equal(mine, s.parent(s.row.Worktree.Root))
}

func TestAdoptingAtAnAncestorOfTheHeadStaysAtTheHead(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	old := repo.Head()
	repo.Git("commit", "-q", "--allow-empty", "-m", "newer")
	dir := filepath.Join(t.TempDir(), "shared")
	repo.Git("worktree", "add", "-q", "-b", "shared", dir)

	wt, made, err := s.ForkWorktree(t.Context(), "child", dir, old, "")
	require.NoError(t, err)
	assert.False(t, made)
	assert.Equal(t, repo.Head(), wt.Base)
}

func TestInstallProjectsNamesOwnersWithAnInstallTarget(t *testing.T) {
	t.Parallel()
	projects := []*types.Project{
		{Path: "."},
		{Path: "docs", MagusfileTargets: []string{"install"}},
		{Path: "libs/xdg"},
	}
	row := job.Job{Paths: job.Paths{Write: []string{"docs/a.md", "docs/b.md", "libs/xdg/x.go", "main.go"}}}
	assert.Equal(t, "docs", InstallProjects(t.TempDir(), dirWith(t, "docs"), row, projects))
}

func TestInstallProjectsSaysNoneForAGoOnlyJob(t *testing.T) {
	t.Parallel()
	projects := []*types.Project{{Path: "."}, {Path: "docs", MagusfileTargets: []string{"install"}}}
	assert.Equal(t, "none", InstallProjects(t.TempDir(), t.TempDir(), job.Job{Paths: job.Paths{Write: []string{"main.go"}}}, projects))
}

func TestInstallProjectsSkipsAProjectTheCheckoutLacks(t *testing.T) {
	t.Parallel()
	checkout := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(checkout, "docs"), 0o755))
	projects := []*types.Project{
		{Path: "docs", MagusfileTargets: []string{"install"}},
		{Path: "libs/embed/train", MagusfileTargets: []string{"install"}},
	}
	row := job.Job{Paths: job.Paths{Write: []string{"docs/a.md", "libs/embed/train/x.go"}}}
	assert.Equal(t, "docs", InstallProjects(t.TempDir(), checkout, row, projects))
	assert.Equal(t, "none", InstallProjects(t.TempDir(), t.TempDir(), row, projects))
}

func TestAPostconditionAddedDuringAForkIsSaidOnce(t *testing.T) {
	t.Parallel()
	s, _ := validateWorkspace(t)
	var notes strings.Builder
	s.notices = &notes
	merge := func(u *job.Job) { u.Paths.Write, u.Check = []string{"cli/registry.go"}, forkCheck() }

	quiet := s.view()
	quiet.notices = io.Discard
	_, err := validateDryFork(t.Context(), quiet, "w", merge)
	require.NoError(t, err)
	_, _ = ForkMerge(t.Context(), s, "w", merge, config.Jobs{}, nil)
	assert.Equal(t, 1, strings.Count(notes.String(), `added the postcondition "lint"`), notes.String())
}

func TestInstallProjectsSaysNoneForAReadOnlyJob(t *testing.T) {
	t.Parallel()
	projects := []*types.Project{{Path: "docs", MagusfileTargets: []string{"install"}}}
	assert.Equal(t, "none", InstallProjects(t.TempDir(), t.TempDir(), job.Job{ReadOnly: true}, projects))
}

// A ./magus already in the checkout may be its worker's own build, so it is
// never what placement copies or vouches for.
func TestPlaceBuiltBinarySkipsTheCheckoutsOwnMagus(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	dir := t.TempDir()
	own := filepath.Join(dir, "magus")
	require.NoError(t, os.WriteFile(own, []byte(versionScript("own", types.MagusBuild{Version: "v0.5.0", Commit: repo.Head()})), 0o755))
	placed, err := s.PlaceBuiltBinary(t.Context(), repo.Head(), dir, own)
	require.NoError(t, err)
	assert.Empty(t, placed)
}

func TestPlaceBuiltBinaryFindsNoneWhenExeCannotAnswer(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	placed, err := s.PlaceBuiltBinary(t.Context(), repo.Head(), t.TempDir(), filepath.Join(t.TempDir(), "absent"))
	require.NoError(t, err)
	assert.Empty(t, placed)
}

// Soft paths come from the symbol index, so warm must raise what cold does.
func TestSoftPathsRaiseNoWorkspaceProblem(t *testing.T) {
	t.Parallel()
	store, _ := validateWorkspace(t)
	cold := job.Job{ID: "w", Paths: job.Paths{Write: []string{"docs/site/page.buzz"}}, ReadOnly: false, Check: fixtureCheck(types.LeaseCheck{Target: "site-generate", Project: "docs"})}
	warm := cold.Clone()
	warm.Paths.Write = append(warm.Paths.Write, "cli/registry_test.go")
	warm.Paths.Soft = []string{"cli/registry_test.go"}

	coldList, _ := workspaceProblems(t.Context(), store, nil, cold, cold, false, nil)
	warmList, _ := workspaceProblems(t.Context(), store, nil, warm, warm, false, nil)
	assert.Equal(t, codes(coldList), codes(warmList))
	assert.NotContains(t, codes(warmList), types.GateNotRun)

	warm.Paths.Soft = nil
	declared, _ := workspaceProblems(t.Context(), store, nil, warm, warm, false, nil)
	assert.Contains(t, codes(declared), types.GateNotRun, "the same path, declared, raises its gate")
}

// worktreeStore is a job store over a fresh git repository, and that repository.
func worktreeStore(t *testing.T) (*Store, Location, *testkit.Repo) {
	t.Helper()
	repo := execRepository(t)
	loc := Location{StateBase: t.TempDir(), CacheDir: t.TempDir(), Root: repo.Root()}
	return NewStore(loc), loc, repo
}

// forkInto makes job id's checkout in a fresh directory, declares the job and records the
// checkout on it, the way `magus job fork --checkout` does.
func forkInto(t *testing.T, s *Store, id, binary string) job.Job {
	t.Helper()
	wt, made, err := s.ForkWorktree(t.Context(), id, filepath.Join(t.TempDir(), id), "", binary)
	require.NoError(t, err)
	require.True(t, made)
	seed(t, s, job.Job{ID: id, State: job.StateDeclared, Paths: job.Paths{Write: []string{"a.txt"}}})
	row, err := s.RecordWorktree(t.Context(), id, wt)
	require.NoError(t, err)
	return row
}

func TestForkWorktreeMakesTheJobsCheckoutAtTheForkersRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _, repo := worktreeStore(t)

	row := forkInto(t, s, "w1", "")
	wt := *row.Worktree
	assert.Equal(t, repo.Head(), wt.Base)
	assert.FileExists(t, filepath.Join(wt.Root, "a.txt"), "the checkout holds the revision it was made at")
	assert.Equal(t, "w1", repo.Git("-C", wt.Root, "symbolic-ref", "--short", "HEAD"), "the job commits on a branch named after it")
	assert.Empty(t, wt.Binary)
	assert.True(t, wt.Made, "the fork made it, so it is magus's to remove")
	assert.NoFileExists(t, filepath.Join(wt.Root, "magus"), "a forker running magus from PATH places none")

	again, made, err := s.ForkWorktree(ctx, "w1", wt.Root, "", "")
	require.NoError(t, err)
	assert.False(t, made, "forking the job again into its own checkout makes nothing")
	assert.Equal(t, wt, again)

	_, _, err = s.ForkWorktree(ctx, "w1", filepath.Join(t.TempDir(), "elsewhere"), "", "")
	require.ErrorContains(t, err, fmt.Sprintf("already owns the checkout %s, which its fork made", wt.Root))
}

func TestForkWorktreeRefusesACheckpointWithUncommittedChanges(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	dir := filepath.Join(t.TempDir(), "w1")

	_, _, err := s.ForkWorktree(t.Context(), "w1", dir, repo.Head()+"+00112233445566778899aabbccddeeff", "")
	require.ErrorContains(t, err, "uncommitted changes")
	assert.NoDirExists(t, dir)
}

// A row forked from inside an integrator's existing checkout got no worktree record, and the
// guard then refused magus there as a sibling; --checkout naming it adopts it instead.
func TestForkWorktreeAdoptsALinkedCheckoutThatAlreadyStands(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _, repo := worktreeStore(t)
	dir := filepath.Join(t.TempDir(), "integrator")
	repo.Git("worktree", "add", "-q", "-b", "integrator", dir)

	wt, made, err := s.ForkWorktree(ctx, "finish", dir, "", "")
	require.NoError(t, err)
	assert.False(t, made, "an adopted checkout is not the fork's to discard")
	source := wt.Source
	assert.True(t, samePath(repo.Root(), source), "removal runs from the primary checkout, not from inside the adopted one")
	assert.Equal(t, job.Worktree{Root: dir, Source: source, Base: repo.Head(), Created: wt.Created}, wt)

	linked, err := s.LinkedCheckout(ctx, dir)
	require.NoError(t, err)
	assert.True(t, linked)
	primary, err := s.LinkedCheckout(ctx, repo.Root())
	require.NoError(t, err)
	assert.False(t, primary)

	seed(t, s, job.Job{ID: "finish", State: job.StateDeclared, Paths: job.Paths{Write: []string{"a.txt"}}})
	_, err = s.RecordWorktree(ctx, "finish", wt)
	require.NoError(t, err)
	owned, err := s.OwnedCheckout(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, dir, owned)
	none, err := s.OwnedCheckout(t.Context(), repo.Root())
	require.NoError(t, err)
	assert.Empty(t, none)

	_, _, err = s.ForkWorktree(ctx, "other", t.TempDir(), "", "")
	require.ErrorContains(t, err, "is not a linked checkout of this repository")

	// The job adopted its checkout rather than owning it, so forking it elsewhere rebinds it.
	moved := filepath.Join(t.TempDir(), "moved")
	again, made, err := s.ForkWorktree(ctx, "finish", moved, "", "")
	require.NoError(t, err)
	assert.True(t, made)
	assert.Equal(t, moved, again.Root)
	assert.DirExists(t, dir, "the adopted checkout stands")
}

// A child forked from outside its parent's checkout inherits the checkout the parent's fork
// recorded; one the parent was only taken in is named, not inherited.
func TestParentCheckoutIsWhereTheParentWorksWhenNotHere(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	parent := forkInto(t, s, "parent", "")
	elsewhere := t.TempDir()
	seed(t, s, job.Job{ID: "taken", State: job.StateRunning, ReadOnly: true, CheckoutRoot: elsewhere})
	seed(t, s, job.Job{ID: "untaken", State: job.StateDeclared, ReadOnly: true})

	for name, tc := range map[string]struct {
		here, parent, dir string
		bound             bool
	}{
		"a parent's fork-made checkout":    {here: repo.Root(), parent: "parent", dir: parent.Worktree.Root, bound: true},
		"forked inside the parent's":       {here: parent.Worktree.Root, parent: "parent"},
		"a parent taken in another":        {here: repo.Root(), parent: "taken", dir: elsewhere},
		"a parent nobody took":             {here: repo.Root(), parent: "untaken"},
		"a parent the store does not know": {here: repo.Root(), parent: "nobody"},
	} {
		dir, bound, err := s.ParentCheckout(t.Context(), tc.here, tc.parent)
		require.NoError(t, err, name)
		assert.Equal(t, tc.dir, dir, name)
		assert.Equal(t, tc.bound, bound, name)
	}
}

func TestMirroredBinaryIsOnlyTheForkingCheckoutsOwnMagus(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	local := filepath.Join(root, "magus")
	require.NoError(t, os.WriteFile(local, []byte("local\n"), 0o755))
	onPath := filepath.Join(t.TempDir(), "magus")
	require.NoError(t, os.WriteFile(onPath, []byte("local\n"), 0o755))

	assert.Equal(t, local, MirroredBinary(local, root))
	assert.Empty(t, MirroredBinary(onPath, root), "a magus on PATH is not the checkout's own, however alike")
	assert.Empty(t, MirroredBinary(onPath, t.TempDir()), "a checkout holding no ./magus has none to mirror")
}

// forkersBinary is a stand-in ./magus, and a context saying the running magus was built as
// build.
func forkersBinary(t *testing.T, build types.MagusBuild) (string, context.Context) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "magus")
	require.NoError(t, os.WriteFile(bin, []byte(versionScript("build 1", build)), 0o755))
	return bin, types.WithMagusBuild(t.Context(), build)
}

// versionScript answers `version -o json` as a magus built as build.
func versionScript(marker string, build types.MagusBuild) string {
	return fmt.Sprintf("#!/bin/sh\n# %s\necho '{\"version\":%q,\"commit\":%q,\"dirty\":%t}'\n", marker, build.Version, build.Commit, build.Dirty)
}

func TestForkWorktreePlacesTheForkersBinary(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	bin, ctx := forkersBinary(t, types.MagusBuild{Version: "v0.5.0-1-gabc", Commit: repo.Head()})

	wt, made, err := s.ForkWorktree(ctx, "w1", filepath.Join(t.TempDir(), "w1"), "", bin)
	require.NoError(t, err)
	require.True(t, made)
	assert.Equal(t, filepath.Join(wt.Root, "magus"), wt.Binary)
	body, err := os.ReadFile(wt.Binary)
	require.NoError(t, err)
	assert.Contains(t, string(body), "# build 1\n")
	info, err := os.Stat(wt.Binary)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&0o111, "the placed binary runs")
}

func TestForkWorktreeSkipsAForkersBinaryBuiltElsewhere(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	bin, ctx := forkersBinary(t, types.MagusBuild{Version: "v0.5.0-1-gabc", Commit: "0123456789abcdef0123456789abcdef01234567"})

	wt, made, err := s.ForkWorktree(ctx, "stale", filepath.Join(t.TempDir(), "stale"), repo.Head(), bin)
	require.NoError(t, err)
	require.True(t, made)
	assert.Empty(t, wt.Binary, "a binary built at another commit is left for provisioning")
	assert.NoFileExists(t, filepath.Join(wt.Root, "magus"))
}

// CleanBuildRefusalSuite pins which binaries a fork places or pins as a clean
// build at a base, judged by what each binary says of itself.
type CleanBuildRefusalSuite struct {
	suite.Suite
	base string
}

func TestCleanBuildRefusalSuite(t *testing.T) {
	suite.Run(t, new(CleanBuildRefusalSuite))
}

func (s *CleanBuildRefusalSuite) SetupTest() {
	s.base = "0123456789abcdef0123456789abcdef01234567"
}

func (s *CleanBuildRefusalSuite) refusal(build types.MagusBuild) error {
	bin, _ := forkersBinary(s.T(), build)
	return CleanBuildRefusal(s.T().Context(), bin, s.base)
}

func (s *CleanBuildRefusalSuite) TestACleanBuildAtTheBasePasses() {
	s.NoError(s.refusal(types.MagusBuild{Version: "v0.5.0", Commit: s.base}))
}

func (s *CleanBuildRefusalSuite) TestAVersionEndingInDirtyIsRefused() {
	s.ErrorContains(s.refusal(types.MagusBuild{Version: "v0.5.0-dirty", Commit: s.base}), "uncommitted changes")
}

func (s *CleanBuildRefusalSuite) TestABuildReportingDirtyIsRefused() {
	s.ErrorContains(s.refusal(types.MagusBuild{Version: "v0.5.0", Commit: s.base, Dirty: true}), "uncommitted changes")
}

func (s *CleanBuildRefusalSuite) TestABuildAtAnotherCommitIsRefused() {
	s.ErrorContains(s.refusal(types.MagusBuild{Version: "v0.5.0", Commit: "fedcba9876543210fedcba9876543210fedcba98"}), "not at 0123456789ab")
}

func (s *CleanBuildRefusalSuite) TestABinaryThatCannotAnswerIsRefused() {
	s.ErrorContains(CleanBuildRefusal(s.T().Context(), filepath.Join(s.T().TempDir(), "absent"), s.base), "does not say what it was built from")
	s.ErrorContains(CleanBuildRefusal(s.T().Context(), "", s.base), "no binary was named")
}

// Below a checkout whose ./magus a live row pins, a magus hands that binary
// the call. Asking a candidate's version turns the hand-off off.
func (s *CleanBuildRefusalSuite) TestItAsksTheBinaryItselfAndNotAWorkspaceMagus() {
	bin := filepath.Join(s.T().TempDir(), "magus")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$MAGUS_NO_BOOTSTRAP_EXEC\" = 1 ]; then echo '{\"version\":\"v0.5.0\",\"commit\":%q}'; else echo '{\"version\":\"v0.5.0\",\"commit\":\"handed-off\"}'; fi\n", s.base)
	s.Require().NoError(os.WriteFile(bin, []byte(script), 0o755))
	s.NoError(CleanBuildRefusal(s.T().Context(), bin, s.base))
}

// BinaryContractSuite pins the digest a binary reports of the contract it
// was built with, which a fork compares against the checkout's tree.
type BinaryContractSuite struct {
	suite.Suite
}

func TestBinaryContractSuite(t *testing.T) {
	suite.Run(t, new(BinaryContractSuite))
}

func (s *BinaryContractSuite) script(body string) string {
	bin := filepath.Join(s.T().TempDir(), "magus")
	s.Require().NoError(os.WriteFile(bin, fmt.Appendf(nil, "#!/bin/sh\n%s\n", body), 0o755))
	return bin
}

func (s *BinaryContractSuite) TestItReadsTheEmbeddedDigest() {
	bin := s.script(`echo '{"version":"v0.5.0","embedded":{"contract_sha256":"abc"}}'`)
	s.Equal("abc", BinaryContract(s.T().Context(), bin))
}

func (s *BinaryContractSuite) TestABinaryFromBeforeTheDigestSaysNone() {
	bin := s.script(`echo '{"version":"v0.4.0"}'`)
	s.Empty(BinaryContract(s.T().Context(), bin))
}

func (s *BinaryContractSuite) TestABinaryThatCannotAnswerSaysNone() {
	s.Empty(BinaryContract(s.T().Context(), s.script("exit 1")))
	s.Empty(BinaryContract(s.T().Context(), ""))
}

func TestAdoptedCheckoutWithAStaleBinaryIsNotBuiltAtItsBase(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	dir := filepath.Join(t.TempDir(), "adopted")
	first, ctx := forkersBinary(t, types.MagusBuild{Version: "v0.5.0", Commit: repo.Head()})
	made, _, err := s.ForkWorktree(ctx, "maker", dir, "", first)
	require.NoError(t, err)
	stale := types.MagusBuild{Version: "v0.5.0", Commit: "0123456789abcdef0123456789abcdef01234567"}
	require.NoError(t, os.WriteFile(made.Binary, []byte(versionScript("stale", stale)), 0o755))

	wt, madeNow, err := s.ForkWorktree(ctx, "adopter", dir, "", first)
	require.NoError(t, err)
	assert.False(t, madeNow)
	assert.NotEmpty(t, wt.Binary, "the adopted checkout holds a ./magus")
	assert.ErrorContains(t, CleanBuildRefusal(ctx, wt.Binary, wt.Base), "not at", "which the fork must replace")
}

// A checkout holding the bootstrap script builds its own ./magus, so the forker's is never
// copied into it, whatever it was built from: a dirty or older forker never blocks the fork.
// A workspace without the script takes the forker's binary as a tool
// when it is a clean build at the fork's base.
func TestForkWorktreeCopiesNoBinaryIntoACheckoutThatBuildsItsOwn(t *testing.T) {
	t.Parallel()
	s, _, repo := worktreeStore(t)
	built := repo.Head()
	builds := repo.Commit("builds its own", map[string]string{"magus.yaml": hookConfig, testHook: "namespace b;\n"})

	for name, build := range map[string]types.MagusBuild{
		"a build from uncommitted changes":          {Version: "v0.5.0-1-gabc-dirty", Commit: built},
		"an unstamped build":                        {Version: "unknown", Commit: "unknown"},
		"a build at a commit this repository lacks": {Version: "v0.5.0-1-gabc", Commit: "0123456789abcdef0123456789abcdef01234567"},
	} {
		t.Run(name, func(t *testing.T) {
			bin, ctx := forkersBinary(t, build)
			wt, made, err := s.ForkWorktree(ctx, "own-"+strings.ReplaceAll(name, " ", "-"), filepath.Join(t.TempDir(), "w"), builds, bin)
			require.NoError(t, err)
			require.True(t, made)
			assert.True(t, BuildsItsOwnMagus(wt.Root))
			assert.Empty(t, wt.Binary, "the checkout builds its own")
			assert.NoFileExists(t, filepath.Join(wt.Root, "magus"))
		})
	}

	bin, ctx := forkersBinary(t, types.MagusBuild{Version: "v0.5.0", Commit: built})
	wt, made, err := s.ForkWorktree(ctx, "tool", filepath.Join(t.TempDir(), "tool"), built, bin)
	require.NoError(t, err)
	require.True(t, made)
	assert.False(t, BuildsItsOwnMagus(wt.Root))
	assert.Equal(t, filepath.Join(wt.Root, "magus"), wt.Binary, "a checkout that cannot build one takes the forker's")
}

func TestExecTakesAJobInItsOwnCheckoutAndNowhereElse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, loc, _ := worktreeStore(t)
	row := forkInto(t, s, "w1", "")

	_, err := s.Exec(ctx, "w1")
	require.ErrorIs(t, err, ErrHeldElsewhere)
	assert.ErrorContains(t, err, row.Worktree.Root)

	taken, err := NewStore(Location{StateBase: loc.StateBase, CacheDir: loc.CacheDir, Root: row.Worktree.Root}).Exec(ctx, "w1")
	require.NoError(t, err)
	assert.Equal(t, row.Worktree.Root, taken.CheckoutRoot)
	assert.Equal(t, job.StateRunning, taken.State)
}

// A worker the host isolated in a fresh linked checkout takes a job nobody took, whose fork
// adopted another checkout, where it runs: the job is bound there, at its checkpoint.
func TestExecBindsAnUntakenAdoptedJobToAFreshCheckoutAtItsCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, loc, repo := worktreeStore(t)
	older := repo.Head()
	checkpoint := repo.Commit("later", map[string]string{"b.txt": "b\n"})
	linked := func(name, rev string) string {
		dir := filepath.Join(t.TempDir(), name)
		repo.Git("worktree", "add", "-q", "--detach", dir, rev)
		resolved, err := filepath.EvalSymlinks(dir)
		require.NoError(t, err)
		return resolved
	}
	landing := linked("landing", checkpoint)
	for _, id := range []string{"w1", "w2"} {
		seed(t, s, job.Job{ID: id, State: job.StateDeclared, Checkpoint: checkpoint, Paths: job.Paths{Write: []string{"a.txt"}}})
		wt, made, err := s.ForkWorktree(ctx, id, landing, "", "")
		require.NoError(t, err)
		require.False(t, made)
		_, err = s.RecordWorktree(ctx, id, wt)
		require.NoError(t, err)
	}
	at := func(dir string) *Store {
		return NewStore(Location{StateBase: loc.StateBase, CacheDir: loc.CacheDir, Root: dir})
	}

	stale := linked("stale", older)
	_, err := at(stale).Exec(ctx, "w1")
	require.ErrorIs(t, err, ErrHeldElsewhere)
	assert.ErrorContains(t, err, "once this checkout is at its checkpoint "+checkpoint)

	fresh := linked("fresh", checkpoint)
	exe, _ := forkersBinary(t, types.MagusBuild{Version: "v0.5.0", Commit: checkpoint})
	taken, err := at(fresh).Exec(ctx, "w1", Placing(Placement{Exe: exe}))
	require.NoError(t, err)
	assert.Equal(t, fresh, taken.CheckoutRoot)
	digest, err := BinaryDigest(exe)
	require.NoError(t, err)
	source, err := filepath.EvalSymlinks(repo.Root())
	require.NoError(t, err)
	require.NotNil(t, taken.Worktree)
	got := *taken.Worktree
	got.Created = 0
	// Made is false: the host made it, so magus never removes it. Binary and
	// BinaryDigest are the magus built at the checkpoint, placed and pinned.
	assert.Equal(t, job.Worktree{Root: fresh, Source: source, Base: checkpoint, Binary: filepath.Join(fresh, "magus"), BinaryDigest: digest}, got)

	_, err = at(landing).Exec(ctx, "w2")
	require.NoError(t, err)
	_, err = at(fresh).Exec(ctx, "w2")
	require.ErrorIs(t, err, ErrHeldElsewhere, "a job somebody took stays where it was taken")
}

func TestEndWorktreesRemovesACleanCheckoutOnceItsJobEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _, _ := worktreeStore(t)
	row := forkInto(t, s, "w1", "")

	changed, err := s.EndWorktrees(ctx)
	require.NoError(t, err)
	assert.Empty(t, changed, "a live job keeps its checkout")
	assert.DirExists(t, row.Worktree.Root)

	_, err = Exit(ctx, s, "w1", nil, nil)
	require.NoError(t, err)
	changed, err = s.EndWorktrees(ctx)
	require.NoError(t, err)
	require.Len(t, changed, 1)
	assert.NotZero(t, changed[0].Worktree.Removed)
	assert.Empty(t, changed[0].Worktree.Kept)
	assert.NoDirExists(t, row.Worktree.Root)

	changed, err = s.EndWorktrees(ctx)
	require.NoError(t, err)
	assert.Empty(t, changed, "a removed checkout is not removed twice")
}

// The holder exits from inside its checkout, which stays and says how it goes; the next call
// from elsewhere removes it.
func TestEndWorktreesKeepsTheCheckoutTheCallRunsInAndSaysSo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, loc, _ := worktreeStore(t)
	row := forkInto(t, s, "w1", "")
	inside := NewStore(Location{StateBase: loc.StateBase, CacheDir: loc.CacheDir, Root: row.Worktree.Root})
	_, err := Exit(ctx, inside, "w1", nil, nil)
	require.NoError(t, err)

	changed, err := inside.EndWorktrees(ctx)
	require.NoError(t, err)
	require.Len(t, changed, 1)
	assert.Contains(t, changed[0].Worktree.Kept, "this call runs in it; `magus job reap w1` from another checkout removes it")
	assert.DirExists(t, row.Worktree.Root)

	changed, err = s.EndWorktrees(ctx)
	require.NoError(t, err)
	require.Len(t, changed, 1)
	assert.NotZero(t, changed[0].Worktree.Removed)
	assert.NoDirExists(t, row.Worktree.Root)
}

func TestEndWorktreesKeepsACheckoutHoldingWorkAndSaysWhy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _, repo := worktreeStore(t)
	dirty := forkInto(t, s, "dirty", "")
	require.NoError(t, os.WriteFile(filepath.Join(dirty.Worktree.Root, "b.txt"), []byte("b\n"), 0o644))
	stranded := forkInto(t, s, "stranded", "")
	repo.Git("-C", stranded.Worktree.Root, "switch", "-q", "--detach")
	repo.Git("-C", stranded.Worktree.Root, "commit", "-q", "--allow-empty", "-m", "local")
	for _, id := range []string{"dirty", "stranded"} {
		_, err := Exit(ctx, s, id, nil, nil)
		require.NoError(t, err)
	}

	changed, err := s.EndWorktrees(ctx)
	require.NoError(t, err)
	require.Len(t, changed, 2)
	kept := map[string]job.Worktree{}
	for _, row := range changed {
		kept[row.ID] = *row.Worktree
	}
	assert.Contains(t, kept["dirty"].Kept, "b.txt")
	assert.Contains(t, kept["stranded"].Kept, "on no branch, bookmark, remote or its base")
	for id, wt := range kept {
		assert.Zero(t, wt.Removed, id)
		assert.DirExists(t, wt.Root, id)
	}

	changed, err = s.EndWorktrees(ctx)
	require.NoError(t, err)
	assert.Empty(t, changed, "a reason that has not changed is not recorded again")
}

func TestEndWorktreesKeepsACheckoutAMagusRunHoldsAndNamesTheHolder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _, _ := worktreeStore(t)
	row := forkInto(t, s, "w1", "")
	_, err := Exit(ctx, s, "w1", nil, nil)
	require.NoError(t, err)
	abs, err := filepath.Abs(row.Worktree.Root)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	locks := filepath.Join(row.Worktree.Root, ".magus", "locks", hex.EncodeToString(sum[:8]))
	require.NoError(t, os.MkdirAll(locks, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(locks, "lock.owner"), []byte("pid\t4242\ncommand\tmagus run test .\n"), 0o644))
	var changed []job.Job
	require.NoError(t, file.WithLock(ctx, filepath.Join(locks, "lock"), 0, func() error {
		changed, err = s.EndWorktrees(ctx)
		return err
	}))
	require.Len(t, changed, 1)
	assert.Contains(t, changed[0].Worktree.Kept, "a magus run, pid 4242 (magus run test .), holds a lock in it")
	assert.Zero(t, changed[0].Worktree.Removed)
	assert.DirExists(t, row.Worktree.Root)

	require.NoError(t, os.RemoveAll(filepath.Join(row.Worktree.Root, ".magus")))
	changed, err = s.EndWorktrees(ctx)
	require.NoError(t, err)
	require.Len(t, changed, 1)
	assert.NotZero(t, changed[0].Worktree.Removed, "it goes once the run ends")
	assert.NoDirExists(t, row.Worktree.Root)
}

func TestDeleteEndsTheCheckoutTheRowOwns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _, _ := worktreeStore(t)
	clean := forkInto(t, s, "clean", "")
	dirty := forkInto(t, s, "dirty", "")
	require.NoError(t, os.WriteFile(filepath.Join(dirty.Worktree.Root, "b.txt"), []byte("b\n"), 0o644))

	_, err := s.Delete(ctx, "dirty", false)
	require.ErrorContains(t, err, "b.txt", "a checkout holding work stays, and so does its row")
	assert.DirExists(t, dirty.Worktree.Root)

	dropped, err := s.Delete(ctx, "clean", false)
	require.NoError(t, err)
	assert.NoDirExists(t, clean.Worktree.Root, "a clean checkout goes with its row")
	assert.NotZero(t, dropped.Worktree.Removed)

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "dirty", rows[0].ID)
}

// BuildInputsSuite judges changed paths against a fake spell's scopes, in a
// checkout whose ./magus links lib, beside an unlinked package and docs.
type BuildInputsSuite struct {
	suite.Suite
	repo  *testkit.Repo
	built string
}

func TestBuildInputsSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(BuildInputsSuite))
}

func (s *BuildInputsSuite) SetupTest() {
	s.repo = linkingRepository(s.T())
	s.built = s.repo.Head()
}

func linkingRepository(t *testing.T) *testkit.Repo {
	t.Helper()
	return testkit.NewRepository(t, map[string]string{
		"go.mod":            "module example.com/m\n",
		"cmd/magus/main.go": "package main\n",
		"lib/lib.go":        "package lib\n",
		"lib/lib_test.go":   "package lib\n",
		"unlinked/u.go":     "package unlinked\n",
		"docs/a.md":         "a\n",
	})
}

// libScopes prints scopes the way the go spell does. One is absolute, one
// excludes, and one lies outside the root.
const libScopes = `printf '%s\n' "$PWD/cmd/magus/*.go" 'lib/*.go' '!lib/*_test.go' go.mod /elsewhere/x/*.go`

// relinking is a root project whose go-build relinks ./magus, bound to one
// spell per script, each its mgs_getScopes. The package is the script's $1.
func relinking(scripts ...string) []*types.Project {
	p := &types.Project{Path: ".", TargetPolicies: map[string]types.Target{"go-build": {Relinks: "./magus"}}}
	for i, script := range scripts {
		cmd := &spell.Command{Bin: "sh", Args: []string{"-c", script, "scopes"}}
		p.ResolvedSpells = append(p.ResolvedSpells, spell.New(fmt.Sprintf("fake%d", i), spell.WithScopes(cmd)))
	}
	return []*types.Project{p}
}

func (s *BuildInputsSuite) changed(projects []*types.Project, files map[string]string) ([]string, error) {
	later := s.repo.Commit("later", files)
	return s.since(projects, later)
}

func (s *BuildInputsSuite) since(projects []*types.Project, to string) ([]string, error) {
	drv, why := resolveDriver(s.T().Context(), s.repo.Root())
	s.Require().NotNil(drv, why)
	return ChangedBuildInputs(s.T().Context(), drv, s.repo.Root(), projects, s.built, to)
}

func (s *BuildInputsSuite) TestALinkedSourceIsAnInput() {
	inputs, err := s.changed(relinking(libScopes), map[string]string{"lib/lib.go": "package lib\n\nvar _ = 1\n"})
	s.Require().NoError(err)
	s.Equal([]string{"lib/lib.go"}, inputs)
}

func (s *BuildInputsSuite) TestAnAbsoluteScopeUnderTheRootMatches() {
	inputs, err := s.changed(relinking(libScopes), map[string]string{"cmd/magus/main.go": "package main\n\nvar _ = 1\n"})
	s.Require().NoError(err)
	s.Equal([]string{"cmd/magus/main.go"}, inputs)
}

func (s *BuildInputsSuite) TestAnExcludedTestIsNotAnInput() {
	inputs, err := s.changed(relinking(libScopes), map[string]string{"lib/lib_test.go": "package lib\n\nvar _ = 1\n"})
	s.Require().NoError(err)
	s.Empty(inputs)
}

func (s *BuildInputsSuite) TestAnUnlinkedPackageAndDocsAreNotInputs() {
	inputs, err := s.changed(relinking(libScopes), map[string]string{"unlinked/u.go": "package unlinked\n\nvar _ = 1\n", "docs/a.md": "b\n"})
	s.Require().NoError(err)
	s.Empty(inputs)
}

func (s *BuildInputsSuite) TestADeletedLinkedSourceIsAnInput() {
	s.repo.Git("rm", "-q", "lib/lib.go")
	s.repo.Git("commit", "-q", "-m", "drop lib.go")
	inputs, err := s.since(relinking(libScopes), s.repo.Head())
	s.Require().NoError(err)
	s.Equal([]string{"lib/lib.go"}, inputs)
}

func (s *BuildInputsSuite) TestEverySpellsScopesCount() {
	inputs, err := s.changed(relinking(`printf 'lib/*.go\n'`, `printf 'docs/*.md\n'`), map[string]string{"lib/lib.go": "package lib\n\nvar _ = 1\n", "docs/a.md": "b\n"})
	s.Require().NoError(err)
	s.Equal([]string{"docs/a.md", "lib/lib.go"}, inputs)
}

func (s *BuildInputsSuite) TestEqualCommitsRunNothing() {
	inputs, err := s.since(nil, s.built)
	s.Require().NoError(err)
	s.Empty(inputs)
}

func (s *BuildInputsSuite) TestTheCommandRunsWithThePackageAppended() {
	scopes, err := relinkScopes(s.T().Context(), relinking(`printf '%s\n' "$1"`), s.repo.Root())
	s.Require().NoError(err)
	s.Equal([]string{"cmd/magus"}, scopes)
}

func (s *BuildInputsSuite) TestAGlobOutsideTheRootDropsOut() {
	scopes, err := relinkScopes(s.T().Context(), relinking(libScopes), s.repo.Root())
	s.Require().NoError(err)
	s.Equal([]string{"!lib/*_test.go", "cmd/magus/*.go", "go.mod", "lib/*.go"}, scopes)
}

func (s *BuildInputsSuite) TestNoRelinkingTargetLeavesTheInputsUnknown() {
	_, err := relinkScopes(s.T().Context(), []*types.Project{{Path: "."}}, s.repo.Root())
	s.ErrorContains(err, fmt.Sprintf("no target in %s relinks ./magus, so the build inputs of ./magus are unknown", s.repo.Root()))
}

func (s *BuildInputsSuite) TestNoSpellDeclaringScopesLeavesTheInputsUnknown() {
	projects := relinking()
	projects[0].ResolvedSpells = []*spell.Spell{spell.New("plain")}
	_, err := relinkScopes(s.T().Context(), projects, s.repo.Root())
	s.ErrorContains(err, "no spell bound to project ., which relinks ./magus, declares mgs_getScopes")
}

func (s *BuildInputsSuite) TestAFailingCommandSaysWhatItPrinted() {
	_, err := s.changed(relinking(`echo broken >&2; exit 3`), map[string]string{"lib/lib.go": "package lib\n\nvar _ = 1\n"})
	s.ErrorContains(err, `the fake0 spell's mgs_getScopes, `)
	s.ErrorContains(err, `, says "broken"`)
}

func (s *BuildInputsSuite) TestAMalformedGlobIsAnError() {
	_, err := relinkScopes(s.T().Context(), relinking(`printf 'lib/[x\n'`), s.repo.Root())
	s.ErrorContains(err, `the fake0 spell's mgs_getScopes printed "lib/[x", which is not a glob`)
}

// LandingBootstrapSuite: a fork with no checkout of its own lands in the
// forking checkout. A ./magus built before the checkpoint's build inputs
// names the bootstrap.
type LandingBootstrapSuite struct {
	suite.Suite
	repo  *testkit.Repo
	built string
	store *Store
	local string
}

func TestLandingBootstrapSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(LandingBootstrapSuite))
}

func (s *LandingBootstrapSuite) SetupTest() {
	s.repo = linkingRepository(s.T())
	s.built = s.repo.Head()
	root := s.repo.Root()
	s.store = NewStore(Location{StateBase: s.T().TempDir(), CacheDir: s.T().TempDir(), Root: root}).
		InWorkspace(Workspace{Projects: relinking(libScopes)})
	s.local = filepath.Join(root, "magus")
	s.Require().NoError(os.WriteFile(s.local, []byte("build 1\n"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(root, "magus.yaml"), []byte(hookConfig), 0o644))
}

// builtAtBase is a context whose magus was built at the suite's first commit.
func (s *LandingBootstrapSuite) builtAtBase() context.Context {
	return types.WithMagusBuild(s.T().Context(), types.MagusBuild{Version: "v0.5.0-1-gabc", Commit: s.built})
}

func (s *LandingBootstrapSuite) TestACheckpointPastALinkedPackageNamesTheBootstrap() {
	linked := s.repo.Commit("linked", map[string]string{"lib/lib.go": "package lib\n\nvar _ = 1\n"})
	got, err := s.store.LandingBootstrap(s.builtAtBase(), s.local, linked)
	s.Require().NoError(err)
	s.Equal(CheckoutBootstrap(testHook, s.repo.Root()), got)
}

func (s *LandingBootstrapSuite) TestACheckpointPastADocsEditNamesNothing() {
	docs := s.repo.Commit("docs", map[string]string{"docs/a.md": "b\n"})
	got, err := s.store.LandingBootstrap(s.builtAtBase(), s.local, docs)
	s.Require().NoError(err)
	s.Empty(got)
}

func (s *LandingBootstrapSuite) TestTheCommitItWasBuiltAtNamesNothing() {
	got, err := s.store.LandingBootstrap(s.builtAtBase(), s.local, s.built)
	s.Require().NoError(err)
	s.Empty(got)
}

func (s *LandingBootstrapSuite) TestAMagusOnPathNamesNothing() {
	linked := s.repo.Commit("linked", map[string]string{"lib/lib.go": "package lib\n\nvar _ = 1\n"})
	got, err := s.store.LandingBootstrap(s.builtAtBase(), filepath.Join(s.T().TempDir(), "magus"), linked)
	s.Require().NoError(err)
	s.Empty(got)
}

func (s *LandingBootstrapSuite) TestABuildWithNoCommitIsAnError() {
	unknown := types.WithMagusBuild(s.T().Context(), types.MagusBuild{Version: "dev", Commit: "unknown"})
	_, err := s.store.LandingBootstrap(unknown, s.local, s.built)
	s.ErrorContains(err, "records no commit it was built from")
}

func (s *LandingBootstrapSuite) TestAStoreWithNoWorkspaceSaysTheInputsAreUnknown() {
	bare := NewStore(Location{StateBase: s.T().TempDir(), CacheDir: s.T().TempDir(), Root: s.repo.Root()})
	linked := s.repo.Commit("linked", map[string]string{"lib/lib.go": "package lib\n\nvar _ = 1\n"})
	_, err := bare.LandingBootstrap(s.builtAtBase(), s.local, linked)
	s.ErrorContains(err, "the build inputs of ./magus are unknown, since this door opened the job store without a workspace")
}

// testHook is the checkout.bootstrap hookConfig declares.
const (
	testHook   = "hack/dev/bootstrap-checkout.buzz"
	hookConfig = "checkout:\n  bootstrap: " + testHook + "\n"
)

type CheckoutHookSuite struct {
	suite.Suite
	root string
}

func TestCheckoutHookSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(CheckoutHookSuite))
}

func (s *CheckoutHookSuite) SetupTest() {
	s.root = s.T().TempDir()
}

func (s *CheckoutHookSuite) writeConfig(body string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus.yaml"), []byte(body), 0o644))
}

func (s *CheckoutHookSuite) TestTheDeclaredHookIsRead() {
	s.writeConfig(hookConfig)
	hook, err := CheckoutHook(s.root)
	s.Require().NoError(err)
	s.Equal(testHook, hook)
}

func (s *CheckoutHookSuite) TestAWorkspaceDeclaringNoneHasNone() {
	hook, err := CheckoutHook(s.root)
	s.Require().NoError(err)
	s.Empty(hook)
}

func (s *CheckoutHookSuite) TestAHookOutsideTheWorkspaceIsAnError() {
	s.writeConfig("checkout:\n  bootstrap: ../elsewhere.buzz\n")
	_, err := CheckoutHook(s.root)
	s.Require().EqualError(err, fmt.Sprintf("jobs: checkout.bootstrap %q in %s leaves the workspace", "../elsewhere.buzz", s.root))
}

func (s *CheckoutHookSuite) TestTheCommandNamesTheHook() {
	s.Equal("./magus buzz "+testHook+" -- -C /w", CheckoutBootstrap(testHook, "/w"))
}

func (s *CheckoutHookSuite) TestNoHookSaysNoneIsDeclared() {
	s.Equal("no checkout.bootstrap declared", CheckoutBootstrap("", "/w"))
}

func (s *CheckoutHookSuite) TestACallMatchesTheHookByItsPathSuffix() {
	s.True(RunsCheckoutHook(filepath.Join(s.root, testHook), testHook))
}

func (s *CheckoutHookSuite) TestNoHookMatchesNoCall() {
	s.False(RunsCheckoutHook(testHook, ""))
}

func (s *CheckoutHookSuite) TestAHookDeclaredButMissingBuildsNothing() {
	s.writeConfig(hookConfig)
	s.False(BuildsItsOwnMagus(s.root))
}

type magusCall struct {
	dir  string
	args string
}

type ReviewCheckoutSuite struct {
	suite.Suite
	repo  *testkit.Repo
	r     ReviewCheckout
	calls []magusCall
	fail  string
}

func TestReviewCheckoutSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ReviewCheckoutSuite))
}

func (s *ReviewCheckoutSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"})
	s.calls, s.fail = nil, ""
	drv, why := resolveDriver(s.T().Context(), s.repo.Root())
	s.Require().NotNil(drv, why)
	s.r = ReviewCheckout{
		Root:   s.repo.Root(),
		Base:   s.T().TempDir(),
		Driver: drv,
		Installs: func(context.Context, string) ([]string, error) {
			return []string{".", "console"}, nil
		},
		Magus: func(_ context.Context, dir string, args ...string) error {
			joined := strings.Join(args, " ")
			s.calls = append(s.calls, magusCall{dir: dir, args: joined})
			if joined == s.fail {
				return errors.New("exit status 1")
			}
			return nil
		},
	}
}

func (s *ReviewCheckoutSuite) declareHook() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.repo.Root(), "magus.yaml"), []byte(hookConfig), 0o644))
}

func (s *ReviewCheckoutSuite) dir(rev string) string {
	return filepath.Join(s.r.Base, "checkout-"+rev[:12])
}

func (s *ReviewCheckoutSuite) TestTheRevisionIsCheckedOutUnderTheBase() {
	head := s.repo.Head()
	rec, err := s.r.Checkout(s.T().Context(), head, "", true)
	s.Require().NoError(err)
	s.Equal(ReviewCheckoutRecord{
		Path:      s.dir(head),
		Revision:  head,
		VCS:       "git",
		Bootstrap: ReviewBootstrap{Install: []string{}, HookNote: skippedBootstrap},
		Remove:    "magus vcs checkout --remove " + s.dir(head),
	}, rec)
	s.FileExists(filepath.Join(rec.Path, "a.txt"))
}

func (s *ReviewCheckoutSuite) TestNoBootstrapRunsNothing() {
	_, err := s.r.Checkout(s.T().Context(), s.repo.Head(), "", true)
	s.Require().NoError(err)
	s.Empty(s.calls)
}

func (s *ReviewCheckoutSuite) TestBootstrapRunsInstallsThenHarnessesThenTheHook() {
	s.declareHook()
	head := s.repo.Head()
	rec, err := s.r.Checkout(s.T().Context(), head, "", false)
	s.Require().NoError(err)
	dir := s.dir(head)
	s.Equal([]magusCall{
		{dir: dir, args: "run install ."},
		{dir: dir, args: "run install console"},
		{dir: dir, args: "agent harness install"},
		{dir: s.repo.Root(), args: fmt.Sprintf("buzz %s -- -C %s --install none", testHook, dir)},
	}, s.calls)
	s.Equal(ReviewBootstrap{Ran: true, Install: []string{".", "console"}, Harnesses: true, Hook: testHook}, rec.Bootstrap)
}

func (s *ReviewCheckoutSuite) TestNoHookDeclaredSaysSo() {
	rec, err := s.r.Checkout(s.T().Context(), s.repo.Head(), "", false)
	s.Require().NoError(err)
	s.Equal(ReviewBootstrap{Ran: true, Install: []string{".", "console"}, Harnesses: true, HookNote: "no checkout.bootstrap declared"}, rec.Bootstrap)
}

func (s *ReviewCheckoutSuite) TestAFailedStepKeepsTheCheckoutAndNamesItsRemoval() {
	s.fail = "agent harness install"
	head := s.repo.Head()
	rec, err := s.r.Checkout(s.T().Context(), head, "", false)
	dir := s.dir(head)
	s.Require().EqualError(err, fmt.Sprintf("vcs checkout: readying %s failed, so it stays, and `magus vcs checkout --remove %s` removes it: magus agent harness install: exit status 1", dir, dir))
	s.Equal(dir, rec.Path)
	s.DirExists(dir)
}

func (s *ReviewCheckoutSuite) TestFetchBringsInARefTheCheckoutNeeds() {
	upstream := testkit.NewRepository(s.T(), map[string]string{"pr.txt": "pr\n"})
	head := upstream.Head()
	upstream.Git("update-ref", "refs/pull/7/head", head)
	s.repo.Git("remote", "add", "origin", upstream.Root())

	rec, err := s.r.Checkout(s.T().Context(), head, "refs/pull/7/head", true)
	s.Require().NoError(err)
	s.Equal(head, rec.Revision)
	s.FileExists(filepath.Join(rec.Path, "pr.txt"))
}

func (s *ReviewCheckoutSuite) TestRemoveRemovesTheCheckout() {
	rec, err := s.r.Checkout(s.T().Context(), s.repo.Head(), "", true)
	s.Require().NoError(err)
	s.Require().NoError(s.r.Remove(s.T().Context(), rec.Path))
	s.NoDirExists(rec.Path)
}

// ReviewCheckoutRefusalSuite holds the requests ReviewCheckout refuses before
// it makes a checkout. Its tests only read the repository, so they share it and
// fail if one of them changed it.
type ReviewCheckoutRefusalSuite struct {
	suite.Suite
	root   string
	shared *testkit.SharedRepository
	r      ReviewCheckout
}

func TestReviewCheckoutRefusalSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ReviewCheckoutRefusalSuite))
}

func (s *ReviewCheckoutRefusalSuite) SetupSuite() {
	s.root = testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"}).Root()
	s.shared = testkit.ShareRepository(s.T(), s.root)
}

func (s *ReviewCheckoutRefusalSuite) SetupTest() {
	drv, why := resolveDriver(s.T().Context(), s.root)
	s.Require().NotNil(drv, why)
	s.r = ReviewCheckout{Root: s.root, Base: s.T().TempDir(), Driver: drv}
}

func (s *ReviewCheckoutRefusalSuite) TearDownTest() { s.shared.AssertUnchanged(s.T()) }

func (s *ReviewCheckoutRefusalSuite) TestARevisionThatIsNotThereIsRefused() {
	_, err := s.r.Checkout(s.T().Context(), "0123456789abcdef0123456789abcdef01234567", "", true)
	s.Require().ErrorContains(err, "vcs checkout: git cannot find 0123456789abcdef0123456789abcdef01234567")
}

func (s *ReviewCheckoutRefusalSuite) TestRemoveRefusesADirectoryOutsideTheBase() {
	elsewhere := s.T().TempDir()
	err := s.r.Remove(s.T().Context(), elsewhere)
	s.Require().EqualError(err, fmt.Sprintf("vcs checkout --remove: %s is not under %s, where magus vcs checkout makes its checkouts", elsewhere, s.r.Base))
}

func (s *ReviewCheckoutRefusalSuite) TestRemoveRefusesTheBaseItself() {
	err := s.r.Remove(s.T().Context(), s.r.Base)
	s.Require().ErrorContains(err, "is not under "+s.r.Base)
}

func TestReviewCheckoutRecordKeepsTheFieldNamesTheConsoleReads(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(ReviewCheckoutRecord{Bootstrap: ReviewBootstrap{Install: []string{}}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"","revision":"","vcs":"","bootstrap":{"ran":false,"install":[],"harnesses":false,"hook":"","hook_note":""},"remove":""}`, string(data))
}

func TestInstallTargetsListsOnlyProjectsDeclaringInstall(t *testing.T) {
	t.Parallel()
	projects := []*types.Project{
		{Path: "web", MagusfileTargets: []string{"build", "install"}},
		{Path: ".", MagusfileTargets: []string{"install"}},
		{Path: "docs", MagusfileTargets: []string{"build"}},
	}
	assert.Equal(t, []string{".", "web"}, InstallTargets(projects))
}

type ForkAgainSuite struct {
	suite.Suite
	store *Store
	repo  *testkit.Repo
	start string
}

func TestForkAgainSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ForkAgainSuite))
}

func (s *ForkAgainSuite) SetupTest() {
	s.store, _, s.repo = worktreeStore(s.T())
	s.start = s.repo.Head()
}

func (s *ForkAgainSuite) fork(checkpoint string) (job.Worktree, error) {
	wt, _, err := s.store.ForkWorktree(s.T().Context(), "w1", filepath.Join(s.T().TempDir(), "w1"), checkpoint, "")
	return wt, err
}

func (s *ForkAgainSuite) branches() string {
	return s.repo.Git("branch", "--list", "w1")
}

func (s *ForkAgainSuite) TestADiscardedForkLeavesNoBranchAndTheIdForksAgainAtANewerRev() {
	wt, err := s.fork("")
	s.Require().NoError(err)
	s.Equal("w1", s.repo.Git("-C", wt.Root, "symbolic-ref", "--short", "HEAD"))
	s.Require().NoError(s.store.DiscardWorktree(s.T().Context(), wt))
	s.NoDirExists(wt.Root)
	s.Empty(s.branches(), "the discarded checkout's branch is gone")

	s.repo.Git("commit", "-q", "--allow-empty", "-m", "newer")
	newer := s.repo.Head()
	again, err := s.fork(newer)
	s.Require().NoError(err)
	s.Equal(newer, again.Base)
}

func (s *ForkAgainSuite) TestAStrandedBranchWithNoCommitsOfItsOwnMovesToTheNewRev() {
	wt, err := s.fork("")
	s.Require().NoError(err)
	s.repo.Git("worktree", "remove", "--force", "--force", wt.Root)
	s.Require().NotEmpty(s.branches(), "a failed removal elsewhere left the branch")

	s.repo.Git("commit", "-q", "--allow-empty", "-m", "newer")
	newer := s.repo.Head()
	again, err := s.fork(newer)
	s.Require().NoError(err)
	s.Equal(newer, s.repo.Git("-C", again.Root, "rev-parse", "HEAD"))
	s.Equal("w1", s.repo.Git("-C", again.Root, "symbolic-ref", "--short", "HEAD"))
}

func (s *ForkAgainSuite) TestABranchWithItsOwnCommitIsRefusedNamingItAndStays() {
	wt, err := s.fork("")
	s.Require().NoError(err)
	s.repo.Git("-C", wt.Root, "commit", "-q", "--allow-empty", "-m", "the job's own work")
	mine := s.repo.Git("rev-parse", "w1")
	s.repo.Git("worktree", "remove", "--force", "--force", wt.Root)

	s.repo.Git("commit", "-q", "--allow-empty", "-m", "newer")
	_, err = s.fork(s.repo.Head())
	s.Require().ErrorContains(err, "branch w1")
	s.ErrorContains(err, "the job's own work")
	s.Equal(mine, s.repo.Git("rev-parse", "w1"))
}

func (s *ForkAgainSuite) TestDiscardKeepsABranchThatMovedPastTheBase() {
	wt, err := s.fork("")
	s.Require().NoError(err)
	s.repo.Git("-C", wt.Root, "commit", "-q", "--allow-empty", "-m", "the job's own work")
	s.Require().NoError(s.store.DiscardWorktree(s.T().Context(), wt))
	s.NotEmpty(s.branches())
}

// GoneCheckoutSuite pins a fork of a row whose made checkout was deleted outside magus.
type GoneCheckoutSuite struct {
	suite.Suite
	store *Store
	repo  *testkit.Repo
	row   job.Job
	mine  string
}

func TestGoneCheckoutSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(GoneCheckoutSuite))
}

func (s *GoneCheckoutSuite) SetupTest() {
	s.store, _, s.repo = worktreeStore(s.T())
	s.row = forkInto(s.T(), s.store, "w1", "")
	s.repo.Git("-C", s.row.Worktree.Root, "commit", "-q", "--allow-empty", "-m", "the job's own work")
	s.mine = s.repo.Git("rev-parse", "w1")
	s.Require().NoError(os.RemoveAll(s.row.Worktree.Root))
}

func (s *GoneCheckoutSuite) refork(dir string) job.Worktree {
	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w1", dir, "", "")
	s.Require().NoError(err)
	s.True(made)
	s.Equal(dir, wt.Root)
	s.Equal(s.mine, s.repo.Git("-C", dir, "rev-parse", "HEAD"), "the branch keeps the commit the removed checkout made")
	s.Equal("w1", s.repo.Git("-C", dir, "symbolic-ref", "--short", "HEAD"))
	s.Equal(s.mine, s.repo.Git("rev-parse", "w1"))
	return wt
}

func (s *GoneCheckoutSuite) TestTheOldPathForksAgainOnItsBranch() {
	s.refork(s.row.Worktree.Root)
	s.NotContains(s.repo.Git("worktree", "list", "--porcelain"), "prunable")
}

func (s *GoneCheckoutSuite) TestANewPathForksAgainAndTheOldOneIsNoLongerRegistered() {
	s.refork(filepath.Join(s.T().TempDir(), "w1"))
	s.NotContains(s.repo.Git("worktree", "list"), s.row.Worktree.Root)
}

// EndedOwnerSuite pins a fork of a row whose made checkout stands elsewhere.
type EndedOwnerSuite struct {
	suite.Suite
	store *Store
	repo  *testkit.Repo
	root  string
	mine  string
}

func TestEndedOwnerSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(EndedOwnerSuite))
}

func (s *EndedOwnerSuite) SetupTest() {
	s.store, _, s.repo = worktreeStore(s.T())
	s.root = forkInto(s.T(), s.store, "w1", "").Worktree.Root
	s.repo.Git("-C", s.root, "commit", "-q", "--allow-empty", "-m", "the job's own work")
	s.mine = s.repo.Git("rev-parse", "w1")
}

func (s *EndedOwnerSuite) end() {
	_, err := Exit(s.T().Context(), s.store, "w1", nil, nil)
	s.Require().NoError(err)
}

func (s *EndedOwnerSuite) TestACleanCheckoutIsRemovedAndTheBranchResumes() {
	s.end()
	dir := filepath.Join(s.T().TempDir(), "w1")

	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w1", dir, "", "")
	s.Require().NoError(err)
	s.True(made)
	s.Equal(dir, wt.Root)
	s.NoDirExists(s.root)
	s.NotContains(s.repo.Git("worktree", "list"), s.root)
	s.Equal("w1", s.repo.Git("-C", dir, "symbolic-ref", "--short", "HEAD"))
	s.Equal(s.mine, s.repo.Git("-C", dir, "rev-parse", "HEAD"))

	rows, err := s.store.List(s.T().Context(), job.IncludingEnded())
	s.Require().NoError(err)
	s.Require().Len(rows, 1)
	s.False(rows[0].Worktree.Standing(), "the removal is recorded before the caller records the new checkout")
}

func (s *EndedOwnerSuite) TestUncommittedWorkKeepsTheCheckoutAndNamesBothRoutes() {
	s.end()
	work := filepath.Join(s.root, "new.txt")
	s.Require().NoError(os.WriteFile(work, []byte("n\n"), 0o644))
	rows, err := s.store.List(s.T().Context(), job.IncludingEnded())
	s.Require().NoError(err)
	s.Require().Len(rows, 1)
	dir := filepath.Join(s.T().TempDir(), "w1")

	_, _, err = s.store.ForkWorktree(s.T().Context(), "w1", dir, "", "")
	s.Require().EqualError(err, fmt.Sprintf("jobs: w1 has ended (%s) and its checkout %s stands because "+
		"1 path(s) in it hold uncommitted work (new.txt): commit them on a branch or hand them back, and `%s` removes it: "+
		"fork it with `--checkout %s` to resume in it, or push or remove what it holds and fork again",
		rows[0].State, s.root, hint.JobReap.With("w1"), s.root))
	s.FileExists(work)
	s.NoDirExists(dir)
	s.Equal(s.mine, s.repo.Git("rev-parse", "w1"))
}

func (s *EndedOwnerSuite) TestALiveRowIsStillRefused() {
	_, _, err := s.store.ForkWorktree(s.T().Context(), "w1", filepath.Join(s.T().TempDir(), "w1"), "", "")
	s.Require().EqualError(err, fmt.Sprintf("jobs: w1 already owns the checkout %s, which its fork made and magus removes once the job ends, "+
		"so fork it with `--checkout %s` or let it end first", s.root, s.root))
	s.DirExists(s.root)
}

func (s *EndedOwnerSuite) TestTheSameDirectoryStillFollowsTheCheckpoint() {
	s.end()
	next := s.repo.Git("commit-tree", "-p", s.mine, "-m", "next", s.mine+"^{tree}")

	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w1", s.root, next, "")
	s.Require().NoError(err)
	s.False(made)
	s.Equal(next, wt.Base)
	s.Equal(next, s.repo.Git("-C", s.root, "rev-parse", "HEAD"))
}

// BinaryPinSuite pins what PinBinary records and what PinRefusal accepts.
type BinaryPinSuite struct {
	suite.Suite
	store *Store
	loc   Location
	row   job.Job
	bin   string
}

func TestBinaryPinSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(BinaryPinSuite))
}

func (s *BinaryPinSuite) SetupTest() {
	s.store, s.loc, _ = worktreeStore(s.T())
	s.row = forkInto(s.T(), s.store, "w1", "")
	s.bin = filepath.Join(s.row.Worktree.Root, binaryName)
	s.write("one")
}

func (s *BinaryPinSuite) write(body string) {
	s.Require().NoError(os.WriteFile(s.bin, []byte(body), 0o755))
}

func (s *BinaryPinSuite) refusal(bin string) string {
	return s.unpinned(bin).Why
}

// refusalHeld is refusal and whether the store reports bin's checkout unheld.
func (s *BinaryPinSuite) refusalHeld(bin string) (string, bool) {
	u := s.unpinned(bin)
	return u.Why, u.Unheld
}

func (s *BinaryPinSuite) unpinned(bin string) Unpinned {
	u, err := s.store.PinRefusal(s.T().Context(), bin)
	s.Require().NoError(err)
	return u
}

func (s *BinaryPinSuite) TestACheckoutARowWorksInIsHeldThoughNothingIsPinned() {
	u := s.unpinned(s.bin)
	s.False(u.Unheld)
	s.Contains(u.Why, "job w1 works in its checkout")
	s.Contains(u.Why, PinCommand("w1"))
	s.Require().Len(u.Holders, 1, "the hook weighs the binary against each holder's authority")
	s.Equal("w1", u.Holders[0].ID)
}

// A row reading in the checkout with no worktree there has nothing PinBinary pins.
func (s *BinaryPinSuite) TestAHolderWithNoStandingWorktreeIsNamedNoPin() {
	_, err := s.store.Update(s.T().Context(), "w1", func(cur *job.Job) { cur.State = job.StatePass })
	s.Require().NoError(err)
	_, err = s.store.Update(s.T().Context(), "scout", func(cur *job.Job) {
		*cur = job.Job{ID: "scout", State: job.StateRunning, ReadOnly: true, CheckoutRoot: s.row.Worktree.Root}
	})
	s.Require().NoError(err)
	u := s.unpinned(s.bin)
	s.Contains(u.Why, "job scout works in its checkout")
	s.NotContains(u.Why, "job pin")
	_, err = s.store.PinBinary(s.T().Context(), "scout")
	s.Require().Error(err, "the pin the refusal leaves out would fail")
}

func (s *BinaryPinSuite) TestARewrittenPinNamesNoHolders() {
	_, err := s.store.PinBinary(s.T().Context(), "w1")
	s.Require().NoError(err)
	s.write("two, longer")
	u := s.unpinned(s.bin)
	s.Contains(u.Why, "its bytes do not hash to what job w1 pins")
	s.Empty(u.Holders, "a pin the bytes moved past is vouched for by no authority")
}

func (s *BinaryPinSuite) TestACheckoutNoLiveRowWorksInIsUnheld() {
	_, err := s.store.Update(s.T().Context(), "w1", func(cur *job.Job) { cur.State = job.StatePass })
	s.Require().NoError(err)
	why, unheld := s.refusalHeld(s.bin)
	s.True(unheld)
	s.Equal("no live job row records it as its checkout's binary", why)
}

// An exited read-only row that recorded its binary with no digest holds
// nothing: its holder is done there and pinned no bytes.
func (s *BinaryPinSuite) TestAnExitedRowWithNoDigestLeavesItsCheckoutUnheld() {
	_, err := s.store.Update(s.T().Context(), "w1", func(cur *job.Job) {
		cur.State, cur.ReadOnly, cur.CheckoutRoot = job.StateExited, true, s.row.Worktree.Root
		cur.Worktree.Binary, cur.Worktree.BinaryDigest = s.bin, ""
	})
	s.Require().NoError(err)

	why, unheld := s.refusalHeld(s.bin)

	s.True(unheld, why)
	s.Equal("no live job row records it as its checkout's binary", why)
}

func (s *BinaryPinSuite) TestPinRecordsTheBinaryAndItsHash() {
	pinned, err := s.store.PinBinary(s.T().Context(), "w1")
	s.Require().NoError(err)
	want, err := BinaryDigest(s.bin)
	s.Require().NoError(err)
	s.Require().Len(pinned, 1)
	s.Equal(s.bin, pinned[0].Worktree.Binary)
	s.Equal(want, pinned[0].Worktree.BinaryDigest)
	s.Empty(s.refusal(s.bin))
}

func (s *BinaryPinSuite) TestABinaryRecordedWithNoHashIsRefused() {
	wt := *s.row.Worktree
	wt.Binary = s.bin
	_, err := s.store.RecordWorktree(s.T().Context(), "w1", wt)
	s.Require().NoError(err)
	s.Contains(s.refusal(s.bin), "its bytes do not hash to what job w1 pins")
}

func (s *BinaryPinSuite) TestABinaryRewrittenAfterItsPinIsRefused() {
	_, err := s.store.PinBinary(s.T().Context(), "w1")
	s.Require().NoError(err)
	path, err := s.store.Path()
	s.Require().NoError(err)
	row := storedRow(s.T(), path, "w1")
	status := row["status"].(map[string]any)
	run := map[string]any{"found": true, "future": true}
	status["attempt"] = run
	status["postcondition_attempts"] = []any{map[string]any{"attempt": run}}
	line, err := json.Marshal(row)
	s.Require().NoError(err)
	plantRaw(s.T(), s.store, fmt.Sprintf("%s\n%s", headerLine(""), line))

	s.Empty(s.refusal(s.bin))
	s.write("two, longer")
	s.Contains(s.refusal(s.bin), "its bytes do not hash to what job w1 pins")
	_, err = s.store.List(s.T().Context())
	s.Require().ErrorContains(err, "status.attempt.future")
	s.ErrorContains(err, "status.postcondition_attempts[0].attempt.future")
}

func (s *BinaryPinSuite) TestUnreadableOwnershipNeverReportsAnUnheldCheckout() {
	for _, row := range []string{
		recordLine("w1", "Running", "Running", "", `,"authority":123`),
		recordLine("w1", "Running", "Running", "", `,"worktree":{"future":true}`),
		recordLine("w1", "Running", "Future", "", ""),
		recordLine("", "Running", "Running", "", ""),
	} {
		plantRaw(s.T(), s.store, fmt.Sprintf("%s\n%s", headerLine(""), row))
		u, err := s.store.PinRefusal(s.T().Context(), s.bin)
		s.Error(err, row)
		s.False(u.Unheld)
	}
}

func (s *BinaryPinSuite) TestABinaryNoRowRecordsIsRefused() {
	s.Equal("no live job row records it as its checkout's binary", s.refusal(filepath.Join(s.T().TempDir(), binaryName)))
}

func (s *BinaryPinSuite) TestTheCacheAnswersWhileTheFileKeepsItsIdentity() {
	_, err := s.store.PinBinary(s.T().Context(), "w1")
	s.Require().NoError(err)
	s.Empty(s.refusal(s.bin))
	info, err := os.Stat(s.bin)
	s.Require().NoError(err)
	// ADR 0045 section 1 accepts this forgery.
	s.write("owt")
	s.Require().NoError(os.Chtimes(s.bin, info.ModTime(), info.ModTime()))
	s.Empty(s.refusal(s.bin))
}

func (s *BinaryPinSuite) TestABoundWorkerPinsNothing() {
	worker := NewStore(Location{StateBase: s.loc.StateBase, CacheDir: s.loc.CacheDir, Root: s.loc.Root, Actor: &job.Actor{Lease: "w1"}})
	_, err := worker.PinBinary(s.T().Context(), "w1")
	var refused *job.RefusedError
	s.Require().ErrorAs(err, &refused)
	s.Contains(refused.Verdict.Reason, "a worker that pinned its own build would pick its judge")
}

// A rewritten binary changes its size, so the cache rehashes it rather than serve the
// old digest.
func (s *BinaryPinSuite) TestTheCachedBinaryDigestFollowsARewrite() {
	first, err := s.store.CachedBinaryDigest(s.bin)
	s.Require().NoError(err)
	s.write("rewritten")
	second, err := s.store.CachedBinaryDigest(s.bin)
	s.Require().NoError(err)
	want, err := BinaryDigest(s.bin)
	s.Require().NoError(err)
	s.NotEqual(first, second)
	s.Equal(want, second)
}

func (s *BinaryPinSuite) TestTheCacheCompactsToOneEntryPerPath() {
	cache, err := digestCache(filepath.Join(s.T().TempDir(), digestCacheName))
	s.Require().NoError(err)
	for i := range 2 + lines.CompactSlack {
		s.Require().NoError(cache.Update(s.T().Context(), func([]binaryDigest) []binaryDigest {
			return []binaryDigest{{Path: "/a", Size: int64(i), Digest: "sha256:old"}}
		}))
	}
	s.Require().NoError(cache.Update(s.T().Context(), func([]binaryDigest) []binaryDigest {
		return []binaryDigest{{Path: "/a", Digest: "sha256:new"}}
	}))
	got, err := cache.Load()
	s.Require().NoError(err)
	s.Equal([]binaryDigest{{Path: "/a", Digest: "sha256:new"}}, got)
	read, err := lines.Read(cache.Path())
	s.Require().NoError(err)
	s.Len(read.Lines, 1)
}

// dirWith is a temp root holding the named directories.
func dirWith(t *testing.T, names ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, n := range names {
		require.NoError(t, os.MkdirAll(filepath.Join(root, n), 0o755))
	}
	return root
}

// AdoptedAuthoritySuite pins which authority a row records once a checkout is
// recorded on it: an adopted one may stand off its forker's commit.
type AdoptedAuthoritySuite struct {
	suite.Suite
	loc     Location
	store   *Store
	adopted job.Worktree
	forker  string
}

func TestAdoptedAuthoritySuite(t *testing.T) { suite.Run(t, new(AdoptedAuthoritySuite)) }

func (s *AdoptedAuthoritySuite) SetupTest() {
	repo := execRepository(s.T())
	rules, err := builtin.AdvanceRules()
	s.Require().NoError(err)
	s.loc = Location{StateBase: s.T().TempDir(), CacheDir: s.T().TempDir(), Root: repo.Root(), Actor: &job.Actor{}, Authorizer: rules}
	s.store = NewStore(s.loc)
	s.forker = repo.Head()
	dir := filepath.Join(s.T().TempDir(), "land")
	repo.Git("worktree", "add", "-q", "-b", "land", dir)
	repo.Git("-C", dir, "commit", "-q", "--allow-empty", "-m", "landed")
	var made bool
	s.adopted, made, err = s.store.ForkWorktree(s.T().Context(), "child", dir, "", "")
	s.Require().NoError(err)
	s.Require().False(made)
	s.Require().NotEqual(s.forker, s.adopted.Base)
	s.Require().Equal(s.forker, seed(s.T(), s.store, job.Job{ID: "child", State: job.StateDeclared}).Authority)
}

func (s *AdoptedAuthoritySuite) TestAnAdoptedCheckoutsHeadBecomesTheAuthority() {
	row, err := s.store.RecordWorktree(s.T().Context(), "child", s.adopted)
	s.Require().NoError(err)
	s.Equal(s.adopted.Base, row.Authority)
	s.Equal(s.adopted.Root, row.Worktree.Root)
}

func (s *AdoptedAuthoritySuite) TestAMadeCheckoutKeepsTheForkersAuthority() {
	wt := s.adopted
	wt.Made = true
	row, err := s.store.RecordWorktree(s.T().Context(), "child", wt)
	s.Require().NoError(err)
	s.Equal(s.forker, row.Authority)
}

func (s *AdoptedAuthoritySuite) TestAWorkersForkKeepsItsAuthority() {
	loc := s.loc
	loc.Actor = &job.Actor{Lease: "child"}
	row, err := NewStore(loc).RecordWorktree(s.T().Context(), "child", s.adopted)
	s.Require().NoError(err)
	s.Equal(s.forker, row.Authority)
	s.Equal(s.adopted.Root, row.Worktree.Root)
}

// heldWork is a repository and a linked checkout of it. The checkout holds a committed
// head and an uncommitted file, as a job leaves it when its row ends.
type heldWork struct {
	repo, checkout *testkit.Repo
	base, head     string
}

func newHeldWork(t *testing.T) heldWork {
	t.Helper()
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	base := repo.Head()
	checkout := repo.AddWorktree("work")
	head := checkout.Commit("job work", map[string]string{"b.txt": "b\n"})
	require.NoError(t, os.WriteFile(filepath.Join(checkout.Root(), "c.txt"), []byte("uncommitted\n"), 0o644))
	return heldWork{repo: repo, checkout: checkout, base: base, head: head}
}

// row is a running job id its holder took in the checkout.
func (w heldWork) row(id string) job.Job {
	return job.Job{ID: id, State: job.StateRunning, Registered: 1, Updated: 1, Checkpoint: w.base, CheckoutRoot: w.checkout.Root()}
}

// requireKept fails unless the pin of id holds the head and the uncommitted file.
func (w heldWork) requireKept(t *testing.T, id string) {
	t.Helper()
	pin := w.repo.Git("rev-parse", "--verify", "refs/"+pinName(id))
	w.repo.Git("merge-base", "--is-ancestor", w.head, pin)
	assert.Equal(t, "uncommitted", w.repo.Git("show", pin+":c.txt"))
}

// requireUnpinned fails if anything pinned id.
func (w heldWork) requireUnpinned(t *testing.T, id string) {
	t.Helper()
	assert.Empty(t, w.repo.Git("for-each-ref", "refs/"+pinName(id)))
}

// RemoveWorktreePinSuite proves removing a job's checkout first pins its work.
type RemoveWorktreePinSuite struct {
	suite.Suite
	work heldWork
}

func TestRemoveWorktreePinSuite(t *testing.T) {
	suite.Run(t, new(RemoveWorktreePinSuite))
}

func (s *RemoveWorktreePinSuite) SetupTest() {
	s.work = newHeldWork(s.T())
}

func (s *RemoveWorktreePinSuite) worktree() job.Worktree {
	return job.Worktree{Root: s.work.checkout.Root(), Source: s.work.repo.Root(), Base: s.work.base, Made: true}
}

func (s *RemoveWorktreePinSuite) TestACheckoutKeptForItsUncommittedWorkIsPinnedFirst() {
	kept := removeWorktree(s.T().Context(), "w", s.worktree(), nil)
	s.Contains(kept, "uncommitted work")
	s.work.requireKept(s.T(), "w")
}

func (s *RemoveWorktreePinSuite) TestARemovedCheckoutLeavesItsHeadPinned() {
	s.Require().NoError(os.Remove(filepath.Join(s.work.checkout.Root(), "c.txt")))
	s.Empty(removeWorktree(s.T().Context(), "w", s.worktree(), nil))
	s.NoDirExists(s.work.checkout.Root())
	s.work.repo.Git("branch", "-D", "work")
	pin := s.work.repo.Git("rev-parse", "--verify", "refs/"+pinName("w"))
	s.Equal(s.work.head, pin, "the head is pinned with its branch gone")
}

func (s *RemoveWorktreePinSuite) TestACheckoutWhoseWorkCannotBePinnedStays() {
	broken := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(broken, ".git"), fmt.Appendf(nil, "gitdir: %s\n", filepath.Join(broken, "missing")), 0o644))
	wt := job.Worktree{Root: broken, Source: s.work.repo.Root(), Base: s.work.base, Made: true}
	s.Contains(removeWorktree(s.T().Context(), "w", wt, nil), "cannot be pinned")
	s.DirExists(broken)
}
