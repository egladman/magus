package magus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/readlog"
	"github.com/egladman/magus/internal/workspace/graph"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// lazyShards is a RemoteShards that records what reached it, so a test can tell which
// backing a lazyRemoteShards resolved.
type lazyShards struct {
	mu   sync.Mutex
	gets []string
	puts []string
}

func (s *lazyShards) GetShard(_ context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets = append(s.gets, key)
	return io.NopCloser(strings.NewReader("shard:" + key)), nil
}

func (s *lazyShards) PutShard(_ context.Context, key string, body io.Reader) error {
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts = append(s.puts, fmt.Sprintf("%s=%s", key, string(b)))
	return nil
}

// countingOpen is an open func over a real, empty workspace that counts its calls. An
// Inspect-constructed *Magus is cheap (no cache, no evaluation until asked), so the test
// exercises the real handle rather than a stand-in.
func countingOpen(t *testing.T) (string, func(context.Context) (*Magus, error), *int) {
	t.Helper()
	root := writeWorkspace(t, map[string]string{"magusfile.buzz": ""})
	opens := new(int)
	return root, func(ctx context.Context) (*Magus, error) {
		*opens++
		ws, err := Inspect(ctx, root, WithSpawnRule(tier.Ceiling))
		if err != nil {
			return nil, err
		}
		return ws.(*Magus), nil
	}, opens
}

func failingOpen(err error) (func(context.Context) (*Magus, error), *int) {
	opens := new(int)
	return func(context.Context) (*Magus, error) {
		*opens++
		return nil, err
	}, opens
}

func TestLazyWorkspaceReportsRootWithoutOpening(t *testing.T) {
	root, open, opens := countingOpen(t)
	lw := NewLazyWorkspace(root, open)

	assert.Equal(t, root, lw.Root())
	assert.False(t, lw.Opened())
	assert.Zero(t, *opens, "the stamps and the store need only the root, which an unopened read still has")
}

func TestLazyWorkspaceOpensExactlyOnceOnTheFirstInspectorCall(t *testing.T) {
	root, open, opens := countingOpen(t)
	lw := NewLazyWorkspace(root, open)
	ctx := context.Background()

	_, err := lw.ListProjects(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, *opens)
	assert.True(t, lw.Opened())

	_, err = lw.TargetGraph(ctx)
	require.NoError(t, err)
	_, err = lw.ListTargets(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, *opens, "every later call answers from the handle the first one opened")

	first, err := lw.Magus(ctx)
	require.NoError(t, err)
	second, err := lw.Magus(ctx)
	require.NoError(t, err)
	assert.Same(t, first, second)
	assert.Equal(t, 1, *opens)
}

func TestLazyWorkspaceOpensOnceUnderConcurrentFirstCalls(t *testing.T) {
	root, open, opens := countingOpen(t)
	lw := NewLazyWorkspace(root, open)

	var wg sync.WaitGroup
	handles := make([]*Magus, 8)
	for i := range handles {
		wg.Go(func() {
			m, err := lw.Magus(context.Background())
			assert.NoError(t, err)
			handles[i] = m
		})
	}
	wg.Wait()

	assert.Equal(t, 1, *opens)
	for _, m := range handles {
		assert.Same(t, handles[0], m)
	}
}

func TestLazyWorkspaceEveryInspectorMethodReturnsTheOpenError(t *testing.T) {
	boom := errors.New("workspace failed to load")
	open, opens := failingOpen(boom)
	lw := NewLazyWorkspace(t.TempDir(), open)
	ctx := context.Background()

	var errs []error
	collect := func(err error) { errs = append(errs, err) }
	_, err := lw.ListCharms(ctx)
	collect(err)
	_, err = lw.ListTargets(ctx)
	collect(err)
	_, err = lw.ListProjects(ctx)
	collect(err)
	_, err = lw.EvaluateProjects(ctx)
	collect(err)
	_, err = lw.EvaluateTarget(ctx, types.Target{})
	collect(err)
	_, err = lw.ClassifyFiles(ctx, []string{"a.go"})
	collect(err)
	_, err = lw.TargetGraph(ctx)
	collect(err)
	_, err = lw.Workspace(ctx, types.WorkspaceConfig{})
	collect(err)

	require.Len(t, errs, 8)
	for i, err := range errs {
		assert.ErrorIsf(t, err, boom, "Inspector call %d", i)
	}
	assert.Equal(t, 1, *opens, "a failed open is not retried: the caller reports it, as an eager open would have")
	assert.True(t, lw.Opened())
}

func TestLazyWorkspaceUsePublishedShardsBeforeOpenBacksTheOpenedMagus(t *testing.T) {
	root, open, opens := countingOpen(t)
	lw := NewLazyWorkspace(root, open)
	published := &lazyShards{}

	usePublishedShards(lw, published)
	assert.Zero(t, *opens, "installing a backing must not open the workspace")

	m, err := lw.Magus(context.Background())
	require.NoError(t, err)
	assert.Same(t, published, remoteShards(m), "a read that opens late still restores from the published graph")
}

func TestLazyWorkspaceUsePublishedShardsAfterOpenBacksTheOpenedMagus(t *testing.T) {
	root, open, _ := countingOpen(t)
	lw := NewLazyWorkspace(root, open)
	m, err := lw.Magus(context.Background())
	require.NoError(t, err)
	require.Nil(t, remoteShards(m), "an Inspect-constructed handle has no backing until one is installed")
	published := &lazyShards{}

	usePublishedShards(lw, published)

	assert.Same(t, published, remoteShards(m))
}

func TestLazyWorkspaceRemoteShardsIsLazyAndOpensNothing(t *testing.T) {
	root, open, opens := countingOpen(t)
	lw := NewLazyWorkspace(root, open)

	r := remoteShards(lw)

	assert.IsType(t, lazyRemoteShards{}, r)
	assert.Zero(t, *opens, "a read the stored shards answer never opens the workspace for its remote")
	assert.False(t, lw.Opened())
}

func TestLazyWorkspaceRemoteShardsOpenOnGetAndPutOnly(t *testing.T) {
	root, open, opens := countingOpen(t)
	lw := NewLazyWorkspace(root, open)
	published := &lazyShards{}
	usePublishedShards(lw, published)
	r := lazyRemoteShards{lw}
	ctx := context.Background()

	rc, err := r.GetShard(ctx, "k1")
	require.NoError(t, err)
	b, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, "shard:k1", string(b), "the read reached the backing the opened Magus carries")
	assert.Equal(t, 1, *opens)

	// The opened Magus has no cache, so the chain is only the published link.
	// Its write is whatever that backing does.
	require.NoError(t, r.PutShard(ctx, "k2", strings.NewReader("body")))
	assert.Equal(t, 1, *opens, "the second use reuses the open")
	// The fake's mutex is back at its zero value once both calls have returned.
	assert.Equal(t, &lazyShards{gets: []string{"k1"}, puts: []string{"k2=body"}}, published)
}

func TestLazyWorkspaceRemoteShardsWithNoBackingBehaveAsLocalOnly(t *testing.T) {
	root, open, opens := countingOpen(t)
	r := lazyRemoteShards{NewLazyWorkspace(root, open)}
	ctx := context.Background()

	_, err := r.GetShard(ctx, "k")
	assert.ErrorIs(t, err, knowledge.ErrShardMiss, "no remote is a miss, which the store answers by building locally")
	require.NoError(t, r.PutShard(ctx, "k", strings.NewReader("body")), "nothing to push to is not a failure")
	assert.Equal(t, 1, *opens)
}

func TestLazyWorkspaceRemoteShardsReturnTheOpenError(t *testing.T) {
	boom := errors.New("workspace failed to load")
	open, opens := failingOpen(boom)
	r := lazyRemoteShards{NewLazyWorkspace(t.TempDir(), open)}
	ctx := context.Background()

	_, err := r.GetShard(ctx, "k")
	assert.ErrorIs(t, err, boom)
	assert.ErrorIs(t, r.PutShard(ctx, "k", strings.NewReader("body")), boom)
	assert.Equal(t, 1, *opens)
}

const needsApprovalMagusfile = `import "magus";

magus\project({
    "targets": {
        "bench": {
            "skip_cache": "launches paid sessions",
            "needs_approval": "launches paid sessions",
        },
    },
});

export fun bench(ctx: magus\Context, args: [str]) > void {}

export fun lint(ctx: magus\Context, args: [str]) > void {}

export fun suite(ctx: magus\Context, args: [str]) > void {
    ctx.needs(bench, lint);
}
`

// syncedNeedsApprovalWorkspace is a workspace declaring bench needs_approval, composed by suite,
// whose knowledge store an evaluated read has synced.
func syncedNeedsApprovalWorkspace(tb testing.TB) *testkit.Workspace {
	tb.Helper()
	tb.Setenv("MAGUS_VCS_ENABLED", "false") // a temp dir no repository claims would otherwise ask git about one
	w := testkit.NewWorkspace(tb)
	w.Magusfile(needsApprovalMagusfile)
	ctx := context.Background()
	ws, err := Inspect(ctx, w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(tb, err)
	_, err = graph.Build(ctx, ws, w.Root(), config.Config{}, false, slog.New(slog.DiscardHandler))
	require.NoError(tb, err)
	return w
}

// unopenable is a lazy workspace that fails, and counts, every open: a recorded read must
// answer without one.
func unopenable(root string, opens *int) *LazyWorkspace {
	return NewLazyWorkspace(root, func(context.Context) (*Magus, error) {
		*opens++
		return nil, errors.New("a recorded read must not open the workspace")
	})
}

// TestRecordedNeedsApprovalAnswersOnlyWhileTheSourcesHold drives the record end to end. An
// evaluated read records what the workspace declares, and a read that never opens it
// answers from that while the sources hold. Every case the record cannot vouch for sends
// the caller to the workspace.
func TestRecordedNeedsApprovalAnswersOnlyWhileTheSourcesHold(t *testing.T) {
	ctx := context.Background()
	w := syncedNeedsApprovalWorkspace(t)
	root := w.Root()
	cfg := config.Config{}
	opens := 0

	got, ok := graph.RecordedTargetPolicies(ctx, unopenable(root, &opens), cfg)
	require.True(t, ok, "the sync recorded the targets and nothing has moved since")
	assert.Equal(t, types.TargetPolicyIndex{
		Projects: []string{"."},
		Targets: []types.TargetPolicy{{
			TargetRef:     types.TargetRef{Project: ".", Target: "bench"},
			NeedsApproval: true,
			Reason:        "launches paid sessions",
			SkipCache:     true,
			ReachedBy:     []types.TargetRef{{Project: ".", Target: "suite"}},
		}},
		Declared: []types.DeclaredProject{{
			Path: ".", Sources: []types.Glob{{Pattern: "magusfile.buzz"}}, Magusfile: []string{"bench", "lint", "suite"},
		}},
	}, got, "the record is what the evaluation declares")

	w.Magusfile(needsApprovalMagusfile + "\nexport fun extra(ctx: magus\\Context, args: [str]) > void {}\n")
	_, ok = graph.RecordedTargetPolicies(ctx, unopenable(root, &opens), cfg)
	assert.False(t, ok, "an edited magusfile moves the domain fast stamp: a stale record is never an answer")

	_, ok = graph.RecordedTargetPolicies(ctx, unopenable(t.TempDir(), &opens), cfg)
	assert.False(t, ok, "a workspace with no store has nothing recorded")
	assert.Zero(t, opens, "RecordedTargetPolicies never opens; the caller decides")
}

// TestAnOpenRecordsWhatNoSyncDid drives the guard's record: a workspace no
// sync reached answers after one open records it, until its sources move.
func TestAnOpenRecordsWhatNoSyncDid(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "false")
	ctx := context.Background()
	w := testkit.NewWorkspace(t)
	w.Magusfile(needsApprovalMagusfile)
	root := w.Root()
	cfg := config.Config{}
	opens := 0

	_, ok := graph.RecordedTargetPolicies(ctx, unopenable(root, &opens), cfg)
	require.False(t, ok, "no sync and no open has recorded anything")

	opened := NewLazyWorkspace(root, func(ctx context.Context) (*Magus, error) {
		ws, err := Inspect(ctx, root, WithSpawnRule(tier.Ceiling))
		if err != nil {
			return nil, err
		}
		m, ok := ws.(*Magus)
		require.True(t, ok, "Inspect opens a *Magus")
		return m, nil
	})
	require.NoError(t, graph.RecordTargetPolicies(ctx, opened, cfg))

	got, ok := graph.RecordedTargetPolicies(ctx, unopenable(root, &opens), cfg)
	require.True(t, ok, "the open's record answers while nothing has moved")
	assert.Equal(t, types.TargetPolicyIndex{
		Projects: []string{"."},
		Targets: []types.TargetPolicy{{
			TargetRef:     types.TargetRef{Project: ".", Target: "bench"},
			NeedsApproval: true,
			Reason:        "launches paid sessions",
			SkipCache:     true,
			ReachedBy:     []types.TargetRef{{Project: ".", Target: "suite"}},
		}},
		Declared: []types.DeclaredProject{{
			Path:      ".",
			Sources:   []types.Glob{{Pattern: "magusfile.buzz"}},
			Magusfile: []string{"bench", "lint", "suite"},
		}},
	}, got)

	w.Magusfile(needsApprovalMagusfile + "\nexport fun extra(ctx: magus\\Context, args: [str]) > void {}\n")
	_, ok = graph.RecordedTargetPolicies(ctx, unopenable(root, &opens), cfg)
	assert.False(t, ok, "an edited magusfile moves the stamp the record was written under")
	assert.Zero(t, opens)
}

// TestRecordedNeedsApprovalIgnoresAManifestThatNeverRecordedIt pins the upgrade case: a store a
// binary from before the record wrote matches on its stamps but vouches for nothing.
func TestRecordedNeedsApprovalIgnoresAManifestThatNeverRecordedIt(t *testing.T) {
	ctx := context.Background()
	w := syncedNeedsApprovalWorkspace(t)
	path := filepath.Join(w.Root(), ".magus", "knowledge", "manifest.json")
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var man map[string]any
	require.NoError(t, json.Unmarshal(b, &man))
	require.Equal(t, true, man["target_policies_known"], "the sync recorded it")
	// What a magus from before the target-policy record wrote: the needs_approval keys alone.
	man["needs_approval"], man["needs_approval_known"] = man["target_policies"], true
	delete(man, "target_policies")
	delete(man, "target_policies_known")
	b, err = json.Marshal(man)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, b, 0o644))

	opens := 0
	_, ok := graph.RecordedTargetPolicies(ctx, unopenable(w.Root(), &opens), config.Config{})
	assert.False(t, ok)
	assert.Zero(t, opens)
}

// BenchmarkNeedsApprovalRead compares what a hook pays to learn the needs_approval targets.
// The recorded read, over a fresh process's view of the tree, runs against the evaluated
// open it replaces.
func BenchmarkNeedsApprovalRead(b *testing.B) {
	ctx := context.Background()
	root := syncedNeedsApprovalWorkspace(b).Root()
	b.Run("recorded", func(b *testing.B) {
		opens := 0
		for b.Loop() {
			if _, ok := graph.RecordedTargetPolicies(ctx, unopenable(root, &opens), config.Config{}); !ok {
				b.Fatal("the record went stale under the benchmark")
			}
		}
	})
	b.Run("inspect", func(b *testing.B) {
		for b.Loop() {
			ws, err := Inspect(ctx, root, WithSpawnRule(tier.Ceiling))
			if err != nil {
				b.Fatal(err)
			}
			found := 0
			for _, p := range ws.All() {
				for _, pol := range p.TargetPolicies {
					if pol.NeedsApproval {
						found++
					}
				}
			}
			if found != 1 {
				b.Fatalf("the open found %d needs_approval targets, want 1", found)
			}
		}
	})
}

// TestRecordedStaleIndexesAnswerWhileTheirEvidenceHolds pins that an unopened
// read reports the recorded stale indexes only while the sources and index
// files are unchanged.
func TestRecordedStaleIndexesAnswerWhileTheirEvidenceHolds(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "false") // see TestKnowledgeFastStampsFoldWhatTheEvaluationRead
	w := testkit.NewWorkspace(t)
	root := w.Root()
	cacheDir := filepath.Join(t.TempDir(), "cache")
	w.Magusfile("// empty\n")
	settled := time.Now().Add(-time.Hour)
	index := filepath.Join(cacheDir, "symbols", "a", "index.scip")
	require.NoError(t, os.MkdirAll(filepath.Dir(index), 0o755))
	require.NoError(t, os.WriteFile(index, []byte("scip"), 0o644))
	require.NoError(t, os.Chtimes(index, settled, settled))
	info, err := os.Stat(index)
	require.NoError(t, err)

	// The read resolves the cache dir from the configuration, as the CLI does, so the
	// configuration must name the store this test builds.
	cfg := config.Config{Cache: config.Cache{Dir: cacheDir}}
	reads := readlog.Reads{}
	decls := []knowledge.SymbolIndexDeclaration{
		{Project: "pkg/a", Dir: filepath.Join(root, "pkg/a"), Op: "scip", Language: "go", Path: index,
			Freshness: string(types.SymbolIndexStale), Size: info.Size(), ModTime: info.ModTime().UnixNano()},
		{Project: "pkg/b", Dir: filepath.Join(root, "pkg/b"), Op: "scip", Language: "go", Path: filepath.Join(cacheDir, "symbols", "b", "index.scip"),
			Freshness: string(types.SymbolIndexNotBuilt)},
		// An override no evaluation judges: it neither counts as stale nor sends a read
		// back to the workspace for want of a verdict.
		{Project: "pkg/c", Dir: filepath.Join(root, "pkg/c"), Language: "go", Path: filepath.Join(root, "build", "c.scip")},
	}
	// The sync an evaluating read performs, with what it records: the declarations with
	// their verdicts, the reads, and fast stamps over them.
	ctx := context.Background()
	in := knowledge.Inputs{
		Graph:   types.TargetGraphOutput{Projects: []types.TargetGraphProject{{Path: "pkg/a"}, {Path: "pkg/b"}}},
		Root:    root,
		Indexes: decls,
		Reads:   &reads,
	}
	_, err = knowledge.Ensure(ctx, cacheDir, knowledge.BuildOptions{
		Root: root,
		FastStampsFunc: func(ctx context.Context, reads readlog.Reads, known bool) knowledge.Stamps {
			return knowledgeFastStamps(ctx, cfg, root, cacheDir, knowledge.WalkTree(root), knowledge.DefaultClasses, reads, known)
		},
		StampsFunc: func(context.Context) (knowledge.Stamps, error) {
			return knowledge.Stamps{knowledge.ClassDomain: "v1", knowledge.ClassRuntime: "v1"}, nil
		},
	}, knowledge.DefaultClasses, func([]knowledge.ShardClass) (knowledge.Inputs, error) { return in, nil }, nil)
	require.NoError(t, err)

	opens := 0
	lw := NewLazyWorkspace(root, func(context.Context) (*Magus, error) {
		opens++
		return nil, errors.New("a fast read must not open the workspace")
	})
	stale, ok := recordedStaleIndexes(ctx, lw, cfg)
	require.True(t, ok, "the recorded verdicts hold: sources and index files are as they were")
	assert.Equal(t, []types.KnowledgeStaleIndex{{Project: "pkg/a", Language: "go", Op: "scip"}}, stale,
		"the index, with the language that says which of a project's indexes it is")
	assert.Equal(t, 0, opens)

	// A rebuilt index voids the verdict.
	require.NoError(t, os.WriteFile(index, []byte("scip, rebuilt"), 0o644))
	_, ok = recordedStaleIndexes(ctx, lw, cfg)
	assert.False(t, ok, "a changed index file sends the read back to the workspace")
	require.NoError(t, os.Chtimes(index, settled, settled))
	require.NoError(t, os.WriteFile(index, []byte("scip"), 0o644))
	require.NoError(t, os.Chtimes(index, settled, settled))
	_, ok = recordedStaleIndexes(ctx, lw, cfg)
	require.True(t, ok, "restored, the verdict holds again")

	// An edited source moves the domain fast stamp. A LazyWorkspace walks the
	// tree once, so the next read holds a new one.
	before := fastStampsOver(t, root, cacheDir, reads, true)
	w.Magusfile("// edited\n")
	require.NotEqual(t, before, fastStampsOver(t, root, cacheDir, reads, true), "an edited source moves the domain fast stamp")
	next := NewLazyWorkspace(root, func(context.Context) (*Magus, error) {
		opens++
		return nil, errors.New("a fast read must not open the workspace")
	})
	_, ok = recordedStaleIndexes(ctx, next, cfg)
	assert.False(t, ok, "changed sources send the read back to the workspace")
	assert.Equal(t, 0, opens, "RecordedStaleIndexes itself never opens; the caller decides")
}
