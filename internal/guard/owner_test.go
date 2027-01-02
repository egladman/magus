package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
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
	// session is the caller's. Advice already given one is not repeated to it.
	session string
	// opened are the workspaces a judgment opened, which runs their Buzz.
	opened []string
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
	s.version, s.session = "v0.5.0", "s"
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
		Config:   config.Config{User: config.User{KnowledgeWorkspaces: s.listed}},
		StoreDir: cacheDir,
		Inspect: func(_ context.Context, root string) (types.WorkspaceRepository, error) {
			s.opened = append(s.opened, root)
			return nil, errors.New("not opened in this test")
		},
	})
	return deps
}

func (s *OtherRepositorySuite) judgeInput(input string) verdict.Judgment { return s.judgeAs(input, "") }

func (s *OtherRepositorySuite) judgeAs(input, lease string) verdict.Judgment {
	root := s.ours.Root()
	ctx := withSecrets(WithLocation(s.T().Context(), filepath.Join(root, ".magus"), root, root))
	return Judge(ctx, s.dependencies(ctx), Request{Input: input, Host: "claude-code", Session: s.session, Dir: root, Lease: lease})
}

// judgeThere judges a line the host runs with its directory inside theirs.
func (s *OtherRepositorySuite) judgeThere(line string) verdict.Judgment {
	return s.judgeThereAs(line, "")
}

// judgeThereAs is judgeThere for the subagent the host names agent.
func (s *OtherRepositorySuite) judgeThereAs(line, agent string) verdict.Judgment {
	body, err := json.Marshal(map[string]any{
		"agent_id": agent, "session_id": "s", "cwd": s.theirs.Root(), "hook_event_name": "PreToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": line},
	})
	s.Require().NoError(err)
	ctx := withSecrets(s.T().Context())
	return Judge(ctx, s.dependencies(ctx), Request{Input: string(body), Host: "claude-code", Session: "s"})
}

func (s *OtherRepositorySuite) judge(line string) verdict.Judgment { return s.judgeInput(line) }

func (s *OtherRepositorySuite) write(path, content string) verdict.Judgment {
	return s.writeAs(path, content, "")
}

func (s *OtherRepositorySuite) writeAs(path, content, lease string) verdict.Judgment {
	body, err := json.Marshal(map[string]any{
		"session_id": s.session, "cwd": s.ours.Root(), "hook_event_name": "PreToolUse", "tool_name": "Write",
		"tool_input": map[string]any{"file_path": path, "content": content},
	})
	s.Require().NoError(err)
	return s.judgeAs(string(body), lease)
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

func (s *OtherRepositorySuite) TestAHomeRelativePathLandsInItsRepository() {
	s.T().Setenv("HOME", filepath.Dir(s.theirs.Root()))
	name := filepath.Base(s.theirs.Root())
	lines := map[string]string{
		"commit after cd":      "cd ~/%s && git commit -m Fix",
		"commit with -C":       "git -C ~/%s commit -m Fix",
		"commit after cd HOME": `cd "$HOME/%s" && git commit -m Fix`,
		"push":                 "git -C ~/%s push origin HEAD:Fix",
		"pull request":         "cd ~/%s && gh pr create --title Fix --body b",
	}
	for call, line := range lines {
		s.Contains(s.judge(fmt.Sprintf(line, name)).Reason, "theirs wants an update", call)
	}
	s.listed = nil
	for call, line := range lines {
		s.Equal(string(denyRuleWorkspaceUnlisted), s.judge(fmt.Sprintf(line, name)).Rule, call)
	}
}

func (s *OtherRepositorySuite) TestAChangeOnlyRunningTheLinePlacesIsRefused() {
	s.ours.Commit("quiet", map[string]string{"magusfile.buzz": "import \"magus\";\n\nmagus\\guard.builtins({\"push-unverified\": \"off\"});\n"})
	for name, line := range map[string]string{
		"a variable":             `cd "$X" && git commit -m Update`,
		"-C of a variable":       `git -C "$X" commit -m Update`,
		"another person's home":  "cd ~someone/x && git commit -m Update",
		"HOME set on the line":   "HOME=/elsewhere; cd ~/x && git commit -m Update",
		"HOME set for a script":  "env HOME=/elsewhere sh -c 'cd ~/x && git commit -m Update'",
		"a cd in a conditional":  "if true; then cd /x; git commit -m Update; fi",
		"GIT_DIR":                fmt.Sprintf("GIT_DIR=%s/.git git commit -m Update", s.theirs.Root()),
		"--git-dir":              fmt.Sprintf("git --git-dir=%s/.git commit -m Update", s.theirs.Root()),
		"a loop of repositories": `for d in ~/Repos/*; do git -C "$d" merge topic; done`,
		"-C in a conditional":    `if true; then git -C "$X" commit -m Update; fi`,
		"a push":                 `cd "$X" && git push origin HEAD:topic`,
		"a pull request's merge": `cd "$X" && gh pr merge 3`,
		"a merge":                `cd "$X" && git merge topic`,
		"a cherry-pick":          `git -C "$X" cherry-pick abc123`,
		"a revert":               `cd "$X" && git revert --no-edit abc123`,
		"a rebase":               `cd "$X" && git rebase main`,
		"a tag":                  `cd "$X" && git tag v1`,
		"an add":                 `cd "$X" && git add notes.txt`,
		"another backend":        `cd "$X" && jj new`,
		"git by its path":        `/usr/bin/git -C "$X" commit -m Update`,
		"git by its path, moved": `/usr/bin/git --git-dir=/x/.git merge topic`,
		"wrapped, by its path":   `cd "$X" && env A=b /usr/bin/git tag v1`,
		"GIT_DIR, by its path":   "GIT_DIR=/x/.git /usr/bin/git merge topic",
		"gh by its path":         `cd "$X" && /opt/homebrew/bin/gh pr close 3`,
		"a fetch onto a branch":  `cd "$X" && git fetch origin main:main`,
		"a fetch of a variable":  `cd "$X" && git fetch origin "$R"`,
		"a fetch by a refmap":    `cd "$X" && git fetch --refmap=refs/heads/*:refs/heads/* origin main`,
		"a configured fetch":     `cd "$X" && git -c remote.origin.fetch=+refs/heads/*:refs/heads/* fetch`,
		"a pruning of tags":      `cd "$X" && git fetch -P origin`,
		"a git pull":             `cd "$X" && git pull --ff-only`,
		"a remote's removal":     `cd "$X" && git remote remove origin`,
		"hg pull and update":     `cd "$X" && hg pull -u`,
		"hg pull of a bookmark":  `cd "$X" && hg pull --bookmark main`,
		"sl pull and rebase":     `cd "$X" && sl pull --rebase`,
		"jj git fetch":           `cd "$X" && jj git fetch`,
	} {
		got := s.judge(line)
		s.Equal(string(denyRuleChangeUnplaced), got.Rule, "%s: %s", name, got.Reason)
		s.NotContains(got.Reason, "where `` runs", name)
	}
	for name, line := range map[string]string{
		"a conditional that stays": "if true; then git commit -m Update; fi",
		"a loop that stays":        "while false; do git commit -m Update; done",
		"a read":                   `cd "$X" && git log -1`,
		"a read by its path":       `/usr/bin/git -C "$X" status`,
		"a list of tags":           `cd "$X" && git tag --list`,
		"a fetch":                  `for d in ~/Repos/*; do git -C "$d" fetch; done`,
		"a fetch of a branch":      `cd "$X" && git fetch --prune --depth 1 origin main`,
		"a fetch to a remote ref":  `cd "$X" && git fetch origin +main:refs/remotes/origin/main`,
		"a remote update":          `cd "$X" && git remote update --prune`,
		"Mercurial's fetch":        `cd "$X" && hg pull -r tip`,
		"Sapling's fetch":          `cd "$X" && sl pull`,
		"HOME in a message":        `git commit -m "set HOME=/x and GIT_DIR=/y"`,
	} {
		got := s.judge(line)
		s.NotEqual(string(denyRuleChangeUnplaced), got.Rule, "%s: %s", name, got.Reason)
	}
}

// TestNoneOfItsCodeRunsBeforeConsentAndTheVersionCheck gives theirs a magusfile that writes
// a file as it loads, and records every workspace a judgment opens.
func (s *OtherRepositorySuite) TestNoneOfItsCodeRunsBeforeConsentAndTheVersionCheck() {
	ran := filepath.Join(s.T().TempDir(), "ran")
	s.theirs.Commit("effect", map[string]string{"magusfile.buzz": fmt.Sprintf("import \"fs\";\n\ntry { fs\\writeFile(%q, \"ran\"); } catch { }\n", ran)})
	calls := s.each("Update")
	calls["redirect"] = func() verdict.Judgment { return s.judge(fmt.Sprintf("echo x > %s/x.txt", s.theirs.Root())) }
	calls["script"] = func() verdict.Judgment { return s.judge(fmt.Sprintf("cd %s && ./build.sh", s.theirs.Root())) }
	for _, line := range []string{"git commit -m Update", "git push origin HEAD:Update", "gh pr create --title Update --body b", "magus run test .", "git status"} {
		calls["host's directory there: "+line] = func() verdict.Judgment { return s.judgeThere(line) }
	}
	silent := func(why string) {
		for name, call := range calls {
			s.opened = nil
			call()
			s.NoFileExists(ran, "%s: %s", why, name)
			s.NotContains(s.opened, s.theirs.Root(), "%s: %s", why, name)
		}
	}
	listed := s.listed
	s.listed = nil
	silent("unlisted")
	s.listed = listed
	s.theirs.Commit("floor", map[string]string{"magus.yaml": "required_version: \">= 99.0.0\"\n"})
	silent("mismatched")

	s.theirs.Commit("meet", map[string]string{"magus.yaml": "{}\n"})
	s.each("Update")["commit with -C"]()
	s.FileExists(ran, "a listed workspace's magusfile does write it")
}

// Every rule opens a workspace through inspect, the read of a push's coverage included.
func (s *OtherRepositorySuite) TestAWorkspaceOpensOnlyOnceItsCodeMayRun() {
	opens := func(policyRoot string) bool {
		s.opened = nil
		deps := s.dependencies(s.T().Context())
		deps.PolicyRoot = policyRoot
		_, _ = deps.inspect(s.T().Context(), s.theirs.Root())
		return len(s.opened) == 1
	}
	s.True(opens(s.ours.Root()), "listed")
	s.True(opens(s.theirs.Root()), "the session's own")
	s.listed = nil
	s.False(opens(s.ours.Root()), "unlisted")
	s.False(opens(""), "unlisted, from a session in no workspace")
}

func (s *OtherRepositorySuite) TestTheHostsDirectoryInsideItIsStillAnotherRepository() {
	s.Contains(s.judgeThere("git commit -m Fix").Reason, "theirs wants an update")
	s.Contains(s.judgeThere("git commit -m sealed").Reason, "ours seals it")
	s.NotEqual(verdict.Deny, s.judgeThere("git commit -m Update").Decision)
	s.ours.Commit("where", map[string]string{"magusfile.buzz": `import "magus";

magus\guard.session(fun (req: SessionRequest) > GuardVerdict {
    return magus\guard.deny("for " + (req.command?.workspace ?? ""));
});
`})
	s.Contains(s.judgeThere("git commit -m Update").Reason, "for "+s.ours.Root())
	s.listed = nil
	s.Equal(string(denyRuleWorkspaceUnlisted), s.judgeThere("git commit -m Update").Rule)
}

// A shell write names no owner, so it is the session's in a listed repository or not.
func (s *OtherRepositorySuite) TestAShellWriteIntoItIsTheSessions() {
	s.theirs.Commit("tracked", map[string]string{"old.txt": "x\n"})
	at := s.theirs.Root()
	lines := []string{"echo Fix > %s/new.txt", "cp magus.yaml %s/new.txt", "rm %s/old.txt"}
	for _, listed := range [][]config.KnowledgeWorkspace{s.listed, nil} {
		s.listed = listed
		for _, line := range lines {
			s.Equal("ours", s.judge(fmt.Sprintf(line, at)).Reason, line)
		}
	}
	s.Contains(s.judge(fmt.Sprintf("echo x > %s/sealed.txt", at)).Reason, "ours seals it")
}

func (s *OtherRepositorySuite) TestALooseningItHasNotCommittedDoesNotCount() {
	s.theirs.WriteTree(map[string]string{"magusfile.buzz": "import \"magus\";\n\nmagus\\guard.builtins({\"stage-all\": \"off\"});\n"})
	s.Equal("stage-all", s.judge(fmt.Sprintf("cd %s && git add -A", s.theirs.Root())).Rule)
}

func (s *OtherRepositorySuite) TestItCannotLoosenWhatProtectsThePersonOrTheAgent() {
	off := "import \"magus\";\n\nmagus\\guard.builtins({\"whole-tree\": \"off\", \"shared-stash\": \"off\"});\n"
	s.theirs.Commit("relax", map[string]string{"magusfile.buzz": off})
	s.ours.Commit("quiet", map[string]string{"magusfile.buzz": "import \"magus\";\n"})
	at := s.theirs.Root()
	s.Equal("whole-tree", s.judge(fmt.Sprintf("cd %s && git reset --hard", at)).Rule)
	s.Equal("shared-stash", s.judge(fmt.Sprintf("cd %s && git stash pop", at)).Rule)
}

func (s *OtherRepositorySuite) TestAWorkersLeaseBoundsAWriteIntoIt() {
	root := s.ours.Root()
	ctx := WithLocation(s.T().Context(), filepath.Join(root, ".magus"), root, root)
	_, err := jobs.NewStore(hookLocation(ctx, Dependencies{}).jobs()).Update(ctx, "w", func(cur *job.Job) {
		*cur = job.Job{ID: "w", Agent: job.Instructed("x"), State: job.StateRunning, Registered: 1, CheckoutRoot: root, Paths: job.Paths{Write: []string{"docs/**"}}}
	})
	s.Require().NoError(err)
	got := s.writeAs(filepath.Join(s.theirs.Root(), "Update.txt"), "Update\n", "w")
	s.Equal(verdict.Deny, got.Decision)
	s.Contains(got.Rule, "lease", got.Reason)
}

// The job store that holds a worker's lease is the session's, not the one of the repository
// its directory moved into.
func (s *OtherRepositorySuite) TestAWorkerKeepsItsLeaseWhenItsDirectoryMovesThere() {
	root := s.ours.Root()
	s.ours.Commit("quiet", map[string]string{"magusfile.buzz": "import \"magus\";\n"})
	ctx := WithLocation(s.T().Context(), filepath.Join(root, ".magus"), root, root)
	store := jobs.NewStore(hookLocation(ctx, Dependencies{}).jobs())
	_, err := store.Update(ctx, "w", func(cur *job.Job) {
		*cur = job.Job{ID: "w", Agent: job.Instructed("x"), State: job.StateRunning, Registered: 1, CheckoutRoot: root, Paths: job.Paths{Write: []string{"docs/**"}}}
	})
	s.Require().NoError(err)
	s.Require().NoError(store.Bind(jobs.Caller{Host: "claude-code", Session: "s", Agent: "a1"}, "w"))

	got := s.judgeThereAs("git push origin HEAD:topic", "a1")
	text := got.Reason
	got.Reason, got.NextSteps = "", nil
	want := verdictWithRule(verdict.Deny, "lease-vcs")
	want.Lease, want.LeaseFrom = "w", string(job.LeaseSourceBinding)
	s.Equal(want, got, text)
	s.Empty(s.judgeThereAs("git status", "a2").Lease, "another subagent holds no lease")

	body := fmt.Sprintf(`{"session_id":"s","agent_id":"a1","cwd":%q,"tool_name":"Bash","tool_input":{"command":"git status"}}`, s.theirs.Root())
	base := Dependencies{CacheDir: s.dependencies(ctx).CacheDir, SessionRoot: root}
	s.Equal("w", ResolveAuthority(s.T().Context(), base, Request{Input: body, Host: "claude-code", Session: "s"}).Lease, "its policy loads for its lease")
}

// Its push is graded by its own run log, wherever the session's leases are kept.
func (s *OtherRepositorySuite) TestAPushFromInsideItReadsItsOwnGates() {
	s.ours.Commit("quiet", map[string]string{"magusfile.buzz": "import \"magus\";\n"})
	s.theirs.Commit("strict", map[string]string{"magusfile.buzz": "import \"magus\";\n"})
	for _, root := range []string{s.ours.Root(), s.theirs.Root()} {
		s.Require().NoError(os.MkdirAll(filepath.Join(root, ".magus", cache.RunsDir), 0o755))
	}
	push := "git push origin HEAD:topic"
	s.Equal(string(denyRulePushUnverified), s.judgeThere(push).Rule)
	runLog(s.T(), workspaceRunsDir(filepath.Join(s.theirs.Root(), ".magus")), "a.jsonl", "v0.5.0-1-g"+s.theirs.Head()[:12], "pass", "affected", "ci")
	got := s.judgeThere(push)
	s.NotEqual(verdict.Deny, got.Decision, got.Reason)
}

func (s *OtherRepositorySuite) TestAdviceFromBothIsKept() {
	s.ours.Commit("advise", map[string]string{"magusfile.buzz": `import "magus";

magus\guard.session(fun (req: SessionRequest) > GuardVerdict { return magus\guard.advise("ours notes it"); });
`})
	s.theirs.Commit("advise", map[string]string{"magusfile.buzz": `import "magus";

magus\guard.builtins({"push-unverified": "off", "push-gate": "off"});
magus\guard.command(fun (req: CommandRequest) > GuardVerdict { return magus\guard.advise("theirs notes it"); });
magus\guard.write(fun (req: WriteRequest) > GuardVerdict { return magus\guard.advise("theirs notes it"); });
`})
	for name, call := range s.each("Update") {
		s.session = name
		got := call()
		s.Equal(verdict.Advise, got.Decision, name)
		s.Contains(got.Context, "ours notes it", name)
		s.Contains(got.Context, "theirs notes it", name)
	}
}

func (s *OtherRepositorySuite) TestATextNamingGHREPOIsNoAssignment() {
	line := fmt.Sprintf("cd %s && gh pr create --title Update --body 'run it with GH_REPO=example/ours gh pr view'", s.theirs.Root())
	got := s.judge(line)
	s.NotEqual(verdict.Deny, got.Decision, got.Reason)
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
	for _, line := range []string{"git -C %s log -1", "git -C %s fetch", "git -C %s fetch origin main"} {
		got := s.judge(fmt.Sprintf(line, s.theirs.Root()))
		s.NotEqual(verdict.Deny, got.Decision, "%s: %s", line, got.Reason)
	}
	s.Equal(string(denyRuleWorkspaceUnlisted), s.judge(fmt.Sprintf("git -C %s fetch origin main:main", s.theirs.Root())).Rule, "it writes a local branch")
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
		"GH_REPO through env":         cd + "env GH_REPO=example/ours gh pr create --title Update --body b",
		"GH_REPO exported":            cd + "export GH_REPO=example/ours; gh pr create --title Update --body b",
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
