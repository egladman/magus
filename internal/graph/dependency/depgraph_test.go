package dependency

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// workspace builds a *types.Workspace from a spec: each entry is
// [path, dep1, dep2, ...]. Deps that name a path not in the spec are left as-is
// (so callers can exercise the unregistered-dep path).
func workspace(entries ...[]string) *types.Workspace {
	projects := make(map[string]*types.Project, len(entries))
	for _, e := range entries {
		projects[e[0]] = &types.Project{Path: e[0], DependsOn: e[1:]}
	}
	return &types.Workspace{Root: "/repo", Projects: projects}
}

// buildChain builds the diamond-free chain app -> lib -> core and returns the
// resolved graph. It is the fixture most facade tests share.
func buildChain(t *testing.T) *types.Graph {
	t.Helper()
	g, err := Build(workspace(
		[]string{"app", "lib"},
		[]string{"lib", "core"},
		[]string{"core"},
	))
	require.NoError(t, err)
	require.NotNil(t, g)
	return g
}

func TestBuild_ResolvesFacade(t *testing.T) {
	g := buildChain(t)

	// Nodes: the full node set, order-independent.
	assert.ElementsMatch(t, []string{"app", "lib", "core"}, g.Nodes())

	// Successors are direct dependencies; predecessors are direct dependents.
	assert.Equal(t, []string{"lib"}, g.Successors("app"))
	assert.Equal(t, []string{"core"}, g.Successors("lib"))
	assert.Empty(t, g.Successors("core"))
	assert.Equal(t, []string{"lib"}, g.Predecessors("core"))
	assert.Equal(t, []string{"app"}, g.Predecessors("lib"))
	assert.Empty(t, g.Predecessors("app"))
}

func TestBuild_TopoSortDepsBeforeDependents(t *testing.T) {
	g := buildChain(t)
	order := g.TopoSort()
	require.ElementsMatch(t, []string{"app", "lib", "core"}, order)

	// Kahn order starts from the in-degree-zero root (app depends on lib depends
	// on core), so a project sorts ahead of the dependencies it points at.
	assert.Less(t, slices.Index(order, "app"), slices.Index(order, "lib"), "app before lib")
	assert.Less(t, slices.Index(order, "lib"), slices.Index(order, "core"), "lib before core")
}

func TestBuild_ReverseClosure(t *testing.T) {
	g := buildChain(t)
	// Everything that transitively depends on core, seed included.
	assert.ElementsMatch(t, []string{"app", "lib", "core"}, g.ReverseClosure([]string{"core"}))
	// A leaf dependent has only itself.
	assert.ElementsMatch(t, []string{"app"}, g.ReverseClosure([]string{"app"}))
	// Unknown seeds are dropped rather than erroring.
	assert.Empty(t, g.ReverseClosure([]string{"nope"}))
}

func TestBuild_PathsFromSeeds(t *testing.T) {
	g := buildChain(t)
	paths := g.PathsFromSeeds([]string{"core"}, "app")
	require.Len(t, paths, 1)
	assert.Equal(t, types.AffectedPath{
		Seed:  "core",
		Chain: []string{"core", "lib", "app"},
	}, paths[0])

	// A target that is not in the graph yields no paths.
	assert.Empty(t, g.PathsFromSeeds([]string{"core"}, "ghost"))
}

func TestBuild_BlastRadius(t *testing.T) {
	g := buildChain(t)
	br := g.BlastRadius()
	// Every node is present.
	assert.ElementsMatch(t, []string{"app", "lib", "core"}, slices.Collect(maps.Keys(br)))
	// core sits deepest, so a change to it has the widest blast radius.
	assert.Greater(t, br["core"], br["app"])
	assert.GreaterOrEqual(t, br["core"], br["lib"])
}

func TestBuild_NearCyclesDetectsBackEdge(t *testing.T) {
	g := buildChain(t)
	// app -> lib -> core; adding core -> app would close a length-3 cycle.
	ncs := g.NearCycles(context.Background(), 3)
	found := false
	for _, nc := range ncs {
		if nc.From == "core" && nc.To == "app" {
			found = true
		}
	}
	assert.True(t, found, "expected a near-cycle from core to app, got %+v", ncs)
}

func TestBuild_UnregisteredDepSuggestsNearest(t *testing.T) {
	// "libx" is one edit from the real project "lib".
	_, err := Build(workspace(
		[]string{"app", "libx"},
		[]string{"lib"},
	))
	require.Error(t, err)

	var depErr *types.UnregisteredDepError
	require.ErrorAs(t, err, &depErr)
	require.Len(t, depErr.Missing, 1)
	assert.Equal(t, types.UnregisteredDep{
		Consumer:   "app",
		Dep:        "libx",
		DidYouMean: "lib",
	}, depErr.Missing[0])
}

func TestBuild_FoldedCycle(t *testing.T) {
	for _, size := range []int{4, closureThreshold} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			w := workspace(
				[]string{"app", "lib"},
				[]string{"lib", "core"},
				[]string{"core", "lib", "base"},
				[]string{"base"},
			)
			for i := 4; i < size; i++ {
				path := fmt.Sprint(i)
				w.Projects[path] = &types.Project{Path: path}
			}
			w.ImpactOnly = map[string][]string{"core": {"lib"}}
			g, err := Build(w)
			require.NoError(t, err)
			assert.Equal(t, []string{"base"}, g.Successors("core"))
			assert.Equal(t, []string{"app"}, g.Predecessors("lib"))
			assert.Equal(t, []string{"app", "core", "lib"}, g.ReverseClosure([]string{"lib"}))
			assert.Equal(t, []string{"app", "base", "core", "lib"}, g.ReverseClosure([]string{"base"}))
			assert.Equal(t, []types.AffectedPath{
				{Seed: "lib", Chain: []string{"lib", "core"}},
			}, g.PathsFromSeeds([]string{"lib"}, "core"))
			radius := g.BlastRadius()
			assert.Equal(t, 3, radius["lib"])
			assert.Equal(t, 3, radius["core"])
			assert.Equal(t, 4, radius["base"])
			assert.Equal(t, 1, radius["app"])
		})
	}
}

func BenchmarkImpactCycle(b *testing.B) {
	builder := New()
	for i := range closureThreshold {
		builder.AddNode(fmt.Sprint(i))
	}
	for i := range closureThreshold {
		require.NoError(b, builder.AddEdge(ID(i), ID((i+1)%closureThreshold)))
	}
	g, err := builder.build(&buildCfg{obs: types.NoopObserver{}, allowCycles: true})
	require.NoError(b, err)
	b.ReportAllocs()
	for b.Loop() {
		buildClosure(g)
	}
}

func TestBuild_CycleFails(t *testing.T) {
	_, err := Build(workspace(
		[]string{"a", "b"},
		[]string{"b", "a"},
	))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCycle)
}

func TestBuild_EmptyWorkspace(t *testing.T) {
	g, err := Build(workspace())
	require.NoError(t, err)
	assert.Empty(t, g.Nodes())
	assert.Empty(t, g.TopoSort())
}

// BenchmarkGraph measures the cost of building the dependency DAG from
// a Workspace. Edges are added so that the last project depends on the first,
// forming a wide fan (no cycle).
func BenchmarkGraph(b *testing.B) {
	for _, n := range []int{10, 50, 100} {
		n := n
		b.Run(fmt.Sprintf("projects=%d", n), func(b *testing.B) {
			// Build workspace manually to avoid filesystem cost per iteration.
			ws := &types.Workspace{
				Root:     b.TempDir(),
				Projects: make(map[string]*types.Project, n),
			}
			paths := make([]string, n)
			for i := range n {
				p := fmt.Sprintf("svc%02d", i)
				paths[i] = p
				ws.Projects[p] = &types.Project{Path: p}
			}
			// Make a linear chain: svc01 → svc00, svc02 → svc01, …
			for i := 1; i < n; i++ {
				ws.Projects[paths[i]].DependsOn = []string{paths[i-1]}
			}

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, err := Build(ws)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
