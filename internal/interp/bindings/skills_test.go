package bindings

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type skillsWorkspace struct {
	types.WorkspaceRepository
	root string
}

func (w *skillsWorkspace) Root() string { return w.root }

// wiredSkillsWorkspace is a workspace at root whose magusfile wired the skills-test harness.
func wiredSkillsWorkspace(t *testing.T, root string) *skillsWorkspace {
	t.Helper()
	ws := &skillsWorkspace{root: root}
	reg := workspace.NewWorkspaceRegistry()
	reg.AddHarness("skills-test")
	workspace.BindRegistry(ws, reg)
	t.Cleanup(func() { workspace.UnbindRegistry(ws) })
	return ws
}

const skillsScript = `
import "magus";

export fun summary() > str !> any {
    var picked = "";
    foreach (s in magus\workspace().skills()) {
        if (s.source == "local" or s.name == "magus-query") {
            picked = picked + "{s.name} {s.source} {s.current}\n";
        }
    }
    return picked;
}

export fun unknown() > void !> any {
    magus\workspace().skills(magus\SkillsOptions{name = "acme-rule"});
}

export fun removedOption() > void !> any {
    final opts: any = {"form": "full"};
    magus\workspace().skills(opts);
}
`

func skillsSession(t *testing.T, ctx context.Context) *buzz.Session {
	t.Helper()
	sess := buzz.NewSession(ctx)
	t.Cleanup(func() { _ = sess.Close() })
	RegisterModules(ctx, sess)
	RegisterMagusNamespace(ctx, sess)
	if err := DeclareMagusTypes(sess); err != nil {
		t.Fatal(err)
	}
	require.NoError(t, sess.Exec(ctx, skillsScript))
	return sess
}

func callSkills(t *testing.T, ctx context.Context, sess *buzz.Session, name string) (string, error) {
	t.Helper()
	fn, ok := sess.Exports()[name]
	require.Truef(t, ok, "exported Buzz entrypoint %s is missing", name)
	got, err := sess.CallValue(ctx, fn, nil)
	if err != nil {
		return "", err
	}
	if got.IsString() {
		return got.AsString(), nil
	}
	return "", nil
}

// TestSkillsThroughBuzzScript drives magus\workspace().skills through the VM.
// It reads the real catalog, installed the way `magus agent install` writes it.
func TestSkillsThroughBuzzScript(t *testing.T) {
	root := t.TempDir()
	fixture.WireHarness(t, agent.HarnessDescriptor{
		APIVersion: agent.HarnessAPIVersion,
		ID:         "skills-test",
		Display:    agent.HarnessDisplay{Name: "Skills test"},
		Skills:     types.HarnessSkills{Paths: []string{".agents/skills"}},
	})

	_, _, err := skillCatalog().WriteSkillTree(root, ".agents/skills", false)
	require.NoError(t, err)
	local := filepath.Join(root, ".agents/skills", "acme-rules", "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(local), 0o755))
	require.NoError(t, os.WriteFile(local, []byte("---\nname: acme-rules\ndescription: Our house rules.\n---\n\n# Acme\n"), 0o644))

	ctx := types.WithWorkspace(t.Context(), wiredSkillsWorkspace(t, root))
	sess := skillsSession(t, ctx)

	got, err := callSkills(t, ctx, sess, "summary")
	require.NoError(t, err)
	assert.Equal(t, "acme-rules local true\nmagus-query shipped true\n", got)

	_, err = callSkills(t, ctx, sess, "unknown")
	assert.ErrorContains(t, err, `no skill named "acme-rule", near matches: acme-rules`)

	_, err = callSkills(t, ctx, sess, "removedOption")
	assert.ErrorContains(t, err, `skillsOptions: SkillsOptions has no member "form"`)
}

func TestSkillsNeedsAWorkspace(t *testing.T) {
	ctx := t.Context()
	sess := skillsSession(t, ctx)
	_, err := callSkills(t, ctx, sess, "summary")
	assert.ErrorContains(t, err, "no workspace on the context")
}

const implicitOffBody = "policy:\n  allow_implicit_invocation: false\n"

// HarnessSkillsSuite pins how a harness spell declares the switches its host reads beside
// an installed skill. It also pins what install writes from the embedded spells.
type HarnessSkillsSuite struct{ suite.Suite }

func TestHarnessSkillsSuite(t *testing.T) { suite.Run(t, new(HarnessSkillsSuite)) }

func (s *HarnessSkillsSuite) load(name, skills string) (agent.HarnessDescriptor, error) {
	id := harnessSource(s.T(), name, "export fun mgs_getSkills() > HarnessSkills { return "+skills+"; }\n")
	d, _, ok, err := loadHarnessFromSpell(context.Background(), id)
	if err == nil {
		s.Require().True(ok)
	}
	return d, err
}

func (s *HarnessSkillsSuite) TestFrontmatterAndFilesDecodeIntact() {
	d, err := s.load("skills-switch-test", `HarnessSkills{paths = [".x/skills"], frontmatter = {"disable-model-invocation": "true"}, files = {"agents/openai.yaml": "policy:\n  allow_implicit_invocation: false\n"}}`)
	s.Require().NoError(err)
	s.Equal(types.HarnessSkills{
		Paths:       []string{".x/skills"},
		Frontmatter: map[string]string{"disable-model-invocation": "true"},
		Files:       map[string]string{"agents/openai.yaml": implicitOffBody},
	}, d.Skills)
}

func (s *HarnessSkillsSuite) TestAFileOutsideTheSkillDirectoryIsRefused() {
	_, err := s.load("skills-escape-test", `HarnessSkills{paths = [".x/skills"], files = {"../escape.yaml": "x"}}`)
	s.ErrorContains(err, `skills file "../escape.yaml" must be a clean path inside the skill directory`)
}

func (s *HarnessSkillsSuite) TestAnAbsoluteFileIsRefused() {
	_, err := s.load("skills-absolute-test", `HarnessSkills{paths = [".x/skills"], files = {"/etc/escape.yaml": "x"}}`)
	s.ErrorContains(err, `skills file "/etc/escape.yaml" must be a clean path inside the skill directory`)
}

func (s *HarnessSkillsSuite) TestTheShippedSpellsTurnOffDescriptionLoading() {
	declared, err := shippedHarnessSkills()
	s.Require().NoError(err)
	s.Equal(map[string]string{"disable-model-invocation": "true"}, declared["claude-code/harness"].Frontmatter)
	s.Equal(map[string]string{"disable-model-invocation": "true"}, declared["cursor/harness"].Frontmatter)
	s.Equal(map[string]string{"disable-model-invocation": "true"}, declared["opencode/harness"].Frontmatter)
	s.Equal(map[string]string{"agents/openai.yaml": implicitOffBody}, declared["codex/harness"].Files)

	got, err := agent.ShippedHostSwitches()
	s.Require().NoError(err)
	s.Equal(agent.HostSwitches{
		Frontmatter: map[string]string{"disable-model-invocation": "true"},
		Files:       map[string]string{"agents/openai.yaml": implicitOffBody},
	}, got)
}

func (s *HarnessSkillsSuite) TestInstallWritesTheShippedSwitchesIntoEverySkill() {
	root := s.T().TempDir()
	written, _, _, err := skillCatalog().InstallSkillTree(root, ".agents/skills", false, false)
	s.Require().NoError(err)
	var skills int
	for _, rel := range written {
		if filepath.Base(rel) != "SKILL.md" {
			continue
		}
		skills++
		body, err := os.ReadFile(filepath.Join(root, rel))
		s.Require().NoError(err)
		front, _, _ := strings.Cut(strings.TrimPrefix(string(body), "---\n"), "\n---\n")
		s.Contains(strings.Split(front, "\n"), "disable-model-invocation: true", rel)
		openai, err := os.ReadFile(filepath.Join(root, filepath.Dir(rel), "agents", "openai.yaml"))
		s.Require().NoError(err, rel)
		s.Equal(implicitOffBody, string(openai), rel)
	}
	s.NotZero(skills)
}
