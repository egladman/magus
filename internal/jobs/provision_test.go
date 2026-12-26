package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

const everyDiskIsLow = int64(1) << 62

// lowDisk reports every disk below the floor, as a real probe does when the path reads.
var lowDisk = Disk{
	Below: func(dir string, floor int64) (int64, bool, error) {
		if _, err := os.Stat(dir); err != nil {
			return 0, false, err
		}
		return 1 << 20, floor > 1<<20, nil
	},
	ReclaimSnippet: "",
}

type ForkDiskFloorSuite struct {
	suite.Suite
	root string
}

func TestForkDiskFloorSuite(t *testing.T) { suite.Run(t, new(ForkDiskFloorSuite)) }

func (s *ForkDiskFloorSuite) SetupTest() { s.root = s.T().TempDir() }

func (s *ForkDiskFloorSuite) TestANewCheckoutOnALowDiskIsRefusedNamingTheCode() {
	err := RefuseForkOnFullDisk(s.T().Context(), lowDisk, "false", s.root, filepath.Join(s.root, "new"), everyDiskIsLow)
	s.ErrorIs(err, types.DiskFull)
	s.ErrorContains(err, types.ReclaimDiskCommand)
}

func (s *ForkDiskFloorSuite) TestAnAdoptedCheckoutIsExempt() {
	s.NoError(RefuseForkOnFullDisk(s.T().Context(), lowDisk, "false", s.root, s.root, everyDiskIsLow))
}

func (s *ForkDiskFloorSuite) TestAnUnreadableDiskIsRefusedSayingSo() {
	absent := filepath.Join(s.root, "absent")
	err := RefuseForkOnFullDisk(s.T().Context(), lowDisk, "false", absent, filepath.Join(s.root, "new"), 1)
	s.ErrorContains(err, "cannot read the disk holding "+absent)
	s.NotErrorIs(err, types.DiskFull)
}

func (s *ForkDiskFloorSuite) TestADiskAboveTheFloorPasses() {
	s.NoError(RefuseForkOnFullDisk(s.T().Context(), lowDisk, "false", s.root, filepath.Join(s.root, "new"), 1))
}

type progressWriterSuite struct {
	suite.Suite
	said     bytes.Buffer
	previous *slog.Logger
}

func TestProgressWriterSuite(t *testing.T) { suite.Run(t, new(progressWriterSuite)) }

func (s *progressWriterSuite) SetupTest() {
	s.previous = slog.Default()
	s.said.Reset()
	slog.SetDefault(slog.New(slog.NewTextHandler(&s.said, nil)))
}

func (s *progressWriterSuite) TearDownTest() { slog.SetDefault(s.previous) }

func (s *progressWriterSuite) TestProgressGoesToStderrUnlessQuiet() {
	s.Equal(os.Stderr, progressWriter(s.T().Context()))
	slog.SetDefault(slog.New(slog.NewTextHandler(&s.said, &slog.HandlerOptions{Level: slog.LevelWarn})))
	s.Equal(io.Discard, progressWriter(s.T().Context()))
}

// FailedProvisionSuite pins what a fork says, and leaves, when readying its checkout fails.
type FailedProvisionSuite struct {
	suite.Suite
	repo  *testkit.Repo
	store *Store
}

func TestFailedProvisionSuite(t *testing.T) { suite.Run(t, new(FailedProvisionSuite)) }

func (s *FailedProvisionSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": ""})
	s.store = NewStore(Location{StateBase: s.T().TempDir(), CacheDir: s.T().TempDir(), Root: s.repo.Root()})
}

// failed bootstraps wt, which fails: the forker declares no hook.
func (s *FailedProvisionSuite) failed(wt job.Worktree, made bool) error {
	return FailedProvision(s.T().Context(), s.store, wt, made, nil, bootstrapCheckout(s.T().Context(), lowDisk, "false", s.repo.Root(), wt.Root))
}

// keptCall is what a fork handed its keep function.
type keptCall struct {
	root       string
	log        []byte
	rootExists bool
}

// failingBootstrap makes a checkout whose bootstrap prints a ref to stderr and exits 1.
// It returns the bootstrap's error.
func (s *FailedProvisionSuite) failingBootstrap() (job.Worktree, bool, error) {
	repo := testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "checkout:\n  bootstrap: boot.buzz\n", "boot.buzz": ""})
	store := NewStore(Location{StateBase: s.T().TempDir(), CacheDir: s.T().TempDir(), Root: repo.Root()})
	s.store = store
	wt, made, err := store.ForkWorktree(s.T().Context(), "w", filepath.Join(s.T().TempDir(), "w"), "", "")
	s.Require().NoError(err)
	exe := filepath.Join(s.T().TempDir(), "magus")
	s.Require().NoError(os.WriteFile(exe, []byte("#!/bin/sh\necho 'lint failed, see out1a2b3c' >&2\nexit 1\n"), 0o755))
	disk := Disk{FullCause: func(string, string) string { return "" }}
	return wt, made, bootstrapCheckout(s.T().Context(), disk, exe, repo.Root(), wt.Root)
}

func (s *FailedProvisionSuite) TestAFailedBootstrapKeepsItsLogBeforeTheCheckoutIsRemovedAndNamesTheRef() {
	wt, made, berr := s.failingBootstrap()
	s.Require().Error(berr)
	var got keptCall
	keep := func(_ context.Context, root string, log []byte) (string, error) {
		_, statErr := os.Stat(root)
		got = keptCall{root: root, log: log, rootExists: statErr == nil}
		return "outkept1", nil
	}

	err := FailedProvision(s.T().Context(), s.store, wt, made, keep, berr)

	s.Equal(keptCall{root: wt.Root, log: got.log, rootExists: true}, got)
	s.Contains(string(got.log), "lint failed, see out1a2b3c")
	s.ErrorContains(err, fmt.Sprintf("this fork made %s, so it removed it", wt.Root))
	s.ErrorContains(err, "its log is kept as outkept1: `magus query output outkept1`")
	s.NoDirExists(wt.Root)
}

func (s *FailedProvisionSuite) TestACheckoutWhoseEvidenceCannotBeKeptStaysAndTheErrorSaysWhy() {
	wt, made, berr := s.failingBootstrap()
	keep := func(context.Context, string, []byte) (string, error) { return "", errors.New("store is read-only") }

	err := FailedProvision(s.T().Context(), s.store, wt, made, keep, berr)

	s.ErrorContains(err, "store is read-only")
	s.ErrorContains(err, fmt.Sprintf("%s stays, since its logs could not be kept", wt.Root))
	s.DirExists(wt.Root)
}

func (s *FailedProvisionSuite) TestAnAdoptedCheckoutKeepsNothing() {
	wt, _, berr := s.failingBootstrap()
	called := false
	keep := func(context.Context, string, []byte) (string, error) { called = true; return "", nil }

	err := FailedProvision(s.T().Context(), s.store, wt, false, keep, berr)

	s.False(called)
	s.ErrorContains(err, "stays as it was")
	s.DirExists(wt.Root)
}

func (s *FailedProvisionSuite) TestAnAdoptedCheckoutStaysAndTheErrorSaysSo() {
	dir := s.repo.AddWorktree("adopted").Root()

	err := s.failed(job.Worktree{Root: dir, Source: s.repo.Root(), Base: s.repo.Head()}, false)

	s.Require().ErrorContains(err, NoCheckoutHook)
	s.NotContains(err.Error(), "removed")
	s.ErrorContains(err, fmt.Sprintf("%s stays as it was, since this fork did not make it", dir))
	s.DirExists(dir)
}

func (s *FailedProvisionSuite) TestARetryForkOntoABranchWhoseOnlyCommitIsUnmergedKeepsIt() {
	tree := s.repo.Git("rev-parse", "HEAD^{tree}")
	unmerged := s.repo.Git("commit-tree", tree, "-p", s.repo.Head(), "-m", "unmerged")
	s.repo.Git("branch", "w", unmerged)
	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w", filepath.Join(s.T().TempDir(), "w"), unmerged, "")
	s.Require().NoError(err)
	s.Require().True(made)

	s.Require().ErrorContains(s.failed(wt, made), NoCheckoutHook)

	s.NoDirExists(wt.Root)
	s.Equal(unmerged, s.repo.Git("rev-parse", "refs/heads/w"))
}

func (s *FailedProvisionSuite) TestACheckoutThisForkMadeIsRemovedAndTheErrorSaysSo() {
	wt, made, err := s.store.ForkWorktree(s.T().Context(), "w", filepath.Join(s.T().TempDir(), "w"), "", "")
	s.Require().NoError(err)
	s.Require().True(made)

	err = s.failed(wt, made)

	s.Require().ErrorContains(err, NoCheckoutHook)
	s.ErrorContains(err, fmt.Sprintf("this fork made %s, so it removed it", wt.Root))
	s.NoDirExists(wt.Root)
}

type ParentCheckoutSuite struct {
	suite.Suite
	store  *Store
	repo   *testkit.Repo
	parent job.Job
}

func TestParentCheckoutSuite(t *testing.T) { suite.Run(t, new(ParentCheckoutSuite)) }

func (s *ParentCheckoutSuite) SetupTest() {
	s.store, _, s.repo = worktreeStore(s.T())
	s.parent = forkInto(s.T(), s.store, "parent", "")
}

func (s *ParentCheckoutSuite) TestAReadOnlyChildIsNotBoundToItsParentsCheckout() {
	row, err := ForkCheckout(s.T().Context(), s.store, s.repo.Root(), job.Declaration{ID: "child", Parent: "parent", ReadOnly: true})
	s.Require().NoError(err)
	s.Empty(row.Checkout)
}

func (s *ParentCheckoutSuite) TestAWritingChildIsBoundToItsParentsCheckout() {
	row, err := ForkCheckout(s.T().Context(), s.store, s.repo.Root(), job.Declaration{ID: "child", Parent: "parent"})
	s.Require().NoError(err)
	s.Equal(s.parent.Worktree.Root, row.Checkout)
}
