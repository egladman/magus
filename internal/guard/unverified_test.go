package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// UnverifiedReaderSuite pins the reader a command rule's unverified member calls inside a
// judgment.
type UnverifiedReaderSuite struct {
	suite.Suite
	repo  *testkit.Repo
	base  string
	deps  Dependencies
	opens atomic.Int32
}

func TestUnverifiedReaderSuite(t *testing.T) { suite.Run(t, new(UnverifiedReaderSuite)) }

func (s *UnverifiedReaderSuite) SetupTest() {
	testkit.Isolate(s.T())
	s.opens.Store(0)
	s.repo = s.newCheckout()
	s.base = s.repo.Head()
	project := &types.Project{
		Path: ".", Sources: []types.Glob{{Pattern: "**/*.go"}}, MagusfileTargets: []string{"test"},
		TargetInputs: map[string][]types.InputRef{"test": {{Glob: "**/*.go"}}},
	}
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().All().Return([]*types.Project{project}).Maybe()
	ws.EXPECT().Get(".").Return(project).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	s.deps = Dependencies{
		Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
			s.opens.Add(1)
			return ws, nil
		},
		CacheDir: func(root string) (string, error) { return filepath.Join(root, ".magus"), nil },
		StoreDir: func(root string) (string, error) { return filepath.Join(root, ".magus"), nil },
		VCS:      types.VCSOptions{BaseRef: s.base},
	}
}

// newCheckout is a workspace root holding one Go file, its cache directory ignored.
func (s *UnverifiedReaderSuite) newCheckout() *testkit.Repo {
	return testkit.NewRepository(s.T(), map[string]string{".gitignore": ".magus/\n", "magus.yaml": "{}\n", "a.go": "package a\n"})
}

// passed records, in repo's coverage store, a passing run of test at revision.
func (s *UnverifiedReaderSuite) passed(repo *testkit.Repo, key, revision string) {
	line, err := json.Marshal(cache.Coverage{Key: key, Project: ".", Target: "test", Revision: revision, TimestampMs: time.Now().UnixMilli()})
	s.Require().NoError(err)
	dir := filepath.Join(repo.Root(), ".magus")
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, cache.CoverageFile), append(line, '\n'), 0o644))
}

func (s *UnverifiedReaderSuite) TestTheReadIsAnsweredOncePerJudgment() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	read := guardUnverified(s.deps)

	first, err := read(withSecrets(s.T().Context()), s.repo.Root(), head)
	s.Require().NoError(err)
	second, err := read(withSecrets(s.T().Context()), s.repo.Root(), head)
	s.Require().NoError(err)

	s.Equal(first, second)
	s.Equal([]string{"a.go"}, first.Changed)
	s.Equal(int32(1), s.opens.Load(), "the workspace opened once")
}

func (s *UnverifiedReaderSuite) TestACurrentRecordAnswersWithoutOpeningTheWorkspace() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.deps.TargetPolicies = func(context.Context, string) (types.TargetPolicyIndex, bool) {
		return types.TargetPolicyIndex{Projects: []string{"."}, Declared: []types.DeclaredProject{{
			Path: ".", Magusfile: []string{"test"},
			Targets: []types.DeclaredTarget{{Name: "test", Inputs: []types.Glob{{Pattern: "**/*.go"}}}},
		}}}, true
	}

	got, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), s.repo.Root(), head)
	s.Require().NoError(err)
	s.Equal([]types.UnverifiedFile{{Path: "a.go", Declared: true, Commands: []string{"magus run test ."}}}, got.Unverified)
	s.Equal(int32(0), s.opens.Load(), "the record named test's inputs")
}

func (s *UnverifiedReaderSuite) TestTheReadLocatesTheCheckoutHoldingDir() {
	other := s.newCheckout()
	s.deps.VCS = types.VCSOptions{BaseRef: other.Head()}
	head := other.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.passed(other, strings.Repeat("a", 64), head)
	read := guardUnverified(s.deps)

	got, err := read(withSecrets(s.T().Context()), other.Root(), head)
	s.Require().NoError(err)
	s.Empty(got.Unknown)
	s.Empty(got.Unverified, "the run recorded in the other checkout's store reads its file")
}

// openOther is a repository beside the one the process runs in. Its magusfile loads only
// when it reads its own checkout, and Inspect evaluates it before answering.
func (s *UnverifiedReaderSuite) openOther(magusfile string) *testkit.Repo {
	other := testkit.NewRepository(s.T(), map[string]string{
		".gitignore": ".magus/\n", "magus.yaml": "{}\n", "a.go": "package a\n", "magusfile.buzz": magusfile,
	})
	s.deps.VCS = types.VCSOptions{BaseRef: other.Head()}
	open := s.deps.Inspect
	s.deps.Inspect = func(ctx context.Context, root string) (types.WorkspaceRepository, error) {
		src, err := interp.Find(root)
		if err != nil {
			return nil, err
		}
		if _, err := interp.Parse(ctx, src); err != nil {
			return nil, err
		}
		return open(ctx, root)
	}
	s.T().Chdir(s.repo.Root())
	return other
}

const readsItsOwnCheckout = `
import "fs";
import "vcs";
final root = vcs\root().value ?? "";
if (!(fs\exists(root + "/magusfile.buzz") catch false)) {
    throw "read {root}";
}
`

func (s *UnverifiedReaderSuite) TestAnotherRepositoryIsReadByItsOwnWorkspace() {
	other := s.openOther(readsItsOwnCheckout)
	head := other.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.passed(other, strings.Repeat("a", 64), head)

	got, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), other.Root(), head)
	s.Require().NoError(err)
	s.Empty(got.Unknown)
	s.Equal([]string{"a.go"}, got.Changed)
	s.Empty(got.Unverified)
}

func (s *UnverifiedReaderSuite) TestAnotherRepositoryMissingARunNamesIt() {
	other := s.openOther(readsItsOwnCheckout)
	head := other.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	s.passed(s.repo, strings.Repeat("a", 64), head)

	got, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), other.Root(), head)
	s.Require().NoError(err)
	s.Empty(got.Unknown)
	s.Equal([]types.UnverifiedFile{{Path: "a.go", Declared: true, Commands: []string{"magus run test ."}}}, got.Unverified)
}

func (s *UnverifiedReaderSuite) TestAnotherRepositoryThatDoesNotOpenSaysWhy() {
	other := s.openOther(`throw "the release table is missing";`)
	head := other.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})

	got, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), other.Root(), head)
	s.Require().NoError(err)
	s.Contains(got.Unknown, "the release table is missing")
	s.Contains(got.Unknown, fmt.Sprintf("magus -C %s ls", other.Root()))
}

// onRow pins a job row that recorded run as its check's run, as a worker's exit files it.
func (s *UnverifiedReaderSuite) onRow(run jobtypes.CapturedRun) context.Context {
	row := jobtypes.Job{ID: "worker", Attempt: &run}
	return jobs.WithSnapshot(withSecrets(s.T().Context()), jobs.Snapshot{Rows: []jobtypes.Job{row}})
}

func (s *UnverifiedReaderSuite) TestAJobRowsRunAtThePushedContentReadsTheFile() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	ctx := s.onRow(jobtypes.CapturedRun{Found: true, Ref: "ref", Project: ".", Target: "test", Revision: head})

	got, err := guardUnverified(s.deps)(ctx, s.repo.Root(), head)
	s.Require().NoError(err)
	s.Empty(got.Unknown)
	s.Empty(got.Unverified, "the worker's run read a.go as the pushed commit holds it")
}

func (s *UnverifiedReaderSuite) TestAJobRowsRunAtOtherContentDoesNotReadTheFile() {
	older := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	head := s.repo.Commit("again", map[string]string{"a.go": "package a\n\nvar A = 2\n"})
	ctx := s.onRow(jobtypes.CapturedRun{Found: true, Ref: "ref", Project: ".", Target: "test", Revision: older})

	got, err := guardUnverified(s.deps)(ctx, s.repo.Root(), head)
	s.Require().NoError(err)
	s.Equal([]string{"a.go"}, unverifiedPaths(got.Unverified))
}

func (s *UnverifiedReaderSuite) TestNoJobRowsLeaveTheFileUnverified() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})

	got, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), s.repo.Root(), head)
	s.Require().NoError(err)
	s.Equal([]string{"a.go"}, unverifiedPaths(got.Unverified))
}

// GoneCheckoutReadSuite pins the read of a commit whose checkout is gone at push time.
type GoneCheckoutReadSuite struct{ suite.Suite }

func TestGoneCheckoutReadSuite(t *testing.T) { suite.Run(t, new(GoneCheckoutReadSuite)) }

func (s *GoneCheckoutReadSuite) TestTheReadRunsFromTheSessionsCheckout() {
	testkit.Isolate(s.T())
	repo := testkit.NewRepository(s.T(), map[string]string{".gitignore": ".magus/\n", "magus.yaml": "{}\n", "a.go": "package a\n"})
	base := repo.Head()
	wt := repo.AddWorktree("job")
	head := wt.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	repo.Git("worktree", "remove", wt.Root())
	deps := Dependencies{
		Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
			return nil, errors.New("the record answers, so nothing opens")
		},
		TargetPolicies: func(context.Context, string) (types.TargetPolicyIndex, bool) {
			return types.TargetPolicyIndex{Projects: []string{"."}}, true
		},
		CacheDir: func(root string) (string, error) { return filepath.Join(root, ".magus"), nil },
		StoreDir: func(root string) (string, error) { return filepath.Join(root, ".magus"), nil },
		VCS:      types.VCSOptions{BaseRef: base},
	}
	ctx := withSecrets(WithLocation(s.T().Context(), filepath.Join(repo.Root(), ".magus"), repo.Root(), wt.Root()))
	line := fmt.Sprintf("git push origin %s:refs/heads/b", head)

	push := commandPush(ctx, deps, commandRuleInput{command: line, dialect: DialectBash}, location{dir: wt.Root(), workspace: repo.Root()}, nil)
	s.Require().NotNil(push)
	s.Require().Empty(push.Unknown)
	got, err := guardUnverified(deps)(ctx, push.Dir, push.Revision)

	s.Require().NoError(err)
	s.Equal(repo.Root(), push.Dir)
	s.Empty(got.Unknown)
	s.Equal([]string{"a.go"}, got.Changed)
}

func unverifiedPaths(files []types.UnverifiedFile) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

func (s *UnverifiedReaderSuite) TestALapsedReadIsUnknownAndAPhaseRecordedLapsed() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	release := make(chan struct{})
	s.T().Cleanup(func() { close(release) })
	s.deps.Inspect = func(context.Context, string) (types.WorkspaceRepository, error) {
		<-release
		return nil, os.ErrClosed
	}
	ctx, cancel := context.WithTimeout(withSecrets(s.T().Context()), judgeReserve+100*time.Millisecond)
	defer cancel()
	ctx = withPhaseLog(ctx, journal.Phase{})

	got, err := guardUnverified(s.deps)(ctx, s.repo.Root(), head)
	s.Require().NoError(err)
	// Whichever of the read's share and its own workspace open runs out first words the lapse.
	s.Regexp(`^(weighing the changed files against the recorded runs|opening the workspace to read which targets declare the changed files) (did not finish within|had no time left)`, got.Unknown)
	s.Empty(got.Changed)
	s.True(judgmentPhases(ctx).lapsed(phaseUnverified))
}

func (s *UnverifiedReaderSuite) TestAnEarlierRulesLapsedOpenIsNamedAsThatAndNotAsThisRead() {
	head := s.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	ctx := withPhaseLog(withSecrets(s.T().Context()), journal.Phase{})
	judgmentPhases(ctx).record(timedPhase(phaseInspect, 2*time.Second, 2*time.Second, true))

	got, err := guardUnverified(s.deps)(ctx, s.repo.Root(), head)
	s.Require().NoError(err)
	s.Equal("an earlier rule of this judgment opened the workspace, and that open did not finish within 2s, "+
		"so no target's inputs could be read for this push", firstLine(got.Unknown))
	s.Equal(int32(0), s.opens.Load(), "the judgment opens the workspace once")
	s.False(judgmentPhases(ctx).lapsed(phaseUnverified), "the lapse is the earlier open's")
}

func (s *UnverifiedReaderSuite) TestNoInspectorRaises() {
	s.deps.Inspect = nil
	_, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), s.repo.Root(), s.base)
	s.Require().ErrorContains(err, "this caller cannot open the workspace")
}

func (s *UnverifiedReaderSuite) TestADirNoCheckoutHoldsIsUnknown() {
	got, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), s.T().TempDir(), s.base)
	s.Require().NoError(err)
	s.Contains(got.Unknown, "is unread: fatal: not a git repository")
}

func (s *UnverifiedReaderSuite) TestAnotherRepositoryIsReadAsNoWorkspace() {
	other := testkit.NewRepository(s.T(), map[string]string{"README.md": "other\n"})
	s.deps.VCS = types.VCSOptions{BaseRef: other.Head()}
	head := other.Commit("change", map[string]string{"README.md": "changed\n"})

	got, err := guardUnverified(s.deps)(withSecrets(s.T().Context()), other.Root(), head)
	s.Require().NoError(err)
	s.Empty(got.Unknown)
	s.Equal([]types.UnverifiedFile{{Path: "README.md"}}, got.Unverified, "no target declares it")
	s.True(got.NoWorkspace, "no magus workspace holds the other repository")
}

// UnreadPushSuite pins that a push whose files went unread is judged fresh on every try,
// while a rule's verdict on a finished read repeats.
type UnreadPushSuite struct {
	suite.Suite
	reader *UnverifiedReaderSuite
	gate   hint.Gate
	head   string
}

func TestUnreadPushSuite(t *testing.T) { suite.Run(t, new(UnreadPushSuite)) }

func (s *UnreadPushSuite) SetupTest() {
	s.reader = new(UnverifiedReaderSuite)
	s.reader.SetT(s.T())
	s.reader.SetupTest()
	s.gate = hint.NewGate(s.T().TempDir(), "unread")
	s.head = s.reader.repo.Commit("change", map[string]string{"a.go": "package a\n\nvar A = 1\n"})
}

// push reads revision as one judgment over ctx and words the refusal of pushing it.
func (s *UnreadPushSuite) push(ctx context.Context, revision string) (report types.UnverifiedReport, shown, ref string) {
	report, err := guardUnverified(s.reader.deps)(ctx, s.reader.repo.Root(), revision)
	s.Require().NoError(err)
	reason := "refused:\n" + report.Unknown
	if report.Unknown == "" {
		reason = fmt.Sprintf("refused: %d files are unread", len(report.Unverified))
	}
	shown, ref, _ = shapeDeny(ctx, s.gate, workspaceShellPrefix+"push-unverified", reason, "", "", nil, false,
		deniedCall{command: fmt.Sprintf("git push origin %s:topic", revision), commit: revision})
	return report, shown, ref
}

func (s *UnreadPushSuite) judgment() context.Context {
	return withPhaseLog(withSecrets(s.T().Context()), journal.Phase{})
}

func (s *UnreadPushSuite) TestUnreadDeclarationsAreInFullEveryTimeUnderTheirOwnRefs() {
	s.reader.deps.Inspect = func(context.Context, string) (types.WorkspaceRepository, error) {
		return nil, os.ErrClosed
	}
	next := s.reader.repo.Commit("again", map[string]string{"a.go": "package a\n\nvar A = 2\n"})

	refs := map[string]bool{}
	for _, revision := range []string{s.head, next} {
		for range 2 {
			report, shown, ref := s.push(s.judgment(), revision)
			s.Contains(report.Unknown, "the workspace's declarations are unread")
			s.Contains(report.Unknown, fmt.Sprintf(`unverified("%s")`, revision))
			s.Contains(report.Unknown, "answers the same read with no hook deadline")
			s.Contains(shown, report.Unknown)
			s.NotContains(shown, "denied again")
			s.Require().NotEmpty(ref)
			refs[ref] = true
		}
	}
	s.Len(refs, 2, "one ref for each call")
}

func (s *UnreadPushSuite) TestAnUnverifiedFileIsDeniedAgainOnItsRepeat() {
	report, first, _ := s.push(s.judgment(), s.head)
	s.Require().Empty(report.Unknown)
	s.Require().Equal([]string{"a.go"}, unverifiedPaths(report.Unverified))
	s.NotContains(first, "denied again")

	_, again, _ := s.push(s.judgment(), s.head)
	s.Contains(again, "denied again [workspace:push-unverified]")
}

func (s *UnreadPushSuite) TestAnEarlierRulesLapsedOpenIsUnread() {
	ctx := s.judgment()
	judgmentPhases(ctx).record(timedPhase(phaseInspect, 2*time.Second, 2*time.Second, true))

	report, shown, _ := s.push(ctx, s.head)
	s.Contains(report.Unknown, "an earlier rule of this judgment opened the workspace")
	s.NotContains(shown, "denied again")
	s.True(clockDenied(ctx))
}
