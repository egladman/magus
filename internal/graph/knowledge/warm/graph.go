package warm

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/file/watch"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/types"
)

// Graph coalesces builds and trusts cached answers only while a watcher can invalidate them.
type Graph struct {
	// Refresh must reach the shard builder as well as the in-memory cache.
	rebuild func(ctx context.Context, refresh bool) (*knowledge.Graph, error)
	log     *slog.Logger

	buildMu sync.Mutex // serializes rebuilds so concurrent misses build once

	reload chan struct{} // capacity 1: a pending background rebuild absorbs every request behind it
	settle time.Duration // quiet time after the last invalidation before the background rebuild

	mu       sync.RWMutex // guards the fields below
	graph    *knowledge.Graph
	valid    bool   // graph is populated and fresh (a watcher is invalidating it)
	watching bool   // a watcher is active; only then is the cache trusted
	gen      uint64 // bumped on every invalidation, to catch a change landing mid-rebuild

	// symMu protects the merged graph and the identities of its base and symbol memo.
	symMu   sync.Mutex
	symBase *knowledge.Graph
	symMemo *types.SymbolIndexStatus
	symbols *knowledge.Graph
}

func New(rebuild func(context.Context, bool) (*knowledge.Graph, error), log *slog.Logger) *Graph {
	if log == nil {
		log = slog.Default()
	}
	return &Graph{rebuild: rebuild, log: log.With(attr.Component("magus")), reload: make(chan struct{}, 1), settle: reloadSettle}
}

// reloadSettle coalesces bursts of filesystem batches. Reads can still rebuild immediately.
const reloadSettle = 500 * time.Millisecond

// Get shares a fresh watched graph or rebuilds it under a single-flight lock.
func (w *Graph) Get(ctx context.Context, refresh bool) (*knowledge.Graph, error) {
	if !refresh {
		if g := w.cached(); g != nil {
			return g, nil
		}
	}

	// Miss (or refresh): rebuild under buildMu so concurrent misses coalesce.
	w.buildMu.Lock()
	defer w.buildMu.Unlock()
	if !refresh {
		if g := w.cached(); g != nil {
			return g, nil // another goroutine rebuilt under the lock
		}
	}

	// Compare generations to detect invalidation while the builder runs.
	w.mu.RLock()
	startGen, watching := w.gen, w.watching
	w.mu.RUnlock()

	g, err := w.rebuild(ctx, refresh)
	if err != nil {
		return nil, err
	}

	w.mu.Lock()
	if watching && w.gen == startGen {
		// No change landed mid-build and a watcher can invalidate: trust the cache.
		w.graph, w.valid = g, true
	} else {
		// An unwatched or invalidated build can serve its caller only.
		w.graph, w.valid = nil, false
	}
	w.mu.Unlock()
	return g, nil
}

// Healthy reports whether the watcher is running and its snapshot is valid.
func (w *Graph) Healthy() (watching, valid bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.watching, w.valid
}

// cached returns the warm graph if it is populated and known-fresh, else nil.
func (w *Graph) cached() *knowledge.Graph {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.watching && w.valid {
		return w.graph
	}
	return nil
}

// invalidate advances the generation so an older build cannot publish its result.
func (w *Graph) invalidate() {
	w.mu.Lock()
	w.valid, w.graph = false, nil
	w.gen++
	w.mu.Unlock()
	// Release the merged view so it cannot retain a stale base.
	w.symMu.Lock()
	w.symBase, w.symMemo, w.symbols = nil, nil, nil
	w.symMu.Unlock()
}

// SymbolGraph reuses the merged graph only while both the base and symbol memo match.
func (w *Graph) SymbolGraph(base *knowledge.Graph, memo *types.SymbolIndexStatus, merge func() (*knowledge.Graph, error)) (*knowledge.Graph, error) {
	w.symMu.Lock()
	defer w.symMu.Unlock()
	if w.symbols != nil && w.symBase == base && w.symMemo == memo {
		return w.symbols, nil
	}
	merged, err := merge()
	if err != nil {
		return nil, err
	}
	merged.MarkShared()
	w.symBase, w.symMemo, w.symbols = base, memo, merged
	return merged, nil
}

// requestReload schedules a rebuild without blocking the watcher.
func (w *Graph) requestReload() {
	select {
	case w.reload <- struct{}{}:
	default:
	}
}

// reloadLoop waits for a quiet interval before rebuilding.
func (w *Graph) reloadLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.reload:
		}
		timer := time.NewTimer(w.settle)
	settle:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-w.reload:
				timer.Reset(w.settle)
			case <-timer.C:
				break settle
			}
		}
		if _, err := w.Get(ctx, false); err != nil && ctx.Err() == nil {
			w.log.DebugContext(ctx, "background knowledge-graph rebuild failed; the next query rebuilds", attr.Error(err))
		}
	}
}

// Watch invalidates the cached graph on relevant edits. The returned function stops watching.
func (w *Graph) Watch(ctx context.Context, root string) (func(), error) {
	wctx, cancel := context.WithCancel(ctx)
	// Ignore cache writes so a rebuild cannot trigger itself.
	watcher, err := watch.New(wctx,
		watch.WithRoot(root),
		watch.WithIgnore(watch.BuiltinIgnore),
	)
	if err != nil {
		cancel()
		return nil, err
	}

	w.mu.Lock()
	w.watching = true
	w.mu.Unlock()

	go w.reloadLoop(wctx)
	w.requestReload()
	go w.follow(wctx, watcher)

	return cancel, nil
}

// follow discards the cached graph before requesting a background rebuild.
func (w *Graph) follow(ctx context.Context, watcher *watch.Watcher) {
	defer watcher.Close()
	defer w.stopWatching()
	for {
		select {
		case <-ctx.Done():
			return
		case batch, ok := <-watcher.Events():
			if !ok {
				w.log.WarnContext(ctx, "knowledge-graph watcher stopped; falling back to a cache-first rebuild per query")
				return
			}
			if graphRelevant(batch.Paths) {
				w.invalidate()
				w.requestReload()
			}
		}
	}
}

// stopWatching drops the snapshot when invalidation stops.
func (w *Graph) stopWatching() {
	w.mu.Lock()
	w.watching, w.valid, w.graph = false, false, nil
	w.mu.Unlock()
}

// graphRelevant selects changes to Buzz, documentation and workspace configuration.
func graphRelevant(paths []string) bool {
	for _, p := range paths {
		if strings.HasSuffix(p, ".buzz") || strings.HasSuffix(p, ".md") {
			return true
		}
		switch filepath.Base(p) {
		case "magus.yaml", "magus.yml", "magusfiles":
			return true
		}
	}
	return false
}
