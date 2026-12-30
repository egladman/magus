package magus

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// rootBuild and needsRootBuild give a project an edge to the root the only
// way one may spell it: a ctx.needs the load folds (MGS1061).
const (
	rootBuild = `import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {}
`
	needsRootBuild = `import "magus";
import "project/.." as workspace;
export fun build(ctx: magus\Context, args: [str]) > void { ctx.needs(workspace.build); }
`
)

func TestGraphFoldedReadAgainstBuildOrder(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.WriteTree(map[string]string{
		"magusfile.buzz":     buildAndGen,
		"web/magusfile.buzz": needsRootBuild,
	})
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithDependsOn("web"))
	reg.RegisterProject("web")
	ws, err := Inspect(t.Context(), w.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	g, err := ws.Graph()
	require.NoError(t, err)
	assert.Equal(t, types.ProjectGraph{
		Nodes:       []string{"web", "."},
		DependsOn:   map[string][]string{"web": nil, ".": {"web"}},
		BlastRadius: map[string]int{".": 2, "web": 2},
	}, g.View())
	assert.Equal(t, []string{".", "web"}, g.ReverseClosure([]string{"."}))
	result, err := ws.AffectedFromPaths(t.Context(), []string{"magusfile.buzz"})
	require.NoError(t, err)
	assert.Equal(t, []string{".", "web"}, result.Affected)
}

func TestRootMagusfileChangeDoesNotAffectPrerequisites(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.WriteTree(map[string]string{
		"magusfile.buzz":     rootBuild,
		"web/magusfile.buzz": rootBuild,
	})
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithDependsOn("web"))
	reg.RegisterProject("web")
	ws, err := Inspect(t.Context(), w.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	result, err := ws.AffectedFromPaths(t.Context(), []string{"magusfile.buzz"})
	require.NoError(t, err)
	assert.Equal(t, []string{"."}, result.Affected)
}

func TestComposeGraph(t *testing.T) {
	// A workspace named "magus" so the root display reads as "magus" rather
	// than as the temp dir's auto-generated basename.
	root := filepath.Join(t.TempDir(), "magus")
	require.NoError(t, os.MkdirAll(root, 0o755))
	canonicalRoot, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)
	for path, src := range map[string]string{".": rootBuild, "api": needsRootBuild, "docs": ""} {
		dir := filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), []byte(src), 0o644))
	}
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".")
	reg.RegisterProject("api")
	reg.RegisterProject("docs", WithDependsOn("api"))

	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	graph, err := ws.Graph()
	require.NoError(t, err)

	out := ComposeGraph(ws, WithGraphInput(graph), WithComposeRoots("."))
	assert.Equal(t, types.GraphOutput{
		Direction: "downstream",
		Roots:     []string{"."},
		Nodes: []types.Node{{
			Path:        ".",
			Name:        "magus",
			Children:    []string{},
			Dir:         canonicalRoot,
			BlastRadius: 3,
		}},
	}, out)

	upstream := ComposeGraph(ws, WithUpstream(), WithComposeRoots("api"))
	assert.Equal(t, types.GraphOutput{
		Direction: "upstream",
		Roots:     []string{"api"},
		Nodes: []types.Node{{
			Path:     "api",
			Name:     "api",
			Children: []string{"docs"},
			Dir:      filepath.Join(canonicalRoot, "api"),
		}},
	}, upstream)
}
