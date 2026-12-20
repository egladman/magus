package main

import (
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/generate/emit"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/types"
)

func main() {
	var out string
	command.Main(command.Command{
		Name:  "magus-skilldocs",
		Short: "Render the agent-skill reference from the embedded skills.",
		Usage: "magus-skilldocs -out <dir>",
		Flags: []command.Flag{{Name: "out", Kind: command.String, Doc: "Directory to write the skill reference into (required)", Target: &out}},
		Run: func(context.Context, command.Invocation) error {
			if out == "" {
				return exit.Usagef("-out is required")
			}
			return run(out)
		},
	})
}

// run renders the pages from the SAME embedded catalog `magus agent install` writes, which is
// what makes a documented skill and an installed one the same bytes by construction rather than
// by discipline.
//
// It used to read the bodies off disk through a `-src ../cmd/magus` relative path, because the
// assets lived beside the CLI and go:embed cannot reach across package directories. They live in
// internal/agent now, so this imports them.
//
// The real KnowledgeAPIVersion is threaded through, not a placeholder. It feeds the install
// stamp and these pages reproduce the stamp (writeStampTable), so a page claiming a
// `knowledge-api-version` no install ever writes would be worse than no page.
func run(outDir string) error {
	cat := agent.Default(types.KnowledgeAPIVersion)
	skills, err := cat.RenderedSkills()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	for _, skill := range skills {
		page := renderSkill(cat, skill)
		if err := emit.File(filepath.Join(outDir, skill.Name+".md"), []byte(page)); err != nil {
			return err
		}
	}
	if err := emit.File(filepath.Join(outDir, "index.md"), []byte(renderIndex(skills))); err != nil {
		return err
	}
	return prune(outDir, skills)
}

// prune deletes pages for skills this binary no longer ships.
//
// A generator that owns its writes but not its deletions cannot rename anything.
// Renaming a skill wrote the new page and left the old one (still published,
// still linked from nothing, still describing a skill nobody can install), and no
// gate reported it, because a drift check compares a generator's DECLARED outputs
// against what it wrote and an extra file is in neither set. The magus-docs
// generator has a test for exactly this orphan; this one had neither the test nor
// the pruning.
//
// Scoped to the pages this generator emits (<skill>.md plus index.md) rather than
// to the whole directory, so a hand-written page dropped in here is not collateral.
func prune(outDir string, shipped []agent.AgentSkill) error {
	keep := make(map[string]bool, len(shipped)+1)
	keep["index.md"] = true
	for _, s := range shipped {
		keep[s.Name+".md"] = true
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || keep[name] || !strings.HasPrefix(name, "magus-") || !strings.HasSuffix(name, ".md") {
			continue
		}
		if err := os.Remove(filepath.Join(outDir, name)); err != nil {
			return fmt.Errorf("remove stale skill page %s: %w", name, err)
		}
		fmt.Fprintf(os.Stderr, "magus-skilldocs: removed stale page %s\n", name)
	}
	return nil
}

// renderSkill shows the files under the skill's one installed name.
func renderSkill(cat *agent.Catalog, skill agent.AgentSkill) string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\ntitle: %s\ngenerated_from: internal/agent/skills/%s/SKILL.md\ndescription: %q\ntags: [agents, skills, %s]\n---\n\n",
		skill.Name, skill.Name, firstSentence(skill.Description), skill.Name)
	fmt.Fprintf(&b, "# %s\n\n%s\n\n", skill.Name, skill.Description)
	b.WriteString("Install the catalog with its provenance stamps so `magus doctor` can check for changes.\n\n")
	b.WriteString("```sh\nmagus agent install .claude/skills\n```\n\n")
	writeStampTable(&b, cat, skill)
	writeSkillFile(&b, skill.Name, "SKILL.md", skill.Body)
	if skill.Reference != "" {
		writeSkillFile(&b, skill.Name, "reference.md", skill.Reference)
	}
	return b.String()
}

func writeSkillFile(b *strings.Builder, dir, name, body string) {
	fmt.Fprintf(b, "## %s\n\n", name)
	fmt.Fprintf(b, "```sh\nmagus agent install --tar | tar -xO -f - %s/%s\n```\n\n", dir, name)
	writeFenced(b, body)
}

// writeFenced wraps body in a code fence LONGER than any backtick run inside it.
//
// A fixed three-backtick fence is broken here, and it shipped that way: every skill
// body contains its own fenced examples (6 of them in magus-buzz-lang), and Markdown
// fences do not nest: the body's first ```sh closed the wrapper, so most of the page
// rendered as live Markdown instead of verbatim text. CommonMark closes a fence only
// on a run at least as long as the opener, so measuring the longest run and adding
// one is the fix.
func writeFenced(w *strings.Builder, body string) {
	longest := 0
	for _, line := range strings.Split(body, "\n") {
		start := 0
		for start < len(line) && start < 3 && line[start] == ' ' {
			start++
		}
		run := 0
		for start+run < len(line) && line[start+run] == '`' {
			run++
		}
		if run > longest {
			longest = run
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	fmt.Fprintf(w, `%smarkdown
%s
%s

`, fence, body, fence)
}

func renderIndex(skills []agent.AgentSkill) string {
	var b strings.Builder
	b.WriteString("---\ntitle: Agent skills\n")
	b.WriteString("description: \"Every skill magus installs, generated from the embedded catalog.\"\n")
	b.WriteString("tags: [agents, skills, reference]\npage_type: overview\n---\n\n")
	b.WriteString("# Agent skills\n\n")
	b.WriteString("Each skill has one directory. Start with `SKILL.md` and follow its links to\n")
	b.WriteString("`reference.md` for examples and details. See [Skills](../../guides/integrations/agents/skills.md) for installation instructions.\n\n")

	b.WriteString("<div class=\"grid landing-cards\">\n")
	for _, skill := range skills {
		fmt.Fprintf(&b, "  <a class=\"landing-card\" href=\"%s/\">"+
			"<span class=\"landing-card-title\">%s</span>"+
			"<span class=\"landing-card-body\">%s</span></a>\n",
			skill.Name, skill.Name, html.EscapeString(firstSentence(skill.Description)))
	}
	b.WriteString("</div>\n")
	return b.String()
}

// firstSentence trims a skill's description to its opening claim, for a table cell
// and a frontmatter line where the full trigger text would not fit.
func firstSentence(s string) string {
	if i := strings.Index(s, ". "); i > 0 {
		return s[:i+1]
	}
	return s
}

// writeStampTable renders the provenance frontmatter an INSTALLED copy carries.
//
// The page already tells the reader that an installed skill is stamped and that
// copied text is not, then never showed the stamp, so the one concrete reason to
// prefer `magus agent install` over copy-paste was an assertion rather than
// something you could look at. These are the exact fields `magus doctor`
// reads to decide "up to date" or "STALE".
//
// The values come from the catalog rather than a literal, so the table cannot
// drift from what install actually writes.
func writeStampTable(b *strings.Builder, cat *agent.Catalog, skill agent.AgentSkill) {
	body := string(cat.StampSkill(skill.Name, cat.RenderSkill(skill), skill.Variant))

	b.WriteString("## What an installed copy carries\n\n")
	b.WriteString("`magus agent install` writes this frontmatter above the body. " +
		"`magus doctor` reads it to report whether your installed skills are current.\n\n")
	b.WriteString("| field | value |\n| --- | --- |\n")
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		key, value, ok := strings.Cut(line, ":")
		if !ok || key == "" || key == "---" {
			continue
		}
		// Stop at the body: the closing --- ends the frontmatter, and the long
		// description is already the page's subtitle.
		if key == "name" || key == "description" {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		fmt.Fprintf(b, "| `%s` | `%s` |\n", key, value)
		if key == "skill-variant" {
			break
		}
	}
	b.WriteString("\nThe `skill-content` digest covers the source of this skill and its reference.\n\n")
}
