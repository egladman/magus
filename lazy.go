package magus

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/readlog"
	"github.com/egladman/magus/types"
)

// LazyWorkspace is a workspace a knowledge read opens only when it must.
// Opening one evaluates every magusfile, which an answer from the stored graph
// never needs. Root is known without opening. A rebuild's Inspector calls open
// it, once, and every answer comes from the handle open returns.
type LazyWorkspace struct {
	root string
	open func(context.Context) (*Magus, error)

	once   sync.Once
	m      *Magus
	err    error
	opened atomic.Bool

	// walkOnce memoizes tree: a read's stamps and its coverage probe fold the
	// same walk, the bulk of a stored answer's cost.
	walkOnce sync.Once
	walk     *knowledge.TreeWalk

	// published holds a backing installed before the open. The *Magus gets it
	// when it exists, so a late open still restores evicted shards.
	published atomic.Pointer[knowledge.RemoteShards]
}

// NewLazyWorkspace returns a workspace rooted at root that open produces on first use.
// root is the resolved workspace root (see FindRoot), never an override to resolve.
func NewLazyWorkspace(root string, open func(context.Context) (*Magus, error)) *LazyWorkspace {
	return &LazyWorkspace{root: root, open: open}
}

// Root returns the workspace root without opening the workspace.
func (l *LazyWorkspace) Root() string { return l.root }

// Magus opens the workspace, once, and returns it; every later call returns the same
// handle or the same error. A failure is not retried: the caller that needed the model
// reports it, as an eager open would have at startup.
func (l *LazyWorkspace) Magus(ctx context.Context) (*Magus, error) {
	l.once.Do(func() {
		l.m, l.err = l.open(ctx)
		// opened is stored before published is read here, and usePublishedShards
		// reverses that order, so one side always sees the other.
		l.opened.Store(true)
		if l.err == nil && l.m != nil {
			if p := l.published.Load(); p != nil {
				l.m.publishedShards.Store(p)
			}
		}
	})
	return l.m, l.err
}

// Opened reports whether a call has opened the workspace yet, without opening it.
func (l *LazyWorkspace) Opened() bool { return l.opened.Load() }

// tree is this read's one walk of the workspace. The server answers many
// reads from one handle, so it holds no LazyWorkspace.
func (l *LazyWorkspace) tree() *knowledge.TreeWalk {
	l.walkOnce.Do(func() { l.walk = knowledge.WalkTree(l.root) })
	return l.walk
}

// usePublishedShards records r for the workspace, open or not.
func (l *LazyWorkspace) usePublishedShards(r knowledge.RemoteShards) {
	l.published.Store(&r)
	if l.opened.Load() && l.m != nil {
		l.m.publishedShards.Store(&r)
	}
}

// The types.Inspector methods, each call opening the workspace on first use. A failed open
// is every call's error.

// ListCharms opens the workspace on first use, then lists its charms.
func (l *LazyWorkspace) ListCharms(ctx context.Context) ([]types.CharmEntry, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListCharms(ctx)
}

// ListTargets opens the workspace on first use, then lists its targets.
func (l *LazyWorkspace) ListTargets(ctx context.Context) ([]types.TargetEntry, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return nil, err
	}
	return m.ListTargets(ctx)
}

// ListProjects opens the workspace on first use, then lists its declared projects.
func (l *LazyWorkspace) ListProjects(ctx context.Context) (types.ProjectsOutput, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return types.ProjectsOutput{}, err
	}
	return m.ListProjects(ctx)
}

// EvaluateProjects opens the workspace on first use, then resolves every project.
func (l *LazyWorkspace) EvaluateProjects(ctx context.Context) (types.EvaluatedProjectsOutput, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return types.EvaluatedProjectsOutput{}, err
	}
	return m.EvaluateProjects(ctx)
}

// EvaluateTarget opens the workspace on first use, then resolves one target.
func (l *LazyWorkspace) EvaluateTarget(ctx context.Context, t types.Target) ([]types.EvaluatedTarget, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return nil, err
	}
	return m.EvaluateTarget(ctx, t)
}

// ClassifyFiles opens the workspace on first use, then reports which project owns each path.
func (l *LazyWorkspace) ClassifyFiles(ctx context.Context, paths []string) ([]types.FileEntry, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return nil, err
	}
	return m.ClassifyFiles(ctx, paths)
}

// TargetGraph opens the workspace on first use, then reads its ctx.needs graph.
func (l *LazyWorkspace) TargetGraph(ctx context.Context) (types.TargetGraphOutput, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return types.TargetGraphOutput{}, err
	}
	return m.TargetGraph(ctx)
}

// Workspace opens the workspace on first use, then describes it under cfg.
func (l *LazyWorkspace) Workspace(ctx context.Context, cfg types.WorkspaceConfig) (types.WorkspaceEntry, error) {
	m, err := l.Magus(ctx)
	if err != nil {
		return types.WorkspaceEntry{}, err
	}
	return m.Workspace(ctx, cfg)
}

// lazyRemoteShards resolves the backing on the first shard read or write,
// so a read the stored shards answer never opens the workspace.
type lazyRemoteShards struct{ ws *LazyWorkspace }

func (r lazyRemoteShards) backing(ctx context.Context) (knowledge.RemoteShards, error) { //nolint:ireturn // the workspace backing is chosen at runtime
	m, err := r.ws.Magus(ctx)
	if err != nil {
		return nil, err
	}
	return remoteShards(m), nil
}

func (r lazyRemoteShards) GetShard(ctx context.Context, key string) (io.ReadCloser, error) {
	b, err := r.backing(ctx)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, knowledge.ErrShardMiss
	}
	return b.GetShard(ctx, key)
}

func (r lazyRemoteShards) PutShard(ctx context.Context, key string, body io.Reader) error {
	b, err := r.backing(ctx)
	if err != nil {
		return err
	}
	if b == nil {
		return nil // local-only, as a nil remote is: nothing to push to
	}
	return b.PutShard(ctx, key, body)
}

// recordedTargetPolicies answers an unopened lazy workspace's target policy from the store's
// record of its last evaluated sync, while the domain fast stamp holds. false sends the
// caller to open lw. When the store has none, it asks openedTargetPolicies.
func recordedTargetPolicies(ctx context.Context, lw *LazyWorkspace, cfg config.Config) (types.TargetPolicyIndex, bool) {
	store, fastDomain := recordedDomainStamp(ctx, lw, cfg)
	if ix, ok := store.TargetPolicies(fastDomain); ok {
		return ix, true
	}
	return openedTargetPolicies(ctx, lw, cfg)
}

// openedTargetPolicies answers from the record recordTargetPolicies left,
// while the domain fast stamp over its reads still matches the tree.
func openedTargetPolicies(ctx context.Context, lw *LazyWorkspace, cfg config.Config) (types.TargetPolicyIndex, bool) {
	cacheDir := resolveCacheDir(lw.root, cfg)
	rec, ok, err := knowledge.RecordedPolicies(cacheDir)
	if err != nil || !ok {
		return types.TargetPolicyIndex{}, false
	}
	if domainStamp(ctx, lw, cfg, cacheDir, rec.Reads) != rec.FastDomain {
		return types.TargetPolicyIndex{}, false
	}
	return rec.Policies, true
}

// recordTargetPolicies records what lw declares as target policy, opening it
// if it is not open yet. A later judgment then answers without the open.
func recordTargetPolicies(ctx context.Context, lw *LazyWorkspace, cfg config.Config) error {
	if cacheImmutable(cfg) {
		return errors.New("the cache is read-only, so no policy record is written")
	}
	// A nil log reads as no reads, which would stamp the record as if the
	// magusfile read nothing outside the tree.
	m := magusBehind(ctx, lw)
	if m == nil || m.loadReads == nil {
		return errors.New("the workspace carries no evaluation reads to record policy against")
	}
	reads := m.loadReads.Reads()
	cacheDir := resolveCacheDir(lw.root, cfg)
	stamp := domainStamp(ctx, lw, cfg, cacheDir, reads)
	if stamp == "" {
		return errors.New("the tree has no domain stamp to record policy against")
	}
	return knowledge.RecordTargetPolicies(ctx, cacheDir, knowledge.PolicyRecord{
		FastDomain: stamp, Reads: reads, Policies: targetPolicyIndexBehind(ctx, lw),
	})
}

// domainStamp is the domain fast stamp of lw's tree over reads.
func domainStamp(ctx context.Context, lw *LazyWorkspace, cfg config.Config, cacheDir string, reads readlog.Reads) string {
	want := []knowledge.ShardClass{knowledge.ClassDomain}
	return knowledgeFastStamps(ctx, cfg, lw.root, cacheDir, lw.tree(), want, reads, true)[knowledge.ClassDomain]
}

// targetPolicyIndexBehind is types.IndexTargetPolicies for the evaluation behind ws, and an index
// that lists no project, which the store records as nothing, when ws carries none.
func targetPolicyIndexBehind(ctx context.Context, ws types.Inspector) types.TargetPolicyIndex {
	m := magusBehind(ctx, ws)
	if m == nil {
		return types.TargetPolicyIndex{}
	}
	return types.IndexTargetPolicies(m)
}

// recordedDomainStamp is lw's knowledge store, opened read-only, and the domain fast stamp
// of lw's tree over the reads that store last recorded. Every record beside the domain
// stamp is checked with this pair.
func recordedDomainStamp(ctx context.Context, lw *LazyWorkspace, cfg config.Config) (*knowledge.Store, string) {
	cacheDir := resolveCacheDir(lw.root, cfg)
	store := knowledge.NewStore(cacheDir, true, 0, nil, nil)
	reads, known := store.EvaluationReads()
	fast := knowledgeFastStamps(ctx, cfg, lw.root, cacheDir, lw.tree(), []knowledge.ShardClass{knowledge.ClassDomain}, reads, known)
	return store, fast[knowledge.ClassDomain]
}

// readRecordedTargetPolicies is recordedTargetPolicies for a ws that may be no lazy workspace, which
// has no record to answer from.
func readRecordedTargetPolicies(ctx context.Context, ws types.Inspector, cfg config.Config) (types.TargetPolicyIndex, bool) {
	lw, ok := ws.(*LazyWorkspace)
	if !ok {
		return types.TargetPolicyIndex{}, false
	}
	return recordedTargetPolicies(ctx, lw, cfg)
}

// writeTargetPolicyRecord is recordTargetPolicies for a ws that may be no
// lazy workspace, which has no tree to stamp the record against.
func writeTargetPolicyRecord(ctx context.Context, ws types.Inspector, cfg config.Config) error {
	lw, ok := ws.(*LazyWorkspace)
	if !ok {
		return errors.New("only a lazy workspace can record its target policy")
	}
	return recordTargetPolicies(ctx, lw, cfg)
}

// readRecordedStaleIndexes is recordedStaleIndexes for a ws that may be no lazy workspace.
func readRecordedStaleIndexes(ctx context.Context, ws types.Inspector, cfg config.Config) ([]types.KnowledgeStaleIndex, bool) {
	lw, ok := ws.(*LazyWorkspace)
	if !ok {
		return nil, false
	}
	return recordedStaleIndexes(ctx, lw, cfg)
}

// magusBehind returns ws's *Magus, opening a lazy one. Its evaluation holds
// the reads and freshness verdicts. nil for a test double.
func magusBehind(ctx context.Context, ws types.Inspector) *Magus {
	switch w := ws.(type) {
	case *Magus:
		return w
	case internals:
		return w.Magus
	case *LazyWorkspace:
		if m, err := w.Magus(ctx); err == nil {
			return m
		}
	}
	return nil
}

// evaluationReads returns what the evaluation behind ws read beyond the tree, and false
// when ws carries no evaluation to ask.
func evaluationReads(ctx context.Context, ws types.Inspector) (readlog.Reads, bool) {
	m := magusBehind(ctx, ws)
	if m == nil {
		return readlog.Reads{}, false
	}
	return m.loadReads.Reads(), true
}

// recordedSymbolIndexDeclarations answers an unopened workspace's indexes
// from the last evaluated sync while the domain fast stamp matches.
// false means the caller must open it.
func recordedSymbolIndexDeclarations(ctx context.Context, lw *LazyWorkspace, cfg config.Config) ([]knowledge.SymbolIndexDeclaration, bool) {
	store, fastDomain := recordedDomainStamp(ctx, lw, cfg)
	return store.SymbolIndexDeclarations(fastDomain)
}

// recordedStaleIndexes answers an unopened workspace's stale indexes from
// recorded verdicts. They hold while the domain fast stamp and each judged
// index's size and mtime match. false means open and judge.
func recordedStaleIndexes(ctx context.Context, lw *LazyWorkspace, cfg config.Config) ([]types.KnowledgeStaleIndex, bool) {
	decls, ok := recordedSymbolIndexDeclarations(ctx, lw, cfg)
	if !ok {
		return nil, false
	}
	var stale []types.KnowledgeStaleIndex
	for _, d := range decls {
		if d.Op == "" {
			// A knowledge.symbols override: magus never builds its index, so no evaluation
			// judges it and none ever will.
			continue
		}
		if d.Freshness == "" {
			return nil, false
		}
		info, err := os.Stat(d.Path)
		switch {
		case err != nil && d.Size == 0 && d.ModTime == 0:
			// Judged absent then, absent now: the verdict (not built) stands.
		case err != nil, info.Size() != d.Size, info.ModTime().UnixNano() != d.ModTime:
			return nil, false
		}
		if d.Freshness == string(types.SymbolIndexStale) {
			stale = append(stale, types.KnowledgeStaleIndex{Project: d.Project, Language: d.Language, Op: d.Op})
		}
	}
	slices.SortFunc(stale, types.CompareStaleIndexes)
	return stale, true
}

// usePublishedShards installs a read-only source for missing shards without fetching them.
func usePublishedShards(ws types.Inspector, r knowledge.RemoteShards) {
	switch w := ws.(type) {
	case *Magus:
		w.publishedShards.Store(&r)
	case internals:
		w.publishedShards.Store(&r)
	case *LazyWorkspace:
		w.usePublishedShards(r)
	}
}

// remoteShards returns ws's shard backing: a cache-backed *Magus's remote,
// then UsePublishedShards'. nil means local-only.
func remoteShards(ws types.Inspector) knowledge.RemoteShards { //nolint:ireturn // the workspace backing is chosen at runtime
	if lw, ok := ws.(*LazyWorkspace); ok {
		return lazyRemoteShards{lw}
	}
	if v, ok := ws.(internals); ok {
		ws = v.Magus
	}
	m, ok := ws.(*Magus)
	if !ok {
		return nil
	}
	var chain shardChain
	if m.cache != nil {
		if ns := m.cache.RemoteNamespace(knowledgeRemoteNamespace); ns != nil {
			chain = append(chain, remoteShardAdapter{ns})
		}
	}
	if p := m.publishedShards.Load(); p != nil {
		chain = append(chain, *p)
	}
	switch len(chain) {
	case 0:
		return nil
	case 1:
		return chain[0] // one backing answers for itself; the chain would only add a hop
	default:
		return chain
	}
}
