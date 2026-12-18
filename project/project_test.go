package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

func init() {
	// Register a minimal magusfile-spell stand-in so hasMarker can find
	// magusfile.tl and magusfiles/*.tl during project discovery in these tests.
	// The real "magusfile" spell lives in internal/interp and can't be imported
	// here (cycle).
	DefaultSpellRegistry().RegisterSpell(spell.New(
		"magusfile",
		spell.Options{Sources: []string{"magusfile.tl"}},
		spell.WithDeclarationFiles("magusfile.tl"),
		spell.WithDeclarationDirGlobs("magusfiles/*.tl"),
	))
}

// touch writes content (often empty) to <root>/<rel>, creating the
// parent directory tree as needed.
func touch(t *testing.T, root, rel, content string) {
	t.Helper()
	abs := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
	require.NoError(t, os.WriteFile(abs, []byte(content), 0o644))
}

// TestSingleGoProject discovers one project at the workspace root.
func TestSingleGoProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "magusfile.tl", "")

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	projects := ws.All()
	require.Len(t, projects, 1)
	want := types.Project{
		Path:   ".",
		Dir:    ws.Root, // symlink-resolved by Inspect
		Origin: types.OriginMagusfile,
	}
	assert.Equal(t, want, *projects[0])
}

// TestNestedProjects discovers projects in subdirectories.
func TestNestedProjects(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "magusfile.tl", "")
	touch(t, root, "api/magusfile.tl", "")
	touch(t, root, "web/studio/magusfile.tl", "")

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	got := make([]string, 0, len(ws.Projects))
	for path := range ws.Projects {
		got = append(got, path)
	}
	slices.Sort(got)
	assert.Equal(t, []string{".", "api", "web/studio"}, got)
}

// TestSkipDirs verifies that known skip directories are not descended.
func TestSkipDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "magusfile.tl", "")
	for _, skipped := range []string{
		"vendor/sub/magusfile.tl",
		"node_modules/pkg/magusfile.tl",
		"target/release/magusfile.tl",
		".git/hooks/magusfile.tl",
		".magus/manifests/magusfile.tl",
	} {
		touch(t, root, skipped, "")
	}

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	require.Len(t, ws.All(), 1, "skip dirs must not produce projects")
	assert.Equal(t, ".", ws.All()[0].Path)
}

// TestScopeFromCwd returns the innermost project for a path inside a
// project subtree.
func TestScopeFromCwd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "magusfile.tl", "")
	touch(t, root, "api/magusfile.tl", "")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "api", "internal", "store"), 0o755))

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	p, ok := Where(ws, filepath.Join(root, "api", "internal", "store"))
	require.True(t, ok, "ScopeFromCwd: not found")
	assert.Equal(t, "api", p.Path)
}

// TestScopeFromCwdAtRoot returns false when cwd is the workspace root
// — the root "." project should not be returned as a cwd-scope match.
func TestScopeFromCwdAtRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "magusfile.tl", "")

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	_, ok := Where(ws, root)
	assert.False(t, ok, "workspace root must not be returned as a cwd-scope project")
}

// TestProjectPathSlashes verifies that paths always use forward
// slashes regardless of host OS.
func TestProjectPathSlashes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "web/studio/magusfile.tl", "")

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	p := ws.Get("web/studio")
	require.NotNil(t, p, "web/studio not discovered")
	assert.Equal(t, "web/studio", p.Path)
}

// TestUnderPath narrows projects by path prefix.
func TestUnderPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "extensions/a/magusfile.tl", "")
	touch(t, root, "extensions/b/magusfile.tl", "")
	touch(t, root, "api/magusfile.tl", "")
	touch(t, root, "magusfile.tl", "")

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	matches := ws.UnderPath("extensions/")
	got := make([]string, 0, len(matches))
	for _, p := range matches {
		got = append(got, p.Path)
	}
	slices.Sort(got)
	assert.Equal(t, []string{"extensions/a", "extensions/b"}, got)
}

// TestMagusfileTlIsTheOnlyFileMarker verifies that magusfile.tl is the only
// recognised project marker; legacy .go forms are not.
func TestMagusfileTlIsTheOnlyFileMarker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "magusfile.tl", "")
	touch(t, root, "tools/modern/magusfile.tl", "")
	// legacy forms must NOT be recognised
	touch(t, root, "tools/go-form/magusfile.go", "")
	touch(t, root, "tools/mage/magefile.go", "")

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	got := make([]string, 0, len(ws.Projects))
	for path := range ws.Projects {
		got = append(got, path)
	}
	slices.Sort(got)
	assert.Equal(t, []string{".", "tools/modern"}, got)
}

// TestMagusFilesDirMarker verifies that a magusfiles/ subdirectory with
// at least one .tl file marks its parent as a project.
func TestMagusFilesDirMarker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	touch(t, root, "magusfile.tl", "")
	touch(t, root, "tools/modern/magusfiles/build.tl", "")
	// legacy magefiles/ must NOT be recognised
	touch(t, root, "tools/legacy/magefiles/build.go", "")
	// An empty magusfiles/ directory must NOT mark a parent.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "tools/empty/magusfiles"), 0o755))

	ws, err := Discover(context.Background(), root)
	require.NoError(t, err)
	got := make([]string, 0, len(ws.Projects))
	for path := range ws.Projects {
		got = append(got, path)
	}
	slices.Sort(got)
	assert.Equal(t, []string{".", "tools/modern"}, got)
}

// TestResolvedSpells verifies ResolvedSpells() compiles (BUG 2: Target param removed).
func TestResolvedSpells(t *testing.T) {
	t.Parallel()
	p := &types.Project{Path: "x"}
	assert.Nil(t, p.ResolvedSpells, "ResolvedSpells() should be nil before bind")
}

// TestRegisterSpellNilPanics verifies Register(nil) panics.
func TestRegisterSpellNilPanics(t *testing.T) {
	t.Parallel()
	assert.Panics(t, func() {
		DefaultSpellRegistry().RegisterSpell(nil)
	}, "Register(nil) did not panic")
}

// writeMarker creates a magusfile.tl marker under root/path and returns the dir.
func writeMarker(b *testing.B, root, relPath string) {
	b.Helper()
	dir := filepath.Join(root, filepath.FromSlash(relPath))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "magusfile.tl"), []byte(""), 0o644); err != nil {
		b.Fatal(err)
	}
}

// buildSyntheticWorkspace creates a tree with n projects under root.
func buildSyntheticWorkspace(b *testing.B, root string, n int) {
	b.Helper()
	for i := range n {
		writeMarker(b, root, fmt.Sprintf("svc%02d", i))
	}
}

// BenchmarkInspect measures the cost of walking a workspace directory tree
// and discovering project markers. Scales with workspace size.
func BenchmarkInspect(b *testing.B) {
	for _, n := range []int{10, 50, 100} {
		n := n
		b.Run(fmt.Sprintf("projects=%d", n), func(b *testing.B) {
			root := b.TempDir()
			buildSyntheticWorkspace(b, root, n)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, err := Discover(context.Background(), root)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// ExampleDiscover shows how to discover projects in a workspace root using
// the project package directly. Callers that want the full orchestrator
// (cache, telemetry, VCS integration) should use magus.Inspect instead.
func ExampleDiscover() {
	// Create a minimal workspace with two projects for illustration.
	root, err := os.MkdirTemp("", "magus-project-example-*")
	if err != nil {
		fmt.Println("setup error:", err)
		return
	}
	defer os.RemoveAll(root)

	for _, name := range []string{"api", "web"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Println("setup error:", err)
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "magusfile.tl"), []byte(""), 0o644); err != nil {
			fmt.Println("setup error:", err)
			return
		}
	}

	ws, err := Discover(context.Background(), root)
	if err != nil {
		fmt.Println("inspect error:", err)
		return
	}

	for _, p := range ws.All() {
		fmt.Println(p.Path)
	}
	// Output:
	// api
	// web
}

type PreFoldWorkspaceCacheSuite struct {
	suite.Suite
	root string
}

func TestPreFoldWorkspaceCacheSuite(t *testing.T) {
	suite.Run(t, new(PreFoldWorkspaceCacheSuite))
}

func (s *PreFoldWorkspaceCacheSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.Require().NoError(os.MkdirAll(filepath.Join(s.root, ".magus"), 0o755))
}

func (s *PreFoldWorkspaceCacheSuite) plant(body string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, wsCacheFile), []byte(body), 0o600))
}

func (s *PreFoldWorkspaceCacheSuite) TestReadsVersionOneAsV1alpha1() {
	s.plant(`{"v":1,"projects":{"a":{"path":"a","dir":"a"}},"dir_mtimes":{}}`)
	c, ok := loadWSCache(s.root)
	s.Require().True(ok)
	s.Equal(cacheStamp(cacheAPIVersion), c.APIVersion)
	s.Contains(c.Projects, "a")
}

func (s *PreFoldWorkspaceCacheSuite) TestRefusesAnotherInteger() {
	s.plant(`{"v":2,"projects":{},"dir_mtimes":{}}`)
	_, ok := loadWSCache(s.root)
	s.False(ok)
}
