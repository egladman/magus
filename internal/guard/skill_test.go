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
