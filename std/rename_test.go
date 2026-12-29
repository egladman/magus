//go:build !wasm

package std

import (
	"context"
	"fmt"

	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/types"
)

type renameFixture struct {
	*builtGraphWorkspace
	root    string
	indexes []types.SymbolIndexStatus
	files   map[string]types.SymbolOccurrenceRead
}

func (w *renameFixture) Root() string { return w.root }

func (w *renameFixture) SymbolIndexStatusByStamp(context.Context) []types.SymbolIndexStatus {
	return w.indexes
}

func (w *renameFixture) SymbolOccurrences(_ context.Context, key string) (types.SymbolOccurrenceRead, bool) {
	r, ok := w.files[key]
	return r, ok
}

const renamePackage = "gomod example.com/x `example.com/x`/"

func (w *renameFixture) define(pkg, name, path string) {
	key := fmt.Sprintf("%s%s.", pkg, name)
	id := fmt.Sprintf("%s:%s", types.KindSymbol, key)
	w.g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindSymbol, Label: name})
	w.g.AddNode(types.KnowledgeNode{ID: "file:" + path, Kind: types.KindFile, Label: path})
	w.g.AddEdge(types.KnowledgeEdge{
		Source: "file:" + path, Target: id, Relation: types.RelationDefines,
		Confidence: types.ConfidenceExtracted, Score: 1, Provenance: "scip count=1 lines=2",
	})
	w.files[key] = types.SymbolOccurrenceRead{
		Names: []string{name},
		Files: []types.SymbolOccurrenceFile{{File: path, Occurrences: []types.SymbolOccurrence{{
			Definition: true, Line: 2, Column: 5, EndLine: 2, EndColumn: 5 + len(name), Text: name, Status: types.SymbolOccurrenceVerified,
		}}}},
	}
}

func (s *SpliceModuleSuite) renameFixture() (context.Context, *renameFixture, types.SpliceChange) {
	const path = "allowed/a.go"
	s.write(path, "package a\nvar Foo = 1 // Foo\n")
	w := &renameFixture{
		builtGraphWorkspace: &builtGraphWorkspace{g: knowledge.NewGraph()},
		root:                s.root,
		files:               make(map[string]types.SymbolOccurrenceRead),
	}
	w.define(renamePackage, "Foo", path)
	c, err := SpliceRename(s.T().Context(), "Foo", "Bar")
	s.Require().NoError(err)
	return types.WithWorkspace(s.leased(), w), w, c
}

func (s *SpliceModuleSuite) TestRenameDestinationInOnePackage() {
	ctx, w, foo := s.renameFixture()
	s.write("allowed/b.go", "package a\nvar Baz = 2\n")
	w.define(renamePackage, "Baz", "allowed/b.go")
	baz, err := SpliceRename(ctx, "Baz", "Bar")
	s.Require().NoError(err)
	for _, changes := range [][]types.SpliceChange{{foo, baz}, {baz, foo}} {
		p := s.plan(ctx, changes...)
		s.Require().NotEmpty(p.Refused)
		s.Contains(p.Refused[0].Reason, "collide")
		s.False(s.apply(ctx, p).IsOk())
		s.Equal("package a\nvar Foo = 1 // Foo\n", s.read("allowed/a.go"))
		s.Equal("package a\nvar Baz = 2\n", s.read("allowed/b.go"))
	}
}

func (s *SpliceModuleSuite) TestRenameDestinationInSeparatePackages() {
	ctx, w, foo := s.renameFixture()
	s.write("allowed/b_test.go", "package a_test\nvar Baz = 2\n")
	w.define("gomod example.com/x `example.com/x_test`/", "Baz", "allowed/b_test.go")
	baz, err := SpliceRename(ctx, "Baz", "Bar")
	s.Require().NoError(err)
	p := s.plan(ctx, foo, baz)
	s.Require().Empty(p.Refused)
	s.True(s.apply(ctx, p).IsOk())
	s.Contains(s.read("allowed/a.go"), "var Bar")
	s.Contains(s.read("allowed/b_test.go"), "var Bar")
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
	w.files[renamePackage+"Foo."].Files[0].Stale = true
	create, err := SpliceCreate(ctx, "allowed/new.go", "package a\n", types.CreateOptions{})
	s.Require().NoError(err)
	p := s.plan(ctx, create, c)
	s.Require().NotEmpty(p.Refused)
	s.False(s.apply(ctx, p).IsOk())
	s.NoFileExists(s.root + "/allowed/new.go")
	s.Contains(s.read("allowed/a.go"), "var Foo")
}
