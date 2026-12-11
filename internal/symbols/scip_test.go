package symbols

import (
	"fmt"
	"strings"
	"testing"

	"github.com/scip-code/scip/bindings/go/scip"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"

	"github.com/egladman/magus/types"
)

// monikerV1/V2 are the same symbol (example.com/foo Bar type) at two package
// versions; ParseIndex must collapse them to one ID (version stripped).
const (
	monikerV1 = "scip-go gomod example.com/foo v1 Bar#"
	monikerV2 = "scip-go gomod example.com/foo v2 Bar#"
)

func marshalIndex(tb testing.TB, idx *scip.Index) []byte {
	tb.Helper()
	b, err := proto.Marshal(idx)
	require.NoError(tb, err)
	return b
}

func TestParseIndexDefsRefsAndDedup(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{
		{
			RelativePath: "pkg/foo/foo.go",
			Language:     "go",
			Symbols:      []*scip.SymbolInformation{{Symbol: monikerV1, DisplayName: "Bar", Kind: scip.SymbolInformation_Type}},
			Occurrences: []*scip.Occurrence{
				{Symbol: monikerV1, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{10, 5, 8}},
				{Symbol: "local 3", Range: []int32{0, 0, 1}}, // local -> skipped
			},
		},
		{
			RelativePath: "pkg/baz/baz.go",
			Language:     "go",
			Occurrences: []*scip.Occurrence{
				{Symbol: monikerV1, Range: []int32{4, 0, 3}}, // ref, line 5
				{Symbol: monikerV2, Range: []int32{7, 0, 3}}, // same symbol, other version -> merges; line 8
			},
		},
	}}

	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	require.Len(t, syms, 1, "v1 and v2 collapse to one symbol")

	// Key keeps the manager and strips the version; Label is the display name from
	// SymbolInformation; Source is the 1-based definition line. Both refs are in one
	// file, so one per-file entry carries the occurrence count.
	assert.Equal(t, types.KnowledgeSymbol{
		Key:        "gomod example.com/foo Bar#",
		Moniker:    monikerV1,
		Label:      "Bar",
		Language:   "go",
		SymbolKind: scip.SymbolInformation_Type.String(),
		Source:     "pkg/foo/foo.go:11",
		Defs:       []string{"pkg/foo/foo.go"},
		Refs:       []types.KnowledgeSymbolRef{{Path: "pkg/baz/baz.go", Count: 2, Lines: []int{5, 8}}},
	}, syms[0])
}

func TestParseIndexSignature(t *testing.T) {
	const (
		goSym = "scip-go gomod example.com/foo v1 Open()."
		tsSym = "scip-typescript npm web 1.0.0 src/`a.ts`/open()."
		prose = "scip-go gomod example.com/foo v1 Bare#"
		open  = "scip-go gomod example.com/foo v1 Unclosed#"
	)
	def := func(sym string, line int32) *scip.Occurrence {
		return &scip.Occurrence{Symbol: sym, SymbolRoles: int32(scip.SymbolRole_Definition), TypedRange: scip.NewRangeUnchecked([]int32{line, 0, 1}).AsTypedRange()}
	}
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "a.go",
		Symbols: []*scip.SymbolInformation{
			{Symbol: goSym, DisplayName: "Open", SignatureDocumentation: &scip.Signature{Text: "func Open(root string) error\n"}},
			{Symbol: tsSym, DisplayName: "open", Documentation: []string{"```ts\nfunction open(root: string): void\n```", "Opens it."}},
			{Symbol: prose, DisplayName: "Bare", Documentation: []string{"Bare has prose and no rendered declaration."}},
			{Symbol: open, DisplayName: "Unclosed", Documentation: []string{"```ts\nclass Unclosed"}},
		},
		Occurrences: []*scip.Occurrence{def(goSym, 1), def(tsSym, 2), def(prose, 3), def(open, 4)},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	got := map[string]string{}
	for _, s := range syms {
		got[s.Label] = s.Signature
	}
	assert.Equal(t, map[string]string{
		"Open":     "func Open(root string) error",
		"open":     "function open(root: string): void",
		"Bare":     "",
		"Unclosed": "",
	}, got)
}

// The Documentation shapes are the ones each pinned indexer emits: scip-go 0.2.7 and scip-buzz
// record the doc alone in one entry, scip-typescript 0.4.0 prepends the declaration as a fenced
// block.
func TestParseIndexDoc(t *testing.T) {
	tests := []struct {
		name string
		docs []string
		want string
	}{
		{name: "go", docs: []string{"Open reads root.\n\nIt never writes."}, want: "Open reads root.\n\nIt never writes."},
		{name: "typescript", docs: []string{"```ts\nfunction open(root: string): void\n```", "Opens root."}, want: "Opens root."},
		{name: "typescript signature only", docs: []string{"```ts\nvar root: HTMLElement\n```"}, want: ""},
		{name: "buzz", docs: []string{"open reads root.\n"}, want: "open reads root."},
		{name: "fence inside prose stays", docs: []string{"```ts\ntype Rule\n```", "Rule is a check.\n\n```proto\nmessage Foo {}\n```"}, want: "Rule is a check.\n\n```proto\nmessage Foo {}\n```"},
		{name: "unclosed fence stays", docs: []string{"```ts\nclass Unclosed"}, want: "```ts\nclass Unclosed"},
		{name: "entries join by a blank line", docs: []string{"First.", " ", "Second."}, want: "First.\n\nSecond."},
		{name: "none", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const sym = "scip-go gomod example.com/foo v1 Open()."
			idx := &scip.Index{Documents: []*scip.Document{{
				RelativePath: "a.go",
				Symbols:      []*scip.SymbolInformation{{Symbol: sym, DisplayName: "Open", Documentation: tt.docs}},
				Occurrences:  []*scip.Occurrence{{Symbol: sym, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 1}}},
			}}}
			syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
			require.NoError(t, err)
			require.Len(t, syms, 1)
			assert.Equal(t, tt.want, syms[0].Doc)
		})
	}
}

const twinSymbol = "scip-go gomod example.com/foo v1 run()."

// platformTwins parses run defined per OS, each document holding its own
// SymbolInformation and body, and a caller in main.go. The windows document comes last,
// as a per-GOOS merge appends it, so a last-wins read would pair its doc with the unix
// Source.
func (s *symbolsSuite) platformTwins() []types.KnowledgeSymbol {
	doc := func(path string, line int32, text, signature string) *scip.Document {
		return &scip.Document{
			RelativePath: path,
			Symbols: []*scip.SymbolInformation{{
				Symbol: twinSymbol, DisplayName: "run", Documentation: []string{text},
				SignatureDocumentation: &scip.Signature{Text: signature},
			}},
			Occurrences: []*scip.Occurrence{{
				Symbol: twinSymbol, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{line, 5, 8},
				EnclosingRange: []int32{line, 0, line + 6, 1},
			}},
		}
	}
	idx := &scip.Index{Documents: []*scip.Document{
		{RelativePath: "main.go", Occurrences: []*scip.Occurrence{{Symbol: twinSymbol, Range: []int32{3, 1, 4}}}},
		doc("run_unix.go", 24, "run replaces the process.", "func run(argv []string) error"),
		doc("run_windows.go", 9, "run starts a child and waits.", "func run(args []string) error"),
	}}
	syms, err := ParseIndex(s.T().Context(), marshalIndex(s.T(), idx), "", "")
	s.Require().NoError(err)
	s.Require().Len(syms, 2, "one symbol per defining file")
	return syms
}

func (s *symbolsSuite) TestAPlatformTwinKeepsTheKeyInTheFirstFile() {
	syms := s.platformTwins()
	want := syms[1]
	want.Key, want.Source, want.DefEndLine = "gomod example.com/foo run().", "run_unix.go:25", 31
	want.Doc, want.Signature = "run replaces the process.", "func run(argv []string) error"
	want.Defs = []string{"run_unix.go"}
	s.Equal(want, syms[0], "the first twin is the second but for its own file's definition")
}

func (s *symbolsSuite) TestAPlatformTwinInAnotherFileIsItsOwnSymbol() {
	syms := s.platformTwins()
	want := syms[0]
	want.Key, want.Source, want.DefEndLine = "gomod example.com/foo@run_windows.go run().", "run_windows.go:10", 16
	want.Doc, want.Signature = "run starts a child and waits.", "func run(args []string) error"
	want.Defs = []string{"run_windows.go"}
	s.Equal(want, syms[1], "the twin's own body, measured apart from the first")
}

func (s *symbolsSuite) TestPlatformTwinsShareTheirReferences() {
	syms := s.platformTwins()
	s.Equal([]types.KnowledgeSymbolRef{{Path: "main.go", Count: 1, Lines: []int{4}}}, syms[0].Refs)
	s.Equal(syms[0].Refs, syms[1].Refs)
}

func (s *symbolsSuite) TestTwinBaseStripsATwinsFile() {
	s.Equal("gomod example.com/foo run().", TwinBase("gomod example.com/foo@run_windows.go run()."))
	s.Equal("gomod example.com/foo `example.com/foo/mem`/Total#", TwinBase("gomod example.com/foo@mem/total_linux.go `example.com/foo/mem`/Total#"))
}

func (s *symbolsSuite) TestTwinBaseLeavesAKeyAlone() {
	s.Equal("gomod example.com/foo run().", TwinBase("gomod example.com/foo run()."))
	s.Equal("npm @scope/pkg `x`/Y#", TwinBase("npm @scope/pkg `x`/Y#"), "a scoped npm name opens with @")
	s.Equal("noSpace.", TwinBase("noSpace."))
}

func (s *symbolsSuite) TestATwinsKeyReadsBackToItsBase() {
	syms := s.platformTwins()
	s.Equal(syms[0].Key, TwinBase(syms[1].Key))
}

func (s *symbolsSuite) TestAPackageDefinedInEveryFileStaysOneSymbol() {
	const pkg = "scip-go gomod example.com/foo v1 `example.com/foo`/"
	doc := func(path string) *scip.Document {
		return &scip.Document{RelativePath: path, Occurrences: []*scip.Occurrence{
			{Symbol: pkg, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 8, 11}},
		}}
	}
	idx := &scip.Index{Documents: []*scip.Document{doc("a.go"), doc("b.go")}}
	syms, err := ParseIndex(s.T().Context(), marshalIndex(s.T(), idx), "", "")
	s.Require().NoError(err)
	s.Require().Len(syms, 1)
	s.Equal([]string{"a.go", "b.go"}, syms[0].Defs)
	s.Len(syms[0].Definitions, 2)
}

// TestParseIndexSymbolDefinedOnceListsNoDefinitions pins that Definitions stays empty for
// the common case, so a single-file symbol costs the graph nothing new.
func TestParseIndexSymbolDefinedOnceListsNoDefinitions(t *testing.T) {
	const sym = "scip-go gomod example.com/foo v1 Open()."
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "a.go",
		Symbols:      []*scip.SymbolInformation{{Symbol: sym, DisplayName: "Open", Documentation: []string{"Open reads."}}},
		Occurrences:  []*scip.Occurrence{{Symbol: sym, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 1}}},
	}}}

	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")

	require.NoError(t, err)
	require.Len(t, syms, 1)
	assert.Empty(t, syms[0].Definitions)
}

// TestParseIndexTypedRange guards the fix for modern indexers: they set the typed
// range oneof and NOT the deprecated packed `range` field, so reading `range` alone
// would report line 0 everywhere. SourceRange must resolve the typed form.
func TestParseIndexTypedRange(t *testing.T) {
	defRange := scip.Range{Start: scip.Position{Line: 10, Character: 5}, End: scip.Position{Line: 10, Character: 8}}
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "pkg/foo/foo.go",
		Occurrences: []*scip.Occurrence{
			{Symbol: monikerV1, SymbolRoles: int32(scip.SymbolRole_Definition), TypedRange: defRange.AsTypedRange()},
		},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	require.Len(t, syms, 1)
	assert.Equal(t, "pkg/foo/foo.go:11", syms[0].Source, "typed range resolved to the 1-based line, not 0")
}

func TestParseIndexSkipsLocalAndUnparsable(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "a.go",
		Occurrences: []*scip.Occurrence{
			{Symbol: "local 1", Range: []int32{0, 0, 1}},
			{Symbol: "", Range: []int32{1, 0, 1}},
			{Symbol: "not a valid moniker", Range: []int32{2, 0, 1}},
		},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	assert.Empty(t, syms, "local, empty, and unparsable monikers all skipped")
}

func TestParseIndexRefLineCap(t *testing.T) {
	occs := make([]*scip.Occurrence, 0, MaxRefLines+5)
	for i := 0; i < MaxRefLines+5; i++ {
		occs = append(occs, &scip.Occurrence{Symbol: monikerV1, TypedRange: scip.NewRangeUnchecked([]int32{int32(i), 0, 1}).AsTypedRange()})
	}
	idx := &scip.Index{Documents: []*scip.Document{{RelativePath: "big.go", Occurrences: occs}}}

	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	require.Len(t, syms, 1)
	assert.Equal(t, MaxRefLines+5, syms[0].Refs[0].Count, "count is exact")
	assert.Len(t, syms[0].Refs[0].Lines, MaxRefLines, "lines are capped")
}

// An indexer that reports no language leaves every symbol unlabeled, which silently
// empties `magus query language:<lang>` for that whole ecosystem; scip-typescript sets
// Document.Language on nothing. The spell's declared language is what magus already used
// to decide the project was symbol-capable, so it fills the gap.
func TestParseIndexFallsBackToDeclaredLanguage(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "src/main.ts",
		Language:     "", // what scip-typescript emits
		Occurrences: []*scip.Occurrence{
			{Symbol: monikerV1, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 3}},
		},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "typescript")
	require.NoError(t, err)
	require.Len(t, syms, 1)
	assert.Equal(t, "typescript", syms[0].Language)
}

// The document wins when it says something: an index may legitimately span languages, so
// the declaration fills a gap rather than overriding a fact.
func TestParseIndexDocumentLanguageBeatsDeclared(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "a.go",
		Language:     "Go", // and casing is canonicalized, so `language:go` matches
		Occurrences: []*scip.Occurrence{
			{Symbol: monikerV1, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 3}},
		},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "typescript")
	require.NoError(t, err)
	require.Len(t, syms, 1)
	assert.Equal(t, "go", syms[0].Language)
}

// No language anywhere stays empty rather than inventing one.
func TestParseIndexNoLanguageAnywhere(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "a.txt",
		Occurrences: []*scip.Occurrence{
			{Symbol: monikerV1, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 3}},
		},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	require.Len(t, syms, 1)
	assert.Empty(t, syms[0].Language)
}

func TestParseIndexBadBytes(t *testing.T) {
	_, err := ParseIndex(t.Context(), []byte("not a protobuf"), "", "")
	assert.Error(t, err)
}

// TestParseIndexRebasesProjectPaths: a nested project's index emits paths relative to
// its own root; ParseIndex joins them onto the project path so they are workspace-
// relative and land on the same file nodes the rest of the graph uses.
func TestParseIndexRebasesProjectPaths(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "compiler.go", // indexer-relative, project is gopherbuzz
		Language:     "go",
		Occurrences: []*scip.Occurrence{
			{Symbol: monikerV1, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 3}},
			{Symbol: monikerV1, Range: []int32{4, 0, 3}, EnclosingRange: nil},
		},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "gopherbuzz", "")
	require.NoError(t, err)
	require.Len(t, syms, 1)
	// The def and source paths are rebased under the project.
	assert.Equal(t, types.KnowledgeSymbol{
		Key:      "gomod example.com/foo Bar#",
		Moniker:  monikerV1,
		Label:    "Bar",
		Language: "go",
		Source:   "gopherbuzz/compiler.go:1",
		Defs:     []string{"gopherbuzz/compiler.go"},
		Refs:     []types.KnowledgeSymbolRef{{Path: "gopherbuzz/compiler.go", Count: 1, Lines: []int{5}}},
	}, syms[0])
}

// callerMoniker/calleeMoniker are two distinct symbols used by the call-attribution
// tests: caller has a body, callee is invoked from inside it.
const (
	callerMoniker = "scip-go gomod example.com/foo v1 Caller()."
	calleeMoniker = "scip-go gomod example.com/foo v1 Callee()."
	fieldMoniker  = "scip-go gomod example.com/foo v1 Holder#field."
)

// functionDoc builds a document whose caller definition spans lines 0-9 and whose callee is
// defined on line 20, so a reference placed inside the caller's span attributes to it.
func functionDoc(refs ...*scip.Occurrence) *scip.Document {
	occs := []*scip.Occurrence{
		{
			Symbol:      callerMoniker,
			SymbolRoles: int32(scip.SymbolRole_Definition),
			Range:       []int32{0, 5, 11},
			// The packed 4-element form is what scip-go emits: [startLine, startChar,
			// endLine, endChar]. The typed oneof is never set, so reading it would find
			// nothing; that is the whole point of going through EnclosingSourceRange.
			EnclosingRange: []int32{0, 0, 9, 1},
		},
		{Symbol: calleeMoniker, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{20, 5, 11}},
		{Symbol: fieldMoniker, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{30, 5, 11}},
	}
	return &scip.Document{
		RelativePath: "pkg/foo/foo.go",
		Language:     "go",
		Symbols: []*scip.SymbolInformation{
			{Symbol: callerMoniker, DisplayName: "Caller", Kind: scip.SymbolInformation_Function},
			{Symbol: calleeMoniker, DisplayName: "Callee", Kind: scip.SymbolInformation_Function},
			{Symbol: fieldMoniker, DisplayName: "field", Kind: scip.SymbolInformation_Field},
		},
		Occurrences: append(occs, refs...),
	}
}

func symbolCalls(t *testing.T, syms []types.KnowledgeSymbol, key string) []types.KnowledgeSymbolCall {
	t.Helper()
	for _, s := range syms {
		if s.Key == key {
			return s.Calls
		}
	}
	t.Fatalf("no symbol %q in %d parsed", key, len(syms))
	return nil
}

// A reference inside the caller's enclosing range is attributed to it, and repeated
// occurrences collapse into one entry with a count.
func TestParseIndexAttributesCalls(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{functionDoc(
		&scip.Occurrence{Symbol: calleeMoniker, TypedRange: scip.NewRangeUnchecked([]int32{3, 2, 8}).AsTypedRange()},
		&scip.Occurrence{Symbol: calleeMoniker, TypedRange: scip.NewRangeUnchecked([]int32{5, 2, 8}).AsTypedRange()},
	)}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)

	want := []types.KnowledgeSymbolCall{{Key: "gomod example.com/foo Callee().", Count: 2}}
	assert.Equal(t, want, symbolCalls(t, syms, "gomod example.com/foo Caller()."))
	assert.Empty(t, symbolCalls(t, syms, "gomod example.com/foo Callee()."), "the callee calls nothing")
}

// A reference outside every enclosing range (a package-level declaration, an import)
// belongs to no body and must not be attributed to whichever definition happens to be
// nearest.
func TestParseIndexCallsIgnoresOccurrencesOutsideAnyBody(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{functionDoc(
		&scip.Occurrence{Symbol: calleeMoniker, TypedRange: scip.NewRangeUnchecked([]int32{15, 2, 8}).AsTypedRange()},
	)}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	assert.Empty(t, symbolCalls(t, syms, "gomod example.com/foo Caller()."))
}

// An enclosing range spans the whole declaration, signature included, so most occurrences
// inside it are types and fields rather than calls. Only a callable callee earns the edge.
func TestParseIndexCallsSkipsNonCallableCallee(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{functionDoc(
		&scip.Occurrence{Symbol: fieldMoniker, TypedRange: scip.NewRangeUnchecked([]int32{3, 2, 8}).AsTypedRange()},
	)}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	assert.Empty(t, symbolCalls(t, syms, "gomod example.com/foo Caller()."), "a field reference is not a call")
}

// Recursion would mint a source==target edge, which the graph's edge key cannot express
// and no reader wants.
func TestParseIndexCallsDropsSelfEdge(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{functionDoc(
		&scip.Occurrence{Symbol: callerMoniker, TypedRange: scip.NewRangeUnchecked([]int32{3, 2, 8}).AsTypedRange()},
	)}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	assert.Empty(t, symbolCalls(t, syms, "gomod example.com/foo Caller()."))
}

// A callee the workspace never defines has nothing to navigate to, so it gets no edge;
// its usage is still recorded by the referencing file's `references` edge.
func TestParseIndexCallsSkipsCalleeDefinedElsewhere(t *testing.T) {
	const external = "scip-go gomod example.com/dep v1 Helper()."
	doc := functionDoc(&scip.Occurrence{Symbol: external, TypedRange: scip.NewRangeUnchecked([]int32{3, 2, 8}).AsTypedRange()})
	doc.Symbols = append(doc.Symbols, &scip.SymbolInformation{
		Symbol: external, DisplayName: "Helper", Kind: scip.SymbolInformation_Function,
	})
	idx := &scip.Index{Documents: []*scip.Document{doc}}

	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	assert.Empty(t, symbolCalls(t, syms, "gomod example.com/foo Caller()."))
}

// Nesting is what the innermost-wins walk exists for. Go cannot produce it (a FuncDecl
// never nests), but scip-typescript does on every closure and class method, and this
// package is written to be indexer-agnostic.
func TestParseIndexCallsAttributesToInnermostBody(t *testing.T) {
	const outer = "scip-go gomod example.com/foo v1 Outer()."
	const inner = "scip-go gomod example.com/foo v1 Inner()."
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "pkg/foo/foo.go",
		Language:     "go",
		Symbols: []*scip.SymbolInformation{
			{Symbol: outer, DisplayName: "Outer", Kind: scip.SymbolInformation_Function},
			{Symbol: inner, DisplayName: "Inner", Kind: scip.SymbolInformation_Function},
			{Symbol: calleeMoniker, DisplayName: "Callee", Kind: scip.SymbolInformation_Function},
		},
		Occurrences: []*scip.Occurrence{
			{Symbol: outer, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 5, 10}, EnclosingRange: []int32{0, 0, 20, 1}},
			{Symbol: inner, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{5, 5, 10}, EnclosingRange: []int32{5, 0, 10, 1}},
			{Symbol: calleeMoniker, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{30, 5, 11}},
			{Symbol: calleeMoniker, Range: []int32{7, 2, 8}},  // inside inner, so inside outer too
			{Symbol: calleeMoniker, Range: []int32{15, 2, 8}}, // inside outer only
		},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)

	want := []types.KnowledgeSymbolCall{{Key: "gomod example.com/foo Callee().", Count: 1}}
	assert.Equal(t, want, symbolCalls(t, syms, "gomod example.com/foo Inner()."), "innermost body wins")
	assert.Equal(t, want, symbolCalls(t, syms, "gomod example.com/foo Outer()."), "outer keeps only what inner does not enclose")
}

func symbolImplements(t *testing.T, syms []types.KnowledgeSymbol, key string) []string {
	t.Helper()
	for _, s := range syms {
		if s.Key == key {
			return s.Implements
		}
	}
	t.Fatalf("no symbol %q in %d parsed", key, len(syms))
	return nil
}

// scip-go marks both a type and a method with an IsImplementation relationship to what
// it satisfies; the parse keeps the workspace-defined targets, sorted and deduplicated,
// and drops a dependency's interface and a self-relationship.
func TestParseIndexReadsImplementsRelationships(t *testing.T) {
	const (
		iface       = "scip-go gomod example.com/foo v1 Iface#"
		ifaceMethod = "scip-go gomod example.com/foo v1 Iface#Do()."
		other       = "scip-go gomod example.com/foo v1 Another#"
		impl        = "scip-go gomod example.com/foo v1 Impl#"
		implMethod  = "scip-go gomod example.com/foo v1 Impl#Do()."
		external    = "scip-go gomod example.com/dep v1 Reader#"
	)
	def := func(sym string, line int32) *scip.Occurrence {
		return &scip.Occurrence{Symbol: sym, SymbolRoles: int32(scip.SymbolRole_Definition), TypedRange: scip.NewRangeUnchecked([]int32{line, 5, 11}).AsTypedRange()}
	}
	idx := &scip.Index{Documents: []*scip.Document{{
		RelativePath: "pkg/foo/foo.go",
		Language:     "go",
		Symbols: []*scip.SymbolInformation{
			{Symbol: iface, DisplayName: "Iface", Kind: scip.SymbolInformation_Interface},
			{Symbol: ifaceMethod, DisplayName: "Do", Kind: scip.SymbolInformation_Method},
			{Symbol: other, DisplayName: "Another", Kind: scip.SymbolInformation_Interface},
			{Symbol: impl, DisplayName: "Impl", Kind: scip.SymbolInformation_Struct, Relationships: []*scip.Relationship{
				{Symbol: other, IsImplementation: true},
				{Symbol: iface, IsImplementation: true},
				{Symbol: iface, IsImplementation: true},
				{Symbol: external, IsImplementation: true},
				{Symbol: impl, IsImplementation: true},
				{Symbol: other, IsReference: true},
			}},
			{Symbol: implMethod, DisplayName: "Do", Kind: scip.SymbolInformation_Method, Relationships: []*scip.Relationship{
				{Symbol: ifaceMethod, IsImplementation: true},
			}},
		},
		Occurrences: []*scip.Occurrence{def(iface, 0), def(ifaceMethod, 1), def(other, 2), def(impl, 10), def(implMethod, 11)},
	}}}
	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)

	assert.Equal(t, []string{"gomod example.com/foo Another#", "gomod example.com/foo Iface#"},
		symbolImplements(t, syms, "gomod example.com/foo Impl#"))
	assert.Equal(t, []string{"gomod example.com/foo Iface#Do()."},
		symbolImplements(t, syms, "gomod example.com/foo Impl#Do()."))
	assert.Empty(t, symbolImplements(t, syms, "gomod example.com/foo Iface#"), "an interface implements nothing")
}

// An indexer that emits no enclosing ranges gives no calls rather than a guess.
func TestParseIndexNoEnclosingRangeYieldsNoCalls(t *testing.T) {
	doc := functionDoc(&scip.Occurrence{Symbol: calleeMoniker, TypedRange: scip.NewRangeUnchecked([]int32{3, 2, 8}).AsTypedRange()})
	//nolint:staticcheck // the deprecated packed field is the ONE scip-go emits; clearing
	// the typed oneof instead would test a shape no real index has.
	doc.Occurrences[0].EnclosingRange = nil
	idx := &scip.Index{Documents: []*scip.Document{doc}}

	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), "", "")
	require.NoError(t, err)
	for _, s := range syms {
		assert.Empty(t, s.Calls, "%s", s.Key)
	}
}

// syntheticIndex builds a marshalled index of docs documents, each holding funcsPerDoc
// function definitions with refsPerFunc references inside their bodies, plus a block of
// package-level references that sit inside no body at all.
//
// That last block is the point of the fixture, not padding: an occurrence enclosed by
// nothing is the case that would scan every definition in the document if the backward
// walk were unbounded, and it is the majority case in real code. enclosing controls
// whether the definitions carry an enclosing range, so the two sub-benchmarks isolate
// exactly what attribution costs.
func syntheticIndex(tb testing.TB, docs, funcsPerDoc, refsPerFunc int, enclosing bool) []byte {
	tb.Helper()
	const callee = "scip-go gomod example.com/bench v1 Callee()."
	idx := &scip.Index{}
	for d := range docs {
		span := int32(refsPerFunc + 2)
		doc := &scip.Document{
			RelativePath: fmt.Sprintf("pkg/p%d/f.go", d),
			Language:     "go",
			Symbols:      []*scip.SymbolInformation{{Symbol: callee, DisplayName: "Callee", Kind: scip.SymbolInformation_Function}},
			Occurrences: []*scip.Occurrence{
				{Symbol: callee, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 6}},
			},
		}
		for f := range funcsPerDoc {
			start := int32(f+1) * span
			sym := fmt.Sprintf("scip-go gomod example.com/bench v1 Fn%d().", f)
			doc.Symbols = append(doc.Symbols, &scip.SymbolInformation{
				Symbol: sym, DisplayName: fmt.Sprintf("Fn%d", f), Kind: scip.SymbolInformation_Function,
			})
			def := &scip.Occurrence{Symbol: sym, SymbolRoles: int32(scip.SymbolRole_Definition), TypedRange: scip.NewRangeUnchecked([]int32{start, 5, 9}).AsTypedRange()}
			if enclosing {
				//nolint:staticcheck // see above: real indexes set the packed field, not the oneof.
				def.EnclosingRange = []int32{start, 0, start + span - 1, 1}
			}
			doc.Occurrences = append(doc.Occurrences, def)
			for r := range refsPerFunc {
				doc.Occurrences = append(doc.Occurrences, &scip.Occurrence{
					Symbol: callee, TypedRange: scip.NewRangeUnchecked([]int32{start + int32(r) + 1, 2, 8}).AsTypedRange(),
				})
			}
		}
		// Package-level references, past every body: enclosed by nothing.
		tail := int32(funcsPerDoc+1) * span
		for r := range refsPerFunc {
			doc.Occurrences = append(doc.Occurrences, &scip.Occurrence{
				Symbol: callee, TypedRange: scip.NewRangeUnchecked([]int32{tail + int32(r), 0, 6}).AsTypedRange(),
			})
		}
		idx.Documents = append(idx.Documents, doc)
	}
	return marshalIndex(tb, idx)
}

// BenchmarkParseIndex guards the attribution walk against going quadratic. The claim it
// defends: per-reference cost grows with nesting depth and log(definitions), not with the
// document's definition count, so sweeping funcsPerDoc by 64x must not cost anything
// close to 64x per reference.
func BenchmarkParseIndex(b *testing.B) {
	for _, enclosing := range []bool{false, true} {
		for _, funcs := range []int{8, 64, 512} {
			name := fmt.Sprintf("enclosing=off/funcsPerDoc=%d", funcs)
			if enclosing {
				name = fmt.Sprintf("enclosing=on/funcsPerDoc=%d", funcs)
			}
			data := syntheticIndex(b, 4, funcs, 8, enclosing)
			b.Run(name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := ParseIndex(b.Context(), data, ".", ""); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestParseMonikerStripsVersion(t *testing.T) {
	a, ok := parseMoniker(monikerV1)
	require.True(t, ok)
	b, ok := parseMoniker(monikerV2)
	require.True(t, ok)
	assert.Equal(t, a.Key, b.Key, "the two versions share one ID")
	assert.Equal(t, "Bar", a.Label)

	_, ok = parseMoniker("local 5")
	assert.False(t, ok)
}

// Callability is read off SCIP's descriptor grammar, not off the optional
// SymbolInformation.Kind. The grammar is normative in the spec (`<method> ::= <name> '('
// (<method-disambiguator>)? ').'`), so it holds for every conforming indexer, while Kind
// is optional and routinely unset: scip-typescript populates it on none of this
// workspace's 9137 console symbols, so a kind-based rule produced no calls at all for
// TypeScript while looking like it worked.
//
// The cases below cover every indexer magus declares a spell for, plus two taken verbatim
// from the scip bindings' own parser fixtures. This is the guard against a new indexer
// silently contributing no call edges: if one of these stops classifying, the language it
// stands for has gone dark.
//
// Note the dependency this does NOT add. parseMoniker already requires the grammar (it
// reads Descriptors[n-1].Name for the label), so a moniker that does not conform fails
// ParseSymbol, yields ok=false, and the symbol never enters the graph at all. The suffix
// is a field of a structure ingestion already requires to be well formed.
func TestParseMonikerReportsCallableFromDescriptor(t *testing.T) {
	for _, tc := range []struct {
		name     string
		moniker  string
		callable bool
	}{
		{"go func", "scip-go gomod example.com/foo v1 Caller().", true},
		{"go method", "scip-go gomod example.com/foo v1 Holder#Method().", true},
		{"go struct", "scip-go gomod example.com/foo v1 Bar#", false},
		{"go field", "scip-go gomod example.com/foo v1 Holder#field.", false},
		{"go package", "scip-go gomod example.com/foo v1 `example.com/foo/pkg`/", false},

		{"typescript method", "scip-typescript npm console 0.0.1 `src/main.ts`/render().", true},
		{"typescript term", "scip-typescript npm console 0.0.1 `src/main.ts`/config.", false},
		{"typescript type", "scip-typescript npm console 0.0.1 `src/main.ts`/Props#", false},

		{"python function", "scip-python python mypkg 1.0 mymodule/handler().", true},
		{"python class", "scip-python python mypkg 1.0 mymodule/Handler#", false},
		{"python attribute", "scip-python python mypkg 1.0 mymodule/Handler#value.", false},

		{"rust function", "rust-analyzer cargo mycrate 0.1.0 mymod/run().", true},
		{"rust struct", "rust-analyzer cargo mycrate 0.1.0 mymod/Config#", false},
		// Verbatim from the scip bindings' parser fixtures. A macro invocation IS a call
		// in the languages that have them, which is why Macro joins Method.
		{"rust macro", "rust-analyzer cargo std 1.0.0 macros/println!", true},
		{"cxx method with disambiguator", "cxx . todo-pkg todo-version gfx/Rect#x(455f465bc33b4cdf).", true},

		// A method's PARAMETER is not callable: the last descriptor decides, not the path.
		{"parameter of a method", "scip-go gomod example.com/foo v1 Caller().(arg)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, ok := parseMoniker(tc.moniker)
			require.True(t, ok, "moniker should parse")
			assert.Equal(t, tc.callable, info.Callable)
		})
	}
}

// TestParseMonikerReportsNamespace pins the join the duplication lens reads imports
// through: a symbol's namespace key must equal the key of the namespace symbol an import
// statement references, in every language, or no import meets its package.
func TestParseMonikerReportsNamespace(t *testing.T) {
	for _, tc := range []struct {
		name, moniker, namespace string
	}{
		{"go method", "scip-go gomod example.com/foo v1 `example.com/foo/pkg`/Holder#Method().", "gomod example.com/foo `example.com/foo/pkg`/"},
		{"go package is its own", "scip-go gomod example.com/foo v1 `example.com/foo/pkg`/", "gomod example.com/foo `example.com/foo/pkg`/"},
		{"typescript module", "scip-typescript npm console 0.0.1 `src/main.ts`/render().", "npm console `src/main.ts`/"},
		{"python nested module", "scip-python python mypkg 1.0 mypkg/mymodule/handler().", "python mypkg mypkg/mymodule/"},
		{"no namespace", "scip-go gomod example.com/foo v1 Caller().", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, ok := parseMoniker(tc.moniker)
			require.True(t, ok, "moniker should parse")
			assert.Equal(t, tc.namespace, info.Namespace)
			if tc.namespace != "" {
				ns, ok := parseMoniker(tc.moniker[:strings.LastIndex(tc.moniker, "/")+1])
				require.True(t, ok)
				assert.Equal(t, ns.Key, info.Namespace, "the namespace symbol's own key")
			}
		})
	}
}

// TestWorkspacePath pins the containment rule on indexer output.
//
// scip-go records occurrences in the packages it resolved, so a document path can point
// into the module or build cache. Those paths flowed into the knowledge graph as real
// nodes: a committed graph carried 93 of them, bottoming out in one developer's
// ~/Library/Caches/go-build shards.
func TestWorkspacePath(t *testing.T) {
	tests := []struct {
		name    string
		project string
		rel     string
		want    string
		wantOK  bool
	}{
		{name: "root project path", project: ".", rel: "pkg/foo.go", want: "pkg/foo.go", wantOK: true},
		{name: "empty project path", project: "", rel: "./pkg/foo.go", want: "pkg/foo.go", wantOK: true},
		{name: "nested project rebases", project: "libs/gopherbuzz", rel: "pool.go", want: "libs/gopherbuzz/pool.go", wantOK: true},
		{name: "nested project cleans", project: "libs/gopherbuzz", rel: "./sub/../pool.go", want: "libs/gopherbuzz/pool.go", wantOK: true},

		{name: "root project escape", project: ".", rel: "../../../../../Library/Caches/go-build/01/x", wantOK: false},
		{name: "bare parent", project: ".", rel: "..", wantOK: false},
		{name: "absolute path", project: ".", rel: "/Users/someone/go/pkg/mod/x.go", wantOK: false},
		{name: "empty", project: ".", rel: "", wantOK: false},
		{name: "dot", project: ".", rel: ".", wantOK: false},

		// The ".." count here is WITHIN the project's depth, which is what makes it the
		// interesting case: validating after path.Join cancels it against the project
		// path and yields "internal/interp/x.go" with nothing left to detect, silently
		// re-attributing a document to a project that never owned it. A fixture that
		// overshoots the depth (four ".." here) is rejected either way and proves
		// nothing.
		{name: "nested project escape within its own depth", project: "libs/gopherbuzz", rel: "../../internal/interp/x.go", wantOK: false},
		{name: "nested project escape past its depth", project: "libs/gopherbuzz", rel: "../../../../escape.go", wantOK: false},
		{name: "nested project escape by one", project: "libs/gopherbuzz", rel: "../../../escape.go", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := workspacePath(tt.project, tt.rel)
			assert.Equal(t, tt.wantOK, ok)
			if !tt.wantOK {
				assert.Empty(t, got, "a refused path returns no path, so a caller ignoring ok cannot use one")
				return
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestParseIndexSkipsEscapingDocuments checks the whole ingest, not just the helper: a
// dependency document the indexer resolved outside the workspace contributes nothing,
// while the in-workspace document beside it is unaffected.
func TestParseIndexSkipsEscapingDocuments(t *testing.T) {
	idx := &scip.Index{Documents: []*scip.Document{
		{
			RelativePath: "../../../../../Library/Caches/go-build/01/dep.go",
			Language:     "go",
			Occurrences: []*scip.Occurrence{
				{Symbol: monikerV2, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{0, 0, 3}},
			},
		},
		{
			RelativePath: "pkg/foo.go",
			Language:     "go",
			Occurrences: []*scip.Occurrence{
				{Symbol: monikerV1, SymbolRoles: int32(scip.SymbolRole_Definition), Range: []int32{7, 0, 3}},
			},
		},
	}}

	syms, err := ParseIndex(t.Context(), marshalIndex(t, idx), ".", "")
	require.NoError(t, err)
	require.Len(t, syms, 1, "only the in-workspace document contributes")
	assert.Equal(t, []string{"pkg/foo.go"}, syms[0].Defs)
	for _, s := range syms {
		assert.NotContains(t, s.Source, "..", "no symbol sources outside the workspace")
		for _, d := range s.Defs {
			assert.NotContains(t, d, "..")
		}
		for _, r := range s.Refs {
			assert.NotContains(t, r.Path, "..")
		}
	}
}

type OptInSuite struct {
	suite.Suite
}

func TestOptInSuite(t *testing.T) {
	suite.Run(t, new(OptInSuite))
}

func (s *OptInSuite) TestHintNamesTheSetting() {
	s.Equal("no symbol index for typescript: scip-typescript is an external SCIP indexer and runs only when opted in; add typescript to spells.symbol_indexers in magus.yaml",
		OptInHint("typescript", "typescript", "scip-typescript"))
}
