package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/guard/steps"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/clikit/output"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// StoreCheckoutSuite reproduces a read-only row forked from a job checkout
// with no --checkout. The row records the job checkout's head as its authority
// and no checkout. The session's binary loads its own working tree but not
// that authority, so every call the row's holder made was refused.
type StoreCheckoutSuite struct {
	suite.Suite
	session, store, authority string
	reader, pinner            jobtypes.Job
	deps                      Dependencies
}

func TestStoreCheckoutSuite(t *testing.T) {
	suite.Run(t, new(StoreCheckoutSuite))
}

// SetupTest commits a contract this binary does not embed as the authority and
// leaves this binary's contract uncommitted in the session. The store checkout,
// a worktree, commits this binary's contract. Its ./magus is this test binary,
// pinned by another live row.
func (s *StoreCheckoutSuite) SetupTest() {
	s.T().Setenv("XDG_STATE_HOME", s.T().TempDir())
	s.session = s.T().TempDir()
	s.git(s.session, "init", "-q", "-b", "main")
	s.Require().NoError(os.WriteFile(filepath.Join(s.session, "go.mod"), fmt.Appendf(nil, "module %s\n\ngo 1.26\n", ownModule), 0o644))
	carryContract(s.T(), s.session, "config session.key\n")
	s.git(s.session, "add", "-A")
	s.git(s.session, "commit", "-q", "-m", "authority")
	s.authority = s.git(s.session, "rev-parse", "HEAD")
	// A checkout with no ./magus is refused before its contract is read.
	s.Require().NoError(os.WriteFile(filepath.Join(s.session, "magus"), []byte("#!/bin/sh\n"), 0o755))

	s.store = filepath.Join(s.T().TempDir(), "store")
	s.git(s.session, "worktree", "add", "-q", "-b", "store", s.store)
	carryOwnContract(s.T(), s.store)
	s.git(s.store, "add", "-A")
	s.git(s.store, "commit", "-q", "-m", "carry this binary's contract")
	carryOwnContract(s.T(), s.session)

	exe, err := os.Executable()
	s.Require().NoError(err)
	bin := filepath.Join(s.store, "magus")
	s.Require().NoError(os.Symlink(exe, bin))
	digest, err := jobs.BinaryDigest(bin)
	s.Require().NoError(err)
	s.pinner = jobtypes.Job{ID: "pinner", State: jobtypes.StateRunning, Authority: s.authority, CheckoutRoot: s.store,
		Worktree: &jobtypes.Worktree{Root: s.store, Binary: bin, BinaryDigest: digest}}
	s.reader = jobtypes.Job{ID: "reader", State: jobtypes.StateRunning, ReadOnly: true, Authority: s.authority, ForkedIn: s.store}
	s.deps = Dependencies{Binary: exe, BinaryVersion: "v0-test", lease: "reader"}
}

func (s *StoreCheckoutSuite) git(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...).CombinedOutput()
	s.Require().NoError(err, string(out))
	return strings.TrimSpace(string(out))
}

// at is a call whose envelope stands in the session, as the holder's cwd did.
func (s *StoreCheckoutSuite) at(rows ...jobtypes.Job) location {
	return location{workspace: s.session, dir: s.session, cacheDir: s.T().TempDir(), rows: authorityRows(rows)}
}

func (s *StoreCheckoutSuite) cause(at location) unloadKind {
	return unloadCause(s.T().Context(), errMissingMember, at, "reader")
}

func (s *StoreCheckoutSuite) TestTheMeasuredRowIsJudgedInItsStoreCheckout() {
	skew, err := judgedContract(s.T().Context(), s.at(s.reader, s.pinner), "reader", s.session)
	s.Require().NoError(err)
	s.False(skew.Differs())
	s.Equal(unloadNone, s.cause(s.at(s.reader, s.pinner)))
}

func (s *StoreCheckoutSuite) TestAnUnpinnedStoreBinaryIsRefusedWithTheRoute() {
	skew, err := judgedContract(s.T().Context(), s.at(s.reader), "reader", s.session)
	s.Require().NoError(err)
	s.True(skew.Differs())
	asked := rulesAnswer{unloaded: true, loadFailure: errMissingMember}
	s.Require().True(denyUnloaded(s.T().Context(), &asked, judgedCall{changes: true, lease: "reader"}, s.at(s.reader)))
	s.Contains(asked.answer.Reason, "Job reader records no checkout")
	s.Contains(asked.answer.Reason, "`./magus job fork reader --checkout <dir>`")
	s.Contains(asked.answer.Reason, "`./magus job exit reader`")
}

func (s *StoreCheckoutSuite) TestAnotherStoreBinaryIsOfferedToTheHook() {
	bin := filepath.Join(s.store, "magus")
	s.Require().NoError(os.Remove(bin))
	placeStub(s.T(), s.store, "", "", 0)
	ctx, offered := withStoreJudge(s.T().Context())
	d := authorityRecovery(ctx, s.at(s.reader), "reader", s.authority).full()
	s.Equal(bin, offered.binary())
	s.Contains(d, "./magus job fork reader --checkout <dir>")
	s.Contains(d, "only while a live row pins it")
}

func (s *StoreCheckoutSuite) TestAGoneStoreCheckoutIsNamedAndOffersNothing() {
	s.reader.ForkedIn = filepath.Join(s.T().TempDir(), "gone")
	ctx, offered := withStoreJudge(s.T().Context())
	d := authorityRecovery(ctx, s.at(s.reader), "reader", s.authority).full()
	s.Empty(offered.binary())
	s.Contains(d, s.reader.ForkedIn+", the checkout its job store names for it, is gone")
	s.Contains(d, "./magus job fork reader --checkout <dir>")
}

func (s *StoreCheckoutSuite) TestARowWithARecordedCheckoutIsJudgedAsBefore() {
	s.reader.CheckoutRoot = s.session
	skew, err := judgedContract(s.T().Context(), s.at(s.reader, s.pinner), "reader", s.session)
	s.Require().NoError(err)
	s.True(skew.Differs())
	ctx, offered := withStoreJudge(s.T().Context())
	s.Contains(authorityRecovery(ctx, s.at(s.reader, s.pinner), "reader", s.authority).Say, "reconcile it in")
	s.Empty(offered.binary())
}

func (s *StoreCheckoutSuite) TestAnUnleasedCallReadsTheWorkingTree() {
	skew, err := judgedContract(s.T().Context(), s.at(s.reader), "", s.session)
	s.Require().NoError(err)
	s.False(skew.Differs())
	s.Equal(s.session, skew.Root)
}

// commandSpans are the backticked spans of text that read as a command: a
// program and an argument, or an environment prefix.
func commandSpans(text string) []string {
	var spans []string
	for i, part := range strings.Split(text, "`") {
		words := strings.Fields(part)
		if i%2 == 0 || len(words) < 2 {
			continue
		}
		switch first := words[0]; {
		case strings.Contains(first, "="), path.Base(first) == "magus", first == "git", first == "go":
			spans = append(spans, part)
		}
	}
	return spans
}

// sequenced reports text that hands its reader steps in order: a span, then
// another joined by "then" or by "each alone on its line".
func sequenced(text string) bool {
	parts := strings.Split(text, "`")
	for i := 2; i+1 < len(parts); i += 2 {
		if strings.Contains(parts[i], "then") || strings.Contains(parts[i], "each alone on its line") {
			return true
		}
	}
	return false
}

// asCheckout is text with the judging test binary's path read as the
// checkout's ./magus, the binary a remedy names outside a test.
func asCheckout(t *testing.T, text string) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return strings.ReplaceAll(text, shellWord(exe), "./magus")
}

// replayLine is the one command a denial's verdict line hands its reader.
func replayLine(t *testing.T, denial string) string {
	t.Helper()
	say, _, _ := strings.Cut(asCheckout(t, denial), "\n")
	spans := commandSpans(say)
	require.Len(t, spans, 1, "the verdict hands one command: %q", say)
	return spans[0]
}

func TestEveryStaleRemedyReplaysAsTheRoleThatRunsIt(t *testing.T) {
	root := t.TempDir()
	declareCheckoutHook(t, root)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	at := magusRepoAt
	at.workspace = root
	for _, cause := range []unloadKind{unloadStale, unloadNoBinary} {
		for _, call := range []judgedCall{{what: "this command", builds: true}, {what: "this command", lease: "lease-a"}} {
			d := staleBinaryDenial(t.Context(), call, cause, nil, true, root)
			line := replayLine(t, d.Say)
			assert.True(t, recoveryLine(t.Context(), line, DialectBash, "", true, at), "lease %q: %s", call.lease, line)
			assert.NotContains(t, d.Say, " then ")
			assert.NotContains(t, d.full(), "job pin")
		}
	}
}

func TestThePlacementRemedyRunsTheCheckoutBootstrapScript(t *testing.T) {
	root := t.TempDir()
	declareCheckoutHook(t, root)
	fix := placementFix(t.Context(), root, jobtypes.Job{ID: "lease-a"}, false)
	assert.Contains(t, fix, fmt.Sprintf("buzz %s -- -C %s", testCheckoutHook, root))
	assert.Len(t, commandSpans(asCheckout(t, fix)), 1, fix)
	assert.NotContains(t, fix, "job pin")
	assert.NotContains(t, fix, "job advance")
}

// Catches is the one line a reader meets; Why is reasoning that may quote
// several commands, so only Catches is held to one.
func TestNoCatalogRowHandsASequence(t *testing.T) {
	for _, e := range ruleDocRegistry {
		text := e.doc.Catches
		assert.False(t, sequenced(text), "rule %s hands steps in order: %q", e.doc.Name, text)
		assert.LessOrEqual(t, len(commandSpans(text)), 1, "rule %s holds two command spans: %q", e.doc.Name, text)
	}
}

// errMissingMember is what a ./magus built before `magus\guard.builtins` reports for a tree
// that calls it: no BZZ code, only the sentence.
var errMissingMember = errors.New(`magusfile: exec magusfile.buzz: buzz: line 15:8: object guard has no field or method "builtins"`)

// declareGuardRule gives root a magusfile that registers a guard rule, which is all a
// fresh worktree shows before any policy has loaded in its cache.
func declareGuardRule(t *testing.T, root string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("import \"magus\";\nmagus\\guard.command(judge);\n"), 0o644))
}

// judgeUnloaded judges line in a session of its own, so each deny is a first firing.
func judgeUnloaded(ctx context.Context, deps Dependencies, line string) verdict.Judgment {
	return Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: line})
}

// shortDeny asserts the inline shape of a first firing under rule: the verdict opening
// with say, nothing but the nothing-ran note between it and the ref, and no served next.
// It returns the full verdict stored behind the ref.
func shortDeny(t *testing.T, cacheDir string, v verdict.Judgment, rule denyRuleName, say string) string {
	t.Helper()
	assert.Equal(t, verdictWithRule(verdict.Deny, string(rule)), unworded(v))
	ref := verdictRef.FindString(v.Reason)
	require.NotEmpty(t, ref, "the deny cites its stored verdict: %q", v.Reason)
	shown, cited, ok := strings.Cut(v.Reason, "\ndetails: ")
	require.True(t, ok, v.Reason)
	assert.Equal(t, hint.NextForDenial(ref).Run, cited)
	verdict, note, _ := strings.Cut(shown, "\n")
	assert.Equal(t, say, verdict)
	assert.NotContains(t, note, "\n", "only the nothing-ran line sits between the verdict and the ref")
	stored, err := loggedPayload(cacheDir, ref)
	require.NoError(t, err)
	return string(stored)
}

// servedDeny is shortDeny for a deny that serves next: the one command sits between the
// verdict and the ref, and is the verdict's only served next.
func servedDeny(t *testing.T, cacheDir string, v verdict.Judgment, rule denyRuleName, say string, next types.NextStep) string {
	t.Helper()
	require.Len(t, v.NextSteps, 1, v.Reason)
	assert.Equal(t, verdict.NextStep(next), v.NextSteps[0])
	v.NextSteps = nil
	assert.Equal(t, verdictWithRule(verdict.Deny, string(rule)), unworded(v))
	shown, cited, ok := strings.Cut(v.Reason, "\ndetails: ")
	require.True(t, ok, v.Reason)
	ref := verdictRef.FindString(cited)
	require.NotEmpty(t, ref, "the deny cites its stored verdict: %q", v.Reason)
	assert.Equal(t, hint.NextForDenial(ref).Run, cited)
	before, ok := strings.CutSuffix(shown, "\nnext:\n  "+next.Run)
	require.True(t, ok, "the one command closes the inline verdict: %q", shown)
	verdict, note, _ := strings.Cut(before, "\n")
	assert.Equal(t, say, verdict)
	assert.NotContains(t, note, "\n", "only the nothing-ran line sits between the verdict and the command")
	stored, err := loggedPayload(cacheDir, ref)
	require.NoError(t, err)
	return string(stored)
}

// workerPlacementRun is the one command a leased worker is served in place of a build.
const workerPlacementRun = `"<main checkout>/magus" buzz hack/dev/bootstrap-worktree.buzz -- --job lease-a --from "<main checkout>"`

// servesPlacement indexes the script serving the placement of ./magus.
func servesPlacement(t *testing.T, root string) {
	t.Helper()
	servesScript(t, root, "hack/dev/bootstrap-worktree.buzz", "place ./magus and a lease in a job's worktree",
		placementSituation+" -- --job {lease} --from {checkout}", placementSituation+"/into -- --job {lease} --into {checkout}")
}

// staleOwnSay(root) is the verdict a stale-binary deny opens with in the
// checkout of magus at root, whoever asks.
func staleOwnSay(root string) string {
	return fmt.Sprintf("./magus was built from another contract than this tree carries and cannot load its guard policy; "+
		"%s.", rebuildOwnFix(root))
}

// rebuildOwnFix is the fix the root is handed for a ./magus at root that cannot
// load the tree. It names root's checkout.bootstrap script, or the release.
func rebuildOwnFix(root string) string {
	return binaryRemedy(context.Background(), true, root, "", true).say
}

// ownRemedyWhy is the reason rebuildOwnFix's fix carries.
func ownRemedyWhy(root string) string {
	return binaryRemedy(context.Background(), true, root, "", true).why
}

// noBinaryOwnSay is the verdict a checkout of magus at root with no ./magus opens with.
func noBinaryOwnSay(root string) string {
	return fmt.Sprintf("this checkout has no ./magus to load its guard policy; %s.", rebuildOwnFix(root))
}

// A fresh worktree has no ./magus and no recorded policy: the magusfile showing a guard
// rule is the only evidence there is, and the judge is a PATH magus that cannot load it.
// Writes are denied; reads and the bootstrap pass.
func TestFreshWorktreeWithoutABinaryDeniesWrites(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	root := ownCheckout(t, ctx, false)
	declareGuardRule(t, root)
	deps := unloadedDependencies(errMissingMember)

	for _, line := range []string{"touch notes.txt", "git commit -m x", "./magus agent install", "git push origin HEAD:topic"} {
		stored := shortDeny(t, cacheDir, judgeUnloaded(ctx, deps, line), denyRuleStaleBinary, noBinaryOwnSay(root))
		assert.Contains(t, stored, "changes state, and the guard policy that would judge it is not running:", line)
		assert.Contains(t, stored, "\n  worktree: the magusfile failed to load: "+errMissingMember.Error(), line)
		assert.Contains(t, stored, "see: "+ruleDocsBase+"stale-binary/", line)
	}

	for _, line := range []string{
		"ls -la",
		"git status",
		"git log --oneline -3",
		"cat go.mod | head -3",
		"GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .",
	} {
		v := judgeUnloaded(ctx, deps, line)
		assert.NotEqual(t, verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
	}

	edit := Judge(ctx, deps, Request{Input: filepath.Join(root, "main.go"), IsPath: true, Host: "claude-code", Session: "s1"})
	stored := shortDeny(t, cacheDir, edit, denyRuleStaleBinary, noBinaryOwnSay(root))
	assert.True(t, strings.HasPrefix(stored, noBinaryOwnSay(root)+"\nthis file write changes state"), stored)
}

// A failure that is not stale-shaped still denies in a checkout with no ./magus, and says
// so rather than blaming the version.
func TestUnloadedTreeWithoutABinaryNamesTheMissingBinary(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	root := ownCheckout(t, ctx, false)
	declareGuardRule(t, root)

	v := judgeUnloaded(ctx, unloadedDependencies(errors.New("magusfile.buzz:3:1: expected expression")), "touch notes.txt")
	stored := shortDeny(t, cacheDir, v, denyRuleStaleBinary, noBinaryOwnSay(root))
	assert.NotContains(t, stored, "older than")
}

// PATH magus in a checkout that builds magus from source answers only the
// bootstrap, even when its own policy would load.
func TestPathMagusInAFromSourceCheckoutJudgesNothing(t *testing.T) {
	ctx, _ := spawnFixture(t)
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)

	own := filepath.Join(root, "magus")
	same := ForeignJudgeDeps(Dependencies{}, root, own)
	require.NoError(t, same.LoadFailure, "the checkout's own ./magus judges")

	deps := ForeignJudgeDeps(unloadedDependencies(errStaleLoad), root, "/usr/local/bin/magus")
	require.ErrorIs(t, deps.LoadFailure, errNotCheckoutBinary)
	assert.Equal(t, unloadNoBinary, unloadCause(ctx, deps.LoadFailure, location{workspace: root}, ""))

	v := judgeUnloaded(ctx, deps, "touch notes.txt")
	assert.Equal(t, verdict.Deny, v.Decision, v.Reason)
	assert.Contains(t, v.Reason, rebuildOwnFix(root))
}

func TestPathMagusDropsTheStepRules(t *testing.T) {
	ctx, _ := spawnFixture(t)
	root := ownCheckout(t, ctx, true)
	deps := Dependencies{
		StepRule: func(string) steps.Rule { return nil },
		ApprovedStepRule: func(context.Context, string) (steps.Rule, error) {
			return nil, errStaleLoad
		},
	}
	deps = ForeignJudgeDeps(deps, root, "/usr/local/bin/magus")
	assert.Nil(t, deps.StepRule)
	assert.Nil(t, deps.ApprovedStepRule)
}

// No rule showing or recorded still denies a change while nothing loads.
func TestUnloadedTreeWithoutAVisibleRuleDeniesAChange(t *testing.T) {
	ctx, _ := spawnFixture(t)
	ownCheckout(t, ctx, false)
	v := judgeUnloaded(ctx, unloadedDependencies(errMissingMember), "touch notes.txt")
	assert.Equal(t, verdict.Deny, v.Decision, v.Reason)
}

// A contract that differs is no reason to refuse while the binary still loads
// the tree. Only a failed load is, which the tests below cover.
func TestABinaryOfAnotherContractThatLoadsTheTreeMayChangeIt(t *testing.T) {
	ctx, _ := spawnFixture(t)
	root := ownCheckout(t, ctx, true)
	require.True(t, differs(contract.Check(root)))

	v := Judge(ctx, testDependencies(), Request{Input: "touch notes.txt", Host: "claude-code", Session: "s1"})

	assert.NotEqual(t, verdict.Deny, v.Decision, v.Reason)
}

// unknownRuleWorkspace commits, in a repository that is not magus, a policy
// naming a built-in rule this binary lacks, and returns what the hook loads.
func unknownRuleWorkspace(t *testing.T) (context.Context, Dependencies) {
	t.Helper()
	ctx, cacheDir := spawnFixture(t)
	root := hookLocation(ctx, Dependencies{}).workspace
	for name, body := range map[string]string{
		"magus.yaml":     "{}\n",
		"magusfile.buzz": "import \"magus\";\nmagus\\guard.builtins({\"no-such-rule\": {\"decision\": \"deny\"}});\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(body), 0o644))
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "policy"}} {
		out, err := exec.Command("git", append([]string{"-C", root, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	deps, _ := NewDependencies(ctx, Wiring{Root: root, CacheDir: func(string) (string, error) { return cacheDir, nil }})
	require.ErrorContains(t, deps.LoadFailure, `unknown built-in rule "no-such-rule"`)
	return ctx, deps
}

func TestAPolicyNamingAnUnknownRuleRefusesAChange(t *testing.T) {
	ctx, deps := unknownRuleWorkspace(t)

	v := judgeUnloaded(ctx, deps, "touch notes.txt")

	want := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: v.Reason, Rule: string(denyRuleStaleBinary)}
	assert.Equal(t, want, v)
}

func TestAPolicyNamingAnUnknownRuleLetsTheRepairRun(t *testing.T) {
	ctx, deps := unknownRuleWorkspace(t)

	for _, line := range []string{"git status", "magus self update"} {
		v := judgeUnloaded(ctx, deps, line)
		assert.NotEqual(t, verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
	}
}

// A ./magus older than the tree denies an edit, a spawn, a push and a state-writing magus
// verb, and passes the reads and the rebuild.
func TestStaleBinaryDeniesEveryWriteSeam(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)
	deps := unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))

	for _, line := range []string{"git push origin HEAD:topic", "./magus agent harness install", "./magus config set --global key=log.format,value=json", "touch notes.txt"} {
		stored := shortDeny(t, cacheDir, judgeUnloaded(ctx, deps, line), denyRuleStaleBinary, staleOwnSay(root))
		assert.Contains(t, stored, fmt.Sprintf("\n%s\n", ownRemedyWhy(root)), line)
		assert.NotContains(t, stored, "magus.old", line)
	}

	spawn := Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	assert.True(t, strings.HasPrefix(shortDeny(t, cacheDir, spawn, denyRuleStaleBinary, staleOwnSay(root)), staleOwnSay(root)+"\na subagent spawn changes state"))

	edit := Judge(ctx, deps, Request{Input: filepath.Join(root, "main.go"), IsPath: true, Host: "claude-code", Session: "s1"})
	assert.Contains(t, shortDeny(t, cacheDir, edit, denyRuleStaleBinary, staleOwnSay(root)), "\nthis file write changes state")

	for _, line := range []string{
		"ls", "git status", "git diff --stat", "./magus describe job x", "./magus affected --explain test", "./magus run go-build .",
		"GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .",
		ownBootstrapLine(root),
	} {
		v := judgeUnloaded(ctx, deps, line)
		assert.NotEqual(t, verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
	}
}

// A repeat within a session keeps the cause and its repair. The glue reads that first
// line into the trail of a call no magus could judge.
func TestStaleBinaryRepeatKeepsTheCause(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)
	deps := unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))

	first := Judge(ctx, deps, Request{Input: "touch a", Host: "claude-code", Session: "s1"})
	shortDeny(t, cacheDir, first, denyRuleStaleBinary, staleOwnSay(root))
	repeat := Judge(ctx, deps, Request{Input: "touch b", Host: "claude-code", Session: "s1"})
	assert.True(t, strings.HasPrefix(repeat.Reason, staleOwnSay(root)), repeat.Reason)
}

// StaleBinaryRemedySuite pins the fix a stale ./magus names: the relink for the
// root, and the placement for a worker, whose relink no row would pin.
type StaleBinaryRemedySuite struct {
	suite.Suite
	layers   ctxLayers
	cacheDir string
	root     string
	deps     Dependencies
}

func TestStaleBinaryRemedySuite(t *testing.T) {
	suite.Run(t, new(StaleBinaryRemedySuite))
}

func (s *StaleBinaryRemedySuite) SetupTest() {
	s.layers, _ = fleetLayers(s.T(), fixture.FleetLeases()[0])
	s.cacheDir = hookLocation(s.layers.of(s.T()), Dependencies{}).cacheDir
	s.root = ownCheckout(s.T(), s.layers.of(s.T()), true)
	declareGuardRule(s.T(), s.root)
	servesPlacement(s.T(), s.root)
	declareCheckoutHook(s.T(), s.root)
	commitAuthority(s.T(), s.layers.of(s.T()), s.root)
	s.deps = unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))
}

func (s *StaleBinaryRemedySuite) worker(session, line string) verdict.Judgment {
	return Judge(s.layers.of(s.T()), s.deps, Request{Input: line, Host: "claude-code", Session: session, Lease: "lease-a"})
}

func (s *StaleBinaryRemedySuite) TestTheRootIsToldToRelink() {
	shortDeny(s.T(), s.cacheDir, judgeUnloaded(s.layers.of(s.T()), s.deps, "touch notes.txt"), denyRuleStaleBinary, staleOwnSay(s.root))
}

func (s *StaleBinaryRemedySuite) TestAWorkerIsToldToAskForTheScript() {
	v := s.worker("s1", "touch internal/ledger/notes.txt")
	s.Equal(verdict.Deny, v.Decision)
	s.Contains(v.Reason, "ask the main session to ready this checkout with its checkout.bootstrap script")
	s.NotContains(v.Reason, ward.RelinkAt(s.root))
}

func (s *StaleBinaryRemedySuite) TestTheWorkersPlacementPasses() {
	v := s.worker("p", workerPlacementRun)
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *StaleBinaryRemedySuite) TestAWorkersRelinkIsDenied() {
	s.Equal(verdict.Deny, s.worker("r", ward.RelinkAt(s.root)).Decision)
}

func (s *StaleBinaryRemedySuite) TestAWorkersRebuildIsDenied() {
	s.Equal(verdict.Deny, s.worker("w", "./magus run go-build .").Decision)
}

func (s *StaleBinaryRemedySuite) TestAWorkersBootstrapIsDenied() {
	s.Equal(verdict.Deny, s.worker("wb", ward.BootstrapCommand).Decision)
}

// A worker whose placed ./magus was built ahead of its checkout fast-forwards its own branch
// to that commit, which neither the stale binary nor lease-vcs refuses; any other way of
// moving the branch stays denied.
func TestStaleBinaryLetsAWorkerFastForwardToItsBinary(t *testing.T) {
	ctx, _ := fleetFixture(t, fixture.FleetLeases()[0])
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)
	deps := unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))
	judge := func(session, line string) verdict.Judgment {
		return Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: session, Lease: "lease-a"})
	}

	for i, line := range []string{"git merge --ff-only f1980cc5c", "git merge f1980cc5c3224cc9fca99c41a9f03415fd77db4b --ff-only"} {
		v := judge("ff"+strconv.Itoa(i), line)
		assert.NotEqual(t, verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
	}
	for i, line := range []string{
		"git merge f1980cc5c",
		"git merge --ff-only main",
		"git reset --hard f1980cc5c",
		"git -C ../sibling merge --ff-only f1980cc5c",
		"git merge --ff-only f1980cc5c && git push",
	} {
		v := judge("other"+strconv.Itoa(i), line)
		assert.Equal(t, verdict.Deny, v.Decision, line)
	}
}

// A read-only scout may still record its work while the binary is stale: `job exec`,
// `job exit` and `buzz --record` pass for it, and stay denied for a lease that writes.
func TestStaleBinaryLetsAReadOnlyScoutRecord(t *testing.T) {
	scout := jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateRunning, Registered: 1}
	ctx, _ := fleetFixture(t, fixture.FleetLeases()[0], scout)
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)
	deps := unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))

	for _, line := range []string{
		"./magus job exec scout",
		"./magus job exit scout --stdin <<'EOF'\n{}\nEOF",
		"./magus buzz --record probe.buzz",
		"export BAGGAGE=magus.lease=scout && ./magus job exit scout --stdin <<'EOF'\n{}\nEOF",
	} {
		v := Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: line, Lease: "scout"})
		assert.NotEqual(t, verdict.Deny, v.Decision, "%s: %s", line, v.Reason)

		writer := Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: "writer " + line, Lease: "lease-a"})
		assert.Equal(t, verdict.Deny, writer.Decision, line)
	}
	for _, line := range []string{"./magus buzz probe.buzz", "./magus job fork x --read-only", "./magus job exit scout > out.json"} {
		v := Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: line, Lease: "scout"})
		assert.Equal(t, verdict.Deny, v.Decision, line)
	}
}

// A holder whose judge cannot load the tree still ends its own row, and only its own.
func TestStaleBinaryLetsAHolderExitItsOwnRow(t *testing.T) {
	ctx, _ := fleetFixture(t, fixture.FleetLeases()[0])
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)
	deps := unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))

	for _, line := range []string{
		"./magus job exit lease-a --stdin <<'EOF'\n{}\nEOF",
		"./magus job exit lease-a --stdin < result.json",
	} {
		v := Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: line, Lease: "lease-a"})
		assert.NotEqual(t, verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
	}
	for _, line := range []string{
		"./magus job exit lease-b --stdin <<'EOF'\n{}\nEOF",
		"./magus job exit lease-a > out.json",
		"./magus job exit lease-a && ./magus job fork x",
	} {
		v := Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: line, Lease: "lease-a"})
		assert.Equal(t, verdict.Deny, v.Decision, line)
	}
}

// The raw bootstrap in a binary-less checkout is advised through for the main session and
// refused for a leased worker, who is handed the command the main session places it with.
func TestBootstrapIsTheMainSessionsNotAWorkers(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()[0])
	// The bootstrap rule reads the directory the call runs in, which the fleet fixture leaves unset.
	ctx = WithLocation(ctx, hookLocation(ctx, Dependencies{}).cacheDir, root, root)
	own := ownCheckout(t, ctx, false)
	servesPlacement(t, own)
	line := "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache ."

	deps := strict(testDependencies())

	orchestrator := Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Advise, orchestrator.Decision, orchestrator.Reason)

	worker := Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: "s1", Lease: "lease-a"})
	next, ok := placementNext(t.Context(), own, denyRuleRawTool, "lease-a")
	require.True(t, ok)
	stored := servedDeny(t, hookLocation(ctx, Dependencies{}).cacheDir, worker, denyRuleRawTool,
		"a worker does not build magus; ask the main session to place ./magus", next)
	assert.Contains(t, stored, "\n"+onePerBase+"\n")
}

// Without a placement script the denial says so and serves no command.
func TestBootstrapNamesTheMissingPlacementScriptToAWorker(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()[0])
	ctx = WithLocation(ctx, hookLocation(ctx, Dependencies{}).cacheDir, root, root)
	ownCheckout(t, ctx, false)
	line := "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache ."

	worker := Judge(ctx, strict(testDependencies()), Request{Input: line, Host: "claude-code", Session: "s1", Lease: "lease-a"})
	assert.Equal(t, verdict.Deny, worker.Decision)
	assert.Contains(t, worker.Reason, "no script serves "+placementSituation)
	assert.Empty(t, worker.NextSteps)
}

// Over a ./magus of another contract the bootstrap is refused for anyone, naming
// the remedy. A go relink is refused too.
func TestTheBootstrapOverAStaleBinaryNamesTheRemedy(t *testing.T) {
	ctx, root := fleetFixture(t, fixture.FleetLeases()[0])
	ctx = WithLocation(ctx, hookLocation(ctx, Dependencies{}).cacheDir, root, root)
	ownCheckout(t, ctx, true)
	loads := 0
	deps := loadingAs(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "out of date"), &loads)
	bootstrap := "GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache ."

	orchestrator := Judge(ctx, deps, Request{Input: bootstrap, Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Deny, orchestrator.Decision, orchestrator.Reason)
	assert.Contains(t, orchestrator.Reason, rebuildOwnFix(root))

	worker := Judge(ctx, deps, Request{Input: bootstrap, Host: "claude-code", Session: "s1", Lease: "lease-a"})
	assert.Equal(t, verdict.Deny, worker.Decision, worker.Reason)

	relink := Judge(ctx, deps, Request{Input: ward.RelinkAt(""), Host: "claude-code", Session: "r"})
	assert.Equal(t, verdict.Deny, relink.Decision, relink.Reason)
}

// Each hook row records the magus that judged the call and the directory the host said it
// ran in, so a verdict can be tied to the build that reached it.
func TestHookRowsRecordTheJudgingBinaryAndCwd(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	deps := Dependencies{Binary: "/work/tree/magus", BinaryVersion: "v0.5.0-rc.3-62-gcb43888d2"}
	cwd := filepath.Join(hookLocation(ctx, deps).workspace, "console")

	Judge(ctx, deps, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
		"session_id": "s1", "hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": cwd,
		"tool_input": map[string]any{"command": "ls"},
	})})
	Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})

	commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
	require.Len(t, commands, 1)
	assert.Equal(t, journal.Call{
		Kind:    journal.CallKindAgentCommand,
		Name:    "shell.command",
		Outcome: journal.OutcomeOK,
		Guard: &journal.Guard{
			Binary:        "/work/tree/magus",
			BinaryVersion: "v0.5.0-rc.3-62-gcb43888d2",
			Cwd:           cwd,
			Phases:        []journal.Phase{{Name: phaseBuiltinRules}, {Name: phaseNotices}, {Name: phaseJudge}},
		},
	}, clearVolatile(commands[0]))

	spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
	require.Len(t, spawns, 1)
	assert.Equal(t, journal.Call{
		Kind:    journal.CallKindAgentSpawn,
		Name:    "general-purpose",
		Outcome: journal.OutcomeOK,
		Guard: &journal.Guard{
			Binary:        "/work/tree/magus",
			BinaryVersion: "v0.5.0-rc.3-62-gcb43888d2",
			Cwd:           "/Users/dev/repo", // the spawn envelope's reported directory
			Phases:        []journal.Phase{{Name: phaseJudge}},
		},
	}, clearVolatile(spawns[0]))
}

// A glue that forwards only the command or the path sends no cwd, and runs magus in the
// call's directory instead, so the row records the directory the judge ran in.
func TestBareHookRowsRecordTheDirectoryTheJudgeRanIn(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	deps := Dependencies{Binary: "/work/tree/magus"}
	wd, err := os.Getwd()
	require.NoError(t, err)

	Judge(ctx, deps, Request{Host: "claude-code", Session: "s1", Input: "ls"})
	Judge(ctx, deps, Request{Host: "claude-code", Session: "s1", Input: "notes.txt", IsPath: true})

	commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
	require.Len(t, commands, 2)
	byTool := map[string]string{}
	for _, e := range commands {
		require.NotNil(t, e.Guard)
		byTool[e.Name] = e.Guard.Cwd
	}
	assert.Equal(t, map[string]string{
		"shell.command": cmp.Or(hookLocation(ctx, deps).dir, wd),
		"file.write":    wd,
	}, byTool)
}

// The rule load the caller timed leads the row's phases, and every row ends with the whole
// judgment, so a slow verdict shows where its time went.
func TestHookRowsRecordEachPhase(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	probe := &commandRuleProbe{}
	deps := Dependencies{
		CommandRule: probe.rule(),
		RuleLoad:    journal.Phase{Name: phaseLoadRules, ElapsedMs: 812, BudgetMs: 6500},
	}

	Judge(ctx, deps, Request{Host: "claude-code", Session: "s1", Input: "ls"})

	commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
	require.Len(t, commands, 1)
	require.NotNil(t, commands[0].Guard)
	phases := commands[0].Guard.Phases
	require.Len(t, phases, 5)
	assert.Equal(t, journal.Phase{Name: phaseLoadRules, ElapsedMs: 812, BudgetMs: 6500}, phases[0])
	assert.Equal(t, phaseWorktreeRule, phases[1].Name)
	assert.Positive(t, phases[1].BudgetMs)
	assert.False(t, phases[1].Lapsed)
	assert.Equal(t, phaseBuiltinRules, phases[2].Name)
	assert.Equal(t, phaseNotices, phases[3].Name)
	assert.Equal(t, phaseJudge, phases[4].Name)
}

// clearVolatile zeroes what the clock, the OS account and the content-addressed blobs decide,
// so a recorded event compares whole and a field added to it cannot be dropped unseen. A
// phase keeps its name and whether it lapsed.
func clearVolatile(e journal.Call) journal.Call {
	e.Time, e.Origin, e.Workspace = time.Time{}, jobtypes.Origin{}, ""
	e.Request, e.Response, e.Preview = journal.Payload{}, journal.Payload{}, ""
	if e.Guard == nil {
		return e
	}
	g := *e.Guard
	g.Duration, g.Verdict = 0, journal.Payload{}
	phases := make([]journal.Phase, len(g.Phases))
	for i, p := range g.Phases {
		phases[i] = journal.Phase{Name: p.Name, Lapsed: p.Lapsed}
	}
	g.Phases = phases
	e.Guard = &g
	return e
}

// UnloadCauseSuite pins that the contracts, never the failure's wording,
// say a load failure is the judging binary's.
type UnloadCauseSuite struct {
	suite.Suite
	stale error
}

func TestUnloadCauseSuite(t *testing.T) {
	suite.Run(t, new(UnloadCauseSuite))
}

func (s *UnloadCauseSuite) SetupTest() {
	s.stale = types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "older")
}

// withBinary is a workspace holding a ./magus.
func (s *UnloadCauseSuite) withBinary() string {
	w := testkit.NewWorkspace(s.T())
	w.WriteExecutable("magus", "#!/bin/sh\n")
	return w.Root()
}

// cause is unloadCause for an unleased call in root.
func (s *UnloadCauseSuite) cause(failure error, root string) unloadKind {
	return unloadCause(withSecrets(s.T().Context()), failure, location{workspace: root}, "")
}

func (s *UnloadCauseSuite) TestAnotherContractIsStaleWhateverTheErrorSays() {
	root := s.withBinary()
	carryContract(s.T(), root, "config another.key\n")
	s.Equal(unloadStale, s.cause(errors.New("magusfile.buzz:3:1: expected expression"), root))
}

func (s *UnloadCauseSuite) TestTheSameContractIsTheTreesOwnFailure() {
	root := s.withBinary()
	carryOwnContract(s.T(), root)
	s.Equal(unloadNone, s.cause(s.stale, root))
	s.Equal(unloadNone, s.cause(errMissingMember, root), "the wording is never read")
}

func (s *UnloadCauseSuite) TestAnUnreadableContractIsStale() {
	root := s.withBinary()
	require.NoError(s.T(), os.MkdirAll(filepath.Join(root, "internal", "commands", "testdata", "api.lock"), 0o755))
	s.Equal(unloadStale, s.cause(s.stale, root))
}

func (s *UnloadCauseSuite) TestATreeCarryingNoContractIsTheTreesOwnFailure() {
	s.Equal(unloadNone, s.cause(s.stale, s.withBinary()))
}

func (s *UnloadCauseSuite) TestAnyFailureWithNoBinaryHasNone() {
	s.Equal(unloadNoBinary, s.cause(errors.New("typo"), testkit.NewWorkspace(s.T()).Root()))
}

func (s *UnloadCauseSuite) TestNoFailureOrNoRootIsNone() {
	s.Equal(unloadNone, s.cause(nil, testkit.NewWorkspace(s.T()).Root()))
	s.Equal(unloadNone, s.cause(s.stale, ""))
}

func (s *UnloadCauseSuite) TestAForeignJudgeOfTheSameContractJudges() {
	root := s.withBinary()
	require.NoError(s.T(), os.WriteFile(filepath.Join(root, "go.mod"), fmt.Appendf(nil, "module %s\n", ownModule), 0o644))
	carryOwnContract(s.T(), root)
	s.False(foreignJudge(root, "/usr/local/bin/magus"))
	carryContract(s.T(), root, "config another.key\n")
	s.True(foreignJudge(root, "/usr/local/bin/magus"))
}

func TestReadOnlyLine(t *testing.T) {
	for line, want := range map[string]bool{
		"ls -la":                                 true,
		"git status":                             true,
		"git -C ../other log --oneline":          true,
		"git diff HEAD~1 | head -20":             true,
		"git branch --list":                      true,
		"git stash list":                         true,
		"git diff --output=out.patch":            false,
		"git branch -D old":                      false,
		"git commit -m x":                        false,
		"git stash":                              false,
		"git -c alias.st=push st":                false,
		"cat a.txt b.txt > c.txt":                false,
		"cat a.txt > /dev/null":                  true,
		"echo hi 2>&1":                           true,
		"echo hi >> log.txt":                     false,
		"sed -n 1,20p main.go":                   true,
		"sed -i s/a/b/ main.go":                  false,
		"find . -name '*.go'":                    true,
		"find . -name '*.tmp' -delete":           false,
		"find . -exec rm {} +":                   false,
		"find . -exec grep x {} +":               true,
		"grep -rn foo . | wc -l":                 true,
		"sort -o out.txt in.txt":                 false,
		"rm -rf build":                           false,
		"touch a":                                false,
		"mv a b":                                 false,
		"cd sub && ls":                           true,
		"echo $(rm -rf x)":                       false,
		"ls & sleep 1":                           false,
		"gh pr view 412":                         true,
		"gh pr merge 412":                        false,
		"gh api -X DELETE /repos/x":              false,
		"gh api repos/o/r/actions/jobs/123/logs": true,
		"gh api /repos/o/r/actions/runs/9/jobs --jq .jobs":          true,
		"gh api -X GET repos/o/r/actions/jobs/123/logs":             true,
		"gh api --method=GET repos/o/r/actions/runs/9/jobs":         true,
		"gh api repos/o/r/actions/jobs/123/logs -X POST":            false,
		"gh api --method PATCH repos/o/r/actions/jobs/123/logs":     false,
		"gh api repos/o/r/actions/jobs/123/logs -f a=b":             false,
		"gh api repos/o/r/actions/jobs/123/logs -F a=b":             false,
		"gh api repos/o/r/actions/jobs/123/logs --field a=b":        false,
		"gh api repos/o/r/actions/jobs/123/logs --raw-field a=b":    false,
		"gh api repos/o/r/actions/jobs/123/logs --input body.json":  false,
		"gh api repos/o/r/actions/runs/9/rerun":                     false,
		"gh api repos/o/r/issues/1":                                 false,
		"gh api repos/o/r/actions/jobs/123/logs repos/o/r/issues/1": false,
		"./magus describe job x":                                    true,
		"./magus query output out1":                                 true,
		"./magus run go-build .":                                    false,
		"./magus run test . --dry-run":                              true,
		"./magus affected --explain test":                           true,
		"./magus affected test":                                     false,
		"./magus job exit scout":                                    false,
		"./magus buzz --record p.buzz":                              false,
		"./magus agent install":                                     false,
		"./magus refs foo --rename bar":                             false,
		"magus --root . ls":                                         true,
		"env FOO=1 ls":                                              true,
		"bash -c 'rm -rf x'":                                        false,
		"bash -c 'ls'":                                              true,
		"FOO=1 ls":                                                  true,
		"`ls`":                                                      false,
		"while read l; do echo  $l; done":                           true,
		"while read l; do rm $l; done":                              false,
		"if true; then ls; fi":                                      true,
		"f() { rm x; }":                                             false,
		"unterminated 'quote":                                       false,
		"git $SUB":                                                  false,
		"git status && git push":                                    false,
		"hg status":                                                 true,
		"jj log":                                                    true,
		"jj git push":                                               false,
		"go test ./...":                                             false,
		"mise exec -- git status":                                   true,
		"time git status":                                           true,
		"git worktree list":                                         true,
		"git worktree remove ../wt":                                 false,
		"git config --get user.name":                                true,
		"git config user.name x":                                    false,
		"git tag":                                                   true,
		"git tag v1":                                                false,
		"git remote -v":                                             true,
		"git remote add o url":                                      false,
		"git checkout -b topic":                                     false,
		"git show HEAD:file":                                        true,
		"git rev-parse --show-toplevel":                             true,
		"git ls-files -m":                                           true,
		"git grep -n foo":                                           true,
		"git reflog":                                                true,
		"git fetch":                                                 false,
		"git blame -L 1,5 main.go":                                  true,
		"printf '%s' x":                                             true,
		"printf '%s' x > out":                                       false,
		"cat <<EOF\nhello\nEOF":                                     true,
		"cat <<EOF > out\nhello\nEOF":                               false,
		"test -f go.mod && echo yes":                                true,
		"pwd; ls":                                                   true,
		"git log -1 --format=%H":                                    true,
	} {
		assert.Equal(t, want, readOnlyLine(line, DialectBash), line)
	}
}

// awk reads when its program is on the line and neither redirects, pipes nor calls system().
func TestReadOnlyLineReadsMagusListings(t *testing.T) {
	for _, line := range []string{"./magus where docs", "./magus vcs ls-files -o name"} {
		assert.True(t, readOnlyLine(line, DialectBash), line)
	}
	assert.False(t, readOnlyLine("./magus vcs resolve a.go", DialectBash))
}

func TestReadOnlyLineJudgesASubstitutionByItsPrograms(t *testing.T) {
	assert.True(t, readOnlyLine("git log -1 $(git merge-base HEAD main)", DialectBash))
	assert.True(t, readOnlyLine(`grep -n x "$(git ls-files)"`, DialectBash))
	assert.False(t, readOnlyLine("ls $(touch note.txt)", DialectBash))
	assert.False(t, readOnlyLine("git log $(cat flags.txt)", DialectBash))
}

// WorkerRouteSuite pins the one line a worker's own row can always run.
type WorkerRouteSuite struct {
	suite.Suite
	root string
}

func TestWorkerRouteSuite(t *testing.T) {
	suite.Run(t, new(WorkerRouteSuite))
}

func (s *WorkerRouteSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus"), []byte("#!/bin/sh\n"), 0o755))
}

func (s *WorkerRouteSuite) TestAWorkerAsksTheMainSessionToRunTheScript() {
	declareCheckoutHook(s.T(), s.root)
	fix := binaryRemedy(s.T().Context(), true, s.root, "lease-a", false)
	s.Contains(fix.say, "ask the main session to ready this checkout with its checkout.bootstrap script")
	s.NotContains(fix.say, ward.RelinkAt(s.root))
	s.NotContains(fix.say+fix.why, "job pin")
	s.Empty(fix.next(s.T().Context(), denyRuleStaleBinary))
}

func (s *WorkerRouteSuite) TestAWorkerWithNoScriptIsToldItFellBack() {
	fix := binaryRemedy(s.T().Context(), true, s.root, "lease-a", false)
	s.Contains(fix.say, "declares no checkout.bootstrap script, so this falls back to a release, which the main session installs")
}

func (s *WorkerRouteSuite) TestTheIntegratorWithABinaryRunsTheScript() {
	declareCheckoutHook(s.T(), s.root)
	fix := binaryRemedy(s.T().Context(), true, s.root, "lease-a", true)
	s.Contains(fix.say, "ready it with its checkout.bootstrap script")
	s.Contains(fix.say, fmt.Sprintf("buzz %s -- -C %s", testCheckoutHook, s.root))
}

// ConsumerWorkspaceSuite pins that a workspace which is not a checkout of
// magus is never handed a line that only magus's own source can run.
type ConsumerWorkspaceSuite struct {
	suite.Suite
	root     string
	failures []string
}

func TestConsumerWorkspaceSuite(t *testing.T) {
	suite.Run(t, new(ConsumerWorkspaceSuite))
}

func (s *ConsumerWorkspaceSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "go.mod"), []byte("module example.com/consumer\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus.yaml"), []byte("checkout:\n  bootstrap: tools/ready.buzz\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus"), []byte("binary"), 0o755))
	s.failures = []string{`import "./policy": [BZZ1002] buzz: line 3:1: undefined type "Widget"`}
}

// noSourceLine fails text naming magus's own source. The judging binary's
// path is left out: go test builds it under a go-build directory.
func (s *ConsumerWorkspaceSuite) noSourceLine(text string) {
	exe, err := os.Executable()
	s.Require().NoError(err)
	text = strings.ReplaceAll(text, shellWord(exe), "magus")
	for _, own := range []string{"cmd/magus", "go-build", "GOEXPERIMENT", "hack/", "go build", "go run"} {
		s.NotContains(text, own)
	}
}

func (s *ConsumerWorkspaceSuite) TestTheRemedyNeverBuildsMagusFromSource() {
	for _, lease := range []string{"", "lease-a"} {
		for _, builds := range []bool{false, true} {
			fix := binaryRemedy(s.T().Context(), ownSourceRoot(s.root), s.root, lease, builds)
			s.noSourceLine(fix.say)
			s.noSourceLine(fix.why)
		}
	}
}

func (s *ConsumerWorkspaceSuite) TestTheDenialNeverBuildsMagusFromSource() {
	for _, cause := range []unloadKind{unloadStale, unloadNoBinary} {
		d := staleBinaryDenial(s.T().Context(), judgedCall{what: "this command", builds: true}, cause, s.failures, ownSourceRoot(s.root), s.root)
		s.noSourceLine(d.Say)
		s.noSourceLine(d.Why)
	}
}

func (s *WorkerRouteSuite) TestAWorkerWithNoBinaryAsksTheMainSession() {
	s.Require().NoError(os.Remove(filepath.Join(s.root, "magus")))
	declareCheckoutHook(s.T(), s.root)
	fix := binaryRemedy(s.T().Context(), true, s.root, "lease-a", false)
	s.Contains(fix.say, "ask the main session to ready this checkout")
}

func (s *WorkerRouteSuite) TestTheNamedLinePassesWithTheLeaseExportInFront() {
	declareCheckoutHook(s.T(), s.root)
	at := magusRepoAt
	at.workspace = s.root
	line := "export BAGGAGE=magus.lease=lease-a; " + jobs.CheckoutBootstrap(testCheckoutHook, s.root)
	s.True(recoveryLine(s.T().Context(), line, DialectBash, "lease-a", false, at))
}

// The first line is a read pipeline a lapse once denied as state-changing.
func TestReadOnlyLineReadsAnAwkProgram(t *testing.T) {
	for _, line := range []string{
		`sed -n 340,360p f; sed -n 955,990p g; grep -n x g | awk -F: '{print $1}'`,
		`awk -v n=2 '{print $n}' f`,
		`awk -F, -- '{print $2}' f`,
	} {
		assert.True(t, readOnlyLine(line, DialectBash), line)
	}
	for _, line := range []string{
		`awk '{print > "out"}' f`,
		`awk '{print | "sh"}' f`,
		`awk 'BEGIN{system("rm x")}'`,
		`awk -f prog.awk f`,
		`gawk -i inplace '{print}' f`,
		`awk -F:`,
	} {
		assert.False(t, readOnlyLine(line, DialectBash), line)
	}
}

func mcpEnvelope(t *testing.T, tool string, input map[string]any) string {
	t.Helper()
	return hookJSON(t, map[string]any{
		"session_id": "s1", "hook_event_name": "PreToolUse", "tool_name": "mcp__magus__" + tool, "tool_input": input,
	})
}

// A magus MCP tool that changes state is denied while the binary cannot load the tree,
// like the CLI verb it is the other door to; the tools that only read still answer.
func TestStaleBinaryDeniesStateChangingMCPTools(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)
	deps := unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))

	for name, call := range map[string]string{
		"client script":     mcpEnvelope(t, "client", map[string]any{"script": "import \"magus\";\nfun main(args: [str]) > void !> any { magus\\cmd(\"agent\", args: [\"install\"]); }"}),
		"client path":       mcpEnvelope(t, "client", map[string]any{"path": "missing.buzz"}),
		"diff comment":      mcpEnvelope(t, "diff", map[string]any{"op": "comment", "path": "a.go", "body": "x"}),
		"diff suggest":      mcpEnvelope(t, "diff", map[string]any{"op": "suggest", "path": "a.go", "reason": "x"}),
		"diff resolve":      mcpEnvelope(t, "diff", map[string]any{"op": "resolve", "id": "c1"}),
		"diff outline":      mcpEnvelope(t, "diff", map[string]any{"op": "outline", "topics": []string{"a"}}),
		"diff unknown op":   mcpEnvelope(t, "diff", map[string]any{"op": "frobnicate"}),
		"client no content": mcpEnvelope(t, "client", map[string]any{}),
	} {
		v := Judge(ctx, deps, Request{Input: call, Host: "claude-code", Session: name})
		stored := shortDeny(t, cacheDir, v, denyRuleStaleBinary, staleOwnSay(root))
		assert.Contains(t, stored, fmt.Sprintf("\nthis call to the magus %s tool changes state", strings.Fields(name)[0]), name)
	}

	for name, call := range map[string]string{
		"status":        mcpEnvelope(t, "status", map[string]any{}),
		"config":        mcpEnvelope(t, "config", map[string]any{}),
		"console":       mcpEnvelope(t, "console", map[string]any{"app": "diff"}),
		"buzz":          mcpEnvelope(t, "buzz", map[string]any{"script": "fun transform(input: any, args: [str]) > any { return input; }"}),
		"diff default":  mcpEnvelope(t, "diff", map[string]any{}),
		"diff state":    mcpEnvelope(t, "diff", map[string]any{"op": " state ", "projection": "summary"}),
		"diff non-text": mcpEnvelope(t, "diff", map[string]any{"op": 7}),
	} {
		v := Judge(ctx, deps, Request{Input: call, Host: "claude-code", Session: "s1"})
		assert.NotEqual(t, verdict.Deny, v.Decision, "%s: %s", name, v.Reason)
	}
}

// A leased worker is told to ask the main session for the script, never to rebuild.
func TestStaleBinaryMCPDenyFollowsTheCaller(t *testing.T) {
	ctx, _ := fleetFixture(t, fixture.FleetLeases()[0])
	root := ownCheckout(t, ctx, true)
	declareGuardRule(t, root)
	declareCheckoutHook(t, root)
	commitAuthority(t, ctx, root)
	deps := unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))

	worker := Judge(ctx, deps, Request{Input: mcpEnvelope(t, "client", map[string]any{"script": "x"}), Host: "claude-code", Session: "s1", Lease: "lease-a"})
	assert.Equal(t, verdictWithRule(verdict.Deny, string(denyRuleStaleBinary)), unworded(worker))
	assert.Contains(t, worker.Reason, "ask the main session to ready this checkout")
	assert.NotContains(t, worker.Reason, ward.RelinkAt(root))

	reads := Judge(ctx, deps, Request{Input: mcpEnvelope(t, "status", map[string]any{}), Host: "claude-code", Session: "s1", Lease: "lease-a"})
	assert.NotEqual(t, verdict.Deny, reads.Decision, reads.Reason)
}

// Every magus MCP tool is classified, so a new one cannot reach a stale binary unjudged.
func TestEveryMCPToolIsClassifiedForAStaleBinary(t *testing.T) {
	for _, tool := range hint.AllToolNames {
		_, ok := mcpReadOnlyTools[tool]
		assert.True(t, ok, "%s has no entry in mcpReadOnlyTools", tool)
	}
	assert.Len(t, mcpReadOnlyTools, len(hint.AllToolNames), "an entry names no tool")
}

// Memory and a scratchpad sit under no workspace, so no unloaded policy holds them back.
func TestOutsideAnyWorkspace(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.Write("magus.yaml", "{}\n")
	at := location{workspace: ws.Root(), dir: ws.Root()}
	scratch := t.TempDir()
	assert.True(t, outsideAnyWorkspace(filepath.Join(scratch, "notes", "memory.md"), at))
	assert.False(t, outsideAnyWorkspace(filepath.Join(ws.Root(), "internal", "x.go"), at))
	assert.False(t, outsideAnyWorkspace("relative.go", at), "relative to the workspace")
	assert.False(t, outsideAnyWorkspace("$HOME/x", at), "a place the line does not determine")
}

func TestRecoveryLine(t *testing.T) {
	at := magusRepoAt
	at.workspace = t.TempDir()
	declareCheckoutHook(t, at.workspace)
	servesPlacement(t, at.workspace)
	for _, tc := range []struct {
		line, lease string
		builds      bool
		want        bool
	}{
		{"git cherry-pick --abort", "lease-a", false, true},
		{"GIT_EDITOR=true git cherry-pick --continue", "lease-a", false, true},
		{"git merge --abort", "", true, true},
		{"git rebase --continue", "lease-a", false, true},
		{"git revert --abort", "lease-a", false, true},
		{"git worktree add ../scratch HEAD", "lease-a", false, true},
		{"git cherry-pick abc123", "lease-a", false, true},
		{"git cherry-pick -x abc123 def456", "lease-a", false, true},
		{"git cherry-pick --skip", "lease-a", false, true},
		{"git cherry-pick --strategy=ours abc123", "lease-a", false, false},
		{"git cherry-pick --abort && git push", "lease-a", false, false},
		{"FOO=1 git cherry-pick --continue", "lease-a", false, false},
		{"git worktree remove ../scratch", "lease-a", false, false},
		{"git merge --ff-only f1980cc5c", "lease-a", false, true},
		{"git merge --ff-only f1980cc5c", "lease-a", true, true},
		{"git merge --ff-only f1980cc5c", "", true, false},
		{"FOO=1 git merge --ff-only f1980cc5c", "lease-a", false, false},
		{"git merge f1980cc5c", "lease-a", false, false},
		{"git merge --no-ff f1980cc5c", "lease-a", false, false},
		{"git merge --ff-only origin/main", "lease-a", false, false},
		{"git merge --ff-only f1980cc5c && git push", "lease-a", false, false},
		{"./magus run go-build . -s", "lease-a", true, true},
		{"GOEXPERIMENT=jsonv2 go build -trimpath -o magus ./cmd/magus", "lease-a", true, false},
		{workerPlacementRun, "lease-a", true, true},
		{"./magus run test .", "lease-a", true, false},
	} {
		assert.Equal(t, tc.want, recoveryLine(t.Context(), tc.line, DialectBash, tc.lease, tc.builds, at), "%s (lease %q, builds %v)", tc.line, tc.lease, tc.builds)
	}
	for _, tc := range []struct {
		line, lease string
		want        bool
	}{
		{"./magus run go-build .", "", true},
		{"magus run go-build", "", true},
		{"./magus run go::go-build .", "", true},
		{"./magus run go-build . -s", "", true},
		{"./magus run test .", "", false},
		{"./magus run go-build docs", "", false},
		{"./magus run go-build . && ls", "", false},
		{"mv magus magus.old", "", false},
		{"mv magus other", "", false},
		{"GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .", "", true},
		{"go run -trimpath ./cmd/magus run go-build --no-cache .", "", false},
		{"GOEXPERIMENT=jsonv2 go build -trimpath -o magus ./cmd/magus", "", false},
		{"go build -o magus ./cmd/magus", "", false},
		{"go test ./...", "", false},
		{"./magus run go-build .", "lease-a", false},
		{"mv magus magus.old", "lease-a", false},
		{"GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .", "lease-a", false},
		{"GOEXPERIMENT=jsonv2 go build -trimpath -o magus ./cmd/magus", "lease-a", false},
		{"GOEXPERIMENT=jsonv2 go -C /elsewhere build -trimpath -o magus ./cmd/magus", "lease-a", false},
		{workerPlacementRun, "lease-a", true},
		{"/repo/magus buzz hack/dev/bootstrap-worktree.buzz -- --job lease-a --from /repo", "lease-a", true},
		{"/repo/magus buzz hack/dev/bootstrap-worktree.buzz -- --job lease-a --from /repo && go build ./cmd/magus", "lease-a", false},
		{"/repo/magus buzz hack/dev/other.buzz", "lease-a", false},
		{"./magus buzz hack/dev/bootstrap-checkout.buzz", "lease-a", true},
		{"./magus buzz hack/dev/bootstrap-checkout.buzz -- -C /w/a", "lease-a", true},
		{"./magus buzz hack/dev/bootstrap-checkout.buzz && git push", "lease-a", false},
		{"/repo/magus buzz hack/dev/bootstrap-worktree.buzz -- --job x --from /repo", "", true},
		{"/repo/magus buzz hack/dev/bootstrap-worktree.buzz -- --job x --into /w/a", "", true},
		{"/repo/magus buzz hack/dev/bootstrap-worktree.buzz -- --job x --into /w/a && git commit -qam x", "", false},
		{"./magus buzz hack/dev/bootstrap-checkout.buzz -- -C /w/a --recover", "", true},
	} {
		assert.Equal(t, tc.want, recoveryLine(t.Context(), tc.line, DialectBash, tc.lease, tc.lease == "", at), "%s (lease %q)", tc.line, tc.lease)
	}
}

// The checkout's ./magus judges here because the session's binary handed it the
// call on its clean stamp. A build from the changes carries none.
func TestAHandedOnJudgeNamesNoBuildFromTheChanges(t *testing.T) {
	root := t.TempDir()
	judgeAsOwn(t, root)
	declareCheckoutHook(t, root)
	out, err := exec.Command("git", "init", "-q", root).CombinedOutput()
	require.NoError(t, err, string(out))
	servesScript(t, root, testCheckoutHook, "build ./magus in a checkout", recoverSituation+" -- -C {checkout} --recover")
	handed := context.WithValue(t.Context(), delegatedByKey{}, "/session/magus")

	fix := binaryRemedy(handed, true, root, "", true)

	assert.Contains(t, fix.say, "a person commits or restores any changes first")
	assert.NotContains(t, fix.say, "--recover")
}

// A stale-binary deny never names a command the same rule would deny. In a root
// checkout holding changes, which the checkout.bootstrap script refuses, it names
// the script that places ./magus from them.
func TestRecoveryLinePassesEveryCommandTheRemedyNames(t *testing.T) {
	for _, tc := range []struct {
		name, lease string
		builds      bool
	}{{"root", "", true}, {"integrator", "lease-a", true}, {"worker", "lease-a", false}} {
		for _, hasBinary := range []bool{true, false} {
			for _, dirty := range []bool{false, true} {
				root := t.TempDir()
				if hasBinary {
					judgeAsOwn(t, root)
				}
				declareCheckoutHook(t, root)
				if dirty {
					out, err := exec.Command("git", "init", "-q", root).CombinedOutput()
					require.NoError(t, err, string(out))
					servesScript(t, root, testCheckoutHook, "build ./magus in a checkout", recoverSituation+" -- -C {checkout} --recover")
				}
				at := magusRepoAt
				at.workspace, at.dir = root, root
				fix := binaryRemedy(t.Context(), true, root, tc.lease, tc.builds)
				line := replayLine(t, fix.say)
				switch {
				case dirty && tc.lease == "" && hasBinary:
					assert.True(t, strings.HasSuffix(line, fmt.Sprintf(" -C %s --recover", root)), line)
				case dirty && tc.lease == "":
					// Another binary judges, and it refuses a build of the changes.
					assert.Contains(t, fix.say, "a person commits or restores any changes first")
				}
				// A worker's line is the main session's to run.
				lease := tc.lease
				if !tc.builds {
					lease = ""
				}
				assert.True(t, recoveryLine(t.Context(), line, DialectBash, lease, true, at), "%s (binary %v, dirty %v) names %q: %s", tc.name, hasBinary, dirty, line, fix.say)
			}
		}
	}
}

// judgeAsOwn makes root's ./magus the binary judging this test.
func judgeAsOwn(t *testing.T, root string) {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, os.Symlink(exe, filepath.Join(root, "magus")))
}

func TestARootHoldingChangesWithNoRecoveryScriptSaysItFellBack(t *testing.T) {
	root := t.TempDir()
	judgeAsOwn(t, root)
	declareCheckoutHook(t, root)
	out, err := exec.Command("git", "init", "-q", root).CombinedOutput()
	require.NoError(t, err, string(out))
	fix := binaryRemedy(t.Context(), true, root, "", true)
	assert.Contains(t, fix.say, fmt.Sprintf("buzz %s -- -C %s`", testCheckoutHook, root))
	assert.Contains(t, fix.say, "no script serves "+recoverSituation+", so this falls back")
}

// A rebuild judged while the knowledge store could not vouch for the target policies
// carries the note saying how they were read into the stale-binary deny.
func TestStaleBinaryDenialNamesThePolicyFallback(t *testing.T) {
	at := location{policies: func() declaredIndex { return declaredIndex{note: policyUnreadNote} }}
	call := commandCall(context.Background(), commandRuleInput{command: "./magus run go-build .", dialect: DialectBash}, at)
	assert.Equal(t, policyUnreadNote, call.policyNote)

	d := staleBinaryDenial(t.Context(), call, unloadStale, nil, false, t.TempDir())
	assert.True(t, strings.HasSuffix(d.Why, "\n"+policyUnreadNote), d.Why)
}

// LineWorkspaceSuite places shell lines run from a session checkout against a job checkout.
type LineWorkspaceSuite struct {
	suite.Suite
	session, job string
}

func TestLineWorkspaceSuite(t *testing.T) {
	suite.Run(t, new(LineWorkspaceSuite))
}

func (s *LineWorkspaceSuite) SetupTest() {
	s.session = testkit.NewWorkspace(s.T()).Root()
	s.job = testkit.NewWorkspace(s.T()).Root()
	for _, root := range []string{s.session, s.job} {
		s.Require().NoError(os.WriteFile(filepath.Join(root, "magus.yaml"), []byte("{}\n"), 0o644))
	}
}

func (s *LineWorkspaceSuite) TestACdMovesTheLineIntoTheJobCheckout() {
	s.Equal(s.job, LineWorkspace(fmt.Sprintf("git -C %q -C . push origin topic", s.job), s.session))
	s.Equal(s.job, LineWorkspace(fmt.Sprintf("cd %s && ./magus run lint . && git status", s.job), s.session))
}

func (s *LineWorkspaceSuite) TestARootFlagMovesAMagusCall() {
	s.Equal(s.job, LineWorkspace(fmt.Sprintf("magus --root %s run lint .", s.job), s.session))
}

func (s *LineWorkspaceSuite) TestALineThatStaysIsTheSessionCheckout() {
	s.Equal(s.session, LineWorkspace("./magus run lint .", s.session))
}

func (s *LineWorkspaceSuite) TestCallsInTwoCheckoutsPlaceNone() {
	s.Empty(LineWorkspace(fmt.Sprintf("git status && git -C %q status", s.job), s.session))
	s.Empty(LineWorkspace("git --work-tree=other status", s.session))
	s.Empty(LineWorkspace(fmt.Sprintf("git status && cd %s && ./magus run lint .", s.job), s.session))
}

func (s *LineWorkspaceSuite) TestACdInsideAConditionalPlacesNone() {
	s.Empty(LineWorkspace(fmt.Sprintf("if true; then cd %s; fi; ./magus run lint .", s.job), s.session))
}

func (s *LineWorkspaceSuite) TestALineWithNoCallPlacesNone() {
	s.Empty(LineWorkspace("cd "+s.job, s.session))
}

func (s *LineWorkspaceSuite) TestARelativeSessionPlacesNone() {
	s.Empty(LineWorkspace("./magus run lint .", "relative"))
}

// LoadRecoverySuite judges the ways back while ./magus cannot load
// a checkout that is a git repository with two commits.
type LoadRecoverySuite struct {
	suite.Suite
	layers     ctxLayers
	deps       Dependencies
	checkpoint string
	root       string
}

func TestLoadRecoverySuite(t *testing.T) {
	suite.Run(t, new(LoadRecoverySuite))
}

func (s *LoadRecoverySuite) SetupTest() {
	ctx, cacheDir := spawnFixture(s.T())
	repo := testkit.NewRepository(s.T(), nil)
	s.checkpoint = repo.Head()
	repo.Commit("breaks the load", map[string]string{"notes.txt": "x\n"})
	s.root = repo.Root()
	ctx = WithLocation(ctx, cacheDir, repo.Root(), repo.Root())
	ownCheckout(s.T(), ctx, true)
	declareGuardRule(s.T(), repo.Root())
	s.layers = append(locationLayers(ctx), s.pin(s.checkpoint))
	s.deps = unloadedDependencies(types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "%s", errMissingMember))
}

// pin answers the job store with one row recording checkpoint.
func (s *LoadRecoverySuite) pin(checkpoint string) func(context.Context) context.Context {
	row := jobtypes.Job{ID: "base", State: jobtypes.StateRunning, Registered: 1, Checkpoint: checkpoint}
	return snapshotLayer(jobs.Snapshot{Rows: []jobtypes.Job{row}})
}

func (s *LoadRecoverySuite) judge(line string) verdict.Judgment {
	return Judge(s.testContext(), s.deps, Request{Input: line, Host: "claude-code", Session: line})
}

func (s *LoadRecoverySuite) TestAnAbortPasses() {
	for _, verb := range []string{"merge", "cherry-pick", "rebase"} {
		v := s.judge(fmt.Sprintf("git %s --abort", verb))
		s.NotEqual(verdict.Deny, v.Decision, "%s: %s", verb, v.Reason)
	}
}

func (s *LoadRecoverySuite) TestAKeepResetToACheckpointPasses() {
	v := s.judge("git reset --keep " + s.checkpoint[:9])
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *LoadRecoverySuite) TestAMergeResetToACheckpointPasses() {
	v := s.judge("git reset --merge " + s.checkpoint)
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *LoadRecoverySuite) TestAResetToARevisionNoRowRecordsIsDenied() {
	s.Equal(verdict.Deny, s.judge("git reset --keep HEAD").Decision)
}

func (s *LoadRecoverySuite) TestAResetToADirtyCheckpointIsDenied() {
	s.push()
	s.layers = append(s.layers, s.pin(s.checkpoint+"+0123abcd"))
	s.Equal(verdict.Deny, s.judge("git reset --keep "+s.checkpoint).Decision)
}

func (s *LoadRecoverySuite) git(args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", s.root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
	s.Require().NoError(err, "%s", out)
	return strings.TrimSpace(string(out))
}

// push publishes HEAD, so no commit on the branch is the caller's alone.
func (s *LoadRecoverySuite) push() {
	remote := s.T().TempDir()
	s.git("init", "-q", "--bare", remote)
	s.git("remote", "add", "origin", remote)
	s.git("push", "-q", "origin", "HEAD:refs/heads/main")
}

func (s *LoadRecoverySuite) TestARevertOfAnUnpushedCommitPasses() {
	head := s.git("rev-parse", "HEAD")
	for _, line := range []string{"git revert " + head, "git revert --no-edit " + head[:9]} {
		v := s.judge(line)
		s.NotEqual(verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
	}
}

// unresolved makes the working tree load with this binary while the approved side fails
// to resolve.
func (s *LoadRecoverySuite) unresolved() {
	carryOwnContract(s.T(), s.root)
	s.deps = approvedUnresolvedDeps()
}

func (s *LoadRecoverySuite) TestAnUnresolvedPolicyKeepsTheAgentRepairRoutesOpen() {
	s.unresolved()
	head := s.git("rev-parse", "HEAD")
	for _, line := range []string{"git revert --no-edit " + head[:9], "git reset --keep " + s.checkpoint[:9], "git cherry-pick --abort", "git merge --abort"} {
		v := s.judge(line)
		s.NotEqual(verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
	}
}

func (s *LoadRecoverySuite) TestAnUnresolvedPolicyHoldsACherryPickOfAnyCommit() {
	s.unresolved()
	for _, line := range []string{"git cherry-pick " + s.checkpoint[:9], "git cherry-pick -x " + s.checkpoint[:9], "git cherry-pick --continue", "git cherry-pick --skip"} {
		v := s.judge(line)
		s.Equal(verdict.Deny, v.Decision, "%s: %s", line, v.Reason)
		s.Contains(v.Reason, "this command"+unresolvedSay, line)
	}
}

func (s *LoadRecoverySuite) TestARevertOfAPushedCommitIsDenied() {
	s.push()
	s.Equal(verdict.Deny, s.judge("git revert "+s.git("rev-parse", "HEAD")).Decision)
}

func (s *LoadRecoverySuite) TestARevertOfSeveralCommitsIsDenied() {
	s.Equal(verdict.Deny, s.judge("git revert HEAD HEAD~1").Decision)
}

func (s *LoadRecoverySuite) TestAKeepResetOverUnpushedCommitsPasses() {
	broken := s.git("rev-parse", "HEAD")
	s.git("commit", "-q", "--allow-empty", "-m", "more")
	v := s.judge("git reset --keep " + broken)
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *LoadRecoverySuite) TestAKeepResetOverPushedCommitsIsDenied() {
	broken := s.git("rev-parse", "HEAD")
	s.git("commit", "-q", "--allow-empty", "-m", "more")
	s.push()
	s.Equal(verdict.Deny, s.judge("git reset --keep "+broken).Decision)
}

func (s *LoadRecoverySuite) TestAKeepResetToARevisionOffTheBranchIsDenied() {
	s.git("checkout", "-q", "-b", "side", s.checkpoint)
	s.git("commit", "-q", "--allow-empty", "-m", "side")
	side := s.git("rev-parse", "HEAD")
	s.git("checkout", "-q", "-")
	s.Equal(verdict.Deny, s.judge("git reset --keep "+side).Decision)
}

func (s *LoadRecoverySuite) TestASoftResetToACheckpointIsDenied() {
	s.Equal(verdict.Deny, s.judge("git reset --soft "+s.checkpoint).Decision)
}

func (s *LoadRecoverySuite) TestAChainedResetIsDenied() {
	s.Equal(verdict.Deny, s.judge(fmt.Sprintf("git reset --keep %s && touch x", s.checkpoint)).Decision)
}

func (s *LoadRecoverySuite) TestAnAppendOutsideEveryCheckoutPasses() {
	memory := filepath.Join(s.T().TempDir(), "memory.md")
	v := s.judge(fmt.Sprintf("cat >> %s <<'EOF'\nnote\nEOF", shellQuoted(memory)))
	s.NotEqual(verdict.Deny, v.Decision, v.Reason)
}

func (s *LoadRecoverySuite) TestARedirectIntoTheCheckoutIsDenied() {
	s.Equal(verdict.Deny, s.judge("echo x > notes.txt").Decision)
}

func (s *LoadRecoverySuite) TestAWriteOutsideByAProgramThatWritesIsDenied() {
	memory := filepath.Join(s.T().TempDir(), "memory.md")
	s.Equal(verdict.Deny, s.judge("touch "+shellQuoted(memory)).Decision)
}

func (s *LoadRecoverySuite) testContext() context.Context { return s.layers.of(s.T()) }

// NoBinaryRemedySuite judges the fix a magus checkout with no ./magus is named.
type NoBinaryRemedySuite struct {
	suite.Suite
	root string
}

func TestNoBinaryRemedySuite(t *testing.T) {
	suite.Run(t, new(NoBinaryRemedySuite))
}

func (s *NoBinaryRemedySuite) SetupTest() {
	s.root = s.T().TempDir()
	mod := fmt.Appendf(nil, "module %s\n\ngo 1.25\n", ownModule)
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "go.mod"), mod, 0o644))
	declareCheckoutHook(s.T(), s.root)
}

func (s *NoBinaryRemedySuite) TestItNamesTheCheckoutBootstrapScriptAlone() {
	fix := binaryRemedy(s.T().Context(), true, s.root, "", true)
	s.Contains(fix.say, "ready it with its checkout.bootstrap script")
	s.False(sequenced(fix.say), fix.say)
	ready := replayLine(s.T(), fix.say)
	at := location{workspace: s.root, policies: magusRepoAt.policies}
	s.True(recoveryLine(s.T().Context(), ready, DialectBash, "", true, at), ready)
}

// productLineSuite pins that a line running a product path (bin/magus) reads
// as a magus line, so a stale judge holds back its state changes too.
type productLineSuite struct {
	suite.Suite
}

func TestProductLineSuite(t *testing.T) {
	suite.Run(t, new(productLineSuite))
}

func (s *productLineSuite) TestItsReadsAreReadOnly() {
	s.True(readOnlyLine("bin/magus describe job x", DialectBash))
}

func (s *productLineSuite) TestItsJobVerbsChangeState() {
	s.False(readOnlyLine("bin/magus job exit x --stdin", DialectBash))
}

func (s *productLineSuite) TestAWorkerMayNotRecoverThroughIt() {
	at := location{workspace: s.T().TempDir(), policies: magusRepoAt.policies}
	s.False(recoveryLine(s.T().Context(), "bin/magus run go-build .", DialectBash, "lease-b", false, at))
}

// MainRefreshSuite pins the stale-binary deny in the main checkout and in a worktree of
// it. The main checkout's ./magus judges, built at a commit one behind origin/main.
type MainRefreshSuite struct {
	suite.Suite
	main, tree string
	judge      judgeIdentity
	tip        string
}

func TestMainRefreshSuite(t *testing.T) {
	suite.Run(t, new(MainRefreshSuite))
}

func (s *MainRefreshSuite) SetupTest() {
	t := s.T()
	s.main = canonicalPath(t.TempDir())
	s.Require().NoError(os.WriteFile(filepath.Join(s.main, "magus"), []byte("binary"), 0o755))
	writeSource(t, s.main, "a.go")
	base := commitCheckout(t, s.main)
	s.tip = commitCheckout(t, s.main)
	fixtureGit(t, s.main, "update-ref", "refs/remotes/origin/main", s.tip)
	fixtureGit(t, s.main, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fixtureGit(t, s.main, "reset", "-q", "--hard", base)
	s.tree = filepath.Join(s.main, ".claude", "worktrees", "orchestrator")
	fixtureGit(t, s.main, "worktree", "add", "-q", "--detach", s.tree, s.tip)
	s.judge = judgeIdentity{path: filepath.Join(s.main, "magus"), commit: base}
}

func (s *MainRefreshSuite) deny() denial {
	return s.denyIn(s.T().Context(), s.main)
}

func (s *MainRefreshSuite) denyIn(ctx context.Context, root string) denial {
	return staleBinaryDenial(ctx, judgedCall{what: "this command", builds: true, judge: s.judge}, unloadStale, nil, true, root)
}

func (s *MainRefreshSuite) TestTheMainCheckoutIsToldToRefresh() {
	d := s.deny()
	s.Contains(d.Say, fmt.Sprintf("%s/magus, built at %.12s, is older than main at %.12s", s.main, s.judge.commit, s.tip))
	s.Contains(d.Say, fmt.Sprintf("bring the main checkout to main with `git -C %s pull --ff-only`", s.main))
	s.NotContains(d.Say, "then")
	s.NotContains(d.Say, "\n")
}

// A refresh of the main checkout leaves the worktree's own ./magus stale.
func (s *MainRefreshSuite) TestAWorktreeIsToldToRebuildItsOwnBinary() {
	d := s.denyIn(s.T().Context(), s.tree)
	s.NotContains(d.Say, "is older than")
	s.NotContains(d.Say, "pull --ff-only")
	s.Contains(d.Say, rebuildOwnFix(s.tree))
}

func (s *MainRefreshSuite) TestAJobCheckoutNamesTheForkingSessionsRemedy() {
	row := jobtypes.Job{ID: "w1", State: jobtypes.StateRunning, Worktree: &jobtypes.Worktree{Root: s.tree}}
	d := s.denyIn(jobs.WithSnapshot(s.T().Context(), jobs.Snapshot{Rows: []jobtypes.Job{row}}), s.tree)
	s.Contains(d.Say, "for job w1's checkout, this workspace declares no checkout.bootstrap script")
	s.NotContains(d.Say, "job pin")
	s.NotContains(d.Say, "pull --ff-only")
}

func (s *MainRefreshSuite) TestAnEndedRowsCheckoutIsToldToRebuild() {
	row := jobtypes.Job{ID: "w1", State: jobtypes.StatePass, Worktree: &jobtypes.Worktree{Root: s.tree}}
	d := s.denyIn(jobs.WithSnapshot(s.T().Context(), jobs.Snapshot{Rows: []jobtypes.Job{row}}), s.tree)
	s.NotContains(d.Say, "job pin")
}

func (s *MainRefreshSuite) TestTheRefreshNamesTheProjectAsDotNotAnAbsolutePath() {
	s.NotContains(s.deny().Say, "go-build "+s.main)
}

func (s *MainRefreshSuite) TestAMissingGeneratedTypeNamesTheCheckoutHook() {
	root := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(root, "go.mod"), []byte(fmt.Sprintf("module %s\n", ownModule)), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(root, "magus.yaml"), []byte("checkout:\n  bootstrap: hack/dev/bootstrap-checkout.buzz\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(root, "magus"), []byte("binary"), 0o755))
	failures := []string{`import "./hack/policy/guard": [BZZ1002] buzz: line 177:1: undefined type "NewDirs"`}

	d := staleBinaryDenial(s.T().Context(), judgedCall{what: "this command", builds: true}, unloadStale, failures, true, root)
	s.Contains(d.Say, "no magus run can regenerate it; ready it with its checkout.bootstrap script")
	s.Contains(d.Say, "buzz hack/dev/bootstrap-checkout.buzz -- -C "+root)

	d = staleBinaryDenial(s.T().Context(), judgedCall{what: "this command", builds: true}, unloadStale, []string{"import \"./x\": [BZZ1001] other"}, true, root)
	s.NotContains(d.Say, "a generated declaration the magusfile needs is missing")
}

func (s *MainRefreshSuite) TestADetachedMainCheckoutSwitchesBackFirst() {
	fixtureGit(s.T(), s.main, "checkout", "-q", "--detach")
	say := s.deny().Say
	s.Contains(say, fmt.Sprintf("`git -C %s switch main`", s.main))
	s.NotContains(say, "pull --ff-only")
}

func (s *MainRefreshSuite) TestAMainCheckoutHoldingChangesIsAPersonsToRefresh() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.main, "a.go"), []byte("package changed\n"), 0o644))
	s.Contains(s.deny().Say, "so a person refreshes it")
}

func (s *MainRefreshSuite) TestAJudgeBuiltAtTheTipKeepsTheRelink() {
	s.judge.commit = s.tip
	s.NotContains(s.deny().Say, "is older than")
}

func (s *MainRefreshSuite) TestAnotherBinaryKeepsTheRelink() {
	s.judge.path = filepath.Join(s.tree, "magus")
	s.NotContains(s.deny().Say, "is older than")
}

func (s *MainRefreshSuite) TestAnUnstampedJudgeKeepsTheRelink() {
	s.judge.commit = "unknown"
	s.NotContains(s.deny().Say, "is older than")
}

func (s *MainRefreshSuite) TestTheRefreshLinesChangeNothingTheStaleBinaryHolds() {
	at := magusRepoAt
	at.workspace, at.dir = s.tree, s.tree
	ctx := jobs.WithSnapshot(s.T().Context(), jobs.Snapshot{})
	pull := fmt.Sprintf("git -C %s pull --ff-only", s.main)
	for _, line := range []string{pull, fmt.Sprintf("git -C %s fetch", s.main)} {
		s.False(commandCall(ctx, commandRuleInput{command: line, dialect: DialectBash}, at).changes, line)
	}
	s.True(commandCall(ctx, commandRuleInput{command: pull, dialect: DialectBash, lease: "w1"}, at).changes, "a worker's pull")
}

// VCSRecoveryLineSuite pins that the lines moving a stopped operation on come from each
// backend's driver, not from a list of git's.
type VCSRecoveryLineSuite struct{ suite.Suite }

func TestVCSRecoveryLineSuite(t *testing.T) { suite.Run(t, new(VCSRecoveryLineSuite)) }

func (s *VCSRecoveryLineSuite) TestAnHgRebaseContinueRecovers() {
	s.True(vcsRecoveryLine([]string{"hg", "rebase", "--continue"}))
}

func (s *VCSRecoveryLineSuite) TestAnHgHisteditAbortRecovers() {
	s.True(vcsRecoveryLine([]string{"hg", "histedit", "--abort"}))
}

func (s *VCSRecoveryLineSuite) TestASaplingGraftContinueRecovers() {
	s.True(vcsRecoveryLine([]string{"/usr/local/bin/sl", "graft", "--continue"}))
}

func (s *VCSRecoveryLineSuite) TestAGitMergeSkipIsNotACommand() {
	s.False(vcsRecoveryLine([]string{"git", "merge", "--skip"}))
}

func (s *VCSRecoveryLineSuite) TestAnHgRebaseSkipIsNotACommand() {
	s.False(vcsRecoveryLine([]string{"hg", "rebase", "--skip"}))
}

// jj never stops, so no jj line moves an operation on.
func (s *VCSRecoveryLineSuite) TestNoJJLineRecovers() {
	s.False(vcsRecoveryLine([]string{"jj", "rebase", "--continue"}))
}

func (s *VCSRecoveryLineSuite) TestAGitCherryPickSeriesStillRecovers() {
	s.True(vcsRecoveryLine([]string{"git", "cherry-pick", "abc123"}))
}

// PublishRouteSuite pins the route a stale judge names for a publish.
type PublishRouteSuite struct {
	suite.Suite
	repo    *testkit.Repo
	session string
	at      location
	sha     string
}

func TestPublishRouteSuite(t *testing.T) {
	suite.Run(t, new(PublishRouteSuite))
}

func (s *PublishRouteSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"magus.yaml": "{}\n"})
	s.session = canonicalPath(s.repo.AddWorktree("session").Root())
	testkit.Isolate(s.T())
	s.sha = s.repo.Head()
	s.at = location{cacheDir: s.T().TempDir(), workspace: s.session, dir: s.session}
	placeStub(s.T(), s.session, "", "", 0)
}

// jobCheckout is a worktree of the repository holding a ./magus that denies with exit 2.
func (s *PublishRouteSuite) jobCheckout() string {
	checkout := canonicalPath(s.repo.AddWorktree("job").Root())
	placeStub(s.T(), checkout, fmt.Sprintf(`{"commit":%q}`, s.sha), `{"decision":"deny"}`, 2)
	return checkout
}

func (s *PublishRouteSuite) pin(checkout string) {
	own := filepath.Join(checkout, "magus")
	digest, err := jobs.BinaryDigest(own)
	s.Require().NoError(err)
	store := jobs.NewStore(s.at.jobs())
	_, err = store.Update(s.T().Context(), "pinned", func(cur *jobtypes.Job) {
		*cur = jobtypes.Job{ID: "pinned", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"a.go"}}}
	})
	s.Require().NoError(err)
	_, err = store.RecordWorktree(s.T().Context(), "pinned", jobtypes.Worktree{Root: checkout, Binary: own, BinaryDigest: digest})
	s.Require().NoError(err)
}

func (s *PublishRouteSuite) deny(lease, line string) denial {
	call := judgedCall{
		seam: seamCommand, what: "`git push`", changes: true, lease: lease, command: line, dialect: DialectBash,
		judge: judgeIdentity{path: filepath.Join(s.session, "magus")},
	}
	ctx := WithLocation(s.T().Context(), s.at.cacheDir, s.session, s.session)
	return staleBinaryDenial(ctx, call, unloadStale, nil, false, s.session)
}

// today is the denial of the same call with no line to read, which no route can change.
func (s *PublishRouteSuite) today(lease string) denial {
	return s.deny(lease, "")
}

func (s *PublishRouteSuite) push() string {
	return fmt.Sprintf("git push origin %s:refs/heads/topic", s.sha)
}

func (s *PublishRouteSuite) TestAPushByFullIDNamesTheJobCheckoutsLine() {
	checkout := s.jobCheckout()
	s.pin(checkout)
	line := fmt.Sprintf("git -C %s push origin %s:refs/heads/topic", checkout, s.sha)

	d := s.deny("", s.push())
	s.Equal(fmt.Sprintf("%s To publish now, run `%s`, which job pinned's ./magus judges.", s.today("").Say, line), d.Say)
	s.Equal(s.today("").Why, d.Why)

	env := testHookEnv()
	env.OpenJobs = func(context.Context, string) (*jobs.Store, error) { return jobs.NewStore(s.at.jobs()), nil }
	env.HookBinaryPath = func() (string, error) { return filepath.Join(s.session, "magus"), nil }
	input := fmt.Sprintf(`{"cwd":%q,"tool_name":"Bash","tool_input":{"command":%q}}`, s.session, line)
	var out, errOut strings.Builder
	handled, declined, err := env.delegateToCheckout(s.T().Context(), []string{"shell"}, input, output.Options{}, &out, &errOut)
	s.True(handled)
	s.Empty(declined.note)
	s.Equal(2, exit.Code(err))
	s.Equal(`{"decision":"deny"}`, out.String())
}

func (s *PublishRouteSuite) TestAPullRequestByHeadNamesTheJobCheckoutsLine() {
	checkout := s.jobCheckout()
	s.pin(checkout)
	line := "gh pr create --head topic --title t --body b"
	s.Contains(s.deny("", line).Say, fmt.Sprintf("run `cd %s && %s`", checkout, line))
}

func (s *PublishRouteSuite) TestWithNoPinnedCheckoutTheFixStandsAndSaysNoneDoes() {
	s.jobCheckout()
	d := s.deny("", s.push())
	s.Equal(s.today("").Say, d.Say)
	s.Contains(d.Why, "No job checkout stands to publish this from")
}

func (s *PublishRouteSuite) TestAPinnedBinaryThatCannotLoadItsTreeIsNoRoute() {
	checkout := s.jobCheckout()
	lock := filepath.Join(checkout, "internal", "commands", "testdata", "api.lock")
	s.Require().NoError(os.MkdirAll(filepath.Dir(lock), 0o755))
	s.Require().NoError(os.WriteFile(lock, []byte("{}\n"), 0o644))
	s.pin(checkout)
	s.Equal(s.today("").Say, s.deny("", s.push()).Say)
}

func (s *PublishRouteSuite) TestALineThatNamesNoCommitGetsNoRoute() {
	s.pin(s.jobCheckout())
	for _, line := range []string{
		"git push",
		"git push origin HEAD:topic",
		"git push origin topic",
		fmt.Sprintf("git -C %s push origin %s:refs/heads/topic", s.session, s.sha),
		"git commit -m x && " + s.push(),
		"gh pr create --title t --body b",
		"gh pr create --head topic --body-file body.md",
		"touch notes.txt",
	} {
		s.Equal(s.today(""), s.deny("", line), line)
	}
}

func (s *PublishRouteSuite) TestALeasedWorkersRefusalIsUnchanged() {
	s.pin(s.jobCheckout())
	s.Equal(s.today("worker"), s.deny("worker", s.push()))
}
