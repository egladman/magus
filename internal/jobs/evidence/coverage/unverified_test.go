package coverage

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
)

// ReadSuite pins which changed files a read leaves unverified, over a real git repository
// and the output store beside it.
type ReadSuite struct {
	suite.Suite
	repo   *testkit.Repo
	base   string
	ws     types.WorkspaceRepository
	lines  []cache.Coverage
	proofs []verdict
}

func TestReadSuite(t *testing.T) { suite.Run(t, new(ReadSuite)) }

func (s *ReadSuite) SetupTest() {
	testkit.Isolate(s.T())
	s.repo = testkit.NewRepository(s.T(), map[string]string{".gitignore": ".magus/\n", "a.go": "package a\n", "b.go": "package a\n"})
	s.base = s.repo.Head()
	s.lines = nil
	s.proofs = nil
	project := &types.Project{
		Path: ".", Sources: []types.Glob{{Pattern: "**/*.go"}, {Pattern: "LICENSE"}},
		MagusfileTargets: []string{"test", "generate", "lint", "build", "vet"},
		// build declares no inputs: its runs read only the paths their commands name.
		TargetInputs: map[string][]types.InputRef{
			"test": {{Glob: "**/*.go"}}, "lint": {{Glob: "**/*.go"}}, "vet": {{Glob: "**/*.go"}},
			"generate": {{Glob: "**/*.go"}},
		},
		TargetOutputs: map[string][]types.OutputRef{"generate": {{Glob: "gen/*.jsonl"}}},
	}
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().All().Return([]*types.Project{project}).Maybe()
	ws.EXPECT().Get(".").Return(project).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	s.ws = ws
}

// record adds one coverage line for a run of target at revision, shaped by edit. Its args
// name paths in the repository's tree as it stands, as a run there would record them.
func (s *ReadSuite) record(target, revision string, edit func(*cache.Coverage)) {
	d := cache.Coverage{
		Ref: fmt.Sprintf("out%04d", len(s.lines)), Project: ".", Target: target, Revision: revision,
		TimestampMs: time.Now().UnixMilli() + int64(len(s.lines)),
	}
	if edit != nil {
		edit(&d)
	}
	d.Named = cache.NamedPaths(s.repo.Root(), d.Project, d.ExtraArgs)
	s.lines = append(s.lines, d)
}

// store writes the recorded lines to a coverage store and returns its directory.
func (s *ReadSuite) store() string {
	dir := s.T().TempDir()
	var body []byte
	for _, d := range s.lines {
		line, err := json.Marshal(d)
		s.Require().NoError(err)
		body = append(append(body, line...), '\n')
	}
	s.Require().NoError(os.WriteFile(filepath.Join(dir, cache.CoverageFile), body, 0o644))
	return dir
}

// benchTree is a workspace whose root and internal/ list 300 entries, ten of those
// packages listing 300 files. It returns the root and the files, slash-separated.
func benchTree(b *testing.B) (root string, files []string) {
	b.Helper()
	root = realPath(b.TempDir())
	write := func(rel string) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 299 {
		write(fmt.Sprintf("entry%03d", i))
	}
	for pkg := range 300 {
		if pkg >= 10 {
			write(fmt.Sprintf("internal/pkg%03d/doc.go", pkg))
			continue
		}
		for f := range 300 {
			rel := fmt.Sprintf("internal/pkg%03d/file%03d.go", pkg, f)
			write(rel)
			files = append(files, rel)
		}
	}
	return root, files
}

// BenchmarkCoverageIndexAtScale indexes 20000 recorded runs holding 1750 distinct args.
// path-args names a file in each and name-args names none. Each line carries the paths its
// run named, so neither reads the disk.
func BenchmarkCoverageIndexAtScale(b *testing.B) {
	const recorded, distinct, revisions = 20000, 1750, 648
	root, files := benchTree(b)
	project := &types.Project{
		Path: ".", MagusfileTargets: []string{"test"},
		TargetInputs: map[string][]types.InputRef{"test": {{Glob: "**/*.go"}}},
	}
	ws := typestest.NewMockWorkspaceRepository(b)
	ws.EXPECT().All().Return([]*types.Project{project}).Maybe()
	ws.EXPECT().Get(".").Return(project).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	declared := types.IndexTargetPolicies(ws)

	for _, tc := range []struct {
		name string
		args func(i int) []string
		// named is how many distinct paths the args name.
		named int
	}{
		{"path-args", func(i int) []string { return []string{"./" + files[i]} }, distinct},
		{"name-args", func(i int) []string { return []string{"-run", fmt.Sprintf("Test%d", i)} }, 0},
	} {
		resolved := make([]*jobtypes.ArgPaths, distinct)
		for i := range resolved {
			resolved[i] = cache.NamedPaths(root, ".", tc.args(i))
		}
		runs := make([]cache.Coverage, recorded)
		for i := range runs {
			runs[i] = cache.Coverage{
				Ref: fmt.Sprintf("out%05d", i), Project: ".", Target: "test", TimestampMs: int64(recorded - i),
				Revision: fmt.Sprintf("%040d", i%revisions), ExtraArgs: tc.args(i % distinct), Named: resolved[i%distinct],
			}
		}
		b.Run(tc.name, func(b *testing.B) {
			var ev *evidence
			for b.Loop() {
				var err error
				if ev, err = newEvidence(b.Context(), nil, root, root, declared, runs, "head"); err != nil {
					b.Fatal(err)
				}
			}
			named := map[string]bool{}
			for _, f := range ev.footprints {
				for _, n := range f.named {
					named[n] = true
				}
			}
			if len(named) != tc.named {
				b.Fatalf("named %d distinct paths, want %d", len(named), tc.named)
			}
			b.ReportMetric(float64(len(ev.groups)), "groups")
		})
	}
}

// blobID is the id git stores body under.
func blobID(body string) string {
	sum := sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(body), body))
	return hex.EncodeToString(sum[:])
}

// edited shapes a run over uncommitted edits that held each path as bodies says.
func edited(bodies map[string]string) func(*cache.Coverage) {
	return func(d *cache.Coverage) {
		d.Dirty = true
		d.Edited = map[string]string{}
		for rel, body := range bodies {
			d.Edited[rel] = blobID(body)
		}
	}
}

func (s *ReadSuite) input(base, revision string) readInput {
	res, err := vcs.Resolve(s.T().Context(), s.repo.Root(), "", types.VCSOptions{})
	s.Require().NoError(err)
	return readInput{
		Driver: res.VCS, Root: s.repo.Root(), Workspace: s.repo.Root(), Base: base, Revision: revision,
		Declared: func(context.Context) (types.TargetPolicyIndex, error) { return types.IndexTargetPolicies(s.ws), nil },
		Runs:     func() ([]cache.Coverage, error) { return slices.Clone(s.lines), nil },
	}
}

func (s *ReadSuite) read(revision string) types.UnverifiedReport {
	return weigh(s.T().Context(), s.input(s.base, revision))
}

func paths(files []types.UnverifiedFile) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

func (s *ReadSuite) TestACleanPassingRunAtTheRevisionReadsTheFile() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, nil)

	got := s.read(head)
	s.Empty(got.Unknown)
	s.Equal([]string{"a.go"}, got.Changed)
	s.Empty(got.Unverified)
	s.Empty(got.Runs, "no run claims an unverified file")
}

func (s *ReadSuite) TestAReadTimesEachStepOnTheCallClock() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, nil)
	var timed []string
	ctx := jobs.WithCallClock(s.T().Context(), func(name string) func() {
		return func() { timed = append(timed, name) }
	})

	weigh(ctx, s.input(s.base, head))
	s.Equal([]string{callRange, callOpen, callRuns, callIndex, callRevisions}, timed)
}

func (s *ReadSuite) TestAReadOfAnEditTimesTheContentIDs() {
	body := "package a\n\nvar A = 1\n"
	head := s.repo.Commit("change", map[string]string{"a.go": body})
	s.record("test", head, edited(map[string]string{"a.go": body}))
	var timed []string
	ctx := jobs.WithCallClock(s.T().Context(), func(name string) func() {
		return func() { timed = append(timed, name) }
	})

	weigh(ctx, s.input(s.base, head))
	s.Equal([]string{callRange, callOpen, callRuns, callIndex, callRevisions, callIDs}, timed)
}

func (s *ReadSuite) TestOnlyAPassingCleanRunAtAKnownRevisionIsRecorded() {
	named := &jobtypes.ArgPaths{Paths: []string{"a.go"}, Scoped: true}
	run := jobtypes.CapturedRun{Found: true, Ref: "r", Project: ".", Target: "test", Revision: "abc", ExtraArgs: []string{"a.go"}, Named: named}
	got := RecordedRuns([]jobtypes.CapturedRun{
		run,
		{Found: true, Target: "test", Revision: "abc", Failed: true},
		{Found: true, Target: "test", Revision: "abc", Dirty: true},
		{Found: true, Target: "test"},
		{Found: false, Target: "test", Revision: "abc"},
		{Found: true, Revision: "abc"},
	})
	s.Require().Len(got, 1)
	s.Equal(cache.Coverage{Ref: "r", Project: ".", Target: "test", Revision: "abc", ExtraArgs: []string{"a.go"}, Named: named}, got[0])
}

func (s *ReadSuite) TestALineThatRecordsNoNamedPathsCountsForNothing() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, nil)
	s.lines[0].Named = nil

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified), "an old line never reads as unscoped")
	s.Empty(got.Runs)
}

// main gains c.go, then a branch edits a.go and runs `test . -- c.go` at its head. The
// pushing checkout's tree predates c.go and the push did not change it.
func (s *ReadSuite) TestAStaleCheckoutReadsARecordedRunAsScoped() {
	onMain := s.repo.Commit("main", map[string]string{"c.go": "package a\n"})
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"c.go"} })
	pushing := filepath.Join(s.T().TempDir(), "pushing")
	s.repo.Git("worktree", "add", "-q", "--detach", pushing, s.base)
	s.Require().NoFileExists(filepath.Join(pushing, "c.go"))

	got := Open(s.T().Context(), Checkout{
		Dir: pushing, Workspace: pushing, StoreDir: s.store(), VCS: types.VCSOptions{BaseRef: onMain},
		Declared: func(context.Context) (types.TargetPolicyIndex, error) { return types.IndexTargetPolicies(s.ws), nil },
	}, head)
	s.Empty(got.Unknown)
	s.Equal([]string{"a.go"}, got.Changed)
	s.Equal([]string{"a.go"}, paths(got.Unverified), "the run read c.go alone")
}

func (s *ReadSuite) TestACleanRunAtAnOlderRevisionReadsAFileUnchangedSince() {
	older := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n", "b.go": "package a\n\nvar B = 1\n"})
	s.record("test", older, nil)
	head := s.repo.Commit("again", map[string]string{"b.go": "package a\n\nvar B = 2\n"})

	got := s.read(head)
	s.Empty(got.Unknown)
	s.Equal([]string{"b.go"}, paths(got.Unverified), "a.go is unchanged since the run")
}

func (s *ReadSuite) TestACleanRunAtAnOlderRevisionLeavesAFileChangedSinceUnverified() {
	older := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n", "b.go": "package a\n\nvar B = 1\n"})
	s.record("test", older, nil)
	head := s.repo.Commit("again", map[string]string{"b.go": "package a\n\nvar B = 2\n"})

	got := s.read(head)
	// The target that ran over the file comes first, then the magusfile targets that claim it.
	s.Equal([]types.UnverifiedFile{{Path: "b.go", Declared: true, Commands: []string{
		hint.Run.With("test", "."), hint.Run.With("lint", "."), hint.Run.With("vet", "."),
	}}}, got.Unverified)
	s.Require().Len(got.Runs, 1)
	s.Equal([]types.RunEvidence{{
		Ref: got.Runs[0].Ref, Project: ".", Target: "test", Revision: older,
		Claims: []string{"a.go", "b.go"}, Reads: []string{"a.go"},
	}}, got.Runs)
}

func (s *ReadSuite) TestARunOverOtherUncommittedEditsReadsAFileTheTreeHoldsAsCommitted() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, edited(map[string]string{"notes.txt": "uncommitted\n"}))

	got := s.read(head)
	s.Empty(got.Unknown)
	s.Empty(got.Unverified, "a.go held what the commit holds while the run read it")
}

func (s *ReadSuite) TestARunOverAnEditTheCommitDoesNotHoldDoesNotReadTheFile() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, edited(map[string]string{"a.go": "package a\n\nvar A = 2\n"}))

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified))
	s.Require().Len(got.Runs, 1)
	s.True(got.Runs[0].Dirty)
	s.Empty(got.Runs[0].Reads)
}

func (s *ReadSuite) TestAnEditWhoseContentTheRunDidNotNameDoesNotCount() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, func(d *cache.Coverage) {
		d.Dirty = true
		d.Unknown = []string{"a.go"}
	})

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified), "the run saw a.go as content it named no id for")
}

func (s *ReadSuite) TestARunOverUncommittedEditsCountsByContentID() {
	body := "package a\n\nvar A = 1\n"
	head := s.repo.Commit("change", map[string]string{"a.go": body})
	s.record("test", s.base, edited(map[string]string{"a.go": body}))

	got := s.read(head)
	s.Empty(got.Unknown)
	s.Empty(got.Unverified, "the run read, uncommitted, the bytes the commit holds")
}

func (s *ReadSuite) TestAnEditTheTreeLackedCountsForADeletion() {
	s.repo.Git("rm", "-q", "b.go")
	s.repo.Git("commit", "-q", "-m", "drop b")
	head := s.repo.Head()
	s.record("test", s.base, func(d *cache.Coverage) {
		d.Dirty = true
		d.Edited = map[string]string{"b.go": ""}
	})

	got := s.read(head)
	s.Empty(got.Unverified, "the run read a tree without b.go, as the commit holds it")
}

func (s *ReadSuite) TestARunWhoseEditsHaveNoIDsCountsNothing() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, func(d *cache.Coverage) {
		d.Dirty = true
		d.Unidentified = true
	})

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified))
}

func (s *ReadSuite) TestAFailedRunReadsNothingAndIsListedFailed() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, func(d *cache.Coverage) { d.Failed = true })

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified))
	s.Require().Len(got.Runs, 1)
	s.True(got.Runs[0].Failed)
	s.Empty(got.Runs[0].Reads)
}

func (s *ReadSuite) TestARunWithNoRevisionReadsNothing() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", "", nil)

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified), "no revision says what the run read")
}

func (s *ReadSuite) TestARunOfATargetThatDeclaresNoInputsReadsNothingItsCommandDoesNotName() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("build", head, nil)

	got := s.read(head)
	s.Equal([]types.UnverifiedFile{{Path: "a.go", Declared: true, Commands: []string{
		hint.Run.With("test", "."), hint.Run.With("lint", "."), hint.Run.With("vet", "."),
	}}}, got.Unverified, "build is never named: no declaration says a.go is its")
	s.Empty(got.Runs, "build claims no file")
}

func (s *ReadSuite) TestARunOfATargetThatDeclaresNoInputsReadsThePathsItsCommandNames() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n", "b.go": "package a\n\nvar B = 1\n"})
	s.record("build", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"./a.go"} })

	got := s.read(head)
	s.Equal([]string{"b.go"}, paths(got.Unverified))
}

func (s *ReadSuite) TestADotOnATargetThatDeclaresNoInputsNamesNothing() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("build", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"."} })

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified), "`build . -- .` may have done nothing")
}

func (s *ReadSuite) TestAnOptionsValueIsNotANamedPath() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("build", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"-o", "a.go"} })

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified), "a.go is the value of -o")
}

func (s *ReadSuite) TestATrailingEllipsisNamesThePackageAndBelow() {
	head := s.repo.Commit("change", map[string]string{"pkg/a.go": "package pkg\n", "pkg/sub/b.go": "package sub\n", "c.go": "package a\n"})
	s.record("build", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"./pkg/..."} })

	got := s.read(head)
	s.Equal([]string{"c.go"}, paths(got.Unverified))
}

func (s *ReadSuite) TestAGeneratorIsNamedAfterTheTargetsThatDeclareNoOutputs() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("generate", head, func(d *cache.Coverage) { d.Failed = true })

	got := s.read(head)
	s.Require().Len(got.Unverified, 1)
	s.Equal([]string{hint.Run.With("test", "."), hint.Run.With("lint", "."), hint.Run.With("vet", ".")},
		got.Unverified[0].Commands, "three targets that write nothing fill the list, though generate ran")
}

func (s *ReadSuite) TestATargetThatDeclaresOutputsIsNamedWhenItIsTheOnlyReader() {
	head := s.repo.Commit("change", map[string]string{"testdata/a.jsonl": "{}\n"})
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().All().Return([]*types.Project{{
		Path: ".", MagusfileTargets: []string{"test"},
		TargetInputs:  map[string][]types.InputRef{"test": {{Glob: "testdata/**"}}},
		TargetOutputs: map[string][]types.OutputRef{"test": {{Glob: "coverage/*.lcov"}}},
	}}).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	s.ws = ws

	got := s.read(head)
	s.Equal([]types.UnverifiedFile{{Path: "testdata/a.jsonl", Declared: true, Commands: []string{hint.Run.With("test", ".")}}}, got.Unverified)
}

func (s *ReadSuite) TestAPathThatNamesNothingScopesTheRunToNothing() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"./gone"} })

	got := s.read(head)
	s.Equal([]string{"a.go"}, paths(got.Unverified))
	s.Equal([]string{hint.Run.With("test", ".", "--", "a.go")}, got.Unverified[0].Commands[:1])
}

func (s *ReadSuite) TestAnArgSpelledInAnotherCaseNamesNoPath() {
	head := s.repo.Commit("change", map[string]string{"pkg/a.go": "package pkg\n"})
	s.record("test", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"-run", "PKG"} })

	got := s.read(head)
	s.Empty(got.Unverified, "PKG is a test name, not pkg/, so the run read every Go file")
}

func (s *ReadSuite) TestACachedRunCountsAndIsListedCached() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n", "b.go": "package a\n\nvar B = 1\n"})
	s.record("test", head, func(d *cache.Coverage) {
		d.Cached = true
		d.ExtraArgs = []string{"a.go"}
	})

	got := s.read(head)
	s.Equal([]string{"b.go"}, paths(got.Unverified))
	s.Require().Len(got.Runs, 1)
	s.True(got.Runs[0].Cached)
	s.Equal([]string{"a.go"}, got.Runs[0].Reads, "a replay is evidence for the files it names")
}

func (s *ReadSuite) TestAGeneratedOutputIsReadByTheRunThatWroteIt() {
	head := s.repo.Commit("generated", map[string]string{"gen/out.jsonl": "{}\n"})
	s.record("generate:rw", head, nil)

	got := s.read(head)
	s.Empty(got.Unverified)
}

func (s *ReadSuite) TestARunOfATargetWithoutDeclaredOutputsReadsNoOutput() {
	head := s.repo.Commit("generated", map[string]string{"gen/out.jsonl": "{}\n"})
	s.record("test", head, nil)

	got := s.read(head)
	s.Equal([]types.UnverifiedFile{{Path: "gen/out.jsonl", Declared: true, Commands: []string{hint.Run.With("generate", ".")}}}, got.Unverified)
}

func (s *ReadSuite) TestAFileScopedRunReadsOnlyThePathsItNamed() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n", "b.go": "package a\n\nvar B = 1\n"})
	s.record("test", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"a.go"} })

	got := s.read(head)
	s.Require().Len(got.Unverified, 1)
	s.Equal("b.go", got.Unverified[0].Path)
	s.Equal([]string{hint.Run.With("test", ".", "--", "b.go")}, got.Unverified[0].Commands[:1])
}

func (s *ReadSuite) TestAFileNoTargetClaimsHasNoCommand() {
	head := s.repo.Commit("licence", map[string]string{"LICENSE": "MIT\n"})

	got := s.read(head)
	s.Equal([]types.UnverifiedFile{{Path: "LICENSE"}}, got.Unverified)
}

func (s *ReadSuite) TestAReadOverNoProjectsNamesEveryFileWithNoCommand() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, nil)
	in := s.input(s.base, head)
	in.Declared = func(context.Context) (types.TargetPolicyIndex, error) { return types.TargetPolicyIndex{}, nil }

	got := weigh(s.T().Context(), in)
	s.Empty(got.Unknown)
	s.Equal([]types.UnverifiedFile{{Path: "a.go"}}, got.Unverified, "a run of a target no project declares reads nothing")
}

func (s *ReadSuite) TestCommandsNameRunsBeforeMagusfileTargetsAndStopAtThree() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("lint", head, func(d *cache.Coverage) { d.Failed = true })
	s.record("vet", head, func(d *cache.Coverage) { d.Failed = true })

	got := s.read(head)
	s.Require().Len(got.Unverified, 1)
	s.Equal([]string{hint.Run.With("vet", "."), hint.Run.With("lint", "."), hint.Run.With("test", ".")}, got.Unverified[0].Commands)
}

func (s *ReadSuite) TestChangedFilesAreSinceTheMergeBase() {
	s.repo.Git("branch", "trunk")
	s.repo.Git("checkout", "-q", "-b", "topic")
	head := s.repo.Commit("topic", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.repo.Git("checkout", "-q", "trunk")
	s.repo.Commit("trunk", map[string]string{"b.go": "package a\n\nvar B = 1\n"})
	s.repo.Git("checkout", "-q", "topic")

	got := weigh(s.T().Context(), s.input("trunk", head))
	s.Equal(types.UnverifiedReport{
		Revision: head, Base: "trunk", Changed: []string{"a.go"},
		Unverified: []types.UnverifiedFile{{Path: "a.go", Declared: true, Commands: []string{
			hint.Run.With("test", "."), hint.Run.With("lint", "."), hint.Run.With("vet", "."),
		}}},
	}, got)
}

func (s *ReadSuite) TestAPlatformOnlyGoFileNeedsARunLikeAnyOther() {
	head := s.repo.Commit("plan9", map[string]string{"x_plan9.go": "package a\n"})

	got := s.read(head)
	s.Equal([]string{"x_plan9.go"}, paths(got.Unverified), "no run was recorded")
	s.record("test", head, nil)
	s.Empty(s.read(head).Unverified)
}

func (s *ReadSuite) TestAnEndedContextIsUnknownNamingTheStep() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()

	got := weigh(ctx, s.input(s.base, head))
	s.Contains(got.Unknown, fmt.Sprintf("the files `%s` changed since its merge base with `%s` are unread", head[:12], s.base))
	s.Contains(got.Unknown, "context canceled")
	s.Empty(got.Changed)
	s.Empty(got.Unverified)
}

func (s *ReadSuite) TestOpenCountsARunAnotherCheckoutOfTheRepositoryRecorded() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	store := s.T().TempDir()
	line, err := json.Marshal(cache.Coverage{Ref: "out1", Project: ".", Target: "test", Revision: head, TimestampMs: time.Now().UnixMilli(), Named: &jobtypes.ArgPaths{}})
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(filepath.Join(store, cache.CoverageFile), append(line, '\n'), 0o644))
	other := filepath.Join(s.T().TempDir(), "other")
	s.repo.Git("worktree", "add", "-q", "--detach", other, head)

	got := Open(s.T().Context(), Checkout{
		Dir: other, Workspace: other, StoreDir: store, VCS: types.VCSOptions{BaseRef: s.base},
		Declared: func(context.Context) (types.TargetPolicyIndex, error) { return types.IndexTargetPolicies(s.ws), nil },
	}, head)
	s.Empty(got.Unknown)
	s.Equal([]string{"a.go"}, got.Changed)
	s.Empty(got.Unverified, "a run of the same content in another checkout counts")
}

// The pushing checkout's tree is at the base, so the created file is not on its disk. The
// job's checkout ran lint over it at the pushed commit.
func (s *ReadSuite) TestOpenCountsAFileScopedRunOverAFileThePushingTreeLacks() {
	head := s.repo.Commit("create", map[string]string{"pkg/new.go": "package pkg\n"})
	s.record("lint", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"pkg/new.go"} })
	store := s.store()
	pushing := filepath.Join(s.T().TempDir(), "pushing")
	s.repo.Git("worktree", "add", "-q", "--detach", pushing, s.base)
	s.Require().NoFileExists(filepath.Join(pushing, "pkg", "new.go"))

	got := Open(s.T().Context(), Checkout{
		Dir: pushing, Workspace: pushing, StoreDir: store, VCS: types.VCSOptions{BaseRef: s.base},
		Declared: func(context.Context) (types.TargetPolicyIndex, error) { return types.IndexTargetPolicies(s.ws), nil },
	}, head)
	s.Empty(got.Unknown)
	s.Equal([]string{"pkg/new.go"}, got.Changed)
	s.Empty(got.Unverified, "the run named a path the pushed commit holds")
}

// A run at the commit that created a file counts for a later commit that left it as is.
// The pushing checkout's branch never held the file.
func (s *ReadSuite) TestOpenCountsARunAtAnEarlierRevisionOverAFileThePushingTreeLacks() {
	created := s.repo.Commit("create", map[string]string{"pkg/new.go": "package pkg\n"})
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("lint", created, func(d *cache.Coverage) { d.ExtraArgs = []string{"pkg/new.go"} })
	s.record("lint", head, func(d *cache.Coverage) { d.ExtraArgs = []string{"a.go"} })
	store := s.store()
	pushing := filepath.Join(s.T().TempDir(), "pushing")
	s.repo.Git("worktree", "add", "-q", "--detach", pushing, s.base)

	got := Open(s.T().Context(), Checkout{
		Dir: pushing, Workspace: pushing, StoreDir: store, VCS: types.VCSOptions{BaseRef: s.base},
		Declared: func(context.Context) (types.TargetPolicyIndex, error) { return types.IndexTargetPolicies(s.ws), nil },
	}, head)
	s.Empty(got.Unknown)
	s.Equal([]string{"a.go", "pkg/new.go"}, got.Changed)
	s.Empty(got.Unverified)
}

func (s *ReadSuite) TestAnUnreadableCoverageStoreIsUnknown() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	in := s.input(s.base, head)
	in.Runs = func() ([]cache.Coverage, error) { return nil, errors.New("permission denied") }

	got := weigh(s.T().Context(), in)
	s.Equal("the coverage store is unread: permission denied", got.Unknown)
	s.Empty(got.Changed)
}

func (s *ReadSuite) TestUnreadDeclarationsAreUnknown() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	in := s.input(s.base, head)
	in.Declared = func(context.Context) (types.TargetPolicyIndex, error) {
		return types.TargetPolicyIndex{}, errors.New("no magusfile")
	}

	got := weigh(s.T().Context(), in)
	s.Equal("the workspace's declarations are unread, so no target's inputs are known: no magusfile", got.Unknown)
}

func (s *ReadSuite) TestNoChangedFilesReadsNeitherTheWorkspaceNorTheStore() {
	in := s.input(s.base, s.base)
	in.Declared = func(context.Context) (types.TargetPolicyIndex, error) {
		return types.TargetPolicyIndex{}, errors.New("opened")
	}
	in.Runs = func() ([]cache.Coverage, error) { return nil, errors.New("read") }

	got := weigh(s.T().Context(), in)
	s.Empty(got.Unknown)
	s.Empty(got.Changed)
}

// gitCalls puts a git on PATH that logs each argv, one per line, before running the real
// one.
func (s *ReadSuite) gitCalls() func() []string {
	if runtime.GOOS == "windows" {
		s.T().Skip("the logging git is a shell script")
	}
	real, err := exec.LookPath("git")
	s.Require().NoError(err)
	bin := s.T().TempDir()
	calls := filepath.Join(bin, "calls")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec %q \"$@\"\n", calls, real)
	s.Require().NoError(os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755))
	s.T().Setenv("PATH", fmt.Sprintf("%s%c%s", bin, os.PathListSeparator, os.Getenv("PATH")))
	return func() []string {
		b, err := os.ReadFile(calls)
		if os.IsNotExist(err) {
			return nil
		}
		s.Require().NoError(err)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

// A git process per changed file spent a 733-file branch's whole deadline.
func (s *ReadSuite) TestAPushOfManyChangedFilesIsReadInAFewGitProcesses() {
	files := map[string]string{}
	for i := range 400 {
		files[fmt.Sprintf("f%03d.go", i)] = fmt.Sprintf("package a\n\nvar F%d = %d\n", i, i)
	}
	head := s.repo.Commit("many", files)
	s.record("test", head, nil)
	older := s.repo.Commit("older", map[string]string{"f000.go": "package a\n"})
	s.record("lint", older, nil)
	head = s.repo.Commit("again", map[string]string{"f000.go": files["f000.go"]})
	s.record("test", head, nil)
	calls := s.gitCalls()

	got := s.read(head)
	s.Less(len(calls()), 20, "git processes for 400 files at two revisions")
	s.Empty(got.Unknown)
	s.Empty(got.Unverified)
}

// prove reads revision with the proof store on, kept in s.proofs.
func (s *ReadSuite) prove(revision string) types.UnverifiedReport {
	in := s.input(s.base, revision)
	in.Proven = func() ([]verdict, error) { return slices.Clone(s.proofs), nil }
	in.Remember = func(_ context.Context, p verdict) error {
		s.proofs = append(s.proofs, p)
		return nil
	}
	return weigh(s.T().Context(), in)
}

func (s *ReadSuite) TestAPushOverAProvenRevisionWeighsOnlyTheDelta() {
	proven := s.repo.Commit("proven", map[string]string{"a.go": "package a\n\nvar A = 1\n", "b.go": "package a\n\nvar B = 1\n"})
	s.record("test", proven, nil)
	s.Empty(s.prove(proven).Unverified)
	s.Require().Len(s.proofs, 1)
	s.lines = nil

	head := s.repo.Commit("delta", map[string]string{"c.go": "package a\n", "d.go": "package a\n", "e.go": "package a\n"})
	got := s.prove(head)

	s.Equal([]string{"a.go", "b.go", "c.go", "d.go", "e.go"}, got.Changed)
	s.Equal([]string{"c.go", "d.go", "e.go"}, paths(got.Unverified))
}

func (s *ReadSuite) TestAProofDoesNotHoldWhenTheDeclarationsChange() {
	proven := s.repo.Commit("proven", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", proven, nil)
	s.Empty(s.prove(proven).Unverified)
	s.lines = nil
	s.record("test", proven, nil)
	s.ws.All()[0].TargetInputs["test"] = []types.InputRef{{Glob: "sub/**/*.go"}}

	head := s.repo.Commit("other", map[string]string{"c.go": "package a\n"})

	s.Equal([]string{"a.go", "c.go"}, paths(s.prove(head).Unverified), "test no longer claims a.go")
}

func (s *ReadSuite) TestAProofDoesNotCoverAFileChangedAfterIt() {
	proven := s.repo.Commit("proven", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", proven, nil)
	s.Empty(s.prove(proven).Unverified)
	s.lines = nil

	head := s.repo.Commit("edit", map[string]string{"a.go": "package a\n\nvar A = 2\n"})

	s.Equal([]string{"a.go"}, paths(s.prove(head).Unverified))
}

func (s *ReadSuite) TestAnUnknownAnswerIsNeverRemembered() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, nil)
	in := s.input(s.base, head)
	in.Runs = func() ([]cache.Coverage, error) { return nil, errors.New("read") }
	in.Remember = func(_ context.Context, p verdict) error {
		s.proofs = append(s.proofs, p)
		return nil
	}
	s.NotEmpty(weigh(s.T().Context(), in).Unknown)

	s.lines = nil
	s.NotEmpty(s.prove(head).Unverified)
	s.Empty(s.proofs, "neither an unknown answer nor an unverified file is a proof")
}

func (s *ReadSuite) TestTheReadsCountIsBoundedByFootprintsNotRuns() {
	const footprints, files = 40, 2000
	ws := largeWorkspace{byPath: map[string]*types.Project{}}
	for i := range footprints {
		p := &types.Project{
			Path: fmt.Sprintf("p%02d", i), Sources: []types.Glob{{Pattern: "**/*.go"}},
			MagusfileTargets: []string{"test"},
			TargetInputs:     map[string][]types.InputRef{"test": {{Glob: "**/*.go"}}},
		}
		ws.projects = append(ws.projects, p)
		ws.byPath[p.Path] = p
	}
	runs := make([]cache.Coverage, 6000)
	for i := range runs {
		runs[i] = cache.Coverage{Project: ws.projects[i%footprints].Path, Target: "test", Revision: fmt.Sprintf("r%03d", i%50), Named: &jobtypes.ArgPaths{}}
	}
	changed := make([]string, files)
	for k := range changed {
		changed[k] = fmt.Sprintf("p%02d/f%04d.go", k%footprints, k)
	}
	dir := s.T().TempDir()
	driver := typestest.NewMockVCSDriver(s.T())
	driver.On("FindCommit", mock.Anything, dir, "c1").Return(types.Commit{ID: "c1"}, nil)
	driver.On("FindCommit", mock.Anything, dir, mock.Anything).Return(types.Commit{}, os.ErrNotExist)

	ev, err := newEvidence(s.T().Context(), driver, dir, dir, types.IndexTargetPolicies(ws), runs, "c1")
	s.Require().NoError(err)
	s.Require().NoError(ev.readRevisions(s.T().Context(), changed))
	for _, file := range changed {
		ev.covered(file)
	}

	s.LessOrEqual(ev.evaluated, files*footprints)
	s.Positive(ev.evaluated)
}

// revisionSpy answers as a backend that compares one revision at a time, and records each
// revision asked. After budget asks it ends the read.
type revisionSpy struct {
	types.VCSDriver
	cancel context.CancelFunc
	budget int
	asked  []string
}

func (r *revisionSpy) FindCommit(ctx context.Context, dir, rev string) (types.Commit, error) {
	r.asked = append(r.asked, rev)
	if r.budget > 0 && len(r.asked) > r.budget {
		r.cancel()
		return types.Commit{}, ctx.Err()
	}
	return r.VCSDriver.FindCommit(ctx, dir, rev)
}

func (s *ReadSuite) TestARetryAsksOnlyTheRevisionsTheLastReadDidNotFinish() {
	var revisions []string
	for i := range 40 {
		rev := s.repo.Commit(fmt.Sprintf("c%02d", i), map[string]string{"a.go": fmt.Sprintf("package a\n\nvar A = %d\n", i)})
		s.record("test", rev, nil)
		revisions = append(revisions, rev)
	}
	head := s.repo.Commit("last", map[string]string{"a.go": "package a\n\nvar A = 99\n"})
	var kept []answer
	read := func(spy *revisionSpy) readInput {
		in := s.input(s.base, head)
		spy.VCSDriver, in.Driver = in.Driver, spy
		in.Answered = func() ([]answer, error) { return slices.Clone(kept), nil }
		in.Keep = func(_ context.Context, fresh []answer) error {
			kept = append(kept, fresh...)
			return nil
		}
		return in
	}
	ctx, cancel := context.WithCancel(s.T().Context())
	s.NotEmpty(weigh(ctx, read(&revisionSpy{cancel: cancel, budget: 20})).Unknown)
	finished := map[string]bool{}
	for _, a := range kept {
		finished[a.Revision] = true
	}
	s.Require().NotEmpty(finished)

	retry := &revisionSpy{}
	got := weigh(s.T().Context(), read(retry))

	s.Empty(got.Unknown)
	s.Equal([]string{"a.go"}, paths(got.Unverified))
	var unfinished []string
	for _, rev := range retry.asked {
		s.False(finished[rev], "%s was finished", rev)
		if rev != head {
			unfinished = append(unfinished, rev)
		}
	}
	s.Len(unfinished, len(revisions)-len(finished))
}

func (s *ReadSuite) TestNoRevisionIsComparedOnceEveryFileIsCovered() {
	older := s.repo.Commit("older", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", older, nil)
	head := s.repo.Commit("head", map[string]string{"a.go": "package a\n\nvar A = 2\n"})
	s.record("test", head, nil)
	spy := &revisionSpy{}
	in := s.input(s.base, head)
	spy.VCSDriver, in.Driver = in.Driver, spy

	got := weigh(s.T().Context(), in)

	s.Empty(got.Unverified)
	s.Empty(spy.asked)
}

// largeWorkspace answers the two reads evidence reads of a workspace.
type largeWorkspace struct {
	types.WorkspaceRepository
	projects []*types.Project
	byPath   map[string]*types.Project
}

func (w largeWorkspace) All() []*types.Project { return w.projects }

func (w largeWorkspace) Get(path string) *types.Project { return w.byPath[path] }

// largePush is sized like a branch that lapsed the guard's deadline. A
// thousand files meet 1344 runs over twenty projects. A third of the runs
// name a package path.
func largePush(b *testing.B) (largeWorkspace, []cache.Coverage, []string, string) {
	dir := b.TempDir()
	targets := []string{"test", "lint", "build", "generate"}
	ws := largeWorkspace{byPath: map[string]*types.Project{}}
	root := &types.Project{
		Path:             ".",
		Sources:          []types.Glob{{Pattern: "**/*.go"}, {Pattern: "**/*.buzz"}},
		MagusfileTargets: append([]string{string(types.TargetCI)}, targets...),
		TargetInputs: map[string][]types.InputRef{
			"lint":     {{Glob: "**/*.go"}, {Glob: ".golangci.yml"}},
			"generate": {{Glob: "types/**/*.go"}},
		},
		TargetOutputs: map[string][]types.OutputRef{"generate": {{Glob: "gen/*.go"}}},
	}
	ws.projects = append(ws.projects, root)
	for i := range 19 {
		ws.projects = append(ws.projects, &types.Project{
			Path:             fmt.Sprintf("libs/l%02d", i),
			Sources:          []types.Glob{{Pattern: "**/*.go"}, {Pattern: "**/*.md", Except: []string{"CHANGELOG.md"}}},
			MagusfileTargets: targets,
			TargetInputs:     map[string][]types.InputRef{"lint": {{Glob: "**/*.go"}, {Glob: "../../.golangci.yml"}}},
			TargetOutputs:    map[string][]types.OutputRef{"generate": {{Glob: "gen/**"}}},
		})
	}
	for _, p := range ws.projects {
		ws.byPath[p.Path] = p
		for pkg := range 4 {
			if err := os.MkdirAll(filepath.Join(dir, p.Path, fmt.Sprintf("pkg%02d", pkg)), 0o755); err != nil {
				b.Fatal(err)
			}
		}
	}
	runs := make([]cache.Coverage, 1344)
	for i := range runs {
		d := cache.Coverage{
			Project:  ws.projects[i%len(ws.projects)].Path,
			Target:   targets[i%len(targets)],
			Revision: fmt.Sprintf("r%02d", i%16),
			Failed:   i%10 == 0,
		}
		if i%5 == 0 {
			d.Target += ":rw"
		}
		switch i % 3 {
		case 0:
			d.ExtraArgs = []string{"-run", "Push"}
		case 1:
			d.ExtraArgs = []string{fmt.Sprintf("pkg%02d", i%8)}
		}
		d.Named = cache.NamedPaths(dir, d.Project, d.ExtraArgs)
		runs[i] = d
	}
	files := make([]string, 1000)
	for k := range files {
		p := ws.projects[k%len(ws.projects)].Path
		switch k % 7 {
		case 0:
			files[k] = filepath.ToSlash(filepath.Join(p, "gen", fmt.Sprintf("f%04d.go", k)))
		case 1:
			files[k] = filepath.ToSlash(filepath.Join(p, fmt.Sprintf("pkg%02d", k%8), fmt.Sprintf("f%04d.md", k)))
		default:
			files[k] = filepath.ToSlash(filepath.Join(p, fmt.Sprintf("pkg%02d", k%8), fmt.Sprintf("f%04d.go", k)))
		}
	}
	return ws, runs, files, dir
}

// BenchmarkEvidenceWeighsALargePush weighs each changed file as
// weigh does. The repository holds the commit and no run's
// revision, so the rest measures matching files to runs.
func BenchmarkEvidenceWeighsALargePush(b *testing.B) {
	ws, runs, files, dir := largePush(b)
	driver := typestest.NewMockVCSDriver(b)
	driver.On("FindCommit", mock.Anything, dir, "c1").Return(types.Commit{ID: "c1"}, nil)
	driver.On("FindCommit", mock.Anything, dir, mock.Anything).Return(types.Commit{}, os.ErrNotExist)
	ctx := b.Context()
	declared := types.IndexTargetPolicies(ws)
	for b.Loop() {
		ev, err := newEvidence(ctx, driver, dir, dir, declared, runs, "c1")
		if err != nil {
			b.Fatal(err)
		}
		if err := ev.readRevisions(ctx, files); err != nil {
			b.Fatal(err)
		}
		for _, file := range files {
			if !ev.covered(file) {
				ev.wouldCover(file)
			}
		}
	}
}

func (s *ReadSuite) TestABudgetThatEndsWhileIndexingIsUnknownWithItsCounts() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, nil)
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	ctx = jobs.WithCallClock(ctx, func(name string) func() {
		if name == callIndex {
			cancel()
		}
		return func() {}
	})

	got := weigh(ctx, s.input(s.base, head))
	s.Equal("indexing 1 recorded runs: 0 of 1 changed files weighed: 0 indexed when the budget ran out: context canceled", got.Unknown)
	s.Empty(got.Changed)
	s.Empty(got.Unverified)
}

func (s *ReadSuite) TestAnEndedContextStopsListingTheClaimingRuns() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.record("test", head, nil)
	in := s.input(s.base, head)
	declared, err := in.Declared(s.T().Context())
	s.Require().NoError(err)
	ev, err := newEvidence(s.T().Context(), in.Driver, s.repo.Root(), s.repo.Root(), declared, s.lines, head)
	s.Require().NoError(err)
	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()

	_, err = ev.claimingRuns(ctx, []string{"a.go"}, []types.UnverifiedFile{{Path: "a.go"}})
	s.ErrorIs(err, context.Canceled)
}

func (s *ReadSuite) TestOnlyTheNewestCleanRunOfARevisionIsWeighed() {
	body := "package a\n\nvar A = 1\n"
	older := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 0\n"})
	head := s.repo.Commit("again", map[string]string{"a.go": body})
	// Newest first, as a read sorts them.
	s.record("test", older, nil)
	s.record("test", older, nil)
	s.record("test", older, func(d *cache.Coverage) { d.Failed = true })
	s.record("test", older, edited(map[string]string{"a.go": body}))
	in := s.input(s.base, head)
	declared, err := in.Declared(s.T().Context())
	s.Require().NoError(err)

	ev, err := newEvidence(s.T().Context(), in.Driver, s.repo.Root(), s.repo.Root(), declared, s.lines, head)
	s.Require().NoError(err)
	s.Require().Len(ev.groups, 1)
	s.Equal([]int{0, 3}, ev.groups[0].weighed, "not the older clean run or the failed one")
	s.Empty(weigh(s.T().Context(), in).Unverified, "the dirty run held a.go as the commit does")
}

func (s *ReadSuite) TestARecordedRunTheStoreHoldsCleanIsNotWeighedTwice() {
	stored := []cache.Coverage{
		{Ref: "clean", Revision: "r1"},
		{Ref: "dirty", Revision: "r1", Dirty: true},
		{Ref: "failed", Revision: "r1", Failed: true},
	}
	recorded := []cache.Coverage{
		{Ref: "clean", Revision: "r1"},
		{Ref: "clean", Revision: "r2"},
		{Ref: "dirty", Revision: "r1"},
		{Ref: "failed", Revision: "r1"},
		{Ref: "other", Revision: "r1"},
	}

	s.Equal(recorded[1:], unheld(recorded, stored))
}
