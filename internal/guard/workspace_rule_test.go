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

	"github.com/egladman/magus/internal/agent"
	cmdtree "github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/spell"
	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/internal/workspace"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// errStaleLoad is what a ./magus older than the tree reports: it cannot load the working tree,
// and parsing the approved copy with the same binary fails the same way.
var errStaleLoad = errors.New(`magusfile: exec magusfile.buzz: [BZZ2001] buzz: import "./hack/policy/guard": buzz: line 73:14: object CommandInvocation has no field or method "vcs"`)

// unloadedDeps is a workspace whose working tree and approved copy both fail to load the
// way a binary older than the tree does.
func unloadedDeps() Dependencies { return unloadedDependencies(errStaleLoad) }

// unloadedDependencies is unloadedDeps failing with loadErr on both sides.
func unloadedDependencies(loadErr error) Dependencies {
	approvedErr := errors.New("approved magusfile: " + loadErr.Error())
	return Dependencies{
		LoadFailure:         loadErr,
		ApprovedCommandRule: func(context.Context) (workspace.CommandRule, error) { return nil, approvedErr },
		ApprovedSpawnRule:   func(context.Context) (workspace.SpawnRule, error) { return nil, approvedErr },
		ApprovedWriteRule:   func(context.Context) (workspace.WriteRule, error) { return nil, approvedErr },
		// The record a stale binary still reads: magus's own declarations.
		TargetPolicies: func(context.Context, string) (types.TargetPolicyIndex, bool) { return magusRepoPolicies, true },
	}
}

// staleFailures are the failures unloadedDeps reports on either seam.
var staleFailures = []recorder.RuleFailure{
	{Side: decidedByWorktree, Error: "the magusfile failed to load: " + errStaleLoad.Error()},
	{Side: decidedByApproved, Error: "the rule could not be resolved: approved magusfile: " + errStaleLoad.Error()},
}

// recordLoadedPolicy leaves the marker a hook call writes after a policy loads.
func recordLoadedPolicy(t *testing.T, cacheDir string) {
	t.Helper()
	RecordPolicy(t.Context(), cacheDir, "/w", PolicyState{Digest: "d1", SpawnRule: true, CommandRule: true, WriteRule: true}, false)
	require.FileExists(t, filepath.Join(cacheDir, policyMarkerFile))
}

// staleElsewhereSay is the verdict a stale-binary deny opens with outside a checkout of
// magus, where the binary judging is a PATH install.
const staleElsewhereSay = "the magus judging this cannot load this workspace's guard policy; " +
	"this workspace declares no checkout.bootstrap script, so this falls back to installing a release with `magus self update`."

// With a recorded rule set and neither side loading, the calls the policy exists to judge
// are denied with the fix, decided by the guard itself.
func TestLoadFailureDeniesGatedVerbs(t *testing.T) {
	cases := []struct{ line, verb string }{
		{"gh pr merge 412 --squash --admin", "`gh pr merge`"},
		{"git push origin HEAD:topic", "`git push`"},
		{"git -C ../other push", "`git push`"},
		{"jj git push -b topic", "`jj git push`"},
		{"./magus init --vcs git", "`magus init`"},
		{"magus -s server start", "`magus server start`"},
		{"./magus config set --global key=log.format,value=json", "`magus config set`"},
		{"./magus agent install --global /home/me/.claude/skills", "`magus agent install`"},
		{"./magus agent harness install", "`magus agent harness install`"},
	}
	for _, tc := range cases {
		t.Run(tc.line, func(t *testing.T) {
			ctx, cacheDir := spawnFixture(t)
			recordLoadedPolicy(t, cacheDir)

			v := Judge(ctx, unloadedDeps(), Request{Input: tc.line, Host: "claude-code", Session: "s1"})
			stored := shortDeny(t, cacheDir, v, denyRuleStaleBinary, staleElsewhereSay)
			assert.Contains(t, stored, fmt.Sprintf("\n%s changes state, and the guard policy that would judge it is not running:", tc.verb))

			commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
			require.Len(t, commands, 1)
			assert.Equal(t, decidedByBuiltin, callDecidedBy(commands[0]))
		})
	}
}

// ownCheckout makes the fixture's root a checkout of magus itself, with a ./magus when
// hasBinary, and returns the root. Its contract differs from the test binary's.
func ownCheckout(t *testing.T, ctx context.Context, hasBinary bool) string {
	t.Helper()
	root := hookLocation(ctx, Dependencies{}).workspace
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte(fmt.Sprintf("module %s\n\ngo 1.25\n", ownModule)), 0o644))
	if hasBinary {
		require.NoError(t, os.WriteFile(filepath.Join(root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	}
	carryContract(t, root, "config another.key\n")
	return root
}

func (s *AuthorityContractSuite) TestAnUnloadedPolicyServesHumanAuthorityRecovery() {
	moved := s.commit("another contract")
	carryOwnContract(s.T(), s.root)
	at := s.at(moved)
	asked := rulesAnswer{unloaded: true, loadFailure: errMissingMember}
	call := judgedCall{changes: true, lease: "worker"}
	s.True(denyUnloaded(s.T().Context(), &asked, call, at))
	s.Equal(denyRuleStaleBinary, asked.rule)
	s.Contains(asked.answer.Reason, s.root)
	s.Contains(asked.answer.Reason, moved[:12])
	s.Contains(asked.answer.Reason, "matches the working tree")
	s.Contains(asked.answer.Reason, "git status --short")
	s.Contains(asked.answer.Reason, "./magus job advance worker")
	s.Contains(asked.answer.Reason, "end it with `./magus job exit worker`")
	s.NotContains(asked.answer.Reason, "relink")
	s.Empty(asked.next)
}

func (s *AuthorityContractSuite) TestAnUnloadedPolicyLetsTheHolderEndItsRow() {
	moved := s.commit("another contract")
	carryOwnContract(s.T(), s.root)
	judged := func(line string) (rulesAnswer, bool) {
		asked := rulesAnswer{unloaded: true, loadFailure: errMissingMember}
		call := judgedCall{changes: true, lease: "worker", command: line, dialect: DialectBash}
		denied := denyUnloaded(s.T().Context(), &asked, call, s.at(moved))
		return asked, denied
	}
	for _, line := range []string{
		"./magus job exit worker --stdin <<'EOF'\n{}\nEOF",
		"./magus job exit worker --stdin < result.json",
		"export BAGGAGE=lease=worker && magus job exit worker",
		"./magus job reap worker",
	} {
		asked, denied := judged(line)
		s.False(denied, line)
		s.NotEqual(verdict.Deny, asked.answer.Decision, line)
	}
	for _, line := range []string{"./magus job exit worker > out.txt", "./magus job exit worker && touch x", "./magus job reap worker other"} {
		_, denied := judged(line)
		s.True(denied, line)
	}
}

// commitAuthority commits root's tree and advances every row's Authority
// to it. A leased call reads the contract at its authority, so a worker's
// fixture commits what ownCheckout wrote.
func commitAuthority(t *testing.T, ctx context.Context, root string) {
	t.Helper()
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "contract"}} {
		out, err := exec.Command("git", append([]string{"-C", root, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	// The fixture carries another contract than this binary on purpose,
	// so the setup writes past the store's skew fence the guard keeps.
	loc := hookLocation(ctx, Dependencies{}).jobs()
	loc.Skew = nil
	rules, err := builtin.AdvanceRules()
	require.NoError(t, err)
	loc.Authorizer = rules
	store := jobs.NewStore(loc)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	for _, row := range rows {
		_, err := store.AdvanceAuthority(ctx, row.ID)
		require.NoError(t, err)
	}
}

// carryContract writes lock as root's api.lock, the contract file a
// checkout of magus carries.
func carryContract(t *testing.T, root, lock string) {
	t.Helper()
	p := filepath.Join(root, "internal", "commands", "testdata", "api.lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(lock), 0o644))
}

// carryOwnContract writes into root the contract this test binary embeds,
// so the binary reads root as it was built to.
func carryOwnContract(t *testing.T, root string) {
	t.Helper()
	carryContract(t, root, string(cmdtree.Lock()))
	buzz := spell.GeneratedBuzz()
	require.NoError(t, fs.WalkDir(buzz, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(buzz, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(root, "internal", "spell", filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, body, 0o644)
	}))
	require.False(t, differs(contract.Check(root)))
}

// In a checkout of magus itself the fix is the rebuild, and the relink for a binary that
// cannot load the tree to rebuild itself.
func TestLoadFailureDenyNamesTheRebuildInMagusOwnCheckout(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)
	root := ownCheckout(t, ctx, true)

	v := Judge(ctx, unloadedDeps(), Request{Input: "git push", Host: "claude-code", Session: "s1"})
	stored := shortDeny(t, cacheDir, v, denyRuleStaleBinary, staleOwnSay(root))
	assert.Equal(t, fmt.Sprintf("%s\n"+
		"`git push` changes state, and the guard policy that would judge it is not running:\n"+
		"  worktree: the magusfile failed to load: %[2]s\n"+
		"  approved: the rule could not be resolved: approved magusfile: %[2]s\n"+
		"Edits, spawns, pushes and commands that change state wait until a magus loads the tree. "+
		"Reads, `git status` and the fix still run, and so do a holder's `magus job exit <its own job>` and a read-only scout's `magus job exec`, `magus job exit` and `magus buzz --record`. "+
		"So does getting the tree back to one a binary can be built from, each alone on its line: "+
		"`git cherry-pick`, `git merge`, `git rebase` or `git revert` with `--abort` or `--skip`, "+
		"`git cherry-pick <commit>...` to finish a series, `git worktree add`, and `git reset --keep <checkpoint>` to a revision a job row records as its checkpoint. "+
		"So do `git revert <commit>` and `git reset --keep <commit>` when every commit they undo is one no remote holds. "+
		"So do writes outside any workspace, such as memory or a scratchpad, by a file write or a shell redirect. "+
		"So does putting back a file the load error names as an import it cannot find: `git mv` onto it, `git restore` or `git checkout --` of it, or a write to it. "+
		"`git restore` and `git checkout --` also put back any other file the load error names.\n"+
		"%[4]s\n"+
		"refused: `git push`\n"+
		"see: %[3]sstale-binary/", staleOwnSay(root), errStaleLoad.Error(), ruleDocsBase, ownRemedyWhy(root)), stored)
	d := staleBinaryDenial(t.Context(), judgedCall{seam: seamCommand, what: "`git push`"}, unloadStale, failureLines(staleFailures), true, root)
	assert.Equal(t, fmt.Sprintf("%s\nrefused: `git push`\nsee: %sstale-binary/", d.full(), ruleDocsBase), stored)
}

// A checkout with no ./magus is bootstrapped, not rebuilt: there is nothing to move aside.
func TestLoadFailureDenyNamesTheBootstrapWhereThereIsNoBinary(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)
	root := ownCheckout(t, ctx, false)

	v := Judge(ctx, unloadedDeps(), Request{Input: "git push", Host: "claude-code", Session: "s1"})
	stored := shortDeny(t, cacheDir, v, denyRuleStaleBinary, noBinaryOwnSay(root))
	assert.NotContains(t, stored, "mv magus magus.old")
}

// A leased worker is told to ask the main session to run the checkout.bootstrap
// script, never to relink or rebuild.
func TestLoadFailureDenyNamesTheScriptForALeasedWorker(t *testing.T) {
	ctx, _ := fleetFixture(t, fixture.FleetLeases()[0])
	cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
	recordLoadedPolicy(t, cacheDir)
	root := ownCheckout(t, ctx, true)
	declareCheckoutHook(t, root)
	commitAuthority(t, ctx, root)

	v := Judge(ctx, unloadedDeps(), Request{Input: "git push", Host: "claude-code", Session: "s1", Lease: "lease-a"})
	assert.Equal(t, verdictWithRule(verdict.Deny, string(denyRuleStaleBinary)), unworded(v))
	assert.Contains(t, v.Reason, "ask the main session to ready this checkout with its checkout.bootstrap script")
	assert.NotContains(t, v.Reason, ward.RelinkAt(root))
	assert.NotContains(t, v.Reason, "job pin")
}

// An error in the magusfile that no newer binary would fix, in a checkout that has its
// own ./magus, keeps the gated verbs' deny, and refuses every other change by naming the
// error rather than letting it run on the built-in rules alone. Reads still run.
func TestLoadFailureOfATypoRefusesChangesNamingTheError(t *testing.T) {
	typo := errors.New("magusfile.buzz:3:1: expected expression")
	failures := []recorder.RuleFailure{
		{Side: decidedByWorktree, Error: "the magusfile failed to load: " + typo.Error()},
		{Side: decidedByApproved, Error: "the rule could not be resolved: approved magusfile: " + typo.Error()},
	}
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)
	root := ownCheckout(t, ctx, true)
	carryOwnContract(t, root)
	deps := unloadedDependencies(typo)

	push := Judge(ctx, deps, Request{Input: "git push", Host: "claude-code", Session: "s1"})
	stored := shortDeny(t, cacheDir, push, denyRulePolicyUnloaded,
		fmt.Sprintf("`git push` waits for this workspace's guard policy to load; %s.", rebuildOwnFix(root)))
	d := unloadedDenial(ctx, judgedCall{seam: seamCommand, verb: "`git push`"}, failures, true, true, hookLocation(ctx, deps).workspace)
	assert.Equal(t, fmt.Sprintf("%s\nrefused: `git push`\nsee: %spolicy-unloaded/", d.full(), ruleDocsBase), stored)
	assert.Contains(t, stored, "\nThe likeliest cause is a ./magus older than the tree.\n")

	other := Judge(ctx, deps, Request{Input: "ls -la", Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdictWithRule(verdict.Advise, string(advisoryCommandRuleFailed)), unworded(other))
	change := Judge(ctx, deps, Request{Input: "touch NOTES.md", Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Deny, change.Decision)
	assert.Contains(t, change.Reason, "this workspace's guard policy does not load, so this command waits until it does; fix this with splice: magusfile.buzz:3:1: expected expression")
}

// Every other command, the fix included, passes with the note that the policy judged
// nothing.
func TestLoadFailurePassesOtherCommandsWithTheNote(t *testing.T) {
	note := fmt.Sprintf("The working tree's magus\\guard.command rule judged nothing: %s\n\n"+
		"The approved magus\\guard.command rule judged nothing: the same error.\n\n"+
		"Only the built-in rules applied to this command.", errStaleLoad.Error())
	for _, line := range []string{
		"ls -la",
		"./magus run go-build .",
		"./magus init --dry-run",
		"git status",
		"gh pr view 412",
	} {
		t.Run(line, func(t *testing.T) {
			ctx, cacheDir := spawnFixture(t)
			recordLoadedPolicy(t, cacheDir)

			v := Judge(ctx, unloadedDeps(), Request{Input: line, Host: "claude-code", Session: "s1"})
			assert.Equal(t, verdictWithRule(verdict.Advise, string(advisoryCommandRuleFailed)), unworded(v))
			assert.Contains(t, v.Context, note)
		})
	}
	t.Run("told in full the first time", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		recordLoadedPolicy(t, cacheDir)
		want := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Context: note, Rule: string(advisoryCommandRuleFailed)}
		first := Judge(ctx, unloadedDeps(), Request{Input: "ls", Host: "claude-code", Session: "s1"})
		assert.Equal(t, want, first)
	})
}

// The note names the binary that judged and its relation to this checkout's ./magus, so a
// rule that judged nothing can be traced to the build that could not load the tree. The
// failure's own text is the same with or without it.
func TestRuleFailureNoteNamesTheJudgingBinary(t *testing.T) {
	const version = "v0.5.0-rc.3-48-gf01f3de8e"
	staleMsg := types.DiagnosticErrorf(types.GuardRuleMisdeclared, `unknown built-in rule "architecture-unbriefed"`)
	builtFrom := "It was built from another contract than the tree carries"

	t.Run("a different file than ./magus", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		recordLoadedPolicy(t, cacheDir)
		root := ownCheckout(t, ctx, true)
		other := testkit.NewWorkspace(t).WriteExecutable("magus", "#!/bin/sh\n")
		deps := unloadedDependencies(staleMsg)
		deps.Binary, deps.BinaryVersion = other, version

		v := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})

		assert.Contains(t, v.Context, fmt.Sprintf("Judged by %s (%s), which is not this checkout's ./magus. %s", other, version, builtFrom))
		assert.Contains(t, v.Context, "the hook uses ./magus when the call runs inside this checkout")
		assert.Contains(t, v.Context, rebuildOwnFix(root))
		assert.Contains(t, v.Context, "judged nothing: [MGS1045] unknown built-in rule")
	})
	t.Run("the same file as ./magus", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		recordLoadedPolicy(t, cacheDir)
		root := ownCheckout(t, ctx, true)
		deps := unloadedDependencies(staleMsg)
		deps.Binary, deps.BinaryVersion = filepath.Join(root, "magus"), version

		v := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})

		assert.Contains(t, v.Context, fmt.Sprintf("Judged by %s (%s), this checkout's ./magus. %s. Fix: %s.", deps.Binary, version, builtFrom, rebuildOwnFix(root)))
	})
	t.Run("no ./magus in the checkout", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		recordLoadedPolicy(t, cacheDir)
		root := ownCheckout(t, ctx, false)
		deps := unloadedDependencies(staleMsg)
		deps.Binary, deps.BinaryVersion = "/usr/local/bin/magus", version

		v := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})

		assert.Contains(t, v.Context, fmt.Sprintf("Judged by /usr/local/bin/magus (%s); this checkout has no ./magus.", version))
		assert.NotContains(t, v.Context, "Fix:")
		assert.NotContains(t, v.Context, filepath.Join(root, "magus"))
	})
	t.Run("a failure under the same contract names no fix", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		recordLoadedPolicy(t, cacheDir)
		root := ownCheckout(t, ctx, true)
		carryOwnContract(t, root)
		deps := unloadedDependencies(staleMsg)
		deps.Binary, deps.BinaryVersion = filepath.Join(root, "magus"), version

		v := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})

		assert.Contains(t, v.Context, fmt.Sprintf("Judged by %s (%s), this checkout's ./magus.", deps.Binary, version))
		assert.NotContains(t, v.Context, "Fix:")
	})
	t.Run("the repeat points at the first notice", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		recordLoadedPolicy(t, cacheDir)
		root := ownCheckout(t, ctx, true)
		deps := unloadedDependencies(staleMsg)
		deps.Binary, deps.BinaryVersion = filepath.Join(root, "magus"), version

		Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})
		repeat := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})

		assert.Contains(t, repeat.Context, "Judged nothing again")
		assert.NotContains(t, repeat.Context, "Judged by")
	})
}

// A worker is told what the main session runs, and the root what it runs. A
// caller that does not know its binary path leaves the note out.
func TestJudgingBinaryNoteForAWorkerNamesThePlacement(t *testing.T) {
	ctx, _ := spawnFixture(t)
	root := ownCheckout(t, ctx, true)
	at := location{workspace: root}
	stale := types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "out of date")
	judge := Dependencies{Binary: filepath.Join(root, "magus")}

	assert.Equal(t, fmt.Sprintf("Judged by %s, this checkout's ./magus. It was built from another contract than the tree carries. Fix: this workspace declares no checkout.bootstrap script, so this falls back to a release, which the main session installs with `magus self update`.", filepath.Join(root, "magus")),
		judgingBinaryNote(ctx, judge, at, stale, "lease-a"))
	assert.Equal(t, fmt.Sprintf("Judged by %s, this checkout's ./magus. It was built from another contract than the tree carries. Fix: %s.", filepath.Join(root, "magus"), rebuildOwnFix(root)),
		judgingBinaryNote(ctx, judge, at, stale, ""))
	assert.Empty(t, judgingBinaryNote(ctx, Dependencies{}, at, stale, ""))
}

// A record that registered no command rule still denies a push: nothing loaded.
func TestLoadFailureOfAnUnregisteredSeamDenies(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	RecordPolicy(t.Context(), cacheDir, "/w", PolicyState{Digest: "d1", SpawnRule: true}, false)
	v := Judge(ctx, unloadedDeps(), Request{Input: "git push", Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Deny, v.Decision)
}

// JudgedShortSuite pins what a call meets while a workspace rule judges nothing: a gated
// verb is denied naming why, and any other call runs with the note.
type JudgedShortSuite struct {
	suite.Suite
}

func TestJudgedShortSuite(t *testing.T) { suite.Run(t, new(JudgedShortSuite)) }

const raisedSay = "waits until the workspace magus\\guard.command rule stops raising; fix the error it names: "

func raisingCommandRule() workspace.CommandRule {
	return (&commandRuleProbe{err: errors.New("magus\\guard.command: the rule raised: boom")}).rule()
}

func (s *JudgedShortSuite) judgeRecorded(deps Dependencies, line string) (verdict.Judgment, string) {
	ctx, cacheDir := spawnFixture(s.T())
	recordLoadedPolicy(s.T(), cacheDir)
	return Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: "s1"}), cacheDir
}

// stored asserts v is a deny under policy-unloaded and returns the verdict behind its ref.
func (s *JudgedShortSuite) stored(cacheDir string, v verdict.Judgment) string {
	s.Require().Equal(verdictWithRule(verdict.Deny, string(denyRulePolicyUnloaded)), unworded(v), v.Context)
	ref := verdictRef.FindString(v.Reason)
	s.Require().NotEmpty(ref, v.Reason)
	blob, err := loggedPayload(cacheDir, ref)
	s.Require().NoError(err)
	return string(blob)
}

func (s *JudgedShortSuite) TestAWorkingTreeRuleThatRaisesDeniesAMerge() {
	v, cacheDir := s.judgeRecorded(Dependencies{CommandRule: raisingCommandRule()}, "gh pr merge 412 --admin")
	s.Contains(s.stored(cacheDir, v), "`gh pr merge` "+raisedSay+"worktree: the rule failed: magus\\guard.command: the rule raised: boom")
}

func (s *JudgedShortSuite) TestAnApprovedRuleThatRaisesUnderABrokenTreeDeniesAPush() {
	raises := raisingCommandRule()
	deps := Dependencies{
		LoadFailure:         errStaleLoad,
		ApprovedCommandRule: func(context.Context) (workspace.CommandRule, error) { return raises, nil },
	}
	v, cacheDir := s.judgeRecorded(deps, "git push origin HEAD:topic")
	s.Contains(s.stored(cacheDir, v), "`git push` "+raisedSay+"approved: the rule failed:")
}

func (s *JudgedShortSuite) TestARuleThatRaisesDeniesACommit() {
	v, cacheDir := s.judgeRecorded(Dependencies{CommandRule: raisingCommandRule()}, "git commit -m 'trim a fragment'")
	s.Contains(s.stored(cacheDir, v), "`git commit` "+raisedSay)
}

func (s *JudgedShortSuite) TestARuleThatRaisesPassesAReadWithTheNote() {
	v, _ := s.judgeRecorded(Dependencies{CommandRule: raisingCommandRule()}, "ls -la")
	s.Equal(verdict.Advise, v.Decision)
	s.Contains(v.Context, "the rule raised: boom")
}

// errApprovedUnresolved is a committed policy naming a type the judging binary lacks,
// while the working tree loads.
var errApprovedUnresolved = errors.New(`approved magusfile: magusfile.buzz:3:1: [BZZ1002] undefined type "CommandInvocation"`)

func approvedUnresolvedDeps() Dependencies {
	return Dependencies{
		ApprovedCommandRule: func(context.Context) (workspace.CommandRule, error) { return nil, errApprovedUnresolved },
		ApprovedWriteRule:   func(context.Context) (workspace.WriteRule, error) { return nil, errApprovedUnresolved },
	}
}

const unresolvedSay = " waits until the committed guard policy loads with this binary; "

func (s *JudgedShortSuite) TestAnApprovedResolveErrorDeniesACommit() {
	v, cacheDir := s.judgeRecorded(approvedUnresolvedDeps(), "git commit -m 'trim a fragment'")
	stored := s.stored(cacheDir, v)
	s.Contains(stored, "`git commit`"+unresolvedSay)
	s.Contains(stored, "checkout.bootstrap")
	s.Contains(stored, "\n  approved: "+errApprovedUnresolved.Error())
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorDeniesAPush() {
	v, cacheDir := s.judgeRecorded(approvedUnresolvedDeps(), "git push origin HEAD:topic")
	s.Contains(s.stored(cacheDir, v), "`git push`"+unresolvedSay)
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorDeniesAStateChange() {
	v, cacheDir := s.judgeRecorded(approvedUnresolvedDeps(), "touch NOTES.md")
	s.Contains(s.stored(cacheDir, v), "this command"+unresolvedSay)
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorPassesAReadWithTheNote() {
	v, _ := s.judgeRecorded(approvedUnresolvedDeps(), "ls -la")
	s.Equal(verdictWithRule(verdict.Advise, string(advisoryCommandRuleFailed)), unworded(v))
	s.Contains(v.Context, "the rule could not be resolved")
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorDeniesAWrite() {
	ctx, root, cacheDir := writeFixture(s.T())
	recordLoadedPolicy(s.T(), cacheDir)
	v := Judge(ctx, approvedUnresolvedDeps(), Request{Input: filepath.Join(root, "CHANGELOG.md"), IsPath: true, Host: "claude-code", Session: "s1"})
	s.Contains(s.stored(cacheDir, v), "this file write"+unresolvedSay)
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorPassesAPolicySourceEdit() {
	asked := rulesAnswer{unresolved: errApprovedUnresolved}
	call := judgedCall{seam: seamWrite, changes: true, guardSource: true, what: "this file write"}
	s.False(denyUnresolved(s.T().Context(), &asked, call, location{}))
	s.NotEqual(verdict.Deny, asked.answer.Decision)
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorKeepsARulesOwnDeny() {
	asked := rulesAnswer{unresolved: errApprovedUnresolved, answer: verdict.Verdict{Decision: verdict.Deny, Reason: "the rule's own"}}
	s.False(denyUnresolved(s.T().Context(), &asked, judgedCall{changes: true, what: "this command"}, location{}))
	s.Equal("the rule's own", asked.answer.Reason)
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorSaysTheNextCallResolvesAgain() {
	d := unresolvedDenial(judgedCall{what: "this command"}, errApprovedUnresolved, binaryFix{say: "ready it"})
	s.Contains(d.Why, "resolves the committed policy again on every call")
	s.True(strings.HasSuffix(d.Say, "; ready it."), d.Say)
}

func (s *JudgedShortSuite) TestAnApprovedResolveErrorNamesTheAgentRepairsAndThePersonsCommit() {
	d := unresolvedDenial(judgedCall{what: "this command"}, errApprovedUnresolved, binaryFix{say: "ready it"})
	s.Contains(d.Why, "`git revert` or `git reset --keep` of the unpushed commit that broke it")
	s.Contains(d.Why, "`--abort` of a stopped cherry-pick, merge or rebase")
	s.Contains(d.Why, "A new fix to a committed policy is a person's commit")
}

func (s *AuthorityContractSuite) TestAnUnresolvedApprovedSideServesHumanAuthorityRecovery() {
	moved := s.commit("another contract")
	carryOwnContract(s.T(), s.root)
	asked := rulesAnswer{unresolved: errApprovedUnresolved}
	call := judgedCall{seam: seamCommand, changes: true, lease: "worker", what: "this command"}
	s.True(denyUnresolved(s.T().Context(), &asked, call, s.at(moved)))
	s.Equal(denyRuleStaleBinary, asked.rule)
	s.Contains(asked.answer.Reason, "./magus job advance worker")
	s.Contains(asked.answer.Reason, "end it with `./magus job exit worker`")
	s.Empty(asked.next)
}

func (s *AuthorityContractSuite) TestAnUnresolvedApprovedSideLetsTheHolderEndItsRow() {
	moved := s.commit("another contract")
	carryOwnContract(s.T(), s.root)
	for _, line := range []string{"./magus job exit worker --stdin < result.json", "./magus job reap worker"} {
		asked := rulesAnswer{unresolved: errApprovedUnresolved}
		call := judgedCall{seam: seamCommand, changes: true, lease: "worker", command: line, dialect: DialectBash}
		s.False(denyUnresolved(s.T().Context(), &asked, call, s.at(moved)), line)
		s.NotEqual(verdict.Deny, asked.answer.Decision, line)
	}
}

func (s *JudgedShortSuite) TestALoadFailureWithNoRecordDeniesAGatedVerb() {
	ctx, _ := spawnFixture(s.T())
	v := Judge(ctx, unloadedDeps(), Request{Input: "gh pr merge 412 --admin", Host: "claude-code", Session: "s1"})
	s.Equal(verdict.Deny, v.Decision)
}

func (s *JudgedShortSuite) TestALoadFailureWithNoRecordPassesAReadWithTheNote() {
	ctx, _ := spawnFixture(s.T())
	v := Judge(ctx, unloadedDeps(), Request{Input: "ls -la", Host: "claude-code", Session: "s1"})
	s.Equal(verdictWithRule(verdict.Advise, string(advisoryCommandRuleFailed)), unworded(v))
}

func (s *JudgedShortSuite) TestALoadFailureWithNoRecordDeniesAStateChange() {
	ctx, _ := spawnFixture(s.T())
	v := Judge(ctx, unloadedDeps(), Request{Input: "touch NOTES.md", Host: "claude-code", Session: "s1"})
	s.Equal(ruledAs(verdict.Deny, string(denyRuleStaleBinary)), judgedAs(v))
}

// A spawn is gated; a continuation of a child already running is not.
func TestLoadFailureDeniesASpawn(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)

	// Worded like the command and write seams: the verdict inline, the rest behind the ref.
	v := Judge(ctx, unloadedDeps(), Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	stored := shortDeny(t, cacheDir, v, denyRuleStaleBinary, staleElsewhereSay)
	d := staleBinaryDenial(t.Context(), judgedCall{seam: seamSpawn, verb: "a subagent spawn", what: "a subagent spawn", changes: true},
		unloadStale, failureLines(staleFailures), false, hookLocation(ctx, Dependencies{}).workspace)
	assert.Equal(t, fmt.Sprintf("%s\nsee: %sstale-binary/", d.full(), ruleDocsBase), stored)
	spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
	require.Len(t, spawns, 1)
	assert.Equal(t, decidedByBuiltin, callDecidedBy(spawns[0]))
	assert.Equal(t, staleFailures, readSpawnBlob(t, cacheDir, spawns[0]).RuleFailures)

	cont := Judge(ctx, unloadedDeps(), Request{Input: claudeContinueEnvelope, Host: "claude-code"})
	assert.NotContains(t, []verdict.Decision{verdict.Deny, verdict.Ask}, cont.Decision, "a message is never refused: %s", cont.Reason)
	assert.Contains(t, cont.Context, "judged nothing", "the underlying workspace rule failure stays visible")
}

// A file write waits too while the binary cannot load the tree: the fix is a rebuild, not
// an edit.
func TestLoadFailureDeniesAWrite(t *testing.T) {
	ctx, root, cacheDir := writeFixture(t)
	recordLoadedPolicy(t, cacheDir)
	v := Judge(ctx, unloadedDeps(), Request{Input: filepath.Join(root, "CHANGELOG.md"), IsPath: true, Host: "claude-code", Session: "s1"})
	assert.Contains(t, shortDeny(t, cacheDir, v, denyRuleStaleBinary, staleElsewhereSay), "\nthis file write changes state")
}

// A load failure no newer binary fixes refuses a write by naming the error, and lets
// through the edit of the policy source that fixes it, with the note, and a write that
// lands under no workspace.
func TestLoadFailureOfATypoRefusesAWriteButThePolicyFix(t *testing.T) {
	ctx, root, cacheDir := writeFixture(t)
	recordLoadedPolicy(t, cacheDir)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	deps := unloadedDependencies(errors.New("magusfile.buzz:3:1: expected expression"))
	v := Judge(ctx, deps, Request{Input: filepath.Join(root, "CHANGELOG.md"), IsPath: true, Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Reason, "this file write waits until it does; fix this with splice: magusfile.buzz:3:1: expected expression")

	fix := Judge(ctx, deps, Request{Input: filepath.Join(root, "magusfile.buzz"), IsPath: true, Host: "claude-code", Session: "s1"})
	assert.NotEqual(t, verdict.Deny, fix.Decision)
	assert.Contains(t, fix.Context, "Only the built-in rules applied to this write.")

	memory := Judge(ctx, deps, Request{Input: filepath.Join(t.TempDir(), "memory.md"), IsPath: true, Host: "claude-code", Session: "s1"})
	assert.NotEqual(t, verdict.Deny, memory.Decision)
}

// A deny or an ask reached with a rule missing carries the note, so neither reads as
// judged by the whole policy.
func TestWorkspaceRuleFailureNoteRidesEveryVerdict(t *testing.T) {
	cases := []struct {
		name     string
		in, want verdict.Judgment
	}{
		{"a deny", verdict.Judgment{Decision: verdict.Deny, Reason: "no", Rule: "r"}, verdict.Judgment{Decision: verdict.Deny, Reason: "no\n\nnote", Rule: "r"}},
		{"an ask", verdict.Judgment{Decision: verdict.Ask, Reason: "approve?", Rule: "r"}, verdict.Judgment{Decision: verdict.Ask, Reason: "approve?\n\nnote", Rule: "r"}},
		{"an advise", verdict.Judgment{Decision: verdict.Advise, Context: "hint", Rule: "r"}, verdict.Judgment{Decision: verdict.Advise, Context: "hint\n\nnote", Rule: "r"}},
		{"a pass", verdict.Judgment{Decision: verdict.Defer}, verdict.Judgment{Decision: verdict.Advise, Context: "note", Rule: string(advisoryCommandRuleFailed)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, applyRuleFailureNote(tc.in, "note", advisoryCommandRuleFailed))
		})
	}
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Reason: "no"}, applyRuleFailureNote(verdict.Judgment{Decision: verdict.Deny, Reason: "no"}, "", advisoryCommandRuleFailed))
}

// An approved deny under a broken working tree names what did not run.
func TestWorkspaceRuleApprovedDenyCarriesTheNote(t *testing.T) {
	ctx, _ := spawnFixture(t)
	approved := (&commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "no watching"}}).rule()
	deps := Dependencies{
		LoadFailure:         errStaleLoad,
		ApprovedCommandRule: func(context.Context) (workspace.CommandRule, error) { return approved, nil },
	}
	v := Judge(ctx, deps, Request{Input: "gh run watch 1", Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Judgment{
		APIVersion: agent.GuardAPIVersion,
		Decision:   verdict.Deny,
		Reason: fmt.Sprintf("no watching\n\nThe working tree's magus\\guard.command rule judged nothing: %s\n\n"+
			"Only the built-in rules and the approved magus\\guard.command rule applied to this command.", staleFailures[0].Error),
		Rule: workspaceCommandRule,
	}, v)
}

// A named answer reports under its own name; an unnamed one keeps the seam's.
func TestApplyWorkspaceAnswerReportsANamedRule(t *testing.T) {
	pass := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	named := rulesAnswer{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "no", Rule: "pull-request-text"}, by: decidedByWorktree}
	v, by := applyWorkspaceAnswer(pass, "", named, workspaceCommandRule)
	assert.Equal(t, verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: "no", Rule: "workspace:pull-request-text"}, v)
	assert.Equal(t, decidedByWorktree, by)

	named.answer.Decision = verdict.Advise
	v, _ = applyWorkspaceAnswer(pass, "", named, workspaceWriteRule)
	assert.Equal(t, verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Context: "no", Rule: "workspace:pull-request-text"}, v)

	unnamed := rulesAnswer{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "no"}, by: decidedByWorktree}
	v, _ = applyWorkspaceAnswer(pass, "", unnamed, workspaceCommandRule)
	assert.Equal(t, workspaceCommandRule, v.Rule)
}

// A workspace rule's hint, the fix, reaches the judgment the agent reads.
func TestWorkspaceRuleHintReachesTheJudgment(t *testing.T) {
	ctx, _ := spawnFixture(t)
	answer := verdict.Verdict{Decision: verdict.Deny, Reason: "no watching", Hint: "read the run's log with gh run view"}
	v := Judge(ctx, Dependencies{CommandRule: (&commandRuleProbe{answer: answer}).rule()}, Request{Input: "gh run watch 1", Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Deny, v.Decision)
	assert.True(t, strings.HasPrefix(v.Reason, "no watching\n\nread the run's log with gh run view"), v.Reason)

	pass := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	answer.Decision = verdict.Ask
	v, _ = applyWorkspaceAnswer(pass, "", rulesAnswer{answer: answer, by: decidedByWorktree}, workspaceCommandRule)
	assert.Equal(t, "no watching\n\nread the run's log with gh run view", v.Reason)
	answer.Decision = verdict.Advise
	v, _ = applyWorkspaceAnswer(pass, "", rulesAnswer{answer: answer, by: decidedByWorktree}, workspaceCommandRule)
	assert.Equal(t, "no watching\n\nread the run's log with gh run view", v.Context)
}

// A named workspace deny is held to what a catalogued one is: the first firing is in full
// and stores its verdict, and a repeat is one line led by the reason's first line. It has
// no generated page, so neither cites one.
func TestNamedWorkspaceDenyIsShortenedOnRepeat(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	probe := &commandRuleProbe{answer: verdict.Verdict{
		Decision: verdict.Deny,
		Reason:   "Lead the description with the outcome.\nThe first line says what changed for a reader.",
		Rule:     "pull-request-text",
	}}
	judge := func() verdict.Judgment {
		return Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "ls", Host: "claude-code", Session: "s1"})
	}
	ref := func(reason string) string {
		_, run, ok := strings.Cut(reason, "\ndetails: ")
		require.True(t, ok, reason)
		fields := strings.Fields(run)
		return fields[len(fields)-1]
	}

	first := judge()
	assert.Equal(t, "workspace:pull-request-text", first.Rule)
	assert.True(t, strings.HasPrefix(first.Reason, probe.answer.Reason), first.Reason)
	assert.NotContains(t, first.Reason, "see: ")
	stored, err := loggedPayload(cacheDir, ref(first.Reason))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(stored), probe.answer.Reason), string(stored))

	again := judge()
	assert.Equal(t, "workspace:pull-request-text", again.Rule)
	assert.True(t, strings.HasPrefix(again.Reason, "denied again [workspace:pull-request-text]: Lead the description with the outcome.\n"), again.Reason)
	assert.NotContains(t, again.Reason, "The first line says")
	assert.NotContains(t, again.Reason, "see: ")
	_, err = loggedPayload(cacheDir, ref(again.Reason))
	require.NoError(t, err)
}

// A named rule's reasons differ call to call, so a different denial from it is not a
// repeat: shortening it to the first line would drop the findings a reader needs.
func TestNamedWorkspaceDenySpeaksInFullForADifferentReason(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &commandRuleProbe{answer: verdict.Verdict{
		Decision: verdict.Deny, Reason: "This review reply breaks the reply rules:\n  - No, [reply-opener]", Rule: "pull-request-text",
	}}
	judge := func() verdict.Judgment {
		return Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "ls", Host: "claude-code", Session: "s1"})
	}

	judge()
	probe.answer.Reason = "This review reply breaks the reply rules:\n  - As I said [reply-opener]"
	other := judge()
	assert.Contains(t, other.Reason, "As I said [reply-opener]")
	assert.False(t, strings.HasPrefix(other.Reason, "denied again"), other.Reason)
}

// An unnamed workspace deny is worded exactly as the rule wrote it, every time.
func TestUnnamedWorkspaceDenyIsUntouched(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "no listing"}}
	for range 2 {
		v := Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "ls", Host: "claude-code", Session: "s1"})
		assert.Equal(t, verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: "no listing", Rule: workspaceCommandRule}, v)
	}
}

func TestRuleFailureNoteKeepsLongDiagnosticsRetrievable(t *testing.T) {
	cache := t.TempDir()
	trace := strings.Repeat("policy load failed\n", 30)
	ctx := withSecrets(t.Context())
	report := ruleFailureReport{
		host:     "codex",
		gate:     hint.NewGate(cache, "session"),
		seam:     seamCommand,
		failures: []recorder.RuleFailure{{Side: decidedByWorktree, Error: trace}},
		answered: []string{decidedByApproved},
	}
	note := ruleFailureNote(ctx, report)
	assert.Equal(t, fmt.Sprintf("The working tree's magus\\guard.command rule judged nothing: %s\n\nOnly the built-in rules and the approved magus\\guard.command rule applied to this command.", trace), note)
	repeat := ruleFailureNote(ctx, report)
	_, ref, ok := strings.Cut(repeat, "query ref ")
	require.True(t, ok, repeat)
	assert.Equal(t, "Judged nothing again, for the reason and by the magus the first notice this session gave. Only the built-in rules and the approved magus\\guard.command rule applied to this command.\ndetails: "+hint.NextForDenial(ref).Run, repeat)
	report.failures[0].Error = "new failure\nnew trace"
	assert.Contains(t, ruleFailureNote(ctx, report), "new failure")
	full, err := loggedPayload(cache, ref)
	require.NoError(t, err)
	assert.Contains(t, string(full), trace)
}

// A load failure is told in full once a session, and a repeat names the first notice.
func TestTheLoadFailureIsSaidOncePerSession(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)
	call := func(session string) verdict.Judgment {
		return Judge(ctx, unloadedDeps(), Request{Input: "ls", Host: "claude-code", Session: session})
	}

	first := call("s1")
	repeat := call("s1")

	assert.Contains(t, first.Context, errStaleLoad.Error())
	assert.NotContains(t, repeat.Context, errStaleLoad.Error())
	assert.Contains(t, repeat.Context, "Judged nothing again")
	assert.Contains(t, repeat.Context, "query ref ")
	assert.Contains(t, call("s2").Context, errStaleLoad.Error(), "another session has not been told")
}

// A different error is a different notice, said in full.
func TestANewErrorIsSaidAgain(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)
	req := Request{Input: "ls", Host: "claude-code", Session: "s1"}
	Judge(ctx, unloadedDeps(), req)
	other := errors.New("magusfile: exec magusfile.buzz: [BZZ1007] buzz: module fs has no member \"nothing\" in this one")

	v := Judge(ctx, unloadedDependencies(other), req)

	assert.Contains(t, v.Context, other.Error())
	assert.NotContains(t, v.Context, "Judged nothing again")
}

// A worktree and its approved copy failing alike are named together and say the error once.
func TestTheSameErrorFromBothSidesPrintsOnce(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)

	v := Judge(ctx, unloadedDeps(), Request{Input: "ls", Host: "claude-code", Session: "s1"})

	assert.Equal(t, 1, strings.Count(v.Context, errStaleLoad.Error()))
	assert.Contains(t, v.Context, "The approved magus\\guard.command rule judged nothing: the same error.")
}

// A binary that is the checkout's own and current has no fix to hand the main session.
func TestACurrentBinaryIsNotSentToTheMainSession(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	recordLoadedPolicy(t, cacheDir)
	root := ownCheckout(t, ctx, true)
	carryOwnContract(t, root)
	deps := unloadedDeps()
	deps.Binary, deps.BinaryVersion = filepath.Join(root, "magus"), "v1"

	v := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1", Lease: "lease-a"})

	assert.Contains(t, v.Context, "It is current")
	assert.NotContains(t, v.Context, "main session")
	assert.NotContains(t, v.Context, "Fix:")
}

// The judging binary's line stats the checkout, so a call no rule failed on never builds it.
func TestRuleFailureNoteBuildsTheJudgingLineOnlyForAFailure(t *testing.T) {
	called := false
	r := ruleFailureReport{
		gate: hint.NewGate(t.TempDir(), "s1"), seam: seamCommand,
		judging: func() string { called = true; return "Judged by x." },
	}
	assert.Empty(t, ruleFailureNote(t.Context(), r))
	assert.False(t, called)

	r.failures = []recorder.RuleFailure{{Side: decidedByWorktree, Error: "boom"}}
	assert.Contains(t, ruleFailureNote(t.Context(), r), "Judged by x.")
	assert.True(t, called)
}

// LapseDeniesStateChangesSuite judges calls while the approved rule's resolve
// ran out of time.
type LapseDeniesStateChangesSuite struct {
	suite.Suite
}

func TestLapseDeniesStateChangesSuite(t *testing.T) {
	suite.Run(t, new(LapseDeniesStateChangesSuite))
}

func (s *LapseDeniesStateChangesSuite) denied(command, lease string) bool {
	asked := &rulesAnswer{lapse: &ruleLapse{side: decidedByApproved}}
	in := commandRuleInput{command: command, dialect: DialectBash, lease: lease}
	return denyLapse(asked, commandCall(context.Background(), in, magusRepoAt))
}

func (s *LapseDeniesStateChangesSuite) TestALeasedHarnessInstallIsDenied() {
	s.True(s.denied("./magus agent harness install", "lease-a"))
}

func (s *LapseDeniesStateChangesSuite) TestAHarnessInstallWithAFlagIsDenied() {
	s.True(s.denied("./magus agent harness install --force", ""))
}

func (s *LapseDeniesStateChangesSuite) TestServerStartIsDenied() {
	s.True(s.denied("./magus server start", ""))
}
