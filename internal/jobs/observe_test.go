package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// TestPathsGateReadsTheDiffAndNotTheReport is the whole point of the kind: the holder's
// own account of what it changed is not evidence, and a gate that read rep.ChangedPaths
// would be one more attestation wearing a gate's name.
func TestPathsGateReadsTheDiffAndNotTheReport(t *testing.T) {
	t.Parallel()

	row := job.Job{
		ID:      "unit",
		Created: 1,
		Paths:   job.Paths{Write: []string{"db", "api"}},
		Postconditions: []job.Postcondition{
			{ID: "migration", Kind: job.PostconditionKindPaths, Paths: []string{"db/migrations/**"}},
		},
	}
	// The holder says it wrote the migration. The diff says it wrote something else.
	rep := job.Result{Job: "unit", ChangedPaths: []string{"db/migrations/001.sql"}}
	seen := Observed{Changed: []string{"api/handler.go"}, ChangedKnown: true, ChangedFrom: "abc1234"}

	status := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, seen)
	assert.False(t, status.Verified)
	assert.Contains(t, strings.Join(status.Violations, "\n"), `nothing matching "db/migrations/**" changed since abc1234`)
}

func TestPathsGateVerifiesWhenTheDiffCoversEveryGlob(t *testing.T) {
	t.Parallel()

	row := job.Job{
		ID:      "unit",
		Created: 1,
		Paths:   job.Paths{Write: []string{"db", "api"}},
		Postconditions: []job.Postcondition{
			{ID: "migration", Kind: job.PostconditionKindPaths, Paths: []string{"db/migrations/**", "api"}},
		},
	}
	rep := job.Result{Job: "unit", ChangedPaths: []string{"db/migrations/001.sql", "api/handler.go"}}
	seen := Observed{Changed: []string{"db/migrations/001.sql", "api/handler.go"}, ChangedKnown: true, ChangedFrom: "abc1234"}

	status := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, seen)
	assert.True(t, status.Verified, "violations: %v", status.Violations)
}

// TestPathsGateNamesEveryUnmetGlob pins the partial case, which is the common one: the
// migration lands and the test beside it does not. A gate that reported only "failed"
// would make the reader re-derive which half is missing.
func TestPathsGateNamesEveryUnmetGlob(t *testing.T) {
	t.Parallel()

	row := job.Job{
		ID:      "unit",
		Created: 1,
		Paths:   job.Paths{Write: []string{"db"}},
		Postconditions: []job.Postcondition{
			{ID: "both", Kind: job.PostconditionKindPaths, Paths: []string{"db/migrations/**", "db/schema.sql", "db/seed.sql"}},
		},
	}
	rep := job.Result{Job: "unit", ChangedPaths: []string{"db/migrations/001.sql"}}
	seen := Observed{Changed: []string{"db/migrations/001.sql"}, ChangedKnown: true, ChangedFrom: "abc1234"}

	status := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, seen)
	assert.False(t, status.Verified)
	assert.Len(t, status.Gates, 1)
	assert.Len(t, status.Gates[0].Violations, 2, "one per unmet glob, not one for the gate")
}

// TestPathsGateRefusesWhenTheDiffCouldNotBeRead is the direction that matters most. A
// guard that cannot ask stands down; a GATE that cannot verify must not certify, or the
// cheapest way to pass one is to break the observation.
func TestPathsGateRefusesWhenTheDiffCouldNotBeRead(t *testing.T) {
	t.Parallel()

	row := job.Job{
		ID:      "unit",
		Created: 1,
		Paths:   job.Paths{Write: []string{"db"}},
		Postconditions: []job.Postcondition{
			{ID: "migration", Kind: job.PostconditionKindPaths, Paths: []string{"db/migrations/**"}},
		},
	}
	rep := job.Result{Job: "unit", ChangedPaths: []string{"db/migrations/001.sql"}}

	status := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, Observed{})
	assert.False(t, status.Verified)
	require.Len(t, status.Gates, 1)
	assert.Contains(t, strings.Join(status.Gates[0].Violations, "\n"), "could not read what this job changed")
}

// TestPathsGateSeparatesNothingChangedFromNobodyLooked pins why ChangedKnown exists at
// all: without it the zero value of Changed means both, and the failure mode is the
// silent one.
func TestPathsGateSeparatesNothingChangedFromNobodyLooked(t *testing.T) {
	t.Parallel()

	// Resolved, as every stored gate is: the verifier grades the fields and never defaults
	// them, so a raw gate here would exercise a shape production cannot produce.
	gate := job.Postcondition{ID: "g", Kind: job.PostconditionKindPaths, Paths: []string{"db/**"}}.Resolve()

	looked := verifySubjectGate(gate, Observed{ChangedKnown: true, ChangedFrom: "abc1234"})
	assert.False(t, looked.Verified)
	assert.Contains(t, looked.Violations[0], "nothing matching")

	blind := verifySubjectGate(gate, Observed{})
	assert.False(t, blind.Verified)
	assert.Contains(t, blind.Violations[0], "could not read")
}

// TestEveryKindAndExpectPairIsGraded walks the declared matrix and asserts each pair
// reaches a verdict rather than falling through a switch to a silent pass. A kind added
// without an arm in Observed.holds would otherwise verify by default, which is the one
// failure direction a gate may never have.
func TestEveryKindAndExpectPairIsGraded(t *testing.T) {
	t.Parallel()

	// Everything observed, and nothing matching what the gates name, so every pair that
	// is graded at all must come back UNMET. A pair that verifies here is one nobody
	// graded.
	seen := Observed{
		ChangedKnown: true, PresentKnown: true, SymbolsKnown: true,
		ChangedFrom: "abc1234",
		Symbols:     map[string]SymbolFact{},
	}
	graded := 0
	// Every kind but check, which is graded against the output store, not against Observed.
	for _, kind := range []job.PostconditionKind{job.PostconditionKindPaths, job.PostconditionKindSymbol} {
		for _, expect := range []job.PostconditionExpect{job.ExpectPassed, job.ExpectChanged, job.ExpectPresent, job.ExpectAbsent, job.ExpectUnreferenced, job.ExpectSignature} {
			// ONE subject, matching the kind. Carrying both Paths and Symbols made
			// Validate refuse every pair as two subjects, so this loop used to `continue`
			// on every iteration and grade nothing at all.
			gate := job.Postcondition{ID: "g", Kind: kind, Expect: expect}
			if kind == job.PostconditionKindPaths {
				gate.Paths = []string{"nope/**"}
			} else {
				gate.Symbols = []string{"Nope"}
			}
			if err := validatePostcondition(gate); err != nil {
				continue // the matrix refuses this pair, so there is nothing to grade
			}
			graded++
			status := verifySubjectGate(gate, seen)
			if kind == job.PostconditionKindPaths && expect == job.ExpectAbsent {
				// A path the tree was read for and holds nothing of IS absent.
				assert.True(t, status.Verified, "%s/%s: nothing named is present, so it holds", kind, expect)
				continue
			}
			// A symbol nobody asked the graph about is no evidence of anything, so even
			// `absent` and `unreferenced` stay unmet.
			assert.False(t, status.Verified, "%s/%s verified against an observation holding nothing", kind, expect)
			assert.NotEmpty(t, status.Violations, "%s/%s failed without saying why", kind, expect)
		}
	}
	// The guard against the shape this test had before: every iteration hit `continue`,
	// so it swept the whole matrix and asserted nothing.
	require.NotZero(t, graded, "the sweep graded no pair at all, so it is measuring nothing")
}

// TestGradeGatesReportsAPrimaryCheck is the regression for a job declaring only --check:
// VerifyGates used to grade the primary by hand and append it to Gates only when OTHER
// gates existed, so `describe job` reported "no completion gate" for a job that had one.
func TestGradeGatesReportsAPrimaryCheck(t *testing.T) {
	t.Parallel()

	row := job.Job{
		ID:      "unit",
		Created: 1,
		Paths:   job.Paths{Write: []string{"api"}},
		Check:   fixtureCheck(types.LeaseCheck{Target: "go-test", Project: "api"}),
	}
	status := VerifyGates(row, job.Result{Job: "unit", ChangedPaths: []string{"api/x.go"}},
		job.CapturedRun{}, nil, []job.Job{row}, Observed{})

	require.Len(t, status.Gates, 1, "a job whose only gate is its primary check must report that gate")
	assert.Equal(t, job.PrimaryPostconditionID, status.Gates[0].ID)
	assert.False(t, status.Gates[0].Verified, "no run was recorded, so the check is unmet")
}

// TestCheckpointObserverCutsThePatchDigest pins that only the revision half of a
// checkpoint token is handed to a VCS. The digest marks a dirty tree and is not a
// revision any backend can resolve.
func TestCheckpointObserverCutsThePatchDigest(t *testing.T) {
	t.Parallel()

	// An empty root resolves no VCS, so the observation is UNKNOWN rather than empty,
	// which is the contract a paths gate turns on.
	seen, err := CheckpointObserver("", nil)(t.Context(), job.Job{Checkpoint: "abc1234+deadbeef"})
	require.NoError(t, err)
	assert.False(t, seen.ChangedKnown)
	assert.False(t, seen.RegionsKnown)
	assert.NotEmpty(t, seen.RegionsReason, "an unknown footprint says why")
}

func TestChangedSinceReadsRegionsForTheChangedPathsOnly(t *testing.T) {
	t.Parallel()

	regions := []job.RegionChange{
		{File: job.FileChange{Path: "a.go"}, Side: job.RegionNew, Lines: [2]int{4, 9}, Declaration: "func X() {", Driver: "golang"},
		{File: job.FileChange{Path: "b.md"}, Side: job.RegionOld, Lines: [2]int{2, 2}},
	}
	driver := typestest.NewMockVCSDriver(t)
	driver.EXPECT().ChangedFiles(mock.Anything, "/repo", "abc1234").Return([]string{"a.go", "b.md"}, nil)
	driver.EXPECT().Regions(mock.Anything, "/repo", "abc1234", []job.FileChange{{Path: "a.go"}, {Path: "b.md"}}).Return(regions, nil)

	seen := changedSince(t.Context(), driver, "", "/repo", "abc1234+deadbeef")

	assert.Equal(t, Observed{
		Changed: []string{"a.go", "b.md"}, ChangedKnown: true, ChangedFrom: "abc1234",
		Regions: regions, RegionsKnown: true,
	}, seen)
}

// A backend that declines RegionReporter leaves the footprint UNKNOWN, never empty: an
// empty footprint would read as a job that touched no declaration.
func TestChangedSinceLeavesRegionsUnknownWhenTheVCSDeclines(t *testing.T) {
	t.Parallel()

	driver := typestest.NewMockVCSDriver(t)
	driver.EXPECT().ChangedFiles(mock.Anything, "/repo", "abc1234").Return([]string{"a.go"}, nil)
	driver.EXPECT().Regions(mock.Anything, "/repo", "abc1234", []job.FileChange{{Path: "a.go"}}).
		Return(nil, &types.VCSUnsupportedError{VCS: "git", Capability: types.CapRegionReporter})

	seen := changedSince(t.Context(), driver, "", "/repo", "abc1234")

	assert.Equal(t, Observed{
		Changed: []string{"a.go"}, ChangedKnown: true, ChangedFrom: "abc1234",
		RegionsReason: "git does not report changed regions (RegionReporter)",
	}, seen)
}

func TestChangedSinceSaysWhyRegionsAreUnknown(t *testing.T) {
	t.Parallel()

	t.Run("no checkpoint", func(t *testing.T) {
		seen := changedSince(t.Context(), typestest.NewMockVCSDriver(t), "", "/repo", "")
		assert.Equal(t, Observed{RegionsReason: "the job was declared without a checkpoint, so there is no revision to diff against"}, seen)
	})
	t.Run("no vcs", func(t *testing.T) {
		seen := changedSince(t.Context(), nil, "version control is disabled here", "/repo", "abc1234")
		assert.Equal(t, Observed{ChangedFrom: "abc1234", RegionsReason: "version control is disabled here"}, seen)
	})
	t.Run("diff unreadable", func(t *testing.T) {
		driver := typestest.NewMockVCSDriver(t)
		driver.EXPECT().ChangedFiles(mock.Anything, "/repo", "abc1234").Return(nil, errors.New("bad revision"))
		seen := changedSince(t.Context(), driver, "", "/repo", "abc1234")
		assert.Equal(t, Observed{ChangedFrom: "abc1234", RegionsReason: "the diff since abc1234 could not be read: bad revision"}, seen)
	})
	t.Run("regions unreadable", func(t *testing.T) {
		driver := typestest.NewMockVCSDriver(t)
		driver.EXPECT().ChangedFiles(mock.Anything, "/repo", "abc1234").Return([]string{"a.go"}, nil)
		driver.EXPECT().Regions(mock.Anything, "/repo", "abc1234", []job.FileChange{{Path: "a.go"}}).Return(nil, errors.New("exit 128"))
		seen := changedSince(t.Context(), driver, "", "/repo", "abc1234")
		assert.Equal(t, Observed{
			Changed: []string{"a.go"}, ChangedKnown: true, ChangedFrom: "abc1234",
			RegionsReason: "the regions changed since abc1234 could not be read: exit 128",
		}, seen)
	})
}

// A job that changed nothing has an empty footprint without asking for regions, so a backend
// declining the capability cannot turn "touched nothing" into "not known".
func TestChangedSinceDoesNotAskForRegionsWhenNothingChanged(t *testing.T) {
	t.Parallel()

	driver := typestest.NewMockVCSDriver(t)
	driver.EXPECT().ChangedFiles(mock.Anything, "/repo", "abc1234").Return(nil, nil)

	seen := changedSince(t.Context(), driver, "", "/repo", "abc1234")

	assert.Equal(t, Observed{ChangedKnown: true, ChangedFrom: "abc1234", RegionsKnown: true}, seen)
}

// A holder whose branch never had its checkpoint is diffed from where the two meet, so the
// checkpoint's own commits are not read as the holder deleting them, and the result names
// the base it used beside the checkpoint. A holder on its checkpoint is diffed from it.
func TestIntegratedBranchesReadAncestry(t *testing.T) {
	t.Parallel()
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	root := repo.Root()
	repo.Git("checkout", "-q", "-b", "landed")
	repo.Commit("b", map[string]string{"b.txt": "b\n"})
	repo.Git("checkout", "-q", "-b", "later")
	repo.Commit("c", map[string]string{"c.txt": "c\n"})
	repo.Git("checkout", "-q", "landed")
	driver, reason := resolveDriver(t.Context(), root)
	require.NotNil(t, driver, reason)
	reached, known, reason := integratedBranches(t.Context(), driver, root, []string{"landed", "later"})
	require.True(t, known, reason)
	assert.Equal(t, []string{"landed"}, reached)
	_, known, reason = integratedBranches(t.Context(), driver, root, []string{"missing"})
	assert.False(t, known)
	assert.Contains(t, reason, "missing")
}

func TestCheckpointObserverDiffsFromTheHoldersBase(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	root := repo.Root()
	base := repo.Head()
	commit := func(name string) string { return repo.Commit(name, map[string]string{name: name + "\n"}) }
	git := repo.Git
	git("checkout", "-q", "-b", "plan")
	checkpoint := commit("plan.txt")
	row := job.Job{ID: "w", Checkpoint: checkpoint, CheckoutRoot: root}
	observe := func() Observed {
		seen, err := CheckpointObserver(root, nil)(t.Context(), row)
		require.NoError(t, err)
		require.True(t, seen.ChangedKnown, "%+v", seen)
		return seen
	}

	git("checkout", "-q", "-b", "worker", base)
	head := commit("worker.txt")
	seen := observe()
	assert.Equal(t, []any{[]string{"worker.txt"}, fmt.Sprintf("%s (the merge base of the holder's HEAD %s and its checkpoint %s)", base, head, checkpoint)},
		[]any{seen.Changed, seen.ChangedFrom}, "plan.txt is the checkpoint's, not the holder's")

	git("checkout", "-q", "plan")
	commit("on-plan.txt")
	seen = observe()
	assert.Equal(t, []any{[]string{"on-plan.txt"}, checkpoint}, []any{seen.Changed, seen.ChangedFrom}, "a holder on its checkpoint is diffed from it")
}

func TestCheckpointObserverGradesARekeyedRowForAMovedFile(t *testing.T) {
	body := "package a\n\nfunc One() {}\nfunc Two() {}\nfunc Three() {}\n"
	declared := "jobs:\n  path_keyed_files:\n    - {glob: \"**/lint-baseline.yaml\", keys: file}\n"
	repo := testkit.NewRepository(t, map[string]string{"old.go": body, "magus.yaml": declared, "lint-baseline.yaml": "proofread:\n  baseline:\n    old.go: {banner: 2}\n"})
	base := repo.Head()
	require.NoError(t, os.Remove(filepath.Join(repo.Root(), "old.go")))
	repo.Commit("move", map[string]string{"pkg/new.go": body + "func Four() {}\n", "lint-baseline.yaml": "proofread:\n  baseline:\n    pkg/new.go: {banner: 2}\n"})

	seen, err := CheckpointObserver(repo.Root(), nil)(t.Context(), job.Job{ID: "w", Checkpoint: base, CheckoutRoot: repo.Root()})

	require.NoError(t, err)
	assert.True(t, seen.Rekey["lint-baseline.yaml"].Allowed, "%+v", seen.Rekey)
}

// With no merge base to read, the diff is taken from the base the holder reported, and
// with none of that either, from the checkpoint.
func TestDiffBaseFallsBackToTheReportedBase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, reported     string
		head               error
		mergeBase          error
		wantRev, wantNamed string
	}{
		{
			"no head", "def5678+00ff", errors.New("no revision"), nil, "def5678",
			"def5678 (the base its holder reported, not its checkpoint abc1234; no merge base: the holder's HEAD could not be read: no revision)",
		},
		{
			"no merge base", "def5678", nil, &types.VCSUnsupportedError{VCS: "hg", Capability: types.CapTreeMerger}, "def5678",
			fmt.Sprintf("def5678 (the base its holder reported, not its checkpoint abc1234; no merge base: %s)", (&types.VCSUnsupportedError{VCS: "hg", Capability: types.CapTreeMerger}).Error()),
		},
		{"no reported base", "", errors.New("no revision"), nil, "abc1234", "abc1234 (its checkpoint; no merge base: the holder's HEAD could not be read: no revision)"},
		{"a reported base on the checkpoint", "abc1234+00ff", errors.New("no revision"), nil, "abc1234", "abc1234 (its checkpoint; no merge base: the holder's HEAD could not be read: no revision)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			driver := typestest.NewMockVCSDriver(t)
			driver.EXPECT().FindCommit(mock.Anything, "/repo", "").Return(types.Commit{ID: "head1"}, tc.head)
			if tc.head == nil {
				driver.EXPECT().MergeBase(mock.Anything, "/repo", "head1", "abc1234").Return("", false, tc.mergeBase)
			}

			got := diffBase(t.Context(), driver, "/repo", job.Job{Checkpoint: "abc1234+deadbeef", ReportedBase: tc.reported})

			assert.Equal(t, diffFrom{revision: tc.wantRev, named: tc.wantNamed, guessed: true}, got)
		})
	}
}

func TestVerifyGatesCarriesTheFootprintAndGradesNothingOnIt(t *testing.T) {
	t.Parallel()

	row := job.Job{ID: "unit", Created: 1, Paths: job.Paths{Write: []string{"api"}}, Check: fixtureCheck(types.LeaseCheck{Target: "go-test", Project: "api"})}
	regions := []job.RegionChange{{File: job.FileChange{Path: "api/x.go"}, Side: job.RegionNew, Lines: [2]int{1, 3}, Declaration: "func Y() {"}}
	rep := job.Result{Job: "unit", ChangedPaths: []string{"api/x.go"}}
	base := Observed{Changed: []string{"api/x.go"}, ChangedKnown: true, ChangedFrom: "abc1234"}
	withRegions := base
	withRegions.Regions, withRegions.RegionsKnown = regions, true

	without := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, base)
	with := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, withRegions)

	assert.Equal(t, regions, with.Footprint)
	assert.True(t, with.FootprintKnown)
	assert.Equal(t, []int{3, 0}, []int{with.LinesAdded, with.LinesDeleted})
	with.Footprint, with.FootprintKnown, with.LinesAdded = nil, false, 0
	assert.Equal(t, without, with, "the footprint is reported and changes no verdict or violation")

	declined := base
	declined.RegionsReason = "git does not report changed regions (RegionReporter)"
	status := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, declined)
	assert.False(t, status.FootprintKnown)
	assert.Equal(t, "git does not report changed regions (RegionReporter)", status.FootprintReason)
}

// The symbol delta and the net lines are reports: they land in the status sorted, an
// export a postcondition of the job or an ancestor names is declared, and the verdict is the one the
// same diff reaches without them.
func TestVerifyGatesReportsTheSymbolDeltaAndGradesNothingOnIt(t *testing.T) {
	t.Parallel()

	row := job.Job{ID: "unit", Created: 1, Paths: job.Paths{Write: []string{"api"}}, Check: fixtureCheck(types.LeaseCheck{Target: "go-test", Project: "api"}),
		Postconditions: []job.Postcondition{
			{ID: "new", Kind: job.PostconditionKindSymbol, Expect: job.ExpectPresent, Symbols: []string{"Declared"}},
			{ID: "root/field", Kind: job.PostconditionKindSymbol, Expect: job.ExpectPresent, Symbols: []string{"Postcondition#Signature"}},
		}}
	rep := job.Result{Job: "unit", ChangedPaths: []string{"api/x.go"}}
	base := Observed{Changed: []string{"api/x.go"}, ChangedKnown: true, ChangedFrom: "abc1234", RegionsKnown: true,
		Regions: []job.RegionChange{
			{File: job.FileChange{Path: "api/x.go"}, Side: job.RegionNew, Lines: [2]int{4, 9}},
			{File: job.FileChange{Path: "api/x.go"}, Side: job.RegionOld, Lines: [2]int{2, 3}},
		}}
	delta := base
	delta.AddedExports = []string{"Zeta", "Postcondition#Signature", "Declared", "Alpha"}
	delta.LeftUnreferenced = []string{"old (api/y.go:3)", "helper (api/x.go:9)"}
	delta.SymbolDeltaKnown = true

	without := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, base)
	with := VerifyGates(row, rep, job.CapturedRun{}, nil, []job.Job{row}, delta)

	assert.Equal(t, []int{6, 2}, []int{with.LinesAdded, with.LinesDeleted})
	wantWith := without
	wantWith.UndeclaredExports = []string{"Alpha", "Zeta"}
	wantWith.LeftUnreferenced = []string{"helper (api/x.go:9)", "old (api/y.go:3)"}
	wantWith.SymbolDeltaKnown = true
	assert.Equal(t, wantWith, with, "the delta changes no verdict or violation")
}

// landedSuite pins job reap's grade of what a row's branch committed.
type landedSuite struct {
	suite.Suite
	repo *testkit.Repo
	wt   *testkit.Repo
	row  job.Job
}

func TestLanded(t *testing.T) { suite.Run(t, new(landedSuite)) }

func (s *landedSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"a.go": "package a\n", "out.txt": "seed\n"})
	checkpoint := s.repo.Head()
	s.wt = s.repo.AddWorktree("job")
	s.row = job.Job{
		ID: "job", Created: 1, Parent: strings.TrimSpace(s.repo.Git("branch", "--show-current")),
		Paths: job.Paths{Write: []string{"a.go"}}, Checkpoint: checkpoint, CheckoutRoot: s.wt.Root(),
		Worktree: &job.Worktree{Root: s.wt.Root()},
	}
}

func (s *landedSuite) commitOwn(file, body string) {
	s.wt.Write(file, body)
	s.wt.Git("add", "--", file)
	s.wt.Git("commit", "-q", "-m", "own "+file)
}

func (s *landedSuite) violations() string {
	seen, err := CheckpointObserver(s.repo.Root(), nil)(s.T().Context(), s.row)
	s.Require().NoError(err)
	rep := job.Result{Job: s.row.ID, ChangedPaths: []string{"a.go"}}
	return strings.Join(VerifyGates(s.row, rep, job.CapturedRun{}, nil, []job.Job{s.row}, seen).Violations, "\n")
}

func (s *landedSuite) TestAPathTheResultLeavesOutIsGraded() {
	s.commitOwn("a.go", "package a // own\n")
	s.commitOwn("out.txt", "own\n")
	got := s.violations()
	s.Contains(got, `the branch committed "out.txt"`)
	s.Contains(got, "ask your orchestrator to widen the row")
}

func (s *landedSuite) TestAPathTheLeaseHoldsPasses() {
	s.commitOwn("a.go", "package a // own\n")
	s.NotContains(s.violations(), "the branch committed")
}

func (s *landedSuite) TestADeniedPathTheResultLeavesOutIsGraded() {
	s.row.Paths.Write = []string{"a.go", "out.txt"}
	s.row.Paths.Deny = []string{"out.txt"}
	s.commitOwn("a.go", "package a // own\n")
	s.commitOwn("out.txt", "own\n")
	s.Contains(s.violations(), `changed path "out.txt" is one the job is denied`)
}

func (s *landedSuite) TestAnUncommittedFileIsNotTheBranchs() {
	s.commitOwn("a.go", "package a // own\n")
	s.wt.Write("out.txt", "regenerated\n")
	s.NotContains(s.violations(), "the branch committed")
}

func (s *landedSuite) TestAMergeOfTheParentIsNotTheRows() {
	s.commitOwn("a.go", "package a // own\n")
	s.repo.Commit("parent", map[string]string{"out.txt": "parent\n"})
	s.wt.Git("merge", "-q", "--no-edit", s.row.Parent)
	s.NotContains(s.violations(), "the branch committed")
}

func (s *landedSuite) TestAFastForwardOntoTheParentIsNotTheRows() {
	s.repo.Commit("parent", map[string]string{"out.txt": "parent\n"})
	s.wt.Git("merge", "-q", "--ff-only", s.row.Parent)
	s.commitOwn("a.go", "package a // own\n")
	s.NotContains(s.violations(), "the branch committed")
}

func (s *landedSuite) TestASquashOfTheParentIsNotTheRows() {
	s.commitOwn("a.go", "package a // own\n")
	s.repo.Commit("parent", map[string]string{"out.txt": "parent\n"})
	s.wt.Git("merge", "-q", "--squash", s.row.Parent)
	s.wt.Git("commit", "-q", "-m", "squash")
	s.NotContains(s.violations(), "the branch committed")
}

func (s *landedSuite) TestAMergesOwnEditIsTheRows() {
	s.commitOwn("a.go", "package a // own\n")
	s.repo.Commit("parent", map[string]string{"b.txt": "parent\n"})
	s.wt.Git("merge", "-q", "--no-ff", "--no-commit", s.row.Parent)
	s.wt.Write("out.txt", "hidden\n")
	s.wt.Git("add", "--", "out.txt")
	s.wt.Git("commit", "-q", "-m", "merged")
	s.Contains(s.violations(), `the branch committed "out.txt"`)
}

func (s *landedSuite) TestAPathTheBranchPutBackIsNotGraded() {
	s.commitOwn("a.go", "package a // own\n")
	s.commitOwn("out.txt", "own\n")
	s.commitOwn("out.txt", "seed\n")
	s.NotContains(s.violations(), "the branch committed")
}

func (s *landedSuite) TestAStackRewrittenOnItsOwnBranchIsGradedByItsResult() {
	s.commitOwn("a.go", "package a // own\n")
	checkpoint := checkpointRevision(s.row.Checkpoint)
	s.wt.Git("switch", "-q", "--detach", checkpoint)
	s.commitOwn("a.go", "package a // rewritten\n")
	s.wt.Git("switch", "-q", "-C", s.row.ID)
	s.NotContains(s.violations(), "the branch committed")
}

func (s *landedSuite) TestASiblingsCommitsMovedOntoTheBranchAreGraded() {
	sibling := s.repo.AddWorktree("sibling")
	sibling.Write("out.txt", "sibling\n")
	sibling.Git("add", "--", "out.txt")
	sibling.Git("commit", "-q", "-m", "sibling")
	s.wt.Git("switch", "-q", "--detach", sibling.Head())
	s.wt.Git("switch", "-q", "-C", s.row.ID)
	s.Contains(s.violations(), `the branch committed "out.txt"`)
}

func (s *landedSuite) TestAnIntegrationRowIsNotRead() {
	s.commitOwn("out.txt", "own\n")
	s.row.Integrates = []string{"other"}
	seen, err := CheckpointObserver(s.repo.Root(), nil)(s.T().Context(), s.row)
	s.Require().NoError(err)
	s.False(seen.LandedKnown)
}

func (s *landedSuite) TestARowWithNoBranchOrCheckoutSaysSoInANote() {
	s.row.ID, s.row.Worktree = "elsewhere", nil
	seen, err := CheckpointObserver(s.repo.Root(), nil)(s.T().Context(), s.row)
	s.Require().NoError(err)
	rep := job.Result{Job: s.row.ID, ChangedPaths: []string{"a.go"}}
	notes := VerifyGates(s.row, rep, job.CapturedRun{}, nil, []job.Job{s.row}, seen).Notes
	s.Contains(strings.Join(notes, "\n"), "the write paths graded changed_paths alone")
}

func (s *landedSuite) TestReadOnlyScoutDoesNotOwnAnAdoptedCheckoutHead() {
	s.commitOwn("a.go", "package a // integration work\n")
	s.row.ID = "read-only-scout"
	s.row.ReadOnly = true
	s.row.Worktree.Made = false
	seen, err := CheckpointObserver(s.wt.Root(), nil)(s.T().Context(), s.row)
	s.Require().NoError(err)
	s.Empty(seen.Landed)
	s.False(seen.LandedKnown)
}

// failingRange reads every range but the one from line.
type failingRange struct {
	types.VCSDriver
	line string
}

func (d failingRange) RangeFiles(ctx context.Context, dir, base, head string, opts []string) ([]string, error) {
	if base == d.line {
		return nil, errors.New("signal: killed")
	}
	return d.VCSDriver.RangeFiles(ctx, dir, base, head, opts)
}

func (s *landedSuite) TestALineThatResolvesAndCannotBeReadLeavesTheBranchUnknown() {
	s.commitOwn("a.go", "package a // own\n")
	driver, why := resolveDriver(s.T().Context(), s.wt.Root())
	s.Require().NotNil(driver, why)

	landed, known, reason := landedSince(s.T().Context(), failingRange{driver, s.row.Parent}, s.wt.Root(), s.row.Checkpoint, s.row)

	s.False(known)
	s.Empty(landed)
	s.Contains(reason, "signal: killed")
}

func (s *landedSuite) TestADeletionOnBothSidesIsNotTheBranchsOwn() {
	s.commitOwn("a.go", "package a // own\n")
	s.wt.Git("rm", "-q", "out.txt")
	s.wt.Git("commit", "-q", "-m", "drop out")
	s.repo.Git("rm", "-q", "out.txt")
	s.repo.Git("commit", "-q", "-m", "drop out on the parent")
	driver, why := resolveDriver(s.T().Context(), s.wt.Root())
	s.Require().NotNil(driver, why)

	landed, known, reason := landedSince(s.T().Context(), driver, s.wt.Root(), s.row.Checkpoint, s.row)

	s.True(known, reason)
	s.Equal([]string{"a.go"}, landed)
}

func (s *landedSuite) contentLanded() int {
	driver, why := resolveDriver(s.T().Context(), s.wt.Root())
	s.Require().NotNil(driver, why)
	head, err := driver.FindCommit(s.T().Context(), s.wt.Root(), "")
	s.Require().NoError(err)
	target, err := driver.FindCommit(s.T().Context(), s.repo.Root(), "")
	s.Require().NoError(err)
	paths, _ := contentLanded(s.T().Context(), driver, s.row, head, s.repo.Root(), target)
	return paths
}

func (s *landedSuite) TestADeletionOnBothSidesHasLanded() {
	s.wt.Git("rm", "-q", "out.txt")
	s.wt.Git("commit", "-q", "-m", "drop out")
	s.repo.Git("rm", "-q", "out.txt")
	s.repo.Git("commit", "-q", "-m", "squash")

	s.Equal(1, s.contentLanded())
}

func (s *landedSuite) TestAnUncommittedDeletionHasNotLanded() {
	s.wt.Git("rm", "-q", "out.txt")
	s.repo.Git("rm", "-q", "out.txt")
	s.repo.Git("commit", "-q", "-m", "squash")

	s.Zero(s.contentLanded())
}

func (s *landedSuite) TestALineThatDoesNotResolveBroughtNothingIn() {
	s.commitOwn("a.go", "package a // own\n")
	s.row.DependsOn = []string{"no-such-branch"}
	driver, why := resolveDriver(s.T().Context(), s.wt.Root())
	s.Require().NotNil(driver, why)

	landed, known, reason := landedSince(s.T().Context(), driver, s.wt.Root(), s.row.Checkpoint, s.row)

	s.True(known, reason)
	s.Equal([]string{"a.go"}, landed)
}

// baseMergeSuite pins which derived checks a job owes after it merges the base. The job's
// branch holds one commit from before its checkpoint, so a.go differs on both sides.
type baseMergeSuite struct {
	suite.Suite
	repo *testkit.Repo
	wt   *testkit.Repo
	row  job.Job
}

func TestBaseMerge(t *testing.T) { suite.Run(t, new(baseMergeSuite)) }

const baseMergeSubject = "Merge remote-tracking branch 'origin/main' into job"

func (s *baseMergeSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{
		"a.go": "one\ntwo\nthree\nfour\nfive\nsix\nseven\n", "b.go": "package b\n", "MAGUS.md": "seed\n",
	})
	s.wt = s.repo.AddWorktree("job")
	checkpoint := s.wt.Commit("earlier work", map[string]string{"a.go": "ONE\ntwo\nthree\nfour\nfive\nsix\nseven\n"})
	s.repo.Commit("main moves", map[string]string{
		"a.go": "one\ntwo\nthree\nfour\nfive\nsix\nSEVEN\n", "b.go": "package b // main\n",
	})
	s.publish(s.repo.Head())
	derived := job.Postcondition{ID: "derived", Derived: true, Check: fixtureCheck(types.LeaseCheck{Target: "go::go-test", Project: ".", Args: []string{"./."}})}
	declared := job.Postcondition{ID: "declared", Check: fixtureCheck(types.LeaseCheck{Target: "vet", Project: "."})}
	s.row = job.Job{
		ID: "job", Created: 1, Paths: job.Paths{Write: []string{"a.go", "b.go", "c.go", "MAGUS.md"}},
		Checkpoint: checkpoint, CheckoutRoot: s.wt.Root(), Worktree: &job.Worktree{Root: s.wt.Root()},
		Postconditions: []job.Postcondition{derived.Resolve(), declared.Resolve()},
	}
}

// publish moves the base ref, as a fetch does.
func (s *baseMergeSuite) publish(rev string) {
	s.repo.Git("update-ref", "refs/remotes/origin/main", rev)
}

func (s *baseMergeSuite) observe() Observed {
	seen, err := CheckpointObserver(s.repo.Root(), nil)(s.T().Context(), s.row)
	s.Require().NoError(err)
	return seen
}

func (s *baseMergeSuite) result(changed ...string) job.Result {
	return job.Result{Job: s.row.ID, ChangedPaths: changed}
}

func (s *baseMergeSuite) grade(seen Observed, rep job.Result) Status {
	generated := func(p string) bool { return p == "MAGUS.md" }
	seen.TestSelection = goCheckSelection
	seen.changedFiles = rowFiles(s.wt.Root(), seen, rep, generated)
	seen.sources, seen.sourcesKnown = changedSources(s.wt.Root(), s.row, seen, rep, generated)
	return VerifyGates(s.row, rep, job.CapturedRun{}, nil, []job.Job{s.row}, seen)
}

func (s *baseMergeSuite) verified(got Status, id string) bool {
	i := slices.IndexFunc(got.Gates, func(g job.VerificationStatus) bool { return g.ID == id })
	s.Require().GreaterOrEqual(i, 0)
	return got.Gates[i].Verified
}

func (s *baseMergeSuite) owes(changed ...string) bool {
	return !s.verified(s.grade(s.observe(), s.result(changed...)), "derived")
}

func (s *baseMergeSuite) TestAPureMergeOfTheBaseOwesNoDerivedRun() {
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")

	got := s.grade(s.observe(), s.result("a.go", "b.go"))

	s.True(s.verified(got, "derived"), "%v", got.Violations)
	s.Contains(strings.Join(got.Notes, "\n"), `postcondition "derived" owes no run`)
	s.False(s.verified(got, "declared"), "a check its author declared stays owed")
}

func (s *baseMergeSuite) TestARegeneratedFileAloneOwesNoDerivedRun() {
	s.wt.Commit("regenerate", map[string]string{"MAGUS.md": "fresh\n"})

	s.False(s.owes("MAGUS.md"))
}

func (s *baseMergeSuite) TestTheJobsOwnEditIsOwed() {
	s.wt.Commit("own", map[string]string{"c.go": "package c\n"})

	s.True(s.owes("c.go"))
}

func (s *baseMergeSuite) TestADeletedSourceIsOwed() {
	s.wt.Git("rm", "-q", "b.go")
	s.wt.Git("commit", "-q", "-m", "drop b")

	s.True(s.owes("b.go"))
}

func (s *baseMergeSuite) TestAnEditHiddenInTheMergeIsOwed() {
	s.wt.Git("merge", "-q", "--no-ff", "--no-commit", "origin/main")
	s.wt.Commit(baseMergeSubject, map[string]string{"c.go": "package c // hidden\n"})

	s.True(s.owes("a.go", "b.go"), "the result need not name the file for it to count")
}

func (s *baseMergeSuite) TestAMergedFileEditedByHandIsOwed() {
	s.wt.Git("merge", "-q", "--no-ff", "--no-commit", "origin/main")
	s.wt.Commit(baseMergeSubject, map[string]string{"a.go": "ONE\ntwo\nthree\nhand\nfive\nsix\nSEVEN\n"})

	s.True(s.owes("a.go", "b.go"))
}

func (s *baseMergeSuite) TestACommitNamedAsAMergeIsOwed() {
	s.wt.Commit(baseMergeSubject, map[string]string{"b.go": "package b // main\n"})

	s.True(s.owes("b.go"), "one parent is no merge, whatever its message says")
}

func (s *baseMergeSuite) TestAMergeOfABranchOutsideTheBaseIsOwed() {
	other := s.repo.AddWorktree("other")
	other.Commit("unmerged", map[string]string{"c.go": "package c\n"})
	s.wt.Git("merge", "-q", "--no-ff", "-m", baseMergeSubject, "other")

	s.True(s.owes("c.go"))
}

func (s *baseMergeSuite) TestABaseHoldingTheMergeItselfProvesNothing() {
	other := s.repo.AddWorktree("other")
	other.Commit("unmerged", map[string]string{"c.go": "package c\n"})
	s.wt.Git("merge", "-q", "--no-ff", "-m", baseMergeSubject, "other")
	s.publish(s.wt.Head())

	s.True(s.owes("c.go"))
}

func (s *baseMergeSuite) TestAnEditAfterTheMergeIsOwed() {
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")
	s.wt.Commit("after", map[string]string{"b.go": "package b // after\n"})

	s.True(s.owes("b.go"))
}

func (s *baseMergeSuite) TestAnUncommittedEditIsOwed() {
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")
	s.wt.Write("b.go", "package b // unsaved\n")

	s.True(s.owes("a.go"))
}

func (s *baseMergeSuite) TestAConflictResolvedByHandIsOwed() {
	s.repo.Commit("conflicting", map[string]string{"a.go": "uno\ntwo\nthree\nfour\nfive\nsix\nSEVEN\n"})
	s.publish(s.repo.Head())
	s.wt.Git("merge", "-q", "-X", "ours", "--no-ff", "--no-commit", "origin/main")
	s.wt.Commit(baseMergeSubject, nil)

	s.True(s.owes("a.go", "b.go"), "a side-picking strategy is not git's plain result")
}

func (s *baseMergeSuite) TestAConflictSettledAsOneParentIsNotOwed() {
	s.repo.Commit("conflicting", map[string]string{"a.go": "uno\ntwo\nthree\nfour\nfive\nsix\nSEVEN\n"})
	s.publish(s.repo.Head())
	s.wt.Git("merge", "-q", "-X", "ours", "--no-ff", "--no-commit", "origin/main")
	s.wt.Git("checkout", "origin/main", "--", "a.go")
	s.wt.Git("commit", "-q", "-m", baseMergeSubject)

	s.False(s.owes("a.go", "b.go"))
}

func (s *baseMergeSuite) TestAnUnknownChangeIsOwed() {
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")
	seen := s.observe()
	seen.ChangedKnown = false

	s.False(s.verified(s.grade(seen, s.result("a.go")), "derived"))
}

func (s *baseMergeSuite) TestADiffFromTheReportedBaseIsOwed() {
	s.wt.Commit("own", map[string]string{"c.go": "package c\n"})
	s.row.Checkpoint, s.row.ReportedBase = strings.Repeat("0", 40), s.wt.Head()
	s.wt.Write("MAGUS.md", "fresh\n")

	s.True(s.owes("MAGUS.md"), "the holder named the revision the diff starts from")
}

func (s *baseMergeSuite) TestAResultClaimingNothingIsOwed() {
	s.False(s.verified(s.grade(s.observe(), s.result()), "derived"), "a job still running has not shown what it changed")
}

func (s *baseMergeSuite) TestAnotherCheckoutsDiffIsOwed() {
	seen := s.observe()
	s.row.CheckoutRoot = s.T().TempDir() + "/gone"

	s.False(s.verified(s.grade(seen, s.result("MAGUS.md")), "derived"))
}

func (s *baseMergeSuite) TestAFiledRunIsStillGraded() {
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")
	rep := s.result("a.go", "b.go")
	rep.VerificationEvidence = []job.VerificationEvidence{{GateID: "derived", OutputRef: "out1"}}

	s.False(s.verified(s.grade(s.observe(), rep), "derived"), "a ref nobody recorded is not waved through")
}

func (s *baseMergeSuite) TestAnUnreadableBaseOwesEveryRunAndSaysWhy() {
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")
	s.repo.Git("update-ref", "-d", "refs/remotes/origin/main")

	got := s.grade(s.observe(), s.result("a.go", "b.go"))

	s.False(s.verified(got, "derived"))
	s.Contains(strings.Join(got.Notes, "\n"), "counts as the job's own")
}

func (s *baseMergeSuite) TestARowWithNoCheckoutOfItsOwnIsOwed() {
	seen := s.observe()
	s.row.CheckoutRoot = ""

	s.False(s.verified(s.grade(seen, s.result("MAGUS.md")), "derived"))
}

// waited files a result citing no run and returns what the waiter decides.
func (s *baseMergeSuite) waited(changed ...string) Status {
	s.row.Postconditions = s.row.Postconditions[:1]
	s.row.State, s.row.Registered = job.StateRunning, 1
	loc := declared(s.T(), s.row)
	result := s.result(changed...)
	none := func(context.Context, string) (job.CapturedRun, error) { return job.CapturedRun{}, nil }
	_, err := Exit(s.T().Context(), boundStore(loc, s.row.ID), s.row.ID, &result, none)
	s.Require().NoError(err)
	status, err := Wait(s.T().Context(), NewStore(loc), s.row.ID, nil, nil, CheckpointObserver(s.repo.Root(), nil), nil)
	s.Require().NoError(err)
	return status
}

func (s *baseMergeSuite) TestAWaiterAcceptsAPureMergeWithNoRun() {
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")

	got := s.waited("a.go", "b.go")

	s.True(got.Verified, "%v", got.Violations)
}

func (s *baseMergeSuite) TestAWaiterRefusesAnEditHiddenInTheMerge() {
	s.wt.Git("merge", "-q", "--no-ff", "--no-commit", "origin/main")
	s.wt.Commit(baseMergeSubject, map[string]string{"c.go": "package c // hidden\n"})

	got := s.waited("a.go", "b.go", "c.go")

	s.False(got.Verified)
	s.Contains(strings.Join(got.Violations, "\n"), `postcondition "derived"`)
}

func (s *baseMergeSuite) TestABranchPartedFromHeadOwesEveryRunAndSaysWhy() {
	s.wt.Git("checkout", "-q", "--detach")
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")

	got := s.grade(s.observe(), s.result("a.go", "b.go"))

	s.False(s.verified(got, "derived"))
	s.Contains(strings.Join(got.Notes, "\n"), "branch job stands at")
}

func (s *baseMergeSuite) TestARunFromBeforeTheMergeStillStandsForTheJobsOwnFile() {
	s.wt.Commit("own", map[string]string{"c.go": "package c\n"})
	run := job.CapturedRun{Found: true, Ref: "out1", Revision: s.wt.Head(), TimestampMs: 1}
	s.wt.Git("merge", "-q", "--no-edit", "origin/main")

	stale := staleRuns(s.T().Context(), s.wt.Root(), s.observe(), s.result("c.go"), func(string) bool { return false }, run)

	s.Empty(stale)
}

// overlapFixture is two checkouts of one repository, job a taken in root and job b in
// other.
type overlapFixture struct {
	root, other string
	driver      *typestest.MockVCSDriver
	rows        []job.Job
}

func newOverlapFixture(t *testing.T) overlapFixture {
	t.Helper()
	f := overlapFixture{root: t.TempDir(), other: t.TempDir(), driver: typestest.NewMockVCSDriver(t)}
	f.rows = []job.Job{
		{ID: "a", Checkpoint: "reva", Paths: job.Paths{Write: []string{"api"}}, State: job.StateRunning, CheckoutRoot: f.root},
		{ID: "b", Checkpoint: "revb+digest", Paths: job.Paths{Write: []string{"api/x.go"}}, State: job.StateRunning, CheckoutRoot: f.other},
	}
	return f
}

// region is a region git placed in decl, or, with no decl, one no driver could place.
func region(path, decl string, side job.RegionSide) job.RegionChange {
	r := job.RegionChange{File: job.FileChange{Path: path}, Side: side, Lines: [2]int{1, 2}, Declaration: decl}
	if decl != "" {
		r.Driver = "golang"
	}
	return r
}

func TestOverlapFootprints(t *testing.T) {
	t.Parallel()

	// Each job's diff since its checkpoint, as ChangedFiles reports it and Regions is asked
	// to refine.
	changed := []string{"api/x.go", "api/y.go", "api/notes.txt"}
	files := []job.FileChange{{Path: "api/x.go"}, {Path: "api/y.go"}, {Path: "api/notes.txt"}}
	declined := &types.VCSUnsupportedError{VCS: "git", Capability: types.CapRegionReporter}
	for _, tc := range []struct {
		name       string
		a, b       []job.RegionChange
		regionsErr error
		untakenB   bool
		askA, askB bool
		want       job.OverlapFootprint
	}{
		{
			name: "disjoint",
			a:    []job.RegionChange{region("api/x.go", "func X() {", job.RegionNew)},
			b:    []job.RegionChange{region("api/x.go", "func Y() {", job.RegionNew)},
			askA: true, askB: true,
			want: job.OverlapFootprint{Verdict: job.FootprintDisjoint},
		},
		{
			name: "shared",
			a: []job.RegionChange{
				region("api/x.go", "func X() {", job.RegionNew),
				region("api/notes.txt", "", job.RegionNew),
				region("api/y.go", "func Z() {", job.RegionNew),
			},
			b: []job.RegionChange{
				region("api/y.go", "func Z() {", job.RegionNew),
				region("api/x.go", "func X() {", job.RegionNew),
				region("api/x.go", "func X() {", job.RegionNew),
				region("api/notes.txt", "", job.RegionNew),
			},
			askA: true, askB: true,
			want: job.OverlapFootprint{Verdict: job.FootprintShared, Shared: []string{"api/notes.txt", "api/x.go#func X() {", "api/y.go#func Z() {"}},
		},
		{
			name: "deletions from one declaration share it",
			a:    []job.RegionChange{region("api/x.go", "func X() {", job.RegionOld)},
			b:    []job.RegionChange{region("api/x.go", "func X() {", job.RegionOld)},
			askA: true, askB: true,
			want: job.OverlapFootprint{Verdict: job.FootprintShared, Shared: []string{"api/x.go#func X() {"}},
		},
		{
			name: "a deletion and an edit of one declaration share it",
			a:    []job.RegionChange{region("api/x.go", "func X() {", job.RegionOld)},
			b:    []job.RegionChange{region("api/x.go", "func X() {", job.RegionNew)},
			askA: true, askB: true,
			want: job.OverlapFootprint{Verdict: job.FootprintShared, Shared: []string{"api/x.go#func X() {"}},
		},
		{
			name: "a region no driver placed covers its whole file",
			a:    []job.RegionChange{region("api/x.go", "", job.RegionNew)},
			b: []job.RegionChange{
				region("api/x.go", "func Y() {", job.RegionNew),
				region("api/y.go", "func Z() {", job.RegionNew),
			},
			askA: true, askB: true,
			want: job.OverlapFootprint{Verdict: job.FootprintShared, Shared: []string{"api/x.go#func Y() {"}},
		},
		{
			name:     "checkout missing",
			a:        []job.RegionChange{region("api/x.go", "func X() {", job.RegionNew)},
			untakenB: true,
			askA:     true,
			want:     job.OverlapFootprint{Verdict: job.FootprintUnknown, Reason: "b: no checkout of this repository has taken b"},
		},
		{
			name:       "capability declined",
			regionsErr: declined,
			askA:       true, askB: true,
			want: job.OverlapFootprint{Verdict: job.FootprintUnknown,
				Reason: "a: git does not report changed regions (RegionReporter); b: git does not report changed regions (RegionReporter)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOverlapFixture(t)
			if tc.untakenB {
				f.rows[1].CheckoutRoot = ""
			}
			// Each holder's branch has its checkpoint, so the merge base is the checkpoint.
			if tc.askA {
				f.driver.EXPECT().FindCommit(mock.Anything, f.root, "").Return(types.Commit{ID: "heada"}, nil)
				f.driver.EXPECT().MergeBase(mock.Anything, f.root, "heada", "reva").Return("reva", true, nil)
				f.driver.EXPECT().ChangedFiles(mock.Anything, f.root, "reva").Return(changed, nil)
				f.driver.EXPECT().Regions(mock.Anything, f.root, "reva", files).Return(tc.a, tc.regionsErr)
			}
			if tc.askB {
				f.driver.EXPECT().FindCommit(mock.Anything, f.other, "").Return(types.Commit{ID: "headb"}, nil)
				f.driver.EXPECT().MergeBase(mock.Anything, f.other, "headb", "revb").Return("revb", true, nil)
				f.driver.EXPECT().ChangedFiles(mock.Anything, f.other, "revb").Return(changed, nil)
				f.driver.EXPECT().Regions(mock.Anything, f.other, "revb", files).Return(tc.b, tc.regionsErr)
			}
			overlaps := []job.Overlap{{JobA: "a", JobB: "b", PathsA: []string{"api"}, PathsB: []string{"api/x.go"}}}

			got := OverlapFootprints(t.Context(), f.driver, f.rows, overlaps)

			assert.Equal(t, []job.Overlap{{
				JobA: "a", JobB: "b", PathsA: []string{"api"}, PathsB: []string{"api/x.go"}, Footprint: &tc.want,
			}}, got)
		})
	}
}

func TestOverlapFootprintsWithNoVCS(t *testing.T) {
	t.Parallel()

	rows := []job.Job{{ID: "a", Checkpoint: "reva", CheckoutRoot: "/repo"}, {ID: "b"}}
	overlaps := []job.Overlap{{JobA: "a", JobB: "b"}}
	got := OverlapFootprints(t.Context(), nil, rows, overlaps)

	assert.Equal(t, &job.OverlapFootprint{
		Verdict: job.FootprintUnknown,
		Reason:  "a: no version control answered here; b: b was declared without a checkpoint",
	}, got[0].Footprint)
	assert.Nil(t, overlaps[0].Footprint, "the caller's overlaps are not written through")
}

// MeasureOverlaps is the measurement every door reporting overlaps calls, so it is pinned
// against a real checkout: two jobs taken in one tree whose edit lands in one declaration
// share it, and a list with no overlaps reads no VCS at all.
func TestMeasureOverlaps(t *testing.T) {
	t.Parallel()

	repo := testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "api/x.go": "package api\n\nfunc X() {\n\treturn\n}\n"})
	root := repo.Root()
	rev := repo.Head()
	require.NoError(t, os.WriteFile(filepath.Join(root, "api", "x.go"), []byte("package api\n\nfunc X() {\n\tpanic(1)\n}\n"), 0o644))
	rows := []job.Job{
		{ID: "a", State: job.StateRunning, Checkpoint: rev, CheckoutRoot: root, Paths: job.Paths{Write: []string{"api"}}},
		{ID: "b", State: job.StateRunning, Checkpoint: rev, CheckoutRoot: root, Paths: job.Paths{Write: []string{"api/x.go"}}},
	}
	overlaps := job.NewList(rows).Overlaps
	require.Len(t, overlaps, 1)

	got := MeasureOverlaps(t.Context(), root, rows, overlaps)

	require.NotNil(t, got[0].Footprint)
	assert.Equal(t, &job.OverlapFootprint{
		Verdict: job.FootprintShared,
		Shared:  []string{"api/x.go#func X() {"},
	}, got[0].Footprint, got[0].Footprint.Reason)
	assert.Empty(t, MeasureOverlaps(t.Context(), "/nonexistent", rows, nil))
}

// Report measures the footprint of an overlap between two rows still being worked and
// leaves one with a stale row unmeasured, saying why, in the order the overlaps were
// derived: each footprint reads its holders' diffs, and on a store of abandoned rows
// measuring them all held `magus ls jobs` for minutes.
func TestReportReadsEndedRowsOnlyWhenAsked(t *testing.T) {
	const now = int64(100_000)
	s, _ := sweepStore(t, now, 2*time.Hour)
	plant(t, s,
		job.Job{ID: "live", State: job.StateRunning, Registered: now, Created: now, Updated: now, DependsOn: []string{"dep"}},
		job.Job{ID: "dep", State: job.StatePass, Created: now, Updated: now},
		job.Job{ID: "done", State: job.StateNoReturn, Created: now, Updated: now})
	ids := func(list job.List) []string {
		out := make([]string, len(list.Jobs))
		for i, row := range list.Jobs {
			out[i] = row.ID
		}
		return out
	}

	live, err := s.Report(t.Context(), now, 2*time.Hour)
	require.NoError(t, err)
	all, err := s.Report(t.Context(), now, 2*time.Hour, job.IncludingEnded())
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"live", "dep"}, ids(live), "an ended row stays only while a live row names it")
	assert.ElementsMatch(t, []string{"live", "dep", "done"}, ids(all))
}

func TestReportSkipsFootprintsOfStaleRows(t *testing.T) {
	t.Parallel()

	repo := testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "api/x.go": "package api\n\nfunc X() {\n\treturn\n}\n"})
	root := repo.Root()
	rev := repo.Head()
	require.NoError(t, os.WriteFile(filepath.Join(root, "api", "x.go"), []byte("package api\n\nfunc X() {\n\tpanic(1)\n}\n"), 0o644))
	const now, hour = int64(100_000), int64(3600)
	s, _ := sweepStore(t, now, 2*time.Hour)
	s.root = root
	held := func(id, path string, updated int64) job.Job {
		return job.Job{ID: id, State: job.StateRunning, Checkpoint: rev, CheckoutRoot: root, Paths: job.Paths{Write: []string{path}},
			Registered: updated, Created: updated, Updated: updated}
	}
	plant(t, s, held("old", "api", now-3*hour), held("a", "api", now), held("b", "api/x.go", now))

	list, err := s.Report(t.Context(), now, 2*time.Hour)
	require.NoError(t, err)

	type got struct {
		A, B    string
		Verdict string
		Reason  string
	}
	var overlaps []got
	for _, o := range list.Overlaps {
		require.NotNil(t, o.Footprint, "%s and %s", o.JobA, o.JobB)
		overlaps = append(overlaps, got{o.JobA, o.JobB, o.Footprint.Verdict, o.Footprint.Reason})
	}
	assert.Equal(t, []got{
		{"old", "a", job.FootprintUnknown, "not measured: old or a is stale (jobs.stale_after is 2h0m0s)"},
		{"old", "b", job.FootprintUnknown, "not measured: old or b is stale (jobs.stale_after is 2h0m0s)"},
		{"a", "b", job.FootprintShared, ""},
	}, overlaps)
}

// countingDriver counts the calls a footprint read makes of the driver it wraps.
type countingDriver struct {
	types.VCSDriver
	mu    sync.Mutex
	calls map[string]int
}

func (d *countingDriver) count(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.calls == nil {
		d.calls = map[string]int{}
	}
	d.calls[name]++
}

// take returns the calls counted since the last take.
func (d *countingDriver) take() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	calls := d.calls
	d.calls = nil
	return calls
}

func (d *countingDriver) FindCommit(ctx context.Context, dir, rev string) (types.Commit, error) {
	d.count("FindCommit")
	return d.VCSDriver.FindCommit(ctx, dir, rev)
}

func (d *countingDriver) MergeBase(ctx context.Context, root, a, b string) (string, bool, error) {
	d.count("MergeBase")
	return d.VCSDriver.MergeBase(ctx, root, a, b)
}

func (d *countingDriver) ChangedFiles(ctx context.Context, dir, base string) ([]string, error) {
	d.count("ChangedFiles")
	return d.VCSDriver.ChangedFiles(ctx, dir, base)
}

func (d *countingDriver) Regions(ctx context.Context, root, base string, files []job.FileChange) ([]job.RegionChange, error) {
	d.count("Regions")
	return d.VCSDriver.Regions(ctx, root, base, files)
}

func (d *countingDriver) DirtyFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	d.count("DirtyFiles")
	return d.VCSDriver.DirtyFiles(ctx, dir, paths)
}

func (d *countingDriver) DirtyDiff(ctx context.Context, dir string, paths []string) (string, error) {
	d.count("DirtyDiff")
	return d.VCSDriver.DirtyDiff(ctx, dir, paths)
}

func (d *countingDriver) RegionsConfig(ctx context.Context, root string) (string, error) {
	d.count("RegionsConfig")
	return d.VCSDriver.(regionsConfigReader).RegionsConfig(ctx, root)
}

// gitDriver is a counting driver over root's real git.
func gitDriver(t testing.TB, root string) *countingDriver {
	t.Helper()
	res, err := vcs.Resolve(context.Background(), root, "", types.VCSOptions{})
	require.NoError(t, err)
	return &countingDriver{VCSDriver: res.VCS}
}

const twoFuncs = "package api\n\nfunc X() {\n\treturn\n}\n\nfunc Y() {\n\treturn\n}\n"

// overlapCheckouts is two checkouts of one repository at its first commit, job a taken in
// the first and b in the second, both writing api/x.go.
func overlapCheckouts(t testing.TB) (a, b *testkit.Repo, rows []job.Job, overlaps []job.Overlap) {
	t.Helper()
	a = testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "api/x.go": twoFuncs})
	b = a.AddWorktree("b")
	rev := a.Head()
	rows = []job.Job{
		{ID: "a", State: job.StateRunning, Checkpoint: rev, CheckoutRoot: a.Root(), Paths: job.Paths{Write: []string{"api/x.go"}}, Updated: 1},
		{ID: "b", State: job.StateRunning, Checkpoint: rev, CheckoutRoot: b.Root(), Paths: job.Paths{Write: []string{"api/x.go"}}, Updated: 1},
	}
	overlaps = job.NewList(rows).Overlaps
	require.Len(t, overlaps, 1)
	return a, b, rows, overlaps
}

// An overlap read again over unchanged checkouts reuses each footprint: it probes each
// checkout's HEAD and uncommitted state and diffs nothing. Any change to a checkout's files
// is a miss, and every read, cold or warm, says what a read with no cache says.
func TestOverlapFootprintsReuseAnUnchangedCheckout(t *testing.T) {
	t.Parallel()

	a, b, rows, overlaps := overlapCheckouts(t)
	a.Write("api/x.go", strings.Replace(twoFuncs, "func X() {\n\treturn", "func X() {\n\tpanic(1)", 1))
	b.Write("api/x.go", strings.Replace(twoFuncs, "func Y() {\n\treturn", "func Y() {\n\tpanic(2)", 1))
	driver := gitDriver(t, a.Root())
	ctx := withFootprintCache(t.Context(), footprintCache{dir: t.TempDir(), build: testBuild})
	uncached := func() []job.Overlap {
		got := OverlapFootprints(t.Context(), driver, rows, overlaps)
		driver.take()
		return got
	}

	want := uncached()
	assert.Equal(t, job.FootprintDisjoint, want[0].Footprint.Verdict, want[0].Footprint.Reason)
	assert.Equal(t, want, OverlapFootprints(ctx, driver, rows, overlaps), "cold")
	driver.take()
	assert.Equal(t, want, OverlapFootprints(ctx, driver, rows, overlaps), "warm")
	assert.Equal(t, map[string]int{"FindCommit": 2, "DirtyFiles": 2, "DirtyDiff": 2, "RegionsConfig": 2}, driver.take(),
		"a warm read probes each checkout and diffs nothing")

	b.Write("api/x.go", strings.Replace(twoFuncs, "return", "panic(3)", 2))
	want = uncached()
	assert.Equal(t, job.FootprintShared, want[0].Footprint.Verdict)
	assert.Equal(t, want, OverlapFootprints(ctx, driver, rows, overlaps), "an edit is a miss")
	assert.Positive(t, driver.take()["ChangedFiles"])

	b.Git("commit", "-q", "-am", "b's work")
	want = uncached()
	assert.Equal(t, want, OverlapFootprints(ctx, driver, rows, overlaps), "a commit is a miss")
	assert.Positive(t, driver.take()["ChangedFiles"])

	rows = slices.Clone(rows)
	rows[1].Updated++
	want = uncached()
	assert.Equal(t, want, OverlapFootprints(ctx, driver, rows, overlaps), "a row written again is a miss")
	assert.Positive(t, driver.take()["ChangedFiles"])
}

// Placement reads the repository's funcname patterns, so an edit to one is a miss for a
// row's whole footprint and for the regions of unchanged files alike.
func TestFootprintCacheMissesOnAnEditedFuncname(t *testing.T) {
	t.Parallel()

	a, _, rows, overlaps := overlapCheckouts(t)
	root, rev := a.Root(), a.Head()
	a.Write("api/x.go", strings.Replace(twoFuncs, "func X() {\n\treturn", "func X() {\n\tpanic(1)", 1))
	driver := gitDriver(t, root)
	dir := t.TempDir()
	regionsCtx := withFootprintCache(t.Context(), footprintCache{dir: dir, build: testBuild}.forRow(job.Job{Checkpoint: rev}))
	footprintCtx := withFootprintCache(t.Context(), footprintCache{dir: dir, build: testBuild})
	regions := func(ctx context.Context) Observed { return changedSince(ctx, driver, "", root, rev) }

	before := regions(t.Context())
	require.True(t, before.RegionsKnown, before.RegionsReason)
	beforeOverlap := OverlapFootprints(t.Context(), driver, rows, overlaps)
	assert.Equal(t, before, regions(regionsCtx), "cold")
	assert.Equal(t, beforeOverlap, OverlapFootprints(footprintCtx, driver, rows, overlaps), "cold")
	driver.take()
	assert.Equal(t, before, regions(regionsCtx), "warm")
	OverlapFootprints(footprintCtx, driver, rows, overlaps)
	require.Zero(t, driver.take()["Regions"], "both reads are warm before the edit")

	a.Git("config", "diff.golang.xfuncname", "^func Y.*$")
	after := regions(t.Context())
	require.NotEqual(t, before.Regions, after.Regions, "the pattern places the edit elsewhere")
	afterOverlap := OverlapFootprints(t.Context(), driver, rows, overlaps)
	driver.take()
	assert.Equal(t, after, regions(regionsCtx), "the regions of an unchanged file")
	assert.Equal(t, 1, driver.take()["Regions"])
	assert.Equal(t, afterOverlap, OverlapFootprints(footprintCtx, driver, rows, overlaps), "a row's footprint")
	assert.Positive(t, driver.take()["ChangedFiles"])
}

// Grading reads a dry-run store's footprint cache and writes none, as its report does.
func TestGradeGatesOfADryRunStoreCachesNothing(t *testing.T) {
	t.Parallel()

	for _, dryRun := range []bool{true, false} {
		a, _, rows, _ := overlapCheckouts(t)
		a.Write("api/x.go", strings.Replace(twoFuncs, "return", "panic(1)", 1))
		const now = int64(100_000)
		s, _ := sweepStore(t, now, 2*time.Hour)
		s.root = a.Root()
		for i := range rows {
			rows[i].Registered, rows[i].Created, rows[i].Updated = now, now, now
		}
		plant(t, s, rows...)
		s.dryRun, s.build = dryRun, testBuild

		status, err := GradeGates(t.Context(), s, "a", CheckpointObserver(a.Root(), nil))
		require.NoError(t, err)
		assert.True(t, status.FootprintKnown, status.FootprintReason)
		_, err = os.Stat(footprintsDir(s.path))
		assert.Equal(t, dryRun, errors.Is(err, os.ErrNotExist), "dry run %v", dryRun)
	}
}

const testBuild = "build-a"

// BenchmarkFootprintKeyHash is the cost of starting one cache key, which every lookup pays:
// the build is folded in, never re-read from the executable.
func BenchmarkFootprintKeyHash(b *testing.B) {
	c := footprintCache{dir: "footprints", revision: "abc123", build: testBuild}
	for b.Loop() {
		if _, ok := c.keyHash("footprint", "/checkout", "abc123"); !ok {
			b.Fatal("keyed nothing")
		}
	}
}

// A key carries the build that wrote it, so a rebuilt binary under a long-lived daemon
// misses; a Store that cannot name its build keys nothing.
func TestFootprintCacheKeysOnTheBuild(t *testing.T) {
	t.Parallel()

	repo := testkit.NewRepository(t, map[string]string{"a.go": twoFuncs})
	driver := gitDriver(t, repo.Root())
	row := job.Job{ID: "a", Checkpoint: repo.Head(), CheckoutRoot: repo.Root()}
	files := []job.FileChange{{Path: "a.go"}}
	keys := func(build string) ([2]string, bool) {
		cache := footprintCache{dir: t.TempDir(), build: build}.forRow(row)
		regions, regionsOK := cache.regionsKey(t.Context(), driver, repo.Root(), repo.Head(), files)
		footprint, footprintOK := cache.footprintKey(t.Context(), driver, row)
		require.Equal(t, regionsOK, footprintOK)
		return [2]string{regions, footprint}, regionsOK
	}

	a, ok := keys(testBuild)
	require.True(t, ok)
	again, _ := keys(testBuild)
	assert.Equal(t, a, again, "the same build keys the same")
	b, ok := keys("build-b")
	require.True(t, ok)
	assert.NotEqual(t, a[0], b[0], "regions")
	assert.NotEqual(t, a[1], b[1], "footprint")
	_, ok = keys("")
	assert.False(t, ok, "no build, no key")
}

// A backend that cannot say what configuration its placement reads is never cached: an
// edit to that configuration would answer from an entry placed under the old one.
func TestFootprintCacheKeysNothingForABackendThatHidesItsConfig(t *testing.T) {
	t.Parallel()

	repo := testkit.NewRepository(t, map[string]string{"a.go": twoFuncs})
	hidden := struct{ types.VCSDriver }{gitDriver(t, repo.Root()).VCSDriver}
	cache := footprintCache{dir: t.TempDir(), build: testBuild}.forRow(job.Job{Checkpoint: repo.Head()})
	_, keyed := cache.regionsKey(t.Context(), hidden, repo.Root(), repo.Head(), []job.FileChange{{Path: "a.go"}})
	assert.False(t, keyed)
	_, keyed = cache.footprintKey(t.Context(), hidden, job.Job{ID: "a", Checkpoint: repo.Head(), CheckoutRoot: repo.Root()})
	assert.False(t, keyed)
}

// The attribute files outside the tree pick each file's diff driver, so an edit to either
// one is a miss for the regions and the footprint alike.
func TestFootprintCacheMissesOnAnEditedAttributeFileOutsideTheTree(t *testing.T) {
	t.Parallel()

	repo := testkit.NewRepository(t, map[string]string{"a.go": twoFuncs})
	global := filepath.Join(t.TempDir(), "attributes")
	repo.Git("config", "core.attributesFile", global)
	driver := gitDriver(t, repo.Root())
	cache := footprintCache{dir: t.TempDir(), build: testBuild}.forRow(job.Job{Checkpoint: repo.Head()})
	row := job.Job{ID: "a", Checkpoint: repo.Head(), CheckoutRoot: repo.Root()}
	keys := func() [2]string {
		regions, keyed := cache.regionsKey(t.Context(), driver, repo.Root(), repo.Head(), []job.FileChange{{Path: "a.go"}})
		require.True(t, keyed)
		footprint, keyed := cache.footprintKey(t.Context(), driver, row)
		require.True(t, keyed)
		return [2]string{regions, footprint}
	}

	before := keys()
	assert.Equal(t, before, keys(), "unchanged")
	require.NoError(t, os.MkdirAll(filepath.Join(repo.Root(), ".git", "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(repo.Root(), ".git", "info", "attributes"), []byte("*.go -diff\n"), 0o644))
	local := keys()
	assert.NotEqual(t, before[0], local[0], "info/attributes, regions")
	assert.NotEqual(t, before[1], local[1], "info/attributes, footprint")
	require.NoError(t, os.WriteFile(global, []byte("*.go -diff\n"), 0o644))
	written := keys()
	assert.NotEqual(t, local[0], written[0], "core.attributesFile, regions")
	assert.NotEqual(t, local[1], written[1], "core.attributesFile, footprint")
}

// The regions a diff placed are reused while every changed file holds the content they were
// read from, and read again once one does not.
func TestRegionsSinceReuseUnchangedFiles(t *testing.T) {
	t.Parallel()

	repo := testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "api/x.go": twoFuncs})
	root, rev := repo.Root(), repo.Head()
	repo.Write("api/x.go", strings.Replace(twoFuncs, "func X() {\n\treturn", "func X() {\n\tpanic(1)", 1))
	driver := gitDriver(t, root)
	ctx := withFootprintCache(t.Context(), footprintCache{dir: t.TempDir(), build: testBuild}.forRow(job.Job{Checkpoint: rev}))
	read := func(ctx context.Context) Observed { return changedSince(ctx, driver, "", root, rev) }

	for _, edit := range []string{"", "func Y() {\n\tpanic(2)"} {
		if edit != "" {
			repo.Write("api/x.go", strings.Replace(twoFuncs, "func Y() {\n\treturn", edit, 1))
		}
		want := read(t.Context())
		require.True(t, want.RegionsKnown, want.RegionsReason)
		driver.take()
		assert.Equal(t, want, read(ctx), "cold")
		assert.Equal(t, 1, driver.take()["Regions"])
		assert.Equal(t, want, read(ctx), "warm")
		assert.Zero(t, driver.take()["Regions"], "a warm read places no line")
	}
}

// A cache entry that will not decode, or that answers to another key, is a miss.
func TestFootprintCacheMissesOnABadEntry(t *testing.T) {
	t.Parallel()

	cache := footprintCache{dir: t.TempDir(), revision: "abc123"}
	regions := []job.RegionChange{region("a.go", "func X() {", job.RegionNew)}
	cache.write("k1", regions)
	got, ok := cache.read("k1")
	require.True(t, ok)
	assert.Equal(t, regions, got)

	require.NoError(t, os.WriteFile(cache.entryPath("k1"), []byte("{not json"), 0o644))
	_, ok = cache.read("k1")
	assert.False(t, ok, "unreadable")

	cache.write("k2", regions)
	require.NoError(t, os.Rename(cache.entryPath("k2"), cache.entryPath("k1")))
	_, ok = cache.read("k1")
	assert.False(t, ok, "another key's entry")

	readOnly := cache
	readOnly.readOnly = true
	readOnly.write("k3", regions)
	_, ok = cache.read("k3")
	assert.False(t, ok, "a read-only cache writes nothing")
}

// A dry-run store's report measures as any other and caches nothing.
func TestReportOfADryRunStoreCachesNothing(t *testing.T) {
	t.Parallel()

	for _, dryRun := range []bool{true, false} {
		a, _, rows, _ := overlapCheckouts(t)
		a.Write("api/x.go", strings.Replace(twoFuncs, "return", "panic(1)", 1))
		const now = int64(100_000)
		s, _ := sweepStore(t, now, 2*time.Hour)
		s.root = a.Root()
		for i := range rows {
			rows[i].Registered, rows[i].Created, rows[i].Updated = now, now, now
		}
		plant(t, s, rows...)
		s.dryRun, s.build = dryRun, testBuild

		list, err := s.Report(t.Context(), now, 2*time.Hour)
		require.NoError(t, err)

		require.Len(t, list.Overlaps, 1)
		assert.NotEqual(t, job.FootprintUnknown, list.Overlaps[0].Footprint.Verdict, list.Overlaps[0].Footprint.Reason)
		_, err = os.Stat(footprintsDir(s.path))
		assert.Equal(t, dryRun, errors.Is(err, os.ErrNotExist), "dry run %v", dryRun)
	}
}

// The retention pass drops the cache of every checkpoint no live row declares.
func TestRetentionPrunesFootprintsNoLiveRowNames(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	keep := time.Duration(0)
	s.retain = &keep
	dir := footprintsDir(s.path)
	for _, rev := range []string{"live", "over", "gone"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, revisionDir(rev), "k"), 0o755))
	}
	rows := []job.Job{
		{ID: "a", State: job.StateRunning, Checkpoint: "live+0123", Updated: 1},
		{ID: "b", State: job.StatePass, Checkpoint: "over", Updated: 1},
	}
	// Retained long ago, so this write runs a pass.
	require.NoError(t, s.Rewrite(t.Context(), func(f *job.Rows) error { f.Jobs, f.Retained = rows, 1; return nil }))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	assert.Equal(t, []string{"live"}, left)
}

// benchFiles is how many Go files each benchmark checkout has edited, each in two of its
// declarations: a worker's diff, not a one-line fix.
const benchFiles = 12

// editedCheckouts is overlapCheckouts with benchFiles files edited in each checkout, and the
// changed files of the first.
func editedCheckouts(b *testing.B) (rows []job.Job, overlaps []job.Overlap, root, rev string, files []job.FileChange) {
	b.Helper()
	a, other, rows, _ := overlapCheckouts(b)
	tree := map[string]string{}
	for i := range benchFiles {
		tree[fmt.Sprintf("api/f%d.go", i)] = twoFuncs
	}
	rev = a.Commit("files", tree)
	other.Git("merge", "-q", "--ff-only", rev)
	for i := range benchFiles {
		p := fmt.Sprintf("api/f%d.go", i)
		a.Write(p, strings.Replace(twoFuncs, "return", "panic(1)", 2))
		other.Write(p, strings.Replace(twoFuncs, "func Y() {\n\treturn", "func Y() {\n\tpanic(2)", 1))
		files = append(files, job.FileChange{Path: p})
	}
	for i := range rows {
		rows[i].Checkpoint = rev
		rows[i].Paths.Write = []string{"api/*.go"}
	}
	return rows, job.NewList(rows).Overlaps, a.Root(), rev, files
}

// BenchmarkRegionsSinceWarm places the changed lines of benchFiles edited files: cold reads
// them as every read did before the cache, warm answers from the cache. calls/op is the
// driver calls one read makes.
func BenchmarkRegionsSinceWarm(b *testing.B) {
	rows, _, root, rev, files := editedCheckouts(b)
	driver := gitDriver(b, root)
	cache := withFootprintCache(b.Context(), footprintCache{dir: b.TempDir(), build: testBuild}.forRow(rows[0]))
	if _, ok, why := regionsSince(cache, driver, root, rev, files); !ok {
		b.Fatal(why)
	}
	for _, tc := range []struct {
		name string
		warm bool
	}{{"cold", false}, {"warm", true}} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			if tc.warm {
				ctx = cache
			}
			driver.take()
			for b.Loop() {
				if _, ok, why := regionsSince(ctx, driver, root, rev, files); !ok {
					b.Fatal(why)
				}
			}
			reportCalls(b, driver.take())
		})
	}
}

// BenchmarkOverlapFootprintsWarm measures one overlap between two checkouts that each edited
// benchFiles files, as `magus ls jobs` does: cold diffs both as every read did before the
// cache, warm probes each checkout and reuses its footprint.
func BenchmarkOverlapFootprintsWarm(b *testing.B) {
	rows, overlaps, root, _, _ := editedCheckouts(b)
	require.Len(b, overlaps, 1)
	driver := gitDriver(b, root)
	cache := withFootprintCache(b.Context(), footprintCache{dir: b.TempDir(), build: testBuild})
	if got := OverlapFootprints(cache, driver, rows, overlaps); got[0].Footprint.Verdict == job.FootprintUnknown {
		b.Fatal(got[0].Footprint.Reason)
	}
	for _, tc := range []struct {
		name string
		warm bool
	}{{"cold", false}, {"warm", true}} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			if tc.warm {
				ctx = cache
			}
			driver.take()
			for b.Loop() {
				OverlapFootprints(ctx, driver, rows, overlaps)
			}
			reportCalls(b, driver.take())
		})
	}
}

func reportCalls(b *testing.B, calls map[string]int) {
	total := 0
	for _, n := range calls {
		total += n
	}
	b.ReportMetric(float64(total)/float64(b.N), "calls/op")
}
