package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/docs"
	"github.com/egladman/magus/libs/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// generate renders the whole reference into a fresh directory. It drives the real
// embedded bodies rather than a fixture on purpose: the pages exist so a skill
// edit cannot leave the documentation describing a version nobody installs, and a
// fixture would give that guarantee about the fixture.
func generate(t *testing.T) string {
	t.Helper()
	out := t.TempDir()
	require.NoError(t, run(out))
	return out
}

func page(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(b)
}

func TestWriteFencedCountsIndentedClosingFence(t *testing.T) {
	var got strings.Builder
	writeFenced(&got, "- example:\n\n  ```sh\n  magus affected ci\n  ```")

	assert.True(t, strings.HasPrefix(got.String(), "````markdown\n"))
	assert.True(t, strings.HasSuffix(got.String(), "\n````\n\n"))
}

// TestWriteFencedUsesThreeBackticksForPlainText keeps the fence from growing
// without cause: a body with no fences of its own reads better in the source at
// the conventional three.
func TestWriteFencedUsesThreeBackticksForPlainText(t *testing.T) {
	var got strings.Builder
	writeFenced(&got, "plain prose with an `inline` span")

	assert.Equal(t, "```markdown\nplain prose with an `inline` span\n```\n\n", got.String())
}

// TestRunWritesOnePagePerShippedSkill pins the file set the site publishes. A
// page for a skill this binary does not ship is a page nobody can install from,
// and a missing one is a skill with no documentation at all.
func TestRunWritesOnePagePerShippedSkill(t *testing.T) {
	out := generate(t)

	entries, err := os.ReadDir(out)
	require.NoError(t, err)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}

	defs, err := agent.Default("").EmbeddedSkills()
	require.NoError(t, err)
	want := []string{"index.md"}
	for _, d := range defs {
		want = append(want, d.Name+".md")
	}
	sort.Strings(want)
	sort.Strings(got)
	assert.Equal(t, want, got)
}

func TestSkillPageShowsInstalledFilesAndStamp(t *testing.T) {
	body := page(t, generate(t), "magus-query.md")

	fm, ok := docs.ParseFrontmatter(body)
	require.True(t, ok, "the page has no parsable frontmatter")
	assert.Equal(t, docs.Frontmatter{
		Title:         "magus-query",
		GeneratedFrom: "internal/agent/skills/magus-query/SKILL.md",
		Description:   fm.Description, // checked below
		Tags:          []string{"agents", "skills", "magus-query"},
	}, fm)
	assert.True(t, strings.HasSuffix(fm.Description, "."), "the description is trimmed to its opening claim: %q", fm.Description)
	assert.NotContains(t, fm.Description, "Use INSTEAD of Grep", "the trigger text does not belong in a frontmatter description")

	for _, want := range []string{
		"## What an installed copy carries",
		"| `skill-content` | `",
		"| `skill-variant` | `short` |",
		"## SKILL.md",
		"tar -xO -f - magus-query/SKILL.md",
		"## reference.md",
		"tar -xO -f - magus-query/reference.md",
	} {
		assert.Contains(t, body, want)
	}
	assert.NotContains(t, body, "magus-query-full")
}

// TestStampTableStopsAtTheBody guards writeStampTable's scan, which walks the
// stamped frontmatter line by line. The description is the page's subtitle
// already, and the body below it is not frontmatter at all; either leaking into
// the table would publish prose as a stamp field.
func TestStampTableStopsAtTheBody(t *testing.T) {
	body := page(t, generate(t), "magus-query.md")
	table := body[strings.Index(body, "## What an installed copy carries"):]
	table = table[:strings.Index(table, "## SKILL.md")]

	assert.NotContains(t, table, "| `name` |")
	assert.NotContains(t, table, "| `description` |")
	assert.NotContains(t, table, "| `---` |")
}

// A renamed skill's old page URL is not kept alive. Renaming one breaks that link,
// deliberately: magus is pre-1.0 and a redirect list is a second place the name lives.
func TestARenamedSkillPageCarriesNoRedirect(t *testing.T) {
	out := generate(t)

	assert.NotContains(t, page(t, out, "magus-upstream-docs.md"), "aliases:")
	assert.NotContains(t, page(t, out, "magus-query.md"), "aliases:")
}

func TestIndexCardsEverySkill(t *testing.T) {
	out := generate(t)
	index := page(t, out, "index.md")

	defs, err := agent.Default("").EmbeddedSkills()
	require.NoError(t, err)
	for _, d := range defs {
		assert.Contains(t, index, fmt.Sprintf("<a class=\"landing-card\" href=\"%s/\">", d.Name), "no index card for %s", d.Name)
	}
	assert.Equal(t, len(defs), strings.Count(index, `class="landing-card"`), "one card per skill, no more")

	fm, ok := docs.ParseFrontmatter(index)
	require.True(t, ok)
	assert.Equal(t, "overview", fm.PageType)
}

// TestPruneDeletesOnlyTheGeneratorsOwnOrphans is the fix for a rename that wrote
// the new page and left the old one published, linked from nothing, describing a
// skill nobody can install. Scoped to the pages this generator emits, so a
// hand-written page dropped in the directory is not collateral.
func TestPruneDeletesOnlyTheGeneratorsOwnOrphans(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"magus-query.md", "magus-renamed-away.md", "index.md", "notes.md", "magus-query.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "magus-a-directory.md"), 0o755))

	require.NoError(t, prune(dir, []agent.AgentSkill{{Name: "magus-query"}}))

	for _, kept := range []string{"magus-query.md", "index.md", "notes.md", "magus-query.txt", "magus-a-directory.md"} {
		_, err := os.Stat(filepath.Join(dir, kept))
		require.NoError(t, err, "%s was removed", kept)
	}
	_, err := os.Stat(filepath.Join(dir, "magus-renamed-away.md"))
	assert.True(t, os.IsNotExist(err), "the orphaned page survived pruning")
}

func TestPruneReportsAnUnreadableDirectory(t *testing.T) {
	assert.Error(t, prune(filepath.Join(t.TempDir(), "absent"), nil))
}

// The digest guard that stood here is GONE, and deliberately: it checked that run refused a -src
// directory holding no agents-section.md, because the section feeds the content fingerprint the
// stamp table publishes and a placeholder would print a digest no install ever writes. The section
// is embedded in internal/agent now and arrives with the catalog, so there is no longer a wrong
// one to pass. The move deleted the failure mode rather than the check for it.

func TestFirstSentence(t *testing.T) {
	assert.Equal(t, "One claim.", firstSentence("One claim. Then the trigger text."))
	assert.Equal(t, "No sentence break", firstSentence("No sentence break"))
	assert.Equal(t, "Ends in a period.", firstSentence("Ends in a period."))
	assert.Equal(t, ". Leading break is not a split", firstSentence(". Leading break is not a split"))
}
