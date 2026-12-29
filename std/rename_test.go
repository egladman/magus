//go:build !wasm

package std

import (
	"context"

	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/types"
)

type renameFixture struct {
	*builtGraphWorkspace
	root    string
	indexes []types.SymbolIndexStatus
	files   []types.SymbolOccurrenceFile
}

func (w *renameFixture) Root() string { return w.root }

func (w *renameFixture) SymbolIndexStatusByStamp(context.Context) []types.SymbolIndexStatus {
	return w.indexes
}

func (w *renameFixture) SymbolOccurrences(_ context.Context, key string) (types.SymbolOccurrenceRead, bool) {
	return types.SymbolOccurrenceRead{Names: []string{"Foo"}, Files: w.files}, key == "example.com/x Foo#"
}

func (s *SpliceModuleSuite) renameFixture() (context.Context, *renameFixture, types.SpliceChange) {
	const path = "allowed/a.go"
	s.write(path, "package a\nvar Foo = 1 // Foo\n")
	g := knowledge.NewGraph()
	g.AddNode(types.KnowledgeNode{ID: graphSymbol, Kind: types.KindSymbol, Label: "Foo"})
	g.AddNode(types.KnowledgeNode{ID: "file:" + path, Kind: types.KindFile, Label: path})
	g.AddEdge(types.KnowledgeEdge{
		Source: "file:" + path, Target: graphSymbol, Relation: types.RelationDefines,
		Confidence: types.ConfidenceExtracted, Score: 1, Provenance: "scip count=1 lines=2",
	})
	w := &renameFixture{
		builtGraphWorkspace: &builtGraphWorkspace{g: g},
		root:                s.root,
		files: []types.SymbolOccurrenceFile{{File: path, Occurrences: []types.SymbolOccurrence{{
			Definition: true, Line: 2, Column: 5, EndLine: 2, EndColumn: 8, Text: "Foo", Status: types.SymbolOccurrenceVerified,
		}}}},
	}
	c, err := SpliceRename(s.T().Context(), "Foo", "Bar")
	s.Require().NoError(err)
	return types.WithWorkspace(s.leased(), w), w, c
}

func (s *SpliceModuleSuite) TestRenameMovesOnlyTheVerifiedSite() {
	ctx, _, c := s.renameFixture()
	move, err := SpliceMove(ctx, "allowed/a.go", "allowed/b.go")
	s.Require().NoError(err)
	p := s.plan(ctx, c, move)
	s.Require().Empty(p.Refused)
	s.Len(p.Spans, 1)
	d, err := SpliceDiff(ctx, p, types.DiffOptions{})
	s.Require().NoError(err)
	s.Require().True(d.IsOk(), "%v", d.Error)
	s.Contains(d.Value, "var Bar = 1 // Foo")
	s.Contains(s.read("allowed/a.go"), "var Foo")
	r := s.apply(ctx, p)
	s.Require().True(r.IsOk(), "%v", r.Error)
	s.Equal("package a\nvar Bar = 1 // Foo\n", s.read("allowed/b.go"))
}

func (s *SpliceModuleSuite) TestRenameRechecksCoverageBeforeDiffAndApply() {
	ctx, w, c := s.renameFixture()
	p := s.plan(ctx, c)
	s.Require().Empty(p.Refused)
	w.indexes = []types.SymbolIndexStatus{{Freshness: types.SymbolIndexStale}}
	d, err := SpliceDiff(ctx, p, types.DiffOptions{})
	s.Require().NoError(err)
	s.Require().False(d.IsOk())
	s.Contains(d.Error.Message, "graph build")
	s.False(s.apply(ctx, p).IsOk())
	s.Contains(s.read("allowed/a.go"), "var Foo")
}

func (s *SpliceModuleSuite) TestRenameRefusalBlocksEveryWrite() {
	ctx, w, c := s.renameFixture()
	w.files[0].Stale = true
	create, err := SpliceCreate(ctx, "allowed/new.go", "package a\n", types.CreateOptions{})
	s.Require().NoError(err)
	p := s.plan(ctx, create, c)
	s.Require().NotEmpty(p.Refused)
	s.False(s.apply(ctx, p).IsOk())
	s.NoFileExists(s.root + "/allowed/new.go")
	s.Contains(s.read("allowed/a.go"), "var Foo")
}
