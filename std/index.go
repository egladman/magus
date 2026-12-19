//go:build !wasm

package std

import (
	"context"
	"fmt"
	"strings"

	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/workspace/graph"
	"github.com/egladman/magus/types"
)

// symbolIndexWorkspace is the part of *magus.Magus magus\graph reads,
// recovered by assertion because std cannot import root magus.
type symbolIndexWorkspace interface {
	graph.Source
	FreshenSymbolIndexes(ctx context.Context, projects, languages []string) error
	CacheDir() string
}

// MagusSymbolIndexDigest backs magus\graph: a digest of the symbol index the
// graph members load, which a target writes as an output for index readers to key their
// cache on. It freshens declared indexes first, so a reader never has to depend on a
// workflow-specific graph-build step. It raises when the gap probe cannot run, since the
// digest would then claim completeness.
// languages and projects limit the freshen; empty is all.
// One evaluation computes the digest once per languages list, so every
// graph read sees the index as the evaluation began, as EvalOnce promises.
//
// optimization: one freshen and digest per languages list.
//
//	measured: BenchmarkGraphHandleReads -96.25% (benchstat, n=10).
//	trade-off: an evaluation never sees an index move it caused.
//	assumes: heldGraph compares digests within one evaluation.
func MagusSymbolIndexDigest(ctx context.Context, languages, projects []string) (types.SymbolIndexDigest, error) {
	once := types.EvalOnceFromContext(ctx)
	if once == nil {
		return symbolIndexDigest(ctx, languages, projects)
	}
	v, err := once.Do(fmt.Sprintf("symbol-index-digest:%s:%s", strings.Join(languages, ","), strings.Join(projects, ",")), func() (any, error) {
		return symbolIndexDigest(ctx, languages, projects)
	})
	if err != nil {
		return types.SymbolIndexDigest{}, err
	}
	d, _ := v.(types.SymbolIndexDigest)
	return d, nil
}

func symbolIndexDigest(ctx context.Context, languages, projects []string) (types.SymbolIndexDigest, error) {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return types.SymbolIndexDigest{}, errorNoWorkspace("graph")
	}
	w, ok := ws.(symbolIndexWorkspace)
	if !ok {
		return types.SymbolIndexDigest{}, fmt.Errorf("magus\\graph: this workspace has no knowledge graph")
	}
	if err := w.FreshenSymbolIndexes(ctx, projects, languages); err != nil {
		return types.SymbolIndexDigest{}, err
	}
	// The build writes the shards the digest reads. It runs on a fresh
	// EvalOnce, since a graph this evaluation built before the freshen
	// predates the shards the freshen moved.
	build := types.WithEvalOnce(ctx)
	defer types.EvalOnceFromContext(build).End()
	if _, err := w.KnowledgeGraph(build, types.GraphRequest{}); err != nil {
		return types.SymbolIndexDigest{}, err
	}
	d, err := knowledge.NewStore(w.CacheDir(), true, 0, nil, nil).SymbolIndexDigest()
	if err != nil {
		return types.SymbolIndexDigest{}, err
	}
	gaps, probed := w.SymbolGaps(ctx)
	if !probed {
		return types.SymbolIndexDigest{}, fmt.Errorf("magus\\graph: could not probe which declared symbol indexes are missing")
	}
	d.Gaps = gaps
	d.Languages = languages
	return d, nil
}
