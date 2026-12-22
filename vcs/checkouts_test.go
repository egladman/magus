package vcs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

type DiscardCheckoutSuite struct {
	suite.Suite
	root string
	dir  string
	base string
}

func TestDiscardCheckoutSuite(t *testing.T) {
	suite.Run(t, new(DiscardCheckoutSuite))
}

func (s *DiscardCheckoutSuite) SetupTest() {
	s.root = testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"}).Root()
	s.base = gitTestOutput(s.T(), s.root, "rev-parse", "HEAD")
	s.dir = filepath.Join(s.T().TempDir(), "co")
}

func (s *DiscardCheckoutSuite) TestAnUnreadableHeadIsReturnedAfterTheCheckoutIsRemoved() {
	s.Require().NoError(gitVCS{}.CreateCheckout(s.T().Context(), s.root, s.dir, s.base, "job-a"))
	s.Require().NoError(os.Remove(filepath.Join(s.dir, ".git")))

	err := gitVCS{}.DiscardCheckout(s.T().Context(), s.root, s.dir, s.base)
	s.Require().ErrorContains(err, "its branch may remain")
	s.NoDirExists(s.dir)
}

func (s *DiscardCheckoutSuite) TestADetachedCheckoutIsRemovedWithoutError() {
	s.Require().NoError(gitVCS{}.CreateCheckout(s.T().Context(), s.root, s.dir, s.base, ""))
	s.Require().NoError(gitVCS{}.DiscardCheckout(s.T().Context(), s.root, s.dir, s.base))
	s.NoDirExists(s.dir)
}

// unmergedCommit makes a commit on top of the base that no branch, tag or remote reaches.
func (s *DiscardCheckoutSuite) unmergedCommit() string {
	tree := gitTestOutput(s.T(), s.root, "rev-parse", s.base+"^{tree}")
	return gitTestOutput(s.T(), s.root, "commit-tree", tree, "-p", s.base, "-m", "unmerged")
}

func (s *DiscardCheckoutSuite) TestABranchHoldingACommitNoOtherRefReachesStays() {
	unmerged := s.unmergedCommit()
	s.Require().NoError(gitVCS{}.CreateCheckout(s.T().Context(), s.root, s.dir, unmerged, "job-a"))

	s.Require().NoError(gitVCS{}.DiscardCheckout(s.T().Context(), s.root, s.dir, unmerged))

	s.NoDirExists(s.dir)
	s.Equal(unmerged, gitTestOutput(s.T(), s.root, "rev-parse", "refs/heads/job-a"))
}

func (s *DiscardCheckoutSuite) TestABranchCutAtABaseAnotherRefReachesIsDeleted() {
	s.Require().NoError(gitVCS{}.CreateCheckout(s.T().Context(), s.root, s.dir, s.base, "job-a"))

	s.Require().NoError(gitVCS{}.DiscardCheckout(s.T().Context(), s.root, s.dir, s.base))

	s.NoDirExists(s.dir)
	tip, err := branchTip(s.T().Context(), s.root, "job-a")
	s.Require().NoError(err)
	s.Empty(tip)
}

// headRev names the commit init made, in each backend's own spelling: jj's init leaves an
// empty working-copy commit on top of it.
var headRev = map[string]string{"git": "HEAD", "hg": ".", "sl": ".", "jj": "@-"}

// commitIn records a new file in the checkout at dir on no branch or bookmark. jj needs no
// command: its working copy is the commit.
func commitIn(t *testing.T, b parityBackend, dir string) {
	t.Helper()
	writeRepositoryFile(t, dir, "b.txt", "two\n")
	switch b.name {
	case "git":
		vcsTestRun(t, dir, "git", "add", "b.txt")
		vcsTestRun(t, dir, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "b")
	case "hg":
		vcsTestRun(t, dir, "hg", "add", "b.txt")
		vcsTestRun(t, dir, "hg", "commit", "-m", "b", "-u", "test")
	}
}

func TestCheckoutLifecycleOnEveryBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		ctx := t.Context()
		root := t.TempDir()
		b.init(t, root, map[string]string{"a.txt": "one\n"})
		base, err := b.drv.FindCommit(ctx, root, headRev[b.name])
		require.NoError(t, err)
		dir := filepath.Join(t.TempDir(), "job")

		err = b.drv.CreateCheckout(ctx, root, dir, base.ID, "")
		if b.name == "sl" {
			var declined *types.VCSUnsupportedError
			require.ErrorAs(t, err, &declined, "Sapling has no secondary checkout, so it must decline in its own name")
			assert.Equal(t, "sl", declined.VCS)
			return
		}
		require.NoError(t, err)
		require.FileExists(t, filepath.Join(dir, "a.txt"), "the checkout holds the revision it was made at")
		listed, err := b.drv.Checkouts(ctx, root)
		require.NoError(t, err)
		assert.Equal(t, []string{realPath(dir)}, listed)

		stranded, err := b.drv.StrandedRevisions(ctx, dir, base.ID)
		require.NoError(t, err)
		assert.Empty(t, stranded, "a fresh checkout at the base strands nothing")

		commitIn(t, b, dir)
		stranded, err = b.drv.StrandedRevisions(ctx, dir, base.ID)
		require.NoError(t, err)
		assert.Len(t, stranded, 1, "a commit on no branch or bookmark is stranded by removing its checkout")

		require.Error(t, b.drv.RemoveCheckout(ctx, root, filepath.Join(t.TempDir(), "foreign")), "a checkout it did not make is refused")
		require.NoError(t, b.drv.RemoveCheckout(ctx, root, dir))
		assert.NoDirExists(t, dir)
		listed, err = b.drv.Checkouts(ctx, root)
		require.NoError(t, err)
		assert.Empty(t, listed)
	})
}

func TestCheckoutOnABranchOnEveryBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		if b.name == "sl" {
			t.Skip("Sapling has no secondary checkout")
		}
		ctx := t.Context()
		root := t.TempDir()
		b.init(t, root, map[string]string{"a.txt": "one\n"})
		base, err := b.drv.FindCommit(ctx, root, headRev[b.name])
		require.NoError(t, err)
		dir := filepath.Join(t.TempDir(), "job")
		require.NoError(t, b.drv.CreateCheckout(ctx, root, dir, base.ID, "job-a"))
		require.Error(t, b.drv.CreateCheckout(ctx, root, filepath.Join(t.TempDir(), "again"), base.ID, "job-a"), "a name already taken is refused")

		if b.name == "jj" {
			assert.Contains(t, vcsTestOutput(t, root, "jj", "workspace", "list", "-T", `name ++ "\n"`), "job-a\n")
			require.NoError(t, b.drv.RemoveCheckout(ctx, root, dir))
			return
		}
		commitIn(t, b, dir)
		stranded, err := b.drv.StrandedRevisions(ctx, dir, base.ID)
		require.NoError(t, err)
		assert.Empty(t, stranded, "the branch reaches the commit made on it")

		var head, kept string
		if b.name == "git" {
			assert.Equal(t, "job-a\n", vcsTestOutput(t, dir, "git", "symbolic-ref", "--short", "HEAD"))
			head = vcsTestOutput(t, dir, "git", "rev-parse", "HEAD")
			require.NoError(t, b.drv.RemoveCheckout(ctx, root, dir))
			kept = vcsTestOutput(t, root, "git", "rev-parse", "job-a")
		} else {
			head = vcsTestOutput(t, dir, "hg", "log", "-r", ".", "-T", "{node}")
			require.NoError(t, b.drv.RemoveCheckout(ctx, root, dir))
			kept = vcsTestOutput(t, root, "hg", "log", "-r", "job-a", "-T", "{node}")
		}
		assert.Equal(t, head, kept, "the branch outlives its checkout")
	})
}

func TestSaplingCreateCheckoutSaysWhyItDeclines(t *testing.T) {
	err := saplingVCS{}.CreateCheckout(t.Context(), t.TempDir(), filepath.Join(t.TempDir(), "co"), "x", "")
	var declined *types.VCSUnsupportedError
	require.ErrorAs(t, err, &declined)
	assert.Equal(t, &types.VCSUnsupportedError{VCS: "sl", Capability: types.CapCheckoutProvisioner}, declined)
	assert.Contains(t, err.Error(), "sl has no command that makes a second working copy")
}

type MadeCheckoutsSuite struct {
	suite.Suite
	meta string
}

func TestMadeCheckoutsSuite(t *testing.T) {
	suite.Run(t, new(MadeCheckoutsSuite))
}

func (s *MadeCheckoutsSuite) SetupTest() {
	s.meta = s.T().TempDir()
}

// compactAfter records next over a store holding row and an unfinished line, which forces
// a rewrite, and returns the rewritten file.
func (s *MadeCheckoutsSuite) compactAfter(next checkoutRecord, row string) string {
	path := filepath.Join(s.meta, madeCheckoutsFile)
	s.Require().NoError(os.WriteFile(path, []byte(row+"\n{\"dir\":"), 0o644))
	s.Require().NoError(recordMadeCheckout(s.T().Context(), s.meta, next))
	got, err := os.ReadFile(path)
	s.Require().NoError(err)
	return string(got)
}

func (s *MadeCheckoutsSuite) TestARowWithAnUnknownMemberSurvivesCompactionUnchanged() {
	newer := `{"owner":{"job":"a<b>&é","pid":10000000000000001},"dir":"/co/newer","resolved":"/co/newer","at":1.50}`

	got := s.compactAfter(checkoutRecord{Dir: "/co/next", Resolved: "/co/next"}, newer)

	s.Equal([]string{newer, `{"dir":"/co/next","resolved":"/co/next","removed":false}`, ""}, strings.Split(got, "\n"))
}

func (s *MadeCheckoutsSuite) TestForgettingARowWithAnUnknownMemberEndsIt() {
	s.compactAfter(checkoutRecord{Dir: "/co/next", Resolved: "/co/next"}, `{"dir":"/co/a","resolved":"/co/a","later":true}`)
	rec, ok, err := madeCheckoutAt(s.meta, "/co/a")
	s.Require().NoError(err)
	s.Require().True(ok)

	s.Require().NoError(forgetMadeCheckout(s.T().Context(), s.meta, rec))

	dirs, err := madeCheckoutDirs(s.meta)
	s.Require().NoError(err)
	s.Equal([]string{"/co/next"}, dirs)
}

// A file a run writes during removal can stop the delete partway. On every backend the
// checkout still leaves its path and its registration together.
func TestRemoveCheckoutLeavesNoHalfDeletedRegistrationOnEveryBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		if b.name == "sl" {
			t.Skip("Sapling has no secondary checkout")
		}
		ctx := t.Context()
		root := t.TempDir()
		b.init(t, root, map[string]string{"a.txt": "one\n"})
		base, err := b.drv.FindCommit(ctx, root, headRev[b.name])
		require.NoError(t, err)
		dir := filepath.Join(t.TempDir(), "job")
		require.NoError(t, b.drv.CreateCheckout(ctx, root, dir, base.ID, ""))
		stuck := filepath.Join(dir, "stuck")
		writeRepositoryFile(t, stuck, "out.log", "written mid-removal\n")
		require.NoError(t, os.Chmod(stuck, 0o555))
		parent := filepath.Dir(dir)
		t.Cleanup(func() {
			_ = filepath.Walk(parent, func(path string, info os.FileInfo, err error) error {
				if err == nil && info.IsDir() {
					_ = os.Chmod(path, 0o755)
				}
				return nil
			})
		})

		err = b.drv.RemoveCheckout(ctx, root, dir)
		require.ErrorContains(t, err, "is removed, but deleting its files from")
		assert.NoDirExists(t, dir)
		listed, err := b.drv.Checkouts(ctx, root)
		require.NoError(t, err)
		assert.Empty(t, listed)
	})
}
