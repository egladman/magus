package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/egladman/magus/internal/hint"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"strconv"
	"strings"
	"testing"
)

// docShard is assembleDocs's shard alone. The citations it also returns are @links's
// input, exercised in links_test.go.
func docShard(root string, spells []types.Spell, notesPath string) Shard {
	s, _ := assembleDocs(root, spells, nil, notesPath)
	return s
}

func TestDocsDanglingCodeReferenceMGS7002(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	// MGS2001 is registered (PathReadDenied); MGS9998 is not.
	ws.Write("docs/x.md", "See MGS2001, but MGS9998 does not exist.\n")

	out := mergeAll([]Shard{docShard(root, nil, "")}).Output()

	// A registered code still gets its inferred documents edge.
	assert.True(t, hasEdge(out, "doc:docs/x.md", "diagnostic:MGS2001", types.RelationDocuments))
	// An unregistered code produces NO dangling edge; instead the doc is tagged.
	_, ok := findEdge(out, "doc:docs/x.md", "diagnostic:MGS9998", types.RelationDocuments)
	assert.False(t, ok, "no dangling edge to an unregistered code")
	d, ok := nodeByID(out, "doc:docs/x.md")
	require.True(t, ok)
	assert.Equal(t, []types.DiagnosticCode{types.DanglingDocReference}, d.Diagnostics)
	assert.Contains(t, d.Attrs["unknown_codes"], "MGS9998")
}

// TestDocHeadingsAnchorsMatchGoldmark pins the section anchors to what the site renders. A
// section node's anchor must be byte-identical to the page's rendered heading id, or the
// pointer names a fragment that does not exist. These cases mirror the glossarySlug pin in
// docs/lib/glossary.buzz, the site's own check of the same algorithm.
func TestDocHeadingsAnchorsMatchGoldmark(t *testing.T) {
	got := docHeadings([]byte("# Output reference\n\n## MAGUS.md\n\n### One-off\n\n# CI\n"))
	assert.Equal(t, []docHeading{
		{level: 1, text: "Output reference", anchor: "output-reference", start: 0, end: 19},
		{level: 2, text: "MAGUS.md", anchor: "magusmd", start: 20, end: 32},
		{level: 3, text: "One-off", anchor: "one-off", start: 33, end: 45},
		{level: 1, text: "CI", anchor: "ci", start: 46, end: 51},
	}, got)
}

func TestSectionBodiesSplitAtEveryHeading(t *testing.T) {
	body := []byte("Lead paragraph.\n\n# Top\n\nintro text\n\n## Sub\n\nsub text\n```sh\n# not a heading\n```\n\n# Next\nlast\n")
	got := sectionBodies(body, docHeadings(body))
	assert.Equal(t, map[string]string{
		"":     "Lead paragraph.",
		"top":  "intro text",
		"sub":  "sub text\n```sh\n# not a heading\n```",
		"next": "last",
	}, got, "a section ends at the next heading of any level; a fenced # is body; text before the first heading is the page's")
}

func TestSectionBodiesSetextAndEmptySections(t *testing.T) {
	body := []byte("Title\n=====\n\n## Empty\n\n## Full\nwords here")
	got := sectionBodies(body, docHeadings(body))
	assert.Equal(t, map[string]string{"full": "words here"}, got,
		"a setext underline belongs to its heading, and a section with no text has no entry")
}

func TestSectionBodiesWithoutHeadingsGoToThePage(t *testing.T) {
	body := []byte("just prose\n")
	assert.Equal(t, map[string]string{"": "just prose"}, sectionBodies(body, docHeadings(body)))
	assert.Empty(t, sectionBodies([]byte("  \n"), nil))
}

func TestAssembleDocsFillsSectionText(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.Write("docs/guide.md", "---\ntitle: Guide\n---\nopening words\n# Top\n\nintro\n\n## Sub\n\nbody\n")

	sh := docShard(ws.Root(), nil, "")
	assert.Equal(t, map[string]string{
		"doc:docs/guide.md":            "opening words",
		"docsection:docs/guide.md#top": "intro",
		"docsection:docs/guide.md#sub": "body",
	}, sh.Text, "the frontmatter is no one's text")
	for _, n := range sh.Nodes {
		assert.NotContains(t, n.Doc, "intro", "a body never rides on a node")
	}
}

func TestDocHeadingsDedupsRepeatedAnchors(t *testing.T) {
	got := docHeadings([]byte("# Setup\n\n## Setup\n"))
	require.Len(t, got, 2)
	assert.Equal(t, "setup", got[0].anchor)
	assert.Equal(t, "setup-1", got[1].anchor, "goldmark suffixes a repeated heading id; the graph must match the page")
}

func TestDocHeadingsIgnoresCodeFences(t *testing.T) {
	// A "#" inside a fenced code block is a comment, not a heading.
	got := docHeadings([]byte("# Real\n\n```sh\n# not a heading\n```\n"))
	require.Len(t, got, 1)
	assert.Equal(t, "Real", got[0].text)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type DocSectionsSuite struct {
	suite.Suite
}

func TestDocSectionsSuite(t *testing.T) { suite.Run(t, new(DocSectionsSuite)) }

// sectionsPage has a repeated heading, a fenced "#" line, a setext heading
// and frontmatter.
const sectionsPage = "---\ntitle: T\n---\n" +
	"# Setup\n\n```sh\n# not a heading\n```\n\n" +
	"## Setup\ntext\n\n" +
	"Other\n=====\nlast\n"

func (s *DocSectionsSuite) TestAnchorsMatchGoldmarkWithDuplicatesAndFences() {
	var anchors []string
	for _, sec := range DocSections(sectionsPage) {
		anchors = append(anchors, sec.Anchor)
	}
	s.Equal([]string{"setup", "setup-1", "other"}, anchors)
}

func (s *DocSectionsSuite) TestExtentsAreFileLines() {
	got := DocSections(sectionsPage)
	s.Require().Len(got, 3)
	s.Equal([]int{4, 10, 13}, []int{got[0].StartLine, got[1].StartLine, got[2].StartLine})
	s.Equal([]int{11, 11, 15}, []int{got[0].EndLine, got[1].EndLine, got[2].EndLine},
		"a section ends before the next heading of its level or above, trailing blanks dropped")
	s.Equal([]int{8, 11, 15}, []int{got[0].BodyEndLine, got[1].BodyEndLine, got[2].BodyEndLine},
		"a parent's body stops at its first sub-section")
}

func (s *DocSectionsSuite) TestDigestCoversTheExtent() {
	lines := strings.Split(sectionsPage, "\n")
	got := DocSections(sectionsPage)
	s.Require().Len(got, 3)
	s.Equal(sha256Hex(strings.Join(lines[3:11], "\n")), got[0].Digest)
	s.Equal(sha256Hex(strings.Join(lines[9:11], "\n")), got[1].Digest)
	s.NotEqual(got[0].Digest, DocSections(strings.Replace(sectionsPage, "text", "TEXT", 1))[0].Digest)
}

func (s *DocSectionsSuite) TestNodeAttrsCarryTheExtent() {
	ws := testkit.NewWorkspace(s.T())
	ws.Write("docs/p.md", sectionsPage)
	out := mergeAll([]Shard{docShard(ws.Root(), nil, "")}).Output()
	n, ok := nodeByID(out, "docsection:docs/p.md#setup-1")
	s.Require().True(ok)
	s.Equal("10", n.Attrs[attrStartLine])
	s.Equal("11", n.Attrs[attrEndLine])
	s.Equal("11", n.Attrs[attrBodyEndLine])
	s.NotEmpty(n.Attrs[attrDigest])
}

// TestAssembleDocsEmitsSectionNodes checks the retrieval unit: a page node plus one node per
// heading, each a citable pointer, with a heading contained by its enclosing heading rather
// than by the page, so the graph mirrors the outline and a nested query stays scoped.
func TestAssembleDocsEmitsSectionNodes(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("docs/guide.md", "---\ntitle: Guide\n---\n# Top\n\nintro\n\n## Sub\n\nbody\n")

	out := mergeAll([]Shard{docShard(root, nil, "")}).Output()

	top, ok := nodeByID(out, "docsection:docs/guide.md#top")
	require.True(t, ok, "a section node per heading")
	// The node is a citable pointer into the page.
	wantTop := types.KnowledgeNode{
		ID:     "docsection:docs/guide.md#top",
		Kind:   types.KindDocSection,
		Label:  "Top",
		Source: "docs/guide.md#top",
		Attrs: map[string]string{
			attrAnchor: "top", attrLevel: "1",
			attrStartLine: "4", attrEndLine: "10", attrBodyEndLine: "6",
			attrDigest: sha256Hex("# Top\n\nintro\n\n## Sub\n\nbody"),
		},
	}
	assert.Equal(t, wantTop, top)

	// The page contains the top heading; the top heading (not the page) contains the sub.
	assert.True(t, hasEdge(out, "doc:docs/guide.md", "docsection:docs/guide.md#top", types.RelationContains))
	assert.True(t, hasEdge(out, "docsection:docs/guide.md#top", "docsection:docs/guide.md#sub", types.RelationContains))
	assert.False(t, hasEdge(out, "doc:docs/guide.md", "docsection:docs/guide.md#sub", types.RelationContains),
		"a nested heading is contained by its parent heading, not the page")
}

func TestDocsFrontmatterAttrs(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	// A page with frontmatter title/tags, and one without: the second must carry
	// neither attr (best-effort, not a hard requirement).
	ws.Write("docs/charms.md", "---\ntitle: Charms\ntags: [reference, argv]\n---\n\nCharms modify argv.\n")
	ws.Write("docs/plain.md", "# Plain\nNo frontmatter here.\n")

	out := mergeAll([]Shard{docShard(root, nil, "")}).Output()

	charms, ok := nodeByID(out, "doc:docs/charms.md")
	require.True(t, ok)
	assert.Equal(t, "Charms", charms.Attrs[attrTitle])
	assert.Equal(t, "reference,argv", charms.Attrs[attrTags])

	plain, ok := nodeByID(out, "doc:docs/plain.md")
	require.True(t, ok)
	assert.Empty(t, plain.Attrs[attrTitle], "no frontmatter, no title attr")
	assert.Empty(t, plain.Attrs[attrTags])
}

// TestDocsFrontmatterCoexistsWithDiagnostic guards that a page carrying BOTH
// frontmatter and a dangling-code reference keeps both sets of attrs (the
// diagnostic branch merges rather than clobbering the frontmatter map).
func TestDocsFrontmatterCoexistsWithDiagnostic(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("docs/x.md", "---\ntitle: X\n---\n\nMentions MGS9998 which does not exist.\n")

	out := mergeAll([]Shard{docShard(root, nil, "")}).Output()

	d, ok := nodeByID(out, "doc:docs/x.md")
	require.True(t, ok)
	assert.Equal(t, "X", d.Attrs[attrTitle], "frontmatter survives the diagnostic branch")
	assert.Equal(t, []types.DiagnosticCode{types.DanglingDocReference}, d.Diagnostics)
}

// TestMagusMdNotIngested guards the fixpoint fix: MAGUS.md is a generated catalog,
// so it must NOT become a doc node even when present on disk. Ingesting it would make
// it both an input and an output (its body carries live counts that feed edges that
// change the counts), which is what produced the "settle gen fixpoint" churn.
func TestMagusMdNotIngested(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("MAGUS.md", "# magus\nUses the `go` spell; see MGS2001.\n")
	ws.Write("README.md", "The `go` spell.\n")

	out := mergeAll([]Shard{docShard(root, []types.Spell{{Name: "go"}}, "")}).Output()

	_, ok := nodeByID(out, "doc:MAGUS.md")
	assert.False(t, ok, "generated MAGUS.md must not be ingested as a doc node")
	for _, e := range out.Links {
		assert.NotEqualf(t, "doc:MAGUS.md", e.Source, "no edges should originate from the excluded MAGUS.md (found -> %s)", e.Target)
	}
	// README.md is still ingested (control: the exclusion is MAGUS.md-specific).
	_, ok = nodeByID(out, "doc:README.md")
	assert.True(t, ok, "README.md is still ingested")
}

func TestAssembleDocs(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	// The CURRENT (post-reorg) layout: codes under reference/codes, spells under
	// concepts/spells, modules under reference/buzz. The matchers anchor on filename +
	// path segment, not a fixed prefix, so these must produce documents edges: the exact
	// thing the reorg silently broke.
	ws.Write("docs/reference/codes/sandbox/MGS2010.md", "# MGS2010\nRelated to MGS2001. See [go spell](../../../concepts/spells/go.md).\n")
	ws.Write("docs/concepts/spells/go.md", "# go\nThe go spell.\n")
	ws.Write("docs/reference/buzz/fs.md", "# fs\nFilesystem module.\n")
	ws.Write("README.md", "Uses the `go` spell; see MGS2010 when it fails.\n")

	out := mergeAll([]Shard{docShard(root, []types.Spell{{Name: "go"}}, "")}).Output()

	for _, id := range []string{"doc:docs/reference/codes/sandbox/MGS2010.md", "doc:docs/concepts/spells/go.md", "doc:docs/reference/buzz/fs.md", "doc:README.md"} {
		_, ok := nodeByID(out, id)
		assert.Truef(t, ok, "missing doc node %q", id)
	}

	// Path-convention documents edges survive the reorg layout.
	e, ok := findEdge(out, "doc:docs/reference/codes/sandbox/MGS2010.md", "diagnostic:MGS2010", types.RelationDocuments)
	require.True(t, ok, "code page documents its diagnostic under reference/codes")
	assert.Equal(t, types.ConfidenceExtracted, e.Confidence)
	e, ok = findEdge(out, "doc:docs/concepts/spells/go.md", "spell:go", types.RelationDocuments)
	require.True(t, ok, "spell page documents its spell under concepts/spells")
	assert.Equal(t, types.ConfidenceExtracted, e.Confidence)
	e, ok = findEdge(out, "doc:docs/reference/buzz/fs.md", "module:fs", types.RelationDocuments)
	require.True(t, ok, "module page documents its module under reference/buzz")
	assert.Equal(t, types.ConfidenceExtracted, e.Confidence)

	// In-body MGS mention -> inferred; a markdown link -> references.
	e, ok = findEdge(out, "doc:docs/reference/codes/sandbox/MGS2010.md", "diagnostic:MGS2001", types.RelationDocuments)
	require.True(t, ok, "in-body MGS2001 mention")
	assert.Equal(t, types.ConfidenceInferred, e.Confidence)
	assert.True(t, hasEdge(out, "doc:docs/reference/codes/sandbox/MGS2010.md", "doc:docs/concepts/spells/go.md", types.RelationReferences), "resolved markdown link")

	// README mentions the go spell in backticks and MGS2010 in prose (both inferred).
	assert.True(t, hasEdge(out, "doc:README.md", "spell:go", types.RelationDocuments))
	assert.True(t, hasEdge(out, "doc:README.md", "diagnostic:MGS2010", types.RelationDocuments))
}

// TestDocsPathResilience guards against the reorg-style regression: the documents edges must
// key on entity identity + a path segment, NOT a fixed directory prefix, so moving the docs
// tree cannot silently sever them. Entities here sit under a directory no convention names.
func TestDocsPathResilience(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("handbook/errors/MGS2001.md", "# MGS2001\n") // code: filename-keyed
	ws.Write("handbook/spells/go.md", "# go\n")           // spell: "spells" segment
	ws.Write("handbook/buzz/fs.md", "# fs\n")             // module: "buzz" segment
	ws.Write("handbook/errors/MGS9998.md", "# MGS9998\n") // unregistered code
	ws.Write("handbook/spells/notaspell.md", "# not\n")   // not a known spell

	out := mergeAll([]Shard{docShard(root, []types.Spell{{Name: "go"}}, "")}).Output()

	assert.True(t, hasEdge(out, "doc:handbook/errors/MGS2001.md", "diagnostic:MGS2001", types.RelationDocuments), "code edge is directory-agnostic")
	assert.True(t, hasEdge(out, "doc:handbook/spells/go.md", "spell:go", types.RelationDocuments), "spell edge anchors on the spells segment")
	assert.True(t, hasEdge(out, "doc:handbook/buzz/fs.md", "module:fs", types.RelationDocuments), "module edge anchors on the buzz segment")

	// Guards: an unregistered code and a non-spell page under a spells dir link nothing.
	assert.False(t, hasEdge(out, "doc:handbook/errors/MGS9998.md", "diagnostic:MGS9998", types.RelationDocuments), "unregistered code has no documents edge")
	assert.False(t, hasEdge(out, "doc:handbook/spells/notaspell.md", "spell:notaspell", types.RelationDocuments), "non-spell page under spells/ links nothing")
}

// TestDocsSectionAttr checks the derived section attr: a page carries its docs/ top-level
// section so it is queryable by where it lives, with no section for top-level or non-docs.
func TestDocsSectionAttr(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("docs/guides/mcp.md", "# MCP\n")
	ws.Write("docs/glossary.md", "# Glossary\n")
	ws.Write("README.md", "# Readme\n")

	out := mergeAll([]Shard{docShard(root, nil, "")}).Output()

	n, ok := nodeByID(out, "doc:docs/guides/mcp.md")
	require.True(t, ok)
	assert.Equal(t, "guides", n.Attrs[attrSection], "section derived from path")

	n, ok = nodeByID(out, "doc:docs/glossary.md")
	require.True(t, ok)
	_, has := n.Attrs[attrSection]
	assert.False(t, has, "top-level doc has no section")

	n, ok = nodeByID(out, "doc:README.md")
	require.True(t, ok)
	_, has = n.Attrs[attrSection]
	assert.False(t, has, "doc outside docs/ has no section")
}

// TestDocsCommandReferences checks the doc<->command interconnection: a `magus <sub>` mention
// references the manpage doc that documents it, and a manpage never references itself.
func TestDocsCommandReferences(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("docs/reference/manpage/magus-run.md", "# magus run\nRun a target.\n")
	ws.Write("docs/concepts/targets.md", "A target is what you run with `magus run`.\n")

	out := mergeAll([]Shard{docShard(root, nil, "")}).Output()

	e, ok := findEdge(out, "doc:docs/concepts/targets.md", "doc:docs/reference/manpage/magus-run.md", types.RelationReferences)
	require.True(t, ok, "a `magus run` mention references its manpage doc")
	assert.Equal(t, types.ConfidenceInferred, e.Confidence)
	assert.False(t, hasEdge(out, "doc:docs/reference/manpage/magus-run.md", "doc:docs/reference/manpage/magus-run.md", types.RelationReferences), "manpage does not reference itself")
}

// A doc under a VCS-ignored path must not become a graph node. The concrete case
// this exists for: `magus agent install` writes rendered copies of internal/agent/skills/
// into .agents/, .opencode/, and .claude/, all three declared generated in
// .gitignore. Indexing them made the committed graph depend on which provider trees
// the person regenerating it happened to have installed, so the drift gate failed
// for everyone else and CI could never reproduce it.
func TestFindDocFiles_SkipsVCSIgnored(t *testing.T) {
	r := testkit.NewRepository(t, nil)
	root := r.Root()
	write := r.Write

	write(".gitignore", ".agents/skills/\n.claude/skills/*\n!.claude/skills/hand-authored/\n")
	write("README.md", "# readme")
	write("docs/guide.md", "# guide")
	write(".agents/skills/installed/SKILL.md", "# installed copy")
	write(".claude/skills/installed/SKILL.md", "# installed copy")
	write(".claude/skills/hand-authored/SKILL.md", "# hand authored")

	got := findDocFiles(root, "")

	assert.Contains(t, got, "README.md")
	assert.Contains(t, got, "docs/guide.md")
	// The negation in .gitignore is the whole reason this filters on IGNORED rather
	// than on untracked: hand-authored is uncommitted here too, and must survive.
	assert.Contains(t, got, ".claude/skills/hand-authored/SKILL.md",
		"a re-included path is not ignored and must still be indexed")
	assert.NotContains(t, got, ".agents/skills/installed/SKILL.md")
	assert.NotContains(t, got, ".claude/skills/installed/SKILL.md")
}

// No VCS at all is a normal way to run magus, and it must not silently empty the
// doc set. No answer means index what was found.
func TestFindDocFiles_NoVCSIndexesEverything(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.Write("README.md", "# readme")

	assert.Equal(t, []string{"README.md"}, findDocFiles(ws.Root(), ""))
}

// TestFindDocFiles_ExcludesDeclaredNotes is the guard against the quietest failure in the
// notes design: this walk takes EVERY .md in the workspace, not just docs/, so a notes
// store would silently arrive in @docs as kind:doc on the next build, conflating
// human-authored notes with documentation, which is the one distinction the store exists
// to draw.
//
// Both directions matter. The exclusion follows the DECLARED path, so a workspace that
// declares nothing keeps indexing a directory that merely happens to be called notes.
func TestFindDocFiles_ExcludesDeclaredNotes(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("docs/guide.md", "a real doc\n")
	ws.Write("notes/cache-pairing.md", "---\nname: cache-pairing\n---\n\nprose\n")
	ws.Write("team/notes/deep.md", "---\nname: deep\n---\n\nprose\n")

	assert.Equal(t,
		[]string{"docs/guide.md", "notes/cache-pairing.md", "team/notes/deep.md"},
		findDocFiles(root, ""),
		"with nothing declared, a directory named notes is just documentation")

	assert.Equal(t,
		[]string{"docs/guide.md", "team/notes/deep.md"},
		findDocFiles(root, "notes"),
		"the declared store is excluded; an unrelated notes dir elsewhere is not")

	assert.Equal(t,
		[]string{"docs/guide.md", "notes/cache-pairing.md"},
		findDocFiles(root, "team/notes"),
		"the exclusion follows the declaration, not the name")
}

// TestAssembleDocs_DeclaredNotesProduceNoDocNode closes the same gap one level up, at the
// shard, which is what a query actually reads.
func TestAssembleDocs_DeclaredNotesProduceNoDocNode(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	ws.Write("docs/guide.md", "a real doc\n")
	ws.Write("notes/cache-pairing.md", "---\nname: cache-pairing\n---\n\nprose\n")

	out := mergeAll([]Shard{docShard(root, nil, "notes")}).Output()

	_, ok := nodeByID(out, "doc:docs/guide.md")
	assert.True(t, ok, "documentation is still indexed")
	_, ok = nodeByID(out, "doc:notes/cache-pairing.md")
	assert.False(t, ok, "a note must never become a doc node")
}

func TestRunCommands(t *testing.T) {
	cases := []struct {
		line string
		want []runCommand
	}{
		{"magus run lint docs", []runCommand{{target: "lint", projects: []string{"docs"}}}},
		{"$ ./magus run go-build:rw ./ # writes ./magus", []runCommand{{target: "go-build", projects: []string{"."}}}},
		{"magus run ci:gha . -- --inherited=fatal", []runCommand{{target: "ci", projects: []string{"."}}}},
		{"magus run build -o jsonl --tee build.jsonl", []runCommand{{target: "build"}}},
		{"magus run test web/ api --broker off", []runCommand{{target: "test", projects: []string{"web", "api"}}}},
		{"magus run generate:rw . | magus run test .", []runCommand{{target: "generate", projects: []string{"."}}, {target: "test", projects: []string{"."}}}},
		{"magus run sync && magus run GoBuild --all", []runCommand{{target: "sync"}, {target: "go-build", projects: []string{"/"}}}},
		{"magus run lint -s --all", []runCommand{{target: "lint", projects: []string{"/"}}}},
		{"magus run go::go-test .", nil},
		{"magus run <target> [project...]", nil},
		{"magus run generate:rw <project>", nil},
		{"magus run test \"$dir\"", nil},
		{"magus run --stdin --shard 2", nil},
		{"magus run ls", nil},
		{"# magus run lint docs", nil},
		{"go run ./cmd/magus run go-build .", nil},
		{"magus buzz hack/lint.buzz", nil},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, runCommands(c.line), c.line)
	}
}

func TestParseDocBodyReadsShellFencesOnly(t *testing.T) {
	body := "intro\n\n```sh\nmagus run a .\n```\n\n# Top\n\n```text\nmagus run b .\n```\n\n- item\n\n  ```bash\n  magus run c docs\n  ```\n\n```\nmagus run d .\n```\n"
	heads, runs := parseDocBody([]byte(body))
	require.Len(t, heads, 1)
	assert.Equal(t, []docRun{
		{anchor: "", line: 4, cmd: runCommand{target: "a", projects: []string{"."}}},
		{anchor: "top", line: 16, cmd: runCommand{target: "c", projects: []string{"docs"}}},
	}, runs)
}

func TestAssembleDocsDocumentsTheTargetsARunNames(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	root := ws.Root()
	projects := []types.TargetGraphProject{
		{Path: ".", Nodes: []types.TargetGraphNode{{Name: "go-build"}, {Name: "ci"}}},
		{Path: "docs", Nodes: []types.TargetGraphNode{{Name: "lint"}}},
	}
	ws.Write("docs/guide.md", "---\ntitle: Guide\n---\n```sh\nmagus run go-build\n```\n\n## Checks\n\n"+
		"```sh\nmagus run lint docs\nmagus run lint:rw ./docs\nmagus run nope docs\nmagus run build api\nmagus run nope\nmagus run ci:gha --all\n```\n")

	s, _ := assembleDocs(root, nil, projects, "")
	out := mergeAll([]Shard{s}).Output()

	e, ok := findEdge(out, "doc:docs/guide.md", "target:.:go-build", types.RelationDocuments)
	require.True(t, ok, "a run before any heading documents from the page, resolved at the root project")
	assert.Equal(t, types.ConfidenceExtracted, e.Confidence)
	assert.True(t, hasEdge(out, "docsection:docs/guide.md#checks", "target:docs:lint", types.RelationDocuments), "a run under a heading documents from its section")
	assert.True(t, hasEdge(out, "docsection:docs/guide.md#checks", "target:.:ci", types.RelationDocuments), "--all resolves to every project defining the target")

	var documents int
	for _, e := range s.Edges {
		if e.Relation == types.RelationDocuments && e.Source == "docsection:docs/guide.md#checks" {
			documents++
		}
	}
	assert.Equal(t, 2, documents, "a target run twice is documented once; an unknown project and a missing target document nothing")

	d, ok := nodeByID(out, "doc:docs/guide.md")
	require.True(t, ok)
	assert.Equal(t, "docs:nope@13", d.Attrs[attrUnknownTargets], "only a named project of this workspace missing the target is a claim, at its file line")
}

// testCLI has the real tree's shapes: closed groups, open commands and a
// global flag that takes a value.
var testCLI = types.CommandTree{
	Name:  "magus",
	Flags: []types.CommandFlag{{Name: "o", TakesValue: true}},
	Children: []types.CommandTree{
		{Name: "graph", Usage: "magus graph <build|push>", Children: []types.CommandTree{{Name: "build"}, {Name: "push"}}},
		{Name: "help"},
		{Name: "job", Usage: "magus job <fork|exit>", Children: []types.CommandTree{{Name: "fork"}, {Name: "exit"}}},
		{Name: "ls"},
		{Name: "query"},
		{Name: "run"},
	},
}

type DocsRefSuite struct {
	suite.Suite
}

func TestDocsRefSuite(t *testing.T) { suite.Run(t, new(DocsRefSuite)) }

// refsIn returns what the test page is recorded as citing wrongly in the
// workspace at root.
func (s *DocsRefSuite) refsIn(root string) []unknownRef {
	d, _ := assembleDocsIn(WalkTree(root), nil, nil, "", testCLI)
	return s.decodeRefs(d)
}

// decodeRefs decodes the unknown references the test page's node in d records.
func (s *DocsRefSuite) decodeRefs(d Shard) []unknownRef {
	n, ok := nodeByID(mergeAll([]Shard{d}).Output(), "doc:docs/page.md")
	s.Require().True(ok)
	var refs []unknownRef
	for i := 0; n.Attrs[attrUnknownRef+strconv.Itoa(i)] != ""; i++ {
		var r unknownRef
		s.Require().NoError(codecjson.Unmarshal([]byte(n.Attrs[attrUnknownRef+strconv.Itoa(i)]), &r))
		refs = append(refs, r)
	}
	return refs
}

// unknownRefsIn is refsIn over a workspace of files plus the test page.
func (s *DocsRefSuite) unknownRefsIn(page string, files ...string) []unknownRef {
	ws := testkit.NewWorkspace(s.T())
	ws.Write("docs/page.md", page)
	for _, f := range files {
		ws.Write(f, "x\n")
	}
	return s.refsIn(ws.Root())
}

func (s *DocsRefSuite) TestManyUnknownReferencesSurviveTheAttrCap() {
	got := s.unknownRefsIn(strings.Repeat("MGS9998 does not exist.\n", 40))

	s.Require().Len(got, 40)
	s.Equal(40, got[39].Line)
}

func (s *DocsRefSuite) TestUnknownPathReference() {
	page := "---\ntitle: P\n---\n" +
		"`internal/run/run.go`, `internal/run/run.go:12`, `internal/run/` and `guides/mcp.md` exist.\n" +
		"`internal/run.Start` names a package symbol, and `consumer/api/main.go` is an example.\n" +
		"See `internal/old/run.go`.\n" +
		"Placeholders: `internal/<name>.go`, `internal/*.go`, `/etc/hosts`, `https://x.dev/a`, `../x`.\n" +
		"A target ref `internal/run:build` and an import `spells/go` are fine.\n"

	got := s.unknownRefsIn(page, "internal/run/run.go", "docs/guides/mcp.md", "docs/spells/go.md")

	s.Equal([]unknownRef{{Kind: refPath, Name: "internal/old/run.go", Line: 6, Nearest: "internal/run/run.go"}}, got)
}

func (s *DocsRefSuite) TestUnknownCommandReference() {
	page := "`magus ls`, `./magus -o json query x`, `magus run build`, `magus <cmd>` and `magus help`.\n" +
		"Gone: `magus qurey x`.\n\n" +
		"```sh\nmagus job forc a && magus graph build # magus nope\n```\n\n" +
		"```text\nmagus printed this\n```\n"

	got := s.unknownRefsIn(page)

	s.Equal([]unknownRef{
		{Kind: refCommand, Name: "magus qurey", Line: 2, Nearest: "magus query"},
		{Kind: refCommand, Name: "magus job forc", Line: 5, Nearest: "magus job fork"},
	}, got)
}

func (s *DocsRefSuite) TestUnknownDiagnosticCodeReference() {
	got := s.unknownRefsIn("MGS2001 exists.\nMGS9998 does not.\n")

	s.Require().Len(got, 1)
	nearest := hint.Distance("mgs9998", strings.ToLower(got[0].Nearest))
	for _, c := range types.AllDiagnosticCodes() {
		s.GreaterOrEqual(hint.Distance("mgs9998", strings.ToLower(string(c))), nearest, "no registered code is nearer than %s", got[0].Nearest)
	}
	s.Contains(types.AllDiagnosticCodes(), types.DiagnosticCode(got[0].Nearest))
	got[0].Nearest = ""
	s.Equal(unknownRef{Kind: refCode, Name: "MGS9998", Line: 2}, got[0])
}

func (s *DocsRefSuite) TestUnknownConfigKeyReference() {
	page := "`cache.write.enabled`, `concurrency`, `os.Exit`, `spells.imports`, `server.sock.token` pass.\n" +
		"`sandbox.allow.mode` and `telemetry.headers.x` pass.\n" +
		"Gone: `cache.write.enable=true` and `concurrency.extra`.\n"

	got := s.unknownRefsIn(page)

	s.Equal([]unknownRef{
		{Kind: refConfigKey, Name: "cache.write.enable", Line: 3, Nearest: "cache.write.enabled"},
		{Kind: refConfigKey, Name: "concurrency.extra", Line: 3},
	}, got)
}

func (s *DocsRefSuite) TestIgnoredPathIsNoReference() {
	repo := testkit.NewRepository(s.T(), map[string]string{".gitignore": "/internal/built\n", "internal/a.go": "x\n"})
	repo.Write("internal/built/out.go", "x\n")
	repo.Write("docs/page.md", "`internal/built` and `internal/built/out.go` are build output.\n")

	s.Empty(s.refsIn(repo.Root()))
}

func (s *DocsRefSuite) TestAPathOnlyTheDiskHoldsIsJudgedByTheWalk() {
	ws := testkit.NewWorkspace(s.T())
	ws.Write("internal/a.go", "x\n")
	ws.Write("docs/page.md", "See `internal/b.go`.\n")
	w := WalkTree(ws.Root())
	ws.Write("internal/b.go", "x\n")

	d, _ := assembleDocsIn(w, nil, nil, "", testCLI)

	s.Equal([]unknownRef{{Kind: refPath, Name: "internal/b.go", Line: 1, Nearest: "internal/a.go"}}, s.decodeRefs(d),
		"a file the walk did not see is missing, whatever the disk holds now")
}

func (s *DocsRefSuite) TestTheInputsCommandTreeJudgesCommands() {
	ws := testkit.NewWorkspace(s.T())
	ws.Write("docs/page.md", "`magus ls` and `magus qurey`.\n")

	var got Shard
	for _, sh := range AssembleShards(Inputs{Root: ws.Root(), Commands: testCLI}) {
		if sh.Name == docsShardName {
			got = sh
		}
	}

	s.Equal([]unknownRef{{Kind: refCommand, Name: "magus qurey", Line: 1, Nearest: "magus query"}}, s.decodeRefs(got))
}

func (s *DocsRefSuite) TestNoCommandTreeRecordsOneUnjudgedRef() {
	ws := testkit.NewWorkspace(s.T())
	ws.Write("docs/page.md", "`magus ls`.\n`magus qurey` and `magus ls`.\n")

	d, _ := assembleDocsIn(WalkTree(ws.Root()), nil, nil, "", types.CommandTree{})

	s.Equal([]unknownRef{{Kind: refUnjudged, Name: unjudgedCommands, Line: 1}}, s.decodeRefs(d))
}

func benchSpells() []types.Spell {
	out := make([]types.Spell, 20)
	for i := range out {
		out[i] = types.Spell{Name: fmt.Sprintf("spell%02d", i)}
	}
	out[0].Name = "go"
	return out
}

func BenchmarkAssembleDocs(b *testing.B) {
	root := writeBenchTree(b, 0, 100)
	spells := benchSpells()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = assembleDocs(root, spells, nil, "")
	}
}
