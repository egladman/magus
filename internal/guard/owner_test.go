package guard

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
)

// OtherRepositorySuite judges calls from a session of one repository that land in another.
// The session's house style refuses everything, so a call it is asked about says "ours".
type OtherRepositorySuite struct {
	suite.Suite
	ours, theirs *testkit.Repo
	// listed are the workspaces the person's config names.
	listed []config.KnowledgeWorkspace
	// version is the judging magus.
	version string
}

func TestOtherRepositorySuite(t *testing.T) {
	suite.Run(t, new(OtherRepositorySuite))
}

// A name no rule carries would leave that rule at the session's settings in silence.
func TestOwnerSettledNamesRealRules(t *testing.T) {
	compiled := builtin.Defaults()
	for _, rule := range ownerSettled {
		assert.Contains(t, compiled, string(rule))
	}
}

const (
	oursMagusfile = `import "magus";

magus\guard.session(fun (req: SessionRequest) > GuardVerdict {
    if (req.command -> command) {
        if (command.command.indexOf("sealed") != null) { return magus\guard.deny("ours seals it"); }
    }
    if (req.write -> write) {
        if (write.path.indexOf("sealed") != null) { return magus\guard.deny("ours seals it"); }
    }
    return magus\guard.defer();
});
magus\guard.command(fun (req: CommandRequest) > GuardVerdict { return magus\guard.deny("ours"); });
magus\guard.write(fun (req: WriteRequest) > GuardVerdict { return magus\guard.deny("ours"); });
`
	theirsMagusfile = `import "magus";

magus\guard.builtins({"push-unverified": "off", "push-gate": "off"});
magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    if (req.lease != null or req.ownedCheckouts.len() != 0) { return magus\guard.deny("theirs sees our job rows"); }
    foreach (c in req.commands) {
        if (c.args.join(" ").indexOf("Fix") != null) { return magus\guard.deny("theirs wants an update"); }
    }
    return magus\guard.defer();
});
magus\guard.write(fun (req: WriteRequest) > GuardVerdict {
    if (req.content.indexOf("Fix") != null) { return magus\guard.deny("theirs wants an update"); }
    return magus\guard.defer();
});
`
)

func (s *OtherRepositorySuite) SetupTest() {
	testkit.Isolate(s.T())
	s.version = "v0.5.0"
	s.ours = s.clone("ours", oursMagusfile)
	s.theirs = s.clone("theirs", theirsMagusfile)
	s.listed = []config.KnowledgeWorkspace{{Name: "theirs", Path: s.theirs.Root()}}
}

func (s *OtherRepositorySuite) clone(name, magusfile string) *testkit.Repo {
	files := map[string]string{".gitignore": ".magus/\n", "magus.yaml": "{}\n"}
	if magusfile != "" {
		files["magusfile.buzz"] = magusfile
	}
	repo := testkit.NewRepository(s.T(), files)
	repo.Git("remote", "add", "origin", fmt.Sprintf("git@github.com:example/%s.git", name))
	return repo
}

func (s *OtherRepositorySuite) dependencies(ctx context.Context) Dependencies {
	root := s.ours.Root()
	cacheDir := func(of string) (string, error) { return filepath.Join(cmp.Or(of, root), ".magus"), nil }
	deps, _ := NewDependencies(ctx, Wiring{
		Root: root, CacheDir: cacheDir, BinaryVersion: s.version,
		Config: config.Config{User: config.User{KnowledgeWorkspaces: s.listed}},
	})
	return deps
}

func (s *OtherRepositorySuite) judgeInput(input string) verdict.Judgment {
	root := s.ours.Root()
	ctx := withSecrets(WithLocation(s.T().Context(), filepath.Join(root, ".magus"), root, root))
	return Judge(ctx, s.dependencies(ctx), Request{Input: input, Host: "claude-code", Session: "s", Dir: root})
}

func (s *OtherRepositorySuite) judge(line string) verdict.Judgment { return s.judgeInput(line) }

func (s *OtherRepositorySuite) write(path, content string) verdict.Judgment {
	body, err := json.Marshal(map[string]any{
		"session_id": "s", "cwd": s.ours.Root(), "hook_event_name": "PreToolUse", "tool_name": "Write",
		"tool_input": map[string]any{"file_path": path, "content": content},
	})
	s.Require().NoError(err)
	return s.judgeInput(string(body))
}

// each is every kind of call that can land in theirs, saying word.
func (s *OtherRepositorySuite) each(word string) map[string]func() verdict.Judgment {
	at := s.theirs.Root()
	line := func(l string) func() verdict.Judgment { return func() verdict.Judgment { return s.judge(l) } }
	return map[string]func() verdict.Judgment{
		"commit with -C":  line(fmt.Sprintf("git -C %s commit -m %q", at, word)),
		"commit after cd": line(fmt.Sprintf("cd %s && git commit -m %q", at, word)),
		"push":            line(fmt.Sprintf("git -C %s push origin HEAD:%s", at, word)),
		"pull request":    line(fmt.Sprintf("cd %s && gh pr create --title %q --body b", at, word)),
		"merge":           line(fmt.Sprintf("cd %s && gh pr merge %s", at, word)),
		"write":           func() verdict.Judgment { return s.write(filepath.Join(at, word+".txt"), word+"\n") },
	}
}

func (s *OtherRepositorySuite) TestItsOwnHouseStyleAdmitsACall() {
	for name, call := range s.each("Update") {
		got := call()
		s.NotEqual(verdict.Deny, got.Decision, "%s: %s", name, got.Reason)
	}
}

func (s *OtherRepositorySuite) TestItsOwnHouseStyleRefusesACall() {
	for name, call := range s.each("Fix") {
		got := call()
		s.Equal(verdict.Deny, got.Decision, name)
		s.Contains(got.Reason, fmt.Sprintf("the policy of %s", s.theirs.Root()), name)
		s.Contains(got.Reason, "theirs wants an update", name)
	}
}

func (s *OtherRepositorySuite) TestTheSessionsRuleFollowsItThere() {
	for name, call := range s.each("sealed") {
		got := call()
		s.Contains(got.Reason, "ours seals it", name)
		s.Equal("workspace:session", got.Rule, name)
	}
}

func (s *OtherRepositorySuite) TestTheSessionsRuleRunsAtHome() {
	s.Contains(s.judge("git commit -m sealed").Reason, "ours seals it")
	s.Contains(s.write(filepath.Join(s.ours.Root(), "sealed.txt"), "x").Reason, "ours seals it")
}

func (s *OtherRepositorySuite) TestACallAtHomeKeepsItsHouseStyle() {
	s.Equal("ours", s.judge("git commit -m Update").Reason)
	s.Equal("ours", s.write(filepath.Join(s.ours.Root(), "notes.txt"), "Update").Reason)
}

func (s *OtherRepositorySuite) TestALineTouchingBothIsJudgedByBoth() {
	there := fmt.Sprintf("git -C %s commit -m ", s.theirs.Root())
	s.Equal("ours", s.judge(there+"Update && git commit -m Update").Reason, "ours refuses its own half")

	s.ours.Commit("quiet", map[string]string{"magusfile.buzz": "import \"magus\";\n\nmagus\\guard.command(fun (req: CommandRequest) > GuardVerdict { return magus\\guard.defer(); });\n"})
	s.NotEqual(verdict.Deny, s.judge(there+"Update && git commit -m Fix").Decision, "theirs does not read our half")
	s.Contains(s.judge(fmt.Sprintf("git commit -m Update && %sFix", there)).Reason, "theirs wants an update")
}

func (s *OtherRepositorySuite) TestACallOnlyRunningTheLinePlacesStaysHome() {
	s.Equal("ours", s.judge(`cd "$X" && git commit -m Update`).Reason)
}

func (s *OtherRepositorySuite) TestAnUnlistedWorkspaceIsRefusedNamingTheEntry() {
	s.listed = nil
	for name, call := range s.each("Update") {
		got := call()
		s.Equal(verdictWithRule(verdict.Deny, string(denyRuleWorkspaceUnlisted)), unworded(got), name)
		s.Contains(got.Reason, fmt.Sprintf("path: %s", s.theirs.Root()), name)
		s.Contains(got.Reason, "a session started in "+s.theirs.Root(), name)
	}
}

func (s *OtherRepositorySuite) TestAReadOfAnUnlistedWorkspacePasses() {
	s.listed = nil
	s.ours.Commit("quiet", map[string]string{"magusfile.buzz": "import \"magus\";\n"})
	s.NotEqual(verdict.Deny, s.judge(fmt.Sprintf("git -C %s log -1", s.theirs.Root())).Decision)
}

func (s *OtherRepositorySuite) TestARepositoryWithNoMagusfileHasNoHouseStyle() {
	s.listed = nil
	s.theirs = s.clone("plain", "")
	for name, call := range s.each("Fix") {
		if name == "push" {
			// push-gate's settings stay the session's where the owner sets none.
			continue
		}
		got := call()
		s.NotEqual(verdict.Deny, got.Decision, "%s: %s", name, got.Reason)
	}
}

func (s *OtherRepositorySuite) TestAPolicyThatDoesNotLoadRefusesACallNamingWhy() {
	s.theirs.Commit("break", map[string]string{"magusfile.buzz": "import \"gone\";\n"})
	for name, call := range s.each("Update") {
		got := call()
		s.Equal(verdict.Deny, got.Decision, name)
		s.Contains(got.Reason, `import "gone": module not found`, name)
	}
}

func (s *OtherRepositorySuite) TestAnOlderMagusIsRefusedBeforeTheirPolicyRuns() {
	s.theirs.Commit("floor", map[string]string{"magus.yaml": "required_version: \">= 99.0.0\"\n"})
	for name, call := range s.each("Update") {
		got := call()
		s.Equal(string(denyRuleWorkspaceVersionMismatch), got.Rule, name)
		s.Contains(got.Reason, ">= 99.0.0", name)
		s.Contains(got.Reason, "v0.5.0", name)
		s.Contains(got.Reason, "a session started in "+s.theirs.Root(), name)
	}
}

func (s *OtherRepositorySuite) TestAnotherContractIsRefusedBeforeTheirPolicyRuns() {
	s.theirs.WriteTree(map[string]string{"go.mod": fmt.Sprintf("module %s\n\ngo 1.26\n", ownModule)})
	carryContract(s.T(), s.theirs.Root(), "config another.key\n")
	s.theirs.Commit("contract", nil)
	for name, call := range s.each("Update") {
		got := call()
		s.Equal(string(denyRuleWorkspaceVersionMismatch), got.Rule, name)
		s.Contains(got.Reason, "another contract", name)
		s.Contains(got.Reason, "a session started in "+s.theirs.Root(), name)
	}
}

func (s *OtherRepositorySuite) TestAWorktreeOfTheSessionsRepositoryIsHome() {
	s.listed = nil
	wt := s.ours.AddWorktree("topic")
	s.Equal("ours", s.judge(fmt.Sprintf("git -C %s commit -m Update", wt.Root())).Reason)
	s.Equal("ours", s.write(filepath.Join(wt.Root(), "notes.txt"), "Update").Reason)
}

func (s *OtherRepositorySuite) TestAWorktreeOfAListedRepositoryIsListed() {
	s.theirs = s.theirs.AddWorktree("topic")
	s.TestItsOwnHouseStyleRefusesACall()
}

func (s *OtherRepositorySuite) TestAPullRequestNamingAnotherRepositoryIsRefused() {
	s.ours.Commit("quiet", map[string]string{"magusfile.buzz": "import \"magus\";\n"})
	cd := fmt.Sprintf("cd %s && ", s.theirs.Root())
	for name, line := range map[string]string{
		"--repo":                      cd + "gh pr create --repo example/ours --title Update --body b",
		"the last --repo wins":        cd + "gh pr create --repo example/theirs -R example/ours --title Update --body b",
		"a variable":                  cd + `gh pr create --repo "$REPO" --title Update --body b`,
		"a URL":                       cd + "gh pr edit https://github.com/example/ours/pull/3 --title Update",
		"GH_REPO":                     cd + "GH_REPO=example/ours gh pr create --title Update --body b",
		"from the session's checkout": "gh pr create --repo example/theirs --title Update --body b",
	} {
		got := s.judge(line)
		s.Equal(string(denyRulePullRequestCheckout), got.Rule, name)
		s.Contains(got.Reason, "from a checkout of that repository", name)
	}
}

func (s *OtherRepositorySuite) TestAMisplacedPullRequestIsNamedBeforeAnyOtherRefusal() {
	line := fmt.Sprintf("cd %s && git add -A && gh pr create --repo example/ours --title Update --body b", s.theirs.Root())
	s.Equal(string(denyRulePullRequestCheckout), s.judge(line).Rule)
}

func (s *OtherRepositorySuite) TestAPullRequestNamingARemoteOfItsCheckoutPasses() {
	s.theirs.Git("remote", "add", "upstream", "https://github.com/upstream/theirs")
	cd := fmt.Sprintf("cd %s && ", s.theirs.Root())
	for name, line := range map[string]string{
		"origin":             cd + "gh pr create --repo example/theirs --title Update --body b",
		"a fork's upstream":  cd + "gh pr create --repo upstream/theirs --title Update --body b",
		"a host":             cd + "gh pr create --repo github.com/example/theirs --title Update --body b",
		"its URL":            cd + "gh pr edit https://github.com/example/theirs/pull/3 --title Update",
		"a URL in the title": cd + "gh pr create --title 'Update https://github.com/example/ours/pull/3' --body b",
	} {
		got := s.judge(line)
		s.NotEqual(verdict.Deny, got.Decision, "%s: %s", name, got.Reason)
	}
}

func (s *OtherRepositorySuite) TestItsOwnSettingsDecideTheCompiledRules() {
	line := fmt.Sprintf("cd %s && git add -A", s.theirs.Root())
	s.Equal("stage-all", s.judge(line).Rule)
	s.theirs.Commit("relax", map[string]string{"magusfile.buzz": "import \"magus\";\n\nmagus\\guard.builtins({\"stage-all\": \"off\"});\n"})
	s.NotEqual(verdict.Deny, s.judge(line).Decision)
	s.Equal("stage-all", s.judge(fmt.Sprintf("%s && cd %s && git add -A", line, s.ours.Root())).Rule, "the stricter of two owners")
}

func (s *OtherRepositorySuite) TestItsShellRulesJudgeACallToo() {
	s.theirs.Commit("shell", map[string]string{"magusfile.buzz": "import \"magus\";\n\nmagus\\guard.shell({\"name\": \"no-tags\", \"decision\": \"deny\", \"program\": \"git\", \"args\": [\"tag\"], \"reason\": \"theirs tags nothing\"});\n"})
	s.Contains(s.judge(fmt.Sprintf("cd %s && git tag v1", s.theirs.Root())).Reason, "theirs tags nothing")
	s.NotContains(s.judge("git tag v1").Reason, "theirs tags nothing", "a call at home")
}

func (s *OtherRepositorySuite) TestItsMarkersStayWithTheSession() {
	s.theirs.Commit("once", map[string]string{"magusfile.buzz": `import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    if (magus\guard.once("told")) { return magus\guard.advise("theirs says it once"); }
    return magus\guard.defer();
});
`})
	line := fmt.Sprintf("git -C %s commit -m Update", s.theirs.Root())
	s.Contains(s.judge(line).Context, "theirs says it once")
	s.NotContains(s.judge(line).Context, "theirs says it once")
	entries, err := os.ReadDir(filepath.Join(s.theirs.Root(), ".magus", "hints"))
	s.True(os.IsNotExist(err) || len(entries) == 0, "%v", entries)
}

func (s *OtherRepositorySuite) TestAPolicyWithNoSessionRuleIsToldOnce() {
	s.ours.Commit("old", map[string]string{"magusfile.buzz": "import \"magus\";\n\nmagus\\guard.command(fun (req: CommandRequest) > GuardVerdict { return magus\\guard.deny(\"ours\"); });\n"})
	line := fmt.Sprintf("git -C %s commit -m Update", s.theirs.Root())
	s.Contains(s.judge(line).Context, `magus\guard.session`)
	s.NotContains(s.judge(line).Context, `magus\guard.session`)
}

func (s *OtherRepositorySuite) TestLoadingItLeavesTheSessionsPendingSnapshotAlone() {
	slot := &snapshotWrite{}
	ctx := context.WithValue(s.T().Context(), snapshotWriteKey{}, slot)
	deps := s.dependencies(ctx)
	slot.write = nil
	theirs, err := deps.RulesOf(ctx, s.theirs.Root())
	s.Require().NoError(err)
	s.Require().NotNil(theirs.CommandRule)
	s.Nil(slot.write)
}

// Markers kept in one place would let one policy's once key silence another's.
func (s *OtherRepositorySuite) TestTwoOwnersKeepMarkersApart() {
	once := `import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    if (magus\guard.once("told")) { return magus\guard.advise("said once"); }
    return magus\guard.defer();
});
`
	third := s.clone("third", once)
	s.listed = append(s.listed, config.KnowledgeWorkspace{Name: "third", Path: third.Root()})
	s.theirs.Commit("once", map[string]string{"magusfile.buzz": once})
	for _, repo := range []*testkit.Repo{s.theirs, third} {
		s.Contains(s.judge(fmt.Sprintf("git -C %s commit -m Update", repo.Root())).Context, "said once", repo.Root())
	}
}
