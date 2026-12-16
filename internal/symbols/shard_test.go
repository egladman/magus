package symbols

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/scip-code/scip/bindings/go/scip"
	"github.com/stretchr/testify/suite"
)

type symbolsSuite struct{ suite.Suite }

func TestSymbolsSuite(t *testing.T) { suite.Run(t, new(symbolsSuite)) }

const (
	defRole   = int32(scip.SymbolRole_Definition)
	symA      = "magus gomod example.com/m . `example.com/m/a`/A()."
	symAOld   = "magus gomod example.com/m . `example.com/m/a`/Old()."
	symANew   = "magus gomod example.com/m . `example.com/m/a`/New()."
	symB      = "magus gomod example.com/m . `example.com/m/b`/B()."
	symC      = "magus gomod example.com/m . `example.com/m/c`/C()."
	versionV1 = "fake 1"
)

// fakeIndexer serves shards from a table and records which units Index was asked for.
type fakeIndexer struct {
	version string
	units   []Unit
	shards  map[string]Shard
	asked   []string
}

func (f *fakeIndexer) Version() string { return f.version }

func (f *fakeIndexer) Units(context.Context) ([]Unit, error) { return f.units, nil }

func (f *fakeIndexer) Index(_ context.Context, units []Unit) ([]Shard, error) {
	var out []Shard
	for _, u := range units {
		f.asked = append(f.asked, u.ID)
		out = append(out, f.shards[u.ID])
	}
	return out, nil
}

func testShard(unit, path string, defs []string, refs ...string) Shard {
	d := Document{Path: path, Language: "go"}
	for i, s := range defs {
		d.Occurrences = append(d.Occurrences, Occurrence{Symbol: s, Range: []int32{int32(i), 5, 6}, Roles: defRole})
		d.Symbols = append(d.Symbols, SymbolInfo{Symbol: s, DisplayName: s})
	}
	for i, s := range refs {
		d.Occurrences = append(d.Occurrences, Occurrence{Symbol: s, Range: []int32{int32(10 + i), 1, 2}})
	}
	return Shard{Unit: unit, Documents: []Document{d}}
}

// threeUnits is a <- b, and c alone: b calls a's Old, c names nothing of a's.
func threeUnits() *fakeIndexer {
	return &fakeIndexer{
		version: versionV1,
		units: []Unit{
			{ID: "a", Digest: "a1"},
			{ID: "b", Digest: "b1", Deps: []string{"a"}},
			{ID: "c", Digest: "c1", Deps: []string{"a"}},
		},
		shards: map[string]Shard{
			"a": testShard("a", "a/a.go", []string{symA, symAOld}),
			"b": testShard("b", "b/b.go", []string{symB}, symAOld),
			"c": testShard("c", "c/c.go", []string{symC}, symA),
		},
	}
}

func (s *symbolsSuite) packPath() string { return filepath.Join(s.T().TempDir(), "scip.pack") }

func (s *symbolsSuite) TestUpdatePackBuildsEveryUnitWhenNoPackExists() {
	path, ix := s.packPath(), threeUnits()
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.True(res.Rebuilt)
	s.Equal([]string{"a", "b", "c"}, res.Indexed)
	s.Equal([]string{"a", "b", "c"}, ix.asked)

	p, err := openPack(path)
	s.Require().NoError(err)
	defer p.Close()
	s.Equal(versionV1, p.Indexer())
	b, err := p.Shard("b")
	s.Require().NoError(err)
	s.Equal(ix.shards["b"], b)
}

func (s *symbolsSuite) TestUpdatePackIndexesOnlyTheUnitWhoseDigestMoved() {
	path, ix := s.packPath(), threeUnits()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[2].Digest = "c2"
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.False(res.Rebuilt)
	s.Equal([]string{"c"}, ix.asked)
	s.Equal(2, res.Kept)
	s.Empty(res.Dependents)
}

func (s *symbolsSuite) TestUpdatePackNamesAKeptShardsGapAgain() {
	path, ix := s.packPath(), threeUnits()
	ix.shards["c"] = Shard{Unit: "c", Gaps: []string{"c/c.go:1:1: does not parse"}}
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Empty(ix.asked)
	s.Equal([]string{"c/c.go:1:1: does not parse"}, res.Gaps)
}

func (s *symbolsSuite) TestUpdatePackDropsAGapOnceItsUnitIndexes() {
	path, ix := s.packPath(), threeUnits()
	ix.shards["c"] = Shard{Unit: "c", Gaps: []string{"c/c.go:1:1: does not parse"}}
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.units[2].Digest = "c2"
	ix.shards["c"] = testShard("c", "c/c.go", []string{symC}, symA)
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Empty(res.Gaps)
}

// A body edit leaves the defined set alone, so no dependent is touched.
func (s *symbolsSuite) TestUpdatePackStopsAtAnUnchangedDefinedSet() {
	path, ix := s.packPath(), threeUnits()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[0].Digest = "a2"
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"a"}, ix.asked)
	s.Empty(res.Dependents)
}

// Removing a symbol re-indexes the dependents that referenced it, and only those.
func (s *symbolsSuite) TestUpdatePackReindexesDependentsReferencingARemovedSymbol() {
	path, ix := s.packPath(), threeUnits()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[0].Digest = "a2"
	ix.shards["a"] = testShard("a", "a/a.go", []string{symA})
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"a", "b"}, ix.asked)
	s.Equal(UpdateResult{Indexed: []string{"a"}, Dependents: []string{"b"}, Kept: 1}, res)
}

const (
	symAT      = "magus gomod example.com/m . `example.com/m/a`/T#"
	symAFirst  = "magus gomod example.com/m . `example.com/m/a`/T#First()."
	symASecond = "magus gomod example.com/m . `example.com/m/a`/T#Second()."
	symBW      = "magus gomod example.com/m . `example.com/m/b`/W#"
	symCV      = "magus gomod example.com/m . `example.com/m/c`/V#"
)

func methodSet(typ string, methods ...string) MethodSet {
	ms := MethodSet{Symbol: typ}
	for _, m := range methods {
		ms.Methods = append(ms.Methods, Method{Name: m, Signature: "func()", Symbol: m})
	}
	return ms
}

// embedding is a's T, which b's W embeds, and c's V, which embeds b's W.
// c depends on b alone.
func embedding(tMethods ...string) *fakeIndexer {
	ix := &fakeIndexer{
		version: versionV1,
		units: []Unit{
			{ID: "a", Digest: "a1"},
			{ID: "b", Digest: "b1", Deps: []string{"a"}},
			{ID: "c", Digest: "c1", Deps: []string{"b"}},
		},
		shards: map[string]Shard{
			"a": testShard("a", "a/a.go", append([]string{symAT}, tMethods...)),
			"b": testShard("b", "b/b.go", []string{symBW}, symAT),
			"c": testShard("c", "c/c.go", []string{symCV}, symBW),
		},
	}
	ix.grow(tMethods...)
	return ix
}

// grow gives T methods, and W and V each the methods they promote from it.
func (f *fakeIndexer) grow(methods ...string) {
	set := func(unit, typ string) {
		sh := f.shards[unit]
		sh.MethodSets = nil
		if len(methods) > 0 {
			sh.MethodSets = []MethodSet{methodSet(typ, methods...)}
		}
		f.shards[unit] = sh
	}
	set("a", symAT)
	set("b", symBW)
	set("c", symCV)
}

// A method T gains reaches W, whose digest never moved, and V through W.
func (s *symbolsSuite) TestUpdatePackReindexesTheEmbeddersOfATypeWhoseMethodSetGrew() {
	path, ix := s.packPath(), embedding(symAFirst)
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[0].Digest = "a2"
	ix.grow(symAFirst, symASecond)
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal(UpdateResult{Indexed: []string{"a"}, Dependents: []string{"b", "c"}}, res)
	s.Equal(ix.shards["c"], s.shard(path, "c"))
}

// W promoted nothing of T's before, so only its reference to T ties them.
func (s *symbolsSuite) TestUpdatePackReindexesAnEmbedderWhenTheTypeGainsItsFirstMethod() {
	path, ix := s.packPath(), embedding()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[0].Digest = "a2"
	ix.shards["a"] = testShard("a", "a/a.go", []string{symAT, symAFirst})
	ix.grow(symAFirst)
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"b", "c"}, res.Dependents)
	s.Equal(ix.shards["b"], s.shard(path, "b"))
}

func (s *symbolsSuite) TestUpdatePackKeepsTheEmbeddersOfAnUnchangedMethodSet() {
	path, ix := s.packPath(), embedding(symAFirst)
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[0].Digest = "a2"
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"a"}, ix.asked)
	s.Equal(UpdateResult{Indexed: []string{"a"}, Kept: 2}, res)
}

func (s *symbolsSuite) shard(path, unit string) Shard {
	p, err := openPack(path)
	s.Require().NoError(err)
	defer p.Close()
	got, err := p.Shard(unit)
	s.Require().NoError(err)
	return got
}

func (s *symbolsSuite) TestUpdatePackDropsAUnitNoLongerDeclared() {
	path, ix := s.packPath(), threeUnits()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units = slices.Delete(ix.units, 2, 3)
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"c"}, res.Dropped)
	s.Empty(ix.asked)

	p, err := openPack(path)
	s.Require().NoError(err)
	defer p.Close()
	_, ok := p.Entry("c")
	s.False(ok)
}

func (s *symbolsSuite) TestUpdatePackRebuildsAPackFromAnotherIndexerVersion() {
	path, ix := s.packPath(), threeUnits()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked, ix.version = nil, "fake 2"
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.True(res.Rebuilt)
	s.Equal([]string{"a", "b", "c"}, ix.asked)
}

func (s *symbolsSuite) TestOpenPackRefusesAnotherFile() {
	path := s.packPath()
	s.Require().NoError(os.WriteFile(path, []byte("not a pack, just bytes long enough to have a trailer"), 0o644))
	_, err := openPack(path)
	s.ErrorIs(err, ErrIndexFormat)
}

func (s *symbolsSuite) TestOpenPackMissingIsNotExist() {
	_, err := openPack(s.packPath())
	s.ErrorIs(err, os.ErrNotExist)
}

func (s *symbolsSuite) TestShardOfAnAbsentUnitIsNotExist() {
	path, ix := s.packPath(), threeUnits()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	p, err := openPack(path)
	s.Require().NoError(err)
	defer p.Close()
	_, err = p.Shard("zz")
	s.ErrorIs(err, os.ErrNotExist)
}

func (s *symbolsSuite) TestDefinedIsSortedAndSkipsReferences() {
	sh := testShard("a", "a/a.go", []string{symAOld, symA}, symB)
	s.Equal([]string{symA, symAOld}, sh.Defined())
}

// a keeps its definitions while it fails to load, so only b's own gap brings b back.
func (s *symbolsSuite) TestADependentIndexedWhileItsDependencyFailedIsReindexed() {
	path, ix := s.packPath(), threeUnits()
	broken := ix.shards["a"]
	broken.Gaps, broken.Incomplete = []string{"a/a.go:9:2: undefined: x"}, true
	ix.shards["a"] = broken
	ix.shards["b"] = Shard{
		Unit: "b", Documents: testShard("b", "b/b.go", []string{symB}).Documents,
		Gaps: []string{"b/b.go:3:8: could not import a"}, Incomplete: true,
	}
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[0].Digest = "a2"
	ix.shards["a"] = testShard("a", "a/a.go", []string{symA, symAOld})
	ix.shards["b"] = testShard("b", "b/b.go", []string{symB}, symAOld)
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"a", "b"}, ix.asked)
	s.Empty(res.Gaps)
	b := s.shard(path, "b")
	s.True(b.References(map[string]bool{symAOld: true}))
	s.False(b.Incomplete)
}

// A unit stored incomplete is indexed again even when no file of it moved.
func (s *symbolsSuite) TestAnIncompleteUnitIsDirtyOnTheNextRun() {
	path, ix := s.packPath(), threeUnits()
	sh := ix.shards["c"]
	sh.Gaps, sh.Incomplete = []string{"c/c.go:1:1: could not import a"}, true
	ix.shards["c"] = sh
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"c"}, ix.asked)
	s.Equal([]string{"c"}, res.Indexed)
}

// c never referenced the new symbol, but a reference it could not resolve would look the same.
func (s *symbolsSuite) TestAnAddedSymbolReindexesItsDependents() {
	path, ix := s.packPath(), threeUnits()
	_, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)

	ix.asked = nil
	ix.units[0].Digest = "a2"
	ix.shards["a"] = testShard("a", "a/a.go", []string{symA, symAOld, symANew})
	res, err := UpdatePack(s.T().Context(), path, ix)
	s.Require().NoError(err)
	s.Equal([]string{"a", "b", "c"}, ix.asked)
	s.Equal(UpdateResult{Indexed: []string{"a"}, Dependents: []string{"b", "c"}}, res)
}
