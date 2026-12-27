package graph

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/embedtable"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/interactive"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/libs/embed"
	"github.com/egladman/magus/libs/oci"
	"github.com/egladman/magus/types"
)

// ReadWorkspace exposes the root and inspection data needed to rebuild a stale graph.
type ReadWorkspace interface {
	types.Inspector
	Root() string
}

// CoverageFunc says what the symbol layer covers for a read of input, as
// Reads.Measure does.
type CoverageFunc func(input string, seeded bool) knowledge.Coverage

// Reads keeps the workspace lazy until a stored graph cannot answer a request.
type Reads struct {
	// Measure is the symbol coverage of ws under cfg for a read of input.
	Measure func(ctx context.Context, ws ReadWorkspace, cfg config.Config, input string, seeded bool) knowledge.Coverage
	// Full opens a lazy workspace for operations that need the whole tree.
	Full func(ctx context.Context, ws ReadWorkspace) (types.WorkspaceRepository, error)
}

// MeasuredCoverage measures ws under cfg afresh on every call, as a single read does.
func (r Reads) MeasuredCoverage(ctx context.Context, ws ReadWorkspace, cfg config.Config) CoverageFunc {
	return func(input string, seeded bool) knowledge.Coverage {
		return r.Measure(ctx, ws, cfg, input, seeded)
	}
}

// SearchGraph answers read from the graph ws builds under cfg.
func (r Reads) SearchGraph(ctx context.Context, ws ReadWorkspace, cfg config.Config, read knowledge.GraphRead, refresh, global bool) (knowledge.QueryResult, error) {
	tr := observability.TraceFromContext(ctx)
	seeded := knowledge.SeedsLazyLayer(read.Input)
	// Record missing reader context alongside results ranked without it.
	stop := tr.Phase("query.reader_context")
	reader, readerErr := readerContext(ctx, ws, ws.Root())
	stop()
	ctx = knowledge.WithTable(knowledge.WithReader(ctx, reader), embedtable.Cached)
	var g *knowledge.Graph
	var out types.KnowledgeQueryOutput
	var err error
	if seeded && !global {
		// The answer LoadGraph then Query give, ranked from the symbol names index so only
		// the shards the answer touches are decoded.
		stop := tr.Phase("query.load_and_search")
		if refresh {
			seedFromPublishedGraph(ctx, cfg, ws)
		}
		out, g, err = Query(ctx, ws, ws.Root(), cfg, refresh, read.Input, read.Budget, slog.Default())
		stop()
		if err != nil {
			return knowledge.QueryResult{}, err
		}
	} else {
		stop := tr.Phase("query.load_graph")
		g, err = r.LoadGraph(ctx, ws, cfg, refresh, global, seeded)
		stop()
		if err != nil {
			return knowledge.QueryResult{}, err
		}
		stop = tr.Phase("query.search")
		out, err = g.QueryRanked(read.Input, read.Budget, 0, 0, knowledge.RetrieveOptions{Reader: reader, Weights: knowledge.ShippedWeights(), Table: embedtable.Cached})
		stop()
		if err != nil {
			return knowledge.QueryResult{}, err
		}
	}
	if readerErr != nil && out.Ranking != nil {
		out.Ranking.Skipped = append(out.Ranking.Skipped, "reader: "+readerErr.Error())
	}
	return answerQuery(ctx, g, read, out, seeded, r.MeasuredCoverage(ctx, ws, cfg)), nil
}

// SearchLoaded queries a loaded graph. Callers supply the layers their queries need.
func SearchLoaded(ctx context.Context, g *knowledge.Graph, read knowledge.GraphRead, table func() (*embed.Table, error), coverage CoverageFunc) (knowledge.QueryResult, error) {
	stop := observability.TraceFromContext(ctx).Phase("query.search")
	out, err := g.QueryPage(read.Input, read.Budget, 0, 0, table)
	stop()
	if err != nil {
		return knowledge.QueryResult{}, err
	}
	return answerQuery(ctx, g, read, out, knowledge.SeedsLazyLayer(read.Input), coverage), nil
}

// answerQuery judges out, what g matched for read, and names the nearest node when
// nothing matched.
func answerQuery(ctx context.Context, g *knowledge.Graph, read knowledge.GraphRead, out types.KnowledgeQueryOutput, seeded bool, coverage CoverageFunc) knowledge.QueryResult {
	stop := observability.TraceFromContext(ctx).Phase("query.coverage")
	out.Answer = knowledge.Answer(read.Input, out.MatchCount > 0, coverage(read.Input, seeded))
	stop()
	res := knowledge.QueryResult{Out: out}
	if out.MatchCount == 0 && read.Nearest {
		res.Nearest = g.NearestNode(read.Input)
	}
	return res
}

// ExplainNode answers read from the graph ws builds under cfg.
func (r Reads) ExplainNode(ctx context.Context, ws ReadWorkspace, cfg config.Config, read knowledge.GraphRead, refresh, global bool) (knowledge.ExplainResult, error) {
	tr := observability.TraceFromContext(ctx)
	seeded := knowledge.SeedsLazyLayer(read.Input)
	stop := tr.Phase("explain.load_graph")
	g, err := r.LoadGraph(ctx, ws, cfg, refresh, global, seeded)
	// A doc's symbol claims are judged only against merged symbol shards.
	if err == nil && !seeded && g.HasUnjudgedClaims(read.Input) {
		g, err = r.LoadGraph(ctx, ws, cfg, refresh, global, true)
	}
	stop()
	if err != nil {
		return knowledge.ExplainResult{}, err
	}
	return r.ExplainLoaded(ctx, g, read, r.MeasuredCoverage(ctx, ws, cfg)), nil
}

// ExplainLoaded explains a node using the layers already loaded in g.
func (Reads) ExplainLoaded(ctx context.Context, g *knowledge.Graph, read knowledge.GraphRead, coverage CoverageFunc) knowledge.ExplainResult {
	tr := observability.TraceFromContext(ctx)
	seeded := knowledge.SeedsLazyLayer(read.Input)
	stop := tr.Phase("explain.search")
	out, found := g.Explain(read.Input)
	stop()
	// A bare name may miss symbols that this graph has not loaded.
	stop = tr.Phase("explain.coverage")
	cov := coverage(read.Input, seeded)
	if found {
		// One symbol: only its own language's indexes could have missed a site of it.
		cov = cov.Narrow(g.SymbolLanguage(read.Input))
	}
	res := knowledge.ExplainResult{Out: out, Found: found, Answer: knowledge.Answer(read.Input, found, cov)}
	stop()
	if !found {
		res.Nearest = g.NearestNode(read.Input)
	}
	return res
}

// LoadGraph reads cached shards before rebuilding the workspace graph.
func (r Reads) LoadGraph(ctx context.Context, ws ReadWorkspace, cfg config.Config, refresh, global, includeSymbols bool) (*knowledge.Graph, error) {
	if global {
		// Cross-workspace symbol federation is a later phase; --global stays domain-only.
		// Warn rather than silently drop a symbol-seeded selection, so an empty result
		// is not mistaken for "no such symbol".
		if includeSymbols {
			interactive.Hint(ctx, "note: symbol queries are domain-only under --global (cross-workspace symbols are a later phase)")
		}
		full, err := r.Full(ctx, ws)
		if err != nil {
			return nil, err
		}
		return BuildGlobal(ctx, full, cfg, refresh, slog.Default())
	}
	if refresh {
		// Try published shards before paying for a local rebuild.
		seedFromPublishedGraph(ctx, cfg, ws)
	}
	g, err := Build(ctx, ws, ws.Root(), cfg, refresh, slog.Default())
	if err != nil {
		return nil, err
	}
	if includeSymbols {
		if err := MergeSymbols(ctx, ws, ws.Root(), cfg, g, slog.Default()); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// seedFromPublishedGraph installs a read-only source. The first missing shard triggers the network request.
func seedFromPublishedGraph(ctx context.Context, cfg config.Config, ws types.Inspector) {
	ref := cfg.Knowledge.PublishedRef
	if ref == "" {
		return
	}
	src, err := knowledge.GraphReference(ref, knowledge.GraphFloatingTag)
	if err != nil {
		// Report malformed references so a configuration error cannot look like a cache miss.
		interactive.Hint(ctx, fmt.Sprintf("knowledge.published_ref %q does not parse, so no graph was pulled: %v", ref, err))
		return
	}

	slog.InfoContext(ctx, fmt.Sprintf("fetching the published knowledge graph from %s (knowledge.published_ref; unset it to build locally)", src.Registry),
		attr.Notice(""), attr.Component("magus"))
	// Each deferred request needs its own timeout. A build deadline could expire before the first read.
	client := &oci.Client{CheckRequest: config.CheckRegistryRequest, HTTP: &http.Client{Timeout: knowledge.RegistryTimeout}}
	UsePublishedShards(ws, PublishedShards(client, src, knowledge.GraphArtifactType, slog.Default()))
}
