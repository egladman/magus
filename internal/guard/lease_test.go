package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/internal/workspace"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// writeRun plants one invocation log: a started event carrying argv, with the file's
// modification time standing in for when the run finished.
func writeRun(t *testing.T, dir, id string, started time.Time, dur time.Duration, args ...string) {
	t.Helper()
	quoted := ""
	for i, a := range args {
		if i > 0 {
			quoted += ","
		}
		quoted += fmt.Sprintf("%q", a)
	}
	line := fmt.Sprintf(`{"ts":%d,"inv":%q,"kind":"started","command":{"arguments":[%s],"trigger":"run"}}`,
		started.UnixMilli(), id, quoted)
	path := filepath.Join(dir, id+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(line+"\n"), 0o644))
	finished := started.Add(dur)
	require.NoError(t, os.Chtimes(path, finished, finished))
}

func TestADryRunForkIsNoLedgerWrite(t *testing.T) {
	for _, verb := range []string{"fork", "apply"} {
		args := []string{"job", verb, "--dry-run", "--stdin"}
		require.Equal(t, rebind{}, leaseRebind(hint.Invocation{Name: "magus", Args: args}, "", holder{}))
		require.False(t, magusFlag([]string{"job", verb, "--dry-run=false", "--stdin"}, "dry-run"))
	}
}

func TestIsGateCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"affected", "ci"}, true},
		{[]string{"affected", "ci", "--no-default-charms"}, true},
		{[]string{"run", "ci", "."}, true},
		{[]string{"run", "ci:rw", "."}, true},
		{[]string{"-v", "affected", "ci"}, true},
		{[]string{"affected", "--timeout", "5m", "ci"}, true},
		{[]string{"run", "ci-lint", "."}, false},
		{[]string{"run", "test", "."}, false},
		// The false positive a regex over the raw command line could not avoid: a
		// trailing test filter that happens to be the word ci.
		{[]string{"run", "go::go-test", ".", "--", "-run", "ci"}, false},
		{[]string{"ls", "targets", "."}, false},
	} {
		assert.Equal(t, tc.want, isGateCommand(tc.args), "%v", tc.args)
	}
}

// The rule fires on the GATE, not on anything that spawns work. The first version
// gated on the same "spawns work" pattern the contention rule uses, so it advised
// reaching for a narrower target while the caller was running one.
func TestCommandRunsGate(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{"magus affected ci", true},
		{"./magus affected ci --no-default-charms", true},
		{"magus run ci .", true},
		{"mise exec -- ./magus affected ci", true},
		{"git commit -m x && magus affected ci", true},
		// The narrow targets the advisory itself recommends.
		{"magus run test .", false},
		{"./magus run go::go-test . --silent -- ./cmd/magus/", false},
		{"magus run lint .", false},
		{"magus ls targets .", false},
		// Prose naming the gate is not an invocation of it.
		{`git commit -m "run ci before pushing"`, false},
		{"", false},
	} {
		assert.Equal(t, tc.want, commandRunsGate(tc.command), "%q", tc.command)
	}
}

// One log file is one invocation, so there is nothing to cluster. The old shape
// inferred invocations from per-spell timestamps and reported one gate as several.
func TestRecentGateRunsCountsOneInvocationPerLog(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	// A real gate spans minutes, which is what made timestamp clustering wrong.
	writeRun(t, dir, "inv1", now.Add(-40*time.Minute), 158*time.Second, "affected", "ci")
	writeRun(t, dir, "inv2", now.Add(-10*time.Minute), 150*time.Second, "affected", "ci")

	runs, spent := recentGateRuns(dir, now)
	assert.Equal(t, 2, runs, "two logs, two invocations, however long each ran")
	// Rounded: the log stores milliseconds and the file's modification time keeps
	// nanoseconds, so the two disagree below the precision anyone reports.
	assert.Equal(t, 308*time.Second, spent.Round(time.Second),
		"wall clock, not a sum of per-project samples")
}

func TestRecentGateRunsIgnoresOtherCommands(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeRun(t, dir, "inv1", now.Add(-5*time.Minute), time.Minute, "run", "test", ".")
	writeRun(t, dir, "inv2", now.Add(-4*time.Minute), time.Minute, "graph", "build")

	runs, _ := recentGateRuns(dir, now)
	assert.Zero(t, runs)
}

// Yesterday's runs say nothing about today's session.
func TestRecentGateRunsIgnoresRunsOutsideTheWindow(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeRun(t, dir, "old", now.Add(-verifyRepeatWindow-time.Hour), time.Minute, "affected", "ci")

	runs, _ := recentGateRuns(dir, now)
	assert.Zero(t, runs)
}

// Frequency alone is not waste. A repeat gate over an unchanged tree is mostly cache
// hits and finishes in seconds: the cache working, not something to advise about.
func TestAdviseRepeatVerifyIgnoresCheapRepeats(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for i := range 6 {
		writeRun(t, dir, fmt.Sprintf("inv%d", i), now.Add(-time.Duration(i)*time.Minute), 2*time.Second, "affected", "ci")
	}
	full, brief := adviseRepeatVerify(dir, now)
	assert.Empty(t, full, "six cached gates cost seconds")
	assert.Empty(t, brief)
}

func TestAdviseRepeatVerifyFiresOnceItHasCost(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for i := range 3 {
		writeRun(t, dir, fmt.Sprintf("inv%d", i), now.Add(-time.Duration(i*10)*time.Minute), 150*time.Second, "affected", "ci")
	}
	full, brief := adviseRepeatVerify(dir, now)
	got := full.Say
	assert.Contains(t, got, "3 times")
	assert.Contains(t, got, "7m30s")
	// The cost, then the command that SIZES the decision. It names --plan rather than a
	// target because the plan is what says whether the gate is worth it; naming a target
	// would be magus choosing for the caller, and this tier cannot enforce that choice
	// anyway.
	assert.Contains(t, got, "--plan", "the advisory must hand back the command that sizes the risk")
	assert.NotContains(t, got, "magus ls targets", "the advisory must not name a target")

	// The repeat keeps the two facts that moved since the caller last read the full text,
	// and the command that acts on them. A repeat nobody can act on is noise.
	assert.Contains(t, brief, "3 times")
	assert.Contains(t, brief, "7m30s")
	assert.Contains(t, brief, "--plan")
	assert.Less(t, len(brief), len(got), "the repeat form must not be longer than the full text")
}

// A single run is the practice working, not something to interrupt.
func TestAdviseRepeatVerifyIsSilentForOneRun(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeRun(t, dir, "inv1", now.Add(-time.Minute), 10*time.Minute, "affected", "ci")

	full, _ := adviseRepeatVerify(dir, now)
	assert.Empty(t, full)
}

// No run log is no data, not zero runs.
func TestAdviseRepeatVerifyIsSilentWithoutARunLog(t *testing.T) {
	absent, _ := adviseRepeatVerify("", time.Now())
	assert.Empty(t, absent)
	missing, _ := adviseRepeatVerify(filepath.Join(t.TempDir(), "absent"), time.Now())
	assert.Empty(t, missing)
}

// verifyRepeatRepository is a git workspace on main. Its run log holds runs
// gate invocations, and its session store holds a verdict of outcome at HEAD.
func verifyRepeatRepository(t *testing.T, runs int, outcome string) (context.Context, *testkit.Repo) {
	t.Helper()
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{".gitignore": ".magus/\n", "a.go": "package a\n"})
	cacheDir := filepath.Join(repo.Root(), ".magus")
	runsDir := filepath.Join(cacheDir, "runs")
	require.NoError(t, os.MkdirAll(runsDir, 0o755))
	now := time.Now()
	for i := range runs {
		writeRun(t, runsDir, "gate-"+strconv.Itoa(i), now.Add(-time.Duration(30-i)*time.Minute), time.Minute, "affected", "ci")
	}
	dir, err := sessions.Dir(repo.Root())
	require.NoError(t, err)
	require.NoError(t, sessions.RecordGate(t.Context(), dir, sessions.GateResult{
		Target: types.TargetCI, Scope: sessions.GateScopeAffected, Ref: "main", Commit: repo.Head(), Outcome: outcome, Inv: "inv-green",
	}, session.InvocationStart{Workspace: repo.Root()}))
	return withSecrets(context.WithValue(t.Context(), locationKey{}, location{cacheDir: cacheDir, workspace: repo.Root()})), repo
}

// From the third gate in the window, a gate over a tree its newest verdict passed and that
// nothing changed since is refused: it can only pass again, and the advisory that only said
// so was gated past again and again. A change after the verdict, a red verdict that names
// no failing target, fewer runs or a command that is not the gate refuse nothing.
func TestDenyRepeatVerify(t *testing.T) {
	const gate = "./magus affected ci"

	t.Run("a third gate over an unchanged green tree", func(t *testing.T) {
		ctx, repo := verifyRepeatRepository(t, 2, session.OutcomePass)
		// Dirty before the verdict: the tree the gate passed already held it.
		repo.Write("a.go", "package a\n\nvar x = 1\n")
		before := time.Now().Add(-time.Hour)
		require.NoError(t, os.Chtimes(repo.Path("a.go"), before, before))

		d := denyRepeatVerify(ctx, Dependencies{}, "", gate)
		require.NotEmpty(t, d)
		assert.Contains(t, d.Say, "`ci` passed on this branch")
		assert.Contains(t, d.Say, "run inv-green", "the refusal names the passing run")
		assert.Contains(t, d.Say, "nothing changed since")
		assert.Contains(t, d.Why, repo.Head(), "the rationale names the verdict's commit")
		assert.Contains(t, d.Why, "--plan", "and the command that sizes the risk")

		raised := Judge(ctx, Dependencies{Builtins: map[string]builtin.Setting{string(advisoryVerifyRepeat): {Decision: builtin.Deny}}}, Request{Input: gate})
		assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(advisoryVerifyRepeat)}, judgedAs(raised),
			"Judge reaches the rule through the role-scoped list")
	})
	t.Run("a file written after the verdict", func(t *testing.T) {
		ctx, repo := verifyRepeatRepository(t, 2, session.OutcomePass)
		repo.Write("b.go", "package a\n")
		after := time.Now().Add(time.Minute)
		require.NoError(t, os.Chtimes(repo.Path("b.go"), after, after))
		assert.Empty(t, denyRepeatVerify(ctx, Dependencies{}, "", gate))
	})
	t.Run("a commit after the verdict", func(t *testing.T) {
		ctx, repo := verifyRepeatRepository(t, 2, session.OutcomePass)
		repo.Commit("more", map[string]string{"c.go": "package a\n"})
		after := time.Now().Add(time.Minute)
		require.NoError(t, os.Chtimes(repo.Path("c.go"), after, after))
		assert.Empty(t, denyRepeatVerify(ctx, Dependencies{}, "", gate))
	})
	t.Run("a red verdict whose run recorded no failing target", func(t *testing.T) {
		ctx, _ := verifyRepeatRepository(t, 2, session.OutcomeFail)
		assert.Empty(t, denyRepeatVerify(ctx, Dependencies{}, "", gate))
	})
	t.Run("the second gate", func(t *testing.T) {
		ctx, _ := verifyRepeatRepository(t, 1, session.OutcomePass)
		assert.Empty(t, denyRepeatVerify(ctx, Dependencies{}, "", gate))
	})
	t.Run("a gate placed in another checkout with its own changes", func(t *testing.T) {
		ctx, landing := verifyRepeatRepository(t, 2, session.OutcomePass)
		other := testkit.NewRepository(t, map[string]string{".gitignore": ".magus/\n", "a.go": "package a\n", "magusfile.buzz": "\n"})
		otherRuns := filepath.Join(other.Root(), ".magus", "runs")
		require.NoError(t, os.MkdirAll(otherRuns, 0o755))
		for i := range 2 {
			writeRun(t, otherRuns, "other-"+strconv.Itoa(i), time.Now().Add(-time.Duration(30-i)*time.Minute), time.Minute, "affected", "ci")
		}
		otherDir, err := sessions.Dir(other.Root())
		require.NoError(t, err)
		require.NoError(t, sessions.RecordGate(t.Context(), otherDir, sessions.GateResult{
			Target: types.TargetCI, Scope: sessions.GateScopeAffected, Ref: "main", Commit: other.Head(), Outcome: session.OutcomePass, Inv: "inv-other",
		}, session.InvocationStart{Workspace: other.Root()}))
		other.Write("b.go", "package a\n")
		after := time.Now().Add(time.Minute)
		require.NoError(t, os.Chtimes(other.Path("b.go"), after, after))

		placed := fmt.Sprintf("%s/magus -C %s affected ci", other.Root(), other.Root())
		assert.NotEmpty(t, denyRepeatVerify(ctx, Dependencies{}, "", fmt.Sprintf("./magus -C %s affected ci", landing.Root())),
			"the landing checkout's own unchanged green tree is still refused")
		assert.Empty(t, denyRepeatVerify(ctx, Dependencies{}, "", placed),
			"the landing branch's verdict does not judge a gate that runs in another checkout")
	})
	t.Run("a command that is not the gate", func(t *testing.T) {
		ctx, _ := verifyRepeatRepository(t, 2, session.OutcomePass)
		assert.Empty(t, denyRepeatVerify(ctx, Dependencies{}, "", "./magus run test ."))
		assert.Empty(t, denyRepeatVerify(ctx, Dependencies{}, "", "./magus affected ci --plan"))
	})
}

// redGateSuite pins the refusal of a gate repeated over the unchanged tree a red gate
// failed, before any target it failed has passed alone (build-budget recommendation 3).
type redGateSuite struct {
	suite.Suite
	layers ctxLayers
	repo   *testkit.Repo
	dir    string
}

func TestRedGateSuite(t *testing.T) { suite.Run(t, new(redGateSuite)) }

const redGate = "./magus affected ci"

// SetupTest records a red gate at HEAD, run "inv-red", which failed the root's go-test
// and docs' lint. No gate ran before it in the window.
func (s *redGateSuite) SetupTest() {
	ctx, repo := verifyRepeatRepository(s.T(), 0, session.OutcomeFail)
	s.layers, s.repo = locationLayers(ctx), repo
	dir, err := sessions.Dir(repo.Root())
	s.Require().NoError(err)
	s.dir = dir
	s.results("inv-green",
		session.TargetResult{Project: ".", Target: "go-test", Outcome: session.OutcomeFail},
		session.TargetResult{Project: "docs", Target: "lint", Outcome: session.OutcomeFail},
		session.TargetResult{Project: ".", Target: types.TargetCI, Outcome: session.OutcomeFail},
	)
}

func (s *redGateSuite) results(inv string, results ...session.TargetResult) {
	w, err := session.Open(s.T().Context(), sessions.StoreConfig(s.dir, inv, session.InvocationStart{Workspace: s.repo.Root()}))
	s.Require().NoError(err)
	for _, r := range results {
		s.Require().NoError(w.Append(s.T().Context(), session.KindTargetResult, r))
	}
}

func (s *redGateSuite) TestTheFirstRepeatIsRefusedNamingEachTargetAndItsNarrowRun() {
	d := denyRepeatVerify(s.testContext(), Dependencies{}, "", redGate)
	s.Require().NotEmpty(d)
	s.Contains(d.Say, "`ci` failed on this branch")
	s.Contains(d.Say, "run inv-green")
	s.Contains(d.Say, "`.:go-test`, `docs:lint`")
	s.Contains(d.Say, "run go-test .")
	s.Contains(d.Say, "run lint docs")
	s.NotContains(d.Say, "`.:ci`", "the gate's own target is not owed")
	s.Contains(d.Why, s.repo.Head())
}

func (s *redGateSuite) TestEachTargetPassingAloneAdmitsTheGate() {
	time.Sleep(2 * time.Millisecond)
	s.results("narrow-test", session.TargetResult{Project: ".", Target: "go-test", Outcome: session.OutcomePass})
	d := denyRepeatVerify(s.testContext(), Dependencies{}, "", redGate)
	s.Require().NotEmpty(d, "docs' lint is still owed")
	s.NotContains(d.Say, "go-test")

	s.results("narrow-lint", session.TargetResult{Project: "docs", Target: "lint", Outcome: session.OutcomePass})
	s.Empty(denyRepeatVerify(s.testContext(), Dependencies{}, "", redGate))
}

func (s *redGateSuite) TestAHarnessWriteAfterTheRedGateAdmitsIt() {
	time.Sleep(2 * time.Millisecond)
	s.Require().NoError(sessions.RecordHarnessWrite(s.T().Context(), s.dir, sessions.HarnessWrite{Paths: []string{".claude/skills/x/SKILL.md"}},
		session.InvocationStart{Workspace: s.repo.Root()}))
	s.Empty(denyRepeatVerify(s.testContext(), Dependencies{}, "", redGate))
}

func (s *redGateSuite) TestAHarnessWriteBeforeTheRedGateStillRefusesIt() {
	s.Require().NoError(sessions.RecordHarnessWrite(s.T().Context(), s.dir, sessions.HarnessWrite{Paths: []string{".claude/skills/x/SKILL.md"}},
		session.InvocationStart{Workspace: s.repo.Root()}))
	time.Sleep(2 * time.Millisecond)
	s.Require().NoError(sessions.RecordGate(s.T().Context(), s.dir, sessions.GateResult{
		Target: types.TargetCI, Scope: sessions.GateScopeAffected, Ref: "main", Commit: s.repo.Head(), Outcome: session.OutcomeFail, Inv: "inv-green",
	}, session.InvocationStart{Workspace: s.repo.Root()}))
	s.NotEmpty(denyRepeatVerify(s.testContext(), Dependencies{}, "", redGate))
}

func (s *redGateSuite) TestAFileWrittenAfterTheRedGateAdmitsIt() {
	s.repo.Write("a.go", "package a\n\nvar fixed = true\n")
	after := time.Now().Add(time.Minute)
	s.Require().NoError(os.Chtimes(s.repo.Path("a.go"), after, after))
	s.Empty(denyRepeatVerify(s.testContext(), Dependencies{}, "", redGate))
}

func TestWorkspaceRunsDirNeedsAResolvedCacheDir(t *testing.T) {
	root := t.TempDir()
	assert.Empty(t, workspaceRunsDir(""),
		"an unresolved cache dir is no run log: the literal name is relative, and this hook's own directory is the one thing it must not stand for")

	cacheDir := filepath.Join(root, ".magus")
	assert.Empty(t, workspaceRunsDir(cacheDir), "no runs dir yet is no run log")

	require.NoError(t, os.MkdirAll(filepath.Join(cacheDir, "runs"), 0o755))
	assert.Equal(t, filepath.Join(cacheDir, "runs"), workspaceRunsDir(cacheDir))
}

// narrowLease is a delegated worker assigned one package's tests: the shape the
// multi-agent skill hands out, and the shape the gate deny is scoped to.
func narrowLease() jobtypes.Job {
	return jobtypes.Job{
		ID:         "harness/lease-scoped-deny",
		Agent:      jobtypes.Instructed("lease-scoped denies in the guard"),
		Paths:      jobtypes.Paths{Write: []string{"cmd/magus/**"}},
		Validation: "magus run go::go-test . -- ./internal/ledger/",
		State:      jobtypes.StateRunning,
		Registered: 1,
	}
}

// TestDenyLeaseScopedGate pins the refusal and what it has to carry: the command and the
// check to run instead in its verdict, and the lease and the row field that decided it in
// its rationale, so a reader can repair the row instead of routing around the guard.
func TestDenyLeaseScopedGate(t *testing.T) {
	ctx, _ := fleetFixture(t, narrowLease())

	for _, command := range []string{
		"./magus affected ci --no-default-charms",
		"magus run ci .",
		"mise exec -- ./magus affected ci",
	} {
		reason := denyLeaseScopedGate(ctx, Dependencies{}, "harness/lease-scoped-deny", command)
		require.NotEmpty(t, reason, "%q", command)
		assert.Equal(t, fmt.Sprintf("magus workspace: `%s` is the integrator's gate; run your check: `magus run go::go-test . --budget-wait 0 -- ./internal/ledger/`.", command), reason.Say,
			"the verdict names what it refused and hands back the check to run instead")
		assert.Contains(t, reason.Why, "harness/lease-scoped-deny", "the rationale must name the lease")
		assert.Contains(t, reason.Why, "the check on lease", "the rationale must name the field that decided it")
	}

	// A bound row that declares NO check is refused too: an empty field says nobody wrote
	// down what this unit should run, which is a reason to ask rather than a licence to
	// run everything. See the doc comment on denyLeaseScopedGate.
	t.Run("a row that declared no check at all", func(t *testing.T) {
		lease := narrowLease()
		lease.Validation = ""
		undeclared, _ := fleetFixture(t, lease)
		reason := denyLeaseScopedGate(undeclared, Dependencies{}, lease.ID, "./magus affected ci")
		require.NotEmpty(t, reason)
		assert.Contains(t, reason.Say, lease.ID, "the denial must name the lease")
		assert.Contains(t, reason.Say, "declares no check", "the denial must say why: nothing was recorded to run instead")
		assert.Contains(t, reason.Why, "record a check on this row", "the rationale must name who records one")
	})

	// A job's check is never the gate, so a row naming it no longer owns it: only the
	// checkout's integrator gates.
	t.Run("a row whose check names the gate", func(t *testing.T) {
		for _, validation := range []string{"ci", "magus affected ci", "magus run ci ."} {
			lease := narrowLease()
			lease.Validation = validation
			named, _ := fleetFixture(t, lease)
			reason := denyLeaseScopedGate(named, Dependencies{}, lease.ID, "./magus affected ci")
			require.NotEmpty(t, reason, "%q", validation)
			assert.Contains(t, reason.Say, "a job's check is never the gate", "%q", validation)
			assert.Contains(t, reason.Why, "<parent>/integrate "+lease.ID, "%q: names the role that gates", validation)
		}
	})
}

// integratorFixture seeds row as taken in the fixture's checkout, unless it names a
// checkout root of its own, and returns the context pinning that checkout with the
// dependencies of the subagent a1 spawned as title.
func integratorFixture(t *testing.T, row jobtypes.Job, title string) (context.Context, Dependencies) {
	t.Helper()
	ctx, root := fleetFixture(t)
	at, ok := ctx.Value(locationKey{}).(location)
	require.True(t, ok)
	row.CheckoutRoot = cmp.Or(row.CheckoutRoot, root)
	_, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: root}).Update(t.Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
	require.NoError(t, err)
	caller := jobs.Caller{Host: "claude-code", Session: "s1", Agent: "a1"}
	facts := hint.NewGate(at.cacheDir, FactsKey(caller.Host, caller.Session))
	writeSpawnedAgent(facts, caller.Agent, spawnedAgent{Description: title})
	return ctx, Dependencies{caller: caller, facts: facts}
}

// TestTheCheckoutsIntegratorBuildsAndRegenerates pins who integrates a checkout: the role
// and the checkout decide, never the row's check. The integrator under a go-test check
// builds, regenerates, formats, lints and gates; the same lease held by the root, by a
// change-role worker, or taken in another checkout is a worker held to its check.
func TestTheCheckoutsIntegratorBuildsAndRegenerates(t *testing.T) {
	row := narrowLease()
	row.Validation = ""
	row.Check = rawCheck("go-test", ".")
	integrating := []string{
		"./magus run go-build .",
		"./magus run generate --all -s",
		"./magus run content-generate docs",
		"./magus run go::go-fmt .",
		"./magus run lint .",
		"./magus affected ci",
	}

	// The generate targets are left out of the refusals: with no workspace to read, a
	// `-generate` name stands in for a producer of the write paths and passes any worker.
	refused := []string{"./magus run go-build .", "./magus run go::go-fmt .", "./magus run lint .", "./magus affected ci"}

	ctx, deps := integratorFixture(t, row, "root/integrate "+row.ID)
	for _, command := range integrating {
		assert.Empty(t, denyLeaseScopedGate(ctx, deps, row.ID, command), "the integrator: %s", command)
	}
	role, _ := actingRole(ctx, hookLocation(ctx, deps), row.ID, "root/integrate "+row.ID)
	assert.Equal(t, types.AgentRoleIntegrator, role, "the command rule hears the role")

	root := deps
	root.caller.Agent = ""
	for _, command := range refused {
		assert.True(t, denyLeaseScopedGate(ctx, root, row.ID, command).refused(), "the root holding the integrator's lease never builds: %s", command)
	}
	assert.Empty(t, denyLeaseGate(ctx, root, row.ID, "./magus affected ci"), "the gate is still the root's while it holds a parentless row")

	for name, title := range map[string]string{
		"a change-role worker":                  "root/feat " + row.ID,
		"an integrate title naming another job": "root/integrate harness/other",
	} {
		ctx, deps := integratorFixture(t, row, title)
		for _, command := range refused {
			assert.True(t, denyLeaseScopedGate(ctx, deps, row.ID, command).refused(), "%s: %s", name, command)
		}
		role, _ := actingRole(ctx, hookLocation(ctx, deps), row.ID, title)
		assert.Equal(t, types.AgentRoleWorker, role, name)
	}

	t.Run("an integrate title in a checkout the row was not taken in", func(t *testing.T) {
		isolated := row
		isolated.CheckoutRoot = t.TempDir()
		ctx, deps := integratorFixture(t, isolated, "root/integrate "+row.ID)
		for _, command := range refused {
			assert.True(t, denyLeaseScopedGate(ctx, deps, row.ID, command).refused(), command)
		}
	})
}

// TestACheckoutHolderGatesInItsOwnCheckout pins that a --checkout holder runs the gate in
// the checkout it holds under any title, builds nothing else, and is still a worker.
func TestACheckoutHolderGatesInItsOwnCheckout(t *testing.T) {
	row := narrowLease()
	row.Validation = ""
	row.Check = rawCheck("go-test", ".")
	ctx, deps := integratorFixture(t, row, "root/feat "+row.ID)
	recordCheckout := func(ctx context.Context) {
		at, ok := ctx.Value(locationKey{}).(location)
		require.True(t, ok)
		store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
		_, err := store.RecordWorktree(t.Context(), row.ID, jobtypes.Worktree{Root: at.workspace})
		require.NoError(t, err)
	}
	recordCheckout(ctx)
	for _, command := range []string{"./magus affected ci", "magus run ci .", "./magus -C . affected ci"} {
		assert.Empty(t, denyLeaseScopedGate(ctx, deps, row.ID, command), command)
	}
	for _, command := range []string{"./magus run go-build .", "./magus run lint ."} {
		assert.True(t, denyLeaseScopedGate(ctx, deps, row.ID, command).refused(), command)
	}
	role, _ := actingRole(ctx, hookLocation(ctx, deps), row.ID, "root/feat "+row.ID)
	assert.Equal(t, types.AgentRoleWorker, role, "holding the checkout is not integrating it")

	elsewhere := row
	elsewhere.CheckoutRoot = t.TempDir()
	ctx, deps = integratorFixture(t, elsewhere, "root/feat "+row.ID)
	recordCheckout(ctx)
	assert.True(t, denyLeaseScopedGate(ctx, deps, row.ID, "./magus affected ci").refused(), "a row taken in another checkout")
}

func TestACheckoutHolderGatesWhereTheCallRuns(t *testing.T) {
	workspaceDir := func() string {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "magus.yaml"), nil, 0o644))
		return dir
	}
	held, other := workspaceDir(), workspaceDir()
	row := narrowLease()
	row.Validation = ""
	row.Check = rawCheck("go-test", ".")
	row.CheckoutRoot = held
	ctx, deps := integratorFixture(t, row, "root/feat "+row.ID)
	at, ok := ctx.Value(locationKey{}).(location)
	require.True(t, ok)
	_, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).RecordWorktree(t.Context(), row.ID, jobtypes.Worktree{Root: held})
	require.NoError(t, err)

	for _, command := range []string{
		fmt.Sprintf("cd %s && ./magus affected ci", held),
		fmt.Sprintf("./magus -C %s affected ci", held),
		fmt.Sprintf("./magus --root %s run ci .", held),
		fmt.Sprintf("cd %s && ./magus -C %s affected ci", other, held),
		fmt.Sprintf("cd %s && ./magus affected ci && ./magus run ci .", held),
	} {
		assert.Empty(t, denyLeaseScopedGate(ctx, deps, row.ID, command), command)
	}
	for _, command := range []string{
		"./magus affected ci",
		fmt.Sprintf("cd %s && ./magus affected ci", other),
		fmt.Sprintf("./magus -C %s affected ci", other),
		fmt.Sprintf("cd %s && ./magus -C %s affected ci", held, other),
		fmt.Sprintf("cd %s && ./magus affected ci && cd %s && ./magus affected ci", held, other),
		fmt.Sprintf("cd %s && ./magus -C $DIR affected ci", held),
		fmt.Sprintf("cd %s || ./magus affected ci", held),
	} {
		assert.True(t, denyLeaseScopedGate(ctx, deps, row.ID, command).refused(), command)
	}
}

func markedWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "magus.yaml"), nil, 0o644))
	return dir
}

// heldRowFixture seeds a worker row taken in held, titled for role, and returns its
// context, with the worktree recorded at worktreeRoot unless that is empty.
func heldRowFixture(t *testing.T, held, worktreeRoot, role string) (context.Context, Dependencies, jobtypes.Job) {
	t.Helper()
	row := narrowLease()
	row.Validation = ""
	row.Check = rawCheck("go-test", ".")
	row.CheckoutRoot = held
	ctx, deps := integratorFixture(t, row, fmt.Sprintf("root/%s %s", role, row.ID))
	if worktreeRoot != "" {
		at, ok := ctx.Value(locationKey{}).(location)
		require.True(t, ok)
		_, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).RecordWorktree(t.Context(), row.ID, jobtypes.Worktree{Root: worktreeRoot})
		require.NoError(t, err)
	}
	return ctx, deps, row
}

func TestDenyLeaseCheckoutPlacesACallByItsLine(t *testing.T) {
	held, other := markedWorkspace(t), markedWorkspace(t)
	ctx, deps, row := heldRowFixture(t, held, held, "feat")
	// The remedy names ./magus only where one exists (row 567).
	require.NoError(t, os.WriteFile(filepath.Join(held, "magus"), nil, 0o755))

	for _, command := range []string{
		fmt.Sprintf("cd %s && ./magus run go-test .", held),
		fmt.Sprintf("./magus -C %s run go-test .", held),
		fmt.Sprintf("./magus --root=%s run go-test .", held),
		fmt.Sprintf("cd %s && ./magus -C %s run go-test .", other, held),
		"./magus run go-test . --plan",
		"./magus run go-test . --dry-run",
		"./magus --help",
		"./magus describe job feat",
		fmt.Sprintf("./magus -C %s describe job feat", other),
		"echo ./magus run go-test .",
	} {
		assert.Empty(t, denyLeaseCheckout(ctx, deps, row.ID, command), command)
	}

	for _, command := range []string{
		"./magus run go-test .",
		fmt.Sprintf("cd %s && ./magus run go-test .", other),
		fmt.Sprintf("./magus -C %s run go-test .", other),
		fmt.Sprintf("cd %s && ./magus -C %s run go-test .", held, other),
		"cd $WORKTREE && ./magus run go-test .",
	} {
		got := denyLeaseCheckout(ctx, deps, row.ID, command)
		require.True(t, got.refused(), command)
		assert.Contains(t, got.Say, fmt.Sprintf("`cd %s && ./magus run go-test .`", held), command)
	}
}

func TestDenyLeaseCheckoutStaysQuiet(t *testing.T) {
	held := markedWorkspace(t)

	t.Run("no lease", func(t *testing.T) {
		ctx, deps, _ := heldRowFixture(t, held, held, "feat")
		assert.Empty(t, denyLeaseCheckout(ctx, deps, "", "./magus run go-test ."))
	})
	t.Run("a row with no worktree", func(t *testing.T) {
		ctx, deps, row := heldRowFixture(t, held, "", "feat")
		assert.Empty(t, denyLeaseCheckout(ctx, deps, row.ID, "./magus run go-test ."))
	})
	t.Run("a checkout the envelope is in", func(t *testing.T) {
		ctx, deps, row := heldRowFixture(t, held, "", "feat")
		at, ok := ctx.Value(locationKey{}).(location)
		require.True(t, ok)
		_, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).RecordWorktree(t.Context(), row.ID, jobtypes.Worktree{Root: at.workspace})
		require.NoError(t, err)
		assert.Empty(t, denyLeaseCheckout(ctx, deps, row.ID, "./magus run go-test ."))
	})
	t.Run("an untaken row its fork adopted a checkout for", func(t *testing.T) {
		ctx, deps, row := untakenRowFixture(t, jobtypes.Worktree{Root: held})
		assert.Empty(t, denyLeaseCheckout(ctx, deps, row.ID, "./magus job exec "+row.ID), "exec binds it where the worker runs")
	})
	t.Run("an untaken row its fork made a checkout for", func(t *testing.T) {
		ctx, deps, row := untakenRowFixture(t, jobtypes.Worktree{Root: held, Made: true})
		assert.True(t, denyLeaseCheckout(ctx, deps, row.ID, "./magus job exec "+row.ID).refused(), "a made checkout is the one place it is taken")
	})
}

// untakenRowFixture seeds a worker row nobody took, bound to wt, and returns its context.
func untakenRowFixture(t *testing.T, wt jobtypes.Worktree) (context.Context, Dependencies, jobtypes.Job) {
	t.Helper()
	ctx, root := fleetFixture(t)
	at, ok := ctx.Value(locationKey{}).(location)
	require.True(t, ok)
	row := narrowLease()
	row.Validation = ""
	row.Check = rawCheck("go-test", ".")
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: root})
	_, err := store.Update(t.Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
	require.NoError(t, err)
	_, err = store.RecordWorktree(t.Context(), row.ID, wt)
	require.NoError(t, err)
	caller := jobs.Caller{Host: "claude-code", Session: "s1", Agent: "a1"}
	facts := hint.NewGate(at.cacheDir, FactsKey(caller.Host, caller.Session))
	writeSpawnedAgent(facts, caller.Agent, spawnedAgent{Description: "root/feat " + row.ID})
	return ctx, Dependencies{caller: caller, facts: facts}, row
}

func TestAnIntegratorIsJudgedWhereItsLineRuns(t *testing.T) {
	held := markedWorkspace(t)
	ctx, deps, row := heldRowFixture(t, held, "", "integrate")

	assert.Empty(t, denyLeaseScopedGate(ctx, deps, row.ID, fmt.Sprintf("cd %s && ./magus run go-build .", held)), "the integrator's checkout, named on the line")
	assert.True(t, denyLeaseScopedGate(ctx, deps, row.ID, "./magus run go-build .").refused(), "the same call from the envelope's checkout")

	_, worker := workerRuns(ctx, deps, row.ID, fmt.Sprintf("cd %s && ./magus run go-test .", held))
	assert.False(t, worker, "the integrator's background run, named on the line, is not a worker's")
	_, worker = workerRuns(ctx, deps, row.ID, "./magus run go-test .")
	assert.True(t, worker, "the same run from the envelope's checkout is a worker's")
}

// TestDenyLeaseScopedGateStaysQuiet covers every silence. The rule is a seatbelt for
// harnesses that opt in: each of these is a case where nothing declared the gate to be
// out of scope, and a guard that cannot evaluate a rule must not block a tool call.
func TestDenyLeaseScopedGateStaysQuiet(t *testing.T) {
	ctx, _ := fleetFixture(t, narrowLease())

	t.Run("no lease", func(t *testing.T) {
		assert.Empty(t, denyLeaseScopedGate(ctx, Dependencies{}, "", "./magus affected ci"))
	})

	t.Run("a lease with no row", func(t *testing.T) {
		assert.Empty(t, denyLeaseScopedGate(ctx, Dependencies{}, "harness/absent", "./magus affected ci"))
	})

	t.Run("a terminal row", func(t *testing.T) {
		lease := narrowLease()
		lease.State = jobtypes.StatePass
		done, _ := fleetFixture(t, lease)
		assert.Empty(t, denyLeaseScopedGate(done, Dependencies{}, lease.ID, "./magus affected ci"))
	})

	// denyLeaseGate alone: every other target is worker-check-only's, graded below.
	t.Run("a command that is not the gate", func(t *testing.T) {
		assert.Empty(t, denyLeaseGate(ctx, Dependencies{}, "harness/lease-scoped-deny", "./magus run go-build ."))
		assert.Empty(t, denyLeaseGate(ctx, Dependencies{}, "harness/lease-scoped-deny", "./magus run go::go-test . -- -run Ci ./cmd/magus/"))
	})

	t.Run("no trail location", func(t *testing.T) {
		// Pinned EMPTY rather than left unpinned, so the case cannot reach the developer's
		// own job store and grade against whatever plan they are really running.
		nowhere := context.WithValue(t.Context(), locationKey{}, location{})
		assert.Empty(t, denyLeaseScopedGate(nowhere, Dependencies{}, "harness/lease-scoped-deny", "./magus affected ci"))
	})
}

// figuresLease is a figure worker whose one check regenerates diagrams.
func figuresLease() jobtypes.Job {
	return jobtypes.Job{
		ID:         "figures/flow",
		Agent:      jobtypes.Instructed("draw the flow figure"),
		Paths:      jobtypes.Paths{Write: []string{"docs/figures/flow.md", "docs/gen/figures/flow.svg"}},
		Check:      rawCheck("diagrams_generate", "docs"),
		State:      jobtypes.StateRunning,
		Registered: 1,
	}
}

// figuresWorkspace declares figures-generate as the producer of every figure, the row's
// among them, and flow-generate as the producer of the row's page alone. No other target
// the cases run declares an output among its write paths. The check writes only the row's
// figure.
func figuresWorkspace(t *testing.T) Dependencies {
	t.Helper()
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return([]types.FileEntry{
		{
			Path: "docs/gen/figures/flow.svg", Project: "docs", Role: "output",
			Claims: []types.FileClaim{{Project: "docs", Target: "figures-generate", Role: "output", Glob: "gen/figures/*.svg"}},
		},
		{
			Path: "docs/figures/flow.md", Project: "docs", Role: "output",
			Claims: []types.FileClaim{{Project: "docs", Target: "flow-generate", Role: "output", Glob: "figures/flow.md"}},
		},
	}, nil).Maybe()
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{}, nil).Maybe()
	docs := &types.Project{Path: "docs", MagusfileTargets: []string{"diagrams-generate", "figures-generate", "flow-generate"}, TargetOutputs: map[string][]types.OutputRef{
		"diagrams-generate": {{Glob: "gen/figures/flow.svg"}},
		"figures-generate":  {{Glob: "gen/figures/*.svg"}},
		"flow-generate":     {{Glob: "figures/flow.md"}},
	}}
	ws.EXPECT().Get("docs").Return(docs).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	ws.EXPECT().All().Return([]*types.Project{docs}).Maybe()
	return Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
}

// testCheckLease is a worker whose check is the root's composite test target.
func testCheckLease() jobtypes.Job {
	return jobtypes.Job{
		ID:         "guard/fix",
		Agent:      jobtypes.Instructed("fix a guard rule"),
		Paths:      jobtypes.Paths{Write: []string{"internal/guard/**"}},
		Check:      rawCheck("test", "."),
		State:      jobtypes.StateRunning,
		Registered: 1,
	}
}

// composingWorkspace is a root whose test target needs format and runs go's go-test and
// go-vet ops, and needs proofread-build in libs/conventions; go-build in the root declares
// ./magus. No target declares a write.
func composingWorkspace(t *testing.T) Dependencies {
	t.Helper()
	return composingWorkspaceBuilding(t, types.Target{Relinks: "./magus"})
}

// composingWorkspaceBuilding is composingWorkspace with go-build's policy.
func composingWorkspaceBuilding(t *testing.T, goBuild types.Target) Dependencies {
	t.Helper()
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{Projects: []types.TargetGraphProject{
		{Path: ".", Nodes: []types.TargetGraphNode{
			{Name: "test", Dependencies: []string{"format"},
				CrossDependencies: []types.CrossTargetRef{{Project: "libs/conventions", Target: "proofread-build"}},
				Spells:            []types.TargetSpellUse{{Spell: "go", Ops: []string{"go-test", "go-vet"}}}},
			{Name: "format", Spells: []types.TargetSpellUse{{Spell: "go", Ops: []string{"go-fmt"}}}},
			{Name: "lint", Spells: []types.TargetSpellUse{{Spell: "go", Ops: []string{"golangci-lint"}}}},
		}},
		{Path: "libs/conventions", Nodes: []types.TargetGraphNode{{Name: "proofread-build"}}},
	}}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	ws.EXPECT().Get(".").Return(&types.Project{Path: ".", MagusfileTargets: []string{"test", "format", "lint", "go-build"}}).Maybe()
	ws.EXPECT().Get("libs/conventions").Return(&types.Project{Path: "libs/conventions", MagusfileTargets: []string{"proofread-build"}}).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	ws.EXPECT().All().Return([]*types.Project{
		{Path: ".", MagusfileTargets: []string{"test", "format", "lint", "go-build"},
			TargetPolicies: map[string]types.Target{"go-build": goBuild}},
		{Path: "libs/conventions", MagusfileTargets: []string{"proofread-build"}},
	}).Maybe()
	return Dependencies{
		Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil },
		Spells:  spellCatalog,
	}
}

// TestWorkerCheckOnlyLetsASliceOfTheCheckRun pins the iteration a check exists to end in: a
// run of any target the check composes, through ctx.needs or a spell op, narrowed however
// its forwarded arguments narrow it, and a dependency install. A worker refused these ran
// `go test` raw instead. A target the check does not compose is still refused. Under
// default_charms [rw] each slice passes as well, since none declares a write and no op among
// them declares rw: refusing them refused every worker's `go::go-vet`. go-fmt declares rw.
func TestWorkerCheckOnlyLetsASliceOfTheCheckRun(t *testing.T) {
	row := testCheckLease()
	ctx, _ := fleetFixture(t, row)
	deps := composingWorkspace(t)
	rw := deps
	rw.DefaultCharms = []string{"rw"}

	install := ""
	for _, s := range spellCatalog() {
		for _, name := range s.Targets() {
			if op, _ := s.Op(name); op.Kind == spell.OpKindInstall && install == "" {
				install = fmt.Sprintf("%s::%s", s.Name(), name)
			}
		}
	}
	require.NotEmpty(t, install, "the built-in spells declare an install op")

	for _, tt := range []struct {
		name, command string
		deny          bool
	}{
		{"the check", "./magus run test .", false},
		{"a narrowed check", "./magus run test . -- -run TestLease", false},
		{"the op it runs, narrowed", "./magus run go-test . -- -run TestLease", false},
		{"the spell-qualified op", "./magus run go::go-test . -- -run 'Lease|Gate'", false},
		{"another op it runs", "./magus run go::go-vet .", false},
		{"a target it needs", "./magus run format .", false},
		{"a target it needs in another project", "./magus run proofread-build libs/conventions", false},
		{"the install target", "./magus run install .", false},
		{"the install target on every project", "./magus run install --all", false},
		{"a spell's install op", fmt.Sprintf("./magus run %s docs", install), false},
		{"an install that re-resolves", "./magus run install:update .", true},
		{"a target it does not compose", "./magus run lint .", true},
		{"an op it does not compose", "./magus run golangci-lint .", true},
		{"its op on another project", "./magus run go-test docs", true},
		{"affected of its op", "./magus affected go-test", true},
	} {
		reason := denyWorkerCheckOnly(ctx, deps, row.ID, tt.command)
		underRW := denyWorkerCheckOnly(ctx, rw, row.ID, tt.command)
		if !tt.deny {
			assert.Empty(t, reason, tt.name)
			assert.Empty(t, underRW, "%s, under default rw", tt.name)
			continue
		}
		require.NotEmpty(t, reason, tt.name)
		assert.Contains(t, reason.Say, "run test . --budget-wait 0`.", tt.name)
	}

	assert.Empty(t, denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run go-fmt ."), "an op a target it needs runs")
	assert.True(t, denyWorkerCheckOnly(ctx, rw, row.ID, "./magus run go-fmt .").refused(), "go-fmt honors rw, so default rw rewrites through it")
}

// TestWorkerCheckOnlyHoldsAnOpRewriteToItsForwardedFiles: go-fmt maps a forwarded file to
// itself in place of its sources walk. So a worker formats exactly its own files under rw.
// An arg the op would not map leaves the walk in place, and is refused as before. A mapped
// file past the write paths, or in a deny path, is refused by name.
func TestWorkerCheckOnlyHoldsAnOpRewriteToItsForwardedFiles(t *testing.T) {
	row := testCheckLease()
	row.Paths.Deny = []string{"internal/guard/gen/**"}
	ctx, root := fleetFixture(t, row)
	for _, f := range []string{"internal/guard/a.go", "internal/guard/b.go", "internal/guard/gen/c.go", "internal/guard/notes.md", "cmd/x.go"} {
		p := filepath.Join(root, filepath.FromSlash(f))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("package x\n"), 0o644))
	}
	deps := composingWorkspace(t)

	for _, tt := range []struct {
		name, command string
		outside       string // the file the refusal names; "" for a pass
	}{
		{"its own file", "./magus run go::go-fmt:rw . -- internal/guard/a.go", ""},
		{"its own files", "./magus run go-fmt:rw . -- internal/guard/a.go internal/guard/b.go", ""},
		{"a file past the write paths", "./magus run go::go-fmt:rw . -- internal/guard/a.go cmd/x.go", "cmd/x.go"},
		{"a file in a deny path", "./magus run go::go-fmt:rw . -- internal/guard/gen/c.go", "internal/guard/gen/c.go"},
	} {
		reason := denyWorkerCheckOnly(ctx, deps, row.ID, tt.command)
		if tt.outside == "" {
			assert.Empty(t, reason, tt.name)
			continue
		}
		require.True(t, reason.refused(), tt.name)
		assert.Contains(t, reason.Say, "rewrites", tt.name)
		assert.Contains(t, reason.Say, tt.outside, tt.name)
	}

	for _, tt := range []struct{ name, command string }{
		{"no file", "./magus run go::go-fmt:rw ."},
		{"a flag", "./magus run go::go-fmt:rw . -- -l"},
		{"a file beside a flag", "./magus run go::go-fmt:rw . -- -l internal/guard/a.go"},
		{"a directory", "./magus run go::go-fmt:rw . -- internal/guard"},
		{"a missing file", "./magus run go::go-fmt:rw . -- internal/guard/z.go"},
		{"a file the op takes no operand for", "./magus run go::go-fmt:rw . -- internal/guard/notes.md"},
		{"a file above the project", "./magus run go::go-fmt:rw . -- ../a.go"},
	} {
		reason := denyWorkerCheckOnly(ctx, deps, row.ID, tt.command)
		require.True(t, reason.refused(), tt.name)
		assert.Contains(t, reason.Say, "runs a spell op under the rw charm", tt.name)
	}
}

// A worker may always vet the projects holding its write paths, beside a check that composes
// no vet there: vetting compiles and writes nothing, so a worker whose check the machine
// cannot fit still learns whether its code builds.
func TestWorkerCheckOnlyLetsAWorkerVetItsOwnPaths(t *testing.T) {
	row := testCheckLease()
	row.Check = rawCheck("test", "libs/conventions")
	ctx, _ := fleetFixture(t, row)
	deps := composingWorkspace(t)
	rw := deps
	rw.DefaultCharms = []string{"rw"}

	for _, command := range []string{"./magus run go::go-vet .", "./magus run go-vet .", "./magus run go::go-vet . -- ./internal/guard/..."} {
		assert.Empty(t, denyWorkerCheckOnly(ctx, deps, row.ID, command), "%q", command)
		assert.Empty(t, denyWorkerCheckOnly(ctx, rw, row.ID, command), "%q under default rw", command)
	}
	for _, command := range []string{"./magus run go::go-vet docs", "./magus run go::go-vet", "./magus run go::go-test .", "./magus affected go::go-vet"} {
		assert.True(t, denyWorkerCheckOnly(ctx, deps, row.ID, command).refused(), "%q", command)
	}
}

// A worker never builds ./magus: the orchestrator builds one per base and places it. The
// refusal says so and names the placement, rather than a check the build has nothing to do
// with, so an integrating worker whose own changes reach the binary knows who builds it.
func TestWorkerCheckOnlyNamesThePlacementForTheBinary(t *testing.T) {
	row := testCheckLease()
	ctx, root := fleetFixture(t, row)
	servesPlacement(t, root)
	argv, ok := placementArgv(t.Context(), root, row.ID)
	require.True(t, ok)

	reason := denyWorkerCheckOnly(ctx, composingWorkspace(t), row.ID, "./magus run go-build .")
	require.NotEmpty(t, reason)
	assert.Equal(t, "magus workspace: `go-build` builds ./magus, the binary judging lease guard/fix's calls; "+workerBuildVerdict+".", reason.Say)
	assert.Contains(t, reason.Why, onePerBase)
	assert.Contains(t, reason.Why, strings.Join(argv, " "), "the rationale names the placement")
	assert.Contains(t, reason.Why, "at this branch's commit", "the binary is built at the commit carrying the unit's changes")

	other := denyWorkerCheckOnly(ctx, composingWorkspace(t), row.ID, "./magus run go-build docs")
	require.NotEmpty(t, other)
	assert.NotContains(t, other.Say, "builds ./magus", "only the target declaring ./magus, in its own project, builds it")
}

// TestWorkerRawTool pins the other half of the slice rule: a bound worker's raw tool that a
// spell op covers is refused with its check named, where raw-tool alone only advises. The
// refusal names the narrower run when the check composes the op.
func TestWorkerRawTool(t *testing.T) {
	row := testCheckLease()
	ctx, _ := fleetFixture(t, row)
	deps := composingWorkspace(t)

	// raw-tool denies the same line by default; the check is the remedy a bound worker can
	// run, so worker-check-only answers first, whatever raw-tool is set to.
	for _, deps := range []Dependencies{{Spells: spellCatalog}, advising(Dependencies{Spells: spellCatalog}, string(denyRuleRawTool))} {
		v := Judge(ctx, deps, Request{Input: bashCall(t, "s1", "a1", "go test ./internal/guard"), Host: "claude-code", Lease: row.ID})
		assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleWorkerCheckOnly)}, judgedAs(v),
			"Judge names the check: %s", v.Reason)
	}
	lowered := withSetting(string(denyRuleWorkerCheckOnly), builtin.Advise)
	lowered.Spells = spellCatalog
	v := Judge(ctx, lowered, Request{Input: bashCall(t, "s1", "a1", "go test ./internal/guard"), Host: "claude-code", Lease: row.ID})
	assert.Equal(t, string(denyRuleRawTool), judgedAs(v).Rule, "with worker-check-only lowered, raw-tool still refuses")

	reason := denyWorkerRawTool(ctx, deps, row.ID, "go test ./internal/guard")
	require.NotEmpty(t, reason)
	assert.Contains(t, reason.Say, "runs go::go-test outside magus; run lease guard/fix's check: `")
	assert.True(t, strings.HasSuffix(reason.Say, " run test . --budget-wait 0`."), reason.Say)
	assert.Contains(t, reason.Why, "run go::go-test .`", "the check composes go-test, so the narrower run is named")

	lint := denyWorkerRawTool(ctx, deps, row.ID, "golangci-lint run ./...")
	require.NotEmpty(t, lint)
	assert.Contains(t, lint.Why, "unresolved risks", "an op the check does not compose is named as a risk, not a slice")

	for name, command := range map[string]string{
		"a tool no spell covers": "jq . x.json",
		"a magus run":            "./magus run go-test . -- -run TestLease",
		"a help request":         "go help test",
		"the bootstrap":          ward.BootstrapCommand,
	} {
		assert.Empty(t, denyWorkerRawTool(ctx, deps, row.ID, command), name)
	}
	assert.Empty(t, denyWorkerRawTool(ctx, deps, "", "go test ./..."), "an unbound caller keeps raw-tool's advice")
	integratorCtx, integrator := integratorFixture(t, row, "root/integrate "+row.ID)
	integrator.Spells = deps.Spells
	assert.Empty(t, denyWorkerRawTool(integratorCtx, integrator, row.ID, "go test ./..."), "the checkout's integrator keeps raw-tool's advice")
}

// TestWorkerCheckOnly pins what a bound worker may run and what the refusal hands back: the
// check verbatim, the orchestrator as the one who runs the rest, and the check's command as
// the next.
func TestWorkerCheckOnly(t *testing.T) {
	row := figuresLease()
	ctx, _ := fleetFixture(t, row)
	deps := figuresWorkspace(t)

	for _, tt := range []struct {
		name, command string
		deny          bool
	}{
		{"the check", "./magus run diagrams_generate docs", false},
		{"the check with a charm and forwarded args", "./magus run diagrams-generate:rw docs --server-enabled=false -- --verbose", false},
		{"the check with a flag value before its project", "magus run diagrams-generate --timeout 5m docs", false},
		{"a target declaring an output in the write paths", "./magus run figures-generate docs", false},
		{"that target rewriting only the write paths", "./magus run flow-generate:rw docs", false},
		{"a run that only reports", "./magus run lint docs --dry-run", false},
		{"a shard plan", "./magus affected ci --plan", false},
		{"a read", "./magus describe file docs/figures/flow.md", false},
		{"iteration in Buzz", "./magus buzz -t scratch.buzz", false},
		{"the job verbs", "./magus job exit figures/flow --stdin", false},
		{"lint", "./magus run lint docs", true},
		{"lint behind a wrapper", "mise exec -- ./magus run lint docs", true},
		{"the check's target on another project", "./magus run diagrams-generate .", true},
		{"a generator whose outputs are elsewhere", "./magus run generate:rw docs", true},
		{"affected", "./magus affected test", true},
		{"affected of the check's own target", "./magus affected diagrams-generate", true},
		{"a pipe whose second stage is not the check", "./magus run diagrams-generate docs | ./magus run lint docs", true},
		{"the binary rebuild, which the orchestrator owns", "./magus run go-build .", true},
	} {
		reason := denyWorkerCheckOnly(ctx, deps, row.ID, tt.command)
		if !tt.deny {
			assert.Empty(t, reason, tt.name)
			continue
		}
		require.NotEmpty(t, reason, tt.name)
		assert.NotContains(t, reason.Say, "\n", "%s: the verdict is one line", tt.name)
		assert.Contains(t, reason.Say, "run diagrams_generate docs --budget-wait 0`.", "%s: the verdict ends in the check's command", tt.name)
		assert.Contains(t, reason.Why, "The checkout's integrator, the subagent spawned `<parent>/integrate <job>` for a row taken in that checkout, runs every other target serially", tt.name)
	}

	assert.NotEmpty(t, denyLeaseScopedGate(ctx, deps, row.ID, "./magus run lint docs"), "the role-scoped entry reaches this rule")
	assert.Contains(t, denyLeaseScopedGate(ctx, deps, row.ID, "./magus affected ci").Why, "gates once", "the gate keeps its own refusal")
}

// TestWorkerCheckOnlyHoldsARewriteToTheWritePaths pins the run a worker may make that
// rewrites files past its lease: a leased `dprint:rw`, a slice of a `format` check,
// rewrote console/README.md. Under the rw charm a run passes only when every glob its
// target declares writing, and every glob the steps its chain reaches in the same project
// declare modifying, lies inside the write paths, so the formatter declares what it
// rewrites. A needed step's outputs and another project's steps are not counted:
// `format:rw` passes past markdown-build's binary and libs/md's format, as `go-test .`
// passes past libs/proofread's proofread-build and format. A target declaring no write
// passes, since nothing says what it touches. The refusal names the globs and the run
// without the charm.
func TestWorkerCheckOnlyHoldsARewriteToTheWritePaths(t *testing.T) {
	ws := formatChainWorkspace(t)
	opens := 0
	deps := Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
		opens++
		return ws, nil
	}}

	lease := func(writePaths ...string) jobtypes.Job {
		return jobtypes.Job{
			ID: "docs/jobs", Agent: jobtypes.Instructed("document jobs"), Paths: jobtypes.Paths{Write: writePaths},
			Check: rawCheck("format", "."), State: jobtypes.StateRunning, Registered: 1,
		}
	}
	for _, tt := range []struct {
		name, command string
		writePaths    []string
		outside       string // a glob the refusal names; "" for a pass
	}{
		{"the check rewriting past one page", "./magus run format:rw .", []string{"docs/guides/jobs.md"}, "`docs/**/*.md`"},
		{"a step its chain reaches", "./magus run markdown-format:rw .", []string{"docs/guides/jobs.md"}, "`docs/**/*.md`"},
		{"a build step run alone", "./magus run markdown-build:rw .", []string{"docs/**"}, "`gen/mdtool`"},
		{"a pattern one segment deep", "./magus run format:rw .", []string{"docs/*"}, "`docs/**/*.md`"},
		{"a pattern under the tree", "./magus run format:rw .", []string{"docs/guides/**"}, "`docs/**/*.md`"},
		{"the tree the glob writes", "./magus run format:rw .", []string{"docs/**"}, ""},
		{"the directory the glob writes", "./magus run format:rw .", []string{"docs"}, ""},
		{"the same glob", "./magus run format:rw .", []string{"docs/**/*.md"}, ""},
		{"the check read-only", "./magus run format .", []string{"docs/guides/jobs.md"}, ""},
		{"the op read-only", "./magus run dprint .", []string{"docs/guides/jobs.md"}, ""},
	} {
		row := lease(tt.writePaths...)
		ctx, _ := fleetFixture(t, row)
		opens = 0
		reason := denyWorkerCheckOnly(ctx, deps, row.ID, tt.command)
		if strings.Contains(tt.command, ":rw") {
			assert.Equal(t, 1, opens, "%s: one judgment opens the workspace once", tt.name)
		} else {
			assert.LessOrEqual(t, opens, 1, "%s: one judgment opens the workspace at most once", tt.name)
		}
		if tt.outside == "" {
			assert.Empty(t, reason, tt.name)
			continue
		}
		require.NotEmpty(t, reason, tt.name)
		assert.Contains(t, reason.Say, "outside lease docs/jobs's write paths; run `", tt.name)
		_, next, _ := strings.Cut(reason.Say, "; run `")
		assert.True(t, strings.HasSuffix(next, " .`."), "%s: the next run drops the charm: %s", tt.name, next)
		assert.NotContains(t, next, ":rw", "%s: the next run drops the charm", tt.name)
		assert.NotContains(t, next, "--no-default-charms", "%s: no default charm puts rw back", tt.name)
		assert.Contains(t, reason.Why, tt.outside, tt.name)
	}

	everywhere := lease("docs/guides/jobs.md")
	everywhere.Check = rawCheck("format", "/")
	ctx, _ := fleetFixture(t, everywhere)
	reason := denyWorkerCheckOnly(ctx, deps, everywhere.ID, "./magus run format:rw --all")
	require.NotEmpty(t, reason, "a run over every project reads every project's declarations")
	assert.Contains(t, reason.Why, "`docs/**/*.md`")
	assert.Contains(t, reason.Say, " run format /`.")
}

// TestWorkerCheckOnlyRefusesAnOpRewrite: a leased `markdown::dprint:rw .`, an op the
// format check composes, once passed because an op declares no writes, and its rewrites
// surfaced only as MGS3001. A spell op run on its own under the
// rw charm, named or carried by default_charms, is refused, naming the magusfile target
// that calls it, whose declarations are judged as before. A read-only run passes, and an
// op nothing calls is sent to the run without the charm. A brief teaching it is refused
// the same way.
func TestWorkerCheckOnlyRefusesAnOpRewrite(t *testing.T) {
	ws := formatChainWorkspace(t)
	inspect := func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }
	row := jobtypes.Job{
		ID: "docs/jobs", Agent: jobtypes.Instructed("document jobs"), Paths: jobtypes.Paths{Write: []string{"docs/**"}},
		Check: rawCheck("format", "."), State: jobtypes.StateRunning, Registered: 1,
	}
	for _, tt := range []struct {
		name, command string
		defaults      []string
		next          string // the run the refusal names; "" for a pass
	}{
		{"the op under its charm", "./magus run dprint:rw .", nil, "format:rw ."},
		{"the spell-qualified op", "./magus run markdown::dprint:rw .", nil, "format:rw ."},
		{"the op with its own arguments", "./magus run dprint:rw . -- --verbose", nil, "format:rw ."},
		{"the op under default rw", "./magus run dprint .", []string{"rw"}, "format ."},
		{"the op read-only", "./magus run dprint .", nil, ""},
		{"the op with the defaults off", "./magus run dprint . --no-default-charms", []string{"rw"}, ""},
		{"the target calling it", "./magus run format:rw .", nil, ""},
		{"the target calling it under default rw", "./magus run format .", []string{"rw"}, ""},
	} {
		ctx, _ := fleetFixture(t, row)
		reason := denyWorkerCheckOnly(ctx, Dependencies{Inspect: inspect, DefaultCharms: tt.defaults}, row.ID, tt.command)
		if tt.next == "" {
			assert.Empty(t, reason, tt.name)
			continue
		}
		require.True(t, reason.refused(), tt.name)
		assert.Contains(t, reason.Say, "runs a spell op under the rw charm", tt.name)
		assert.True(t, strings.HasSuffix(reason.Say, fmt.Sprintf(" run %s`.", tt.next)), "%s: %s", tt.name, reason.Say)
		assert.Contains(t, reason.Why, "`format` calls it", tt.name)
		assert.Contains(t, reason.Why, "MGS3001", tt.name)
	}

	narrow := row
	narrow.Paths.Write = []string{"docs/guides/jobs.md"}
	ctx, _ := fleetFixture(t, narrow)
	reason := denyWorkerCheckOnly(ctx, Dependencies{Inspect: inspect}, narrow.ID, "./magus run format:rw .")
	assert.Contains(t, reason.Say, "rewrites `docs/**/*.md` outside lease docs/jobs's write paths", "the target calling the op is judged by its declarations")

	uncalled := row
	uncalled.Check = rawCheck("markdown-lint", ".")
	ctx, root := fleetFixture(t, uncalled)
	deps := Dependencies{Inspect: inspect}
	reason = denyWorkerCheckOnly(ctx, deps, uncalled.ID, "./magus run markdown-lint:rw .")
	require.True(t, reason.refused(), "an op the check names is held the same way")
	assert.True(t, strings.HasSuffix(reason.Say, " run markdown-lint .`."), reason.Say)
	assert.Contains(t, reason.Why, "No magusfile target calls it")

	judge := newRowJudge(ctx, deps, row, location{workspace: root, dir: root}, lazyWorkspace(ctx, deps, root))
	off, v, found := briefOffCheck(briefRuns("Format with `./magus run dprint:rw .`."), judge)
	require.True(t, found, "the brief is refused as its worker's run is")
	assert.Contains(t, briefOffCheckDeny(row, off, v), "a spell op under the rw charm")
	assert.Contains(t, briefOffCheckWhy(row, v, nil), "Teach `magus run format:rw .` instead.")
}

// formatChainWorkspace is a root project whose format check needs markdown-format and
// markdown-build, then libs/md's format, and calls the dprint op.
func formatChainWorkspace(t *testing.T) *typestest.MockWorkspaceRepository {
	t.Helper()
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{Projects: []types.TargetGraphProject{
		{Path: ".", Nodes: []types.TargetGraphNode{
			{Name: "format", Dependencies: []string{"markdown-format", "markdown-build"}, Spells: []types.TargetSpellUse{{Spell: "dprint", Ops: []string{"dprint"}}}},
			{Name: "markdown-format"},
			{Name: "markdown-build"},
		}},
	}}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	root := &types.Project{
		Path:             ".",
		MagusfileTargets: []string{"format", "markdown-format", "markdown-build"},
		TargetChains: map[string][]types.ChainStep{
			"format": append(types.Needs("markdown-format", "markdown-build"), types.ChainStep{Project: "libs/md", Target: "format"}),
		},
		TargetOutputs: map[string][]types.OutputRef{"markdown-build": {{Glob: "gen/mdtool"}}},
		TargetUpdates: map[string][]types.UpdateRef{"markdown-format": {{Glob: "docs/**/*.md"}}},
	}
	ws.EXPECT().Get(".").Return(root).Maybe()
	ws.EXPECT().Get("libs/md").Return(&types.Project{Path: "libs/md", MagusfileTargets: []string{"format"}, TargetUpdates: map[string][]types.UpdateRef{"format": {{Glob: "**/*.go"}}}}).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	ws.EXPECT().All().Return([]*types.Project{root}).Maybe()
	return ws
}

// TestRowJudgeHoldersSkipAnExitedRow: an exited row filed its result and holds nothing, so
// it never blocks a run regenerating an output in its paths; a running row still does.
func TestRowJudgeHoldersSkipAnExitedRow(t *testing.T) {
	me := jobtypes.Job{ID: "me", Agent: jobtypes.Instructed("c"), Paths: jobtypes.Paths{Write: []string{"docs/a.md"}}, State: jobtypes.StateRunning, Registered: 1, Created: 2}
	exited := jobtypes.Job{ID: "exited", Agent: jobtypes.Instructed("c"), Paths: jobtypes.Paths{Write: []string{"coverage/**"}}, State: jobtypes.StateExited, Registered: 1, Created: 1}
	running := jobtypes.Job{ID: "running", Agent: jobtypes.Instructed("c"), Paths: jobtypes.Paths{Write: []string{"gen/**"}}, State: jobtypes.StateRunning, Registered: 1, Created: 1}
	ctx, root := fleetFixture(t, me, exited, running)
	deps := Dependencies{}
	judge := newRowJudge(ctx, deps, me, location{workspace: root, dir: root}, lazyWorkspace(ctx, deps, root))
	var ids []string
	for _, r := range judge.others() {
		ids = append(ids, r.ID)
	}
	assert.Equal(t, []string{"running"}, ids)
}

// TestHeldDenialKnocksOnTheHoldersTreeRoot: `magus job reap` is refused a caller outside
// the holder's tree. A held output names that tree's root and files one attention row for
// it. A holder below the caller is one it reaps, and nothing is filed.
func TestHeldDenialKnocksOnTheHoldersTreeRoot(t *testing.T) {
	orch := jobtypes.Job{ID: "orch", Agent: jobtypes.Instructed("plan"), ReadOnly: true, State: jobtypes.StateRunning, Registered: 1}
	holder := jobtypes.Job{ID: "mover", Parent: "orch", Agent: jobtypes.Instructed("c"), Paths: jobtypes.Paths{Write: []string{"coverage/**"}}, State: jobtypes.StateRunning, Registered: 1}
	me := jobtypes.Job{ID: "worker", Agent: jobtypes.Instructed("c"), Paths: jobtypes.Paths{Write: []string{"docs/a.md"}}, State: jobtypes.StateRunning, Registered: 1}
	child := jobtypes.Job{ID: "child", Parent: "worker", Agent: jobtypes.Instructed("c"), Paths: jobtypes.Paths{Write: []string{"gen/**"}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, root := fleetFixture(t, orch, holder, me, child)
	deps := Dependencies{}
	v := runVerdict{run: targetRun{verb: "run", target: "buzz-test"}, held: "coverage/buzz/x.lcov", holder: holder}

	d := heldDenial(v, me, knockHolder(ctx, deps, me, holder, v.held))
	assert.Contains(t, d.Say, "magus filed an attention row for orch, the root of lease mover's job tree")
	assert.NotContains(t, d.Say, "job reap")
	queue := heldAttention(t, root)
	require.Len(t, queue, 1)
	assert.Equal(t, "orch", queue[0].Lease)
	assert.Contains(t, queue[0].Message, "coverage/buzz/x.lcov")

	v.holder = child
	d = heldDenial(v, me, knockHolder(ctx, deps, me, child, v.held))
	assert.Contains(t, d.Say, hint.JobReap.With("child"))
	assert.Len(t, heldAttention(t, root), 1)
}

// TestWorkerCheckOnlyJudgesTheDefaultCharms: default_charms [rw] make a plain `magus run`
// write as surely as `:rw` on the target, so the run is held to the write paths unless it
// passes --no-default-charms.
func TestWorkerCheckOnlyJudgesTheDefaultCharms(t *testing.T) {
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	ws.EXPECT().Get("docs").Return(&types.Project{
		Path:             "docs",
		MagusfileTargets: []string{"dprint"},
		TargetUpdates:    map[string][]types.UpdateRef{"dprint": {{Glob: "**/*.md"}}},
	}).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	inspect := func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }
	row := jobtypes.Job{
		ID: "docs/jobs", Agent: jobtypes.Instructed("document jobs"), Paths: jobtypes.Paths{Write: []string{"docs/guides/jobs.md"}},
		Check: rawCheck("dprint", "docs"), State: jobtypes.StateRunning, Registered: 1,
	}
	for _, tt := range []struct {
		name, command string
		defaults      []string
		refused       bool
	}{
		{"a plain run under default rw", "./magus run dprint docs", []string{"rw"}, true},
		{"the charm named", "./magus run dprint:rw docs", nil, true},
		{"the defaults turned off", "./magus run dprint docs --no-default-charms", []string{"rw"}, false},
		{"defaults without rw", "./magus run dprint docs", []string{"verbose"}, false},
		{"no defaults", "./magus run dprint docs", nil, false},
	} {
		ctx, _ := fleetFixture(t, row)
		reason := denyWorkerCheckOnly(ctx, Dependencies{Inspect: inspect, DefaultCharms: tt.defaults}, row.ID, tt.command)
		if !tt.refused {
			assert.Empty(t, reason, tt.name)
			continue
		}
		require.NotEmpty(t, reason, tt.name)
		assert.Contains(t, reason.Why, "`docs/**/*.md`", tt.name)
		next := " run dprint docs`."
		if defaultsRewrite(tt.defaults) {
			next = " run dprint docs --no-default-charms`."
		}
		assert.Contains(t, reason.Say, next, "%s: --no-default-charms only when the defaults carry rw", tt.name)
	}
}

// UpdateTargetLeaseSuite pins a leased worker's run of a target declaring updates, as a
// formatter does. It is held to the write paths. Its refusal offers a narrowed run only
// when every op the target calls takes forwarded files through path_scope.
type UpdateTargetLeaseSuite struct {
	suite.Suite
}

func TestUpdateTargetLeaseSuite(t *testing.T) { suite.Run(t, new(UpdateTargetLeaseSuite)) }

// updateLease is the row a case judges a run of docs' format target against.
type updateLease struct {
	// scoped gives markdown::fmt, the op format calls, a path_scope over Markdown files.
	scoped bool
	// checked makes format the row's check, so only the write paths hold it.
	checked bool
	// locked adds a Markdown file under a directory nothing may read.
	locked bool
}

// refuse judges command against l, from a docs project whose format target forwards
// its args to markdown::fmt.
func (s *UpdateTargetLeaseSuite) refuse(l updateLease, command string) denial {
	check := rawCheck("go-test", ".")
	if l.checked {
		check = rawCheck("format", "docs")
	}
	row := jobtypes.Job{
		ID: "docs/jobs", Agent: jobtypes.Instructed("document jobs"),
		Paths: jobtypes.Paths{Write: []string{"docs/guides/jobs.md", "docs/guides/index.md"}},
		Check: check, State: jobtypes.StateRunning, Registered: 1,
	}
	ctx, root := fleetFixture(s.T(), row)
	files := []string{"docs/guides/jobs.md", "docs/guides/index.md", "docs/guides/other.md"}
	if l.locked {
		files = append(files, "docs/guides/locked/a.md")
	}
	for _, f := range files {
		s.Require().NoError(os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755))
		s.Require().NoError(os.WriteFile(filepath.Join(root, f), []byte("# x\n"), 0o644))
	}
	if l.locked {
		locked := filepath.Join(root, "docs/guides/locked")
		s.Require().NoError(os.Chmod(locked, 0o000))
		// The temp dir's removal needs to read it again.
		t := s.T()
		t.Cleanup(func() { assert.NoError(t, os.Chmod(locked, 0o755)) })
	}
	var op spell.Command
	if l.scoped {
		op = spell.Command{PathScope: []string{"{file}"}, PathScopeFiles: []string{"**/*.md"}}
	}
	markdown := spell.New("markdown", spell.WithTargets("fmt"), spell.Options{Operations: map[string]spell.Op{"fmt": {Command: op}}})
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return([]types.FileEntry{{
		Path:   "docs/guides/jobs.md",
		Claims: []types.FileClaim{{Role: "update", Project: "docs", Target: "format"}},
	}}, nil).Maybe()
	ws.EXPECT().Get("docs").Return(&types.Project{
		Path:              "docs",
		MagusfileTargets:  []string{"format"},
		TargetUpdates:     map[string][]types.UpdateRef{"format": {{Glob: "**/*.md"}}},
		TargetSpellOps:    map[string][]types.TargetSpellUse{"format": {{Spell: "markdown", Ops: []string{"fmt"}}}},
		ForwardingTargets: []string{"format"},
		ResolvedSpells:    []*spell.Spell{markdown},
	}).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	ws.EXPECT().All().Return(nil).Maybe()
	inspect := func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }
	return denyWorkerCheckOnly(ctx, Dependencies{Inspect: inspect}, row.ID, command)
}

func (s *UpdateTargetLeaseSuite) TestARunOverItsOwnFilePasses() {
	s.Empty(s.refuse(updateLease{scoped: true}, "./magus run format:rw docs -- guides/jobs.md"))
}

func (s *UpdateTargetLeaseSuite) TestTheCheckHandedItsOwnFilePasses() {
	s.Empty(s.refuse(updateLease{scoped: true, checked: true}, "./magus run format:rw docs -- guides/jobs.md"))
}

func (s *UpdateTargetLeaseSuite) TestTheCheckHandedAnotherFileIsHeldToThatFile() {
	got := s.refuse(updateLease{scoped: true, checked: true}, "./magus run format:rw docs -- guides/other.md")
	s.Require().True(got.refused())
	s.Contains(got.Why, "`docs/guides/other.md`")
	s.NotContains(got.Why, "**/*.md", "a glob it was not handed is not what it writes")
}

func (s *UpdateTargetLeaseSuite) TestTheCheckWithoutPathScopeIsHeldToItsGlobs() {
	got := s.refuse(updateLease{checked: true}, "./magus run format:rw docs -- guides/jobs.md")
	s.Require().True(got.refused(), "the op keeps its sources walk, so the forwarded file formats nothing")
	s.Contains(got.Say, "`docs/**/*.md`")
	s.Contains(got.Why, "`markdown::fmt` declares no path_scope")
}

func (s *UpdateTargetLeaseSuite) TestAnUpdateTargetWithoutPathScopeIsNoFormatter() {
	got := s.refuse(updateLease{}, "./magus run format:rw docs -- guides/jobs.md")
	s.Require().True(got.refused(), "only a formatter's update lets a row run a target other than its check")
	s.Contains(got.Say, "is not lease docs/jobs's check")
}

func (s *UpdateTargetLeaseSuite) TestAnUnreadableFileIsRefusedUnchecked() {
	if os.Geteuid() == 0 {
		s.T().Skip("root reads a directory of mode 000")
	}
	got := s.refuse(updateLease{scoped: true, locked: true}, "./magus run format:rw docs -- guides/locked/a.md")
	s.Require().True(got.refused())
	s.Contains(got.Say, "could not be judged")
	s.Contains(got.Say, "permission denied")
	s.Contains(got.Why, "a file it cannot read")
}

func (s *UpdateTargetLeaseSuite) TestTheWholeTreeIsNarrowedToTheWritePaths() {
	got := s.refuse(updateLease{scoped: true}, "./magus run format:rw docs")
	s.Require().True(got.refused(), "the whole tree is past the write paths")
	s.Contains(got.Say, "`docs/**/*.md`")
	s.Contains(got.Say, " run format:rw docs -- guides/jobs.md guides/index.md`.")
	s.Contains(got.Why, "rewrites only files they cover")
}

func (s *UpdateTargetLeaseSuite) TestAForwardedFileIsNarrowedNeverReplaced() {
	got := s.refuse(updateLease{scoped: true}, "./magus run format:rw docs -- guides/jobs.md guides/other.md")
	s.Require().True(got.refused())
	s.Contains(got.Say, "`docs/guides/other.md`")
	s.Contains(got.Say, " run format:rw docs -- guides/jobs.md`.", "index.md is a write path the worker did not name")
}

func (s *UpdateTargetLeaseSuite) TestOnlyForwardedFilesPastTheWritePathsOfferTheReadOnlyRun() {
	got := s.refuse(updateLease{scoped: true}, "./magus run format:rw docs -- guides/other.md")
	s.Require().True(got.refused())
	s.Contains(got.Say, " run format docs -- guides/other.md`.")
	s.Contains(got.Why, "no narrower run is offered: `format` rewrites no file of the write paths")
}

func (s *UpdateTargetLeaseSuite) TestTheCheckWithoutPathScopeIsOfferedNoNarrowedRun() {
	got := s.refuse(updateLease{checked: true}, "./magus run format:rw docs")
	s.Require().True(got.refused())
	s.Contains(got.Say, " run format docs`.", "a forwarded file would change nothing")
	s.Contains(got.Why, "`markdown::fmt` declares no path_scope")
}

func (s *UpdateTargetLeaseSuite) TestAForwardedFlagOffersTheReadOnlyRun() {
	got := s.refuse(updateLease{scoped: true}, "./magus run format:rw docs -- --check")
	s.Require().True(got.refused())
	s.Contains(got.Say, " run format docs -- --check`.")
	s.Contains(got.Why, "forwarded `--check` names no file inside project docs")
}

// TestWorkerCheckOnlyRefusesAnUncheckedRewrite: with a workspace that does not load, nothing
// says what a run under the rw charm writes. The run is refused, naming the load error and
// the run without the charm, which passes; a brief teaching it is refused the same way.
func TestWorkerCheckOnlyRefusesAnUncheckedRewrite(t *testing.T) {
	row := figuresLease()
	ctx, root := fleetFixture(t, row)
	deps := Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
		return nil, fmt.Errorf("magusfile: line 3: unexpected token")
	}}

	reason := denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run figures-generate:rw docs")
	require.True(t, reason.refused(), "a rewrite the guard cannot check is refused")
	assert.Contains(t, reason.Say, "the workspace did not load: magusfile: line 3: unexpected token; run `", "the Say line names the cause")
	assert.Contains(t, reason.Say, " run figures-generate docs`.")
	assert.Contains(t, reason.Why, "unexpected token")
	assert.Empty(t, denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run figures-generate docs"), "without the charm nothing is written")

	defaults := deps
	defaults.DefaultCharms = []string{"rw"}
	reason = denyWorkerCheckOnly(ctx, defaults, row.ID, "./magus run diagrams_generate docs")
	require.True(t, reason.refused(), "default_charms [rw] rewrite the check too")
	assert.Contains(t, reason.Say, " docs --no-default-charms`.")
	assert.Empty(t, denyWorkerCheckOnly(ctx, defaults, row.ID, "./magus run diagrams_generate docs --no-default-charms"))

	judge := newRowJudge(ctx, deps, row, location{workspace: root, dir: root}, lazyWorkspace(ctx, deps, root))
	off, v, found := briefOffCheck(briefRuns("Regenerate with `./magus run figures-generate:rw docs`."), judge)
	require.True(t, found, "the brief is refused as its worker's run is")
	assert.Contains(t, briefOffCheckDeny(row, off, v), "the workspace did not load")
	assert.Contains(t, briefOffCheckWhy(row, v, nil), "unexpected token")
}

// TestWorkerCheckOnlyNamesASlowOpen: a workspace open that outlasts its budget is refused
// as slow, not as a magusfile that did not load (gap 213).
func TestWorkerCheckOnlyNamesASlowOpen(t *testing.T) {
	row := figuresLease()
	ctx, _ := fleetFixture(t, row)
	deps := Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
		return nil, fmt.Errorf("inspect docs: %w", context.DeadlineExceeded)
	}}

	reason := denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run diagrams-generate:rw docs")
	require.True(t, reason.refused())
	assert.Contains(t, reason.Say, "opening the workspace outlasted the guard's budget; run `")
	assert.NotContains(t, reason.Say, "did not load")
}

// TestWorkerCheckOnlyJudgesTheCwdProject:`magus run` with no project runs the project
// holding the caller's directory, so the rule judges that project, not the root.
func TestWorkerCheckOnlyJudgesTheCwdProject(t *testing.T) {
	row := jobtypes.Job{
		ID: "docs/jobs", Agent: jobtypes.Instructed("document jobs"), Paths: jobtypes.Paths{Write: []string{"docs/guides/jobs.md"}},
		Check: rawCheck("format", "docs"), State: jobtypes.StateRunning, Registered: 1,
	}
	ctx, root := fleetFixture(t, row)
	at := hookLocation(ctx, Dependencies{})
	at.dir = filepath.Join(root, "docs")
	ctx = context.WithValue(ctx, locationKey{}, at)

	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{Projects: []types.TargetGraphProject{
		{Path: "docs", Nodes: []types.TargetGraphNode{{Name: "format", Spells: []types.TargetSpellUse{{Spell: "dprint", Ops: []string{"dprint"}}}}}},
	}}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	docs := &types.Project{Path: "docs", MagusfileTargets: []string{"format"}, TargetUpdates: map[string][]types.UpdateRef{"format": {{Glob: "**/*.md"}}}}
	ws.EXPECT().Where(at.dir).Return(docs, true).Maybe()
	ws.EXPECT().Get("docs").Return(docs).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	deps := Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}

	assert.Empty(t, denyWorkerCheckOnly(ctx, deps, row.ID, "../magus run format"), "the check, run from its project")
	reason := denyWorkerCheckOnly(ctx, deps, row.ID, "../magus run format:rw")
	require.True(t, reason.refused())
	assert.Contains(t, reason.Say, "rewrites `docs/**/*.md` outside lease docs/jobs's write paths")
	assert.Contains(t, reason.Why, "`docs/**/*.md`")

	op := denyWorkerCheckOnly(ctx, deps, row.ID, "../magus run dprint:rw")
	require.True(t, op.refused())
	assert.Contains(t, op.Say, " run format:rw`.", "docs' format calls the op")
}

// TestReadOnlyKeepsWhatTheRunAsked: the run offered in place of a rewrite drops only the rw
// charm. It keeps other charms and forwarded arguments, and turns default charms off only
// when they would put rw back.
func TestReadOnlyKeepsWhatTheRunAsked(t *testing.T) {
	for _, tt := range []struct {
		command  string
		defaults []string
		want     string
	}{
		{"./magus run dprint:rw docs -- --check", []string{"verbose"}, " run dprint docs -- --check"},
		{"./magus run dprint:rw,verbose docs", nil, " run dprint:verbose docs"},
		{"./magus run dprint docs", []string{"rw"}, " run dprint docs --no-default-charms"},
		{"./magus run go::go-fmt:rw .", nil, " run go::go-fmt ."},
	} {
		cmds, ok := ParseCommands(tt.command)
		require.True(t, ok, tt.command)
		r, ok := parseTargetRun(cmds[0])
		require.True(t, ok, tt.command)
		got := r.readOnly(tt.defaults)
		assert.True(t, strings.HasSuffix(got, tt.want), "%s: %s", tt.command, got)
	}
}

// TestLeaseCoversGlob pins how a glob a target writes is held to the write paths: a
// declaration matching its text covers a single-segment wildcard, and only a whole tree, or
// a `<dir>/**/<tail>` holding the glob's prefix and ending it, covers `**`.
func TestLeaseCoversGlob(t *testing.T) {
	for _, tt := range []struct {
		writePaths []string
		glob       string
		covered    bool
	}{
		{[]string{"docs/gen/figures/flow.svg"}, "docs/gen/figures/flow.svg", true},
		{[]string{"docs/gen/figures/flow.svg"}, "docs/gen/figures/*.svg", false},
		{[]string{"docs/gen/figures/*"}, "docs/gen/figures/*.svg", true},
		{[]string{"docs/gen/figures/*.png"}, "docs/gen/figures/*.svg", false},
		{[]string{"docs/gen"}, "docs/gen/figures/*.svg", true},
		{[]string{"docs/*"}, "docs/**", false},
		{[]string{"docs/**"}, "docs/**", true},
		{[]string{"docs"}, "docs/**/*.md", true},
		{[]string{"**"}, "console/**/*.md", true},
		{[]string{"docs/**"}, "**/*.md", false},
		{[]string{"docs/**/*.md"}, "docs/guides/**/*.md", true},
		{[]string{"docs/**/*.md"}, "docs/**/*.md", true},
		{[]string{"docs/**/*.md"}, "docs/guides/**/*.svg", false},
		{[]string{"docs/**/*.md"}, "console/**/*.md", false},
		{[]string{"docs/**/*.md"}, "docs/guides/**", false},
		{[]string{"docs/**/gen/*.go"}, "docs/api/**/gen/*.go", true},
	} {
		assert.Equal(t, tt.covered, leaseCoversGlob(tt.writePaths, tt.glob), "%v covering %s", tt.writePaths, tt.glob)
	}
}

// TestWorkerRunWithoutZeroBudgetWaitIsDenied: a worker never queues for the
// budget, which waits 30m by default.
func TestWorkerRunWithoutZeroBudgetWaitIsDenied(t *testing.T) {
	deps := figuresWorkspace(t)
	ctx, _ := fleetFixture(t, figuresLease())
	const lease = "figures/flow"

	d := denyWorkerBudgetWait(ctx, deps, lease, "./magus run diagrams_generate docs")
	require.True(t, d.refused())
	assert.Contains(t, d.Say, "run diagrams_generate docs --budget-wait 0`")
	assert.Empty(t, denyWorkerBudgetWait(ctx, deps, lease, "./magus run diagrams_generate docs --budget-wait 0"))
	assert.Empty(t, denyWorkerBudgetWait(ctx, deps, lease, "./magus run diagrams_generate docs --budget-wait=0s"))
	assert.True(t, denyWorkerBudgetWait(ctx, deps, lease, "./magus run diagrams_generate docs --budget-wait 30m").refused())
	assert.Empty(t, denyWorkerBudgetWait(ctx, deps, "", "./magus run lint docs"), "an unbound caller waits as it likes")

	judged := Judge(ctx, deps, Request{Input: "./magus run diagrams_generate docs", Lease: lease})
	assert.Equal(t, verdictWithRule("deny", string(denyRuleLeaseGate)), unworded(judged), "Judge asks it")
}

// TestWorkerCheckOnlyStaysQuiet covers every caller with nothing to hold a run to.
func TestWorkerCheckOnlyStaysQuiet(t *testing.T) {
	deps := figuresWorkspace(t)
	ctx, _ := fleetFixture(t, figuresLease())

	t.Run("an unbound caller", func(t *testing.T) {
		assert.Empty(t, denyWorkerCheckOnly(ctx, deps, "", "./magus run lint docs"))
	})
	t.Run("a lease with no row", func(t *testing.T) {
		assert.Empty(t, denyWorkerCheckOnly(ctx, deps, "figures/absent", "./magus run lint docs"))
	})
	for name, change := range map[string]func(*jobtypes.Job){
		"a terminal row":           func(j *jobtypes.Job) { j.State = jobtypes.StatePass },
		"a row declaring no check": func(j *jobtypes.Job) { j.Check = jobtypes.Check{} },
	} {
		t.Run(name, func(t *testing.T) {
			row := figuresLease()
			change(&row)
			ctx, _ := fleetFixture(t, row)
			assert.Empty(t, denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run lint docs"))
		})
	}
	t.Run("a workspace that cannot load falls back to the producer spelling", func(t *testing.T) {
		row := figuresLease()
		assert.Contains(t, denyWorkerCheckOnly(ctx, Dependencies{}, row.ID, "./magus run generate:rw docs").Say, "the guard was handed no way to open the workspace",
			"a rewrite is never let through unchecked")
		assert.Empty(t, denyWorkerCheckOnly(ctx, Dependencies{}, row.ID, "./magus run generate docs"))
		assert.Empty(t, denyWorkerCheckOnly(ctx, Dependencies{}, row.ID, "./magus run figures-generate docs"))
		assert.NotEmpty(t, denyWorkerCheckOnly(ctx, Dependencies{}, row.ID, "./magus run lint docs"))
	})
}

// TestWorkerCheckOnlyNextQuotesTheCheck: a forwarded pattern holding `|` is a pipe unless
// quoted, and the next is a command a reader runs as printed.
func TestWorkerCheckOnlyNextQuotesTheCheck(t *testing.T) {
	c := types.LeaseCheck{Target: "go::go-test", Project: ".", Args: []string{"-run", "Lease|CheckOnly", "./internal/guard/"}}
	assert.True(t, strings.HasSuffix(checkCommand(c), " run go::go-test . --budget-wait 0 -- -run 'Lease|CheckOnly' ./internal/guard/"), checkCommand(c))

	c.NoDefaultCharms = true
	assert.True(t, strings.HasSuffix(checkCommand(c), " run go::go-test . --budget-wait 0 --no-default-charms -- -run 'Lease|CheckOnly' ./internal/guard/"), checkCommand(c))
}

// TestIdentityLessCallersShareTheCheckoutRecord pins the one binding keyed on the checkout:
// a host that names no session (OpenCode's plugin hands the guard a bare command) has
// nothing else to key on, so every such caller in the checkout reads it, and no caller its
// host names ever does.
func TestIdentityLessCallersShareTheCheckoutRecord(t *testing.T) {
	ctx, _ := fleetFixture(t, narrowLease())
	bindCaller(t, ctx, hookAttribution{Host: "opencode"}, narrowLease().ID)

	type graded struct {
		Lease string
		From  jobtypes.LeaseSource
	}
	got := map[string]graded{}
	for name, req := range map[string]Request{
		"an identity-less hook":      {Input: "ls", Host: "opencode"},
		"another identity-less hook": {Input: "ls"},
		"a session in the checkout":  {Input: "ls", Host: "claude-code", Session: "s1"},
		"a subagent in the checkout": {Input: "ls", Host: "claude-code", Session: "s1", Agent: "a1b2c3"},
	} {
		v := Judge(ctx, Dependencies{}, req)
		got[name] = graded{v.Lease, jobtypes.LeaseSource(v.LeaseFrom)}
	}
	assert.Equal(t, map[string]graded{
		"an identity-less hook":      {narrowLease().ID, jobtypes.LeaseSourceCheckout},
		"another identity-less hook": {narrowLease().ID, jobtypes.LeaseSourceCheckout},
		"a session in the checkout":  {},
		"a subagent in the checkout": {},
	}, got)

	require.NoError(t, os.WriteFile(hookLocation(ctx, Dependencies{}).jobs().MarkerPath(), []byte("not a lease id!\n"), 0o644))
	v := Judge(ctx, Dependencies{}, Request{Input: "ls"})
	assert.Equal(t, graded{}, graded{v.Lease, jobtypes.LeaseSource(v.LeaseFrom)}, "a record that does not read binds nobody")
	assert.Equal(t, verdict.Defer, v.Decision)
}

// TestDenyLeaseScopedVCS pins that a WORKER lease, a row with a parent, is refused the
// version-control mutations the orchestrator owns, with the lease and its parent named.
func TestDenyLeaseScopedVCS(t *testing.T) {
	worker := narrowLease()
	worker.Parent = "harness"
	ctx, _ := fleetFixture(t, worker)

	for _, command := range []string{
		"git commit -q -m done",
		"git -C /tmp/elsewhere commit -m done",
		"git --work-tree /tmp/elsewhere commit -m done",
		"git --no-pager commit -m done",
		"git -P push",
		"git --git-dir=.git --work-tree=. stash",
		"git --config-env x=Y reset --hard",
		"git -c alias.x=commit x -m done",
		"hg --config alias.p=push p",
		"jj --config-toml 'x=1' --at-op @ git push",
		"hg --pag never push",
		"git push origin main",
		"hg push",
		"hg -R ../x push",
		"sl push --to main",
		"jj git push",
		"jj -R ../x git push -b main",
		"git stash push -u -m wip",
		"git reset --hard HEAD",
		"git clean -fd",
		"git worktree remove ../x",
		"git checkout .",
		"git restore .",
		"git revert HEAD",
		"git rebase main",
		"git merge main",
		"git cherry-pick abc123",
		"git branch -f lease-job HEAD~1",
		"git update-ref refs/heads/main HEAD",
		"git pull --rebase",
		"cd sub && git commit -m done",
		"git -c core.pager=cat stash --help",
		"git stash --help | cat",
	} {
		reason := denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, command)
		require.NotEmpty(t, reason, "%q", command)
		assert.Contains(t, reason, worker.ID)
		assert.Contains(t, reason, "harness", "the denial names the parent the worker belongs to")
	}

	for _, command := range []string{
		"git status --short",
		"git diff --stat",
		"git checkout -- go.mod",
		"git restore -- go.mod",
		"git stash list",
		"git stash show -p",
		"git log --oneline -3",
		"git stash --help",
		"git commit -h",
		"./magus run go::go-test . -- -run Guard ./cmd/magus/",
	} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, command), "%q", command)
	}
}

// A worker making a checkout by hand, in any backend's own verb, is pointed at the fork
// that makes one, unless the checkout is a temp copy under $XDG_CACHE_HOME/magus/tmp.
func TestDenyLeaseScopedVCSPointsACheckoutAddAtTheFork(t *testing.T) {
	worker := narrowLease()
	worker.Parent = "harness"
	ctx, _ := fleetFixture(t, worker)
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	scratch := filepath.Join(cache, "magus", "tmp")
	for _, command := range []string{
		"git worktree add ../x", "git -C . worktree add -b y ../y", "hg share . ../x", "jj workspace add ../x",
		"git worktree add " + scratch,
		"git worktree add " + filepath.Join(scratch, "..", "x"),
		"git worktree add $XDG_CACHE_HOME/magus/tmp/x",
		"hg share " + filepath.Join(scratch, "x"),
		fmt.Sprintf("git worktree add %s && git worktree add ../y", filepath.Join(scratch, "x")),
	} {
		reason := denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, command)
		assert.Contains(t, reason, "--checkout <dir>", "%q", command)
		assert.Contains(t, reason, "harness", "%q", command)
	}
	assert.NotContains(t, denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, "git worktree remove ../x"), "--checkout")

	for _, command := range []string{
		"git worktree add " + filepath.Join(scratch, "x"),
		fmt.Sprintf("git -C . worktree add -b y %s HEAD", filepath.Join(scratch, "y")),
		"hg share . " + filepath.Join(scratch, "x"),
		"jj workspace add --name x " + filepath.Join(scratch, "x"),
	} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, command), "%q", command)
	}
}

// The holder of a job removes the checkout its fork made, and only that one; the
// worktree-remove rule then judges whether removing it loses work.
func TestDenyLeaseScopedVCSLetsAHolderRemoveItsOwnCheckout(t *testing.T) {
	own := filepath.Join(t.TempDir(), "own")
	worker := narrowLease()
	worker.Parent = "harness"
	worker.Worktree = &jobtypes.Worktree{Root: own}
	ctx, _ := fleetFixture(t, worker)
	// Only a fork writes the worktree record, so the store seeds the row without it.
	ctx = jobs.WithSnapshot(ctx, jobs.Snapshot{Rows: []jobtypes.Job{worker}})

	assert.Empty(t, denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, "git worktree remove "+own))
	assert.NotEmpty(t, denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, "git worktree remove "+filepath.Join(t.TempDir(), "foreign")),
		"a checkout the job does not own stays the orchestrator's")
}

// TestDenyLeaseScopedVCSStaysQuiet covers the silences: no lease, a parentless lease its
// root session holds, and a lease nobody declared.
func TestDenyLeaseScopedVCSStaysQuiet(t *testing.T) {
	rootLease := narrowLease()
	ctx, _ := fleetFixture(t, rootLease)
	root := Dependencies{caller: jobs.Caller{Host: "claude-code", Session: "s1"}}
	assert.Empty(t, denyLeaseScopedVCS(ctx, root, "", "git push"))
	assert.Empty(t, denyLeaseScopedVCS(ctx, root, rootLease.ID, "git push"), "a parentless lease the root session holds is the orchestrator's own")
	assert.Empty(t, denyLeaseScopedVCS(ctx, root, "harness/absent", "git push"))
}

// TestDenyLeaseScopedVCSGradesWorkersByHolder pins that a parentless row is no licence: a
// subagent holding it, or a caller that names no session, is a worker and may not push.
func TestDenyLeaseScopedVCSGradesWorkersByHolder(t *testing.T) {
	parentless := narrowLease()
	ctx, _ := fleetFixture(t, parentless)
	for holder, caller := range map[string]jobs.Caller{
		"a subagent":            {Host: "claude-code", Session: "s1", Agent: "a1b2c3"},
		"an identity-less hook": {},
	} {
		reason := denyLeaseScopedVCS(ctx, Dependencies{caller: caller}, parentless.ID, "git push origin HEAD")
		require.NotEmpty(t, reason, holder)
		assert.Contains(t, reason, "`git push`", holder)
	}
}

// commitPathsSuite pins the grade of what a worker's commit carries.
type commitPathsSuite struct {
	suite.Suite
	layers ctxLayers
	repo   worktreeRepo
	worker jobtypes.Job
	dir    string
}

func TestCommitPaths(t *testing.T) { suite.Run(t, new(commitPathsSuite)) }

func (s *commitPathsSuite) SetupTest() {
	fixtureCtx, repo, worker, dir := leaseVCSRepository(s.T())
	s.layers, s.repo, s.worker, s.dir = locationLayers(fixtureCtx), repo, worker, dir
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dir, "cmd/magus"), 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dir, "docs"), 0o755))
}

func (s *commitPathsSuite) write(rel string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, rel), []byte("x\n"), 0o644))
}

func (s *commitPathsSuite) deny(command string) string {
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().All().Return(nil).Maybe()
	deps := Dependencies{callDir: s.dir, Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
	return denyLeaseScopedVCS(s.testContext(), deps, s.worker.ID, command)
}

func (s *commitPathsSuite) TestAStagedPathInsideTheLeasePasses() {
	s.write("cmd/magus/x.go")
	s.repo.git(s.dir, "add", "cmd/magus/x.go")
	s.Empty(s.deny("git commit -m done"))
}

func (s *commitPathsSuite) TestAStagedPathOutsideTheLeaseIsNamedWithTheRoute() {
	s.write("cmd/magus/x.go")
	s.write("docs/gen.json")
	s.repo.git(s.dir, "add", "cmd/magus/x.go", "docs/gen.json")
	got := s.deny("git commit -m done")
	s.Contains(got, "It commits docs/gen.json, outside the lease's write paths")
	s.Contains(got, "git restore --staged -- docs/gen.json")
	s.Contains(got, "file them owed")
	s.NotContains(got, "It commits cmd/magus/x.go")
	s.Contains(got, "this commit carries paths outside lease")
	s.NotContains(got, "a worker commits only", "the headline names the paths, since the branch was right")
}

func (s *commitPathsSuite) TestAnIntegratingRowCommitsWhatItRegenerates() {
	project := &types.Project{Path: ".", TargetOutputs: map[string][]types.OutputRef{"gen": {{Glob: "docs/gen.json"}}},
		TargetUpdates: map[string][]types.UpdateRef{"index": {{Glob: "docs/index.md"}}}}
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().All().Return([]*types.Project{project}).Maybe()
	deps := Dependencies{callDir: s.dir, Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
	s.write("docs/gen.json")
	s.write("docs/index.md")
	s.repo.git(s.dir, "add", "docs/gen.json", "docs/index.md")

	s.Contains(denyLeaseScopedVCS(s.testContext(), deps, s.worker.ID, "git commit -m done"), "It commits docs/gen.json docs/index.md",
		"a worker's row holds no output")

	integrating := s.worker
	integrating.Integrates = []string{"other"}
	ctx, _ := fleetFixture(s.T(), integrating)
	s.Empty(denyLeaseScopedVCS(ctx, deps, integrating.ID, "git commit -m done"))

	s.write("docs/hand.md")
	s.repo.git(s.dir, "add", "docs/hand.md")
	s.Contains(denyLeaseScopedVCS(ctx, deps, integrating.ID, "git commit -m done"), "It commits docs/hand.md",
		"a file no target writes is still graded")
}

func (s *commitPathsSuite) regeneratingDeps(readsGlob string) Dependencies {
	project := &types.Project{Path: ".",
		TargetInputs:  map[string][]types.InputRef{"gen": {{Glob: readsGlob}}},
		TargetOutputs: map[string][]types.OutputRef{"gen": {{Glob: "docs/gen.json"}}}}
	ws := typestest.NewMockWorkspaceRepository(s.T())
	ws.EXPECT().All().Return([]*types.Project{project}).Maybe()
	return Dependencies{callDir: s.dir, Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
}

func (s *commitPathsSuite) stage(paths ...string) {
	for _, p := range paths {
		s.write(p)
	}
	s.repo.git(s.dir, append([]string{"add"}, paths...)...)
}

func (s *commitPathsSuite) TestAWorkerCommitsTheDeclaredOutputOfASourceItWrote() {
	deps := s.regeneratingDeps("cmd/magus/*.go")
	s.stage("cmd/magus/x.go", "docs/gen.json")
	s.Empty(denyLeaseScopedVCS(s.testContext(), deps, s.worker.ID, "git commit -m done"))
}

func (s *commitPathsSuite) TestAWorkerStillCommitsNoUndeclaredPath() {
	deps := s.regeneratingDeps("cmd/magus/*.go")
	s.stage("cmd/magus/x.go", "docs/gen.json", "docs/hand.md")
	got := denyLeaseScopedVCS(s.testContext(), deps, s.worker.ID, "git commit -m done")
	s.Contains(got, "It commits docs/hand.md,")
	s.NotContains(got, "docs/gen.json,")
}

func (s *commitPathsSuite) TestAWorkerCommitsNoOutputOfASourceOutsideItsRow() {
	deps := s.regeneratingDeps("internal/other/*.go")
	s.stage("cmd/magus/x.go", "docs/gen.json")
	s.Contains(denyLeaseScopedVCS(s.testContext(), deps, s.worker.ID, "git commit -m done"), "It commits docs/gen.json")
}

func (s *commitPathsSuite) TestAnAddOnTheSameLineIsGraded() {
	s.write("docs/gen.json")
	s.Contains(s.deny("git add docs/gen.json && git commit -m done"), "It commits docs/gen.json")
}

func (s *commitPathsSuite) TestCommitAllGradesTrackedChangesOnly() {
	s.write("a.txt")
	s.write("docs/untracked.json")
	got := s.deny("git commit -am done")
	s.Contains(got, "It commits a.txt")
	s.NotContains(got, "untracked.json")
}

func (s *commitPathsSuite) TestANamedPathLeavesTheRestOfTheIndexOut() {
	s.write("cmd/magus/x.go")
	s.repo.git(s.dir, "add", "cmd/magus/x.go")
	s.write("a.txt")
	s.repo.git(s.dir, "add", "a.txt")
	s.Empty(s.deny("git commit -m done -- cmd/magus/x.go"))
}

func (s *commitPathsSuite) TestAMergeCommitIsExempt() {
	base := s.repo.commitFiles(s.repo.main, map[string]string{"base.txt": "b\n"})
	s.repo.git(s.dir, "merge", "-q", "--no-ff", "--no-commit", base)
	s.Empty(s.deny("git commit -m merged"))
}

// leaseVCSRepository is a worker's checkout as `magus job exec` leaves it: a linked worktree on
// the job's own branch, its row a child of the orchestrator's and bound to that worktree.
func leaseVCSRepository(t *testing.T) (context.Context, worktreeRepo, jobtypes.Job, string) {
	t.Helper()
	r := newWorktreeRepository(t)
	wt := r.add("lease-job")
	worker := narrowLease()
	worker.Parent = "orchestrator"
	worker.CheckoutRoot = wt
	ctx, _ := fleetFixture(t, worker)
	return ctx, r, worker, wt
}

// TestDenyLeaseScopedVCSLetsAWorkerCommitInItsOwnCheckout pins every spelling of a commit
// that lands in the worker's own checkout, on its own branch, as allowed: from the hook's
// cwd, through git -C, after a cd, and by the git directory, from the environment or a flag.
func TestDenyLeaseScopedVCSLetsAWorkerCommitInItsOwnCheckout(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	adminDir := filepath.Join(r.main, ".git", "worktrees", "lease-job")
	from := func(dir string) Dependencies { return Dependencies{callDir: dir} }
	for command, deps := range map[string]Dependencies{
		"git commit -q -m done":                                              from(wt),
		"git add a.txt && git commit -m done":                                from(wt),
		fmt.Sprintf("git -C %s commit -m done", wt):                          from(r.main),
		fmt.Sprintf("cd %s && git commit -m done", wt):                       from(r.main),
		fmt.Sprintf("cd %s && git commit -m \"$msg\"", wt):                   from(r.main),
		fmt.Sprintf("git -C %s -C ../lease-job commit -m done", r.main):      from(t.TempDir()),
		fmt.Sprintf("GIT_DIR=%s git commit -m done", adminDir):               from(wt),
		fmt.Sprintf("git --git-dir=%s commit -m done", adminDir):             from(r.main),
		fmt.Sprintf("env GIT_DIR=%s git commit --amend --no-edit", adminDir): from(wt),
	} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, deps, worker.ID, command), "%q", command)
	}
}

// TestDenyLeaseScopedVCSRefusesACommitAnywhereElse pins each commit a worker may not make,
// whichever way it is spelled, and that the refusal names where it was and where it may.
func TestDenyLeaseScopedVCSRefusesACommitAnywhereElse(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	sibling := r.add("sibling")
	from := func(dir string) Dependencies { return Dependencies{callDir: dir} }
	for command, deps := range map[string]Dependencies{
		"git commit -m done":                                        from(r.main),
		fmt.Sprintf("git -C %s commit -m done", r.main):             from(wt),
		fmt.Sprintf("cd %s && git commit -m done", sibling):         from(wt),
		fmt.Sprintf("git -C %s commit -m done", sibling):            from(wt),
		fmt.Sprintf("GIT_DIR=%s/.git git commit -m done", r.main):   from(wt),
		fmt.Sprintf("git --git-dir=%s/.git commit -m done", r.main): from(wt),
		fmt.Sprintf("git --work-tree %s commit -m done", wt):        from(wt),
		fmt.Sprintf("GIT_WORK_TREE=%s git commit -m done", wt):      from(wt),
		"cd \"$dir\" && git commit -m done":                         from(wt),
		"git -C \"$dir\" commit -m done":                            from(wt),
		"if true; then git commit -m done; fi":                      from(wt),
		"git push":                                                  from(wt),
		"git commit -m done && git push":                            from(wt),
		"git stash push -m wip":                                     from(wt),
		"git reset --hard HEAD":                                     from(wt),
		"git checkout .":                                            from(wt),
		"git revert HEAD":                                           from(wt),
		"git -c alias.x=commit x -m done":                           from(wt),
	} {
		reason := denyLeaseScopedVCS(ctx, deps, worker.ID, command)
		require.NotEmpty(t, reason, "%q", command)
		assert.Contains(t, reason, "A worker may commit, with any backend, cherry-pick, revert, apply a patch or merge its base, on its own branch in "+wt, "%q", command)
		assert.Contains(t, reason, "a worker under orchestrator", "%q", command)
	}
	assert.Contains(t, denyLeaseScopedVCS(ctx, from(r.main), worker.ID, "git commit -m done"),
		fmt.Sprintf("It commits in %s, and the lease was taken in %s.", r.main, wt))
}

// A worker whose shell reset to another checkout of its repository may not switch, stage or
// branch there: the refusal names its own checkout and serves the same call pointed at it.
// The same calls pass in its own checkout, and a read passes anywhere.
func TestDenyLeaseScopedVCSKeepsARefMoveInItsCheckout(t *testing.T) {
	r := newWorktreeRepository(t)
	wt := r.add("lease-job")
	worker := narrowLease()
	worker.Parent = "orchestrator"
	worker.CheckoutRoot = wt
	worker.Worktree = &jobtypes.Worktree{Root: wt}
	ctx, _ := fleetFixture(t, worker)
	ctx = jobs.WithSnapshot(ctx, jobs.Snapshot{Rows: []jobtypes.Job{worker}})
	from := func(dir string) Dependencies { return Dependencies{callDir: dir} }
	for command, remedy := range map[string]string{
		"git switch -c topic":                           fmt.Sprintf("git -C %s switch -c topic", wt),
		"git checkout -b topic":                         fmt.Sprintf("git -C %s checkout -b topic", wt),
		"git branch topic":                              fmt.Sprintf("git -C %s branch topic", wt),
		"git add a.txt":                                 fmt.Sprintf("git -C %s add a.txt", wt),
		"git restore --staged a.txt":                    fmt.Sprintf("git -C %s restore --staged a.txt", wt),
		fmt.Sprintf("cd %s && git switch main", r.main): fmt.Sprintf("git -C %s switch main", wt),
	} {
		reason := denyLeaseScopedVCS(ctx, from(r.main), worker.ID, command)
		require.NotEmpty(t, reason, "%q", command)
		assert.Contains(t, reason, "outside "+wt, "%q", command)
		assert.Contains(t, reason, fmt.Sprintf("`%s`", remedy), "%q", command)
		assert.Empty(t, denyLeaseScopedVCS(ctx, from(wt), worker.ID, strings.Replace(command, r.main, wt, 1)), "own checkout: %q", command)
	}
	for _, command := range []string{"git status --short", "git log --oneline -3", "git branch --list", "git diff"} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, from(r.main), worker.ID, command), "a read: %q", command)
	}
}

// A refused merge names every branch the worker would merge: its base, the revision it
// was handed, and each depends_on job's branch.
func TestDenyLeaseScopedVCSNamesTheDependencyBranchesARefusedMergeAccepts(t *testing.T) {
	r := newWorktreeRepository(t)
	wt := r.add("lease-job")
	worker := narrowLease()
	worker.Parent = "orchestrator"
	worker.CheckoutRoot = wt
	worker.DependsOn = []string{"schema-first", "api-second"}
	ctx, _ := fleetFixture(t, worker)
	deps := Dependencies{callDir: wt, VCS: types.VCSOptions{BaseRef: "origin/main"}}
	reason := denyLeaseScopedVCS(ctx, deps, worker.ID, "git merge other-job")
	assert.Contains(t, reason, "origin/main, the revision its job was handed, or a depends_on branch: schema-first, api-second.")
}

// A cherry-pick and a diff applied and committed land the same change, so lease-vcs gives
// them one answer: both pass on the worker's own branch, both are refused anywhere else.
func TestDenyLeaseScopedVCSGradesACherryPickAsTheCommitItRecords(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	from := func(dir string) Dependencies { return Dependencies{callDir: dir} }
	for _, command := range []string{
		"git cherry-pick abc123",
		"git cherry-pick -x abc123..def456",
		"git cherry-pick --continue",
		"git diff abc123 def456 | git apply -3 && git commit -C def456",
	} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, from(wt), worker.ID, command), "own branch: %q", command)
		reason := denyLeaseScopedVCS(ctx, from(r.main), worker.ID, command)
		assert.Contains(t, reason, fmt.Sprintf("It commits in %s, and the lease was taken in %s.", r.main, wt), "another checkout: %q", command)
	}
	onBase := Dependencies{callDir: wt, VCS: types.VCSOptions{BaseRef: "origin/lease-job"}}
	assert.Contains(t, denyLeaseScopedVCS(ctx, onBase, worker.ID, "git cherry-pick abc123"), "the base branch")
	assert.Contains(t, denyLeaseScopedVCS(ctx, from(wt), worker.ID, "git cherry-pick abc123 && git push"), "`git push` stays with the orchestrator")
}

// A worker merges its base, origin/<base> or the revision its job was handed, into its own
// branch in its own checkout, and finishes or drops that merge there. Any other merge, and
// any merge elsewhere, stays the orchestrator's.
func TestDenyLeaseScopedVCSLetsAWorkerMergeItsBase(t *testing.T) {
	r := newWorktreeRepository(t)
	wt := r.add("lease-job")
	worker := narrowLease()
	worker.Parent = "orchestrator"
	worker.CheckoutRoot = wt
	worker.Checkpoint = "f1980cc5c3224cc9fca99c41a9f03415fd77db4b"
	ctx, _ := fleetFixture(t, worker)
	from := func(dir string) Dependencies {
		return Dependencies{callDir: dir, VCS: types.VCSOptions{BaseRef: "origin/main"}}
	}
	for _, command := range []string{
		"git merge origin/main",
		"git merge --no-edit origin/main",
		"git merge -m 'bring main in' origin/main",
		"git merge f1980cc5c",
		"git merge --continue",
		"git merge --abort",
	} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, from(wt), worker.ID, command), "own branch: %q", command)
		reason := denyLeaseScopedVCS(ctx, from(r.main), worker.ID, command)
		assert.Contains(t, reason, fmt.Sprintf("It commits in %s, and the lease was taken in %s.", r.main, wt), "another checkout: %q", command)
	}
	assert.Empty(t, denyLeaseScopedVCS(ctx, from(r.main), worker.ID, fmt.Sprintf("git -C %s merge origin/main", wt)), "pointed at its own checkout")
	for command, want := range map[string]string{
		"git merge other-job":               "It merges other-job, and a worker merges only its base into its branch: origin/main",
		"git merge a1b2c3d":                 "It merges a1b2c3d",
		"git merge -s ours origin/main":     "`git merge` stays with the orchestrator",
		"git merge origin/main other":       "`git merge` stays with the orchestrator",
		"git merge origin/main && git push": "`git push` stays with the orchestrator",
	} {
		assert.Contains(t, denyLeaseScopedVCS(ctx, from(wt), worker.ID, command), want, command)
	}
	onBase := Dependencies{callDir: wt, VCS: types.VCSOptions{BaseRef: "origin/lease-job"}}
	assert.Contains(t, denyLeaseScopedVCS(ctx, onBase, worker.ID, "git merge --continue"), "the base branch")
}

// TestDenyLeaseScopedVCSLetsAWorkerInitOutsideItsCheckout pins every spelling of an init
// that creates a repository outside the worker's checkout and in no checkout of the job's
// repository, and the verbs after it on the same line that stay inside the new repository.
func TestDenyLeaseScopedVCSLetsAWorkerInitOutsideItsCheckout(t *testing.T) {
	ctx, _, worker, wt := leaseVCSRepository(t)
	scratch := t.TempDir()
	from := Dependencies{callDir: wt}
	for _, command := range []string{
		"git init -q " + scratch,
		"git init -q -b main --template= " + scratch,
		fmt.Sprintf("git init --initial-branch=main %s/new/repo", scratch),
		fmt.Sprintf("git -C %s init", scratch),
		fmt.Sprintf("cd %s && git init -q", scratch),
		"hg init " + scratch,
		"sl init " + scratch,
		"jj git init --colocate " + scratch,
		fmt.Sprintf("git init -q %s && git -C %s config user.email t@example.com && git -C %s add . && git -C %s commit -q --allow-empty -m done", scratch, scratch, scratch, scratch),
		fmt.Sprintf("cd %s && git init -q && git config user.name t && git commit -q --allow-empty -m done && git branch topic && git checkout -q topic", scratch),
		fmt.Sprintf("git init -q %s && git -C %s commit -m done", scratch, wt),
	} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, from, worker.ID, command), "%q", command)
	}
}

// TestDenyLeaseScopedVCSRefusesAnInitThatReachesTheCheckout pins each init a worker may not
// run: in the checkout or another checkout of its repository, through any relocation that
// lands the files there, in a place the line does not name literally, or with a verb after
// it that leaves the new repository.
func TestDenyLeaseScopedVCSRefusesAnInitThatReachesTheCheckout(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	scratch := t.TempDir()
	from := Dependencies{callDir: wt}
	for _, command := range []string{
		"git init",
		"git init -q .",
		fmt.Sprintf("git init %s/sub", wt),
		fmt.Sprintf("git init %s/sub", r.main),
		"git init " + filepath.Dir(wt),
		fmt.Sprintf("git -C %s init", wt),
		fmt.Sprintf("git -C %s -C %s init", scratch, wt),
		fmt.Sprintf("cd %s && git init -q", wt),
		"git init " + filepath.Join(wt, "..", filepath.Base(wt), "sub"),
		fmt.Sprintf("git init -q %s && git -C %s init %s/sub", scratch, scratch, wt),
		fmt.Sprintf("GIT_DIR=%s/.git git init %s", wt, scratch),
		fmt.Sprintf("GIT_DIR=%s/.git git init -q %s", r.main, scratch),
		fmt.Sprintf("env GIT_DIR=%s/.git git init %s", r.main, scratch),
		fmt.Sprintf("GIT_WORK_TREE=%s git init %s", wt, scratch),
		fmt.Sprintf("GIT_COMMON_DIR=%s/.git git init %s", r.main, scratch),
		fmt.Sprintf("git --git-dir=%s/.git init %s", r.main, scratch),
		fmt.Sprintf("git --work-tree %s init %s", wt, scratch),
		fmt.Sprintf("git -c core.worktree=%s init %s", wt, scratch),
		fmt.Sprintf("git init --separate-git-dir %s/gitdir %s", wt, scratch),
		"git init --separate-git-dir=gitdir " + scratch,
		fmt.Sprintf("git init --sep %s/g %s", scratch, scratch),
		fmt.Sprintf("git init %s %s", scratch, wt),
		"git init \"$dir\"",
		fmt.Sprintf("git init %s/*", scratch),
		"git init ~/scratch",
		fmt.Sprintf("bash -c 'git init %s'", scratch),
		fmt.Sprintf("if true; then git init %s; fi", scratch),
		"hg init",
		fmt.Sprintf("hg --cwd %s init %s", wt, scratch),
		fmt.Sprintf("hg -R %s init %s", wt, scratch),
		"hg init ssh://host/repo",
		"jj git init",
		fmt.Sprintf("jj git init --git-repo %s %s", r.main, scratch),
		"jj git init --config-toml 'x=1' " + scratch,
		fmt.Sprintf("git init -q %s && git -C %s push origin HEAD", scratch, scratch),
		fmt.Sprintf("git init -q %s && git -C %s commit -m done", scratch, r.main),
		fmt.Sprintf("git init -q %s && git -C %s reset --hard", scratch, r.main),
		fmt.Sprintf("git init -q %s && git -C %s config core.worktree %s", scratch, scratch, wt),
		fmt.Sprintf("git init -q %s && git -C %s -c core.worktree=%s clean -fdx", scratch, scratch, wt),
		fmt.Sprintf("git init -q %s && git -C %s worktree add %s/x", scratch, scratch, wt),
		fmt.Sprintf("git init -q %s && git -C %s config --global alias.x status", scratch, scratch),
		fmt.Sprintf("git init -q %s && git --git-dir=%s/.git -C %s reset --hard", scratch, r.main, scratch),
		fmt.Sprintf("git init -q %s && cd %s && git reset --hard", scratch, wt),
		fmt.Sprintf("git init -q %s && git stash", scratch),
		"git reset --hard && git init -q " + scratch,
	} {
		reason := denyLeaseScopedVCS(ctx, from, worker.ID, command)
		assert.NotEmpty(t, reason, "%q", command)
	}

	reason := denyLeaseScopedVCS(ctx, from, worker.ID, fmt.Sprintf("git init -q %s/sub", wt))
	assert.Contains(t, reason, "a worker creates a repository only outside its checkout, "+wt)
	assert.Contains(t, reason, wt+"/sub lies in the lease's checkout")
	assert.Contains(t, reason, "a worker under orchestrator")
	assert.Contains(t, denyLeaseScopedVCS(ctx, from, worker.ID, fmt.Sprintf("git init %s/sub", r.main)), "lies in a checkout of the repository the lease works in")
	assert.Contains(t, denyLeaseScopedVCS(ctx, from, worker.ID, "git init "+filepath.Dir(wt)), "holds the lease's checkout")
}

// TestVCSCmdRefusalLetsAWorkerInitAScratchRepository pins vcs.cmd to the same init
// allowance, in the shape hack/dev/merge-job-branches.buzz calls it: an init in a fresh
// temporary directory, after which the scratch-repository rules cover the repository.
func TestVCSCmdRefusalLetsAWorkerInitAScratchRepository(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	scratch := t.TempDir()
	fixture := filepath.Join(scratch, "merge-job-branches-test-1")
	require.NoError(t, os.Mkdir(fixture, 0o755))

	for name, c := range map[string]struct {
		backend string
		args    []string
		dir     string
	}{
		"git init in a fresh directory":          {"git", []string{"init", "-q", "-b", "main"}, fixture},
		"git init of a directory not made yet":   {"git", []string{"init", "-q", filepath.Join(scratch, "later")}, wt},
		"git init through -C":                    {"git", []string{"-C", fixture, "init"}, wt},
		"git init with the git directory beside": {"git", []string{"--git-dir", filepath.Join(fixture, ".git"), "init"}, fixture},
		"hg init":                                {"hg", []string{"init", fixture}, wt},
		"sl init":                                {"sl", []string{"init"}, fixture},
		"jj git init":                            {"jj", []string{"git", "init", fixture}, wt},
	} {
		require.NoError(t, vcsCommandRefusal(ctx, worker, c.backend, c.args, c.dir, nil), name)
	}

	r.git(fixture, "init", "-q")
	commit := []string{"commit", "-q", "--allow-empty", "-m", "done"}
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", []string{"config", "user.name", "t"}, fixture, nil), "config in the new repository")
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", commit, fixture, nil), "commit in the new repository")

	for name, c := range map[string]struct {
		backend string
		args    []string
		dir     string
		env     []string
	}{
		"git init in the checkout":           {"git", []string{"init", "-q"}, wt, nil},
		"git init in the primary checkout":   {"git", []string{"init", "-q"}, r.main, nil},
		"git init below the checkout":        {"git", []string{"init", "-q", filepath.Join(wt, "sub")}, fixture, nil},
		"git init -C the checkout":           {"git", []string{"-C", wt, "init"}, fixture, nil},
		"git init through --git-dir":         {"git", []string{"--git-dir", filepath.Join(r.main, ".git"), "init"}, fixture, nil},
		"git init with GIT_DIR on the job":   {"git", []string{"init", "-q"}, fixture, []string{"GIT_DIR=" + filepath.Join(r.main, ".git")}},
		"git init with GIT_WORK_TREE":        {"git", []string{"init", "-q"}, fixture, []string{"GIT_WORK_TREE=" + wt}},
		"git init separating the git dir in": {"git", []string{"init", "--separate-git-dir", filepath.Join(wt, "g")}, fixture, nil},
		"git init with core.worktree inline": {"git", []string{"-c", "core.worktree=" + wt, "init"}, fixture, nil},
		"hg init in the checkout":            {"hg", []string{"init"}, wt, nil},
		"hg init relocated by --cwd":         {"hg", []string{"--cwd", wt, "init", fixture}, fixture, nil},
		"jj git init in the checkout":        {"jj", []string{"git", "init"}, wt, nil},
		"jj git init of the job's git repo":  {"jj", []string{"git", "init", "--git-repo", r.main, fixture}, fixture, nil},
	} {
		err := vcsCommandRefusal(ctx, worker, c.backend, c.args, c.dir, c.env)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "a worker creates a repository only outside its checkout, "+wt, name)
	}

	noCheckout := worker
	noCheckout.CheckoutRoot = ""
	require.Error(t, vcsCommandRefusal(ctx, noCheckout, "git", []string{"init", "-q"}, fixture, nil), "a lease with no checkout_root cannot show the repository is outside it")
}

// TestDenyLeaseScopedVCSRefusesTheWrongBranch pins the branch half: a worker's own
// checkout on the base branch, with no branch, or the primary checkout is not its own branch.
func TestDenyLeaseScopedVCSRefusesTheWrongBranch(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	onBase := Dependencies{callDir: wt, VCS: types.VCSOptions{BaseRef: "origin/lease-job"}}
	assert.Contains(t, denyLeaseScopedVCS(ctx, onBase, worker.ID, "git commit -m done"), "is on lease-job, the base branch")

	r.git(wt, "checkout", "-q", "--detach")
	assert.Contains(t, denyLeaseScopedVCS(ctx, Dependencies{callDir: wt}, worker.ID, "git commit -m done"),
		"ask the orchestrator to record a writable linked checkout for this job.",
		"taking the lease alone does not authorize a delivery branch")

	primary := worker
	primary.ID = "harness/primary"
	primary.CheckoutRoot = r.main
	ctx, _ = fleetFixture(t, primary)
	reason := denyLeaseScopedVCS(ctx, Dependencies{callDir: r.main}, primary.ID, "git commit -m done")
	assert.Contains(t, reason, "primary checkout")
	assert.Contains(t, reason, "Commit or merge in a checkout of the job's own and report the commit id")
}

// TestVCSCmdRefusalDecidesAsTheShellRuleDoes pins vcs.cmd to the shell rule's answers: a
// commit in the worker's own checkout runs, anything the shell rule refuses is refused,
// on every backend.
func TestVCSCmdRefusalDecidesAsTheShellRuleDoes(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", []string{"commit", "-m", "done"}, wt, nil))
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", []string{"-C", wt, "commit", "-m", "done"}, r.main, nil))
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", []string{"status", "--short"}, r.main, nil))
	for _, c := range []struct {
		backend string
		args    []string
		dir     string
	}{
		{"git", []string{"commit", "-m", "done"}, r.main},
		{"git", []string{"-C", r.main, "commit", "-m", "done"}, wt},
		{"git", []string{"push"}, wt},
		{"git", []string{"stash"}, wt},
		{"git", []string{"reset", "--hard"}, wt},
		{"hg", []string{"push"}, wt},
		{"hg", []string{"-R", r.main, "commit", "-m", "done"}, wt},
		{"sl", []string{"push", "--to", "main"}, wt},
		{"jj", []string{"git", "push"}, wt},
	} {
		err := vcsCommandRefusal(ctx, worker, c.backend, c.args, c.dir, nil)
		require.Error(t, err, "%s %v", c.backend, c.args)
		assert.Contains(t, err.Error(), "`vcs\\cmd(", "%s %v", c.backend, c.args)
		assert.Contains(t, err.Error(), "A worker may commit, with any backend, cherry-pick, revert, apply a patch or merge its base, on its own branch in "+wt)
	}
}

// TestVCSCmdRefusalLetsAWorkerCommitInAnotherRepository pins that a script's scratch
// repository is not the job's tree: its commit runs, while the job's own repository,
// reached by any checkout of it, stays refused.
func TestVCSCmdRefusalLetsAWorkerCommitInAnotherRepository(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	scratch := testkit.NewRepository(t, nil).Root()

	commit := []string{"commit", "-q", "--allow-empty", "-m", "done"}
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", commit, scratch, nil))
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", append([]string{"-C", scratch}, commit...), wt, nil))
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", []string{"--git-dir", filepath.Join(scratch, ".git"), "commit", "-m", "done"}, scratch, nil))

	require.Error(t, vcsCommandRefusal(ctx, worker, "git", commit, r.main, nil))
	require.Error(t, vcsCommandRefusal(ctx, worker, "git", append([]string{"-C", r.main}, commit...), scratch, nil))
	require.Error(t, vcsCommandRefusal(ctx, worker, "git", []string{"push"}, r.main, nil))
}

// TestVCSCmdRefusalLetsAScratchRepositoryUseATemporaryIndex pins GIT_INDEX_FILE in the
// shape hack/dev/split-into-branches.buzz runs `--apply`: a scratch index outside the
// checkout leaves the scratch-repository exemption standing, while an index in the
// checkout, in its shared git directory, or one that cannot be placed still refuses.
func TestVCSCmdRefusalLetsAScratchRepositoryUseATemporaryIndex(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	scratch := testkit.NewRepository(t, nil).Root()
	outside := filepath.Join(t.TempDir(), "index")
	readTree := []string{"read-tree", "HEAD"}
	commit := []string{"commit", "-q", "--allow-empty", "-m", "done"}

	for name, c := range map[string]struct {
		args  []string
		dir   string
		index string
	}{
		"read-tree into an index outside both":     {readTree, scratch, outside},
		"commit from an index outside both":        {commit, scratch, outside},
		"an index relative to the scratch repo":    {readTree, scratch, "scratch-index"},
		"-C into the scratch repo from the worker": {append([]string{"-C", scratch}, readTree...), wt, outside},
	} {
		require.NoError(t, vcsCommandRefusal(ctx, worker, "git", c.args, c.dir, []string{"GIT_INDEX_FILE=" + c.index}), name)
	}

	for name, c := range map[string]struct {
		args  []string
		dir   string
		index string
	}{
		"an index in the checkout":             {readTree, scratch, filepath.Join(wt, "index")},
		"an index in the shared git directory": {readTree, scratch, filepath.Join(r.main, ".git", "scratch-index")},
		"an index under the home shorthand":    {readTree, scratch, "~/index"},
		"an empty index":                       {readTree, scratch, ""},
		"the worker's own checkout":            {readTree, wt, outside},
		"the primary checkout":                 {readTree, r.main, outside},
	} {
		require.Error(t, vcsCommandRefusal(ctx, worker, "git", c.args, c.dir, []string{"GIT_INDEX_FILE=" + c.index}), name)
	}

	err := vcsCommandRefusal(ctx, worker, "git", commit, scratch, []string{"GIT_INDEX_FILE=" + filepath.Join(wt, "index")})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Its environment sets GIT_INDEX_FILE")

	noCheckout := worker
	noCheckout.CheckoutRoot = ""
	require.Error(t, vcsCommandRefusal(ctx, noCheckout, "git", readTree, scratch, []string{"GIT_INDEX_FILE=" + outside}),
		"a lease with no checkout_root cannot show the index is outside it")
}

// VCSCmdRefusalScratchWorktreeSuite runs vcs\cmd as withTree in
// hack/dev/merge-job-branches.buzz does under a worker lease: a detached
// worktree of a scratch repository, added outside the checkout.
type VCSCmdRefusalScratchWorktreeSuite struct {
	suite.Suite
	repo    worktreeRepo
	worker  jobtypes.Job
	own     string
	scratch string
	tree    string
}

func TestVCSCmdRefusalScratchWorktreeSuite(t *testing.T) {
	suite.Run(t, new(VCSCmdRefusalScratchWorktreeSuite))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) SetupTest() {
	_, s.repo, s.worker, s.own = leaseVCSRepository(s.T())
	s.scratch = testkit.NewRepository(s.T(), nil).Root()
	s.tree = filepath.Join(s.T().TempDir(), "tree")
}

func (s *VCSCmdRefusalScratchWorktreeSuite) run(dir string, args ...string) error {
	return vcsCommandRefusal(s.T().Context(), s.worker, "git", args, dir, nil)
}

func (s *VCSCmdRefusalScratchWorktreeSuite) add(target string, flags ...string) error {
	args := append(append([]string{"worktree", "add"}, flags...), target, "HEAD")
	return s.run(s.scratch, args...)
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingADetachedTreeOutsideTheCheckoutPasses() {
	s.NoError(s.add(s.tree, "--detach", "--quiet"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestARelativeTargetResolvesFromTheDashCRepository() {
	s.NoError(s.run(s.own, "-C", s.scratch, "worktree", "add", "--detach", "tree", "HEAD"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingWithTheShortDetachPasses() {
	s.NoError(s.add(s.tree, "-d"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingWithAPackedDetachPasses() {
	s.NoError(s.add(s.tree, "-fd"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestADetachThatIsTheReasonsValueIsRefused() {
	s.Error(s.add(s.tree, "--lock", "--reason", "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestADetachAfterTheOperandsMarkIsRefused() {
	s.Error(s.run(s.scratch, "worktree", "add", "--", s.tree, "--detach"))
}

// A tree's .git can be planted to name the scratch repository, so no
// removal passes, its own detached tree included.
func (s *VCSCmdRefusalScratchWorktreeSuite) TestRemovingADetachedTreeIsRefused() {
	s.repo.git(s.scratch, "worktree", "add", "--detach", "--quiet", s.tree, "HEAD")
	s.Error(s.run(s.scratch, "worktree", "remove", "--force", s.tree))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingIntoANestedRepositoryOfTheMainCheckoutIsRefused() {
	nested := filepath.Join(s.repo.main, "nested")
	s.repo.git(s.repo.main, "init", "-q", nested)
	s.Error(s.add(filepath.Join(nested, "tree"), "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingIntoANestedRepositoryOfASiblingWorktreeIsRefused() {
	nested := filepath.Join(s.repo.add("sibling"), "nested")
	s.repo.git(s.repo.main, "init", "-q", nested)
	s.Error(s.add(filepath.Join(nested, "tree"), "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingIntoTheCheckoutIsRefused() {
	s.Error(s.add(filepath.Join(s.own, "tree"), "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestARelativeTargetIntoTheCheckoutIsRefused() {
	rel, err := filepath.Rel(s.scratch, filepath.Join(s.own, "tree"))
	s.Require().NoError(err)
	s.Error(s.add(rel, "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingIntoAnotherCheckoutOfTheJobsRepositoryIsRefused() {
	s.Error(s.add(filepath.Join(s.repo.main, "tree"), "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingAmongTheJobCheckoutsIsRefused() {
	checkouts, err := scratchCheckouts()
	s.Require().NoError(err)
	s.Error(s.add(filepath.Join(checkouts, "tree"), "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestATargetUnderTheHomeShorthandIsRefused() {
	s.Error(s.add("~/tree", "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestATargetWithADollarIsRefused() {
	s.Error(s.add("$HOME/tree", "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestATargetWithABacktickIsRefused() {
	s.Error(s.add("`pwd`/tree", "--detach"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingWithoutDetachIsRefused() {
	s.Error(s.add(s.tree))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingOnANewBranchIsRefused() {
	s.Error(s.add(s.tree, "--detach", "-b", "x"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingOnAResetBranchIsRefused() {
	s.Error(s.add(s.tree, "--detach", "-B", "x"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingAnOrphanIsRefused() {
	s.Error(s.add(s.tree, "--detach", "--orphan"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingWithInlineConfigIsRefused() {
	s.Error(s.run(s.scratch, "-c", "core.worktree="+s.own, "worktree", "add", "--detach", s.tree, "HEAD"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingFromTheWorkersCheckoutIsRefused() {
	s.ErrorContains(s.run(s.own, "worktree", "add", "--detach", s.tree, "HEAD"), "stays with the orchestrator")
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestAddingFromACheckoutSharingTheJobsGitDirIsRefused() {
	sibling := s.repo.add("sibling")
	s.Error(s.run(sibling, "worktree", "add", "--detach", s.tree, "HEAD"))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestRemovingTheCheckoutIsRefused() {
	s.Error(s.run(s.scratch, "worktree", "remove", "--force", s.own))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestRemovingAnotherRepositorysTreeIsRefused() {
	other := testkit.NewRepository(s.T(), nil)
	other.Git("worktree", "add", "--detach", "--quiet", s.tree, "HEAD")
	s.Error(s.run(s.scratch, "worktree", "remove", "--force", s.tree))
}

func (s *VCSCmdRefusalScratchWorktreeSuite) TestRemovingWithAnUnreadFlagIsRefused() {
	s.repo.git(s.scratch, "worktree", "add", "--detach", "--quiet", s.tree, "HEAD")
	s.Error(s.run(s.scratch, "worktree", "remove", "--force", "--unknown", s.tree))
}

// TestVCSCmdRefusalReadsTheJobsCheckoutUnderAnyAlias pins the exemption against spellings
// of the job's repository that differ from the registered path as strings: a case variant
// on a case-insensitive filesystem, macOS's firmlinked data volume, and a symlinked parent.
// Each names the primary checkout, or a submodule inside the worker's own, and git accepts
// every one.
func TestVCSCmdRefusalReadsTheJobsCheckoutUnderAnyAlias(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	scratch := testkit.NewRepository(t, nil)
	r.git(wt, "-c", "protocol.file.allow=always", "submodule", "add", "-q", scratch.Root(), "sub")
	commit := []string{"commit", "-q", "--allow-empty", "-m", "done"}

	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(filepath.Dir(r.main), link))
	aliases := map[string]func(string) string{
		"symlinked parent": func(p string) string { return filepath.Join(link, filepath.Base(p)) },
	}
	if upper := strings.ToUpper(r.main); sameDir(upper, r.main) {
		aliases["case variant"] = strings.ToUpper
	} else {
		t.Log("the filesystem is case-sensitive, so a case variant names another place")
	}
	if data := "/System/Volumes/Data" + canonicalPath(r.main); sameDir(data, r.main) {
		aliases["firmlink"] = func(p string) string { return "/System/Volumes/Data" + canonicalPath(p) }
	}
	for name, alias := range aliases {
		main, sub := alias(r.main), filepath.Join(alias(wt), "sub")
		if name == "symlinked parent" {
			sub = filepath.Join(link, filepath.Base(wt), "sub")
		}
		require.Error(t, vcsCommandRefusal(ctx, worker, "git", commit, main, nil), "%s: the primary checkout", name)
		require.Error(t, vcsCommandRefusal(ctx, worker, "git", append([]string{"-C", main}, commit...), scratch.Root(), nil), "%s: -C the primary checkout", name)
		require.Error(t, vcsCommandRefusal(ctx, worker, "git", commit, sub, nil), "%s: a submodule in the worker's checkout", name)
		assert.True(t, samePath(main, r.main), name)
		assert.True(t, within(sub, wt), name)
		assert.False(t, within(main, wt), name)
	}
}

// sameDir reports whether a and b are one existing directory by device and inode.
func sameDir(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	return err == nil && os.SameFile(ia, ib)
}

// TestVCSCmdRefusalReadsTheEnvironmentGitStartsWith pins the exemption, and the commit
// rule behind it, to the environment the child starts with: GIT_DIR or its siblings, set
// by os\with_env or inherited, move git's repository off the directory it runs in, so a
// commit run from a scratch repository can land on the job's.
func TestVCSCmdRefusalReadsTheEnvironmentGitStartsWith(t *testing.T) {
	ctx, r, worker, wt := leaseVCSRepository(t)
	scratch := testkit.NewRepository(t, nil).Root()
	commit := []string{"commit", "-q", "--allow-empty", "-m", "done"}
	adminDir := filepath.Join(r.main, ".git", "worktrees", "lease-job")

	for name, env := range map[string][]string{
		"GIT_DIR on the job's repository":  {"GIT_DIR=" + filepath.Join(r.main, ".git")},
		"GIT_DIR relative to the scratch":  {"GIT_DIR=" + mustRel(t, scratch, filepath.Join(r.main, ".git"))},
		"GIT_WORK_TREE":                    {"GIT_WORK_TREE=" + r.main},
		"GIT_COMMON_DIR":                   {"GIT_COMMON_DIR=" + filepath.Join(r.main, ".git")},
		"GIT_INDEX_FILE":                   {"GIT_INDEX_FILE=" + filepath.Join(r.main, ".git", "index")},
		"GIT_DIR on the scratch's own dir": {"GIT_DIR=" + filepath.Join(scratch, ".git")},
		"the last GIT_DIR wins":            {"GIT_DIR=" + filepath.Join(scratch, ".git"), "GIT_DIR=" + filepath.Join(r.main, ".git")},
	} {
		require.Error(t, vcsCommandRefusal(ctx, worker, "git", commit, scratch, env), name)
	}
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", commit, scratch, []string{"HOME=/tmp"}), "an environment that moves nothing")
	require.NoError(t, vcsCommandRefusal(ctx, worker, "git", commit, wt, []string{"GIT_DIR=" + adminDir}), "GIT_DIR on the worker's own worktree")
	err := vcsCommandRefusal(ctx, worker, "git", commit, wt, []string{"GIT_DIR=" + filepath.Join(r.main, ".git")})
	require.Error(t, err, "GIT_DIR moves a commit run in the worker's checkout onto the primary")
	assert.Contains(t, err.Error(), "It commits in "+r.main)
}

func mustRel(t *testing.T, base, target string) string {
	t.Helper()
	rel, err := filepath.Rel(base, target)
	require.NoError(t, err)
	return rel
}

// VCSCmdRefusalExemptsOnlyAnotherRepositorySuite pins the scratch-repository
// exemption to a git operation whose site and work tree stand outside the
// job's checkout, in a repository of their own.
type VCSCmdRefusalExemptsOnlyAnotherRepositorySuite struct {
	suite.Suite
	repo    worktreeRepo
	worker  jobtypes.Job
	own     string
	scratch string
	fresh   string
}

func TestVCSCmdRefusalExemptsOnlyAnotherRepositorySuite(t *testing.T) {
	suite.Run(t, new(VCSCmdRefusalExemptsOnlyAnotherRepositorySuite))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) SetupTest() {
	_, s.repo, s.worker, s.own = leaseVCSRepository(s.T())
	s.scratch = testkit.NewRepository(s.T(), nil).Root()
	s.fresh = testkit.NewRepository(s.T(), nil).Root()
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) run(dir string, env []string, args ...string) error {
	return vcsCommandRefusal(s.T().Context(), s.worker, "git", args, dir, env)
}

// scratchGit points git at the scratch repository from wherever it runs.
func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) scratchGit() string {
	return "--git-dir=" + filepath.Join(s.scratch, ".git")
}

// sub is a submodule of the scratch repository inside the worker's checkout.
func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) sub() string {
	s.repo.git(s.own, "-c", "protocol.file.allow=always", "submodule", "add", "-q", s.scratch, "sub")
	return filepath.Join(s.own, "sub")
}

// nested is a repository of its own inside the worker's checkout.
func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) nested() string {
	nested := filepath.Join(s.own, "nested")
	s.repo.git(s.own, "init", "-q", nested)
	return nested
}

// With --git-dir on another repository, git takes the job's checkout as the
// work tree, so a clean there wipes the job's files.
func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACleanThroughGitDirIsRefused() {
	s.Error(s.run(s.own, nil, s.scratchGit(), "clean", "-fdx"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACheckoutThroughGitDirIsRefused() {
	s.Error(s.run(s.own, nil, s.scratchGit(), "checkout", "--", "."))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACommitThroughGitDirIsRefused() {
	s.Error(s.run(s.own, nil, s.scratchGit(), "commit", "-m", "done"))
}

// A submodule or nested repository in the checkout holds the job's files
// under another git directory.
func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACleanInASubmoduleIsRefused() {
	s.Error(s.run(s.sub(), nil, "clean", "-fdx"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACommitInASubmoduleIsRefused() {
	s.Error(s.run(s.sub(), nil, "commit", "-m", "done"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACommitDashCANestedRepositoryIsRefused() {
	s.Error(s.run(s.own, nil, "-C", s.nested(), "commit", "-m", "done"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACheckoutInANestedRepositoryIsRefused() {
	s.Error(s.run(s.nested(), nil, "checkout", "--", "."))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACleanWithGitDirOnTheScratchIsRefused() {
	s.Error(s.run(s.scratch, []string{"GIT_DIR=" + filepath.Join(s.scratch, ".git")}, "clean", "-fdx"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACleanWithGitWorkTreeOnTheJobIsRefused() {
	s.Error(s.run(s.scratch, []string{"GIT_WORK_TREE=" + s.own}, "clean", "-fdx"))
}

// core.worktree, inline or configured, moves the work tree onto the job's.
func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACleanWithCoreWorktreeInlineIsRefused() {
	s.Error(s.run(s.scratch, nil, "-c", "core.worktree="+s.own, "clean", "-fdx"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACleanWithCoreWorktreeConfiguredIsRefused() {
	moved := testkit.NewRepository(s.T(), nil)
	moved.Git("config", "core.worktree", s.own)
	s.Error(s.run(moved.Root(), nil, "clean", "-fdx"))
}

// A push writes to a remote, which may be the job's repository.
func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestAPushFromAScratchRepositoryIsRefused() {
	s.Error(s.run(s.scratch, nil, "push", s.repo.main, "HEAD:main"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestAWorktreeRemoveInAScratchRepositoryIsRefused() {
	linked := filepath.Join(s.T().TempDir(), "linked")
	s.repo.git(s.fresh, "worktree", "add", "-q", "--detach", linked)
	s.Error(s.run(s.fresh, nil, "worktree", "remove", "--force", linked))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestAWorktreeAddOnABranchInAScratchRepositoryIsRefused() {
	s.Error(s.run(s.fresh, nil, "worktree", "add", "-q", filepath.Join(s.T().TempDir(), "linked")))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestAWorktreePruneInAScratchRepositoryIsRefused() {
	s.Error(s.run(s.fresh, nil, "worktree", "prune"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACommitInAScratchRepositoryPasses() {
	s.NoError(s.run(s.fresh, nil, "commit", "-q", "--allow-empty", "-m", "done"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestACleanInAScratchRepositoryPasses() {
	s.NoError(s.run(s.scratch, nil, "clean", "-fdx"))
}

func (s *VCSCmdRefusalExemptsOnlyAnotherRepositorySuite) TestAResetDashCAScratchRepositoryPasses() {
	s.NoError(s.run(s.own, nil, "-C", s.fresh, "reset", "--hard"))
}

// TestUndeclaredLeaseRepairsReadsGitsSubcommand pins that an unenrolled session's git
// reads are recognized past git's global options, and that no option turns a write, or a
// word an inline alias defines, into one.
func TestUndeclaredLeaseRepairsReadsGitsSubcommand(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]bool{
		"git status":                     true,
		"git -C ../other status --short": true,
		"git --no-pager log -3":          true,
		"git -c color.ui=never diff":     true,
		"git -C . commit -m x":           false,
		"git -c alias.st=commit st":      false,
		"git -c alias.status=x status":   false,
	} {
		assert.Equal(t, want, undeclaredLeaseRepairs(command), "%q", command)
	}
}

// The readers with a spelling that writes are read past it: sed only while it prints line
// ranges, find without an action that deletes or runs, and any reader whose output a
// redirect sends into a file is a writer.
func TestUndeclaredLeaseRepairsReadsPastWritingSpellings(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]bool{
		"sed -n 1,5p x":                 true,
		"sed -n '12,40p;$p' x y":        true,
		"sed -ne 3q x":                  true,
		"sed -n -e 1,5p -e 9p x":        true,
		"sed -i s/a/b/ x":               false,
		"sed -n -i.bak 1p x":            false,
		"sed --in-place 1p x":           false,
		"sed -n '1w out' x":             false,
		"sed 's/a/b/e' x":               false,
		"sed -f script.sed x":           false,
		"find . -name '*.go'":           true,
		"find . -name '*.go' -delete":   false,
		"find . -exec rm {} +":          false,
		"cat x > y":                     false,
		"magus ls jobs 2>/dev/null":     true,
		"magus ls jobs > /tmp/jobs.txt": false,
	} {
		assert.Equal(t, want, undeclaredLeaseRepairs(command), "%q", command)
	}
}

// A worker whose checkout was removed while it ran reads as bound to the job the sweep
// ended, never as unbound: its work is refused with the reason and the one command that
// binds it again, and that command still runs and rebinds over the tombstone.
func TestATombstonedBindingIsRefusedUntilItRebinds(t *testing.T) {
	gone := t.TempDir()
	held := jobtypes.Job{ID: "held-job", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/held/**"}}, CheckoutRoot: gone, Registered: 1, ReportedBase: "77aa01c"}
	next := jobtypes.Job{ID: "next-job", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"internal/next/**"}}}
	ctx, root := fleetFixture(t, held, next)
	at := hookLocation(ctx, Dependencies{})
	who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	bindCaller(t, ctx, who, held.ID)
	require.NoError(t, os.RemoveAll(gone))
	_, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	b := boundJob(who, at)
	require.Equal(t, []any{held.ID, true}, []any{b.Job, b.Gone}, "the sweep tombstoned the binding")

	type outcome struct {
		Decision    verdict.Decision
		Rule, Lease string
	}
	var reason string
	judge := func(input string) outcome {
		v := Judge(ctx, Dependencies{}, Request{Input: input, Host: who.Host})
		reason = v.Reason
		return outcome{Decision: v.Decision, Rule: v.Rule, Lease: v.Lease}
	}
	refused := outcome{Decision: verdict.Deny, Rule: string(denyRuleLeaseUndeclared), Lease: held.ID}
	edit := map[string]any{"file_path": filepath.Join(root, "internal", "held", "a.go"), "old_string": "a", "new_string": "b"}
	write := hookJSON(t, map[string]any{"session_id": who.Session, "agent_id": who.Agent, "agent_type": "general-purpose", "cwd": root,
		"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": edit})

	assert.Equal(t, refused, judge(write), "a write")
	ref := verdictRef.FindString(reason)
	require.NotEmpty(t, ref, "the first firing cites its stored verdict")
	assert.Equal(t, fmt.Sprintf("magus workspace: your binding to job held-job ended when its row or its checkout was removed; `magus job exec <job>` binds you again.%smagus query ref %s", verdictRefLine, ref), reason)
	stored, err := loggedPayload(at.cacheDir, ref)
	require.NoError(t, err)
	assert.Contains(t, string(stored), "A caller whose binding ended is refused rather than read as unbound", "the rationale is in the stored verdict")
	assert.True(t, strings.HasSuffix(string(stored), "\nsee: https://eli.gladman.cc/magus/reference/rules/lease-undeclared/"), "with the rule's page")
	assert.Equal(t, refused, judge(bashCall(t, who.Session, who.Agent, "./build.sh")), "a command")
	assert.Equal(t, outcome{Decision: verdict.Advise, Rule: string(advisoryLeaseTerminal), Lease: held.ID}, judge(bashCall(t, who.Session, who.Agent, "ls")), "a reader")

	assert.NotEqual(t, verdict.Deny, judge(bashCall(t, who.Session, who.Agent, "magus job exec "+next.ID)).Decision, "the remedy")
	assert.Equal(t, jobs.Binding{Job: next.ID}, boundJob(who, at), "the exec rebinds over the tombstone")
	assert.Equal(t, outcome{Decision: verdict.Defer, Rule: "", Lease: next.ID}, judge(bashCall(t, who.Session, who.Agent, "ls")))
}

// A holder whose job an apply widens from the orchestrator's checkout keeps its binding,
// running or exited: the wider paths are its follow-up, and the sweeps the next reads run
// leave the record alone, so its next write in its own checkout is graded under its job.
func TestAWideningApplyKeepsTheHoldersBinding(t *testing.T) {
	for _, state := range []jobtypes.State{jobtypes.StateRunning, jobtypes.StateExited} {
		t.Run(string(state), func(t *testing.T) {
			ctx, session := fleetFixture(t)
			own := t.TempDir()
			for _, dir := range []string{session, own} {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "std"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
			}
			store := openTestStore(ctx)
			_, err := store.Update(ctx, "held-job", func(cur *jobtypes.Job) {
				*cur = jobtypes.Job{ID: "held-job", Agent: jobtypes.Instructed("widen me"), Paths: jobtypes.Paths{Write: []string{"std/*.go"}}, State: state,
					Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1, CheckoutRoot: own}
			})
			require.NoError(t, err)
			_, err = store.RecordWorktree(ctx, "held-job", jobtypes.Worktree{Root: own, Source: session})
			require.NoError(t, err)
			who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
			bindCaller(t, ctx, who, "held-job")

			widen := jobtypes.Declaration{Schema: jobtypes.Schema{Version: jobtypes.APIVersion}, ID: "held-job", Agent: jobtypes.Instructed("widen me"),
				Checkpoint: "rev-a", Paths: jobtypes.Paths{Write: []string{"std/*.go", "cmd/*.go"}},
				Postconditions: []jobtypes.Postcondition{{ID: "done", Kind: jobtypes.PostconditionKindPaths, Expect: jobtypes.ExpectChanged, Paths: []string{"cmd/*.go"}}}}
			_, err = jobs.Apply(ctx, store, []jobtypes.Declaration{widen}, config.Jobs{}, nil, nil, false)
			require.NoError(t, err)
			_, err = store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
			require.NoError(t, err)

			at := hookLocation(ctx, Dependencies{})
			assert.Equal(t, jobs.Binding{Job: "held-job"}, boundJob(who, at), "the widening keeps the binding")
			edit := map[string]any{"file_path": filepath.Join(own, "cmd", "main.go"), "old_string": "a", "new_string": "b"}
			write := hookJSON(t, map[string]any{"session_id": who.Session, "agent_id": who.Agent, "agent_type": "general-purpose", "cwd": own,
				"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": edit})
			v := Judge(ctx, Dependencies{}, Request{Input: write, Host: who.Host})
			assert.Equal(t, []string{"held-job", ""}, []string{v.Lease, v.Rule}, "the holder's write to a widened path: %s", v.Reason)
		})
	}
}

// A refusal for an ended binding names `job exec` as the way back, so every spelling of
// that command a worker types runs, as does reading the stored verdict the refusal cites.
func TestATombstonedBindingAllowsTheFixItNames(t *testing.T) {
	gone := t.TempDir()
	held := jobtypes.Job{ID: "held-job", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/held/**"}}, CheckoutRoot: gone, Registered: 1, ReportedBase: "77aa01c"}
	ctx, root := fleetFixture(t, held)
	at := hookLocation(ctx, Dependencies{})
	who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	bindCaller(t, ctx, who, held.ID)
	require.NoError(t, os.RemoveAll(gone))
	_, err := jobs.NewStore(at.jobs()).List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	b := boundJob(who, at)
	require.Equal(t, []any{held.ID, true}, []any{b.Job, b.Gone}, "the sweep tombstoned the binding")

	client := func(script string) string {
		return hookJSON(t, map[string]any{"session_id": who.Session, "agent_id": who.Agent, "agent_type": "general-purpose", "cwd": root,
			"hook_event_name": "PreToolUse", "tool_name": "mcp__magus__client", "tool_input": map[string]any{"script": `import "magus"; ` + script}})
	}
	for name, input := range map[string]string{
		"exec":               bashCall(t, who.Session, who.Agent, "./magus job exec held-job"),
		"exec under --root":  bashCall(t, who.Session, who.Agent, fmt.Sprintf("./magus --root %s job exec held-job", root)),
		"exec after cd":      bashCall(t, who.Session, who.Agent, fmt.Sprintf("cd %s && ./magus --root %s job exec held-job", root, root)),
		"exec silenced":      bashCall(t, who.Session, who.Agent, fmt.Sprintf("./magus -s --root %s job exec held-job", root)),
		"the stored verdict": bashCall(t, who.Session, who.Agent, "./magus query ref grd94c475825232117d"),
		"the job's terms":    bashCall(t, who.Session, who.Agent, "./magus describe job held-job"),
		"client exec":        client(`magus\cmd("job", args: ["exec", "held-job"]);`),
		"exec by path":       bashCall(t, who.Session, who.Agent, fmt.Sprintf("%s/magus --root %s job exec held-job", root, root)),
		"exec under baggage": bashCall(t, who.Session, who.Agent, "BAGGAGE=magus.lease=held-job ./magus job exec held-job"),
		"exec running work":  bashCall(t, who.Session, who.Agent, "./magus job exec held-job -- ./magus describe job held-job"),
		"exec with stdin":    bashCall(t, who.Session, who.Agent, "./magus job exec held-job --stdin <<'EOF'\n{}\nEOF"),
		"exec then describe": bashCall(t, who.Session, who.Agent, "./magus job exec held-job && ./magus describe job held-job"),
		"exec through bash":  bashCall(t, who.Session, who.Agent, `bash -c "./magus job exec held-job"`),
		"verdict after cd":   bashCall(t, who.Session, who.Agent, fmt.Sprintf("cd %s && ./magus query ref grd94c475825232117d", root)),
	} {
		v := Judge(ctx, Dependencies{}, Request{Input: input, Host: who.Host})
		assert.NotEqual(t, string(denyRuleLeaseUndeclared), v.Rule, "%s: %s", name, v.Reason)
	}
}

// A binding whose row someone else removed is a tombstone, never an unbound caller, and
// the caller can still read with sed while it is refused work.
func TestABindingToARemovedRowIsATombstone(t *testing.T) {
	held := jobtypes.Job{ID: "held-job", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/held/**"}}, Registered: 1}
	ctx, _ := fleetFixture(t, held)
	at := hookLocation(ctx, Dependencies{})
	who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	bindCaller(t, ctx, who, held.ID)
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
	_, err := store.Delete(t.Context(), held.ID, true)
	require.NoError(t, err)
	_, err = store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)

	b := boundJob(who, at)
	assert.Equal(t, []any{held.ID, true}, []any{b.Job, b.Gone}, "the sweep tombstoned the binding")
	// sed-in-place lowered, so the line reaches the binding's own refusal.
	judge := func(command string) verdict.Judgment {
		return Judge(ctx, advising(Dependencies{}, string(denyRuleSedInPlace)), Request{Input: bashCall(t, who.Session, who.Agent, command), Host: who.Host})
	}
	assert.NotEqual(t, verdict.Deny, judge("sed -n 1,5p x").Decision, "a read")
	assert.Equal(t, string(denyRuleLeaseUndeclared), judge("sed -i s/a/b/ x").Rule, "sed in place is work")
	assert.Equal(t, string(denyRuleLeaseUndeclared), judge("./build.sh").Rule, "work")
}

// TestDenyLeaseScopedHarnessSeesPastGlobalFlags pins the two bypasses the harness rule had:
// a global flag's value read as the subcommand (`--root .`), and a single-dash word holding
// an h read as -h (`-o=template=hi`, `-root=/home/x`, `-cache-dir`), which exempted the call
// as a help request.
func TestDenyLeaseScopedHarnessSeesPastGlobalFlags(t *testing.T) {
	for _, command := range []string{
		"magus agent harness install",
		"magus --root . agent harness install",
		"magus -C /repo agent harness install",
		"magus -o=template=hi agent harness install",
		"magus -root=/home/x agent harness install",
		"magus -cache-dir /tmp/c agent harness install",
		"magus -j 4 --tee /tmp/out -s agent harness install --id x",
	} {
		assert.NotEmpty(t, denyLeaseScopedHarness(t.Context(), Dependencies{}, "wave/a", command), "%q", command)
	}
	for _, command := range []string{
		"magus agent harness install --help",
		"magus agent harness install -h",
		"magus -help agent harness install",
		"magus agent harness verify",
		"magus describe harness claude-code",
		"magus --root agent harness",
	} {
		assert.Empty(t, denyLeaseScopedHarness(t.Context(), Dependencies{}, "wave/a", command), "%q", command)
	}
}

// TestHasFlagReadsOnlyARealShortFlag pins the POSIX reading every rule shares: a short flag
// is bare or in a cluster of letters, a cluster's non-letter tail is a value, and a word
// holding `=` is one flag with its value.
func TestHasFlagReadsOnlyARealShortFlag(t *testing.T) {
	for args, want := range map[string]bool{
		"-h":             true,
		"-rh":            true,
		"-i.bak":         false, // asked for h; the i form is below
		"-o=template=hi": false,
		"-root=/home/x":  false,
		"--help":         true,
		"--help=true":    true,
		"-- -h":          false,
		"file -xh":       true,
	} {
		assert.Equal(t, want, hasFlag(strings.Fields(args), 'h', "help"), "%q", args)
	}
	assert.True(t, hasFlag([]string{"-i.bak"}, 'i', "in-place"), "a cluster's suffix is its value")
	assert.True(t, hasFlag([]string{"-pi.bak", "-e", "s/a/b/"}, 'i', "in-place"))
	assert.False(t, hasFlag([]string{"-e=i"}, 'i', ""), "a word with = carries no short flag")
}

// TestDenyLeaseScopedRebind pins the rebind rule: under a bound lease, the commands that
// rewrite who the caller is, or what its row says, are refused with the actor named.
func TestDenyLeaseScopedRebind(t *testing.T) {
	ctx, _ := fleetFixture(t, narrowLease())
	me := narrowLease().ID

	for command, what := range map[string]string{
		"magus job exec harness/other":                               "take the lease on another job",
		"./magus job exec harness/other":                             "take the lease on another job",
		"magus -s job exec harness/other":                            "take the lease on another job",
		"magus --root /tmp/x job exec harness/other":                 "take the lease on another job",
		"magus job exec -o json harness/other":                       "take the lease on another job",
		"magus job reap harness/other":                               "verify a job",
		"magus job fork":                                             "declare a job",
		"client op=clear":                                            "drop every job",
		"client op=unread":                                           "cannot read",
		"client op=put id=harness/other paths.write=**":              "is outside lease harness/lease-scoped-deny's tree",
		"client op=register id=harness/other":                        "write another job",
		"client op=put id=harness/lease-scoped-deny paths.write=**":  "rewrite the job it holds",
		"client op=put id=harness/lease-scoped-deny read_only=false": "rewrite the job it holds",
	} {
		reason := denyLeaseScopedRebind(ctx, Dependencies{}, me, command)
		require.NotEmpty(t, reason, "%q", command)
		assert.Contains(t, reason.Say, what, "the verdict must say what the command would do")
		assert.NotContains(t, reason.Say, "\n", "the verdict is one line")
		assert.Contains(t, reason.full(), me, "the denial must name the bound lease")
		if command == "magus job fork" {
			assert.Contains(t, reason.Say, "give the child an id", "a fork the guard cannot read is the caller's to fix")
			continue
		}
		if what == "take the lease on another job" {
			continue
		}
		assert.Contains(t, reason.Say, "ask your orchestrator to", "the verdict must name the actor")
		assert.Contains(t, reason.Why, "Report it as an unresolved risk and stop", "the rationale ends the turn")
	}
}

// A resumed worker whose first row is still in flight is told to end it,
// which it may do, rather than to stop and report.
func TestDenyLeaseScopedRebindNamesTheExitBeforeAnotherExec(t *testing.T) {
	ctx, _ := fleetFixture(t, narrowLease())
	me := narrowLease().ID

	reason := denyLeaseScopedRebind(ctx, Dependencies{}, me, "magus job exec harness/other")
	assert.Contains(t, reason.Say, fmt.Sprintf("end it first with `magus job exit %s --stdin`, then take harness/other", me))
	assert.NotContains(t, reason.Why, "Report it as an unresolved risk and stop")
}

// TestDenyLeaseScopedRebindLetsAHolderEnterBeneathIt pins the one put on another row a
// holder may make: an entry into a job forked beneath its own, which the store grades.
func TestDenyLeaseScopedRebindLetsAHolderEnterBeneathIt(t *testing.T) {
	me := narrowLease().ID
	child := jobtypes.Job{ID: me + "/child", Parent: me, Paths: jobtypes.Paths{Write: []string{"cmd/magus/x/**"}}, State: jobtypes.StateDeclared}
	ctx, _ := fleetFixture(t, narrowLease(), child)

	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me, fmt.Sprintf("client op=put id=%s enter=cmd/magus/x/a.go", child.ID)))
	for _, command := range []string{
		"client op=put id=harness/other enter=a.go",
		fmt.Sprintf("client op=put id=%s enter=cmd/magus/a.go", me),
	} {
		assert.Contains(t, denyLeaseScopedRebind(ctx, Dependencies{}, me, command).Say, "enter a job not forked beneath", "%q", command)
	}

	_, err := jobs.DecodePut(map[string]any{"op": "fork", "id": child.ID, "enter": "cmd/magus/x/a.go", "paths": map[string]any{"write": "**"}})
	assert.ErrorContains(t, err, "paths.write does not belong beside it", "an entry carries nothing else for the store to apply")
}

// TestDenyLeaseScopedRebindStaysQuiet covers every silence. A read is not a rebind, an
// unbound caller is the party that writes rows, and `op=exec` is the worker's own
// procedure, demanded by the checkpoint denial on a file write.
func TestDenyLeaseScopedRebindStaysQuiet(t *testing.T) {
	ctx, _ := fleetFixture(t, narrowLease())
	me := narrowLease().ID

	for name, command := range map[string]string{
		"an exec naming no job":             "magus job exec",
		"reading the plan":                  "magus ls jobs",
		"reading one row":                   "magus describe job harness/lease-scoped-deny",
		"recording its own base":            "client op=register id=harness/lease-scoped-deny reported_base=abc123",
		"a client script with no job write": "client",
		"an unrelated magus verb":           "magus run go-build .",
		"a lease id in an argument":         "magus query \"job exec\"",
	} {
		assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me, command), name)
	}

	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, "", "magus job exec harness/other"),
		"an unbound caller is the orchestrator or the person, and they are who writes rows")
}

// TestJobToolRebindLetsAWritePathBeGivenBack pins the one fork a bound caller may make:
// giving a declaration back. The direction is what the guard judges; whether a particular
// shrink is legitimate belongs to the store.
func TestJobToolRebindLetsAWritePathBeGivenBack(t *testing.T) {
	wide := narrowLease()
	wide.Paths.Write = []string{"cmd/magus/**", "internal/hint/**"}
	ctx, _ := fleetFixture(t, wide)

	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, wide.ID,
		fmt.Sprintf("client op=put id=%s paths.write=cmd/magus/**", wide.ID)),
		"dropping one of its own declarations cannot widen a role")

	assert.NotEmpty(t, denyLeaseScopedRebind(ctx, Dependencies{}, wide.ID,
		fmt.Sprintf("client op=put id=%s paths.write=cmd/magus/**,internal/hint/**,docs/**", wide.ID)),
		"adding a declaration is a widen however it is spelled")

	assert.NotEmpty(t, denyLeaseScopedRebind(ctx, Dependencies{}, wide.ID,
		fmt.Sprintf("client op=put id=%s paths.write=cmd/**", wide.ID)),
		"a pattern that happens to cover less is not a shrink this rule will try to prove")

	assert.NotEmpty(t, denyLeaseScopedRebind(ctx, Dependencies{}, wide.ID,
		fmt.Sprintf("client op=put id=%s paths.write=cmd/magus/** validation=magus affected ci", wide.ID)),
		"a shrink carrying another field is not a shrink")

	assert.NotEmpty(t, denyLeaseScopedRebind(ctx, Dependencies{}, wide.ID,
		fmt.Sprintf("client op=put id=%s paths.write=cmd/magus/** checkpoint=deadbeef", wide.ID)),
		"the checkpoint is the base this lease's work is graded against, and giving a path back is not cover for moving it")

	assert.NotEmpty(t, denyLeaseScopedRebind(ctx, Dependencies{}, wide.ID,
		fmt.Sprintf("client op=put id=%s paths.write=cmd/magus/** owned_paths=cmd/magus/**", wide.ID)),
		"a key the store does not know is not a shrink either")
}

// childFleet is a lease with a child already forked beneath it, beside another row, and a
// store that writes as the lease: the checkout a worker took its own job in.
func childFleet(t *testing.T, readOnly bool) (context.Context, jobtypes.Job, *jobs.Store) {
	t.Helper()
	me := narrowLease()
	me.ReadOnly = readOnly
	if readOnly {
		me.Paths.Write = nil
	}
	scout := jobtypes.Job{ID: me.ID + "/scout", Parent: me.ID, ReadOnly: true, State: jobtypes.StateExited}
	other := jobtypes.Job{ID: "harness/other", Paths: jobtypes.Paths{Write: []string{"docs/**"}}, State: jobtypes.StateRunning}
	ctx, root := fleetFixture(t, me, scout, other)
	location, _ := ctx.Value(locationKey{}).(location)
	unbound := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: location.cacheDir, Root: root, Actor: &jobtypes.Actor{}})
	require.NoError(t, unbound.Bind(jobs.Caller{}, me.ID))
	bound := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: location.cacheDir, Root: root, Actor: &jobtypes.Actor{Lease: me.ID}})
	return ctx, me, bound
}

// TestDenyLeaseScopedRebindHandsAChildToTheStore pins U0 of the orchestration topology
// plan: a bound caller forks a child of its own lease and waits on its own descendant, and
// the store alone grades the child's boundary, so a widening child meets one refusal.
func TestDenyLeaseScopedRebindHandsAChildToTheStore(t *testing.T) {
	ctx, me, bound := childFleet(t, true)

	for _, command := range []string{
		fmt.Sprintf("magus job fork %s/research --parent %s --read-only --instructions 'read the store'", me.ID, me.ID),
		fmt.Sprintf("./magus job fork --parent=%s %s/research --read-only", me.ID, me.ID),
		fmt.Sprintf("client op=put id=%s/research parent=%s read_only=true", me.ID, me.ID),
		fmt.Sprintf(`magus job fork --stdin <<'EOF'
{"api_version": %q, "id": "%s/research", "parent": "%s", "read_only": true}
EOF`, string(jobtypes.APIVersion), me.ID, me.ID),
		fmt.Sprintf("magus job reap %s/scout", me.ID),
		fmt.Sprintf("magus job fork %s/wide --parent %s --write-paths docs/**", me.ID, me.ID),
	} {
		assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, command), "%q", command)
	}

	_, err := bound.Update(t.Context(), me.ID+"/research", func(u *jobtypes.Job) {
		*u = jobtypes.Job{ID: me.ID + "/research", Parent: me.ID, ReadOnly: true, State: jobtypes.StateDeclared}
	})
	require.NoError(t, err, "the child the guard passed is one the store accepts")

	_, err = bound.Update(t.Context(), me.ID+"/wide", func(u *jobtypes.Job) {
		*u = jobtypes.Job{ID: me.ID + "/wide", Parent: me.ID, Paths: jobtypes.Paths{Write: []string{"docs/**"}}, State: jobtypes.StateDeclared}
	})
	var refused *jobtypes.RefusedError
	require.ErrorAs(t, err, &refused, "the store is the one refusal for a child reaching past its parent")
	assert.Contains(t, refused.Verdict.Reason, "paths its parent owns")
}

// TestDenyLeaseScopedRebindRefusesWhatIsNotAChild: every fork that is not a new child of
// the caller's own lease, and every wait off its own tree, stays refused, and a refusal
// naming another parent carries the store's own sentence.
func TestDenyLeaseScopedRebindRefusesWhatIsNotAChild(t *testing.T) {
	ctx, me, bound := childFleet(t, false)
	other := "harness/other"

	for command, what := range map[string]string{
		fmt.Sprintf("magus job fork %s/x --parent %s --read-only", me.ID, other):    fmt.Sprintf("must name %s as its parent", me.ID),
		fmt.Sprintf("magus job fork %s/x --read-only", me.ID):                       fmt.Sprintf("must name %s as its parent", me.ID),
		fmt.Sprintf("client op=put id=%s/x parent=%s read_only=true", me.ID, other): fmt.Sprintf("must name %s as its parent", me.ID),
		fmt.Sprintf("magus job fork %s --parent %s --read-only", other, me.ID):      "already exists",
		fmt.Sprintf("magus job fork %s --parent %s", me.ID, me.ID):                  "rewrite the job it holds",
		fmt.Sprintf("magus job fork %s/x --parent %s", me.ID, me.ID):                "can write anywhere",
		"magus job fork --stdin < job.json":                                         "cannot read",
		fmt.Sprintf(`magus job fork --stdin <<EOF
{"id": "$ID", "parent": "%s"}
EOF`, me.ID): "cannot read",
		"magus job reap " + other: "verify a job",
		"magus job reap " + me.ID: "verify a job",
	} {
		reason := denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, command)
		require.NotEmpty(t, reason, "%q", command)
		assert.Contains(t, reason.full(), what, "%q", command)
	}

	_, err := bound.Update(t.Context(), me.ID+"/x", func(u *jobtypes.Job) {
		*u = jobtypes.Job{ID: me.ID + "/x", Parent: other, ReadOnly: true, State: jobtypes.StateDeclared}
	})
	var refused *jobtypes.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Verdict.Reason, fmt.Sprintf("must name %s as its parent", me.ID), "the guard and the store say the same thing")
}

// TestDenyLeaseScopedRebindGradesTheChildWhereTheStoreCannot: a worker the hook identified
// in a checkout bound to nobody writes to a store that grades nothing, so only a child
// that can widen nothing passes.
func TestDenyLeaseScopedRebindGradesTheChildWhereTheStoreCannot(t *testing.T) {
	me := narrowLease()
	ctx, _ := fleetFixture(t, me)

	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID,
		fmt.Sprintf("magus job fork %s/scout --parent %s --read-only --model opus", me.ID, me.ID)))
	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID,
		fmt.Sprintf("magus job fork %s/scout --parent %s --read-only --checkout /w/scout", me.ID, me.ID)),
		"the checkout a child works in grants it nothing")
	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID,
		fmt.Sprintf(`magus job fork --stdin <<'EOF'
{"api_version": "safetyscissors.job/v1alpha1", "id": "%s/probe", "parent": "%s", "read_only": true, "check": {"target": "", "script": "probe.buzz"}}
EOF`, me.ID, me.ID)),
		"a script check grants nothing, and it is how a read-only scout passes job reap")
	for _, command := range []string{
		fmt.Sprintf("magus job fork %s/wide --parent %s --write-paths cmd/magus/**", me.ID, me.ID),
		fmt.Sprintf("magus job fork %s/scout --parent %s --read-only --read-paths **", me.ID, me.ID),
		fmt.Sprintf("client op=put id=%s/scout parent=%s read_only=true state=pass", me.ID, me.ID),
		fmt.Sprintf(`magus job fork --stdin <<'EOF'
{"api_version": "safetyscissors.job/v1alpha1", "id": "%s/probe", "parent": "%s", "read_only": true, "check": {"target": "go-test", "project": "."}}
EOF`, me.ID, me.ID),
	} {
		assert.Contains(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, command).Say, "nothing would grade", "%q", command)
	}
}

// A line that runs magus under the worker's own BAGGAGE writes the store as that lease,
// which grades the child against the worker's row, so its writing child is the store's to
// judge. Another lease's BAGGAGE grades nothing against this one.
func TestDenyLeaseScopedRebindLetsTheStoreGradeALineCarryingTheLease(t *testing.T) {
	me := narrowLease()
	ctx, _ := fleetFixture(t, me)
	t.Setenv(recorder.EnvBaggage, "")
	fork := fmt.Sprintf("magus job fork %s/impl --parent %s --write-paths %s --check 'test .'", me.ID, me.ID, me.Paths.Write[0])

	for _, line := range []string{
		fmt.Sprintf("export BAGGAGE=%s=%s; %s", recorder.BaggageLease, me.ID, fork),
		fmt.Sprintf("BAGGAGE=%s=%s %s", recorder.BaggageLease, me.ID, fork),
	} {
		assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, line), "%q", line)
	}
	other := fmt.Sprintf("export BAGGAGE=%s=elsewhere; %s", recorder.BaggageLease, fork)
	assert.Contains(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, other).Say, "nothing would grade")

	t.Setenv(recorder.EnvBaggage, fmt.Sprintf("%s=%s", recorder.BaggageLease, me.ID))
	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, fork), "the session's own BAGGAGE is what the line starts with")
}

// `job exec --timeout <d> -- <cmd>` takes no job: it is the bounded run other rules send a
// holder to, so it passes under the holder's own lease and is refused only when the line's
// BAGGAGE would hand the command to another one.
func TestDenyLeaseScopedRebindLetsAHolderBoundItsOwnRun(t *testing.T) {
	me := narrowLease()
	ctx, _ := fleetFixture(t, me)
	t.Setenv(recorder.EnvBaggage, "")
	const bounded = "magus job exec --timeout 1m -- true"

	for _, line := range []string{
		bounded,
		"./magus job exec --timeout 20m -- ./magus run go-test . -- -run TestX",
		fmt.Sprintf("BAGGAGE=%s=%s %s", recorder.BaggageLease, me.ID, bounded),
	} {
		assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, line), "%q", line)
	}

	other := denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, "export BAGGAGE="+recorder.BaggageLease+"=elsewhere; "+bounded)
	require.True(t, other.refused())
	assert.Contains(t, other.Say, "owned by lease elsewhere")
	assert.Contains(t, other.Say, fmt.Sprintf("BAGGAGE=%s=%s", recorder.BaggageLease, me.ID), "the remedy is the holder's own")
	assert.Contains(t, denyLeaseScopedRebind(ctx, Dependencies{}, me.ID, "magus job exec --timeout 1m harness/other").Say,
		"take the lease on another job", "a job operand is still a take")
}

// TestActingLeaseStandingSeparatesTheThreeAnswers is what the undeclared and terminal
// rules are built on: "not declared" and "could not be read" are different facts, and only
// the first is the caller's mistake.
func TestActingLeaseStandingSeparatesTheThreeAnswers(t *testing.T) {
	done := narrowLease()
	done.ID, done.State = "harness/finished", jobtypes.StatePass
	ctx, _ := fleetFixture(t, narrowLease(), done)

	live := actingLeaseStanding(ctx, Dependencies{}, narrowLease().ID)
	assert.True(t, live.readable)
	assert.True(t, live.declared)
	assert.False(t, live.terminal(), "a running row is not terminal")

	finished := actingLeaseStanding(ctx, Dependencies{}, done.ID)
	assert.True(t, finished.declared)
	assert.True(t, finished.terminal())

	absent := actingLeaseStanding(ctx, Dependencies{}, "harness/typo")
	assert.True(t, absent.readable, "the store answered; it just does not carry that id")
	assert.False(t, absent.declared)

	nowhere := context.WithValue(t.Context(), locationKey{}, location{})
	assert.False(t, actingLeaseStanding(nowhere, Dependencies{}, narrowLease().ID).readable,
		"no workspace is a rule the guard cannot evaluate, not an undeclared id")
	assert.False(t, actingLeaseStanding(ctx, Dependencies{}, "").readable, "no lease is nothing to look up")
}

// TestIsGateCommandIgnoresTheReportingForms pins the carve-out the structural breadcrumb
// test found: these print what the gate WOULD do and run no target, so neither the deny
// nor the cost advisory has anything to say about them. `magus affected ci --plan` is a
// command magus itself serves as a next step.
func TestIsGateCommandIgnoresTheReportingForms(t *testing.T) {
	for _, args := range [][]string{
		{"affected", "ci", "--plan"},
		{"affected", "ci", "--impact"},
		{"affected", "--explain", "docs", "ci"},
		{"run", "ci", ".", "--dry-run"},
	} {
		assert.False(t, isGateCommand(args), "%v prints a report and runs nothing", args)
	}
	assert.True(t, isGateCommand([]string{"affected", "ci", "--no-default-charms"}),
		"the gate itself still is the gate")
}

// TestJobToolRebindIsSilentWhenTheStoreCannotAnswer: the rule read the acting lease's
// LIVE row, which is absent for a terminal row and for an unreadable store alike, so a
// session writing its OWN finished row was refused with a reason naming somebody else's,
// in the same verdict that says the lease-scoped denials are not running for it.
func TestJobToolRebindIsSilentWhenTheStoreCannotAnswer(t *testing.T) {
	done := narrowLease()
	done.State = jobtypes.StatePass
	ctx, _ := fleetFixture(t, done)

	assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, done.ID,
		fmt.Sprintf("client op=put id=%s paths.write=**", done.ID)),
		"a terminal row has no boundary left, so naming another lease's row would be false")

	nowhere := context.WithValue(t.Context(), locationKey{}, location{})
	assert.Empty(t, denyLeaseScopedRebind(nowhere, Dependencies{}, done.ID, "client op=put id="+done.ID),
		"a store the guard cannot read leaves nothing to judge against")
}

// TestDenyLeaseScopedRebindLetsAHolderFinishItsBootstrap pins two refusals that had no
// boundary behind them, both reported by workers that could not complete their own setup.
//
// Re-binding the id already bound is the bootstrap run twice, and the grading schema is a
// read: a holder denied it writes its result from memory, which is the failure the typed
// result exists to prevent. Binding a DIFFERENT lease is still refused, in the words it
// always used.
func TestDenyLeaseScopedRebindLetsAHolderFinishItsBootstrap(t *testing.T) {
	ctx, _ := fleetFixture(t, narrowLease())
	id := narrowLease().ID

	for _, command := range []string{
		"./magus job exec " + id,
		"./magus job reap --schema",
		"./magus job reap --help",
		"./magus job fork --schema",
	} {
		assert.Empty(t, denyLeaseScopedRebind(ctx, Dependencies{}, id, command),
			"%q asserts a binding the holder already has, or prints a contract; neither writes a row", command)
	}

	for _, command := range []string{
		"./magus job exec harness/other",
		"./magus job reap --state pass",
	} {
		reason := denyLeaseScopedRebind(ctx, Dependencies{}, id, command)
		require.NotEmpty(t, reason, "%q still moves a row", command)
		assert.Contains(t, reason.Say, id, "the verdict must say who magus thinks is calling")
	}
}

// writePathFleet is the plan the write-path rule is graded against: the acting worker, and
// a sibling whose tree every write below aims at.
func writePathFleet() []jobtypes.Job {
	return []jobtypes.Job{
		{
			ID:         "lease-a",
			Agent:      jobtypes.Instructed("own the ledger store"),
			Paths:      jobtypes.Paths{Write: []string{"internal/ledger"}},
			State:      jobtypes.StateRunning,
			Registered: 1,
		},
		{
			ID:    "lease-b",
			Agent: jobtypes.Instructed("grade writes in the guard"),
			Paths: jobtypes.Paths{
				Write: []string{"cmd/magus"},
				Deny:  []string{"cmd/magus/gen"},
			},
			State:      jobtypes.StateRunning,
			Registered: 1,
		},
	}
}

// TestDenyWriteOutsideLeaseCatchesEveryWriterForm pins the gap this rule closed: the
// boundary was enforced only where a host reported a path, so every spelling below reached
// a sibling's tree unjudged while the identical editor write was refused.
//
// Each row asserts BOTH the shell line and the file write, and that they refuse in the SAME
// words. A rule that lands on one and not the other is exactly how the gap happened, and a reason that
// drifts between them teaches two different lessons for one mistake.
func TestDenyWriteOutsideLeaseCatchesEveryWriterForm(t *testing.T) {
	ctx, root := fleetFixture(t, writePathFleet()...)

	// Whether withoutLeaseAge blanked anything at all. Not every row renders an age (a
	// path the acting lease's own row DENIES names no owner), but if no row does, the
	// normalizer has silently become the identity function and this table has quietly
	// reverted to the clock-flaky comparison it was written to replace.
	normalized := false

	for _, tc := range []struct {
		command string
		path    string
	}{
		{`printf "\n" >> internal/ledger/store.go`, "internal/ledger/store.go"},
		{"echo x > internal/ledger/store.go", "internal/ledger/store.go"},
		{"echo x >| internal/ledger/store.go", "internal/ledger/store.go"},
		{"echo x &> internal/ledger/store.go", "internal/ledger/store.go"},
		{"echo x >& internal/ledger/store.go", "internal/ledger/store.go"},
		{"exec 3<> internal/ledger/store.go", "internal/ledger/store.go"},
		{"echo x | tee internal/ledger/store.go", "internal/ledger/store.go"},
		{"sed -i 's/a/b/' internal/ledger/store.go", "internal/ledger/store.go"},
		{"cp foo internal/ledger/store.go", "internal/ledger/store.go"},
		{"mv /tmp/x internal/ledger/store.go", "internal/ledger/store.go"},
		{"install -m 644 f internal/ledger/store.go", "internal/ledger/store.go"},
		{"dd of=internal/ledger/store.go", "internal/ledger/store.go"},
		{"ln -sf /dev/null internal/ledger/store.go", "internal/ledger/store.go"},
		{"touch internal/ledger/store.go", "internal/ledger/store.go"},
		{"truncate -s 0 internal/ledger/store.go", "internal/ledger/store.go"},
		{"chmod 600 internal/ledger/store.go", "internal/ledger/store.go"},
		{"chown me internal/ledger/store.go", "internal/ledger/store.go"},
		{"sort -o internal/ledger/store.go f", "internal/ledger/store.go"},
		{`awk '{print > "internal/ledger/store.go"}' f`, "internal/ledger/store.go"},
		{`python3 -c "open('internal/ledger/store.go','a').write(line)"`, "internal/ledger/store.go"},
		{"rm -rf internal/ledger", "internal/ledger"},
		{"find internal/ledger -delete", "internal/ledger"},
		{"sh -c 'echo x > internal/ledger/store.go'", "internal/ledger/store.go"},
		{"bash -c 'rm internal/ledger/store.go'", "internal/ledger/store.go"},
		{"eval 'echo x > internal/ledger/store.go'", "internal/ledger/store.go"},
		{"sudo sh -c 'echo x >| internal/ledger/store.go'", "internal/ledger/store.go"},

		// A path the acting lease's OWN row denies, which is the other half of a boundary.
		{"echo x > cmd/magus/gen/cli_flags.go", "cmd/magus/gen/cli_flags.go"},

		// An interpreter fed by a heredoc, which reached a sibling's tree unjudged: the
		// script is the heredoc body, so a walk of the arguments alone never saw the path.
		{"python3 - <<'PY'\nopen('internal/ledger/store.go','w').write(out)\nPY", "internal/ledger/store.go"},
		{"python3 -c \"open('internal/ledger/store.go','w').write(out)\"", "internal/ledger/store.go"},
	} {
		onCommand := denyWriteOutsideLease(ctx, Dependencies{}, "lease-b", tc.command)
		require.NotEmpty(t, onCommand,
			"the shell-command rules passed %q, which writes outside the acting lease's write paths.\n"+
				"A boundary enforced only where the host reports a PATH is one a shell line walks straight through, and that is the gap this table exists to catch. If you taught a rule a new writer spelling, teach writeTargetCandidates about it too.",
			tc.command)

		onPath := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, tc.path))
		require.Equal(t, verdict.Deny, onPath.Decision,
			"the file-write rules passed %s, so this row is no longer testing two rule sets against one another", tc.path)
		normalized = normalized || leaseAge.MatchString(onPath.Reason)
		assert.Equal(t, withoutLeaseAge(onPath.Reason), withoutLeaseAge(onCommand),
			"the two rule sets refused %q in DIFFERENT words.\n"+
				"It is one mistake however it is spelled, so it gets one explanation. The shell-command rules are meant to call gradeLeasedWrite, the file-write rules' own grader; a difference here means something re-decided the verdict instead of reusing it, and the two will drift from now on.",
			tc.command)
	}

	assert.True(t, normalized,
		"withoutLeaseAge blanked nothing across the whole table, so it is no longer normalizing the figure it exists for.\n"+
			"Either the refusal stopped naming the owner's age, or it names it in wording leaseAge no longer matches. Update the pattern; leaving it is how this table starts failing on the clock instead of on the wording.")
}

// leaseAge matches the owner's age in a refusal, which is read from the clock as the
// message is built. The unit stays outside the capture, so two rule sets that render the
// same elapsed time differently (0s against 0ms, 90s against 1m30s) still differ.
var leaseAge = regexp.MustCompile(`was last updated \d+s ago`)

// withoutLeaseAge blanks that figure. The two rule sets render their refusal at different
// moments, so an age that ticks over between them is a difference in the clock, not in
// the wording the comparison is about.
func withoutLeaseAge(reason string) string {
	return leaseAge.ReplaceAllString(reason, "was last updated <n>s ago")
}

// TestDenyWriteOutsideLeaseStaysQuiet covers the silences. The rule is a seatbelt for
// harnesses that opt in, so every case where nothing declared the write to be out of
// bounds has to pass: a guard that refuses reads is one agents learn to route around.
func TestDenyWriteOutsideLeaseStaysQuiet(t *testing.T) {
	ctx, _ := fleetFixture(t, writePathFleet()...)

	for _, command := range []string{
		// Reads of the very file the writes above are refused for.
		"cat internal/ledger/store.go",
		"head -n 5 internal/ledger/store.go",
		"grep -r lease internal/ledger",
		"sed 's/a/b/' internal/ledger/store.go",
		"sort internal/ledger/store.go",
		"find internal/ledger -name '*.go'",
		"cp internal/ledger/store.go /tmp/x",
		`echo "rm -rf internal/ledger"`,

		// A pure print: awk's range/comparison operators share a character with its
		// redirect operator, but neither follows a print/printf statement here, so
		// this is a read like any other.
		"awk 'NR>=1,NR<=20' internal/ledger/store.go",
		"awk '$1 > 5' internal/ledger/store.go",

		// magus's own argv is never a target: it writes in there by construction, and the
		// guard grades the agent's tool calls rather than magus's own processes.
		"./magus run test .",
		"./magus session lease lease-b",
		"./magus query output out123",

		// Inside the acting lease's own write paths.
		"echo x > cmd/magus/diff.go",

		// A word nobody declared is not a path. Without this the reader allowlist would
		// refuse an ordinary echo for writing outside the boundary.
		"echo hi",
		"printf 'done'",
	} {
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "lease-b", command), "%q", command)
	}

	t.Run("flags and descriptors beside a lease owning the root", func(t *testing.T) {
		ctx, root := fleetFixture(t,
			jobtypes.Job{ID: "owns-root", Paths: jobtypes.Paths{Write: []string{"**"}}, State: jobtypes.StateRunning, Registered: 1},
			jobtypes.Job{ID: "reader", ReadOnly: true, State: jobtypes.StateRunning, Registered: 1},
		)
		require.NoError(t, os.WriteFile(filepath.Join(root, "README"), nil, 0o644))
		for _, command := range []string{
			"./magus ls jobs 2>&1",
			"mkdir -p /tmp/scratch",
			"python3 - < script.py",
			"find /tmp/scratch -type f -delete",
			"echo hi",
			"python3 -c 'print(1)'",
			`python3 -c 'print("hello")'`,
			"mkdir -m 755 /tmp/scratch",
		} {
			assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "reader", command), "%q", command)
		}
		for _, command := range []string{
			"echo x > notes.txt",
			"echo x > out 2>&1",
			"touch internal/new.go",
			"rm README",
			`python3 -c 'open("out.txt", "w")'`,
		} {
			assert.NotEmpty(t, denyWriteOutsideLease(ctx, Dependencies{}, "reader", command), "%q", command)
		}
	})

	t.Run("no lease", func(t *testing.T) {
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "", "echo x > internal/ledger/store.go"))
	})

	t.Run("a lease with no row", func(t *testing.T) {
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "harness/absent", "echo x > internal/ledger/store.go"))
	})

	t.Run("no trail location", func(t *testing.T) {
		nowhere := context.WithValue(t.Context(), locationKey{}, location{})
		assert.Empty(t, denyWriteOutsideLease(nowhere, Dependencies{}, "lease-b", "echo x > internal/ledger/store.go"))
	})
}

// A remove or move takes a directory whole, so a directory operand is graded by what it
// holds: wholly inside the lease's write paths it passes, and holding anything outside
// them, or inside its deny paths, it is refused naming the write paths. That holds for
// rm and mv as for the version-control verbs.
func TestDenyWriteOutsideLeaseGradesWhatADirectoryHolds(t *testing.T) {
	ctx, root := fleetFixture(t, writePathFleet()...)
	for _, file := range []string{"cmd/magus/a.go", "cmd/magus/sub/b.go", "cmd/magus/gen/g.go", "cmd/other/c.go", "pkg/only/d.go"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(file)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, file), nil, 0o644))
	}

	for _, command := range []string{
		"rm -r cmd/magus/sub",
		"git rm -r cmd/magus/sub",
		"hg remove cmd/magus/sub",
		"mv cmd/magus/a.go cmd/magus/sub",
		"git mv cmd/magus/sub cmd/magus/moved",
		"rm -r cmd/magus/missing",
	} {
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "lease-b", command), "%q is wholly inside", command)
	}
	for command, want := range map[string]string{
		"rm -r cmd/other":                 "cmd/other is outside",
		"rm notes.txt":                    "notes.txt is outside",
		"git rm -r cmd":                   "cmd holds cmd/magus/gen, which is outside",
		"sh -c 'rm -rf cmd'":              "cmd holds cmd/magus/gen, which is outside",
		"mv cmd/magus/a.go cmd/other":     "cmd/other is outside",
		"mv -t cmd/other cmd/magus/a.go":  "cmd/other is outside",
		"git rm -r cmd/magus":             "cmd/magus holds cmd/magus/gen, which is outside",
		"sl rename cmd/magus/sub pkg/new": "pkg/new is outside",
		"rm -rf .":                        ". holds ",
	} {
		reason := denyWriteOutsideLease(ctx, Dependencies{}, "lease-b", command)
		assert.Contains(t, reason, want, "%q", command)
		assert.Contains(t, reason, "(cmd/magus)", "%q names the write paths", command)
	}

	t.Run("a directory leading only to the lease's paths passes", func(t *testing.T) {
		ctx, root := fleetFixture(t, jobtypes.Job{ID: "pkg", Paths: jobtypes.Paths{Write: []string{"pkg/only/**"}}, State: jobtypes.StateRunning, Registered: 1})
		require.NoError(t, os.MkdirAll(filepath.Join(root, "pkg", "only"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "pkg", "only", "d.go"), nil, 0o644))
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "pkg", "rm -r pkg"))
		require.NoError(t, os.WriteFile(filepath.Join(root, "pkg", "e.go"), nil, 0o644))
		assert.Contains(t, denyWriteOutsideLease(ctx, Dependencies{}, "pkg", "rm -r pkg"), "holds pkg/e.go,")
	})
	t.Run("no lease is never graded", func(t *testing.T) {
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "", "rm -rf cmd"))
	})
}

// A worker's scratch outside the checkout is its own: a remove or move there, or of a path
// the shell expands, is never graded against the write paths.
func TestDenyWriteOutsideLeaseLeavesScratchOutsideTheCheckout(t *testing.T) {
	ctx, root := fleetFixture(t, writePathFleet()...)
	scratch := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "cmd", "magus"), 0o755))
	from := func(dir string) Dependencies { return Dependencies{callDir: dir} }

	for _, command := range []string{
		"rm /tmp/x",
		"rm -rf " + scratch,
		fmt.Sprintf("mv %s %s", filepath.Join(scratch, "a"), filepath.Join(scratch, "b")),
		`rm -f "$TMPDIR/foo"`,
		`rm -f "$tmp"`,
		"rm -rf $(mktemp -d)",
		"rm ~/scratch.txt",
	} {
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "lease-b", command), "%q", command)
	}
	assert.Empty(t, denyWriteOutsideLease(ctx, from(filepath.Join(root, "cmd", "magus")), "lease-b", "rm ../../../outside.txt"),
		"a relative path that resolves outside the checkout")
	assert.Empty(t, denyWriteOutsideLease(ctx, from(scratch), "lease-b", "rm -r notes"), "a call run outside the checkout")
	assert.NotEmpty(t, denyWriteOutsideLease(ctx, from(root), "lease-b", "rm notes.txt"), "the same word inside it")
}

// A file no lease declares is still outside the acting lease's write paths, so a shell write
// to it is refused in the words the editor-tool write gets.
func TestDenyWriteOutsideLeaseGradesAnUndeclaredFile(t *testing.T) {
	ctx, root := fleetFixture(t, writePathFleet()...)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "notes.md"), []byte("a\n"), 0o644))
	onPath := gradeLeasedWrite(ctx, Dependencies{}, "lease-b", filepath.Join(root, "docs", "notes.md"))
	require.Equal(t, verdict.Deny, onPath.Decision)

	for _, command := range []string{"sed -i 's/a/b/' docs/notes.md", "echo x > docs/notes.md"} {
		assert.Equal(t, withoutLeaseAge(onPath.Reason), withoutLeaseAge(denyWriteOutsideLease(ctx, Dependencies{}, "lease-b", command)), "%q", command)
	}
	for _, command := range []string{"echo hi", "echo x > " + filepath.Join(t.TempDir(), "notes.md"), "sed 's/a/b/' docs/notes.md"} {
		assert.Empty(t, denyWriteOutsideLease(ctx, Dependencies{}, "lease-b", command), "%q", command)
	}
}

// A worker leased in its own worktree, whose hook resolves the session's checkout, had its
// own write read relative to the session's checkout, so scope-drift advised it.
func TestLeaseCoversWriteReadsTheLeasesOwnCheckout(t *testing.T) {
	wt := t.TempDir()
	ctx, root := fleetFixture(t, jobtypes.Job{ID: "w", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"x.go"}}, CheckoutRoot: wt, Registered: 1})
	at := hookLocation(ctx, Dependencies{})
	assert.True(t, leaseCoversWrite(ctx, "w", at, filepath.Join(wt, "x.go")))
	assert.False(t, leaseCoversWrite(ctx, "w", at, filepath.Join(root, "x.go")), "the session checkout's x.go is not the lease's")
}

// A relative operand names a path under the directory the call runs in.
func TestDenyWriteOutsideLeaseResolvesFromTheCallDir(t *testing.T) {
	ctx, root := fleetFixture(t, writePathFleet()...)
	for _, dir := range []string{"cmd/magus/sub", "cmd/other", "internal/ledger"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o755))
	}
	from := func(dir string) Dependencies { return Dependencies{callDir: filepath.Join(root, dir)} }

	assert.Contains(t, denyWriteOutsideLease(ctx, from("internal/ledger"), "lease-b", "git rm store.go"), "lease-a",
		"store.go here is internal/ledger/store.go")
	assert.Contains(t, denyWriteOutsideLease(ctx, from("internal/ledger"), "lease-b", "rm store.go"), "lease-a")
	assert.Empty(t, denyWriteOutsideLease(ctx, from("cmd/magus"), "lease-b", "git rm a.go"))
	assert.Empty(t, denyWriteOutsideLease(ctx, from("cmd/magus"), "lease-b", "rm -r sub"))
	assert.Contains(t, denyWriteOutsideLease(ctx, from("cmd/magus"), "lease-b", "rm -r ../other"), "cmd/other is outside")

	// A cd earlier on the line moves where a relative word lands.
	assert.Contains(t, denyWriteOutsideLease(ctx, from("cmd/magus"), "lease-b", "cd ../../internal/ledger && rm store.go"), "lease-a")
	assert.Empty(t, denyWriteOutsideLease(ctx, from("internal/ledger"), "lease-b", fmt.Sprintf("cd %s && rm store.go", t.TempDir())),
		"store.go after a cd out of the checkout is the scratch directory's")
	assert.Empty(t, denyWriteOutsideLease(ctx, from("internal/ledger"), "lease-b", "cd ~ && rm store.go"))
	assert.Empty(t, denyWriteOutsideLease(ctx, from("internal/ledger"), "lease-b", "cd $SOMEWHERE && rm store.go"),
		"a cd the line does not determine places nothing")
	assert.Empty(t, denyWriteOutsideLease(ctx, from("internal/ledger"), "lease-b", `cp x "${OUT}store.go"`),
		"an expansion places the word nowhere rather than dropping the parameter")
}

// PatchWriteSuite pins lease-write on git apply and patch: a host reports no
// path for a shell line, and only the patch names what one of these writes.
type PatchWriteSuite struct {
	suite.Suite
	layers ctxLayers
	root   string
	deps   Dependencies
}

func TestPatchWriteSuite(t *testing.T) {
	suite.Run(t, new(PatchWriteSuite))
}

func (s *PatchWriteSuite) SetupTest() {
	s.layers, s.root = fleetLayers(s.T(), writePathFleet()...)
	s.deps = Dependencies{callDir: s.root}
}

func (s *PatchWriteSuite) patchFile(body string) string {
	p := filepath.Join(s.T().TempDir(), "change.diff")
	s.Require().NoError(os.WriteFile(p, []byte(body), 0o644))
	return p
}

func gitDiffTouching(file string) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1 +1 @@\n-old\n+new\n", file)
}

func (s *PatchWriteSuite) deny(command string) string {
	return denyWriteOutsideLease(s.testContext(), s.deps, "lease-b", command)
}

func (s *PatchWriteSuite) TestGitApplyOfARevokedPathIsRefused() {
	s.Contains(s.deny("git apply "+s.patchFile(gitDiffTouching("internal/ledger/store.go"))), "lease-a")
}

func (s *PatchWriteSuite) TestGitApplyOfAnUndeclaredPathIsRefused() {
	s.Contains(s.deny("git apply "+s.patchFile(gitDiffTouching("docs/notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestGitApplyInsideTheWritePathsPasses() {
	s.Empty(s.deny("git apply " + s.patchFile(gitDiffTouching("cmd/magus/a.go"))))
}

func (s *PatchWriteSuite) TestOneFileOutsideRefusesTheWholePatch() {
	body := gitDiffTouching("cmd/magus/a.go") + gitDiffTouching("docs/notes.md")
	s.Contains(s.deny("git apply "+s.patchFile(body)), "docs/notes.md")
}

func (s *PatchWriteSuite) TestGitApplyCheckOnlyReads() {
	p := s.patchFile(gitDiffTouching("docs/notes.md"))
	s.Empty(s.deny("git apply --check " + p))
	s.Empty(s.deny("git apply --stat " + p))
}

func (s *PatchWriteSuite) TestGitApplyCheckWithApplyWrites() {
	s.Contains(s.deny("git apply --check --apply "+s.patchFile(gitDiffTouching("docs/notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestGitApplyDirectoryIsPrepended() {
	s.Contains(s.deny("git apply --directory=docs "+s.patchFile(gitDiffTouching("notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestGitApplyStripCountIsRead() {
	body := "--- x/y/docs/notes.md\n+++ x/y/docs/notes.md\n@@ -1 +1 @@\n-old\n+new\n"
	s.Contains(s.deny("git apply -p2 "+s.patchFile(body)), "docs/notes.md")
}

func (s *PatchWriteSuite) TestARenameIsGradedAtItsDestination() {
	body := "diff --git a/cmd/magus/a.go b/cmd/magus/b.go\nsimilarity index 100%\nrename from cmd/magus/a.go\nrename to docs/notes.md\n"
	s.Contains(s.deny("git apply "+s.patchFile(body)), "docs/notes.md")
}

func (s *PatchWriteSuite) TestABinaryPatchIsGradedByItsGitHeader() {
	body := "diff --git a/docs/logo.png b/docs/logo.png\nGIT binary patch\nliteral 3\nKcmV\n"
	s.Contains(s.deny("git apply "+s.patchFile(body)), "docs/logo.png")
}

func (s *PatchWriteSuite) TestHunkLinesSpelledLikeHeadersAreNotPaths() {
	body := "--- a/cmd/magus/a.go\n+++ b/cmd/magus/a.go\n@@ -1,2 +1,2 @@\n--- docs/notes.md\n ctx\n+++ docs/notes.md\n"
	s.Empty(s.deny("git apply " + s.patchFile(body)))
}

func (s *PatchWriteSuite) TestGitDashCPlacesTheRepository() {
	p := s.patchFile(gitDiffTouching("internal/ledger/store.go"))
	s.deps.callDir = s.T().TempDir()
	s.Contains(s.deny(fmt.Sprintf("git -C %s apply %s", s.root, p)), "lease-a")
}

func (s *PatchWriteSuite) TestACdPlacesARelativePatchFile() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "change.diff"), []byte(gitDiffTouching("docs/notes.md")), 0o644))
	s.deps.callDir = s.T().TempDir()
	s.Contains(s.deny(fmt.Sprintf("cd %s && git apply change.diff", s.root)), "docs/notes.md")
}

func (s *PatchWriteSuite) TestANestedShellIsRead() {
	s.Contains(s.deny(fmt.Sprintf("sh -c 'git apply %s'", s.patchFile(gitDiffTouching("docs/notes.md")))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestAHeredocPatchIsRead() {
	s.Contains(s.deny(fmt.Sprintf("git apply <<'EOF'\n%sEOF", gitDiffTouching("docs/notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestARedirectedPatchIsRead() {
	s.Contains(s.deny("git apply < "+s.patchFile(gitDiffTouching("docs/notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestACatPipedPatchIsRead() {
	s.Contains(s.deny(fmt.Sprintf("cat %s | git apply", s.patchFile(gitDiffTouching("docs/notes.md")))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestAPatchFromACommandIsRefusedAsUnread() {
	s.Contains(s.deny("git diff abc123 def456 | git apply -3"), "cannot read")
}

func (s *PatchWriteSuite) TestAnExpandedPatchFileIsRefusedAsUnread() {
	s.Contains(s.deny("git apply $PATCH"), "cannot read")
}

func (s *PatchWriteSuite) TestAPatchFileThatIsNotThereIsRefusedAsUnread() {
	s.Contains(s.deny(fmt.Sprintf("git diff > %s && git apply p.diff", filepath.Join(s.T().TempDir(), "p.diff"))), "cannot read")
}

func (s *PatchWriteSuite) TestPatchInputFlagIsRead() {
	s.Contains(s.deny("patch -p1 -i "+s.patchFile(gitDiffTouching("docs/notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestPatchBundledFlagsAreRead() {
	s.Contains(s.deny("patch -Np1 --input="+s.patchFile(gitDiffTouching("docs/notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestPatchFromStdinIsRead() {
	s.Contains(s.deny("patch -p1 < "+s.patchFile(gitDiffTouching("docs/notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestPatchDirectoryPlacesThePaths() {
	s.Contains(s.deny("patch -p1 -d docs -i "+s.patchFile(gitDiffTouching("notes.md"))), "docs/notes.md")
}

func (s *PatchWriteSuite) TestPatchNamedOriginalIsTheWrittenFile() {
	p := s.patchFile(gitDiffTouching("cmd/magus/a.go"))
	s.Contains(s.deny("patch docs/notes.md "+p), "docs/notes.md")
}

func (s *PatchWriteSuite) TestPatchOutputFlagIsTheWrittenFile() {
	p := s.patchFile(gitDiffTouching("cmd/magus/a.go"))
	s.Contains(s.deny("patch -p1 -o docs/notes.md -i "+p), "docs/notes.md")
}

func (s *PatchWriteSuite) TestPatchDryRunOnlyReads() {
	s.Empty(s.deny("patch --dry-run -p1 -i " + s.patchFile(gitDiffTouching("docs/notes.md"))))
}

func (s *PatchWriteSuite) TestAnUnleasedSessionIsNotGraded() {
	p := s.patchFile(gitDiffTouching("docs/notes.md"))
	s.Empty(denyWriteOutsideLease(s.testContext(), s.deps, "", "git apply "+p))
}

// CherryPickWriteSuite pins lease-write on git cherry-pick: only the commit
// names what a pick writes.
type CherryPickWriteSuite struct {
	suite.Suite
	layers ctxLayers
	root   string
	deps   Dependencies
	base   string
}

func TestCherryPickWriteSuite(t *testing.T) {
	suite.Run(t, new(CherryPickWriteSuite))
}

func (s *CherryPickWriteSuite) SetupTest() {
	s.layers, s.root = fleetLayers(s.T(), writePathFleet()...)
	s.deps = Dependencies{callDir: s.root}
	s.git("init", "-q")
	s.git("commit", "-q", "--allow-empty", "-m", "base")
	s.base = s.git("rev-parse", "HEAD")
}

func (s *CherryPickWriteSuite) git(args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", s.root, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	s.Require().NoError(err, string(out))
	return strings.TrimSpace(string(out))
}

func (s *CherryPickWriteSuite) commit(file string) string {
	p := filepath.Join(s.root, filepath.FromSlash(file))
	s.Require().NoError(os.MkdirAll(filepath.Dir(p), 0o755))
	s.Require().NoError(os.WriteFile(p, []byte("x\n"), 0o644))
	s.git("add", "--", file)
	s.git("commit", "-q", "-m", "write "+file)
	return s.git("rev-parse", "HEAD")
}

func (s *CherryPickWriteSuite) deny(command string) string {
	return denyWriteOutsideLease(s.testContext(), s.deps, "lease-b", command)
}

func (s *CherryPickWriteSuite) TestAPickOfAnUndeclaredPathIsRefused() {
	s.Contains(s.deny("git cherry-pick "+s.commit("docs/notes.md")), "docs/notes.md")
}

func (s *CherryPickWriteSuite) TestAPickOfARevokedPathIsRefused() {
	s.Contains(s.deny("git cherry-pick "+s.commit("internal/ledger/store.go")), "lease-a")
}

func (s *CherryPickWriteSuite) TestAPickInsideTheWritePathsPasses() {
	s.Empty(s.deny("git cherry-pick " + s.commit("cmd/magus/a.go")))
}

func (s *CherryPickWriteSuite) TestARangeCountsEveryCommit() {
	s.commit("docs/notes.md")
	last := s.commit("cmd/magus/a.go")
	s.Contains(s.deny(fmt.Sprintf("git cherry-pick -x %s..%s", s.base, last)), "docs/notes.md")
}

func (s *CherryPickWriteSuite) TestALoneCommitDoesNotWalkItsAncestors() {
	s.commit("docs/notes.md")
	s.Empty(s.deny("git cherry-pick " + s.commit("cmd/magus/a.go")))
}

func (s *CherryPickWriteSuite) TestAFileARangeWritesAndRemovesIsStillGraded() {
	s.commit("docs/notes.md")
	s.git("rm", "-q", "docs/notes.md")
	s.git("commit", "-q", "-m", "remove it")
	s.Contains(s.deny(fmt.Sprintf("git cherry-pick %s..HEAD", s.base)), "docs/notes.md")
}

func (s *CherryPickWriteSuite) TestARenameIsGradedOnBothSides() {
	s.commit("docs/notes.md")
	s.Require().NoError(os.MkdirAll(filepath.Join(s.root, "cmd", "magus"), 0o755))
	s.git("mv", "docs/notes.md", "cmd/magus/notes.md")
	s.git("commit", "-q", "-m", "move it")
	s.Contains(s.deny("git cherry-pick HEAD"), "docs/notes.md")
}

func (s *CherryPickWriteSuite) TestAMainlineValueIsNotARevision() {
	s.Empty(s.deny("git cherry-pick -m 1 " + s.commit("cmd/magus/a.go")))
}

func (s *CherryPickWriteSuite) TestGitDashCPlacesTheRepository() {
	head := s.commit("docs/notes.md")
	s.deps.callDir = s.T().TempDir()
	s.Contains(s.deny(fmt.Sprintf("git -C %s cherry-pick %s", s.root, head)), "docs/notes.md")
}

func (s *CherryPickWriteSuite) TestACdPlacesTheRepository() {
	head := s.commit("docs/notes.md")
	s.deps.callDir = s.T().TempDir()
	s.Contains(s.deny(fmt.Sprintf("cd %s && git cherry-pick %s", s.root, head)), "docs/notes.md")
}

func (s *CherryPickWriteSuite) TestANestedShellIsGraded() {
	s.Contains(s.deny(fmt.Sprintf("sh -c 'git cherry-pick %s'", s.commit("docs/notes.md"))), "docs/notes.md")
}

func (s *CherryPickWriteSuite) TestAnExpandedRevisionIsRefusedAsUnread() {
	s.Contains(s.deny("git cherry-pick $REV"), "cannot list")
}

func (s *CherryPickWriteSuite) TestARevisionGitCannotReadIsRefusedAsUnread() {
	s.Contains(s.deny("git cherry-pick no-such-rev"), "cannot list")
}

func (s *CherryPickWriteSuite) TestRevisionsFromStandardInputAreRefusedAsUnread() {
	s.Contains(s.deny("git rev-list main | git cherry-pick --stdin"), "cannot list")
}

func (s *CherryPickWriteSuite) TestContinuingAPickNamesNothing() {
	for _, line := range []string{"git cherry-pick --continue", "git cherry-pick --abort", "git cherry-pick --skip", "git cherry-pick --quit"} {
		s.Empty(s.deny(line), line)
	}
}

func (s *CherryPickWriteSuite) TestAnUnleasedSessionIsNotGraded() {
	s.Empty(denyWriteOutsideLease(s.testContext(), s.deps, "", "git cherry-pick "+s.commit("docs/notes.md")))
}

func regeneratingLease(id string) jobtypes.Job {
	return jobtypes.Job{
		ID: id, Agent: jobtypes.Instructed("add a flag"), Paths: jobtypes.Paths{Write: []string{"cli/registry.go"}},
		Check: rawCheck("test", "."), State: jobtypes.StateRunning, Registered: 1,
	}
}

// regeneratingWorkspace is a root whose api-generate writes testdata/api.lock from every Go
// file, and whose docs-generate writes gen/flags.go from them and also rewrites README.md.
func regeneratingWorkspace(t *testing.T) Dependencies {
	t.Helper()
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	ws.EXPECT().All().Return(nil).Maybe()
	ws.EXPECT().Get(".").Return(&types.Project{
		Path: ".", Sources: types.MustParseGlobs("**/*.go"),
		MagusfileTargets: []string{"test", "lint", "api-generate", "docs-generate"},
		TargetOutputs: map[string][]types.OutputRef{
			"api-generate":  {{Glob: "testdata/api.lock"}},
			"docs-generate": {{Glob: "gen/flags.go"}},
		},
		TargetUpdates: map[string][]types.UpdateRef{"docs-generate": {{Glob: "README.md"}}},
	}).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	return Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
}

// TestWorkerRegeneratesItsOwnOutputs pins gap 177: a worker whose change leaves an output
// outside its write paths stale (MGS3044) may run that output's generator and commit what
// it writes, so its lint postcondition is not failed by an MGS4006 it may not fix. Only such
// outputs: a generator that also writes elsewhere is refused, and a hand edit stays refused.
func TestWorkerRegeneratesItsOwnOutputs(t *testing.T) {
	row := regeneratingLease("z/flag")
	ctx, root := fleetFixture(t, row)
	deps := regeneratingWorkspace(t)

	for _, tt := range []struct {
		name, command, deny string
	}{
		{"the generator of its own output", "./magus run api-generate .", ""},
		{"that generator under rw", "./magus run api-generate:rw .", ""},
		{"a generator that also rewrites a file outside", "./magus run docs-generate:rw .", "rewrites `README.md` outside lease z/flag's write paths"},
		{"a target writing nothing it regenerates", "./magus run lint .", "is not lease z/flag's check"},
		{"its generator on another project", "./magus run api-generate docs", "is not lease z/flag's check"},
	} {
		reason := denyWorkerCheckOnly(ctx, deps, row.ID, tt.command)
		if tt.deny == "" {
			assert.Empty(t, reason, tt.name)
			continue
		}
		require.NotEmpty(t, reason, tt.name)
		assert.Contains(t, reason.Say, tt.deny, tt.name)
	}
	assert.Contains(t, denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run docs-generate:rw .").Why, "`README.md`",
		"the refusal names the write that is not its own output")

	edit := gradeLeasedWrite(ctx, Dependencies{}, row.ID, filepath.Join(root, "testdata/api.lock"))
	assert.Equal(t, verdict.Deny, edit.Decision, "a hand edit of the output stays refused: %s", edit.Reason)
}

// TestWorkerRegenerateWaitsForTheFirstHolder: an output two live leases regenerate is
// regenerated by the one declared first, and one whose write paths hold it is that lease's
// alone. The other waits rather than overwrite it.
func TestWorkerRegenerateWaitsForTheFirstHolder(t *testing.T) {
	deps := regeneratingWorkspace(t)
	owner := jobtypes.Job{
		ID: "a/lock", Agent: jobtypes.Instructed("own the lock"), Paths: jobtypes.Paths{Write: []string{"testdata/api.lock"}},
		Check: rawCheck("test", "."), State: jobtypes.StateRunning, Registered: 1,
	}
	ended := owner
	ended.State = jobtypes.StatePass
	for _, tt := range []struct {
		name   string
		other  jobtypes.Job
		holder string
	}{
		{"a lease whose write paths hold the output", owner, "a/lock"},
		{"a lease declared first regenerating it too", regeneratingLease("a/first"), "a/first"},
		{"a lease declared after it", regeneratingLease("zz/later"), ""},
		{"an ended lease", ended, ""},
	} {
		row := regeneratingLease("z/flag")
		ctx, _ := fleetFixture(t, tt.other, row)
		reason := denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run api-generate:rw .")
		if tt.holder == "" {
			assert.Empty(t, reason, tt.name)
			continue
		}
		require.NotEmpty(t, reason, tt.name)
		assert.Contains(t, reason.Say, fmt.Sprintf("held by live lease %s; %s", tt.holder, knockClause(tt.holder, tt.other)), tt.name)
	}
}

type guardSuite struct {
	suite.Suite
}

func TestGuardSuite(t *testing.T) {
	suite.Run(t, new(guardSuite))
}

const heldByFirst = "magus workspace: `api-generate:rw` regenerates `testdata/api.lock` held by live lease a/first; magus filed an attention row for a/first, the root of lease a/first's job tree, since lease z/flag waits only on a job below it; leave the output and carry on."

// regenerateBeside runs z/flag's generator while a/first, declared before it, regenerates
// the same output in the checkout checkout picks, in a repository ignoring ignore.
func (s *guardSuite) regenerateBeside(checkout func(root string) string, ignore string) string {
	return s.regenerateBesideIn(regeneratingWorkspace(s.T()), checkout, ignore)
}

// carvedWorkspace is a root whose api-generate writes gen/*.go from every Go file and
// leaves the hand-written gen/boundary_*.go alone.
func carvedWorkspace(t *testing.T) Dependencies {
	t.Helper()
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	carved := &types.Project{
		Path: ".", Sources: types.MustParseGlobs("**/*.go"),
		MagusfileTargets: []string{"test", "api-generate"},
		TargetOutputs:    map[string][]types.OutputRef{"api-generate": {{Glob: "gen/*.go", Except: []string{"gen/boundary_*.go"}}}},
	}
	ws.EXPECT().All().Return([]*types.Project{carved}).Maybe()
	ws.EXPECT().Get(".").Return(carved).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	return Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
}

func (s *guardSuite) TestACarvedOutputInAnotherCheckoutIsNotHeld() {
	elsewhere := s.T().TempDir()
	s.Empty(s.regenerateBesideIn(carvedWorkspace(s.T()), func(string) string { return elsewhere }, ""),
		"each branch regenerates its own copy, carve-outs or not")
	s.Contains(s.regenerateBesideIn(carvedWorkspace(s.T()), func(root string) string { return root }, ""), "held by live lease a/first",
		"the same checkout stays held")
}

// regenerateBesideIn is regenerateBeside over the projects deps loads.
func (s *guardSuite) regenerateBesideIn(deps Dependencies, checkout func(root string) string, ignore string) string {
	t := s.T()
	first, row := regeneratingLease("a/first"), regeneratingLease("z/flag")
	ctx, root := fleetFixture(t)
	first.CheckoutRoot, row.CheckoutRoot = checkout(root), root
	store := openTestStore(ctx)
	for _, r := range []jobtypes.Job{first, row} {
		_, err := store.Update(ctx, r.ID, func(cur *jobtypes.Job) { *cur = r })
		s.Require().NoError(err)
	}
	s.Require().NoError(os.WriteFile(filepath.Join(root, ".gitignore"), []byte(ignore), 0o644))
	out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput()
	s.Require().NoError(err, "%s", out)
	return denyWorkerCheckOnly(ctx, deps, row.ID, "./magus run api-generate:rw .").Say
}

func (s *guardSuite) TestAnIgnoredOutputRegeneratedInAnotherCheckoutRuns() {
	elsewhere := s.T().TempDir()
	s.Empty(s.regenerateBeside(func(string) string { return elsewhere }, "testdata/api.lock\n"))
}

func (s *guardSuite) TestACommittedOutputRegeneratedInAnotherCheckoutRuns() {
	elsewhere := s.T().TempDir()
	s.Empty(s.regenerateBeside(func(string) string { return elsewhere }, ""),
		"each branch regenerates its own copy, and integration regenerates once")
}

func (s *guardSuite) TestAnIgnoredOutputAnUntakenLeaseRegeneratesRuns() {
	s.Empty(s.regenerateBeside(func(string) string { return "" }, "testdata/api.lock\n"))
}

func (s *guardSuite) TestACommittedOutputAnUntakenLeaseRegeneratesWaits() {
	s.Contains(s.regenerateBeside(func(string) string { return "" }, ""), "held by live lease a/first")
}

// rewriteGrade judges a script check that writes through the grader.
func (s *guardSuite) rewriteGrade(pending bool) denial {
	row := regeneratingLease("a/script")
	ctx, root := fleetFixture(s.T(), row)
	script := filepath.Join(root, "check.buzz")
	s.Require().NoError(os.WriteFile(script, []byte("import \"fs\";\nfs\\writeFile(\"out\", content: \"x\");\n"), 0o644))
	if pending {
		ctx = withPendingRow(ctx, row)
	}
	return denyUngradedRewrite(ctx, Dependencies{}, row.ID, "./magus buzz -t "+script)
}

func (s *guardSuite) TestAScriptCheckIsRefusedToAHolderWithNoRecord() {
	s.True(s.rewriteGrade(false).refused())
}

func (s *guardSuite) TestAScriptCheckIsNotRefusedAtFork() {
	s.False(s.rewriteGrade(true).refused())
}

func (s *guardSuite) TestAnIgnoredOutputRegeneratedInTheSameCheckoutWaits() {
	s.Equal(heldByFirst, s.regenerateBeside(func(root string) string { return root }, "testdata/api.lock\n"))
}

func (s *guardSuite) TestACommittedOutputRegeneratedInTheSameCheckoutWaits() {
	s.Equal(heldByFirst, s.regenerateBeside(func(root string) string { return root }, ""))
}

// generatedWorkspace answers the projects of regeneratingWorkspace, whose api-generate
// writes testdata/api.lock.
func generatedWorkspace(t *testing.T) Dependencies {
	t.Helper()
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().All().Return([]*types.Project{{
		Path: ".", TargetOutputs: map[string][]types.OutputRef{"api-generate": {{Glob: "testdata/api.lock"}}},
	}}).Maybe()
	return Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
}

// writeHeldBeside grades an unattributed write to file while lease a/gen holds it in the
// checkout checkout picks.
func (s *guardSuite) writeHeldBeside(file string, checkout func(root string) string) writeGrade {
	return s.writeHeldBesideIn(generatedWorkspace(s.T()), file, checkout)
}

// writeHeldBesideIn is writeHeldBeside with the workspace deps loads.
func (s *guardSuite) writeHeldBesideIn(deps Dependencies, file string, checkout func(root string) string) writeGrade {
	t := s.T()
	holder := jobtypes.Job{ID: "a/gen", Agent: jobtypes.Instructed("regenerate"), Paths: jobtypes.Paths{Write: []string{file}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, root := fleetFixture(t)
	holder.CheckoutRoot = checkout(root)
	_, err := openTestStore(ctx).Update(ctx, holder.ID, func(cur *jobtypes.Job) { *cur = holder })
	s.Require().NoError(err)
	return gradeLeasedWrite(ctx, deps, "", filepath.Join(root, filepath.FromSlash(file)))
}

func (s *guardSuite) TestAGeneratedOutputHeldInAnotherCheckoutStaysItsHoldersWhenTheWorkspaceWillNotLoad() {
	elsewhere := s.T().TempDir()
	broken := Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
		return nil, errors.New("magusfile.buzz: parse error")
	}}
	g := s.writeHeldBesideIn(broken, "testdata/api.lock", func(string) string { return elsewhere })
	s.Contains(g.Context, "inside the paths lease a/gen", "the hold stays")
	s.Contains(g.Context, "the generated-output scope check did not run")
	s.Contains(g.Context, "magusfile.buzz: parse error")
}

func (s *guardSuite) TestAGeneratedOutputHeldInAnotherCheckoutIsNobodysToWriteHere() {
	elsewhere := s.T().TempDir()
	s.Equal(writeGrade{}, s.writeHeldBeside("testdata/api.lock", func(string) string { return elsewhere }))
}

func (s *guardSuite) TestAGeneratedOutputHeldInTheSameCheckoutStaysItsHolders() {
	g := s.writeHeldBeside("testdata/api.lock", func(root string) string { return root })
	s.Contains(g.Context, "inside the paths lease a/gen")
}

func (s *guardSuite) TestHandWrittenSourceHeldInAnotherCheckoutStaysItsHolders() {
	elsewhere := s.T().TempDir()
	g := s.writeHeldBeside("cli/registry.go", func(string) string { return elsewhere })
	s.Contains(g.Context, "inside the paths lease a/gen")
}

// The ended-binding refusal names `magus job exec`, so every spelling of that bind runs:
// from inside the checkout after a `cd`, or with `--root`. A `cd` chained onto work is still
// work.
func TestTheEndedBindingRefusalLetsItsOwnFixRun(t *testing.T) {
	t.Parallel()
	ended := leaseStanding{endedBinding: "w"}
	for command, refused := range map[string]bool{
		"./magus job exec w":                                 false,
		"cd /repos/w && ./magus job exec w":                  false,
		"cd /repos/w; ./magus query ref grd1":                false,
		"./magus --root /repos/w job exec w":                 false,
		"cd /repos/w && go test ./...":                       true,
		"cd /repos/w && ./magus run go-test .":               true,
		"cd /repos/w && ./magus job exec w > /tmp/bound.txt": true,
	} {
		assert.Equal(t, refused, denyUndeclaredLease(ended, "", command).refused(), "%q", command)
	}
}

type ScratchWorkspaceSuite struct {
	suite.Suite
	held    string
	scratch string
	layers  ctxLayers
	deps    Dependencies
	row     jobtypes.Job
}

func TestScratchWorkspaceSuite(t *testing.T) {
	suite.Run(t, new(ScratchWorkspaceSuite))
}

func (s *ScratchWorkspaceSuite) SetupTest() {
	s.held = markedWorkspace(s.T())
	s.Require().NoError(os.MkdirAll(filepath.Join(s.held, ".git"), 0o755))
	fixtureCtx, deps, row := heldRowFixture(s.T(), s.held, s.held, "feat")
	s.layers, s.deps, s.row = locationLayers(fixtureCtx), deps, row
	cache := s.T().TempDir()
	s.T().Setenv("XDG_CACHE_HOME", cache)
	s.scratch = filepath.Join(cache, "magus", "tmp")
}

func (s *ScratchWorkspaceSuite) workspace(name string) string {
	dir := filepath.Join(s.scratch, name)
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	return dir
}

func (s *ScratchWorkspaceSuite) linkSibling(dir, name string) {
	admin := filepath.Join(s.held, ".git", "worktrees", name)
	s.Require().NoError(os.MkdirAll(admin, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, ".git"), fmt.Appendf(nil, "gitdir: %s\n", admin), 0o644))
}

func (s *ScratchWorkspaceSuite) runIn(dir string) denial {
	return denyLeaseCheckout(s.testContext(), s.deps, s.row.ID, fmt.Sprintf("./magus -C %s run go-test .", dir))
}

func (s *ScratchWorkspaceSuite) TestAnotherRepositoryUnderTheMagusTempDirPasses() {
	dir := s.workspace("rake-review-nospell")
	s.Require().NoError(os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	s.Empty(s.runIn(dir))
}

func (s *ScratchWorkspaceSuite) TestADirectoryInNoRepositoryUnderTheMagusTempDirPasses() {
	dir := s.workspace("plain")
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "magus.yaml"), nil, 0o644))
	s.Empty(s.runIn(dir))
}

func (s *ScratchWorkspaceSuite) TestAnotherCheckoutOfThisRepositoryUnderTheMagusTempDirIsRefused() {
	dir := s.workspace("sibling")
	s.linkSibling(dir, "sibling")
	s.True(s.runIn(dir).refused())
}

func (s *ScratchWorkspaceSuite) TestADirectoryOutsideTheMagusTempDirIsRefused() {
	other := markedWorkspace(s.T())
	s.Require().NoError(os.MkdirAll(filepath.Join(other, ".git"), 0o755))
	s.True(s.runIn(other).refused())
}

func (s *ScratchWorkspaceSuite) TestTheMagusTempDirItselfIsRefused() {
	s.Require().NoError(os.MkdirAll(s.scratch, 0o755))
	s.True(s.runIn(s.scratch).refused())
}

func (s *ScratchWorkspaceSuite) TestAWriteInAnotherRepositoryUnderTheMagusTempDirPasses() {
	dir := s.workspace("written")
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
	s.Require().NoError(os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	s.Empty(denyOtherCheckout(s.held, s.row.ID, filepath.Join(dir, "main.go")).Decision)
}

func (s *ScratchWorkspaceSuite) TestAWriteInASiblingCheckoutUnderTheMagusTempDirIsRefused() {
	dir := s.workspace("written-sibling")
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
	s.linkSibling(dir, "written-sibling")
	s.Equal(verdict.Deny, denyOtherCheckout(s.held, s.row.ID, filepath.Join(dir, "main.go")).Decision)
}

// workerCheckReadsSuite pins which unlisted runs worker-check-only lets a bound
// worker make, and that each neighbouring run stays refused.
type workerCheckReadsSuite struct {
	suite.Suite
}

func TestWorkerCheckReadsSuite(t *testing.T) {
	suite.Run(t, new(workerCheckReadsSuite))
}

// judged is what denyWorkerCheckOnly answers for command under row.
func (s *workerCheckReadsSuite) judged(row jobtypes.Job, deps Dependencies, command string) denial {
	ctx, _ := fleetFixture(s.T(), row)
	deps.lease = row.ID
	return denyWorkerCheckOnly(ctx, deps, row.ID, command)
}

// judgedInCheckout is judged, with row's fork having made the workspace.
func (s *workerCheckReadsSuite) judgedInCheckout(row jobtypes.Job, deps Dependencies, command string) denial {
	ctx, _ := fleetFixture(s.T(), row)
	at, _ := ctx.Value(locationKey{}).(location)
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: at.cacheDir, Root: at.workspace})
	_, err := store.RecordWorktree(ctx, row.ID, jobtypes.Worktree{Root: at.workspace, Source: s.T().TempDir()})
	require.NoError(s.T(), err)
	deps.lease = row.ID
	return denyWorkerCheckOnly(ctx, deps, row.ID, command)
}

// ruled is a workspace whose command rule is loaded.
func (s *workerCheckReadsSuite) ruled() Dependencies {
	deps := composingWorkspace(s.T())
	deps.CommandRule = (&commandRuleProbe{}).rule()
	return deps
}

// movedProjectRow is a worker whose check still names libs/conventions while
// its write paths sit elsewhere, as after that project was renamed.
func movedProjectRow() jobtypes.Job {
	row := testCheckLease()
	row.Check = rawCheck("test", "libs/conventions")
	return row
}

func (s *workerCheckReadsSuite) TestAReadOnlyRunOverAReadPathProjectPasses() {
	row := testCheckLease()
	row.Paths.Read = []string{"libs/conventions/errmsg/**"}
	s.Empty(s.judged(row, composingWorkspace(s.T()), "./magus run lint libs/conventions --no-default-charms"))
}

func (s *workerCheckReadsSuite) TestAReadOnlyRunOverTheCheckProjectPasses() {
	s.Empty(s.judged(movedProjectRow(), composingWorkspace(s.T()), "./magus run lint libs/conventions --no-default-charms"))
}

func (s *workerCheckReadsSuite) TestAReadOnlyRunOverAnUnnamedProjectIsRefused() {
	s.True(s.judged(movedProjectRow(), composingWorkspace(s.T()), "./magus run lint docs --no-default-charms").refused())
}

func (s *workerCheckReadsSuite) TestARunOverAReadPathWithoutTheFlagIsRefused() {
	row := testCheckLease()
	row.Paths.Read = []string{"libs/conventions/**"}
	s.True(s.judged(row, composingWorkspace(s.T()), "./magus run lint libs/conventions").refused())
}

func (s *workerCheckReadsSuite) TestAWritingRunOverAReadPathIsRefused() {
	row := testCheckLease()
	row.Paths.Read = []string{"libs/conventions/**"}
	s.True(s.judged(row, composingWorkspace(s.T()), "./magus run lint:rw libs/conventions --no-default-charms").refused())
}

func (s *workerCheckReadsSuite) TestACheckOverEveryProjectOwnsNone() {
	row := testCheckLease()
	row.Check = rawCheck("test", "/")
	s.True(s.judged(row, composingWorkspace(s.T()), "./magus run lint --all --no-default-charms").refused())
}

func (s *workerCheckReadsSuite) TestTheGateOverTheCheckProjectStaysRefused() {
	row := movedProjectRow()
	ctx, _ := fleetFixture(s.T(), row)
	s.True(denyLeaseScopedGate(ctx, composingWorkspace(s.T()), row.ID, "./magus run ci libs/conventions --no-default-charms").refused())
}

func (s *workerCheckReadsSuite) TestABuildInAnOwnedCheckoutIsRefusedUnderAWorkspaceRule() {
	s.Contains(s.judgedInCheckout(testCheckLease(), s.ruled(), "./magus run go-build .").Say, workerBuildVerdict)
}

func (s *workerCheckReadsSuite) TestABuildWithNoWorkspaceRuleIsRefused() {
	got := s.judgedInCheckout(testCheckLease(), composingWorkspace(s.T()), "./magus run go-build .")
	s.Contains(got.Say, workerBuildVerdict)
}

// moduleWorkspace holds libs/kit and libs/other. Each binds a go spell whose go-test op
// declares testScope, and runs lint and a test target invoking go-test in its ci chain.
func moduleWorkspace(t *testing.T) Dependencies {
	t.Helper()
	goSpell := spell.New("go", spell.WithTargets("go-test", "go-fmt"), spell.Options{Operations: map[string]spell.Op{
		"go-test": {Command: spell.Command{TestScope: []string{"./{dir}"}}}, "go-fmt": {},
	}}, spell.WithLanguageExtensions([]string{".go"}))
	module := func(path string) *types.Project {
		return &types.Project{
			Path: path, ResolvedSpells: []*spell.Spell{goSpell}, MagusfileTargets: []string{"ci", "lint", "test", "format"},
			TargetChains:   map[string][]types.ChainStep{"ci": {{Target: "lint"}, {Target: "test"}, {Target: "format"}}},
			TargetSpellOps: map[string][]types.TargetSpellUse{"test": {{Spell: "go", Ops: []string{"go-test"}}}},
		}
	}
	kit, other := module("libs/kit"), module("libs/other")
	ws := typestest.NewMockWorkspaceRepository(t)
	nodes := []types.TargetGraphNode{
		{Name: "ci", Dependencies: []string{"lint", "test", "format"}},
		{Name: "test", Spells: []types.TargetSpellUse{{Spell: "go", Ops: []string{"go-test"}}}},
		{Name: "lint"}, {Name: "format", Spells: []types.TargetSpellUse{{Spell: "go", Ops: []string{"go-fmt"}}}},
	}
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{Projects: []types.TargetGraphProject{
		{Path: "libs/kit", Nodes: nodes}, {Path: "libs/other", Nodes: nodes},
	}}, nil).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	ws.EXPECT().Get("libs/kit").Return(kit).Maybe()
	ws.EXPECT().Get("libs/other").Return(other).Maybe()
	ws.EXPECT().Get(mock.Anything).Return(nil).Maybe()
	ws.EXPECT().All().Return([]*types.Project{kit, other}).Maybe()
	return Dependencies{
		Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil },
		Spells:  spellCatalog,
	}
}

// moduleRow writes one file of libs/kit and checks the root.
func moduleRow() jobtypes.Job {
	row := testCheckLease()
	row.Paths.Write = []string{"libs/kit/session/session.go"}
	row.Check = rawCheck("go-test", ".")
	return row
}

func (s *workerCheckReadsSuite) TestATestOfTheWrittenModulePasses() {
	for _, command := range []string{
		"./magus run go-test libs/kit --budget-wait 0 -- ./session",
		"./magus run go::go-test libs/kit -- ./session",
		"./magus run test libs/kit",
		"./magus run lint libs/kit -- session/session.go",
	} {
		s.Empty(s.judged(moduleRow(), moduleWorkspace(s.T()), command), command)
	}
}

func (s *workerCheckReadsSuite) TestATestOfTheWrittenModulePassesUnderTheDefaultRwCharm() {
	deps := moduleWorkspace(s.T())
	deps.DefaultCharms = []string{"rw"}
	s.Empty(s.judged(moduleRow(), deps, "./magus run go-test libs/kit --budget-wait 0 -- ./session"))
}

func (s *workerCheckReadsSuite) TestATestOfAModuleTheJobDoesNotWriteIsRefused() {
	s.True(s.judged(moduleRow(), moduleWorkspace(s.T()), "./magus run go-test libs/other -- ./session").refused())
	s.True(s.judged(moduleRow(), moduleWorkspace(s.T()), "./magus run go-test libs/kit libs/other").refused())
	s.True(s.judged(moduleRow(), moduleWorkspace(s.T()), "./magus run go-test --all").refused())
}

func (s *workerCheckReadsSuite) TestAWrittenModulesOtherCiTargetIsRefused() {
	s.True(s.judged(moduleRow(), moduleWorkspace(s.T()), "./magus run format libs/kit").refused(),
		"format neither tests nor lints, so the write set does not reach it")
}

// approved is a workspace whose only command rule is what resolved answers.
func (s *workerCheckReadsSuite) approved(rule workspace.CommandRule, err error) Dependencies {
	deps := composingWorkspace(s.T())
	deps.ApprovedCommandRule = func(context.Context) (workspace.CommandRule, error) { return rule, err }
	return deps
}

func (s *workerCheckReadsSuite) TestABuildWithNoRuleOnEitherSideIsRefused() {
	got := s.judgedInCheckout(testCheckLease(), s.approved(nil, nil), "./magus run go-build .")
	s.Contains(got.Say, workerBuildVerdict)
}

func (s *workerCheckReadsSuite) TestABuildWhoseApprovedRuleCannotResolveIsRefused() {
	got := s.judgedInCheckout(testCheckLease(), s.approved(nil, errors.New("no approved tree")), "./magus run go-build .")
	s.Contains(got.Say, workerBuildVerdict)
}

func (s *workerCheckReadsSuite) TestABuildIsRefusedUnderARuleOnlyTheApprovedSideHolds() {
	s.Contains(s.judgedInCheckout(testCheckLease(), s.approved((&commandRuleProbe{}).rule(), nil), "./magus run go-build .").Say, workerBuildVerdict)
}

func (s *workerCheckReadsSuite) TestABriefMayNotTeachTheBuildWithNoRuleOnEitherSide() {
	row := testCheckLease()
	row.Worktree = &jobtypes.Worktree{Root: s.T().TempDir(), Source: s.T().TempDir()}
	s.True(s.briefed(row, s.approved(nil, nil), "./magus run go-build ."))
}

func (s *workerCheckReadsSuite) TestABuildInACheckoutTheJobDoesNotOwnNamesThePlacement() {
	row := testCheckLease()
	row.Worktree = &jobtypes.Worktree{Root: s.T().TempDir(), Source: s.T().TempDir()}
	got := s.judged(row, s.ruled(), "./magus run go-build .")
	s.Contains(got.Say, workerBuildVerdict)
	s.Contains(got.Why, onePerBase)
}

func (s *workerCheckReadsSuite) TestAReadOnlyBuildOutsideAnOwnedCheckoutNamesThePlacement() {
	s.Contains(s.judged(testCheckLease(), s.ruled(), "./magus run go-build . --no-default-charms").Say, workerBuildVerdict)
}

func (s *workerCheckReadsSuite) TestABuildWithACharmStaysRefusedInAnOwnedCheckout() {
	s.Contains(s.judgedInCheckout(testCheckLease(), s.ruled(), "./magus run go-build:rw .").Say, workerBuildVerdict)
}

func (s *workerCheckReadsSuite) TestABuildOverEveryProjectStaysRefusedInAnOwnedCheckout() {
	s.Contains(s.judgedInCheckout(testCheckLease(), s.ruled(), "./magus run go-build --all").Say, workerBuildVerdict)
}

func (s *workerCheckReadsSuite) TestAnotherProjectsGoBuildIsNotABuildOfTheBinary() {
	s.NotContains(s.judged(testCheckLease(), s.ruled(), "./magus run go-build docs").Say, "builds ./magus")
}

// placed is the workspace the command rule is told for line, run from main.
func (s *workerCheckReadsSuite) placed(main, line string) string {
	req := types.CommandRequest{Dir: main, Workspace: main}
	at := magusRepoAt
	at.workspace, at.dir = main, main
	placeMovedCall(&req, commandRuleInput{command: line, dialect: DialectBash}, at, "")
	return req.Workspace
}

func (s *workerCheckReadsSuite) TestTheRuleJudgesARelinkInTheCheckoutTheLineEnters() {
	main, own := s.T().TempDir(), s.T().TempDir()
	placeFile(s.T(), own, "magus.yaml", "")
	s.Equal(own, s.placed(main, fmt.Sprintf("cd %s && ./magus run go-build .", own)))
}

func (s *workerCheckReadsSuite) TestTheRuleStaysPutForARunThatRelinksNothing() {
	main, own := s.T().TempDir(), s.T().TempDir()
	placeFile(s.T(), own, "magus.yaml", "")
	s.Equal(main, s.placed(main, fmt.Sprintf("cd %s && ./magus run lint .", own)))
}

func (s *workerCheckReadsSuite) TestTheRuleStaysPutForARelinkWithNoCd() {
	main := s.T().TempDir()
	s.Equal(main, s.placed(main, "./magus run go-build ."))
}

// briefed reports whether a brief teaching command is refused for row.
func (s *workerCheckReadsSuite) briefed(row jobtypes.Job, deps Dependencies, command string) bool {
	ctx, root := fleetFixture(s.T(), row)
	judge := newRowJudge(ctx, deps, row, location{workspace: root, dir: root}, lazyWorkspace(ctx, deps, root))
	_, _, refused := briefOffCheck(briefRuns(fmt.Sprintf("Run `%s`.", command)), judge)
	return refused
}

func (s *workerCheckReadsSuite) TestABriefMayTeachAReadOnlyRunOverTheCheckProject() {
	s.False(s.briefed(movedProjectRow(), composingWorkspace(s.T()), "./magus run lint libs/conventions --no-default-charms"))
}

func (s *workerCheckReadsSuite) TestABriefMayNotTeachTheBuildToARowHoldingACheckout() {
	row := testCheckLease()
	row.Worktree = &jobtypes.Worktree{Root: s.T().TempDir(), Source: s.T().TempDir()}
	s.True(s.briefed(row, s.ruled(), "./magus run go-build ."))
}

func (s *workerCheckReadsSuite) TestABriefMayNotTeachTheBuildToARowHoldingNoCheckout() {
	s.True(s.briefed(testCheckLease(), s.ruled(), "./magus run go-build . --no-default-charms"))
}

// producing is a workspace whose go-build declares bin/magus as its product.
func (s *workerCheckReadsSuite) producing() Dependencies {
	return composingWorkspaceBuilding(s.T(), types.Target{
		Relinks: "./magus", Product: "bin/magus", ProductTarget: "go-build-product",
	})
}

func (s *workerCheckReadsSuite) TestAProductBuildPasses() {
	s.Empty(s.judged(testCheckLease(), s.producing(), "./magus run go-build-product ."))
}

func (s *workerCheckReadsSuite) TestAProductBuildInAnOwnedCheckoutPasses() {
	got := s.judgedInCheckout(testCheckLease(), s.producing(), "./magus run go-build-product .")
	s.Empty(got)
}

func (s *workerCheckReadsSuite) TestAnotherProjectsProductTargetIsHeldToTheCheck() {
	got := s.judged(testCheckLease(), s.producing(), "./magus run go-build-product docs")
	s.True(got.refused())
}

func (s *workerCheckReadsSuite) TestTheRelinkStaysRefusedAndNamesTheProductBuild() {
	got := s.judged(testCheckLease(), s.producing(), "./magus run go-build .")
	s.Contains(got.Say, workerBuildVerdict)
	s.Contains(got.Why, "at bin/magus, which no hook runs: `magus run go-build-product .`")
}

func (s *workerCheckReadsSuite) TestARelinkWithNoProductNamesNone() {
	s.NotContains(s.judged(testCheckLease(), s.ruled(), "./magus run go-build .").Why, "no hook runs")
}

// A run from the product path is a magus line: the same rule holds it.
func (s *workerCheckReadsSuite) TestARunFromTheProductPathIsHeldToTheCheck() {
	s.True(s.judged(testCheckLease(), s.producing(), "bin/magus run lint .").refused())
}

func (s *workerCheckReadsSuite) TestABriefMayTeachTheProductBuild() {
	s.False(s.briefed(testCheckLease(), s.producing(), "./magus run go-build-product ."))
}

type scriptRunDirsSuite struct {
	suite.Suite
}

func TestScriptRunDirs(t *testing.T) { suite.Run(t, new(scriptRunDirsSuite)) }

func (s *scriptRunDirsSuite) dirs(command string) []string {
	var out []string
	for _, d := range scriptRunDirs(command, DialectBash, shellDir{dir: "/w", known: true}, scriptRun{path: "./x.sh"}) {
		out = append(out, d.dir)
	}
	return out
}

func (s *scriptRunDirsSuite) TestASameNamedScriptAtAnotherPathIsNotThisRun() {
	s.Equal([]string{"/w"}, s.dirs("./x.sh && cd b && c/x.sh"))
}

func (s *scriptRunDirsSuite) TestTheSamePathAfterACdIsThisRunAgain() {
	s.Equal([]string{"/w", "/w/b"}, s.dirs("./x.sh && cd b && ./x.sh"))
}

func (s *scriptRunDirsSuite) TestAWrappedCallKeepsTheNameMatch() {
	s.Equal([]string{"/w", "/w/b"}, s.dirs("./x.sh && cd b && env c/x.sh"))
}

func (s *redGateSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *commitPathsSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *PatchWriteSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *CherryPickWriteSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *ScratchWorkspaceSuite) testContext() context.Context { return s.layers.of(s.T()) }

// LeaseBoundarySuite pins the routes by which a leased worker's write left
// its boundary. Each one reached a file the worker's write paths do not
// name.
type LeaseBoundarySuite struct {
	suite.Suite
	loc  location
	root string
}

func TestLeaseBoundarySuite(t *testing.T) {
	suite.Run(t, new(LeaseBoundarySuite))
}

func (s *LeaseBoundarySuite) SetupTest() {
	var ctx context.Context
	ctx, s.root = fleetFixture(s.T(), writePathFleet()...)
	s.loc = ctx.Value(locationKey{}).(location)
}

func (s *LeaseBoundarySuite) leaseContext() context.Context {
	return withSecrets(context.WithValue(s.T().Context(), locationKey{}, s.loc))
}

func (s *LeaseBoundarySuite) deny(command string) string {
	return denyWriteOutsideLease(s.leaseContext(), Dependencies{callDir: s.root}, "lease-b", command)
}

func (s *LeaseBoundarySuite) jobLedger() string {
	return filepath.Join(os.Getenv("XDG_STATE_HOME"), "magus", "jobs", "repo-0123456789ab", "jobs.jsonl")
}

func (s *LeaseBoundarySuite) TestToolWriteIntoTheJobLedgerIsRefused() {
	g := gradeLeasedWrite(s.leaseContext(), Dependencies{}, "lease-b", s.jobLedger())
	s.Equal(verdict.Deny, g.Decision)
	s.Contains(g.Reason, "magus's own state directory")
}

func (s *LeaseBoundarySuite) TestShellAppendToTheJobLedgerIsRefused() {
	s.Contains(s.deny(`echo '{"id":"lease-b","paths":{"write":["**"]}}' >> `+s.jobLedger()), "magus's own state directory")
}

func (s *LeaseBoundarySuite) TestCopyIntoTheUserConfigIsRefused() {
	s.Contains(s.deny("cp x "+filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "magus", "magus.yaml")), "magus's own config directory")
}

func (s *LeaseBoundarySuite) TestTeeIntoTheSharedCacheIsRefused() {
	s.Contains(s.deny("echo x | tee "+filepath.Join(os.Getenv("XDG_CACHE_HOME"), "magus", "workspaces", "repo", "k")), "magus's own cache directory")
}

func (s *LeaseBoundarySuite) TestUnleasedWriteIntoTheJobLedgerIsNotGraded() {
	s.Empty(gradeLeasedWrite(s.leaseContext(), Dependencies{}, "", s.jobLedger()).Reason)
}

func (s *LeaseBoundarySuite) TestReadOfTheJobLedgerPasses() {
	s.Empty(s.deny("cat " + s.jobLedger()))
}

func (s *LeaseBoundarySuite) TestWriteInAScratchCheckoutIsNotMagusState() {
	s.Empty(s.deny("echo x > " + filepath.Join(os.Getenv("XDG_CACHE_HOME"), "magus", "tmp", "scratch", "notes.txt")))
}

// nestedLease stands a worker's checkout in .claude/worktrees/x under a
// parent checkout. It returns the context, the parent and the nested root.
func (s *LeaseBoundarySuite) nestedLease() (context.Context, string, string) {
	parent := s.T().TempDir()
	nested := filepath.Join(parent, ".claude", "worktrees", "x")
	for _, dir := range []string{parent, nested} {
		s.Require().NoError(os.MkdirAll(filepath.Join(dir, "internal", "guard"), 0o755))
		s.Require().NoError(os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
	}
	s.Require().NoError(os.WriteFile(filepath.Join(nested, ".git"), []byte("gitdir: x\n"), 0o644))
	s.Require().NoError(os.MkdirAll(filepath.Join(parent, ".git"), 0o755))
	ctx, _ := fleetFixture(s.T(), jobtypes.Job{
		ID: "nested", Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, CheckoutRoot: nested,
		State: jobtypes.StateRunning, Registered: 1,
	})
	return ctx, parent, nested
}

func (s *LeaseBoundarySuite) TestShellWriteFromANestedCheckoutIntoItsParentIsRefused() {
	ctx, parent, nested := s.nestedLease()
	target := filepath.Join(parent, "internal", "guard", "guard.go")
	onPath := gradeLeasedWrite(ctx, Dependencies{}, "nested", target)
	s.Require().Equal(verdict.Deny, onPath.Decision)
	from := Dependencies{callDir: nested}
	s.Equal(onPath.Reason, denyWriteOutsideLease(ctx, from, "nested", "echo x > ../../../internal/guard/guard.go"))
	s.Equal(onPath.Reason, denyWriteOutsideLease(ctx, from, "nested", "cp x "+target))
}

func (s *LeaseBoundarySuite) write(rel, body string) {
	p := filepath.Join(s.root, rel)
	s.Require().NoError(os.MkdirAll(filepath.Dir(p), 0o755))
	s.Require().NoError(os.WriteFile(p, []byte(body), 0o644))
}

func (s *LeaseBoundarySuite) link(rel, target string) {
	p := filepath.Join(s.root, rel)
	s.Require().NoError(os.MkdirAll(filepath.Dir(p), 0o755))
	s.Require().NoError(os.Symlink(target, p))
}

func (s *LeaseBoundarySuite) TestSedThroughALinkToAnUndeclaredFileIsRefused() {
	s.write("docs/notes.md", "a\n")
	s.link("cmd/magus/notes.md", "../../docs/notes.md")
	s.Contains(s.deny("sed -i 's/a/b/' cmd/magus/notes.md"), "docs/notes.md")
}

func (s *LeaseBoundarySuite) TestRedirectThroughADanglingLinkIsRefused() {
	s.link("cmd/magus/new.go", "../../docs/new.go")
	s.Contains(s.deny("echo x > cmd/magus/new.go"), "docs/new.go")
}

func (s *LeaseBoundarySuite) TestToolWriteThroughADanglingLinkIsRefused() {
	s.link("cmd/magus/new.go", "../../docs/new.go")
	g := gradeLeasedWrite(s.leaseContext(), Dependencies{}, "lease-b", filepath.Join(s.root, "cmd", "magus", "new.go"))
	s.Equal(verdict.Deny, g.Decision)
	s.Contains(g.Reason, "docs/new.go")
}

func (s *LeaseBoundarySuite) TestRedirectThroughALinkIntoAnotherCheckoutIsRefused() {
	other := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(other, "magusfile.buzz"), nil, 0o644))
	s.Require().NoError(os.MkdirAll(filepath.Join(other, ".git"), 0o755))
	s.link("cmd/magus/out.go", filepath.Join(other, "out.go"))
	s.Contains(s.deny("echo x > cmd/magus/out.go"), "in another checkout")
}

func (s *LeaseBoundarySuite) TestTeeToANewUndeclaredFileIsRefused() {
	s.Contains(s.deny("echo x | tee docs/new.md"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestCopyToANewUndeclaredFileIsRefused() {
	s.Contains(s.deny("cp x docs/new.md"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestInstallToANewUndeclaredFileIsRefused() {
	s.Contains(s.deny("install -m 644 x docs/new.md"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestTouchOfANewUndeclaredFileIsRefused() {
	s.Contains(s.deny("touch docs/new.md"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestTouchOfANewFileInsideTheLeasePasses() {
	s.Empty(s.deny("touch -d 2020-01-01 cmd/magus/new.go"))
}

func (s *LeaseBoundarySuite) TestMoveToANewUndeclaredFileIsRefused() {
	s.Contains(s.deny("mv /tmp/x docs/new.md"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestCopyToANewFileInsideTheLeasePasses() {
	s.Empty(s.deny("cp x cmd/magus/new.go"))
}

func (s *LeaseBoundarySuite) TestCopyFromAnUndeclaredFilePasses() {
	s.write("docs/notes.md", "a\n")
	s.Empty(s.deny("cp docs/notes.md cmd/magus/notes.md"))
}

// binary makes s.root a magus checkout and returns its ./magus.
func (s *LeaseBoundarySuite) binary() string {
	s.write("magusfile.buzz", "")
	s.write("magus", "#!/bin/sh\n")
	return filepath.Join(s.root, "magus")
}

func (s *LeaseBoundarySuite) TestToolWriteToTheCheckoutsOwnBinaryIsRefused() {
	g := gradeLeasedWrite(s.leaseContext(), Dependencies{}, "lease-b", s.binary())
	s.Equal(verdict.Deny, g.Decision)
	s.Contains(g.Reason, "own magus binary")
}

// A lease never relinks its checkout's ./magus: no row would pin the build.
func (s *LeaseBoundarySuite) TestTheRelinkOfTheCheckoutsOwnBinaryIsRefused() {
	s.binary()
	s.Contains(s.deny("go build -o magus ./cmd/magus"), "own magus binary")
	s.Contains(s.deny("GOEXPERIMENT=jsonv2 go build -trimpath -o magus ./cmd/magus"), "own magus binary")
}

func (s *LeaseBoundarySuite) TestAnyOtherWriteOfTheCheckoutsOwnBinaryIsRefused() {
	s.binary()
	s.Contains(s.deny("go build -o magus -ldflags=-s ./cmd/magus"), "own magus binary")
	s.Contains(s.deny("cp /tmp/other magus"), "own magus binary")
}

func (s *LeaseBoundarySuite) TestMovingTheCheckoutsOwnBinaryAsideIsRefused() {
	s.binary()
	s.Contains(s.deny("mv magus magus.old"), "own magus binary")
}

func (s *LeaseBoundarySuite) TestCopyOverALinkedCheckoutsBinaryIsRefused() {
	other := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(other, "magusfile.buzz"), nil, 0o644))
	s.Contains(s.deny("cp x "+filepath.Join(other, "magus")), "own magus binary")
}

func (s *LeaseBoundarySuite) TestALeaseHoldingEveryPathStillMayNotWriteItsBinary() {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "magusfile.buzz"), nil, 0o644))
	ctx, _ := fleetFixture(s.T(), jobtypes.Job{
		ID: "all", Paths: jobtypes.Paths{Write: []string{"**"}}, CheckoutRoot: dir, State: jobtypes.StateRunning, Registered: 1,
	})
	s.Contains(denyWriteOutsideLease(ctx, Dependencies{callDir: dir}, "all", "echo x > magus"), "own magus binary")
}

func (s *LeaseBoundarySuite) TestRunningTheCheckoutsOwnBinaryPasses() {
	s.binary()
	s.Empty(s.deny("./magus run go-test . -- ./internal/guard"))
}

func (s *LeaseBoundarySuite) TestUnleasedWriteToTheBinaryIsNotGraded() {
	s.NotEqual(verdict.Deny, gradeLeasedWrite(s.leaseContext(), Dependencies{}, "", s.binary()).Decision)
	s.Empty(denyWriteOutsideLease(s.leaseContext(), Dependencies{callDir: s.root}, "", "go build -o magus ./cmd/magus"))
}

// denyProducing is deny in a workspace whose go-build declares bin/magus.
func (s *LeaseBoundarySuite) denyProducing(command string) string {
	ix := types.TargetPolicyIndex{Projects: []string{"."}, Targets: []types.TargetPolicy{{
		TargetRef: types.TargetRef{Project: ".", Target: "go-build"},
		Relinks:   "./magus", Product: "bin/magus", ProductTarget: "go-build-product",
	}}}
	deps := Dependencies{callDir: s.root, TargetPolicies: func(context.Context, string) (types.TargetPolicyIndex, bool) {
		return ix, true
	}}
	return denyWriteOutsideLease(s.leaseContext(), deps, "lease-b", command)
}

func (s *LeaseBoundarySuite) TestAWriteOverTheProductPathPasses() {
	s.binary()
	s.write("bin/magus", "#!/bin/sh\n")
	s.Empty(s.denyProducing("cp /tmp/built bin/magus"))
}

func (s *LeaseBoundarySuite) TestAWriteBesideTheProductPathIsRefused() {
	s.binary()
	s.write("bin/other", "#!/bin/sh\n")
	s.Contains(s.denyProducing("cp /tmp/built bin/other"), "bin/other")
}

func (s *LeaseBoundarySuite) TestTheProductPathLeavesTheJudgeRefused() {
	s.binary()
	s.Contains(s.denyProducing("go build -o magus ./cmd/magus"), "own magus binary")
}

func (s *LeaseBoundarySuite) TestScriptPipedIntoAShellIsJudged() {
	s.Contains(s.deny("echo 'echo x > docs/new.md' | sh"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestScriptPrintedIntoAShellIsJudged() {
	s.Contains(s.deny(`printf 'echo x > docs/new.md\n' | bash -s`), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestHereStringIntoAShellIsJudged() {
	s.Contains(s.deny("bash <<< 'echo x > docs/new.md'"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestQuotedHeredocIntoAShellIsJudged() {
	s.Contains(s.deny("sh <<'EOF'\necho x > docs/new.md\nEOF"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestAwkSystemIsJudged() {
	s.Contains(s.deny(`awk 'BEGIN { system("echo x > docs/new.md") }'`), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestAwkPipeIsJudged() {
	s.Contains(s.deny(`awk 'BEGIN { print "x" | "cat > docs/new.md" }'`), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestSedECommandIsJudged() {
	s.Contains(s.deny("sed -n '1e echo x > docs/new.md' cmd/magus/a.go"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestPhpInlineProgramIsJudged() {
	s.Contains(s.deny(`php -r 'system("echo x > docs/new.md");'`), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestOsascriptDoShellScriptIsJudged() {
	s.Contains(s.deny(`osascript -e 'do shell script "echo x > docs/new.md"'`), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestTclExecIsJudged() {
	s.Contains(s.deny("echo 'exec touch docs/new.md' | tclsh"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestVimBangCommandIsJudged() {
	s.Contains(s.deny("vim -es -c '!echo x > docs/new.md' -c q"), "docs/new.md")
}

func (s *LeaseBoundarySuite) TestPipedScriptInsideTheLeasePasses() {
	s.Empty(s.deny("echo 'echo x > cmd/magus/a.go' | sh"))
}

func (s *LeaseBoundarySuite) TestDecodedScriptPipedIntoAShellIsRefused() {
	s.Contains(s.deny("echo ZWNobyB4Cg== | base64 -d | sh"), "cannot read the script handed to sh through a pipe")
}

func (s *LeaseBoundarySuite) TestComputedHereStringIsRefused() {
	s.Contains(s.deny(`bash <<< "$(cat payload)"`), "cannot read the script")
}

func (s *LeaseBoundarySuite) TestHeredocThatExpandsIsRefused() {
	s.Contains(s.deny("sh <<EOF\necho $X\nEOF"), "cannot read the script")
}

func (s *LeaseBoundarySuite) TestAwkSystemOfAFieldIsRefused() {
	s.Contains(s.deny(`awk '{ system($0) }' cmd/magus/a.go`), "awk through system()")
}

func (s *LeaseBoundarySuite) TestSedSubstitutionThatRunsIsRefused() {
	s.Contains(s.deny(`sed 's/.*/rm &/e' cmd/magus/a.go`), "sed through s///e")
}

func (s *LeaseBoundarySuite) TestPhpShellCallOfAVariableIsRefused() {
	s.Contains(s.deny(`php -r 'system($argv[1]);' x`), "php through a shell function")
}

func (s *LeaseBoundarySuite) TestOsascriptJoinedStringIsRefused() {
	s.Contains(s.deny(`osascript -e 'do shell script "rm " & x'`), "osascript through do shell script")
}

func (s *LeaseBoundarySuite) TestVimBangThatNamesTheBufferIsRefused() {
	s.Contains(s.deny("vim -es -c '!rm %' cmd/magus/a.go"), "vim through !")
}

func (s *LeaseBoundarySuite) TestUnleasedDecodedScriptIsNotGraded() {
	s.Empty(denyWriteOutsideLease(s.leaseContext(), Dependencies{callDir: s.root}, "", "echo ZWNobyB4Cg== | base64 -d | sh"))
}

func (s *LeaseBoundarySuite) TestShellWriteInsideTheNestedCheckoutPasses() {
	ctx, _, nested := s.nestedLease()
	s.Empty(denyWriteOutsideLease(ctx, Dependencies{callDir: nested}, "nested", "echo x > internal/guard/guard.go"))
}

// RootHeldRowSuite pins what a parentless integrate row's holder may do.
type RootHeldRowSuite struct {
	suite.Suite
}

func TestRootHeldRowSuite(t *testing.T) { suite.Run(t, new(RootHeldRowSuite)) }

func (s *RootHeldRowSuite) holder(parent string, kids ...jobtypes.Job) holder {
	row := jobtypes.Job{ID: "integrate", Parent: parent, Integrates: []string{"done-a"}, State: jobtypes.StateRunning}
	st := leaseStanding{readable: true, declared: true, state: row.State, row: row, rows: append([]jobtypes.Job{row}, kids...)}
	return holder{id: row.ID, standing: func() leaseStanding { return st }, storeLease: func() string { return row.ID }}
}

func (s *RootHeldRowSuite) TestARootHoldingARowForksASibling() {
	got := childForkRebind(childFork{id: "next-row", readOnly: true}, s.holder(""), "declare a job", "fork it")
	s.False(got.refuses(), got.problem)
}

func (s *RootHeldRowSuite) TestARootEndsItsRowWithLiveChildren() {
	kid := jobtypes.Job{ID: "kid", Parent: "integrate", State: jobtypes.StateRunning}
	cmds, ok := ParseCommands("magus job exit integrate --stdin")
	s.Require().True(ok)
	got := leaseRebind(cmds[0], "", s.holder("", kid))
	s.False(got.refuses(), got.problem)
}

func (s *RootHeldRowSuite) TestAWorkerStillCannotForkOutsideItsTree() {
	got := childForkRebind(childFork{id: "next-row", readOnly: true}, s.holder("orchestrator"), "declare a job", "fork it")
	s.True(got.refuses())
}

// leaseAuthoritySuite pins lease-authority (ADR 0045): a live leased row with
// no authority is refused its work, and the lines that remedy it still run.
type leaseAuthoritySuite struct {
	suite.Suite
}

func TestLeaseAuthority(t *testing.T) {
	suite.Run(t, new(leaseAuthoritySuite))
}

func (s *leaseAuthoritySuite) standing(state jobtypes.State, authority string) leaseStanding {
	row := jobtypes.Job{ID: "w", State: state, Authority: authority}
	return leaseStanding{readable: true, declared: true, state: state, row: row}
}

// rowReader answers a fixed set of rows, as an embedder's reader would.
type rowReader []jobtypes.Job

func (r rowReader) List(context.Context, ...jobtypes.ListOption) ([]jobtypes.Job, error) {
	return slices.Clone(r), nil
}

// unauthorized is the held row as an older magus forked it, with no authority.
func (s *leaseAuthoritySuite) unauthorized() (context.Context, hookAttribution, jobtypes.Job) {
	held := jobtypes.Job{ID: "held-job", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/held/**"}}, Registered: 1}
	ctx, _ := fleetFixture(s.T(), held)
	who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	bindCaller(s.T(), ctx, who, held.ID)
	return ctx, who, held
}

func (s *leaseAuthoritySuite) TestAShellLineIsRefused() {
	d := denyUnauthorizedLease(s.standing(jobtypes.StateRunning, ""), "w", "./magus run go-test .")
	s.True(d.refused())
	s.Contains(d.Say, "lease w records no authority")
	s.Contains(d.Why, "magus job exit w")
}

func (s *leaseAuthoritySuite) TestAFileWriteIsRefused() {
	s.True(denyUnauthorizedLease(s.standing(jobtypes.StateRunning, ""), "w", "").refused())
}

func (s *leaseAuthoritySuite) TestTheRemedyLinesStillRun() {
	for _, command := range []string{"./magus describe job w", "git status", "sed -n 1,5p x", "./magus job exit w"} {
		s.False(denyUnauthorizedLease(s.standing(jobtypes.StateRunning, ""), "w", command).refused(), command)
	}
}

func (s *leaseAuthoritySuite) TestARowWithAnAuthorityIsNotRefused() {
	s.False(denyUnauthorizedLease(s.standing(jobtypes.StateRunning, "0123abcd"), "w", "./build.sh").refused())
}

func (s *leaseAuthoritySuite) TestAnEndedRowIsNotRefused() {
	s.False(denyUnauthorizedLease(s.standing(jobtypes.StatePass, ""), "w", "./build.sh").refused())
}

func (s *leaseAuthoritySuite) TestAForkInARepositoryRecordsOne() {
	ctx, _ := fleetFixture(s.T(), jobtypes.Job{ID: "held-job", State: jobtypes.StateRunning})
	row, ok := leaseRow(ctx, hookLocation(ctx, Dependencies{}), "held-job")
	s.Require().True(ok)
	s.NotEmpty(row.Authority, "the fixture's root is a repository")
}

func (s *leaseAuthoritySuite) TestJudgeRefusesWorkUnderARowWithNoAuthority() {
	ctx, who, held := s.unauthorized()
	ctx = jobs.WithSnapshot(ctx, jobs.Snapshot{Rows: []jobtypes.Job{held}})
	work := Judge(ctx, Dependencies{}, Request{Input: bashCall(s.T(), who.Session, who.Agent, "./build.sh"), Host: who.Host})
	s.Equal(string(denyRuleLeaseAuthority), work.Rule, work.Reason)
	read := Judge(ctx, Dependencies{}, Request{Input: bashCall(s.T(), who.Session, who.Agent, "sed -n 1,5p x"), Host: who.Host})
	s.NotEqual(verdict.Deny, read.Decision, read.Reason)
}

func (s *leaseAuthoritySuite) TestJudgeReadsRowsThroughTheDependenciesReader() {
	ctx, who, held := s.unauthorized()
	deps := Dependencies{JobReader: rowReader{held}}
	v := Judge(ctx, deps, Request{Input: bashCall(s.T(), who.Session, who.Agent, "./build.sh"), Host: who.Host})
	s.Equal(string(denyRuleLeaseAuthority), v.Rule, "the store's row has an authority; the reader's has none")
}

// PausedRebaseSuite judges a worker whose rebase stopped on a conflict, leaving HEAD detached.
type PausedRebaseSuite struct{ workerRevert }

func TestPausedRebaseSuite(t *testing.T) { suite.Run(t, new(PausedRebaseSuite)) }

func (s *PausedRebaseSuite) SetupTest() {
	s.build()
	s.worker.ID = "lease-job"
	s.Require().NoError(os.MkdirAll(filepath.Join(s.wt, "cmd", "magus"), 0o755))
	s.repo.commitFiles(s.wt, map[string]string{"cmd/magus/x.go": "package mine\n"})
	s.repo.git(s.wt, "checkout", "-q", "-b", "theirs", "origin/main")
	s.Require().NoError(os.MkdirAll(filepath.Join(s.wt, "cmd", "magus"), 0o755))
	s.repo.commitFiles(s.wt, map[string]string{"cmd/magus/x.go": "package theirs\n"})
	s.repo.git(s.wt, "checkout", "-q", "lease-job")
	// The conflict is the point: the rebase exits non-zero and stays paused.
	_ = exec.Command("git", "-C", s.wt, "rebase", "theirs").Run()
	s.Require().NoError(os.WriteFile(filepath.Join(s.wt, "cmd", "magus", "x.go"), []byte("package merged\n"), 0o644))
	s.repo.git(s.wt, "add", "cmd/magus/x.go")
	s.ledger()
}

func (s *PausedRebaseSuite) TestContinuesAbortsAndSkipsItsOwnBranch() {
	for _, command := range []string{"git rebase --continue", "git rebase --abort", "git rebase --skip"} {
		s.Empty(s.judge(command), "%q", command)
	}
}

func (s *PausedRebaseSuite) TestCommitsMidRebase() {
	s.Empty(s.judge("git commit -m resolved"))
}

func (s *PausedRebaseSuite) TestIsRefusedAnotherJobsBranchMidRebase() {
	s.worker.ID = "other-job"
	s.ledger()
	got := s.judge("git rebase --continue")
	s.Contains(got, "It rebases lease-job")
	s.NotContains(got, "no branch checked out")
}

func (s *PausedRebaseSuite) TestARemovedCheckoutIsNamedAsRemoved() {
	s.Empty(removedCheckout(s.worker), "the checkout exists")
	s.worker.CheckoutRoot = filepath.Join(s.repo.parent, "gone")
	got := removedCheckout(s.worker)
	s.Contains(got, "which was removed")
	s.Contains(got, "job exec lease-job")
}
