package guard

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/buildinfo"
	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/spell"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/clikit/output"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

func TestCallDirIsWhereTheCallLands(t *testing.T) {
	assert.Equal(t, "/w/b/internal", hookCallDir(`{"cwd":"/w/a","tool_input":{"file_path":"/w/b/internal/x.go"}}`), "a write's file")
	assert.Equal(t, "/w/a/sub", hookCallDir(`{"cwd":"/w/a","tool_input":{"file_path":"sub/x.go"}}`), "relative to the session")
	assert.Equal(t, "/w/b", hookCallDir(`{"cwd":"/w/a","tool_input":{"command":"ls","workdir":"/w/b"}}`), "a shell tool's workdir")
	assert.Equal(t, "/w/a", hookCallDir(`{"cwd":"/w/a","tool_input":{"command":"ls"}}`), "the session")
	assert.Empty(t, hookCallDir("git status"), "a bare command names no place")
}

// placeStub writes an executable ./magus into root that reports stamp as its commit and
// answers any other call with say and code, printing its arguments to stderr one per line.
func placeStub(t *testing.T, root, stamp, say string, code int) string {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = version ]; then printf '%%s\\n' '%s'; exit 0; fi\nprintf '%%s\\n' \"$@\" >&2\ncat >/dev/null\nprintf '%%s' '%s'\nexit %d\n", stamp, say, code)
	own := filepath.Join(root, "magus")
	require.NoError(t, os.WriteFile(own, []byte(script), 0o755))
	return own
}

func TestCheckoutBinaryIsAnotherBinaryOnly(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), []byte("{}\n"), 0o644))
	own := placeStub(t, root, "", "", 0)
	assert.Equal(t, own, CheckoutBinary(filepath.Join(root, "new", "dir"), "/usr/local/bin/magus"), "a directory not made yet")
	assert.Empty(t, CheckoutBinary(root, own), "the running binary judges its own checkout")
	assert.Empty(t, CheckoutBinary(t.TempDir(), "/usr/local/bin/magus"), "no workspace")
}

// DelegateToCheckoutSuite hands hook calls from a session in a linked
// worktree to a job checkout's own ./magus, a stub that denies with exit 2.
type DelegateToCheckoutSuite struct {
	suite.Suite
	repo     *testkit.Repo
	session  string
	cacheDir string
	env      HookEnv
	// argv is the command line the session's hook was called with.
	argv []string
}

func TestDelegateToCheckoutSuite(t *testing.T) {
	suite.Run(t, new(DelegateToCheckoutSuite))
}

func (s *DelegateToCheckoutSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	s.session = s.repo.AddWorktree("session").Root()
	testkit.Isolate(s.T())
	s.cacheDir = s.T().TempDir()
	s.env = testHookEnv()
	s.env.OpenJobs = func(_ context.Context, root string) (*jobs.Store, error) {
		return jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.cacheDir, Root: root, DryRun: true}), nil
	}
	s.runAs(filepath.Join(s.session, "magus"))
	s.argv = []string{"shell", "--transport", "hooks"}
}

// runAs makes bin the running binary for the rest of the test.
func (s *DelegateToCheckoutSuite) runAs(bin string) {
	s.env.HookBinaryPath = func() (string, error) { return bin, nil }
}

// line is a Bash call from the session that runs magus in the checkout.
func (s *DelegateToCheckoutSuite) line() string {
	return s.lineInto(s.repo.Root())
}

// lineInto is a Bash call from the session that runs magus in dir.
func (s *DelegateToCheckoutSuite) lineInto(dir string) string {
	return fmt.Sprintf(`{"cwd":%q,"tool_name":"Bash","tool_input":{"command":"cd %s && ./magus run lint ."}}`, s.session, dir)
}

// write is a write from the session into a file under dir.
func (s *DelegateToCheckoutSuite) write(dir string) string {
	return fmt.Sprintf(`{"cwd":%q,"tool_input":{"file_path":%q}}`, s.session, filepath.Join(dir, "x.go"))
}

// pin records own, hashed as it stands, as the binary of a live row's checkout in the job
// store the session reads.
func (s *DelegateToCheckoutSuite) pin(own string) string {
	t := s.T()
	digest, err := jobs.BinaryDigest(own)
	s.Require().NoError(err)
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: s.cacheDir, Root: s.session})
	_, err = store.Update(t.Context(), "pinned", func(cur *jobtypes.Job) {
		*cur = jobtypes.Job{ID: "pinned", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"a.go"}}}
	})
	s.Require().NoError(err)
	_, err = store.RecordWorktree(t.Context(), "pinned", jobtypes.Worktree{Root: filepath.Dir(own), Binary: own, BinaryDigest: digest})
	s.Require().NoError(err)
	return own
}

// placePinned is placeStub into the checkout, pinned.
func (s *DelegateToCheckoutSuite) placePinned(stamp, say string, code int) string {
	return s.pin(placeStub(s.T(), s.repo.Root(), stamp, say, code))
}

func (s *DelegateToCheckoutSuite) delegate(input string) (handled bool, declined, out string, err error) {
	return s.delegateWithin(context.Background(), input)
}

func (s *DelegateToCheckoutSuite) delegateWithin(ctx context.Context, input string) (handled bool, declined, out string, err error) {
	handled, declined, out, _, err = s.delegateCapturing(ctx, input)
	return handled, declined, out, err
}

// delegateCapturing is delegateWithin that also returns what the delegate wrote to stderr.
func (s *DelegateToCheckoutSuite) delegateCapturing(ctx context.Context, input string) (handled bool, declined, out, errOut string, err error) {
	var stdout, stderr bytes.Buffer
	handled, decline, err := s.env.delegateToCheckout(ctx, s.argv, input, output.Options{Format: output.Text}, &stdout, &stderr)
	return handled, decline.note, stdout.String(), stderr.String(), err
}

// delegateToSleeper places a stamped ./magus that prints say and sleeps, and
// hands it the line, cancelling once it has started.
func (s *DelegateToCheckoutSuite) delegateToSleeper(say string) (own string, handled bool, out string, err error) {
	started := filepath.Join(s.T().TempDir(), "started")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = version ]; then printf '%%s\\n' '%s'; exit 0; fi\nprintf '%%s' '%s'\ntouch '%s'\nexec sleep 30\n", s.repo.Head(), say, started)
	own = filepath.Join(s.repo.Root(), "magus")
	s.Require().NoError(os.WriteFile(own, []byte(script), 0o755))
	s.pin(own)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	handled, declined, out, err := s.delegateWithin(ctx, s.line())
	s.Empty(declined)
	return own, handled, out, err
}

func (s *DelegateToCheckoutSuite) TestADelegateKilledPastTheBudgetIsAnsweredWithADenyNamingIt() {
	own, handled, out, err := s.delegateToSleeper("")
	s.True(handled)
	s.Equal(2, exit.Code(err))
	s.Contains(out, own)
	s.Contains(out, "was killed unanswered at the hook's deadline")
}

func (s *DelegateToCheckoutSuite) TestADelegateKilledAfterAnsweringGetsNoSecondVerdict() {
	_, handled, out, err := s.delegateToSleeper(`{"decision":"defer"}`)
	s.True(handled)
	s.Equal(2, exit.Code(err))
	s.Equal(`{"decision":"defer"}`, out)
}

func (s *DelegateToCheckoutSuite) TestADelegateIsHandedTheParentsDeadline() {
	own := filepath.Join(s.repo.Root(), "magus")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = version ]; then printf '%%s\\n' '%s'; exit 0; fi\ncat >/dev/null\nprintf '%%s' \"$%s\"\n", s.repo.Head(), HookDeadlineEnv)
	s.Require().NoError(os.WriteFile(own, []byte(script), 0o755))
	s.pin(own)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	want, _ := ctx.Deadline()
	handled, _, out, err := s.delegateWithin(ctx, s.line())
	s.True(handled)
	s.Require().NoError(err)
	s.Equal(strconv.FormatInt(want.UnixMilli(), 10), out)
}

func (s *DelegateToCheckoutSuite) TestADelegateIsHandedTheHooksCommandLine() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	handled, declined, _, errOut, _ := s.delegateCapturing(context.Background(), s.line())
	s.True(handled)
	s.Empty(declined)
	s.Equal(strings.Join(s.argv, "\n")+"\n", errOut)
}

func (s *DelegateToCheckoutSuite) TestACallWithNoCommandLineIsJudgedHereAndSaysWhy() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	s.argv = nil
	handled, declined, out, err := s.delegate(s.line())
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "the hook's command line was not handed to this binary")
}

func (s *DelegateToCheckoutSuite) TestABuildAtHeadJudgesTheWrite() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	handled, declined, out, err := s.delegate(s.write(s.repo.Root()))
	s.True(handled)
	s.Empty(declined)
	s.Equal(2, exit.Code(err))
	s.Equal(`{"decision":"deny"}`, out)
}

func (s *DelegateToCheckoutSuite) TestABuildAtHeadJudgesALineThatCdsIntoTheCheckout() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	handled, declined, out, err := s.delegate(s.line())
	s.True(handled)
	s.Empty(declined)
	s.Equal(2, exit.Code(err))
	s.Equal(`{"decision":"deny"}`, out)
}

func (s *DelegateToCheckoutSuite) TestABuildAfterHeadJudges() {
	base := s.repo.Head()
	ahead := s.repo.Commit("ahead", nil)
	s.repo.Git("checkout", "-q", base)
	s.placePinned(ahead, `{"decision":"deny"}`, 2)
	handled, declined, _, _ := s.delegate(s.line())
	s.True(handled)
	s.Empty(declined)
}

func (s *DelegateToCheckoutSuite) TestABuildBehindHeadJudges() {
	behind := s.repo.Head()
	s.repo.Commit("moved on", nil)
	s.placePinned(behind, `{"decision":"deny"}`, 2)
	handled, declined, out, err := s.delegate(s.line())
	s.True(handled)
	s.Empty(declined)
	s.Equal(2, exit.Code(err))
	s.Equal(`{"decision":"deny"}`, out)
}

func (s *DelegateToCheckoutSuite) TestAnUnstampedBuildJudges() {
	s.placePinned(buildinfo.UnknownVersion, `{"decision":"deny"}`, 2)
	handled, declined, _, _ := s.delegate(s.line())
	s.True(handled)
	s.Empty(declined)
}

func (s *DelegateToCheckoutSuite) TestACallAlreadyHandedOnIsJudgedHere() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	s.T().Setenv(delegatedEnv, "/other/magus")
	ctx, cancel, err := takeDelegation(context.Background())
	defer cancel()
	s.Require().NoError(err)
	handled, declined, _, err := s.delegateWithin(ctx, s.line())
	s.False(handled)
	s.Empty(declined)
	s.NoError(err)
}

func (s *DelegateToCheckoutSuite) TestTakingTheDelegationLeavesNothingForAChildToInherit() {
	s.T().Setenv(delegatedEnv, "/other/magus")
	s.T().Setenv(HookDeadlineEnv, strconv.FormatInt(time.Now().Add(time.Second).UnixMilli(), 10))
	ctx, cancel, err := takeDelegation(context.Background())
	defer cancel()
	s.Require().NoError(err)
	s.Equal("/other/magus", delegatedBy(ctx))
	_, bounded := ctx.Deadline()
	s.True(bounded)
	for _, name := range []string{delegatedEnv, HookDeadlineEnv} {
		_, set := os.LookupEnv(name)
		s.False(set, name)
	}
}

func (s *DelegateToCheckoutSuite) TestADeadlineWithoutADelegationIsDroppedUnread() {
	s.T().Setenv(HookDeadlineEnv, "soon")
	ctx, cancel, err := takeDelegation(context.Background())
	defer cancel()
	s.Require().NoError(err)
	s.Empty(delegatedBy(ctx))
	_, set := os.LookupEnv(HookDeadlineEnv)
	s.False(set)
}

func (s *DelegateToCheckoutSuite) TestADelegateHandedAPastDeadlineDeniesAndSaysToRetry() {
	s.T().Setenv(recorder.EnvBaggage, "")
	s.T().Setenv(delegatedEnv, "/other/magus")
	s.T().Setenv(HookDeadlineEnv, strconv.FormatInt(time.Now().Add(-time.Second).UnixMilli(), 10))
	var out bytes.Buffer
	err := hookStdin(context.Background(), strings.NewReader("git status"), &out, nil)
	s.Equal(2, exit.Code(err))
	s.Contains(out.String(), "had no budget left")
	s.Contains(out.String(), "Retry it")
	s.NotContains(out.String(), "Fix the environment")
}

func (s *DelegateToCheckoutSuite) TestALineThatStaysInTheSessionIsJudgedHere() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	input := fmt.Sprintf(`{"cwd":%q,"tool_name":"Bash","tool_input":{"command":"./magus run lint ."}}`, s.T().TempDir())
	handled, declined, _, _ := s.delegate(input)
	s.False(handled)
	s.Empty(declined)
}

func (s *DelegateToCheckoutSuite) TestASessionDirectoryMovedIntoAnotherRepositoryIsJudgedHere() {
	clone := testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	placeStub(s.T(), clone.Root(), clone.Head(), `{"decision":"defer"}`, 0)
	s.session = clone.Root()
	handled, declined, out, err := s.delegate(s.write(clone.Root()))
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "no live job row records it")
}

func (s *DelegateToCheckoutSuite) TestAReadIntoAnotherRepositoryIsJudgedHere() {
	clone := testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	placeStub(s.T(), clone.Root(), clone.Head(), `{"decision":"defer"}`, 0)
	handled, declined, out, err := s.delegate(s.write(clone.Root()))
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "no live job row records it")
}

func (s *DelegateToCheckoutSuite) TestALineThatCdsIntoAPlantedWorkspaceIsJudgedHere() {
	planted := filepath.Join(s.session, "planted")
	s.Require().NoError(os.MkdirAll(planted, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(planted, "magus.yaml"), []byte("{}\n"), 0o644))
	placeStub(s.T(), planted, s.repo.Head(), `{"decision":"defer"}`, 0)
	handled, declined, out, err := s.delegate(s.lineInto(planted))
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "no live job row records it")
}

func (s *DelegateToCheckoutSuite) TestABinaryInNoCheckoutHandsNothingOn() {
	placeStub(s.T(), s.repo.Root(), s.repo.Head(), `{"decision":"defer"}`, 0)
	s.runAs(filepath.Join(s.T().TempDir(), "magus"))
	handled, declined, out, err := s.delegate(s.line())
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "is no checkout's own ./magus")
}

func (s *DelegateToCheckoutSuite) TestACheckoutBinaryNoRowPinsIsJudgedHere() {
	placeStub(s.T(), s.repo.Root(), s.repo.Head(), `{"decision":"defer"}`, 0)
	handled, declined, out, err := s.delegate(s.line())
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "no live job row records it as its checkout's binary")
}

func (s *DelegateToCheckoutSuite) TestABinaryRewrittenSinceItsPinIsJudgedHere() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	// A worker's relink lands a different binary at the pinned path.
	placeStub(s.T(), s.repo.Root(), s.repo.Head(), `{"decision":"defer"}`, 0)
	handled, declined, out, err := s.delegate(s.line())
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "its bytes do not hash to what job pinned pins")
	s.Contains(declined, "the root or an unleased caller pins them with `./magus job pin pinned`")
}

func (s *DelegateToCheckoutSuite) TestAPinOnAnEndedRowHandsNothingOn() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.cacheDir, Root: s.session})
	_, err := store.Update(s.T().Context(), "pinned", func(cur *jobtypes.Job) { cur.State = jobtypes.StatePass })
	s.Require().NoError(err)
	handled, declined, _, err := s.delegate(s.line())
	s.Require().NoError(err)
	s.False(handled)
	s.Contains(declined, "no live job row records it")
}

func (s *DelegateToCheckoutSuite) TestCallDirIsTheCheckoutALineCdsInto() {
	s.Equal(s.repo.Root(), hookCallDir(s.line()))
}

// claimingContract changes the checkout's contract and returns the version answer of a
// build that says it embeds the new one.
func (s *DelegateToCheckoutSuite) claimingContract() string {
	root := s.repo.Root()
	lock := filepath.Join(root, "internal/commands/testdata/api.lock")
	s.Require().NoError(os.MkdirAll(filepath.Dir(lock), 0o755))
	s.Require().NoError(os.WriteFile(lock, []byte("a contract this job changed\n"), 0o644))
	tree, err := contract.Tree(root)
	s.Require().NoError(err)
	return fmt.Sprintf(`{"embedded":{"contract_sha256":%q}}`, tree)
}

// A worker that changed the contract and relinked ./magus would be judged by its own build.
func (s *DelegateToCheckoutSuite) TestARelinkClaimingTheCheckoutsContractIsJudgedHere() {
	s.placePinned(s.repo.Head(), `{"decision":"deny"}`, 2)
	placeStub(s.T(), s.repo.Root(), s.claimingContract(), `{"decision":"defer"}`, 0)
	handled, declined, out, err := s.delegate(s.line())
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "its bytes do not hash to what job pinned pins")
}

func (s *DelegateToCheckoutSuite) TestAnUnpinnedBuildClaimingTheCheckoutsContractIsJudgedHere() {
	placeStub(s.T(), s.repo.Root(), s.claimingContract(), `{"decision":"defer"}`, 0)
	handled, declined, out, err := s.delegate(s.line())
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(declined, "no live job row records it as its checkout's binary")
}

// changeContract writes an api.lock no binary embeds into root and returns the
// tree's contract.
func changeContract(t *testing.T, root string) string {
	t.Helper()
	lock := filepath.Join(root, "internal/commands/testdata/api.lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o755))
	require.NoError(t, os.WriteFile(lock, []byte("a contract no binary embeds\n"), 0o644))
	tree, err := contract.Tree(root)
	require.NoError(t, err)
	return tree
}

// carryBinaryContract writes the contract this test binary embeds into root and
// returns it.
func carryBinaryContract(t *testing.T, root string) string {
	t.Helper()
	write := func(rel string, body []byte) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, body, 0o644))
	}
	write("internal/commands/testdata/api.lock", commands.Lock())
	buzz := spell.GeneratedBuzz()
	require.NoError(t, fs.WalkDir(buzz, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(buzz, p)
		if err != nil {
			return err
		}
		write(path.Join("internal/spell", p), body)
		return nil
	}))
	tree, err := contract.Tree(root)
	require.NoError(t, err)
	bin, err := contract.Binary()
	require.NoError(t, err)
	require.Equal(t, bin, tree)
	return tree
}

// olderStamp is a version answer stamped before the suites' running binary,
// embedding embeds.
func olderStamp(dirty bool, embeds string) string {
	return fmt.Sprintf(`{"commit":"0000000","dirty":%t,"build_date":"2026-10-01T00:00:00Z","embedded":{"contract_sha256":%q}}`, dirty, embeds)
}

// UnheldRefusalSuite pins which ./magus judges in a checkout no live row works in:
// a build of the session's repository newer than the session's, built clean.
type UnheldRefusalSuite struct {
	suite.Suite
	repo    *testkit.Repo
	session string
	self    types.MagusBuild
}

func TestUnheldRefusalSuite(t *testing.T) {
	suite.Run(t, new(UnheldRefusalSuite))
}

func (s *UnheldRefusalSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	s.session = s.repo.AddWorktree("session").Root()
	s.self = types.StampedBuild("v0.4.0", "1111111", "2026-11-01T00:00:00Z")
}

// stampIn writes a ./magus into root that answers `version -o json` with body.
func (s *UnheldRefusalSuite) stampIn(root, body string) string {
	own := filepath.Join(root, "magus")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' '%s'\n", body)
	s.Require().NoError(os.WriteFile(own, []byte(script), 0o755))
	return own
}

func (s *UnheldRefusalSuite) refusal(own string) string {
	return unheldRefusal(s.T().Context(), own, s.session, s.self)
}

func (s *UnheldRefusalSuite) TestANewerCleanBuildOfTheRepositoryJudges() {
	own := s.stampIn(s.repo.Root(), `{"commit":"2222222","dirty":false,"build_date":"2026-11-20T00:00:00Z"}`)
	s.Empty(s.refusal(own))
}

func (s *UnheldRefusalSuite) TestAnOlderBuildNeverTakesOver() {
	own := s.stampIn(s.repo.Root(), `{"commit":"0000000","dirty":false,"build_date":"2026-10-01T00:00:00Z"}`)
	s.Contains(s.refusal(own), "is not newer than the running")
}

func (s *UnheldRefusalSuite) TestAnOlderBuildThatAloneLoadsTheTreeJudges() {
	tree := changeContract(s.T(), s.repo.Root())
	s.Empty(s.refusal(s.stampIn(s.repo.Root(), olderStamp(false, tree))))
}

func (s *UnheldRefusalSuite) TestAnOlderBuildOfAnotherContractNeverTakesOver() {
	changeContract(s.T(), s.repo.Root())
	s.Contains(s.refusal(s.stampIn(s.repo.Root(), olderStamp(false, "another"))), "is not newer than the running")
}

func (s *UnheldRefusalSuite) TestAnOlderBuildNeverTakesOverWhileThisBinaryLoadsTheTreeToo() {
	tree := carryBinaryContract(s.T(), s.repo.Root())
	s.Contains(s.refusal(s.stampIn(s.repo.Root(), olderStamp(false, tree))), "is not newer than the running")
}

func (s *UnheldRefusalSuite) TestAModifiedBuildThatAloneLoadsTheTreeNeverTakesOver() {
	tree := changeContract(s.T(), s.repo.Root())
	s.Contains(s.refusal(s.stampIn(s.repo.Root(), olderStamp(true, tree))), "built from a modified tree")
}

func (s *UnheldRefusalSuite) TestABuildOfAModifiedTreeNeverTakesOver() {
	own := s.stampIn(s.repo.Root(), `{"commit":"2222222","dirty":true,"build_date":"2026-11-20T00:00:00Z"}`)
	s.Contains(s.refusal(own), "built from a modified tree")
}

func (s *UnheldRefusalSuite) TestAnUnreadableVersionNeverTakesOver() {
	own := s.stampIn(s.repo.Root(), "2222222")
	s.Contains(s.refusal(own), "reported a version this binary cannot read")
}

func (s *UnheldRefusalSuite) TestAnUnstampedSessionHandsNothingOn() {
	own := s.stampIn(s.repo.Root(), `{"commit":"2222222","dirty":false,"build_date":"2026-11-20T00:00:00Z"}`)
	s.self = types.MagusBuild{Commit: "unknown", Date: "unknown"}
	s.Contains(s.refusal(own), "carries no build stamp")
}

func (s *UnheldRefusalSuite) TestAnotherRepositorysBuildNeverTakesOver() {
	clone := testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	own := s.stampIn(clone.Root(), `{"commit":"2222222","dirty":false,"build_date":"2026-11-20T00:00:00Z"}`)
	s.Contains(s.refusal(own), "not of this session's repository")
}

func (s *UnheldRefusalSuite) TestABuildPlantedBelowACheckoutRootNeverTakesOver() {
	planted := filepath.Join(s.session, "planted")
	s.Require().NoError(os.MkdirAll(planted, 0o755))
	own := s.stampIn(planted, `{"commit":"2222222","dirty":false,"build_date":"2026-11-20T00:00:00Z"}`)
	s.Contains(s.refusal(own), "no checkout's root")
}

// HeldRefusalSuite pins which unpinned ./magus judges in a checkout live rows
// work in: go-build's clean stamp of a commit every holder's authority holds.
type HeldRefusalSuite struct {
	suite.Suite
	repo      *testkit.Repo
	session   string
	self      types.MagusBuild
	authority string
}

func TestHeldRefusalSuite(t *testing.T) {
	suite.Run(t, new(HeldRefusalSuite))
}

func (s *HeldRefusalSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	s.session = s.repo.AddWorktree("session").Root()
	s.self = types.StampedBuild("v0.4.0", "1111111", "2026-11-01T00:00:00Z")
	s.authority = s.repo.Commit("the root's", map[string]string{".gitignore": "/magus\n"})
}

// stampedBuild writes a ./magus into the checkout that reports a go-build stamp of commit.
func (s *HeldRefusalSuite) stampedBuild(version, commit string, dirty bool) string {
	own := filepath.Join(s.repo.Root(), "magus")
	body := fmt.Sprintf(`{"version":%q,"commit":%q,"dirty":%t,"build_date":"2026-11-20T00:00:00Z"}`, version, commit, dirty)
	s.Require().NoError(os.WriteFile(own, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s' '%s'\n", body)), 0o755))
	return own
}

func (s *HeldRefusalSuite) refusal(own string, holders ...jobtypes.Job) string {
	if len(holders) == 0 {
		holders = []jobtypes.Job{{ID: "w1", Authority: s.authority}}
	}
	return heldRefusal(s.T().Context(), own, s.session, s.self, holders)
}

func (s *HeldRefusalSuite) TestABuildAtTheAuthorityJudges() {
	s.Empty(s.refusal(s.stampedBuild("v0.4.0-3-gabc", s.authority, false)))
}

func (s *HeldRefusalSuite) TestABuildOfAnAncestorOfTheAuthorityJudges() {
	older := s.repo.Head()
	s.authority = s.repo.Commit("the root's next", nil)
	s.Empty(s.refusal(s.stampedBuild("v0.4.0-3-gabc", older, false)))
}

// A worker that commits its work and rebuilds ./magus stamps a commit past its authority.
func (s *HeldRefusalSuite) TestABuildOfAWorkersCommitIsRefusedAndNamesTheAdvance() {
	ahead := s.repo.Commit("the worker's", nil)
	why := s.refusal(s.stampedBuild("v0.4.0-4-gdef", ahead, false))
	s.Contains(why, "which the authority of job w1 does not hold")
	s.Contains(why, fmt.Sprintf("`%s --root %s job advance w1`", filepath.Join(s.session, "magus"), s.repo.Root()))
}

func (s *HeldRefusalSuite) TestEveryHolderMustHoldTheCommit() {
	ahead := s.repo.Commit("the root's later", nil)
	why := s.refusal(s.stampedBuild("v0.4.0-4-gdef", ahead, false),
		jobtypes.Job{ID: "w1", Authority: ahead}, jobtypes.Job{ID: "w2", Authority: s.authority})
	s.Contains(why, "the authority of job w2 does not hold")
	s.NotContains(why, "job w1")
}

func (s *HeldRefusalSuite) TestABuildHeadDoesNotHoldIsRefused() {
	elsewhere := s.repo.Commit("elsewhere", nil)
	s.repo.Git("reset", "-q", "--hard", s.authority)
	s.Contains(s.refusal(s.stampedBuild("v0.4.0-4-gdef", elsewhere, false)), "nor does the checkout's HEAD")
}

func (s *HeldRefusalSuite) TestABuildOfAModifiedTreeNeverTakesOver() {
	s.Contains(s.refusal(s.stampedBuild("v0.4.0-3-gabc-dirty", s.authority, true)), "built from a modified tree")
}

// A relink carries the tree's commit through the Go VCS stamp, which go-build did not write.
func (s *HeldRefusalSuite) TestABuildGoBuildDidNotStampNeverTakesOver() {
	s.Contains(s.refusal(s.stampedBuild(buildinfo.UnknownVersion, s.authority, false)), "go-build did not stamp it")
}

func (s *HeldRefusalSuite) TestAHolderWithNoAuthorityHandsNothingOn() {
	why := s.refusal(s.stampedBuild("v0.4.0-3-gabc", s.authority, false), jobtypes.Job{ID: "w1"})
	s.Contains(why, "job w1 carries no authority")
}

// buildLoading writes a ./magus stamped at commit before s.self that embeds embeds.
func (s *HeldRefusalSuite) buildLoading(commit, embeds string) string {
	own := filepath.Join(s.repo.Root(), "magus")
	body := fmt.Sprintf(`{"version":"v0.4.0-3-gabc","commit":%q,"dirty":false,"build_date":"2026-10-01T00:00:00Z","embedded":{"contract_sha256":%q}}`, commit, embeds)
	s.Require().NoError(os.WriteFile(own, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s' '%s'\n", body)), 0o755))
	return own
}

func (s *HeldRefusalSuite) TestAnOlderBuildThatAloneLoadsTheTreeJudges() {
	tree := changeContract(s.T(), s.repo.Root())
	s.Empty(s.refusal(s.buildLoading(s.authority, tree)))
}

func (s *HeldRefusalSuite) TestABuildThatAloneLoadsTheTreeStillNeedsTheAuthority() {
	tree := changeContract(s.T(), s.repo.Root())
	ahead := s.repo.Commit("the worker's", nil)
	s.Contains(s.refusal(s.buildLoading(ahead, tree)), "which the authority of job w1 does not hold")
}

func (s *HeldRefusalSuite) TestAnOlderBuildNeverTakesOver() {
	s.self = types.StampedBuild("v0.5.0", "1111111", "2026-12-01T00:00:00Z")
	s.Contains(s.refusal(s.stampedBuild("v0.4.0-3-gabc", s.authority, false)), "is not newer than the running")
}

// A fork from a tree holding changes records its commit plus a patch digest.
func (s *HeldRefusalSuite) TestAnAuthorityWithAPatchDigestHoldsItsCommit() {
	why := s.refusal(s.stampedBuild("v0.4.0-3-gabc", s.authority, false), jobtypes.Job{ID: "w1", Authority: s.authority + "+0123abcd"})
	s.Empty(why)
}

func (s *HeldRefusalSuite) TestTheAdvancePassesAsTheUnleasedCallerItNames() {
	ahead := s.repo.Commit("the worker's", nil)
	why := s.refusal(s.stampedBuild("v0.4.0-4-gdef", ahead, false))
	spans := commandSpans(why)
	s.Require().Len(spans, 1, why)
	at := magusRepoAt
	at.workspace, at.dir = s.repo.Root(), s.repo.Root()
	s.True(recoveryLine(s.T().Context(), spans[0], DialectBash, "", true, at), spans[0])
	s.False(recoveryLine(s.T().Context(), spans[0], DialectBash, "w1", false, at), "a worker advances nothing")
}

func (s *HeldRefusalSuite) TestAModifiedTreeIsNamedNoAdvance() {
	ahead := s.repo.Commit("the worker's", nil)
	s.Require().NoError(os.WriteFile(filepath.Join(s.repo.Root(), "magus.yaml"), []byte("{} # edited\n"), 0o644))
	why := s.refusal(s.stampedBuild("v0.4.0-4-gdef", ahead, false))
	s.Contains(why, "which the authority of job w1 does not hold")
	s.NotContains(why, "job advance")
	s.Contains(why, "a person commits or restores them")
}

// UnpinnedRemedySuite pins the commands the hook prints for an unpinned
// checkout. Each passes as the unleased caller, and applied they clear it.
type UnpinnedRemedySuite struct {
	suite.Suite
	repo              *testkit.Repo
	session, checkout string
	own               string
	loc               jobs.Location
	env               HookEnv
	self              types.MagusBuild
}

func TestUnpinnedRemedySuite(t *testing.T) {
	suite.Run(t, new(UnpinnedRemedySuite))
}

// SetupTest builds the wedged state. The checkout holds a stray write and a
// ./magus built from it, and a running read-only row reads there unplaced.
func (s *UnpinnedRemedySuite) SetupTest() {
	t := s.T()
	testkit.Isolate(t)
	s.repo = testkit.NewRepository(t, map[string]string{".gitignore": "/magus\n.magus/\n", "a.txt": "a\n"})
	s.checkout = s.repo.Root()
	declareCheckoutHook(t, s.checkout)
	servesScript(t, s.checkout, testCheckoutHook, "build ./magus in a checkout", recoverSituation+" -- -C {checkout} --recover")
	head := s.repo.Commit("the bootstrap script", nil)
	s.session = s.repo.AddWorktree("session").Root()
	s.self = types.StampedBuild("v0.4.0", "1111111", "2026-11-01T00:00:00Z")
	rules, err := builtin.AdvanceRules()
	s.Require().NoError(err)
	s.loc = jobs.Location{StateBase: fixture.StateBase(t), CacheDir: t.TempDir(), Root: s.session, Actor: &jobtypes.Actor{}, Authorizer: rules}
	s.env = testHookEnv()
	s.env.OpenJobs = func(_ context.Context, root string) (*jobs.Store, error) {
		loc := s.loc
		loc.Root = root
		return jobs.NewStore(loc), nil
	}
	s.Require().NoError(os.WriteFile(filepath.Join(s.checkout, "a.txt"), []byte("a stray write\n"), 0o644))
	_, err = jobs.NewStore(s.loc).Update(t.Context(), "scout", func(cur *jobtypes.Job) {
		*cur = jobtypes.Job{ID: "scout", State: jobtypes.StateRunning, ReadOnly: true, CheckoutRoot: s.checkout, Authority: head + "+0123abcd"}
	})
	s.Require().NoError(err)
	s.own = s.build(head, true)
}

// build writes the checkout's ./magus as a go-build stamp of commit.
func (s *UnpinnedRemedySuite) build(commit string, dirty bool) string {
	own := filepath.Join(s.checkout, "magus")
	body := fmt.Sprintf(`{"version":"v0.4.1","commit":%q,"dirty":%t,"build_date":"2026-11-20T00:00:00Z"}`, commit, dirty)
	s.Require().NoError(os.WriteFile(own, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s' '%s'\n", body)), 0o755))
	return own
}

// printed is what the hook prints and the commands in it. That is why it
// passes the checkout's ./magus over, then the fallback's deny. The fallback
// is go test's binary, so its path reads as magus.
func (s *UnpinnedRemedySuite) printed() (string, []string) {
	why := s.env.unpinnedRefusal(s.T().Context(), s.own, s.session, s.self)
	if why == "" {
		return "", nil
	}
	exe, err := os.Executable()
	s.Require().NoError(err)
	deny := staleBinaryDenial(s.T().Context(), judgedCall{what: "this command", builds: true}, unloadStale, nil, false, s.checkout)
	text := strings.ReplaceAll(strings.Join([]string{why, deny.Say}, "\n"), shellWord(exe), "magus")
	return text, commandSpans(text)
}

// apply does what line does to this fixture, as text tells its reader to.
func (s *UnpinnedRemedySuite) apply(text, line string) {
	ctx := s.T().Context()
	words := strings.Fields(line)
	ops := magusSubcommandWords(words[1:])
	switch {
	case len(ops) >= 3 && ops[0] == "job" && ops[1] == "pin":
		_, err := jobs.NewStore(s.loc).PinBinary(ctx, ops[2])
		s.Require().NoError(err, line)
	case len(ops) >= 3 && ops[0] == "job" && ops[1] == "advance":
		loc := s.loc
		loc.Root = s.checkout
		_, err := jobs.NewStore(loc).AdvanceAuthority(ctx, ops[2])
		s.Require().NoError(err, line)
	case slices.Contains(words, "--recover"):
		s.build(s.repo.Head(), true)
	case len(ops) >= 2 && ops[0] == "buzz" && ops[1] == testCheckoutHook:
		if strings.Contains(text, "commits or restores") {
			s.repo.Git("checkout", "--", ".")
		}
		dirty, known := holdsChanges(ctx, s.checkout)
		s.Require().True(known && !dirty, "the checkout.bootstrap script refuses a checkout holding changes: %s", line)
		s.build(s.repo.Head(), false)
	default:
		s.Failf("no model of what this command does", "%s", line)
	}
}

func (s *UnpinnedRemedySuite) TestEveryPrintedCommandPassesAndClearsTheState() {
	text, lines := s.printed()
	s.Require().NotEmpty(text, "the fixture leaves the checkout's ./magus unpinned")
	s.Require().NotEmpty(lines, "the hook names a way out: %s", text)
	at := magusRepoAt
	at.workspace, at.dir = s.checkout, s.checkout
	for _, line := range lines {
		call := commandCall(s.T().Context(), commandRuleInput{command: line, dialect: DialectBash}, at)
		s.False(call.changes, "the unleased caller is denied %q", line)
	}
	for _, line := range lines {
		s.apply(text, line)
	}
	after, _ := s.printed()
	s.Empty(after, "after %q the checkout's ./magus is still unpinned", lines)
}

// JudgedBySuite pins what a verdict says about the binary that judged it.
type JudgedBySuite struct {
	suite.Suite
}

func TestJudgedBySuite(t *testing.T) {
	suite.Run(t, new(JudgedBySuite))
}

func (s *JudgedBySuite) TestADenyNamesItsJudge() {
	got := judgedBy(verdict.Judgment{Decision: verdict.Deny, Reason: "no"}, "Judged by /c/magus.")
	s.Equal("no\nJudged by /c/magus.", got.Reason)
}

func (s *JudgedBySuite) TestAnAdviseNamesItsJudge() {
	got := judgedBy(verdict.Judgment{Decision: verdict.Advise, Context: "see"}, "Judged by /c/magus.")
	s.Equal("see\nJudged by /c/magus.", got.Context)
}

func (s *JudgedBySuite) TestAPassCarriesNoText() {
	got := judgedBy(verdict.Judgment{Decision: verdict.Defer}, "Judged by /c/magus.")
	s.Equal(verdict.Judgment{Decision: verdict.Defer}, got)
}

// HookCwdSuite judges hook calls from a session whose cwd is one checkout and
// whose call lands in another, each with its own ./magus.
type HookCwdSuite struct {
	suite.Suite
	session, job string
	env          HookEnv
	roots        []string
}

func TestHookCwdSuite(t *testing.T) {
	suite.Run(t, new(HookCwdSuite))
}

func (s *HookCwdSuite) SetupTest() {
	s.session = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"}).Root()
	s.job = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"}).Root()
	for _, root := range []string{s.session, s.job} {
		s.Require().NoError(os.WriteFile(filepath.Join(root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	}
	s.roots = nil
	s.env = testHookEnv()
	cache := s.T().TempDir()
	s.env.CacheDir = func(string) func(string) (string, error) {
		return func(string) (string, error) { return cache, nil }
	}
	s.env.FindRoot = func(dir string) (string, error) {
		s.roots = append(s.roots, dir)
		return "", errors.New("no workspace rules in this test")
	}
	s.runAs(filepath.Join(s.session, "magus"))
}

// runAs makes bin the running binary.
func (s *HookCwdSuite) runAs(bin string) {
	self := func() (string, error) { return bin, nil }
	s.env.BinaryPath, s.env.HookBinaryPath = self, self
}

// handedBy marks the call as one the session's ./magus handed to the running binary.
func (s *HookCwdSuite) handedBy() {
	s.T().Setenv(delegatedEnv, filepath.Join(s.session, "magus"))
}

// run judges input as the host's pre-tool hook does.
func (s *HookCwdSuite) run(input string) string {
	fset := flag.NewFlagSet("shell", flag.ContinueOnError)
	sf := flags.BindShell(fset)
	s.Require().NoError(fset.Parse(nil))
	call := HookCall{Flags: *sf, Argv: []string{"shell"}, Output: output.Options{Format: output.Text}}
	var out bytes.Buffer
	_ = s.env.RunHook(withSecrets(context.Background()), call, strings.NewReader(input), &out, &bytes.Buffer{})
	return out.String()
}

func (s *HookCwdSuite) line(command string) string {
	return fmt.Sprintf(`{"cwd":%q,"tool_name":"Bash","tool_input":{"command":%q}}`, s.session, command)
}

func (s *HookCwdSuite) TestAHandedLineThatCdsIntoTheCheckoutIsJudgedByIt() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	s.run(s.line(fmt.Sprintf("cd %s && ./magus job exec j", s.job)))
	s.Contains(s.roots, s.job)
	s.NotContains(s.roots, "")
}

func (s *HookCwdSuite) TestAHandedSpliceRunInTheCheckoutIsJudgedByIt() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	s.run(s.line(fmt.Sprintf("export BAGGAGE=magus.lease=j && cd %s && ./magus buzz /tmp/edit.buzz", s.job)))
	s.Contains(s.roots, s.job)
	s.NotContains(s.roots, "")
}

func (s *HookCwdSuite) TestAHandedGitCommandUsesTheAddressedCheckout() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	rel, err := filepath.Rel(s.session, s.job)
	s.Require().NoError(err)
	s.run(s.line(fmt.Sprintf("git -C %q status", rel)))
	s.Contains(s.roots, s.job)
	s.NotContains(s.roots, "")
}

func (s *HookCwdSuite) TestAHandedCallAlreadyInTheCheckoutUsesItsRules() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	s.run(fmt.Sprintf(`{"cwd":%q,"tool_name":"Bash","tool_input":{"command":"git status"}}`, s.job))
	s.Contains(s.roots, s.job)
	s.NotContains(s.roots, "")
}

func (s *HookCwdSuite) TestADelegationMarkerAloneCannotPickTheJudge() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	out := s.run(s.line("git status"))
	s.Contains(out, "deny")
	s.Contains(out, s.job)
	s.Contains(out, s.session)
	s.Contains(out, "workdir")
	s.Equal([]string{""}, s.roots, "one lookup, for the session's lease, and no rules load")
}

func (s *HookCwdSuite) TestAHandedGitCommandWithAnUnknownDestinationIsBlocked() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	out := s.run(s.line(`git -C "$checkout" status`))
	s.Contains(out, "deny")
	s.Contains(out, "workdir")
	s.Equal([]string{""}, s.roots, "one lookup, for the session's lease, and no rules load")
}

func (s *HookCwdSuite) TestAHandedCallWithoutACacheNeverUsesTheSession() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	s.env.CacheDir = testHookEnv().CacheDir
	out := s.run(s.line(fmt.Sprintf("git -C %q status", s.job)))
	s.Contains(out, "deny")
	s.Contains(out, "no cache dir")
	s.Contains(out, s.job)
	s.Empty(s.roots)
}

func (s *HookCwdSuite) TestAHandedWriteIntoTheCheckoutIsJudgedByIt() {
	s.runAs(filepath.Join(s.job, "magus"))
	s.handedBy()
	s.run(fmt.Sprintf(`{"cwd":%q,"tool_name":"Write","tool_input":{"file_path":%q}}`, s.session, filepath.Join(s.job, "x.go")))
	s.Contains(s.roots, s.job)
	s.NotContains(s.roots, "")
}

func (s *HookCwdSuite) TestALineIntoACheckoutRunningItsSameBinaryIsJudgedByIt() {
	s.Require().NoError(os.Remove(filepath.Join(s.job, "magus")))
	s.Require().NoError(os.Link(filepath.Join(s.session, "magus"), filepath.Join(s.job, "magus")))
	s.run(s.line(fmt.Sprintf("cd %s && gh pr create --title x", s.job)))
	s.Contains(s.roots, s.job)
}

func (s *HookCwdSuite) TestALineThatStaysInTheSessionIsJudgedWhereItRuns() {
	s.run(s.line("git status"))
	s.NotContains(s.roots, s.job)
	s.Contains(s.roots, "")
}

func (s *HookCwdSuite) TestALineIntoACheckoutWithAnotherBinaryIsNotJudgedByIt() {
	s.run(s.line(fmt.Sprintf("cd %s && ./magus run lint .", s.job)))
	s.NotContains(s.roots, s.job)
}

// StoreCheckoutDelegateSuite hands a leased call whose row records no checkout
// to the ./magus of the checkout its job store names. The row was forked in
// store, the repository's root. The session, a linked worktree, judges first.
type StoreCheckoutDelegateSuite struct {
	suite.Suite
	repo            *testkit.Repo
	store, session  string
	cacheDir, scrap string
	env             HookEnv
}

func TestStoreCheckoutDelegateSuite(t *testing.T) {
	suite.Run(t, new(StoreCheckoutDelegateSuite))
}

func (s *StoreCheckoutDelegateSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	s.store = s.repo.Root()
	s.session = s.repo.AddWorktree("session").Root()
	testkit.Isolate(s.T())
	s.cacheDir, s.scrap = s.T().TempDir(), s.T().TempDir()
	s.env = testHookEnv()
	s.env.OpenJobs = func(_ context.Context, root string) (*jobs.Store, error) {
		return jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.cacheDir, Root: root, DryRun: true}), nil
	}
	s.env.CacheDir = func(string) func(string) (string, error) {
		return func(string) (string, error) { return s.cacheDir, nil }
	}
	s.runAs(filepath.Join(s.session, "magus"))
	s.declare(jobtypes.Job{ID: "reader", State: jobtypes.StateDeclared, ReadOnly: true, Authority: s.repo.Head()})
}

func (s *StoreCheckoutDelegateSuite) runAs(bin string) {
	s.env.HookBinaryPath = func() (string, error) { return bin, nil }
}

// declare writes row through a store opened in the store checkout, which
// stamps that checkout as the one the row was forked in.
func (s *StoreCheckoutDelegateSuite) declare(row jobtypes.Job) {
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.cacheDir, Root: s.store})
	_, err := store.Update(s.T().Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
	s.Require().NoError(err)
}

// pin records own as the binary of another live row's worktree in the store checkout.
func (s *StoreCheckoutDelegateSuite) pin(own string) string {
	digest, err := jobs.BinaryDigest(own)
	s.Require().NoError(err)
	s.declare(jobtypes.Job{ID: "pinned", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"a.go"}}})
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.cacheDir, Root: s.session})
	_, err = store.RecordWorktree(s.T().Context(), "pinned", jobtypes.Worktree{Root: s.store, Binary: own, BinaryDigest: digest})
	s.Require().NoError(err)
	return own
}

// call is a hook call under lease writing into a scratch directory outside any checkout.
func (s *StoreCheckoutDelegateSuite) call(lease string) (HookCall, string) {
	claimInBaggage(s.T(), lease)
	input := fmt.Sprintf(`{"cwd":%q,"tool_name":"Write","tool_input":{"file_path":%q}}`, s.session, filepath.Join(s.scrap, "notes.txt"))
	return HookCall{
		Flags:  flags.ShellFlags{Transport: "hooks"},
		Argv:   []string{"shell", "--transport", "hooks"},
		Output: output.Options{Format: output.Text},
	}, input
}

func (s *StoreCheckoutDelegateSuite) hand(offered string, decision verdict.Decision) (handled bool, note, out string, err error) {
	call, input := s.call("reader")
	var stdout bytes.Buffer
	handled, note, err = s.env.delegateToStore(s.T().Context(), call, offered, verdict.Judgment{Decision: decision}, input, &stdout, &bytes.Buffer{})
	return handled, note, stdout.String(), err
}

func (s *StoreCheckoutDelegateSuite) TestARefusedCallIsHandedToTheStoreCheckoutsPinnedBinary() {
	own := s.pin(placeStub(s.T(), s.store, s.repo.Head(), "judged in the store checkout", 0))
	handled, note, out, err := s.hand(own, verdict.Deny)
	s.Require().NoError(err)
	s.True(handled)
	s.Empty(note)
	s.Equal("judged in the store checkout", out)
}

func (s *StoreCheckoutDelegateSuite) TestAnUnpinnedStoreBinaryIsDeclinedAndSaysWhy() {
	own := placeStub(s.T(), s.store, s.repo.Head(), "judged in the store checkout", 0)
	handled, note, out, err := s.hand(own, verdict.Deny)
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(out)
	s.Contains(note, "not by "+own)
	s.Contains(note, "no live job row records it")
}

func (s *StoreCheckoutDelegateSuite) TestADeferIsNeverHandedOn() {
	own := s.pin(placeStub(s.T(), s.store, s.repo.Head(), "judged in the store checkout", 0))
	handled, note, _, err := s.hand(own, verdict.Defer)
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(note)
}

func (s *StoreCheckoutDelegateSuite) TestNothingOfferedHandsNothingOn() {
	handled, note, _, err := s.hand("", verdict.Deny)
	s.Require().NoError(err)
	s.False(handled)
	s.Empty(note)
}

// delegatedJudgment is the delegate's side: the store binary accepts a call that lands
// in no checkout only when the call's lease names its checkout.
func (s *StoreCheckoutDelegateSuite) delegatedJudgment(lease string) (note, root string, err error) {
	own := placeStub(s.T(), s.store, s.repo.Head(), "", 0)
	s.runAs(own)
	call, input := s.call(lease)
	ctx := context.WithValue(s.T().Context(), delegatedByKey{}, filepath.Join(s.session, "magus"))
	return s.env.judgeInRoot(ctx, call, input, "", "")
}

func (s *StoreCheckoutDelegateSuite) TestTheStoreBinaryJudgesACallHandedToItUnderTheLease() {
	note, root, err := s.delegatedJudgment("reader")
	s.Require().NoError(err)
	s.Empty(root, "the call's own location stands, so its lease resolves as the session's did")
	s.Contains(note, s.store)
}

func (s *StoreCheckoutDelegateSuite) TestARowWithItsOwnCheckoutKeepsTheDelegateUnverified() {
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.cacheDir, Root: s.store})
	_, err := store.RecordWorktree(s.T().Context(), "reader", jobtypes.Worktree{Root: s.session})
	s.Require().NoError(err)
	_, _, err = s.delegatedJudgment("reader")
	s.Require().Error(err)
	s.Contains(err.Error(), "workdir")
}

func (s *StoreCheckoutDelegateSuite) TestAnUnleasedCallKeepsTheDelegateUnverified() {
	_, _, err := s.delegatedJudgment("")
	s.Require().Error(err)
	s.Contains(err.Error(), "workdir")
}
