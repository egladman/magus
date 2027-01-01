package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"text/template"
	"text/template/parse"

	"github.com/egladman/magus/internal/hint"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestMain(m *testing.M) {
	RegisterShippedSkillsLoader(testHarnessSkills)
	testkit.Main(m)
}

// TestLocalSkillNameIsReserved keeps magus out of the one name a workspace is
// told it owns.
//
// The magus-workspace-rules skill teaches workspaces to put their own rules in a skill
// magus does not ship, and names magus-local-development as the convention. Shipping a
// skill by that name later would not conflict loudly: install --force writes
// the shipped body straight over the workspace's file, on every machine, at
// once. Someone would have to reconstruct the rules from git history, if they
// were committed at all.
func TestLocalSkillNameIsReserved(t *testing.T) {
	for _, source := range skillSources {
		assert.NotEqual(t, LocalSkillName, source.name,
			"%q is reserved for a workspace's own rules; magus shipping a skill by that name would overwrite them on the next install --force", LocalSkillName)
	}
}

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	files := make(fstest.MapFS, len(skillSources))
	for _, source := range skillSources {
		files[source.bodyPath] = &fstest.MapFile{Data: []byte(fmt.Sprintf("# %s\n", source.name))}
	}
	// These fixtures pin layout and stamps; host_switch_test.go pins the switches.
	return NewCatalog(files, "## Magus\n\nUse the graph.\n", "magus.knowledge/v1alpha6").withHarnessSkills(hostSwitches{})
}

func TestCatalogInstallsAndVerifiesSkillTree(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	writeTestHarness(t, dir)
	written, _, err := catalog.WriteSkillTree(dir, ".agents/skills", false)
	require.NoError(t, err)
	require.Len(t, written, len(skillSources), "these fixtures have no expanded guidance")

	body, err := os.ReadFile(filepath.Join(dir, ".agents/skills", anchorSkillRel))
	require.NoError(t, err)
	assert.Contains(t, string(body), "license: "+skillLicense)
	assert.Contains(t, string(body), "skill-content: "+catalog.SkillDigest("magus-query"))

	statuses := catalog.CheckStatuses(context.Background(), dir, "test-host")
	require.Len(t, statuses, 1)
	assert.Equal(t, ".agents/skills", statuses[0].Location)
	assert.True(t, statuses[0].Installed)
	assert.False(t, statuses[0].Stale)

	stale := strings.Replace(string(body), "skill-content: "+catalog.SkillDigest("magus-query"), "skill-content: 000000000000", 1)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents/skills", anchorSkillRel), []byte(stale), 0o644))
	assert.True(t, catalog.CheckStatuses(context.Background(), dir, "test-host")[0].Stale)
}

func TestCheckStatusesDoesNotTreatHandAuthoredSkillDirAsInstall(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	writeTestHarness(t, dir)

	local := filepath.Join(dir, ".agents/skills", LocalSkillName)
	require.NoError(t, os.MkdirAll(local, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(local, "SKILL.md"), []byte("---\nname: "+LocalSkillName+"\n---\nour rules\n"), 0o644))

	assert.Empty(t, catalog.CheckStatuses(context.Background(), dir, "test-host"), "a descriptor path with only hand-authored skills is not an installed generated tree")

	oldInstall := filepath.Join(dir, ".agents/skills", "magus-run")
	require.NoError(t, os.MkdirAll(oldInstall, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(oldInstall, "SKILL.md"), []byte("---\nname: magus-run\n---\nold generated install\n"), 0o644))

	statuses := catalog.CheckStatuses(context.Background(), dir, "test-host")
	require.Len(t, statuses, 1)
	assert.Equal(t, ".agents/skills", statuses[0].Location)
	assert.True(t, statuses[0].Stale)
	assert.Contains(t, statuses[0].Detail, "missing "+anchorSkillRel)
}

// TestCheckStatusesIgnoresASkillMagusDidNotWrite pins the other half of the promise
// LocalSkillName makes. A workspace is told to put its own rules in a skill beside the
// installed ones, and that file carries no stamp, so grading it reported drift on every
// run with a remedy that could not work, since install writes only the names magus ships
// and would never stamp it.
func TestCheckStatusesIgnoresASkillMagusDidNotWrite(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	writeTestHarness(t, dir)
	_, _, err := catalog.WriteSkillTree(dir, ".agents/skills", false)
	require.NoError(t, err)
	require.False(t, catalog.CheckStatuses(context.Background(), dir, "test-host")[0].Stale)

	local := filepath.Join(dir, ".agents/skills", LocalSkillName)
	require.NoError(t, os.MkdirAll(local, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(local, "SKILL.md"), []byte("---\nname: "+LocalSkillName+"\n---\nour rules\n"), 0o644))

	statuses := catalog.CheckStatuses(context.Background(), dir, "test-host")
	require.Len(t, statuses, 1)
	assert.False(t, statuses[0].Stale, "a hand-authored skill has no stamp to grade: %s", statuses[0].Detail)

	// Why a missing stamp cannot be the whole test: an install predating versioning has
	// no footer either, and must still read as stale.
	shippedNoFooter := filepath.Join(dir, ".agents/skills", "magus-query")
	require.NoError(t, os.WriteFile(filepath.Join(shippedNoFooter, "SKILL.md"), []byte("---\nname: magus-query\n---\nold body\n"), 0o644))
	assert.True(t, catalog.CheckStatuses(context.Background(), dir, "test-host")[0].Stale, "a shipped skill with no stamp predates versioning and is stale")
}

// TestStaleSkillDirsReportsAndPruneRemovesOnlyWhatMagusWrote pins the deletion half of the
// install contract, its opt-in, and the limit on it.
//
// Renaming a skill used to leave the old directory installed forever (still
// stamped, still loaded by the host, still teaching whatever it said the day it
// was orphaned) because install owned its writes and nothing owned its
// deletions. Pruning closes that. The stamp is what keeps it safe: a
// hand-authored skill sits in the same folder (magus-skill-authoring here, a
// workspace's own magus-local-development in a consuming repo) and is not
// magus's to delete no matter how absent it is from the catalog.
func TestStaleSkillDirsReportsAndPruneRemovesOnlyWhatMagusWrote(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	dest := ".agents/skills"
	_, _, err := catalog.WriteSkillTree(dir, dest, false)
	require.NoError(t, err)

	// An orphan from an earlier release: magus wrote it, so magus may remove it.
	orphan := filepath.Join(dir, dest, "magus-retired")
	require.NoError(t, os.MkdirAll(orphan, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(orphan, "SKILL.md"),
		catalog.StampSkill("magus-retired", []byte("---\nname: magus-retired\n---\n\n# gone\n"), tier.SkillVariantShort), 0o644))

	// A hand-authored skill beside it, and a directory that is not a skill at all.
	handAuthored := filepath.Join(dir, dest, "magus-local-development")
	require.NoError(t, os.MkdirAll(handAuthored, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(handAuthored, "SKILL.md"),
		[]byte("---\nname: magus-local-development\n---\n\n# local rules\n"), 0o644))
	notASkill := filepath.Join(dir, dest, "notes")
	require.NoError(t, os.MkdirAll(notASkill, 0o755))

	// Detection first, and it must not delete: an install that did not ask for a
	// prune still reports what is stale, so the orphan stays visible.
	stale, err := catalog.StaleSkillDirs(dir, dest)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dest, "magus-retired")}, stale)
	assert.DirExists(t, orphan, "detecting a stale skill must not remove it")

	removed, err := catalog.PruneSkillTree(dir, dest)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dest, "magus-retired")}, removed)

	assert.NoDirExists(t, orphan)
	assert.DirExists(t, handAuthored, "an unstamped skill is not magus's to delete")
	assert.DirExists(t, notASkill, "a directory with no SKILL.md is not a skill")
	assert.FileExists(t, filepath.Join(dir, dest, anchorSkillRel), "a shipped skill survives its own prune")

	// Nothing installed at all is not an error: install prunes unconditionally, and
	// a first install has nothing to prune.
	removed, err = catalog.PruneSkillTree(dir, "never/installed")
	require.NoError(t, err)
	assert.Empty(t, removed)
}

// TestWriteSkillTreeRejectsPathEscape guards S-3: the guard rejected an
// absolute dest or a leading "~" but not "..", so dest="../../outside" walked
// filepath.Join right out of dir. The doc comment on WriteSkillTree claims
// magus never silently writes outside the working tree; this is what makes
// that claim true rather than aspirational.
func TestWriteSkillTreeRejectsPathEscape(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()

	_, _, err := catalog.WriteSkillTree(dir, "../../outside", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "escapes the working tree")

	// An ordinary nested destination is unaffected.
	written, _, err := catalog.WriteSkillTree(dir, "nested/skills", false)
	require.NoError(t, err)
	require.Len(t, written, len(skillSources))
}

// A newer stamp format or schema refuses the install before any write.
// An equal or legacy stamp is replaced.
func TestWriteSkillTreeRefusesANewerInstall(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	_, _, err := catalog.WriteSkillTree(dir, "skills", false)
	require.NoError(t, err)
	victim := filepath.Join(dir, "skills", skillSources[0].name, "SKILL.md")
	other := filepath.Join(dir, "skills", skillSources[1].name, "SKILL.md")
	otherBefore, err := os.ReadFile(other)
	require.NoError(t, err)

	drifted := "changed\n<!-- " + generatedSkillMarker + " -->\n"
	for _, stamp := range []string{
		fmt.Sprintf("skill-stamp-format: %s; knowledge-api-version: %s", "magus.skill-stamp/v1alpha2", "magus.knowledge/v1alpha6"),
		fmt.Sprintf("skill-stamp-format: %s; knowledge-api-version: %s", skillStampFormat, "magus.knowledge/v1alpha7"),
	} {
		newer := fmt.Sprintf("# newer\n<!-- generated by: magus agent install; %s; skill-content: abc -->\n", stamp)
		require.NoError(t, os.WriteFile(victim, []byte(newer), 0o644))
		require.NoError(t, os.WriteFile(other, []byte(drifted), 0o644))

		_, _, err = catalog.WriteSkillTree(dir, "skills", true)
		require.Error(t, err, stamp)
		assert.Contains(t, err.Error(), victim)
		assert.Contains(t, err.Error(), fmt.Sprintf("skill-stamp-format %s, knowledge-api-version magus.knowledge/v1alpha6)", skillStampFormat))
		got, err := os.ReadFile(other)
		require.NoError(t, err)
		assert.Equal(t, drifted, string(got), "nothing is written once one file refuses")
	}

	older := "# older\n<!-- generated by: magus agent install; skill-stamp-format: magus.skill-stamp/v1alpha0; knowledge-api-version: magus.knowledge/v1alpha0; skill-content: abc -->\n"
	require.NoError(t, os.WriteFile(victim, []byte(older), 0o644))
	_, _, err = catalog.WriteSkillTree(dir, "skills", true)
	require.NoError(t, err)
	got, err := os.ReadFile(other)
	require.NoError(t, err)
	assert.Equal(t, string(otherBefore), string(got))
}

// TestCatalogAgentsBlockIsSelfDelimitedAndStable pins what a developer pastes:
// exactly one marker pair, a stamp CheckStatuses can grade, and the same bytes
// on every call so re-running to refresh a stale block produces a clean diff.
func TestCatalogAgentsBlockIsSelfDelimitedAndStable(t *testing.T) {
	catalog := testCatalog(t)
	block := catalog.AgentsBlock(false)

	assert.True(t, strings.HasPrefix(block, "<!-- magus:skills:begin "))
	assert.True(t, strings.HasSuffix(block, "<!-- magus:skills:end -->\n"))
	assert.Equal(t, 1, strings.Count(block, "magus:skills:begin"))
	assert.Contains(t, block, "skill-content: "+catalog.contentDigest)
	assert.Equal(t, block, catalog.AgentsBlock(false), "AgentsBlock must be byte-stable across calls")

	// The block a developer pastes is the block CheckStatuses grades: round-trip
	// it through a hand-owned AGENTS.md and it must read as current, not stale.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Local rules\n\nkeep this\n\n"+block), 0o644))
	statuses := catalog.CheckStatuses(context.Background(), dir)
	require.Len(t, statuses, 1)
	assert.Equal(t, "AGENTS.md", statuses[0].Location)
	assert.False(t, statuses[0].Stale, statuses[0].Detail)
}

// TestAgentsBlockRoutingIndexLineIsConditional pins both renderings of the shipped
// template: the link line appears exactly when asked for, and one pasted block of either
// kind grades current because the stamp digests the template, not the rendering.
func TestAgentsBlockRoutingIndexLineIsConditional(t *testing.T) {
	const line = "Routing index: [MAGUS.md](MAGUS.md), what this workspace holds; each project's own MAGUS.md is linked from it.\n"
	catalog := Default("magus.knowledge/v1alpha6")

	with, without := catalog.AgentsBlock(true), catalog.AgentsBlock(false)
	assert.Contains(t, with, "Query before grepping.\n"+line+"\n```sh\nmagus query ")
	assert.Contains(t, without, "Query before grepping.\n\n```sh\nmagus query ")
	assert.NotContains(t, without, "Routing index:")
	assert.NotContains(t, with, "{{routing-index}}")
	assert.NotContains(t, without, "{{routing-index}}")
	assert.Equal(t, strings.Replace(with, line, "", 1), without, "the line is the only difference between the two")

	for name, block := range map[string]string{"with": with, "without": without} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Local rules\n\n"+block), 0o644))
		statuses := catalog.CheckStatuses(context.Background(), dir)
		require.Len(t, statuses, 1, name)
		assert.False(t, statuses[0].Stale, "%s: %s", name, statuses[0].Detail)
	}
}

func TestUpgradeRetiresOnlyVerifiedCopies(t *testing.T) {
	catalog := testCatalog(t)
	root := t.TempDir()
	const dest = ".agents/skills"
	const base = "magus-query"
	dir := filepath.Join(root, dest, base+"-full")
	body := catalog.StampSkill(base, []byte("---\nname: magus-query-full\ndescription: \"Full copy of magus-query with worked examples. Load it when magus names it or when magus-query left a step underspecified.\"\n---\n\n# magus-query\n"), tier.SkillVariantFull)
	writeLocalSkill(t, root, base+"-full", string(body))
	writeLocalSkill(t, root, "local-full", "handwritten")
	note := filepath.Join(dir, "notes")
	require.NoError(t, os.WriteFile(note, []byte("my notes"), 0o644))
	_, err := catalog.PruneSkillTree(root, dest)
	require.ErrorContains(t, err, dir)
	assert.FileExists(t, note)
	require.NoError(t, os.Remove(note))
	writeLocalSkill(t, root, base+"-full", strings.Replace(string(body), "# magus-query", "# Edited", 1))
	_, err = catalog.PruneSkillTree(root, dest)
	require.ErrorContains(t, err, dir)
	assert.DirExists(t, dir)
	writeLocalSkill(t, root, base+"-full", string(body))
	_, _, planned, err := catalog.InstallSkillTree(root, dest, true, true)
	require.NoError(t, err)
	assert.DirExists(t, dir)
	_, _, removed, err := catalog.InstallSkillTree(root, dest, true, false)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dest, base+"-full")}, removed)
	assert.Equal(t, planned, removed)
	assert.NoDirExists(t, dir)
	assert.DirExists(t, filepath.Join(root, dest, "local-full"))
}

func TestReferenceDrift(t *testing.T) {
	catalog := shippedCatalog()
	root := t.TempDir()
	writeTestHarness(t, root)
	const dest = ".agents/skills"
	_, _, err := catalog.WriteSkillTree(root, dest, false)
	require.NoError(t, err)
	ref := filepath.Join(root, dest, "magus-query", referenceFile)
	body, err := os.ReadFile(ref)
	require.NoError(t, err)
	for _, data := range [][]byte{nil, append(body, "edited"...), body} {
		if data == nil {
			require.NoError(t, os.Remove(ref))
		} else {
			require.NoError(t, os.WriteFile(ref, data, 0o644))
		}
		current := len(data) == len(body)
		status := catalog.CheckStatuses(context.Background(), root, "test-host")
		require.Len(t, status, 1)
		assert.Equal(t, !current, status[0].Stale, status[0].Detail)
		got, err := catalog.Offered(context.Background(), root, []string{"test-host"}, SkillQuery{Name: "magus-query"})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, current, got[0].Current)
	}
}

func TestSkillScriptsInstallDigestAndDrift(t *testing.T) {
	const skill = "magus-architecture-review"
	const script = "fun main(args: [str]) > void {}\n"
	i := slices.IndexFunc(skillSources, func(s skillSource) bool { return s.name == skill })
	require.GreaterOrEqual(t, i, 0)
	dir := path.Dir(skillSources[i].bodyPath)
	catalogWith := func(body string) *Catalog {
		files := make(fstest.MapFS, len(skillSources)+2)
		for _, source := range skillSources {
			files[source.bodyPath] = &fstest.MapFile{Data: []byte(fmt.Sprintf("# %s\n", source.name))}
		}
		files[path.Join(dir, "script/list-things.buzz")] = &fstest.MapFile{Data: []byte(body)}
		files[path.Join(dir, "script/list-things_test.buzz")] = &fstest.MapFile{Data: []byte("test \"x\" {}\n")}
		return NewCatalog(files, "## Magus\n", "magus.knowledge/v1alpha6").withHarnessSkills(hostSwitches{})
	}
	catalog := catalogWith(script)

	edited := catalogWith(script + "// edited\n")
	assert.NotEqual(t, catalog.SkillDigest(skill), edited.SkillDigest(skill))
	assert.NotEqual(t, catalog.computeContentDigest(), edited.computeContentDigest())

	const dest = ".agents/skills"
	rel := filepath.Join(dest, skill, "script", "list-things.buzz")
	testRel := filepath.Join(dest, skill, "script", "list-things_test.buzz")

	planned, err := catalog.PlanSkillTree(t.TempDir(), dest)
	require.NoError(t, err)
	assert.Contains(t, planned, rel)
	assert.NotContains(t, planned, testRel)

	archive, err := catalog.SkillTar(dest)
	require.NoError(t, err)
	var archived []string
	for reader := tar.NewReader(bytes.NewReader(archive)); ; {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		archived = append(archived, header.Name)
	}
	assert.Contains(t, archived, filepath.ToSlash(rel))
	assert.NotContains(t, archived, filepath.ToSlash(testRel))

	root := t.TempDir()
	writeTestHarness(t, root)
	written, _, err := catalog.WriteSkillTree(root, dest, false)
	require.NoError(t, err)
	assert.Contains(t, written, rel)
	assert.NoFileExists(t, filepath.Join(root, testRel))

	installed, err := os.ReadFile(filepath.Join(root, rel))
	require.NoError(t, err)
	stamp, ok := strings.CutPrefix(string(installed), script+"// ")
	require.True(t, ok, "the script must be its source followed by one comment line: %q", installed)
	assert.Contains(t, stamp, "skill-content: "+catalog.SkillDigest(skill))
	assert.Equal(t, 1, strings.Count(strings.TrimSuffix(stamp, "\n"), "\n")+1)
	assert.False(t, catalog.CheckStatuses(context.Background(), root, "test-host")[0].Stale)

	require.NoError(t, os.WriteFile(filepath.Join(root, rel), append(installed, "hand edit\n"...), 0o644))
	assert.True(t, catalog.CheckStatuses(context.Background(), root, "test-host")[0].Stale)
	require.NoError(t, os.Remove(filepath.Join(root, rel)))
	assert.True(t, catalog.CheckStatuses(context.Background(), root, "test-host")[0].Stale)
}

func TestRetrospectiveScriptsShipToConsumer(t *testing.T) {
	const dest = ".agents/skills"
	const skill = "magus-workspace-rules"
	root := testkit.NewRepository(t, map[string]string{"magusfile.buzz": "import \"magus\";\n"}).Root()
	writeTestHarness(t, root)
	t.Chdir(root)
	catalog := shippedCatalog()
	_, _, err := catalog.WriteSkillTree(root, dest, false)
	require.NoError(t, err)
	dir := filepath.Join(dest, skill)
	body, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	require.NoError(t, err)
	for _, name := range []string{"trace", "tests", "denials", "replay"} {
		rel := path.Join("script", name+".buzz")
		assert.Contains(t, string(body), fmt.Sprintf("(%s)", rel))
		installed, err := os.ReadFile(filepath.Join(dir, rel))
		require.NoError(t, err)
		assert.Contains(t, string(installed), "skill-content: "+catalog.SkillDigest(skill))
		_, err = buzz.Parse(string(installed))
		require.NoError(t, err, "parse installed %s", rel)
		assert.NotContains(t, string(installed), "hack/retro/")
	}
}

func TestBundledSkillSections(t *testing.T) {
	catalog := shippedCatalog()
	defs, err := catalog.EmbeddedSkills()
	require.NoError(t, err)
	for _, def := range defs {
		t.Run(def.Name, func(t *testing.T) {
			skill, err := catalog.Render(def, tier.SkillVariantShort)
			require.NoError(t, err)
			files := catalog.installFiles(skill)
			require.Len(t, files, 3+len(def.scripts))
			assert.Equal(t, "SKILL.md", files[0].name)
			assert.Equal(t, referenceFile, files[1].name)
			assert.Equal(t, filepath.FromSlash(testSwitchFile), files[len(files)-1].name)
			for _, file := range files[:2] {
				assert.Contains(t, string(file.body), "skill-content: "+catalog.SkillDigest(def.Name))
			}
			anchors := map[string]bool{}
			headings, err := std.MarkdownSections(t.Context(), skill.Reference)
			require.NoError(t, err)
			for _, h := range headings {
				anchors[h.Anchor] = true
			}
			links := regexp.MustCompile(`\]\(reference\.md#([^)]+)\)`).FindAllStringSubmatch(skill.Body, -1)
			require.NotEmpty(t, links)
			for _, link := range links {
				assert.True(t, anchors[link[1]], "missing %s", link[1])
			}
			full, err := applyVariant(def.Name, def.Body, tier.SkillVariantFull)
			require.NoError(t, err)
			sections, err := skillSections(full)
			require.NoError(t, err)
			for _, s := range sections {
				assert.True(t, strings.Contains(skill.Body, s.body) || strings.Contains(skill.Reference, s.body), "lost %s", s.title)
			}
		})
	}
}

func TestSectionLinksRespectTemplateBranchesAndFences(t *testing.T) {
	def := AgentSkill{
		Name:      "example",
		Body:      "# Skill\n\n{{if .Full}}## Only in full\n\nFirst.\n\n{{end}}{{if .Full}}## Long title{{else}}## Brief{{end}}\n\nStep{{if .Full}} and context{{end}}.\n\n~~~\n## Example\n~~~",
		Reference: "# Examples\n\n## Long title\n\nOriginal.",
	}
	got, err := shippedCatalog().Render(def, tier.SkillVariantShort)
	require.NoError(t, err)
	assert.Contains(t, got.Body, "## Brief\n\nStep.\n\n~~~\n## Example\n~~~\n\n[Details](reference.md#details-on-long-title)")
	assert.Contains(t, got.Body, "[Only in full](reference.md#only-in-full)")
	assert.NotContains(t, got.Body, "#example)")
	assert.Contains(t, got.Reference, "## Long title\n\nOriginal.")
	assert.Contains(t, got.Reference, "## Details on Long title\n\nStep and context.")
}

func TestCatalogSkillTarIsByteStable(t *testing.T) {
	catalog := testCatalog(t)
	a, err := catalog.SkillTar(".claude/skills")
	require.NoError(t, err)
	b, err := catalog.SkillTar(".claude/skills")
	require.NoError(t, err)
	assert.Equal(t, a, b, "SkillTar must be reproducible; no embedded timestamps in the body")
	assert.NotEmpty(t, a)
}

func renderTestSkill(t *testing.T, catalog *Catalog, name string, v tier.SkillVariant) AgentSkill {
	t.Helper()
	defs, err := catalog.EmbeddedSkills()
	require.NoError(t, err)
	i := slices.IndexFunc(defs, func(s AgentSkill) bool { return s.Name == name })
	require.GreaterOrEqual(t, i, 0)
	skill, err := catalog.Render(defs[i], v)
	require.NoError(t, err)
	return skill
}

func TestTestDesignReferenceIncludesDelegatedWorkflow(t *testing.T) {
	catalog := Default("magus.knowledge/v1alpha7")
	decision, err := PlacementDecision()
	require.NoError(t, err)
	assert.NotContains(t, decision, "trend(")
	skill := renderTestSkill(t, catalog, "magus-test-design", tier.SkillVariantShort)
	files := catalog.installFiles(skill)
	require.Len(t, files, 3)
	assert.Contains(t, string(files[0].body), "(reference.md)")
	assert.NotContains(t, string(files[0].body), decision)
	assert.Equal(t, referenceFile, files[1].name)
	ref := string(files[1].body)
	assert.Contains(t, ref, "skill-content: "+catalog.SkillDigest(skill.Name))
	assert.Contains(t, ref, decision)
	_, program, ok := strings.Cut(ref, "```buzz\n")
	require.True(t, ok)
	program, _, ok = strings.Cut(program, "\n```")
	require.True(t, ok)

	_, code, ok := strings.Cut(program, "// begin trend\n")
	require.True(t, ok)
	code, _, ok = strings.Cut(code, "// end trend")
	require.True(t, ok)
	ctx := t.Context()
	session := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithoutFileImports())
	defer session.Close()
	require.NoError(t, session.Exec(ctx, code))
	require.NoError(t, session.Exec(ctx, decision))
	_, audit, ok := strings.Cut(program, "// begin audit\n")
	require.True(t, ok)
	audit, _, ok = strings.Cut(audit, "// end audit")
	require.True(t, ok)
	report, err := session.Eval(ctx, audit+`return audit("dir:p", files: {
		"file:p/core.x":"p", "file:p/check.x":"p", "file:p/view.x":"p"
	}, edges: [
		Link{source="owner:team", target="dir:p", relation="owns"},
		Link{source="file:p/check.x", target="file:p/core.x", relation="splits", role="test"},
		Link{source="file:p/view.x", target="file:p/core.x", relation="splits", role="concept"},
		Link{source="file:p/core.x", target="symbol:A", relation="defines"},
		Link{source="file:p/view.x", target="symbol:B", relation="defines"},
		Link{source="file:p/check.x", target="symbol:A", relation="references"},
		Link{source="file:p/core.x", target="symbol:B", relation="references"},
		Link{source="file:outside", target="symbol:B", relation="references"}
	], names: {"symbol:A":"Start", "symbol:B":"Render"});`)
	require.NoError(t, err)
	assert.Contains(t, report.AsString(), "test splits 1, referenced by test splits 1/2, unknown pairs 1/2")
	assert.Contains(t, report.AsString(), "file:p/core.x project p owner:team, test candidate p/check.x (splits, references Start)")
	assert.Contains(t, report.AsString(), "compare concept split with file:p/core.x, paired test unknown, other references (role unknown) 1, e.g. p/core.x uses Render")
	assert.NotContains(t, report.AsString(), "outside")

	const before = `[{"revision":"r1","source":"unit","project":"p","parser":"v","build":"b"},
		{"old":"declared","suite":"unknown"}]`
	const after = `[{"revision":"r2","source":"unit","project":"p","parser":"v","build":"b"},
		{"new":"both","suite":"static"}]`
	for _, tc := range []struct{ sample, want string }{
		{after, "r1 declared 1/2, static 0/2, unknown 1/2 -> r2 declared 1/2, static 2/2, unknown 0/2, renames 1"},
		{before, "comparison unavailable, same revision"},
		{strings.Replace(after, "r2", "", 1), "comparison unavailable, missing revision"},
		{strings.Replace(after, "new", "other", 1), "comparison unavailable, suite identity mismatch"},
		{strings.Replace(after, `"p"`, `"q"`, 1), "comparison unavailable, different project"},
		{strings.Replace(after, `"v"`, `"w"`, 1), "comparison unavailable, different parser"},
		{strings.Replace(after, `"b"`, `"c"`, 1), "comparison unavailable, different build"},
	} {
		call := fmt.Sprintf(`return trend(%s, after: %s, renames: {"old":"new"});`, before, tc.sample)
		value, err := session.Eval(ctx, call)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(value.AsString(), tc.want), "%s, got %s", tc.want, value.AsString())
	}
	assert.NotContains(t, skill.Body, "recommendation is **provisional**")
	assert.Contains(t, skill.Reference, "recommendation is **provisional**")
}

// TestMustSkillRefusesWhatMagusDoesNotShip is what makes a SkillRef worth more than a string. A
// prompt naming a skill nobody can load still renders perfectly, so the only place to catch it is
// where the reference is made.
func TestMustSkillRefusesWhatMagusDoesNotShip(t *testing.T) {
	assert.Equal(t, SkillRef("magus-query"), MustSkill("magus-query"))
	assert.Panics(t, func() { MustSkill("magus-not-a-real-skill") })
	// A name magus USED to ship is refused like any other unknown: it still resolves for an
	// already-installed copy, which is precisely why a stale one would go unnoticed here.
	assert.Panics(t, func() { MustSkill("magus-architecture") })
}

func TestMultiAgentVariantsKeepTheSameSafetyContract(t *testing.T) {
	catalog := Default("magus.knowledge/v1alpha7")
	full := renderTestSkill(t, catalog, "magus-multi-agent", tier.SkillVariantFull).Body
	short := renderTestSkill(t, catalog, "magus-multi-agent", tier.SkillVariantShort).Body

	for _, text := range []string{full, short} {
		assert.Contains(t, text, "acceptance criteria")
		assert.Contains(t, text, "magus affected <target> --plan")
		assert.Contains(t, text, "magus server status --watch=15s")
		assert.Contains(t, text, "Nesting is allowed when the host supports it")
		const projection = "{{range .problems}}{{.code}} {{.message}}{{println}}{{end}}"
		assert.Contains(t, text, "template="+projection)
		assert.NotContains(t, strings.ReplaceAll(text, projection, ""), "{{")
	}
	assert.Contains(t, full, "natural evolution of loop engineering")
	assert.NotContains(t, short, "natural evolution of loop engineering")
	assert.LessOrEqual(t, len(short)*5, len(full)*4,
		"the short form must remove at least one fifth of the full skill while preserving its safety contract")
}

func TestWriteSkillTreeRefusesAnUnstampedSkillUnderAShippedName(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	const mine = "---\nname: magus-query\n---\nmy own skill\n"
	skillDir := filepath.Join(dir, "skills", "magus-query")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(mine), 0o644))
	want := fmt.Sprintf("agent install: %s is under the name of a skill magus ships, and its SKILL.md has no magus stamp, "+
		"so magus will not overwrite it, with or without --force: move your skill to a name of its own, then rerun", skillDir)

	for _, force := range []bool{false, true} {
		_, _, err := catalog.WriteSkillTree(dir, "skills", force)
		assert.EqualError(t, err, want, "force=%v", force)
	}
	_, err := catalog.PlanSkillTree(dir, "skills")
	assert.EqualError(t, err, want)

	entries, err := os.ReadDir(filepath.Join(dir, "skills"))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "a refused install writes no skill")
	got, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, mine, string(got))
}

func TestWriteSkillTreeRefusesAnUnstampedReferenceWithNoSkillFile(t *testing.T) {
	skillDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, referenceFile), []byte("my notes\n"), 0o644))

	err := checkInstalledOurs(skillDir, []installedFile{{name: "SKILL.md"}, {name: referenceFile}})

	assert.EqualError(t, err, fmt.Sprintf("agent install: %s is under the name of a skill magus ships, and its reference.md has no magus stamp, "+
		"so magus will not overwrite it, with or without --force: move your skill to a name of its own, then rerun", skillDir))
}

// A stamped copy is magus's to replace, however far its text has drifted.
func TestWriteSkillTreeOverwritesAStampedCopy(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	_, _, err := catalog.WriteSkillTree(dir, "skills", false)
	require.NoError(t, err)
	path := filepath.Join(dir, "skills", anchorSkillRel)
	installed, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append([]byte("edited\n"), installed...), 0o644))

	_, changed, err := catalog.WriteSkillTree(dir, "skills", true)

	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join("skills", anchorSkillRel)}, changed)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(installed), string(got))
}

// TestSkillDigestIsPerSkill pins the granularity, which is the whole point of the
// digest: a catalog-wide one restamped all 26 installed files and all 16 reference
// pages whenever any skill changed, so a diff could not show which skill moved.
// TestPlanSkillTreeMatchesTheWriter keeps --dry-run honest: a plan that named
// different paths than the run would be worse than no plan, because it would be
// believed.
func TestPlanSkillTreeMatchesTheWriter(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()

	planned, err := catalog.PlanSkillTree(dir, ".claude/skills")
	require.NoError(t, err)
	require.NotEmpty(t, planned)

	written, _, err := catalog.WriteSkillTree(dir, ".claude/skills", false)
	require.NoError(t, err)

	assert.Equal(t, written, planned, "the plan must name exactly what the writer writes")
}

// TestPlanSkillTreeWritesNothing is the property the flag exists for.
func TestPlanSkillTreeWritesNothing(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()

	_, err := catalog.PlanSkillTree(dir, ".claude/skills")
	require.NoError(t, err)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "a plan must not create the destination it describes")
}

func TestCheckDestinationRefusesEscapes(t *testing.T) {
	dir := t.TempDir()

	require.NoError(t, checkDestination(dir, ".claude/skills"))
	require.NoError(t, checkDestination(dir, "nested/deeper/skills"))

	assert.Error(t, checkDestination(dir, "/etc/skills"), "an absolute path is outside the tree")
	assert.Error(t, checkDestination(dir, "~/skills"), "a home-relative path is outside the tree")
	// The one IsAbs and the ~ check both miss: it is relative and does not start
	// with ~, and only cleaning the joined path reveals where it lands.
	assert.Error(t, checkDestination(dir, "../../outside"), "a traversal escapes the tree")
}

// TestSkillTreeRefusesASymlinkedDestination pins the delete side of the guard.
// Cleaning a path is lexical and sees no symlink, so a destination whose parent
// is a link cleaned fine and landed a write, and then PruneSkillTree's RemoveAll,
// wherever the link pointed.
func TestSkillTreeRefusesASymlinkedDestination(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	outside := t.TempDir()

	// A stamped skill outside the tree: magus wrote it, so a prune reaching it
	// would delete it.
	victim := filepath.Join(outside, "skills", "magus-retired")
	require.NoError(t, os.MkdirAll(victim, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(victim, "SKILL.md"),
		catalog.StampSkill("magus-retired", []byte("---\nname: magus-retired\n---\n\n# gone\n"), tier.SkillVariantShort), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, ".agents")))

	dest := filepath.Join(".agents", "skills")
	err := checkDestination(dir, dest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "symlink")

	_, _, err = catalog.WriteSkillTree(dir, dest, true)
	require.Error(t, err, "a write through a symlinked component lands outside the tree")
	_, err = catalog.PlanSkillTree(dir, dest)
	require.Error(t, err, "a plan must refuse what the writer refuses")

	// An install writes before it prunes, so the refused write is what keeps the
	// delete from running.
	assert.DirExists(t, victim, "nothing outside the tree may be removed")

	// A destination with no symlink in it still resolves.
	require.NoError(t, checkDestination(dir, ".claude/skills"))
}

func TestInstalledSkillNamesListsOnlyMagusDirs(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	for _, name := range []string{"magus-run", "magus-query", "magus-query-full", "notes", "README"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "magus-not-a-dir"), []byte("x"), 0o644))

	// Sorted, so a verify run reports the same order every time; a plain file is
	// not a skill however it is named.
	assert.Equal(t, []string{"magus-query", "magus-query-full", "magus-run"}, catalog.installedSkillNames(dir))
	assert.Nil(t, catalog.installedSkillNames(filepath.Join(dir, "does-not-exist")))
}

func TestSkillDigestIsPerSkill(t *testing.T) {
	catalog := testCatalog(t)

	first := catalog.SkillDigest("magus-query")
	second := catalog.SkillDigest("magus-run")
	assert.NotEmpty(t, first)
	assert.NotEqual(t, first, second, "two skills must not share a digest, or one edit restamps both")

	assert.Equal(t, "unreadable", catalog.SkillDigest("magus-not-a-skill"))
}

// Every shipped skill renders in both forms against the real magus module, so a
// {{buzz}} name a regroup moved fails here and not at install.
func TestEveryShippedSkillRendersAgainstTheModule(t *testing.T) {
	skills, err := Default("magus.knowledge/v1alpha6").RenderedSkills()
	require.NoError(t, err)
	assert.NotEmpty(t, skills)
}

func TestCatalogRenderAndStamp(t *testing.T) {
	catalog := testCatalog(t)
	rendered := catalog.RenderSkill(AgentSkill{Name: "magus-test", Description: "Does one thing.", Body: "# Test"})
	assert.Equal(t, "---\nname: magus-test\ndescription: \"Does one thing.\"\n---\n\n# Test\n", string(rendered))
	stamped := string(catalog.StampSkill("magus-test", rendered, tier.SkillVariantFull))
	assert.Contains(t, stamped, "metadata:\n  source: magus\n")
	assert.Equal(t, 1, strings.Count(stamped, "generated by: magus agent install"))
}

// TestApplyVariantKeepsBothPermutationsWellFormed pins the branching contract.
// TestApplyVariantResolvesCommandsThroughTheRegistry pins the reason skill prose
// calls {{cmd}} instead of typing a command path: a verb that moves must break an
// install rather than ship a sentence naming a command nobody has.
func TestApplyVariantResolvesCommandsThroughTheRegistry(t *testing.T) {
	got, err := applyVariant("s", `run {{cmd "agent harness verify"}} first`, tier.SkillVariantShort)
	require.NoError(t, err)
	assert.Equal(t, "run magus agent harness verify first", got)

	// The failure this exists for, demonstrated against a command that WAS real: `agent
	// improve` was retired, and every skill naming it failed the install until it was
	// repointed, which is the whole reason prose resolves instead of retyping.
	_, err = applyVariant("s", `run {{cmd "agent improve"}} first`, tier.SkillVariantShort)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `no command "agent improve"`)
}

// TestApplyVariantRendersCommandsForTheReadersPath keeps an installed skill free of
// this process's argv0. A skill is read in another checkout, where ./magus is a path
// to something else or to nothing.
func TestApplyVariantRendersCommandsForTheReadersPath(t *testing.T) {
	hint.ResolveBinaryName("./magus")
	t.Cleanup(func() { hint.ResolveBinaryName(hint.DefaultBinaryName) })
	require.Equal(t, "./magus", hint.BinaryName(), "the test needs the argv0 spelling actually set")

	got, err := applyVariant("s", `{{cmd "doctor"}}`, tier.SkillVariantShort)
	require.NoError(t, err)
	assert.Equal(t, "magus doctor", got)
}

func TestApplyVariantKeepsBothPermutationsWellFormed(t *testing.T) {
	body := "Do the thing{{if .Full}} - because the alternative silently corrupts output{{end}}.\n" +
		"\n{{if .Full}}A whole paragraph of rationale.{{end}}\n\nNext step."

	full, err := applyVariant("s", body, tier.SkillVariantFull)
	require.NoError(t, err)
	assert.Equal(t, "Do the thing - because the alternative silently corrupts output.\n\nA whole paragraph of rationale.\n\nNext step.", full)
	assert.NotContains(t, full, "{{", "no template action may reach an installed file")

	short, err := applyVariant("s", body, tier.SkillVariantShort)
	require.NoError(t, err)
	assert.Equal(t, "Do the thing.\n\nNext step.", short,
		"the full-only branches go, the sentence still ends in a period, and the emptied paragraph leaves no blank-line run")
}

// TestApplyVariantDoesNotTouchUnelidedContent ensures rendering only evaluates
// template actions and never rewrites ordinary text.
func TestApplyVariantDoesNotTouchUnelidedContent(t *testing.T) {
	body := "Never run `git checkout .` or `git clean`{{if .Full}} - it destroys untracked work{{end}}.\n" +
		"\nKeep ( these ) spaces and this : colon."

	for _, v := range []tier.SkillVariant{tier.SkillVariantFull, tier.SkillVariantShort} {
		got, err := applyVariant("s", body, v)
		require.NoError(t, err)
		assert.Contains(t, got, "`git checkout .`", "%s must not rewrite an unelided command", v)
		assert.Contains(t, got, "( these ) spaces and this : colon.", "%s must not retouch unelided punctuation", v)
	}
}

// TestApplyVariantSwapsTwoWordings pins the else idiom that lets both
// forms express one instruction at different lengths.
func TestApplyVariantSwapsTwoWordings(t *testing.T) {
	body := "Scope explicitly{{if .Full}}, because a bare command acts on whichever project holds " +
		"your current directory and therefore means something different depending on where you " +
		"happen to be standing{{else}} (magus is CWD-relative){{end}}."

	full, err := applyVariant("s", body, tier.SkillVariantFull)
	require.NoError(t, err)
	assert.Equal(t, "Scope explicitly, because a bare command acts on whichever project holds your "+
		"current directory and therefore means something different depending on where you happen "+
		"to be standing.", full)

	short, err := applyVariant("s", body, tier.SkillVariantShort)
	require.NoError(t, err)
	assert.Equal(t, "Scope explicitly (magus is CWD-relative).", short)

	for _, got := range []string{full, short} {
		assert.NotContains(t, got, "{{", "no template action may reach an installed file")
	}
}

// TestApplyVariantTerseAloneIsShortOnly covers a short-only branch.
func TestApplyVariantTerseAloneIsShortOnly(t *testing.T) {
	body := "Step one.{{if .Short}} See the docs for why.{{end}}"

	full, err := applyVariant("s", body, tier.SkillVariantFull)
	require.NoError(t, err)
	assert.Equal(t, "Step one.", full)

	short, err := applyVariant("s", body, tier.SkillVariantShort)
	require.NoError(t, err)
	assert.Equal(t, "Step one. See the docs for why.", short)
}

// TestApplyVariantRefusesMalformedTemplate keeps a malformed body from installing.
func TestApplyVariantRefusesMalformedTemplate(t *testing.T) {
	for name, body := range map[string]string{
		"missing end":   "Do it{{if .Full}} because.",
		"unknown field": "Do it {{.Unknown}}.",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := applyVariant("magus-x", body, tier.SkillVariantShort)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "magus-x", "the error must name the skill that is malformed")
		})
	}
}

// TestSkillTemplatesUseOnlyBranching keeps the forms from diverging
// structurally. The old marker scheme could only swap spans, so "both
// forms describe the same behaviour" was true by construction; with a
// general template engine it has to be asserted.
func TestSkillTemplatesUseOnlyBranching(t *testing.T) {
	for _, source := range skillSources {
		t.Run(source.name, func(t *testing.T) {
			// Read through the embedded FS rather than off disk: the assets live in this
			// package now, so the test reads exactly what a build ships.
			body, err := skillFS.ReadFile(source.bodyPath)
			require.NoError(t, err)
			tmpl, err := template.New(source.name).Funcs(skillFuncs).Parse(string(body))
			require.NoError(t, err)
			require.NoError(t, validateTemplateNode(tmpl.Root))
		})
	}
}

func validateTemplateNode(node parse.Node) error {
	switch node := node.(type) {
	case *parse.ListNode:
		for _, child := range node.Nodes {
			if err := validateTemplateNode(child); err != nil {
				return err
			}
		}
		return nil
	case *parse.TextNode:
		return nil
	case *parse.IfNode:
		if err := validateBranchPipe(node.Pipe); err != nil {
			return err
		}
		if err := validateTemplateNode(node.List); err != nil {
			return err
		}
		if node.ElseList != nil {
			return validateTemplateNode(node.ElseList)
		}
		return nil
	case *parse.ActionNode:
		return validateActionPipe(node.Pipe)
	default:
		return fmt.Errorf("template node %T is not permitted", node)
	}
}

func validateBranchPipe(pipe *parse.PipeNode) error {
	if len(pipe.Cmds) != 1 {
		return fmt.Errorf("branch pipeline has %d commands", len(pipe.Cmds))
	}
	args := pipe.Cmds[0].Args
	if len(args) == 1 {
		field, ok := args[0].(*parse.FieldNode)
		if ok && len(field.Ident) == 1 && (field.Ident[0] == "Full" || field.Ident[0] == "Short") {
			return nil
		}
	}
	if len(args) == 2 {
		field, fieldOK := args[0].(*parse.FieldNode)
		_, stringOK := args[1].(*parse.StringNode)
		if fieldOK && stringOK && len(field.Ident) == 1 && field.Ident[0] == "Is" {
			return nil
		}
	}
	return fmt.Errorf("branch must be .Full, .Short, or .Is \"name\"")
}

func validateActionPipe(pipe *parse.PipeNode) error {
	if len(pipe.Cmds) != 1 {
		return fmt.Errorf("template action must be one bare field, a string, or a registered lookup")
	}
	args := pipe.Cmds[0].Args
	// A registered lookup: {{cmd "agent improve"}}. Permitted because it resolves an
	// identifier from a registry and renders the SAME text in both forms, so it cannot
	// make the two diverge, which is the property this file exists to assert. A function
	// added to skillFuncs inherits that obligation: render variant-independently, or the
	// forms stop describing one behaviour and nothing here would catch it.
	if len(args) == 2 {
		ident, identOK := args[0].(*parse.IdentifierNode)
		_, stringOK := args[1].(*parse.StringNode)
		if identOK && stringOK {
			if _, ok := skillFuncs[ident.Ident]; ok {
				return nil
			}
			return fmt.Errorf("template calls %q, which is not a registered skill function", ident.Ident)
		}
	}
	if len(args) == 1 {
		switch node := args[0].(type) {
		case *parse.StringNode:
			return nil
		case *parse.FieldNode:
			if len(node.Ident) == 1 {
				return nil
			}
		}
	}
	return fmt.Errorf("template action must be one bare field, a string, or a registered lookup")
}

// TestStampNamesTheVariantButSharesTheDigest pins the versioning property the
// single-source design exists for: both forms come from one body, so they
// must report the same content digest and go stale together. A per-variant digest
// would let a short install look current against a source its sibling outgrew.
func TestStampNamesTheVariantButSharesTheDigest(t *testing.T) {
	catalog := testCatalog(t)
	full := catalog.installBytes(renderTestSkill(t, catalog, "magus-vcs-hygiene", tier.SkillVariantFull))
	short := catalog.installBytes(renderTestSkill(t, catalog, "magus-vcs-hygiene", tier.SkillVariantShort))

	assert.Contains(t, string(full), "skill-variant: full")
	assert.Contains(t, string(short), "skill-variant: short")

	digest := footerDigestRe.FindStringSubmatch(string(full))
	require.Len(t, digest, 2)
	assert.Contains(t, string(short), "skill-content: "+digest[1],
		"one source body, one digest - the forms version together")
}

// TestGradeDestReportsAnUnreadableSkill: a skill magus cannot read is one it cannot
// vouch for, and the loop used to skip it and grade the location up to date. chmod 000
// any installed SKILL.md and doctor said everything was current, which is the one answer
// that stops a reader looking.
func TestGradeDestReportsAnUnreadableSkill(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	dest := ".claude/skills"
	_, _, err := catalog.WriteSkillTree(dir, dest, false)
	require.NoError(t, err)

	blocked := filepath.Join(dir, dest, "magus-run", "SKILL.md")
	require.NoError(t, os.Chmod(blocked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o644) })

	got := catalog.gradeDest(dir, HarnessSkillLocation{ID: "test", Path: dest})

	assert.True(t, got.Stale, "an unreadable installed skill graded as current")
	assert.Contains(t, got.Detail, "magus-run")
	assert.Contains(t, got.Detail, "cannot read it")
}

// TestGradeDestNamesALeftoverDirectoryAndItsFix: an unshipped directory with no
// readable stamp is one install cannot prune, and the reinstall the other reasons
// name would leave it there. It used to read "cannot read it ... re-run", a fix that
// never cleared the finding. Now Detail carries the command that does.
func TestGradeDestNamesALeftoverDirectoryAndItsFix(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	dest := ".claude/skills"
	_, _, err := catalog.WriteSkillTree(dir, dest, false)
	require.NoError(t, err)

	empty := filepath.Join(dir, dest, "magus-empty")
	require.NoError(t, os.MkdirAll(empty, 0o755))
	locked := filepath.Join(dir, dest, "magus-locked")
	require.NoError(t, os.MkdirAll(locked, 0o755))
	lockedSkill := filepath.Join(locked, "SKILL.md")
	require.NoError(t, os.WriteFile(lockedSkill, []byte("mine\n"), 0o644))
	require.NoError(t, os.Chmod(lockedSkill, 0o000))
	t.Cleanup(func() { _ = os.Chmod(lockedSkill, 0o644) })
	_, readError := os.ReadFile(lockedSkill)
	require.Error(t, readError)

	got := catalog.gradeDest(dir, HarnessSkillLocation{ID: "test", Path: dest})

	assert.Equal(t, Status{
		Location:      dest,
		Installed:     true,
		Stale:         true,
		Detail:        fmt.Sprintf("magus-empty: empty directory left behind by a skill this magus does not ship; a reinstall leaves it, so remove it: rmdir %s; magus-locked: cannot read its SKILL.md (%v), so magus cannot tell it wrote it and a reinstall leaves it; after a look, remove it: rm -r %s", filepath.Join(dest, "magus-empty"), readError, filepath.Join(dest, "magus-locked")),
		Leftovers:     []string{filepath.Join(dest, "magus-empty"), filepath.Join(dest, "magus-locked")},
		OnlyLeftovers: true,
	}, got)
}

// TestGradeDestLeftoverBesideARealFindingKeepsTheReinstall: a location that also has a
// stale shipped skill is still fixed by a reinstall, so OnlyLeftovers stays false.
func TestGradeDestLeftoverBesideARealFindingKeepsTheReinstall(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	dest := ".claude/skills"
	_, _, err := catalog.WriteSkillTree(dir, dest, false)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, dest, "magus-empty"), 0o755))
	require.NoError(t, os.Remove(filepath.Join(dir, dest, "magus-run", "SKILL.md")))

	got := catalog.gradeDest(dir, HarnessSkillLocation{ID: "test", Path: dest})

	assert.True(t, got.Stale)
	assert.False(t, got.OnlyLeftovers)
	assert.Equal(t, []string{filepath.Join(dest, "magus-empty")}, got.Leftovers)
}

// TestGradeDestReportsEveryReasonNotJustTheFirst pins the fix for gradeDest
// returning on the first offender. An orphaned directory that sorts before
// magus-query alphabetically used to short-circuit the loop and hide the
// version/schema mismatch on magus-query entirely: the reason an operator
// actually needs, since "not part of the form" tells them nothing about how
// stale the binary is.
func TestGradeDestReportsEveryReasonNotJustTheFirst(t *testing.T) {
	catalog := testCatalog(t)
	dir := t.TempDir()
	dest := ".claude/skills"
	_, _, err := catalog.WriteSkillTree(dir, dest, false)
	require.NoError(t, err)

	// Sorts before every shipped name, so the old first-offender return hit this
	// one and never reached magus-query.
	orphan := filepath.Join(dir, dest, "magus-aaa-orphan")
	require.NoError(t, os.MkdirAll(orphan, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(orphan, "SKILL.md"),
		catalog.StampSkill("magus-aaa-orphan", []byte("---\nname: magus-aaa-orphan\n---\n\n# gone\n"), tier.SkillVariantShort), 0o644))

	stale := "---\nname: magus-query\n---\nbody\n<!-- generated by: magus agent install; skill-stamp-format: magus.skill-stamp/v1alpha1; knowledge-api-version: magus.knowledge/v1alpha5; skill-content: deadbeefcafe; skill-variant: full -->\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, dest, "magus-query", "SKILL.md"), []byte(stale), 0o644))

	got := catalog.gradeDest(dir, HarnessSkillLocation{ID: "test", Path: dest})

	require.True(t, got.Stale)
	assert.Contains(t, got.Detail, "magus-aaa-orphan", "the orphan finding must still be reported")
	wantVersion := fmt.Sprintf("stale stamp (knowledge magus.knowledge/v1alpha5; binary knowledge %s)", catalog.schemaVersion)
	assert.Contains(t, got.Detail, wantVersion,
		"the version/schema mismatch must never be masked by an earlier, alphabetically-sorted finding")
	assert.Less(t, strings.Index(got.Detail, wantVersion), strings.Index(got.Detail, "magus-aaa-orphan"),
		"a version/schema mismatch sorts ahead of a lesser finding")
}

// TestGradeStampNeverMatchesTwoUnreadableDigests pins defect 3: unreadableDigest
// is what SkillDigest and computeContentDigest report when THIS binary could not
// hash its own embedded source. It is a failure marker, not a content value, so
// it must never satisfy gradeStamp's equality check. Before this fix, an
// installed file stamped by an equally broken magus (skill-content: unreadable)
// compared equal to a currently-broken binary's own unreadable digest and graded
// the pair up to date: two catalogs that both failed to hash their content,
// each vouching for the other.
func TestGradeStampNeverMatchesTwoUnreadableDigests(t *testing.T) {
	catalog := testCatalog(t)
	name := skillSources[0].name
	// Simulate THIS binary also failing to hash its own source for this skill.
	catalog.skillDigests[name] = unreadableDigest

	body := fmt.Sprintf("---\nname: %s\n---\nbody\n<!-- generated by: magus agent install; skill-stamp-format: %s; knowledge-api-version: %s; skill-content: %s; skill-variant: short -->\n",
		name, skillStampFormat, catalog.schemaVersion, unreadableDigest)

	got := catalog.gradeStamp(".claude/skills", "reinstall-cmd", body, catalog.SkillDigest(name))

	assert.True(t, got.Stale, "two catalogs that both failed to hash content must never grade as matching")
	assert.Contains(t, got.Detail, "unreadable")
}

// offeredWorkspace installs the catalog into the test harness path and adds
// one hand-authored skill beside it.
func offeredWorkspace(t *testing.T) (*Catalog, string) {
	t.Helper()
	catalog := testCatalog(t)
	dir := t.TempDir()
	writeTestHarness(t, dir)
	_, _, err := catalog.WriteSkillTree(dir, ".agents/skills", false)
	require.NoError(t, err)
	writeLocalSkill(t, dir, "acme-rules", "---\nname: acme-rules\ndescription: \"Our house rules.\"\n---\n\n# Acme\n\nShip on Fridays.\n")
	return catalog, dir
}

func writeLocalSkill(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, ".agents/skills", name, "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func TestOfferedListsShippedAndLocalSkillsOnce(t *testing.T) {
	catalog, dir := offeredWorkspace(t)

	got, err := catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{})
	require.NoError(t, err)
	require.Len(t, got, len(skillSources)+1)

	var names []string
	for _, s := range got {
		names = append(names, s.Name)
	}
	for i := 1; i < len(got); i++ {
		prev, cur := got[i-1], got[i]
		assert.True(t, prev.Name < cur.Name,
			"out of order at %d: %v", i, names)
	}

	idx := slices.IndexFunc(got, func(s types.Skill) bool { return s.Name == "acme-rules" })
	require.GreaterOrEqual(t, idx, 0)
	assert.Equal(t, types.Skill{
		Name:        "acme-rules",
		Description: "Our house rules.",
		Source:      "local",
		Body:        "# Acme\n\nShip on Fridays.\n",
		Current:     true,
	}, got[idx])

	idx = slices.IndexFunc(got, func(s types.Skill) bool { return s.Name == "magus-query" })
	require.GreaterOrEqual(t, idx, 0)
	description := skillSources[slices.IndexFunc(skillSources, func(s skillSource) bool { return s.name == "magus-query" })].description
	assert.Equal(t, types.Skill{
		Name: "magus-query", Description: description, Source: "shipped",
		Body: "# magus-query\n" + catalog.footer("magus-query", tier.SkillVariantShort), Current: true,
	}, got[idx])
}

func TestOfferedBodyIsTheInstalledFileWithoutFrontmatter(t *testing.T) {
	catalog, dir := offeredWorkspace(t)
	installed, err := os.ReadFile(filepath.Join(dir, ".agents/skills", anchorSkillRel))
	require.NoError(t, err)

	got, err := catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{Name: "magus-query"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, strings.HasSuffix(string(installed), "\n\n"+got[0].Body), "body must be the installed file after its frontmatter")
}

func TestOfferedIsNotCurrentOnceAnInstalledCopyDrifts(t *testing.T) {
	catalog, dir := offeredWorkspace(t)
	path := filepath.Join(dir, ".agents/skills", anchorSkillRel)
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(body, "hand edit\n"...), 0o644))

	got, err := catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{Name: "magus-query"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.False(t, got[0].Current)
}

func TestOfferedNameSelectsOneSkillOrNamesNearMatches(t *testing.T) {
	catalog, dir := offeredWorkspace(t)

	got, err := catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{Name: "acme-rules"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "local", got[0].Source)

	_, err = catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{Name: "magus-qery"})
	assert.EqualError(t, err, `agent: no skill named "magus-qery", near matches: magus-query`)

	_, err = catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{Name: "zzzzzzzzzzzzzzzzzzzz"})
	assert.ErrorContains(t, err, "none of the")
}

func TestOfferedLocalSkillsSkipStampedLitterAndRequireADescription(t *testing.T) {
	catalog, dir := offeredWorkspace(t)
	// An orphaned install carries the stamp: StaleSkillDirs reports it, and it is not
	// the workspace's own skill.
	writeLocalSkill(t, dir, "magus-retired", "---\nname: magus-retired\ndescription: old\n---\n\nold\n<!-- "+generatedSkillMarker+" -->\n")

	got, err := catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{})
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(got, func(s types.Skill) bool { return s.Name == "magus-retired" }))

	writeLocalSkill(t, dir, "bare", "# no frontmatter\n")
	_, err = catalog.Offered(context.Background(), dir, []string{"test-host"}, SkillQuery{})
	assert.EqualError(t, err, fmt.Sprintf("agent: %s has no frontmatter description, so no host can list it", filepath.Join(".agents/skills", "bare", "SKILL.md")))
}

// guardAdviceSkillCoverage maps each advisory the guard can emit to a token that
// must appear in some installed skill.
//
// The token is a magus command or target name, not a phrase: the skill teaches the same
// thing in its own words and rewording it should not fail a gate, but dropping
// the CAPABILITY should.
var guardAdviceSkillCoverage = map[string]string{
	"update":     ":update",
	"checkpoint": "magus vcs checkpoint",
	"search":     "magus refs",
	"cwd":        "magus where",
}

// TestGuardAdviceHasSkillCoverage keeps the guard's advisories reachable on every
// host, not just the one that can inject them.
//
// An advise reaches the MODEL on Claude Code alone. Codex rejects the
// additionalContext key outright, Cursor's command hook has no channel for a
// non-denial, and OpenCode can only log one for the person. That is those hosts'
// contract and magus cannot widen it, so the guard advisory is a timelier
// delivery of guidance, never its only copy.
//
// The installed skills ARE the common channel: plain files every host reads,
// carrying no host conditionals. So anything the guard would advise has to be in
// one, or three hosts out of four never learn it. That was not true when this was
// written: the charm advisory existed with the charm appearing in no skill at all,
// while the OpenCode plugin's own comment claimed "the same guidance ships in the
// installed skills, which is why the skills and the guard say the same things".
//
// Rendered rather than raw, because a skill names a command through {{cmd}} and the host
// reads what that renders to. Full form plus reference file: everything a skill teaches.
func TestGuardAdviceHasSkillCoverage(t *testing.T) {
	c := NewCatalog(skillFS, "", "magus.knowledge/v1alpha6")
	defs, err := c.EmbeddedSkills()
	require.NoError(t, err)

	var allBodies strings.Builder
	for _, def := range defs {
		r, err := c.Render(def, tier.SkillVariantFull)
		require.NoError(t, err, "render skill %s", def.Name)
		allBodies.WriteString(r.Body)
		allBodies.WriteString(r.Reference)
	}
	all := allBodies.String()

	for advisory, token := range guardAdviceSkillCoverage {
		assert.Contains(t, all, token,
			"the %s advisory teaches %q, and no shipped skill mentions it.\n"+
				"An advise reaches the model on Claude Code only, so a skill is where the other three\n"+
				"hosts learn this. Add it to the skill that owns the topic, or drop the advisory.",
			advisory, token)
	}
}

// TestTargetIsTheTaughtNoun pins the worst vocabulary-drift regression: the
// printed target definition and the magus-run skill's opening both teaching
// "target" as the unit of work, rather than sliding back to "operation" or
// "task" (docs/concepts/targets.md bans both as a Target substitute). This is
// deliberately narrow (a broad synonym grep false-positives too easily), so it
// only pins these two known-worst sites.
func TestTargetIsTheTaughtNoun(t *testing.T) {
	lower := strings.ToLower(types.TargetDefinition)
	assert.Contains(t, lower, "target", "TargetDefinition must teach target as the unit of work")
	assert.NotContains(t, lower, "operation", "TargetDefinition must not substitute operation for target")
	assert.NotContains(t, lower, "task", "TargetDefinition must not substitute task for target")

	data, err := fs.ReadFile(skillFS, "skills/magus-run/SKILL.md")
	require.NoError(t, err, "read magus-run SKILL.md")
	paragraphs := strings.SplitN(string(data), "\n\n", 3)
	require.GreaterOrEqual(t, len(paragraphs), 2, "SKILL.md must have an opening paragraph after its heading")
	opening := strings.ToLower(paragraphs[1])

	assert.Contains(t, opening, "target", "the magus-run skill opening must teach target as the unit of work")
	assert.NotContains(t, opening, "operation", "the magus-run skill opening must not substitute operation for target")
	// "task orchestrator" is the blessed product-positioning phrase (README.md uses it);
	// strip it before checking, so this pins task NOT being used as the taught noun
	// without banning the positioning phrase itself.
	withoutBlessedPhrase := strings.ReplaceAll(opening, "task orchestrator", "")
	assert.NotContains(t, withoutBlessedPhrase, "task",
		"the magus-run skill opening must not teach task as the unit of work (task orchestrator excepted)")
}

// vcsDriverSpellings maps each driver's Name() to how human-facing text may spell
// it. Unmapped names FAIL rather than pass, so adding a fifth backend forces a decision
// here instead of shipping text that silently covers four of five.
var vcsDriverSpellings = map[string][]string{
	"git": {"git"},
	"hg":  {"Mercurial", "hg"},
	"sl":  {"Sapling", "sl"},
	"jj":  {"Jujutsu", "jj"},
}

// TestAgentSkillsNameEveryVCSDriver keeps the agent skills at parity with the drivers.
//
// vcs/parity_test.go already pins parity for nineteen DRIVER METHODS across all four
// backends, so the repo has decided this matters. That enforcement stopped at the driver
// and never reached the text a reader meets, and the gap was not theoretical: the
// magus-vcs-hygiene DESCRIPTION named git and only git, and a description is what a host
// matches on to decide whether to load a skill at all. An agent in a Mercurial repo about
// to run `hg purge` would never have loaded the skill that exists to stop it.
//
// The driver list is READ FROM THE SOURCE rather than restated, so this cannot drift from
// what magus actually drives.
func TestAgentSkillsNameEveryVCSDriver(t *testing.T) {
	names := vcsDriverNames(t)
	require.NotEmpty(t, names, "found no VCS drivers; the Name() scan below stopped matching")

	catalog, err := os.ReadFile("catalog.go")
	require.NoError(t, err)
	desc := vcsHygieneDescription(t, string(catalog))

	for _, name := range names {
		spellings, ok := vcsDriverSpellings[name]
		require.Truef(t, ok, "vcs driver %q has no entry in vcsDriverSpellings; decide how the agent skills should spell it", name)
		assert.Truef(t, containsAny(desc, spellings),
			"the magus-vcs-hygiene description never names the %q backend (any of %v), so a host will not load it for that repository", name, spellings)
	}
}

// vcsDriverNames reads each driver's Name() return straight out of vcs/*.go.
func vcsDriverNames(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoRoot, "vcs", "*.go"))
	require.NoError(t, err)
	re := regexp.MustCompile(`func \(v \w+VCS\) Name\(\) string\s*{\s*return "([^"]+)"`)
	var names []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		body, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, m := range re.FindAllStringSubmatch(string(body), -1) {
			names = append(names, m[1])
		}
	}
	sort.Strings(names)
	return names
}

// vcsHygieneDescription pulls the one description line the skill catalog registers.
func vcsHygieneDescription(t *testing.T, catalog string) string {
	t.Helper()
	for line := range strings.SplitSeq(catalog, "\n") {
		if strings.Contains(line, `name: "magus-vcs-hygiene"`) {
			return line
		}
	}
	t.Fatal("magus-vcs-hygiene is not registered in internal/agent/catalog.go")
	return ""
}

func containsAny(haystack string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

type stampGradingSuite struct {
	suite.Suite
	catalog *Catalog
	name    string
}

func TestStampGrading(t *testing.T) {
	suite.Run(t, new(stampGradingSuite))
}

func (s *stampGradingSuite) SetupTest() {
	s.catalog = testCatalog(s.T())
	s.name = skillSources[0].name
}

func (s *stampGradingSuite) grade(stamp string) Status {
	body := fmt.Sprintf("---\nname: x\n---\nbody\n<!-- generated by: magus agent install; %s -->\n", stamp)
	return s.catalog.gradeStamp("skills", "reinstall-cmd", body, s.catalog.SkillDigest(s.name))
}

func (s *stampGradingSuite) TestTheCurrentStampIsUpToDate() {
	got := s.grade(fmt.Sprintf("skill-stamp-format: %s; knowledge-api-version: magus.knowledge/v1alpha6; skill-content: %s",
		skillStampFormat, s.catalog.SkillDigest(s.name)))
	s.False(got.Stale, got.Detail)
}

func (s *stampGradingSuite) TestAStampWithNoFormatIsStale() {
	got := s.grade(fmt.Sprintf("knowledge-api-version: magus.knowledge/v1alpha6; skill-content: %s",
		s.catalog.SkillDigest(s.name)))
	s.True(got.Stale)
	s.Contains(got.Detail, "no skill-stamp-format")
	s.Contains(got.Detail, "reinstall-cmd")
}

func (s *stampGradingSuite) TestAnUnknownFormatIsStale() {
	got := s.grade(fmt.Sprintf("skill-stamp-format: %s; knowledge-api-version: magus.knowledge/v1alpha6; skill-content: %s",
		"magus.skill-stamp/v1alpha2", s.catalog.SkillDigest(s.name)))
	s.True(got.Stale)
	s.Contains(got.Detail, fmt.Sprintf("stale stamp (format %s; this magus reads format %s)", "magus.skill-stamp/v1alpha2", skillStampFormat))
}

func (s *stampGradingSuite) TestACopyWithNoDigestIsStale() {
	got := s.grade(fmt.Sprintf("skill-stamp-format: %s; knowledge-api-version: magus.knowledge/v1alpha6", skillStampFormat))
	s.True(got.Stale)
	s.Contains(got.Detail, "no skill-content digest")
}

func (s *stampGradingSuite) TestAnotherSkillsDigestIsStale() {
	got := s.grade(fmt.Sprintf("skill-stamp-format: %s; knowledge-api-version: magus.knowledge/v1alpha6; skill-content: %s",
		skillStampFormat, s.catalog.SkillDigest(skillSources[1].name)))
	s.True(got.Stale)
	s.Contains(got.Detail, "content differs")
}

func (s *stampGradingSuite) TestOneSkillsChangeRestampsOnlyThatSkill() {
	dir := s.T().TempDir()
	const dest = "skills"
	_, _, err := s.catalog.WriteSkillTree(dir, dest, false)
	s.Require().NoError(err)

	files := make(fstest.MapFS, len(skillSources))
	for _, source := range skillSources {
		files[source.bodyPath] = &fstest.MapFile{Data: []byte(fmt.Sprintf("# %s\n", source.name))}
	}
	files[skillSources[0].bodyPath] = &fstest.MapFile{Data: []byte("# edited\n")}
	edited := NewCatalog(files, "## Magus\n\nUse the graph.\n", "magus.knowledge/v1alpha6").withHarnessSkills(hostSwitches{})

	location := HarnessSkillLocation{ID: "test", Path: dest}
	graded := edited.gradeDest(dir, location)
	s.True(graded.Stale)
	s.Contains(graded.Detail, s.name+": content differs")
	s.Equal(1, strings.Count(graded.Detail, "content differs"), graded.Detail)

	_, changed, err := edited.WriteSkillTree(dir, dest, true)
	s.Require().NoError(err)
	s.Equal([]string{filepath.Join(dest, s.name, "SKILL.md")}, changed)
	s.False(edited.gradeDest(dir, location).Stale)
}
