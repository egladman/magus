package knowledge

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

var guardFiles = map[string]string{
	"magusfile.buzz": "export fun lint() > void {}\n",
	"pkg/a.go":       "package pkg\nfunc Judge() {}\n",
	"docs/x.md":      "# Title\n",
	"notes.txt":      "not indexed\n",
}

func guardFixture(t *testing.T) (root, cacheDir string, g *Graph) {
	t.Helper()
	w := testkit.NewWorkspace(t)
	w.WriteTree(guardFiles)
	return w.Root(), t.TempDir(), guardGraph()
}

func guardGraph() *Graph {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "symbol:go pkg/Judge().", Kind: types.KindSymbol, Label: "Judge", Source: "pkg/a.go:2"})
	g.AddNode(types.KnowledgeNode{ID: "symbol:go other/Judge().", Kind: types.KindSymbol, Label: "Judge", Source: "other/j.go:1"})
	g.AddNode(types.KnowledgeNode{ID: "file:pkg/a.go", Kind: types.KindFile})
	g.AddNode(types.KnowledgeNode{ID: "file:pkg/b_test.go", Kind: types.KindFile})
	g.AddEdge(types.KnowledgeEdge{Source: "file:pkg/a.go", Target: "symbol:go pkg/Judge().", Relation: types.RelationDefines, Provenance: "pkg/a.go"})
	g.AddEdge(types.KnowledgeEdge{Source: "file:pkg/b_test.go", Target: "symbol:go pkg/Judge().", Relation: types.RelationReferences, Provenance: "scip count=2 lines=4,9"})
	g.AddEdge(types.KnowledgeEdge{Source: "file:pkg/b_test.go", Target: "symbol:go other/Judge().", Relation: types.RelationReferences, Provenance: "scip count=1 lines=12"})
	g.AddEdge(types.KnowledgeEdge{Source: "file:pkg/a.go", Target: "symbol:go pkg/Judge().", Relation: types.RelationCalls, Provenance: "scip count=1"})
	g.AddNode(types.KnowledgeNode{ID: "docsection:docs/x.md#title", Kind: types.KindDocSection})
	g.AddNode(types.KnowledgeNode{ID: "target:.:lint", Kind: types.KindTarget})
	g.AddNode(types.KnowledgeNode{ID: "diagnostic:MGS1001", Kind: types.KindDiagnostic})
	g.AddNode(types.KnowledgeNode{ID: "spell:go", Kind: types.KindSpell})
	return g
}

// TestGuardIndexRoundTrip pins what the guard reads back: names for symbols, ids for the
// other kinds, nothing for a kind it never asks about, and every kind fresh right after
// the write.
func TestGuardIndexRoundTrip(t *testing.T) {
	root, cacheDir, g := guardFixture(t)
	g.AddNode(types.KnowledgeNode{ID: "file:pkg/contract.unfamiliar", Kind: types.KindFile})
	g.AddNode(types.KnowledgeNode{ID: "owner:@team", Kind: types.KindOwner})
	g.AddEdge(types.KnowledgeEdge{Source: "owner:@team", Target: "file:pkg/b_test.go", Relation: types.RelationOwns})
	g.AddEdge(types.KnowledgeEdge{Source: "file:pkg/contract.unfamiliar", Target: "file:pkg/b_test.go", Relation: types.RelationSplits, Attrs: map[string]string{attrSplitClass: splitTest}})
	require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, GuardCheckout{}))

	x, err := ReadGuardIndex(cacheDir, root)
	require.NoError(t, err)
	assert.True(t, x.Has(GuardSymbol, "Judge"))
	assert.False(t, x.Has(GuardSymbol, "Jud"))
	assert.Equal(t, []string{"symbol:go other/Judge().", "symbol:go pkg/Judge()."}, x.SymbolIDs("Judge"), "every id behind an ambiguous name")
	assert.Empty(t, x.SymbolIDs("Jud"))
	assert.Equal(t, []string{"docsection:docs/x.md#title"}, x.IDs(types.KindDocSection))
	assert.Equal(t, []string{"target:.:lint"}, x.IDs(types.KindTarget))
	assert.Equal(t, []string{"diagnostic:MGS1001"}, x.IDs(types.KindDiagnostic))
	assert.Equal(t, []string{"file:pkg/a.go", "file:pkg/b_test.go", "file:pkg/contract.unfamiliar"}, x.IDs(types.KindFile))
	file, owner, test := x.Nearby("pkg/new/nested")
	assert.Equal(t, "pkg/b_test.go", file)
	assert.Equal(t, "@team", owner)
	assert.Equal(t, "pkg/contract.unfamiliar", test)
	file, _, _ = x.Nearby("other")
	assert.Empty(t, file)
	assert.Empty(t, x.IDs(types.KindSpell))
	for _, kind := range []string{GuardSymbol, types.KindDocSection, types.KindTarget, types.KindDiagnostic, types.KindFile} {
		assert.True(t, x.Fresh(kind), kind)
	}

	// Sites are keyed by name and folded per file across every symbol of that name; a
	// definition contributes its declaring line, and a call edge contributes nothing.
	sites, err := x.RefSites("Judge")
	require.NoError(t, err)
	assert.Equal(t, []types.KnowledgeRefSite{
		{File: "pkg/a.go", Count: 1, Lines: []int{2}},
		{File: "pkg/b_test.go", Count: 3, Lines: []int{4, 9, 12}},
	}, sites)
	sites, err = x.RefSites("Jud")
	require.NoError(t, err)
	assert.Empty(t, sites)
}

// The index and its reference sites name the workspace's symbols and files, so both stay
// private to their owner.
func TestGuardIndexFilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX modes")
	}
	root, cacheDir, g := guardFixture(t)
	require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, GuardCheckout{}))

	for _, p := range []string{GuardIndexPath(cacheDir), guardRefsPath(cacheDir)} {
		fi, err := os.Stat(p)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), p)
	}
}

// TestGuardIndexFreshness pins what makes a kind non-definitive: an edit to a file of its
// class, a file added beside one, and for symbols an index that was already stale when the
// graph was built. A file no kind reads changes nothing.
func TestGuardIndexFreshness(t *testing.T) {
	read := func(t *testing.T, cacheDir, root string) *GuardIndex {
		t.Helper()
		x, err := ReadGuardIndex(cacheDir, root)
		require.NoError(t, err)
		return x
	}
	future := time.Now().Add(time.Hour)

	t.Run("edited source", func(t *testing.T) {
		root, cacheDir, g := guardFixture(t)
		require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, GuardCheckout{}))
		require.NoError(t, os.Chtimes(filepath.Join(root, "pkg/a.go"), future, future))
		x := read(t, cacheDir, root)
		assert.False(t, x.Fresh(GuardSymbol))
		assert.True(t, x.Fresh(types.KindDocSection), "a Go edit says nothing about docs")
		assert.True(t, x.Fresh(types.KindTarget))
		assert.False(t, x.Fresh(types.KindFile), "a file node may come from any indexed source")
		assert.False(t, x.Fresh(types.KindDiagnostic), "a diagnostic's emitters are symbols")
	})
	t.Run("added file", func(t *testing.T) {
		root, cacheDir, g := guardFixture(t)
		require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, GuardCheckout{}))
		require.NoError(t, os.WriteFile(filepath.Join(root, "pkg/b.go"), []byte("package pkg\n"), 0o644))
		assert.False(t, read(t, cacheDir, root).Fresh(GuardSymbol))
	})
	t.Run("unrelated file", func(t *testing.T) {
		root, cacheDir, g := guardFixture(t)
		require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, GuardCheckout{}))
		require.NoError(t, os.WriteFile(filepath.Join(root, "magus"), []byte("binary"), 0o755))
		require.NoError(t, os.Chtimes(filepath.Join(root, "notes.txt"), future, future))
		assert.True(t, read(t, cacheDir, root).Fresh(GuardSymbol))
	})
	t.Run("stale symbol index", func(t *testing.T) {
		root, cacheDir, g := guardFixture(t)
		require.NoError(t, WriteGuardIndex(cacheDir, root, g, false, GuardCheckout{}))
		x := read(t, cacheDir, root)
		assert.False(t, x.Fresh(GuardSymbol))
		assert.True(t, x.Fresh(types.KindDocSection))
	})
}

// An index built from a graph with no symbol cannot answer `magus refs`, and says so from
// its header alone.
func TestGuardIndexSaysWhetherItHoldsSymbols(t *testing.T) {
	root, cacheDir, g := guardFixture(t)
	require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, GuardCheckout{}))
	has, err := GuardIndexHasSymbols(cacheDir, root)
	require.NoError(t, err)
	assert.True(t, has)

	bareDir := t.TempDir()
	require.NoError(t, WriteGuardIndex(bareDir, root, NewGraph(), true, GuardCheckout{}))
	has, err = GuardIndexHasSymbols(bareDir, root)
	require.NoError(t, err)
	assert.False(t, has)
	x, err := ReadGuardIndex(bareDir, root)
	require.NoError(t, err)
	assert.False(t, x.HasSymbols())

	_, err = GuardIndexHasSymbols(t.TempDir(), root)
	assert.Error(t, err, "no index yet")
}

func TestGuardIndexRefusesAnotherRoot(t *testing.T) {
	root, cacheDir, g := guardFixture(t)
	_, err := ReadGuardIndex(cacheDir, root)
	require.Error(t, err, "no index yet")
	require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, GuardCheckout{}))
	_, err = ReadGuardIndex(cacheDir, t.TempDir())
	assert.Error(t, err)
}

// guardRepository is guardFixture committed to a git repository on main, with a runner for more
// git commands there. A rebase is the one command allowed to fail: the tests want the
// state it stops in.
func guardRepository(t *testing.T) (root, cacheDir string, g *Graph, git func(args ...string) string) {
	t.Helper()
	r := testkit.NewRepository(t, guardFiles)
	git = func(args ...string) string {
		t.Helper()
		if args[0] != "rebase" {
			return r.Git(args...)
		}
		cmd := exec.Command("git", append([]string{"-C", r.Root()}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_EDITOR=true")
		out, _ := cmd.CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	return r.Root(), t.TempDir(), guardGraph(), git
}

var guardKinds = []string{GuardSymbol, types.KindDocSection, types.KindTarget, types.KindDiagnostic, types.KindFile}

type guardIndexSuite struct{ suite.Suite }

func TestGuardIndexSuite(t *testing.T) { suite.Run(t, new(guardIndexSuite)) }

// Staleness is per shard of sources: a commit that moves HEAD and touches no indexed file
// leaves every stamp holding, so every kind still answers.
func (s *guardIndexSuite) TestFreshAtAnotherRevisionWhenNoIndexedFileMoved() {
	root, cacheDir, g, git := guardRepository(s.T())
	at := ReadGuardCheckout(s.T().Context(), root)
	s.Require().Equal(git("rev-parse", "HEAD"), at.Revision)
	s.Require().NoError(WriteGuardIndex(cacheDir, root, g, true, at))

	git("commit", "-q", "--amend", "-m", "one, reworded")
	x, err := ReadGuardIndex(cacheDir, root)
	s.Require().NoError(err)
	s.Empty(x.Stale())
	for _, kind := range guardKinds {
		s.True(x.Fresh(kind), kind)
	}
	built, err := ReadGuardIndexCheckout(cacheDir, root)
	s.Require().NoError(err)
	s.Equal(at, built)
}

// A commit that rewrites an indexed file fails that file's stamp, and with it the kinds
// the file feeds.
func (s *guardIndexSuite) TestStaleKindAfterACommitMovesItsShard() {
	root, cacheDir, g, git := guardRepository(s.T())
	s.Require().NoError(WriteGuardIndex(cacheDir, root, g, true, ReadGuardCheckout(s.T().Context(), root)))
	s.Require().NoError(os.WriteFile(filepath.Join(root, "pkg/a.go"), []byte("package pkg\nfunc Moved() {}\n"), 0o644))
	git("commit", "-q", "-am", "moved")

	x, err := ReadGuardIndex(cacheDir, root)
	s.Require().NoError(err)
	s.Empty(x.Stale())
	s.False(x.Fresh(GuardSymbol))
	s.True(x.Fresh(types.KindDocSection), "no markdown moved")
}

func (s *guardIndexSuite) TestStaleAtSameRevision() {
	s.Empty(GuardCheckout{Revision: "0123456789abcdef0123"}.StaleAt(GuardCheckout{Revision: "0123456789abcdef0123"}))
}

func (s *guardIndexSuite) TestStaleAtAbbreviatedRevision() {
	s.Empty(GuardCheckout{Revision: "0123456789abcdef0123"}.StaleAt(GuardCheckout{Revision: "0123456"}))
}

func (s *guardIndexSuite) TestStaleAtAnotherRevision() {
	s.Equal("the index was built at 0123456789ab and the checkout is at fedcba",
		GuardCheckout{Revision: "0123456789abcdef0123"}.StaleAt(GuardCheckout{Revision: "fedcba"}))
}

func (s *guardIndexSuite) TestStaleAtUnrecordedBuildRevision() {
	s.Equal("the index was built at no recorded revision and the checkout is at 0123456789ab",
		GuardCheckout{}.StaleAt(GuardCheckout{Revision: "0123456789abcdef0123"}))
}

func (s *guardIndexSuite) TestStaleAtNoRevisionAsksOperationsAlone() {
	s.Empty(GuardCheckout{Revision: "0123456789abcdef0123"}.StaleAt(GuardCheckout{}))
}

func (s *guardIndexSuite) TestStaleAtOperationUnderwayNow() {
	s.Equal("a rebase is in progress", GuardCheckout{}.StaleAt(GuardCheckout{Operation: "rebase"}))
}

func (s *guardIndexSuite) TestStaleAtBuiltDuringAnOperation() {
	s.Equal("the index was built during a merge", GuardCheckout{Operation: "merge"}.StaleAt(GuardCheckout{}))
}

// An index built while a rebase is stopped describes a tree the rebase is about to
// change, and says so even though its revision and stamps match the checkout.
func TestGuardIndexStaleDuringARebase(t *testing.T) {
	root, cacheDir, g, git := guardRepository(t)
	git("checkout", "-q", "-b", "topic")
	require.NoError(t, os.WriteFile(filepath.Join(root, "pkg/a.go"), []byte("package pkg\nfunc Topic() {}\n"), 0o644))
	git("commit", "-q", "-am", "topic")
	git("checkout", "-q", "main")
	require.NoError(t, os.WriteFile(filepath.Join(root, "pkg/a.go"), []byte("package pkg\nfunc Main() {}\n"), 0o644))
	git("commit", "-q", "-am", "main")
	git("checkout", "-q", "topic")
	git("rebase", "main")

	at := ReadGuardCheckout(t.Context(), root)
	assert.Equal(t, types.OperationRebase, at.Operation)
	require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, at))
	x, err := ReadGuardIndex(cacheDir, root)
	require.NoError(t, err)
	assert.Equal(t, "a rebase is in progress", x.Stale())
	for _, kind := range guardKinds {
		assert.False(t, x.Fresh(kind), kind)
	}
}

// A rebase stopped on a pick that applied cleanly has no conflict to find, and the next
// pick still moves the tree.
func TestGuardIndexStaleDuringARebaseStoppedOnACleanPick(t *testing.T) {
	root, cacheDir, g, git := guardRepository(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "pkg/a.go"), []byte("package pkg\nfunc Two() {}\n"), 0o644))
	git("commit", "-q", "-am", "two")
	require.NoError(t, WriteGuardIndex(cacheDir, root, g, true, ReadGuardCheckout(t.Context(), root)))
	git("rebase", "--exec", "false", "HEAD~1")

	x, err := ReadGuardIndex(cacheDir, root)
	require.NoError(t, err)
	assert.Equal(t, "a rebase is in progress", x.Stale())
	for _, kind := range guardKinds {
		assert.False(t, x.Fresh(kind), kind)
	}
}
