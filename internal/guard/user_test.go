package guard

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

const userDeniesRm = `import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    if (req.command == "rm -rf build") {
        return magus\guard.deny("Not on my machine.", {"rule": "no-rm"});
    }
    return magus\guard.defer();
});
`

const userDefers = `import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict => magus\guard.defer());
`

const userSetsABuiltin = `import "magus";

magus\guard.builtins({"spawn-names-model": {"decision": "advise"}});
magus\guard.command(fun (req: CommandRequest) > GuardVerdict => magus\guard.defer());
`

// UserPolicySuite pins user.guard_policy: a person's own rules add refusals to every
// call `magus shell` judges, never lift one, and refuse with a repair while broken.
type UserPolicySuite struct {
	suite.Suite
}

func TestUserPolicySuite(t *testing.T) { suite.Run(t, new(UserPolicySuite)) }

// hookCtx is a fresh spawn fixture's context, entered from a hook.
func (s *UserPolicySuite) hookCtx() context.Context {
	ctx, _ := spawnFixture(s.T())
	return recorder.ContextWithEntryPoint(ctx, job.EntryPointHook)
}

func (s *UserPolicySuite) module(src string) string {
	path := filepath.Join(s.T().TempDir(), "guard.buzz")
	s.Require().NoError(os.WriteFile(path, []byte(src), 0o644))
	return path
}

func (s *UserPolicySuite) judge(deps Dependencies, line string) verdict.Judgment {
	return Judge(s.hookCtx(), deps, Request{Input: line, Host: "claude-code"})
}

func (s *UserPolicySuite) TestAUserDenyAddsARefusal() {
	deps := withUserPolicy(Dependencies{}, s.module(userDeniesRm))
	got := s.judge(deps, "rm -rf build")
	s.Equal(verdict.Judgment{APIVersion: got.APIVersion, Decision: verdict.Deny, Reason: got.Reason, Rule: "user:no-rm", Lease: got.Lease, LeaseFrom: got.LeaseFrom, NextSteps: got.NextSteps}, got)
	s.Contains(got.Reason, "Not on my machine.")
	s.NotEqual(verdict.Deny, s.judge(deps, "ls").Decision)
}

func (s *UserPolicySuite) TestTheDocumentedExampleDenies() {
	deps := withUserPolicy(Dependencies{}, s.module(`import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    foreach (c in req.commands) {
        if (c.program == "terraform") {
            return magus\guard.deny("Run terraform from my own terminal.", {"rule": "no-terraform"});
        }
    }
    return magus\guard.defer();
});
`))
	s.Equal("user:no-terraform", s.judge(deps, "terraform apply").Rule)
}

func (s *UserPolicySuite) TestAUserDenyAddsToAWorkspaceThatPasses() {
	probe := &commandRuleProbe{}
	deps := withUserPolicy(Dependencies{CommandRule: probe.rule()}, s.module(userDeniesRm))
	got := s.judge(deps, "rm -rf build")
	s.Equal(verdict.Judgment{APIVersion: got.APIVersion, Decision: verdict.Deny, Reason: got.Reason, Rule: "user:no-rm", Lease: got.Lease, LeaseFrom: got.LeaseFrom, NextSteps: got.NextSteps}, got)
	s.Len(probe.asked, 1, "the workspace rule still judges")
}

func (s *UserPolicySuite) TestAUserDeferCannotLoosenAWorkspaceDeny() {
	probe := &commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "The workspace says no.", Rule: "no-rm"}}
	deps := withUserPolicy(Dependencies{CommandRule: probe.rule()}, s.module(userDefers))
	got := s.judge(deps, "rm -rf build")
	s.Equal(verdict.Judgment{APIVersion: got.APIVersion, Decision: verdict.Deny, Reason: got.Reason, Rule: workspaceShellPrefix + "no-rm", Lease: got.Lease, LeaseFrom: got.LeaseFrom, NextSteps: got.NextSteps}, got)
}

func (s *UserPolicySuite) TestAModuleThatSetsABuiltinIsRefused() {
	deps := withUserPolicy(Dependencies{}, s.module(userSetsABuiltin))
	got := s.judge(deps, "ls")
	s.Equal(verdict.Judgment{APIVersion: got.APIVersion, Decision: verdict.Deny, Reason: got.Reason, Rule: userUnloadedRule, Lease: got.Lease, LeaseFrom: got.LeaseFrom, NextSteps: got.NextSteps}, got)
	s.Contains(got.Reason, `magus\guard.builtins`)
}

func (s *UserPolicySuite) TestABrokenModuleRefusesWithARunnableRepair() {
	module := s.module("import \"magus\";\n\nmagus\\guard.command(\n")
	deps := withUserPolicy(Dependencies{}, module)
	got := s.judge(deps, "ls")
	s.Equal(verdict.Judgment{APIVersion: got.APIVersion, Decision: verdict.Deny, Reason: got.Reason, Rule: userUnloadedRule, Lease: got.Lease, LeaseFrom: got.LeaseFrom, NextSteps: got.NextSteps}, got)
	s.Contains(got.Reason, userPolicyKey)
	s.Contains(got.Reason, module)
	s.Contains(got.Reason, userPolicyRepair)
	s.NotEqual(verdict.Deny, s.judge(deps, userPolicyRepair).Decision, "the repair runs while the module is broken")
	s.Equal(verdict.Deny, s.judge(deps, userPolicyRepair+" && ls").Decision, "only the repair alone on its line")
}

func (s *UserPolicySuite) TestAMissingModuleRefuses() {
	deps := withUserPolicy(Dependencies{}, filepath.Join(s.T().TempDir(), "absent.buzz"))
	got := s.judge(deps, "ls")
	s.Equal(verdict.Deny, got.Decision)
	s.Contains(got.Reason, "absent.buzz")
}

func (s *UserPolicySuite) TestADryRunIsNotJudgedByTheUserPolicy() {
	deps := withUserPolicy(Dependencies{}, s.module(userDeniesRm))
	got := Judge(s.hookCtx(), deps, Request{Input: "rm -rf build", Host: "claude-code", DryRun: true})
	s.NotEqual(verdict.Deny, got.Decision)
}

func (s *UserPolicySuite) TestTheServerIsNotJudgedByTheUserPolicy() {
	deps := withUserPolicy(Dependencies{}, s.module(userDeniesRm))
	ctx := recorder.ContextWithEntryPoint(s.hookCtx(), job.EntryPointServer)
	got := Judge(ctx, deps, Request{Input: "rm -rf build", Host: "claude-code"})
	s.NotEqual(verdict.Deny, got.Decision)
}

func (s *UserPolicySuite) TestNoKeyLeavesTheDependenciesAlone() {
	deps := withUserPolicy(Dependencies{}, "")
	s.Nil(deps.CommandRule)
	s.Nil(deps.StopRule)
}
