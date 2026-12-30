package guard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egladman/magus/internal/hint"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/stretchr/testify/suite"
)

type SkillGateSuite struct {
	suite.Suite
	workspace string
	markers   hint.Gate
}

func TestSkillGateSuite(t *testing.T) { suite.Run(t, new(SkillGateSuite)) }

func (s *SkillGateSuite) SetupTest() {
	s.workspace = s.T().TempDir()
	s.markers = hint.NewGate(s.T().TempDir(), "session-1")
}

func (s *SkillGateSuite) install(dir, skill string) {
	path := filepath.Join(s.workspace, dir, skill, "SKILL.md")
	s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
	s.Require().NoError(os.WriteFile(path, []byte("# skill\n"), 0o644))
}

func (s *SkillGateSuite) deny() string {
	return denyUntilSkillLoaded(s.markers, true, s.workspace, architectureSkill, "acting", "It carries the layers.")
}

func (s *SkillGateSuite) TestRetrospectiveRouteFollowsTheOperation() {
	s.install(".agents/skills", "magus-workspace-rules")
	offer := func(command string) verdict.Judgment {
		v := verdict.Judgment{Decision: verdict.Defer}
		offerRetrospective(s.markers, s.workspace, command, DialectBash, &v)
		return v
	}
	for _, command := range []string{
		"echo magus session show past", "magus session show --help", "magus session attention",
		"magus query -- session show", "magus buzz script/trace.buzz",
	} {
		s.Equal(verdict.Defer, offer(command).Decision, command)
	}
	const script = "magus --root . buzz --record .agents/skills/magus-workspace-rules/script/denials.buzz"
	for _, decision := range []verdict.Decision{verdict.Ask, verdict.Deny} {
		original := verdict.Judgment{Decision: decision, Reason: "earlier judgment"}
		got := original
		offerRetrospective(s.markers, s.workspace, script, DialectBash, &got)
		s.Equal(original, got)
	}
	s.Equal(verdict.Advise, offer(script).Decision)
	s.Equal(verdict.Defer, offer(script).Decision)

	s.markers = hint.NewGate(s.markers.CacheDir(), "second-agent")
	const command = "./magus --root . session show past"
	got := offer(command)
	s.Equal(verdict.Advise, got.Decision)
	s.Contains(got.Context, ".agents/skills/magus-workspace-rules/SKILL.md")
	s.Contains(got.Context, "agent install .agents/skills --force --dry-run")
	s.Equal(verdict.Defer, offer(command).Decision)

	s.markers = hint.NewGate(s.T().TempDir(), "another")
	s.Require().True(recordSkillLoad(s.markers, "magus-workspace-rules"))
	s.Equal(verdict.Defer, offer(command).Decision)
}

func (s *SkillGateSuite) TestSessionShowOffersTheSkillOnTheLiveHookOnly() {
	t := s.T()
	ctx := WithLocation(withSecrets(t.Context()), t.TempDir(), s.workspace, s.workspace)
	req := Request{Input: "magus session show previous", Session: "current", DryRun: true}
	s.NotContains(Judge(ctx, Dependencies{}, req).Context, "magus-workspace-rules")
	req.DryRun = false
	got := Judge(ctx, Dependencies{}, req)
	s.Contains(got.Context, "load Skill(magus-workspace-rules)", got.Reason)
	s.NotContains(Judge(ctx, Dependencies{}, req).Context, "magus-workspace-rules")
}

func (s *SkillGateSuite) TestCompactionRenewsOnlyTheCallersReviewReminder() {
	t := s.T()
	ctx := WithLocation(withSecrets(t.Context()), t.TempDir(), s.workspace, s.workspace)
	who := hookAttribution{Host: "codex", Session: "first"}
	at := hookLocation(ctx, Dependencies{})
	root := at.skillGate(ctx, who)
	child := at.skillGate(ctx, hookAttribution{Host: who.Host, Session: who.Session, Agent: "child"})
	s.Require().True(recordSkillLoad(root, "magus-workspace-rules"))
	s.Require().True(recordSkillLoad(child, "magus-workspace-rules"))
	s.Require().True(recordSkillLoad(root, architectureSkill.String()))

	req := Request{Host: who.Host, Input: `{"hook_event_name":"compact","session_id":"first","agent_id":""}`, DryRun: true}
	Judge(ctx, Dependencies{}, req)
	s.True(root.AlreadyFired(retrospectiveOffered))
	req.DryRun = false
	req.Session = "other"
	Judge(ctx, Dependencies{}, req)
	s.True(root.AlreadyFired(retrospectiveOffered))
	req.Session = ""
	for range 2 {
		s.Equal(verdict.Defer, Judge(ctx, Dependencies{}, req).Decision)
	}
	s.False(root.AlreadyFired(retrospectiveOffered))
	s.True(child.AlreadyFired(retrospectiveOffered))
	s.True(skillLoaded(root, architectureSkill))
	s.True(skillLoaded(root, retrospectiveSkill))
	req.Session = who.Session
	req.Input = "magus session show previous"
	s.Contains(Judge(ctx, Dependencies{}, req).Context, "magus-workspace-rules")
	s.NotContains(Judge(ctx, Dependencies{}, req).Context, "magus-workspace-rules")
}

func (s *SkillGateSuite) TestAnInstalledSkillNamesItsFileToRead() {
	s.install(".claude/skills", architectureSkill.String())
	s.Contains(s.deny(), "load Skill(magus-architecture-review) or read .claude/skills/magus-architecture-review/SKILL.md, then retry.")
}

func (s *SkillGateSuite) TestNoInstallNamesOnlyTheSkill() {
	s.Contains(s.deny(), "load Skill(magus-architecture-review), then retry.")
}

func (s *SkillGateSuite) TestAReadOfTheSkillFileClearsTheGate() {
	s.install(".claude/skills", architectureSkill.String())
	read := envelopeSkillRead(map[string]any{"file_path": filepath.Join(s.workspace, ".claude/skills/magus-architecture-review/SKILL.md")})
	s.Require().True(recordSkillLoad(s.markers, read))
	s.Empty(s.deny())
}

// An agent keeps its context when it moves to another checkout of the repository.
func (s *SkillGateSuite) TestALoadCountsInEveryCheckoutOfTheRepository() {
	t := s.T()
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"magusfile.buzz": "\n"}).Root()
	other := filepath.Join(t.TempDir(), "other")
	fixtureGit(t, repo, "worktree", "add", "-q", "--detach", other, "HEAD")
	ctx := withSecrets(t.Context())
	tools := testTools(t)
	judge := func(dryRun bool, session, cwd, tool string, input map[string]any) verdict.Judgment {
		return Judge(ctx, testDependencies(), Request{Host: "claude-code", ObservesSkillLoads: true, Tools: tools,
			DryRun: dryRun, Input: toolEnvelope(t, session, cwd, tool, input)})
	}
	write := func(dryRun bool, session string) verdict.Judgment {
		return judge(dryRun, session, other, "Write", map[string]any{"file_path": filepath.Join(other, "magusfile.buzz"), "content": "\n"})
	}
	spawn := func(session string) verdict.Judgment {
		return judge(false, session, other, "Agent", map[string]any{"description": "orchestrator/scout scout", "prompt": "Read the job."})
	}

	s.Require().Equal(string(denyBuzzUnbriefed), write(false, "unloaded").Rule)
	s.Require().Equal(string(denySpawnUnbriefed), spawn("unloaded").Rule)

	for _, skill := range []string{buzzWriteSkill.String(), multiAgentSkill.String()} {
		judge(false, "loaded", repo, "Skill", map[string]any{"skill": skill})
	}

	s.NotEqual(string(denyBuzzUnbriefed), write(true, "loaded").Rule, "a dry run reads the same markers")
	s.NotEqual(string(denyBuzzUnbriefed), write(false, "loaded").Rule)
	s.NotEqual(string(denySpawnUnbriefed), spawn("loaded").Rule)
}

func (s *SkillGateSuite) TestExpandedGuidanceFollowsTheBoundWorkerOncePerSkill() {
	t := s.T()
	who := hookAttribution{Host: "claude-code", Session: "s", Agent: "worker"}
	short := &jobtypes.Agent{Model: jobtypes.Model{Tier: "standard"}, Worker: jobtypes.Worker{Type: jobtypes.WorkerTypeResumed}}
	ctx := tierFixture(t, testModelTiers(t, who.Host),
		jobtypes.Job{ID: "worker", State: jobtypes.StateRunning},
		jobtypes.Job{ID: "other", State: jobtypes.StateRunning, Agent: short},
		jobtypes.Job{ID: "ended", State: jobtypes.StateExited},
	)
	root := hookLocation(ctx, Dependencies{}).workspace
	call := Request{Host: who.Host, Agent: who.Agent, ObservesSkillLoads: true, Tools: testTools(t)}
	load := func(req Request, skill string) verdict.Judgment {
		req.Input = toolEnvelope(t, who.Session, root, "Skill", map[string]any{"skill": skill})
		return Judge(ctx, Dependencies{}, req)
	}
	call.Lease = "worker"
	s.Equal(verdict.Defer, load(call, "magus-run").Decision, "a lease claim alone is insufficient")
	call.Lease = ""
	for _, id := range []string{"other", "ended", "worker"} {
		who.Agent, call.Agent = id, id
		bindCaller(t, ctx, who, id)
		if id != "worker" {
			s.Equal(verdict.Defer, load(call, "magus-run").Decision)
		}
	}
	call.ObservesSkillLoads = false
	s.Equal(verdict.Defer, load(call, "magus-run").Decision)
	call.ObservesSkillLoads = true
	call.DryRun = true
	s.Equal(verdict.Defer, load(call, "magus-run").Decision)
	call.DryRun = false
	s.Equal(verdict.Defer, load(call, "my-local-skill").Decision)
	s.Equal(verdict.Defer, load(call, "magus-run-full").Decision)

	got := load(call, "magus-run")
	s.Require().Equal(verdict.Advise, got.Decision, got.Reason)
	s.Contains(got.Context, "## Which project a command hits")
	s.NotContains(got.Context, "skill-stamp-format")
	s.Equal(verdict.Defer, load(call, "plugin:magus-run").Decision)
	s.Equal(verdict.Advise, load(call, "magus-query").Decision)
}
