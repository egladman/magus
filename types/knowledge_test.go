package types

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A lookup that searched everything it could and found nothing is a verified absence,
// and it carries no reason and no gap list: there is nothing to act on.
func TestAnswerAbsent(t *testing.T) {
	assert.Equal(t, KnowledgeAnswer{Verdict: VerdictAbsent}, ClassifyAnswer(false, "", nil))
}

// Symbols were loaded, but a project's declared index is missing, so a definition there
// would be invisible. The gaps ride along: naming them is what makes the verdict usable.
func TestAnswerIndexMissing(t *testing.T) {
	gaps := []KnowledgeSymbolGap{{Project: NewProjectRef("libs/api", ""), State: SymbolIndexNotBuilt}}
	want := KnowledgeAnswer{
		Verdict: VerdictUnknown,
		Reason:  ReasonSymbolIndexMissing,
		Gaps:    gaps,
	}
	assert.Equal(t, want, ClassifyAnswer(false, "", gaps))
}

// No symbol shard was merged at all, so no code symbol could have matched whatever is
// on disk. This is unknown even with every declared index built.
func TestAnswerSymbolsNotLoaded(t *testing.T) {
	want := KnowledgeAnswer{Verdict: VerdictUnknown, Reason: ReasonSymbolsNotLoaded}
	assert.Equal(t, want, ClassifyAnswer(false, ReasonSymbolsNotLoaded, nil))
}

// Both causes at once. A stated reason wins because it is the more specific fact and the
// more actionable fix: building the missing index would leave the result just as
// unsearchable by this lookup, so reporting the index first sends the caller somewhere
// useless.
func TestAnswerStatedReasonWinsOverMissingIndex(t *testing.T) {
	gaps := []KnowledgeSymbolGap{{Project: NewProjectRef("libs/api", ""), State: SymbolIndexNotBuilt}}
	got := ClassifyAnswer(false, ReasonSymbolsNotLoaded, gaps)
	// The gaps still ride along; only the reason changes.
	assert.Equal(t, KnowledgeAnswer{Verdict: VerdictUnknown, Reason: ReasonSymbolsNotLoaded, Gaps: gaps}, got)
}

// The wire keys are a contract with agents and external consumers, so pin them. Verdict
// must survive even on the absent path, where reason and uncovered drop out.
func TestKnowledgeAnswerJSONKeys(t *testing.T) {
	b, err := json.Marshal(ClassifyAnswer(false, "", nil))
	require.NoError(t, err)
	assert.JSONEq(t, `{"verdict":"absent"}`, string(b))

	b, err = json.Marshal(ClassifyAnswer(false, "", []KnowledgeSymbolGap{
		{Project: NewProjectRef("libs/api", ""), State: SymbolIndexNotBuilt, Detail: "unreadable"},
	}))
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"verdict": "unknown",
		"reason": "symbol-index-missing",
		"gaps": [{
			"project": {"path": "libs/api", "name": "libs/api"},
			"state": "not-indexed",
			"detail": "unreadable"
		}]
	}`, string(b))
}

// The cause rides refs' structured outputs (-o json, --occurrences, --definition) under
// the answer, so a script reads the same why and fix the text output prints.
func TestKnowledgeAnswerIndexCauseJSON(t *testing.T) {
	ans := ClassifyAnswer(true, "", []KnowledgeSymbolGap{{Project: NewProjectRef("libs/api", ""), State: SymbolIndexNotBuilt}})
	require.True(t, ans.IndexBehind())
	ans.IndexCause = &KnowledgeIndexCause{
		Why:  "no server is running, so the refresh hook's `magus job run sync-graph` does nothing",
		Hint: "`magus server start` keeps it current from now on",
	}
	out := KnowledgeOccurrencesOutput{Symbol: "symbol:x", Answer: ans}
	b, err := json.Marshal(out)
	require.NoError(t, err)
	var got struct {
		Answer struct {
			IndexCause map[string]string `json:"index_cause"`
		} `json:"answer"`
	}
	require.NoError(t, json.Unmarshal(b, &got))
	assert.Equal(t, map[string]string{"why": ans.IndexCause.Why, "hint": ans.IndexCause.Hint}, got.Answer.IndexCause)

	b, err = json.Marshal(KnowledgeAnswer{Verdict: VerdictFound})
	require.NoError(t, err)
	assert.JSONEq(t, `{"verdict":"found"}`, string(b), "no cause, no key")
	assert.False(t, KnowledgeAnswer{Verdict: VerdictFound}.IndexBehind())
	assert.True(t, KnowledgeAnswer{StaleIndexes: []string{"libs/api"}}.IndexBehind())
}

// A project with two indexes names each project once and each stale index apart, so a
// structured reader can tell the Buzz index is behind while the Go one is current.
func TestKnowledgeAnswerStaleIndexDetailsJSON(t *testing.T) {
	stale := []KnowledgeStaleIndex{{Project: ".", Language: "buzz", Op: "scip-buzz"}, {Project: "libs/api"}}
	ans := KnowledgeAnswer{Verdict: VerdictFound, StaleIndexes: StaleIndexProjects(stale), StaleIndexDetails: stale}
	b, err := json.Marshal(ans)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"verdict": "found",
		"stale_indexes": [".", "libs/api"],
		"stale_index_details": [{"project": ".", "language": "buzz", "op": "scip-buzz"}, {"project": "libs/api"}]
	}`, string(b))
	assert.Equal(t, ". (buzz index), libs/api", ans.DescribeStale())
	assert.Equal(t, []string{"."}, StaleIndexProjects([]KnowledgeStaleIndex{{Project: ".", Language: "go"}, {Project: ".", Language: "buzz"}}))
}

// TestNodeKindPaletteDrift locks the browser's node-kind palette to the kinds declared here.
//
// The Graph Explorer colors every node by kind, and a kind with no entry falls through to a flat
// #888. That failure is SILENT and it compounds: the legend is built from the kinds present in
// the graph that happens to be loaded, so a kind the demo does not emit is invisible until a
// workspace that does emit it shows up. The palette drifted to 14 entries against 17 emitted
// kinds that way, and dir/package/tool/note drew as one anonymous grey mass a quarter of the
// graph wide: nothing was red, and the graph just looked washed out.
//
// Both console files are checked because they fail differently: tokens.css missing an entry
// means no color exists, graph.css missing the alias means main.ts reads an undefined property
// and gets the fallback anyway. The KINDS array is checked because it fixes legend order.
func TestNodeKindPaletteDrift(t *testing.T) {
	// Every kind the graph builder can emit. Add a Kind* constant above, add it here, and the
	// three console sites below will tell you they are missing it.
	kinds := []string{
		KindProject, KindTarget, KindSpell, KindOp, KindTool, KindCharm, KindModule,
		KindMethod, KindDiagnostic, KindDoc, KindDocSection, KindFile, KindDir, KindFunction, KindImport,
		KindRationale, KindOwner, KindSymbol, KindAuthor, KindNote, KindPackage, KindLink, KindMarker, KindDiagram,
	}

	// go test's cwd is this package dir, regardless of -trimpath.
	repoRoot, err := filepath.Abs("..")
	require.NoError(t, err)

	read := func(parts ...string) string {
		p := filepath.Join(append([]string{repoRoot}, parts...)...)
		data, err := os.ReadFile(p)
		require.NoError(t, err, "could not read %s", p)
		return string(data)
	}

	tokens := read("console", "src", "styles", "base", "tokens.css")
	graphCSS := read("console", "src", "apps", "graph", "graph.css")
	mainTS := read("console", "src", "apps", "graph", "main.ts")
	shapesTS := read("console", "src", "apps", "graph", "shapes.ts")

	// KINDS is a plain array literal; slice it out so a kind named in a comment elsewhere in
	// the file cannot satisfy the check.
	start := strings.Index(mainTS, "const KINDS = [")
	require.GreaterOrEqual(t, start, 0, "main.ts no longer declares a KINDS array")
	end := strings.Index(mainTS[start:], "];")
	require.Greater(t, end, 0, "main.ts KINDS array is not terminated")
	kindsArray := mainTS[start : start+end]

	for _, k := range kinds {
		t.Run(k, func(t *testing.T) {
			require.Contains(t, tokens, fmt.Sprintf("--console-node-%s:", k),
				"tokens.css has no --console-node-%s; the kind would paint as the #888 fallback", k)
			require.Contains(t, graphCSS, fmt.Sprintf("--gk-%s: var(--console-node-%s)", k, k),
				"graph.css does not alias --gk-%s; main.ts reads the alias, not the token", k)
			require.Contains(t, kindsArray, fmt.Sprintf(`"%s"`, k),
				"main.ts KINDS omits %q; the legend would not list it", k)
			// Shape is the second channel color cannot carry (SC 1.4.1). A kind missing here
			// falls back to a circle, which silently files it with the Code family.
			require.Contains(t, shapesTS, fmt.Sprintf("  %s: \"", k),
				"shapes.ts SHAPE_BY_KIND omits %s; it would draw as an unexplained circle", k)
		})
	}

	// The dark override is a separate block that has gone stale on its own before, so every
	// kind must appear TWICE in tokens.css: once light, once under .pf-v6-theme-dark.
	for _, k := range kinds {
		require.Equal(t, 2, strings.Count(tokens, fmt.Sprintf("--console-node-%s:", k)),
			"tokens.css must define --console-node-%s in both the light and dark blocks", k)
	}

	t.Run("contrast", func(t *testing.T) { requireNodeContrast(t, tokens, kinds) })
}

// requireNodeContrast measures every node color against the canvas it is painted on, which is the
// check the structural ones above cannot make: "the token is defined" was true of a palette where
// 18 of 20 kinds sat below 3:1 on white and owner was 1.72:1 on the dark ground.
//
// The floor is WCAG 2.1 SC 1.4.11, 3:1 for a graphical object you must see to understand the
// content, which a node whose color IS its kind plainly is.
func requireNodeContrast(t *testing.T, tokens string, kinds []string) {
	t.Helper()

	const darkSelector = ":root.pf-v6-theme-dark {"
	split := strings.Index(tokens, darkSelector)
	require.Greater(t, split, 0, "tokens.css no longer has a %s block to read the dark palette from", darkSelector)

	for _, theme := range []struct {
		name   string
		css    string
		ground string
	}{
		{"light", tokens[:split], "#ffffff"},
		{"dark", tokens[split:], "#292929"},
	} {
		for _, k := range kinds {
			t.Run(fmt.Sprintf("%s/%s", theme.name, k), func(t *testing.T) {
				hex, ok := nodeTokenValue(theme.css, k)
				require.True(t, ok,
					"no literal hex for --console-node-%s in the %s block; the palette is written as hex "+
						"so this gate can measure it", k, theme.name)
				ratio := contrastRatio(hex, theme.ground)
				require.GreaterOrEqualf(t, ratio, 3.0,
					"--console-node-%s is %s on the %s canvas (%s): %.2f:1, below the 3:1 floor of WCAG "+
						"SC 1.4.11. Re-derive it at a lightness that clears the ground.",
					k, hex, theme.name, theme.ground, ratio)
			})
		}
	}
}

// nodeTokenValue pulls the hex literal off `--console-node-<kind>: #rrggbb;`.
func nodeTokenValue(css, kind string) (string, bool) {
	i := strings.Index(css, fmt.Sprintf("--console-node-%s:", kind))
	if i < 0 {
		return "", false
	}
	rest := css[i:]
	h := strings.Index(rest, "#")
	if h < 0 || h > 40 { // the value is on the same line; a distant # is the next rule's
		return "", false
	}
	if len(rest) < h+7 {
		return "", false
	}
	return rest[h : h+7], true
}

// contrastRatio is the WCAG 2.1 ratio between two sRGB hex colors.
func contrastRatio(a, b string) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func relativeLuminance(hex string) float64 {
	ch := func(off int) float64 {
		var v int
		_, err := fmt.Sscanf(hex[off:off+2], "%02x", &v)
		if err != nil {
			return 0
		}
		c := float64(v) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(1) + 0.7152*ch(3) + 0.0722*ch(5)
}

func TestCountLines(t *testing.T) {
	for in, want := range map[string]int{
		"":           0,
		"\n":         1,
		"a":          1,
		"a\n":        1,
		"a\nb":       2,
		"a\nb\n":     2,
		"a\n\nb\n\n": 4,
	} {
		assert.Equalf(t, want, CountLines([]byte(in)), "%q", in)
	}
}

func TestBodyDigest(t *testing.T) {
	lines := SplitSourceLines([]byte("package a\n\nfunc F() {\n\treturn\n}\n"))

	whole, ok := BodyDigest(lines, 3, 5)
	require.True(t, ok)
	again, _ := BodyDigest(SplitSourceLines([]byte("// moved\npackage a\n\nfunc F() {\n\treturn\n}\n")), 4, 6)
	assert.Equal(t, whole, again, "the digest covers the lines, not their position")
	decl, ok := BodyDigest(lines, 3, 3)
	require.True(t, ok)
	assert.NotEqual(t, whole, decl)

	for _, r := range [][2]int{{0, 1}, {3, 2}, {3, 8}} {
		_, ok := BodyDigest(lines, r[0], r[1])
		assert.Falsef(t, ok, "range %v does not fit the file", r)
	}
}

func TestBodyShape(t *testing.T) {
	shape := func(src string) (string, int) {
		t.Helper()
		lines := SplitSourceLines([]byte(src))
		digest, tokens, ok := BodyShape(lines, 1, len(lines), "go")
		require.True(t, ok, src)
		return digest, tokens
	}

	sum, sumTokens := shape("func Sum(xs []int) int {\n\t// running total\n\tt := 0\n\tfor _, x := range xs {\n\t\tt += x\n\t}\n\treturn t + 1\n}\n")
	add, addTokens := shape("func Add(vals []int) int {\n\tacc := 10\n\tfor _, v := range vals {\n\t\tacc += v\n\t}\n\treturn acc + 0x2a // done\n}\n")
	assert.Equal(t, sum, add, "names, literal values and comments differ; the shape does not")
	assert.Equal(t, sumTokens, addTokens)

	for name, src := range map[string]string{
		"another operator":     "func Sub(xs []int) int {\n\tt := 0\n\tfor _, x := range xs {\n\t\tt -= x\n\t}\n\treturn t + 1\n}\n",
		"another statement":    "func Sum(xs []int) int {\n\tt := 0\n\tfor _, x := range xs {\n\t\tt += x\n\t}\n\tt++\n\treturn t + 1\n}\n",
		"another literal kind": "func Sum(xs []int) int {\n\tt := 0\n\tfor _, x := range xs {\n\t\tt += x\n\t}\n\treturn t + \"1\"\n}\n",
		"another binding":      "func Sum(xs []int) int {\n\tt := 0\n\tfor _, x := range xs {\n\t\tt += t\n\t}\n\treturn t + 1\n}\n",
	} {
		other, _ := shape(src)
		assert.NotEqualf(t, sum, other, "%s is a different structure", name)
	}

	_, tokens := shape("func F() {}")
	assert.Equal(t, 7, tokens, "func F ( ) { } and the semicolon the line end inserts")

	lines := SplitSourceLines([]byte("package a\n\nfunc F() {}\n"))
	for _, r := range [][2]int{{0, 1}, {3, 2}, {3, 8}} {
		_, _, ok := BodyShape(lines, r[0], r[1], "go")
		assert.Falsef(t, ok, "range %v does not fit the file", r)
	}
	for _, language := range []string{"python", "", "Go"} {
		digest, tokens, ok := BodyShape(lines, 3, 3, language)
		assert.Equalf(t, []any{"", 0, false}, []any{digest, tokens, ok}, "%q has no lexer here", language)
	}
}

func TestBranchIdents(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{
			name: "a bare switch and a negated if",
			src:  "func Run(mode string, strict bool) error {\n\tswitch mode {\n\tcase \"a\":\n\t}\n\tif !strict {\n\t\treturn nil\n\t}\n\treturn check(mode)\n}",
			want: []string{"mode", "strict"},
		},
		{
			name: "an else-if chain inside a loop",
			src:  "func F(xs []int, quiet, loud bool) {\n\tfor range xs {\n\t\tif quiet {\n\t\t} else if loud {\n\t\t}\n\t}\n\tdone()\n}",
			want: []string{"loud", "quiet"},
		},
		{
			name: "a selector subject and an operator are not bare",
			src:  "func (h *H) Handle(r Record) {\n\tswitch r.Level {\n\t}\n\tif err != nil {\n\t}\n\th.n++\n}",
		},
		{
			name: "a switch with a statement after it",
			src:  "func remedy(kind string) string {\n\tswitch kind {\n\tcase \"a\":\n\t\treturn \"x\"\n\t}\n\treturn \"\"\n}",
			want: []string{"kind"},
		},
		{
			name: "a body that is one switch",
			src:  "func remedy(kind string) string {\n\tswitch kind {\n\tcase \"a\":\n\t\treturn \"x\"\n\tdefault:\n\t\treturn \"\"\n\t}\n}",
		},
		{
			name: "a body that is one if chain",
			src:  "func pick(a bool) int {\n\tif a {\n\t\treturn 1\n\t} else {\n\t\treturn 2\n\t}\n}",
		},
		{
			name: "a signature holding braces",
			src:  "func G(opts struct{ on bool }, on bool) {\n\tif on {\n\t}\n\tuse(opts)\n}",
			want: []string{"on"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := SplitSourceLines([]byte(tc.src))
			assert.Equal(t, tc.want, BranchIdents(lines, 1, len(lines), "go"))
		})
	}

	lines := SplitSourceLines([]byte("func F(on bool) {\n\tif on {\n\t}\n\tg()\n}"))
	assert.Nil(t, BranchIdents(lines, 1, 9, "go"), "the range does not fit")
	assert.Nil(t, BranchIdents(lines, 1, len(lines), "python"), "no lexer")
}

func TestImportAlias(t *testing.T) {
	lines := SplitSourceLines([]byte("package a\n\nimport (\n" +
		"\tqtypes \"example.com/m/internal/queue/types\"\n" +
		"\t\"example.com/m/types\"\n" +
		"\t_ \"embed\"\n" +
		"\t. \"example.com/m/dsl\"\n" +
		"\tprocrun \"example.com/m/internal/proc/run\" // run shadows it\n" +
		")\n" +
		"import buzz `example.com/m/libs/gopherbuzz`\n" +
		"import \"fmt\"\n" +
		"var x = qtypes.New(\"p\")\n"))
	for _, tc := range []struct {
		line int
		want string
	}{
		{line: 4, want: "qtypes"},
		{line: 5},
		{line: 6},
		{line: 7},
		{line: 8, want: "procrun"},
		{line: 10, want: "buzz"},
		{line: 11},
		{line: 12},
		{line: 0},
		{line: 99},
	} {
		assert.Equal(t, tc.want, ImportAlias(lines, tc.line, "go"), "line %d", tc.line)
	}
	assert.Empty(t, ImportAlias(lines, 4, "typescript"), "only Go is read")
}

func TestMarkerFamilyIsClosed(t *testing.T) {
	assert.Equal(t, []string{"diagram", "calls", "skills", "observed", "harness"}, MarkerFamily("").Values())
	assert.True(t, MarkerCalls.Valid())
	assert.False(t, MarkerFamily("bogus").Valid())
	assert.Equal(t, []string{"point", "block"}, MarkerVerb("").Values())
	assert.False(t, MarkerVerb("begin").Valid(), "begin/end fold into block; neither is a node verb")
	assert.Equal(t, []string{"id", "path", "fuzzy"}, KnowledgeResolution("").Values())
}

// The shapes later producers emit must be declared before they emit them, or
// Graph.UndeclaredEdges reports every one.
func TestKnowledgeRelationShapesForMarkersAndPackages(t *testing.T) {
	for _, tc := range []struct {
		rel            RelationID
		source, target string
	}{
		{RelationContains, KindFile, KindMarker},
		{RelationReferences, KindMarker, KindDir},
		{RelationReferences, KindMarker, KindDoc},
		{RelationReferences, KindMarker, KindDocSection},
		{RelationCalls, KindDir, KindDir},
		{RelationImports, KindDir, KindDir},
		{RelationOwns, KindOwner, KindDir},
		{RelationDocuments, KindDoc, KindTarget},
		{RelationDocuments, KindDocSection, KindTarget},
		{RelationDocuments, KindDocSection, KindFile},
		{RelationDocuments, KindDocSection, KindDir},
		{RelationDocuments, KindDocSection, KindSymbol},
		{RelationDocuments, KindDoc, KindSymbol},
		{RelationAnnotates, KindNote, KindMarker},
	} {
		assert.Truef(t, KnowledgeRelationAllows(tc.rel, tc.source, tc.target),
			"%s %s->%s is undeclared", tc.rel, tc.source, tc.target)
	}
	assert.False(t, KnowledgeRelationAllows(RelationReferences, KindMarker, KindTarget))
	assert.False(t, KnowledgeRelationAllows(RelationCalls, KindDir, KindSymbol))
	assert.False(t, KnowledgeRelationAllows(RelationDocuments, KindDocSection, KindSpell))
}

func TestKnowledgeRelationCoChanges(t *testing.T) {
	def, ok := KnowledgeRelation(RelationCoChanges)
	require.True(t, ok, "co_changes is declared")
	assert.True(t, def.Symmetric)
	assert.Equal(t, "changes with", def.Label(true))
	assert.Equal(t, "changes with", def.Label(false))
	assert.True(t, KnowledgeRelationAllows(RelationCoChanges, KindFile, KindFile))
	assert.False(t, KnowledgeRelationAllows(RelationCoChanges, KindFile, KindDir))
	assert.False(t, KnowledgeRelationAllows(RelationCoChanges, KindAuthor, KindFile))
}

func TestKnowledgeRelationImplements(t *testing.T) {
	var def *KnowledgeRelationDefinition
	for _, d := range KnowledgeRelationDefinitions() {
		if d.ID == RelationImplements {
			def = &d
		}
	}
	require.NotNil(t, def, "implements is declared in the vocabulary")
	got := *def
	assert.NotEmpty(t, got.Description)
	got.Description = ""
	got.Shapes = nil // the allowed endpoint pairs are pinned through KnowledgeRelationAllows below
	assert.Equal(t, KnowledgeRelationDefinition{
		ID:           RelationImplements,
		ForwardLabel: "implements",
		ReverseLabel: "implemented by",
	}, got)

	assert.True(t, KnowledgeRelationAllows(RelationImplements, KindSymbol, KindSymbol))
	assert.False(t, KnowledgeRelationAllows(RelationImplements, KindFile, KindSymbol))
	assert.False(t, KnowledgeRelationAllows(RelationImplements, KindFunction, KindFunction))
}

// Edge attrs are additive: an edge without any marshals exactly as it did before them.
func TestKnowledgeEdgeAttrsJSONKeys(t *testing.T) {
	e := KnowledgeEdge{Source: "dir:a", Target: "dir:b", Relation: RelationCalls, Confidence: ConfidenceDeclared, Score: 1}
	b, err := json.Marshal(e)
	require.NoError(t, err)
	assert.JSONEq(t, `{"source":"dir:a","target":"dir:b","relation":"calls","confidence":"declared","score":1}`, string(b))

	e.Attrs = map[string]string{AttrTransport: "http"}
	b, err = json.Marshal(e)
	require.NoError(t, err)
	assert.JSONEq(t, `{"source":"dir:a","target":"dir:b","relation":"calls","confidence":"declared","score":1,"attrs":{"transport":"http"}}`, string(b))
}

// Dir is what diagrams build boxes and edges from, so its wire keys are pinned, and an
// empty list stays a list: absence is ImportsIndexed's to say.
func TestKnowledgeDirJSONKeys(t *testing.T) {
	d := Dir{
		Path: "internal/handler", ID: "dir:internal/handler", Layer: "handler", Language: "go",
		Imports: []string{"types"}, ImportedBy: []string{}, ImportsIndexed: true,
		Calls:    []DirCall{{Dir: "internal/httpx", Transport: "http", Marker: "marker:internal/handler/a.go:3", Source: "internal/handler/a.go:3"}},
		CalledBy: []DirCall{}, Children: []string{"internal/handler/mcp"}, Files: 4,
		Placement: DirPlacement{Audience: []string{"cmd/app"}, Owner: "cmd/app"},
	}
	b, err := json.Marshal(d)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"path": "internal/handler", "id": "dir:internal/handler", "layer": "handler", "language": "go",
		"imports": ["types"], "imported_by": [], "imports_indexed": true,
		"calls": [{"dir": "internal/httpx", "transport": "http", "marker": "marker:internal/handler/a.go:3", "source": "internal/handler/a.go:3"}],
		"called_by": [], "children": ["internal/handler/mcp"], "files": 4,
		"placement": {"audience": ["cmd/app"], "owner": "cmd/app", "reach": "", "reach_declared": false}
	}`, string(b))
}

func TestKnowledgeNeighborhoodJSONKeys(t *testing.T) {
	out := KnowledgeNeighborhoodOutput{
		Definition: KnowledgeNeighborhoodDefinition, APIVersion: KnowledgeAPIVersion,
		Focus: "dir:internal", Resolution: ResolvedPath,
		Options: KnowledgeNeighborhoodOptions{Depth: 2, Relations: []RelationID{RelationImports}, Collapse: []string{"internal/graph"}},
		Nodes:   []KnowledgeNode{}, Links: []KnowledgeEdge{},
		Folds:  []KnowledgeFold{{Prefix: "internal/graph", Node: "dir:internal/graph", Folded: 3}},
		Answer: ClassifyAnswer(true, "", nil),
	}
	b, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{
		"definition": %q, "api_version": %q, "focus": "dir:internal", "resolution": "path",
		"options": {"depth": 2, "relations": ["imports"], "collapse": ["internal/graph"]},
		"nodes": [], "links": [],
		"folds": [{"prefix": "internal/graph", "node": "dir:internal/graph", "folded": 3}],
		"answer": {"verdict": "found"}
	}`, KnowledgeNeighborhoodDefinition, KnowledgeAPIVersion), string(b))
}

func TestGeneratedSource(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		src  string
		want bool
	}{
		"the first line":           {"// Code generated by protoc-gen-go. DO NOT EDIT.\npackage x\n", true},
		"after a build constraint": {"//go:build linux\r\n\r\n// Code generated by stringer; DO NOT EDIT.\r\npackage x\n", true},
		"after the package clause": {"package x\n\n// Code generated by hand. DO NOT EDIT.\n", false},
		"without the full stop":    {"// Code generated by x. DO NOT EDIT\npackage x\n", false},
		"a mention in prose":       {"// This file is not Code generated by x. DO NOT EDIT.\npackage x\n", false},
		"an empty file":            {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, GeneratedSource(SplitSourceLines([]byte(tc.src))))
		})
	}
}
