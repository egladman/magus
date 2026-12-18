package graph

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/embedtable"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/types"
)

// Source supplies graph snapshots and their symbol coverage.
type Source interface {
	KnowledgeGraph(ctx context.Context, req types.GraphRequest) (*knowledge.Graph, error)
	SymbolGaps(ctx context.Context) ([]types.KnowledgeSymbolGap, bool)
}

// FromContext shares reads within a single evaluation.
func FromContext(ctx context.Context, member string) (Source, error) { //nolint:ireturn // the workspace backing is chosen at runtime
	if err := types.WorkspaceBindingError(ctx); err != nil {
		return nil, err
	}
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return nil, fmt.Errorf("%s: missing workspace", member)
	}
	g, ok := ws.(Source)
	if !ok {
		return nil, fmt.Errorf("magus\\%s: this workspace has no knowledge graph", member)
	}
	if once := types.EvalOnceFromContext(ctx); once != nil && !once.Ended() {
		return onceGraphs{g: g, once: once}, nil
	}
	return g, nil
}

// onceGraphs answers every graph read of one evaluation from one build.
// So a diagram calling magus\graph().dir per box builds the graph once.
type onceGraphs struct {
	g    Source
	once *types.EvalOnce
}

// KnowledgeGraph shares one symbol merge across requests.
func (m onceGraphs) KnowledgeGraph(ctx context.Context, req types.GraphRequest) (*knowledge.Graph, error) {
	if req.Refresh {
		return m.g.KnowledgeGraph(ctx, req)
	}
	key := "graph"
	switch {
	case len(req.Symbols.Projects()) > 0:
		// A project scope keeps its own merge: widening it would load the shards it exists to skip.
		key = "graph+symbols:" + strings.Join(req.Symbols.Projects(), ",")
	case req.Symbols.Loaded():
		req.Symbols = types.AllSymbols
		key = "graph+symbols:"
	}

	return onceGraph(m.once, key, func() (*knowledge.Graph, error) { return m.g.KnowledgeGraph(ctx, req) })
}

func (m onceGraphs) SymbolGaps(ctx context.Context) ([]types.KnowledgeSymbolGap, bool) {
	type gaps struct {
		list   []types.KnowledgeSymbolGap
		probed bool
	}
	v, _ := m.once.Do("symbol-gaps", func() (any, error) {
		list, probed := m.g.SymbolGaps(ctx)
		return gaps{list, probed}, nil
	})
	got, _ := v.(gaps)
	return got.list, got.probed
}

func onceGraph(once *types.EvalOnce, key string, build func() (*knowledge.Graph, error)) (*knowledge.Graph, error) {
	v, err := once.Do(key, func() (any, error) { return build() })
	if err != nil {
		return nil, err
	}
	g, _ := v.(*knowledge.Graph)
	return g, nil
}

// NonNegative checks numeric graph options in a stable order.
func NonNegative(member string, opts map[string]int) error {
	for _, k := range slices.Sorted(maps.Keys(opts)) {
		if opts[k] < 0 {
			return fmt.Errorf("magus\\%s: %s must not be negative, got %d", member, k, opts[k])
		}
	}
	return nil
}

// QuerySelection orders eligible matches before paging.
func QuerySelection(ctx context.Context, query types.KnowledgeQuery, opts types.KnowledgeQueryOptions, order func([]types.KnowledgeMatch) error) (types.KnowledgeQueryOutput, error) {
	sel, err := knowledge.CompileQuery(query, opts)
	if err != nil {
		return types.KnowledgeQueryOutput{}, err
	}
	if err := ctx.Err(); err != nil {
		return types.KnowledgeQueryOutput{}, err
	}
	if opts.WithoutReader && len(opts.ReaderPaths) != 0 {
		return types.KnowledgeQueryOutput{}, errors.New("query: choose reader paths or disable the reader")
	}
	for _, p := range opts.ReaderPaths {
		if !fs.ValidPath(p) || strings.ContainsAny(p, "\\:") {
			return types.KnowledgeQueryOutput{}, fmt.Errorf("query: invalid workspace path %q", p)
		}
	}
	if err := NonNegative("query", map[string]int{"budget": opts.Budget, "limit": opts.Limit, "offset": opts.Offset}); err != nil {
		return types.KnowledgeQueryOutput{}, err
	}
	g, err := FromContext(ctx, "query")
	if err != nil {
		return types.KnowledgeQueryOutput{}, err
	}
	seeded := sel.SeedsSymbols()
	var req types.GraphRequest
	if seeded {
		req.Symbols = types.AllSymbols
	}
	kg, err := g.KnowledgeGraph(ctx, req)
	if err != nil {
		return types.KnowledgeQueryOutput{}, err
	}
	reader := slices.Clone(opts.ReaderPaths)
	var readerErr error
	if !opts.WithoutReader && len(reader) == 0 && sel.HasText() {
		reader, readerErr = readerContext(ctx, types.WorkspaceFromContext(ctx), kg.Root())
	}
	out, err := kg.QuerySelection(sel, order, opts.Budget, opts.Offset, opts.Limit, knowledge.RetrieveOptions{Reader: reader, Weights: knowledge.ShippedWeights(), Table: embedtable.Cached})
	if err != nil {
		return types.KnowledgeQueryOutput{}, err
	}
	if readerErr != nil {
		out.Ranking.Skipped = append(out.Ranking.Skipped, "reader: "+readerErr.Error())
	}
	// The verdict judges the whole match set, not the page, so every page states the
	// same coverage.
	cov := knowledge.Coverage{Seeded: seeded}
	if sel.NeedsCoverage(seeded) {
		cov.Gaps, cov.Probed = g.SymbolGaps(ctx)
	}
	out.Answer = sel.Answer(out.MatchCount > 0, cov)
	return out, nil
}
