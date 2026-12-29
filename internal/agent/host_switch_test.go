package agent

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/types"
)

const (
	testSwitchKey  = "disable-model-invocation: true"
	testSwitchFile = "agents/openai.yaml"
	testSwitchBody = "policy:\n  allow_implicit_invocation: false\n"
)

// testHarnessSkills stands in for the embedded harness spells, which this package cannot
// run. One host reads a front matter key and one a file, as Claude Code and Codex do.
func testHarnessSkills() (map[string]types.HarnessSkills, error) {
	return map[string]types.HarnessSkills{
		"claude-code/harness": {Paths: []string{".claude/skills"}, Frontmatter: map[string]string{"disable-model-invocation": "true"}},
		"codex/harness":       {Paths: []string{".agents/skills"}, Files: map[string]string{testSwitchFile: testSwitchBody}},
	}, nil
}

type HostSwitchSuite struct {
	suite.Suite
	catalog *Catalog
}

func TestHostSwitchSuite(t *testing.T) { suite.Run(t, new(HostSwitchSuite)) }

func (s *HostSwitchSuite) SetupTest() {
	s.catalog = Default(types.KnowledgeAPIVersion)
}

func (s *HostSwitchSuite) frontMatter(body []byte) []string {
	front, _, ok := strings.Cut(strings.TrimPrefix(string(body), "---\n"), "\n---\n")
	s.Require().True(ok, "SKILL.md opens with front matter")
	return strings.Split(front, "\n")
}

func (s *HostSwitchSuite) TestEveryWrittenSkillCarriesEverySwitch() {
	dir := s.T().TempDir()
	_, _, err := s.catalog.WriteSkillTree(dir, ".agents/skills", false)
	s.Require().NoError(err)
	skills, err := s.catalog.RenderedSkills()
	s.Require().NoError(err)
	s.Require().NotEmpty(skills)
	for _, skill := range skills {
		body, err := os.ReadFile(filepath.Join(dir, ".agents/skills", skill.Name, "SKILL.md"))
		s.Require().NoError(err)
		s.Contains(s.frontMatter(body), testSwitchKey, skill.Name)
		file, err := os.ReadFile(filepath.Join(dir, ".agents/skills", skill.Name, testSwitchFile))
		s.Require().NoError(err, skill.Name)
		s.Equal(testSwitchBody, string(file), skill.Name)
	}
}

func (s *HostSwitchSuite) TestTheTarCarriesEverySwitch() {
	archive, err := s.catalog.SkillTar("skills")
	s.Require().NoError(err)
	files := map[string]string{}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		hdr, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		s.Require().NoError(err)
		body, err := io.ReadAll(reader)
		s.Require().NoError(err)
		files[hdr.Name] = string(body)
	}
	skills, err := s.catalog.RenderedSkills()
	s.Require().NoError(err)
	for _, skill := range skills {
		s.Contains(s.frontMatter([]byte(files[path.Join("skills", skill.Name, "SKILL.md")])), testSwitchKey, skill.Name)
		s.Equal(testSwitchBody, files[path.Join("skills", skill.Name, testSwitchFile)], skill.Name)
	}
}

func (s *HostSwitchSuite) TestARemovedKeyGradesStale() {
	dir := s.T().TempDir()
	_, _, err := s.catalog.WriteSkillTree(dir, ".agents/skills", false)
	s.Require().NoError(err)
	location := HarnessSkillLocation{ID: "test-host", Path: ".agents/skills"}
	s.Require().False(s.catalog.gradeDest(dir, location).Stale, "a fresh install is current")

	path := filepath.Join(dir, ".agents/skills/magus-query/SKILL.md")
	body, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(path, bytes.Replace(body, []byte(testSwitchKey+"\n"), nil, 1), 0o644))

	got := s.catalog.gradeDest(dir, location)
	s.True(got.Stale)
	s.Contains(got.Detail, "magus-query lacks front matter "+testSwitchKey+", so a host may load it when its description matches")
}

func (s *HostSwitchSuite) TestARemovedFileGradesStale() {
	dir := s.T().TempDir()
	_, _, err := s.catalog.WriteSkillTree(dir, ".agents/skills", false)
	s.Require().NoError(err)
	s.Require().NoError(os.Remove(filepath.Join(dir, ".agents/skills/magus-run", testSwitchFile)))

	got := s.catalog.gradeDest(dir, HarnessSkillLocation{ID: "test-host", Path: ".agents/skills"})
	s.True(got.Stale)
	s.Contains(got.Detail, "magus-run lacks "+testSwitchFile)
}

func (s *HostSwitchSuite) TestAnInstallWithSwitchesRetiresALegacyTwin() {
	root := s.T().TempDir()
	const dest = ".agents/skills"
	// Legacy twins predate scripts nested under the skill directory.
	const base = "magus-run"
	legacy := s.catalog.withHarnessSkills(hostSwitches{})
	defs, err := legacy.EmbeddedSkills()
	s.Require().NoError(err)
	i := slices.IndexFunc(defs, func(d AgentSkill) bool { return d.Name == base })
	s.Require().GreaterOrEqual(i, 0)
	full, err := legacy.Render(defs[i], tier.SkillVariantFull)
	s.Require().NoError(err)
	full.Description = fmt.Sprintf("Full copy of %s with worked examples. Load it when magus names it or when %s left a step underspecified.", base, base)
	for _, f := range legacy.installFiles(full) {
		body := bytes.Replace(f.body, []byte("name: "+base+"\n"), []byte("name: "+base+"-full\n"), 1)
		path := filepath.Join(root, dest, base+"-full", f.name)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, body, 0o644))
	}

	_, _, removed, err := s.catalog.InstallSkillTree(root, dest, true, false)
	s.Require().NoError(err)
	s.Equal([]string{filepath.Join(dest, base+"-full")}, removed)
	s.NoDirExists(filepath.Join(root, dest, base+"-full"))
}

func (s *HostSwitchSuite) TestConflictingDeclarationsFailNamingBoth() {
	_, err := unionHostSwitches(map[string]types.HarnessSkills{
		"a/harness": {Frontmatter: map[string]string{"disable-model-invocation": "true"}},
		"b/harness": {Frontmatter: map[string]string{"disable-model-invocation": "false"}},
	})
	s.EqualError(err, `harness spells a/harness and b/harness both declare skills frontmatter key "disable-model-invocation", as "true" and "false"`)
}

func (s *HostSwitchSuite) TestAgreeingDeclarationsMerge() {
	got, err := unionHostSwitches(map[string]types.HarnessSkills{
		"a/harness": {Frontmatter: map[string]string{"disable-model-invocation": "true"}},
		"b/harness": {Frontmatter: map[string]string{"disable-model-invocation": "true"}, Files: map[string]string{testSwitchFile: testSwitchBody}},
	})
	s.Require().NoError(err)
	s.Equal(hostSwitches{
		Frontmatter: map[string]string{"disable-model-invocation": "true"},
		Files:       map[string]string{testSwitchFile: testSwitchBody},
	}, got)
}

func (s *HostSwitchSuite) TestAKeyThatIsNotOneLineIsRefused() {
	_, err := unionHostSwitches(map[string]types.HarnessSkills{
		"a/harness": {Frontmatter: map[string]string{"policy": "a\nb"}},
	})
	s.ErrorContains(err, "harness spell a/harness: skills frontmatter \"policy\"")
}

func (s *HostSwitchSuite) TestNoLoaderRefusesTheInstall() {
	previous := RegisterShippedSkillsLoader(nil)
	s.T().Cleanup(func() { RegisterShippedSkillsLoader(previous) })

	_, _, _, err := s.catalog.InstallSkillTree(s.T().TempDir(), ".agents/skills", false, false)
	s.ErrorContains(err, "no harness spell loader is registered")
	_, err = s.catalog.SkillTar(".")
	s.ErrorContains(err, "no harness spell loader is registered")
	got := s.catalog.gradeDest(s.T().TempDir(), HarnessSkillLocation{ID: "test-host", Path: ".agents/skills"})
	s.True(got.Stale)
	s.Contains(got.Detail, "no harness spell loader is registered")
}

func (s *HostSwitchSuite) TestALoaderThatFindsNoSpellIsRefused() {
	previous := RegisterShippedSkillsLoader(func() (map[string]types.HarnessSkills, error) { return map[string]types.HarnessSkills{}, nil })
	s.T().Cleanup(func() { RegisterShippedSkillsLoader(previous) })

	_, err := shippedHostSwitches()
	s.EqualError(err, "agent: this binary embeds no harness spell, so no host switch is known")
}

func (s *HostSwitchSuite) TestWithHarnessSkillsReplacesTheShippedSwitches() {
	derived := s.catalog.withHarnessSkills(hostSwitches{Frontmatter: map[string]string{"x-test": "on"}})
	dir := s.T().TempDir()
	_, _, err := derived.WriteSkillTree(dir, "skills", false)
	s.Require().NoError(err)
	body, err := os.ReadFile(filepath.Join(dir, "skills/magus-run/SKILL.md"))
	s.Require().NoError(err)
	lines := s.frontMatter(body)
	s.Contains(lines, "x-test: on")
	s.NotContains(lines, testSwitchKey)
	s.NoFileExists(filepath.Join(dir, "skills/magus-run", testSwitchFile))
	s.Nil(s.catalog.switches, "the catalog it came from is unchanged")
}
