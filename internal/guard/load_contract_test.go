package guard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/contract"
	jobstore "github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// authorityRows is a job store holding the given rows.
type authorityRows []job.Job

func (r authorityRows) List(context.Context, ...job.ListOption) ([]job.Job, error) { return r, nil }

// AuthorityContractSuite reproduces the incident of 2026-11-12. The root
// relinked while a worker was live, and the worker's binary, built from its
// authority, was refused as stale against the root's working tree.
type AuthorityContractSuite struct {
	suite.Suite
	root, authority string
	deps            Dependencies
}

func TestAuthorityContractSuite(t *testing.T) {
	suite.Run(t, new(AuthorityContractSuite))
}

// SetupTest commits this binary's contract in a checkout of magus as the
// authority, then moves the working tree to another contract.
func (s *AuthorityContractSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.git("init", "-q", "-b", "main")
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "go.mod"), fmt.Appendf(nil, "module %s\n\ngo 1.26\n", ownModule), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	carryOwnContract(s.T(), s.root)
	s.authority = s.commit("authority")
	carryContract(s.T(), s.root, "config another.key\n")
	s.deps = Dependencies{Binary: filepath.Join(s.root, "magus"), BinaryVersion: "v0-test"}
}

func (s *AuthorityContractSuite) git(args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", s.root, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...).CombinedOutput()
	s.Require().NoError(err, string(out))
	return strings.TrimSpace(string(out))
}

func (s *AuthorityContractSuite) commit(msg string) string {
	s.git("add", "-A")
	s.git("commit", "-q", "-m", msg)
	return s.git("rev-parse", "HEAD")
}

// at is the call's location, whose store holds the worker's row recording
// authority.
func (s *AuthorityContractSuite) at(authority string) location {
	return location{workspace: s.root, dir: s.root, cacheDir: s.T().TempDir(),
		rows: authorityRows{{ID: "worker", State: job.StateRunning, Authority: authority, CheckoutRoot: s.root}}}
}

// cause is why a failed load under lease is refused, for a row recording
// authority.
func (s *AuthorityContractSuite) cause(lease, authority string) unloadKind {
	return unloadCause(s.T().Context(), errMissingMember, s.at(authority), lease)
}

func (s *AuthorityContractSuite) TestTheWorkingTreeCarriesAnotherContract() {
	s.True(differs(contract.Check(s.root)))
}

func (s *AuthorityContractSuite) TestAFailedLoadIsStaleAgainstTheTreeTheCallIsJudgedBy() {
	s.Equal(unloadNone, s.cause("worker", s.authority), "a leased call reads its authority")
	s.Equal(unloadNone, s.cause("worker", s.authority+"+0123456789abcdef"), "a checkpoint token is read at its revision")
	s.Equal(unloadStale, s.cause("", s.authority), "an unleased call reads the working tree")
	s.Equal(unloadStale, s.cause("worker", ""), "so does a row with no authority")
	s.Equal(unloadStale, s.cause("worker", "0123456789abcdef0123456789abcdef01234567"), "an unreadable authority")
}

// A row pins the contract its call is judged by only while it is declared or
// running. An id forked again at a newer commit must not stay refused under the
// commit its ended row recorded.
func (s *AuthorityContractSuite) TestAnEndedRowPinsNothing() {
	moved := s.commit("another contract")
	carryOwnContract(s.T(), s.root)
	for _, state := range []job.State{job.StatePass, job.StateFail, job.StateNoReturn, job.StateExited} {
		at := s.at(moved)
		at.rows = authorityRows{{ID: "worker", State: state, Authority: moved, CheckoutRoot: s.root}}
		s.Equal(unloadNone, unloadCause(s.T().Context(), errMissingMember, at, "worker"), string(state))
	}
	s.Equal(unloadStale, s.cause("worker", moved), "a running row stays pinned")
}

func TestOnlyALiveRowPinsItsAuthorityRevision(t *testing.T) {
	for state, want := range map[job.State]string{
		job.StateDeclared: "abc", job.StateRunning: "abc",
		job.StateExited: "", job.StatePass: "", job.StateFail: "", job.StateNoReturn: "",
	} {
		got := authorityRevision(pinnedAuthority(job.Job{State: state, Authority: "abc+digest"}))
		assert.Equal(t, want, got, string(state))
	}
}

func (s *AuthorityContractSuite) TestRecoveryNamesTheJobCheckoutWhenTheCallLandsElsewhere() {
	moved := s.commit("another contract")
	carryOwnContract(s.T(), s.root)
	checkout := s.T().TempDir()
	at := s.at(moved)
	at.rows = authorityRows{{ID: "worker", State: job.StateRunning, Authority: moved, CheckoutRoot: checkout}}

	asked := rulesAnswer{unloaded: true, loadFailure: errMissingMember}
	s.Require().True(denyUnloaded(s.T().Context(), &asked, judgedCall{changes: true, lease: "worker"}, at))

	s.Equal(denyRuleStaleBinary, asked.rule)
	summary, _, _ := strings.Cut(asked.answer.Reason, "\n")
	s.Contains(summary, checkout)
	s.NotContains(summary, s.root)
	s.Contains(summary, "unleased orchestrator")
	s.Contains(asked.answer.Reason, "job exit worker")
}

func (s *AuthorityContractSuite) TestTheHolderStillEndsARowAtAnotherContract() {
	moved := s.commit("another contract")
	carryOwnContract(s.T(), s.root)
	at := s.at(moved)
	judge := func(line string) verdict.Decision {
		asked := rulesAnswer{unloaded: true, loadFailure: errMissingMember}
		denyUnloaded(s.T().Context(), &asked, judgedCall{command: line, dialect: DialectBash, changes: true, lease: "worker"}, at)
		return asked.answer.Decision
	}
	s.NotEqual(verdict.Deny, judge("./magus job exit worker --stdin < result.json"))
	s.Equal(verdict.Deny, judge("./magus job exit other --stdin < result.json"))
}

// OwnCheckoutContractSuite reproduces a row whose branch changed the contract.
// A matching ./magus is pinned in its checkout. Set against the session tree
// at the row's authority, that binary refused every call.
type OwnCheckoutContractSuite struct {
	suite.Suite
	session, checkout, authority string
	deps                         Dependencies
	row                          job.Job
}

func TestOwnCheckoutContractSuite(t *testing.T) {
	suite.Run(t, new(OwnCheckoutContractSuite))
}

// SetupTest commits a contract this binary does not embed as the authority.
// The job's branch, in a worktree, commits this binary's contract. Its
// ./magus is this test binary.
func (s *OwnCheckoutContractSuite) SetupTest() {
	// The job store, and the digest cache beside it, live under the user's state dir.
	s.T().Setenv("XDG_STATE_HOME", s.T().TempDir())
	s.session = s.T().TempDir()
	s.git(s.session, "init", "-q", "-b", "main")
	s.Require().NoError(os.WriteFile(filepath.Join(s.session, "go.mod"), fmt.Appendf(nil, "module %s\n\ngo 1.26\n", ownModule), 0o644))
	carryContract(s.T(), s.session, "config session.key\n")
	s.git(s.session, "add", "-A")
	s.git(s.session, "commit", "-q", "-m", "authority")
	s.authority = s.git(s.session, "rev-parse", "HEAD")
	s.Require().NoError(os.WriteFile(filepath.Join(s.session, "magus"), []byte("#!/bin/sh\n"), 0o755))

	s.checkout = filepath.Join(s.T().TempDir(), "checkout")
	s.git(s.session, "worktree", "add", "-q", "-b", "job", s.checkout)
	carryOwnContract(s.T(), s.checkout)
	s.git(s.checkout, "add", "-A")
	s.git(s.checkout, "commit", "-q", "-m", "change the contract")

	exe, err := os.Executable()
	s.Require().NoError(err)
	bin := filepath.Join(s.checkout, "magus")
	s.Require().NoError(os.Symlink(exe, bin))
	digest, err := jobstore.BinaryDigest(bin)
	s.Require().NoError(err)
	s.row = job.Job{ID: "worker", State: job.StateRunning, Authority: s.authority, CheckoutRoot: s.checkout, ForkedIn: s.session,
		Worktree: &job.Worktree{Root: s.checkout, Binary: bin, BinaryDigest: digest}}
	s.deps = Dependencies{Binary: bin, BinaryVersion: "v0-test", lease: "worker"}
}

func (s *OwnCheckoutContractSuite) git(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...).CombinedOutput()
	s.Require().NoError(err, string(out))
	return strings.TrimSpace(string(out))
}

// at is a call whose envelope stands in root, as a worker's session cwd does.
func (s *OwnCheckoutContractSuite) at(root string) location {
	return location{workspace: root, dir: root, cacheDir: s.T().TempDir(), rows: authorityRows{s.row}}
}

func (s *OwnCheckoutContractSuite) TestTheAuthorityCarriesAnotherContract() {
	skew, err := authorityContract(s.T().Context(), s.session, s.authority)
	s.Require().NoError(err)
	s.True(skew.Differs())
}

// cause is why a failed load under the worker's lease is refused in root.
func (s *OwnCheckoutContractSuite) cause(root string) unloadKind {
	return unloadCause(s.T().Context(), errors.New("magusfile.buzz:3:1: expected expression"), s.at(root), "worker")
}

func (s *OwnCheckoutContractSuite) TestALoadFailureUnderThePinnedBinaryIsNotStale() {
	for _, root := range []string{s.session, s.checkout} {
		s.Equal(unloadNone, s.cause(root), root)
	}
}

func (s *OwnCheckoutContractSuite) TestABinaryTheRowDoesNotPinIsStale() {
	s.row.Worktree.BinaryDigest = "sha256:0000"
	s.Equal(unloadStale, s.cause(s.session))
	s.row.Worktree.BinaryDigest = ""
	s.Equal(unloadStale, s.cause(s.session))
}

// The pin is hashed through the job store's digest cache, not rehashed on every call.
func (s *OwnCheckoutContractSuite) TestThePinIsHashedThroughTheStoreCache() {
	at := s.at(s.session)
	_, ok := pinnedCheckout(at, s.row)
	s.Require().True(ok)
	var cached []string
	s.Require().NoError(filepath.WalkDir(os.Getenv("XDG_STATE_HOME"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "binary-digests.jsonl" {
			cached = append(cached, path)
		}
		return err
	}))
	s.Len(cached, 1)
}

func (s *OwnCheckoutContractSuite) TestAnEndedRowsCheckoutJudgesNothing() {
	s.row.State = job.StateExited
	_, ok := pinnedCheckout(s.at(s.session), s.row)
	s.False(ok)
}

// The checkout carries its authority's contract, so its checkout.bootstrap
// script places a matching ./magus there.
func (s *OwnCheckoutContractSuite) TestAMismatchedPinnedBinaryIsServedTheCheckoutBootstrap() {
	s.git(s.checkout, "reset", "-q", "--hard", s.authority)
	declareCheckoutHook(s.T(), s.checkout)
	say := jobCheckoutFix(s.T().Context(), s.checkout, s.row).say
	s.Contains(say, "places a matching ./magus")
	s.Contains(say, fmt.Sprintf("buzz %s -- -C %s`", testCheckoutHook, s.checkout))
}

// The checkout's contract moved off its authority's, so its script builds there.
func (s *OwnCheckoutContractSuite) TestAMovedContractIsServedTheCheckoutBootstrap() {
	carryContract(s.T(), s.checkout, "config third.key\n")
	declareCheckoutHook(s.T(), s.checkout)
	say := jobCheckoutFix(s.T().Context(), s.checkout, s.row).say
	s.Contains(say, "builds a ./magus matching its moved contract")
	s.Contains(say, fmt.Sprintf("buzz %s -- -C %s`", testCheckoutHook, s.checkout))
	s.Contains(say, "no script serves "+intoSituation+", so this falls back")
}

// movedAndServed moves the checkout's contract, leaves a change in it, and indexes
// the script serving intoSituation in the main checkout.
func (s *OwnCheckoutContractSuite) movedAndServed() {
	carryContract(s.T(), s.checkout, "config third.key\n")
	s.Require().NoError(os.WriteFile(filepath.Join(s.checkout, "notes.txt"), []byte("draft\n"), 0o644))
	declareCheckoutHook(s.T(), s.checkout)
	declareCheckoutHook(s.T(), s.session)
	servesPlacement(s.T(), s.session)
}

// Naming the route loosens nothing: the worker's own changes stay refused, and so
// does its build of ./magus.
func (s *OwnCheckoutContractSuite) TestAMovedCheckoutStillRefusesTheWorker() {
	s.movedAndServed()
	for _, line := range []string{"git commit -qam x", "git checkout -- notes.txt", "touch notes.txt"} {
		asked := rulesAnswer{unloaded: true, loadFailure: errMissingMember}
		call := judgedCall{changes: true, lease: "worker", command: line, dialect: DialectBash}
		s.True(denyUnloaded(s.T().Context(), &asked, call, s.at(s.checkout)), line)
	}
	command := fmt.Sprintf("./magus buzz %s -- -C %s", testCheckoutHook, s.checkout)
	s.True(denyCheckoutBootstrap(s.T().Context(), s.deps, command, testCheckoutHook, s.checkout).refused())
}

// The root, acting in the moved checkout, is served the line, which passes the guard
// from the main checkout though the tree holds changes. A worker is served nothing:
// the script refuses a lease.
func (s *OwnCheckoutContractSuite) TestTheRootIsServedTheIntoLine() {
	s.movedAndServed()
	ctx := context.WithValue(s.T().Context(), locationKey{}, s.at(s.checkout))
	fix := binaryRemedy(ctx, true, s.checkout, "", true)
	s.Contains(fix.say, "builds a ./magus matching its moved contract from that checkout's own tree")
	s.Contains(fix.say, "--into "+s.checkout)
	s.NotContains(fix.say, " -C ")
	s.NotContains(fix.say, mainCheckout)
	next := fix.next(ctx, denyRuleStaleBinary)
	s.Require().Len(next, 1)
	s.Equal([]string{"buzz", "hack/dev/bootstrap-worktree.buzz", "--", "--job", "worker", "--into", s.checkout}, next[0].Argv[1:])
	s.True(recoveryLine(ctx, next[0].Run, DialectBash, "", true, s.at(s.session)), next[0].Run)

	worker := binaryRemedy(ctx, true, s.checkout, "worker", false)
	s.Contains(worker.say, "--into "+s.checkout)
	s.Empty(worker.next(ctx, denyRuleStaleBinary))
}

func (s *OwnCheckoutContractSuite) TestAMismatchWithNoScriptSaysItFellBack() {
	carryContract(s.T(), s.checkout, "config third.key\n")
	s.Contains(jobCheckoutFix(s.T().Context(), s.checkout, s.row).say, "declares no checkout.bootstrap script, so this falls back to a release")
}

func TestLoadContractNamesTheTriggerPaths(t *testing.T) {
	for _, p := range []string{
		"internal/spell/gen/decls/magus.buzz",
		"internal/interp/bindings/gen/bridge/boundary_objects.go",
		"std/gen/std-api.lock",
		"internal/commands/testdata/api-go.lock",
		"libs/gopherbuzz/checker_members.go",
		"libs/gopherbuzz/compiler.go",
	} {
		assert.True(t, loadContract(p), p)
	}
	for _, p := range []string{
		"run.go",
		"libs/gopherbuzz/checker_test.go",
		"libs/gopherbuzz/vm.go",
		"internal/spell/gen/types/quote.buzz",
		"docs/index.md",
	} {
		assert.False(t, loadContract(p), p)
	}
}

// contractCheckout is a checkout of magus with a base commit, then one commit changing the
// host declarations and one changing a doc, returning the three commits.
func contractCheckout(t *testing.T) (root string, base, decls, doc string) {
	t.Helper()
	root = t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", root, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	git("init", "-q", "-b", "main")
	write("go.mod", fmt.Sprintf("module %s\n\ngo 1.26\n", ownModule))
	write("magus.yaml", "{}\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base = git("rev-parse", "HEAD")
	write("internal/spell/gen/decls/magus.buzz", "export fun x() > void {}\n")
	git("add", "-A")
	git("commit", "-q", "-m", "decls")
	decls = git("rev-parse", "HEAD")
	write("docs/a.md", "a\n")
	git("add", "-A")
	git("commit", "-q", "-m", "doc")
	doc = git("rev-parse", "HEAD")
	git("reset", "-q", "--hard", base)
	return root, base, decls, doc
}

// A pick that changes the load contract is refused while the tree loads, served the dry
// run instead; the rest of a pick and an ordinary one run.
func TestContractPickIsRefusedOnlyForTheLoadContract(t *testing.T) {
	root, base, decls, doc := contractCheckout(t)
	at := location{workspace: root, dir: root}
	ctx := context.Background()
	deny := func(line string) string { return denyContractPick(ctx, Dependencies{}, at, line, DialectBash) }

	assert.Contains(t, deny("git cherry-pick "+decls), "changes the load contract (internal/spell/gen/decls/magus.buzz)")
	assert.Contains(t, deny(fmt.Sprintf("git cherry-pick -x %s..%s", base, doc)), "load contract")
	assert.Contains(t, deny("git merge "+decls), "load contract")
	assert.Empty(t, deny("git cherry-pick "+doc), "an ordinary pick")
	assert.Empty(t, deny("git cherry-pick --continue"))
	assert.Empty(t, deny("git merge --ff-only "+decls), "a fast-forward lands a tree something already built")
	assert.Empty(t, denyContractPick(ctx, Dependencies{LoadFailure: assert.AnError}, at, "git cherry-pick "+decls, DialectBash),
		"while the tree does not load, finishing the pick is the way out")
}
