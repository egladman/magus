package graph

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/workspace/graph"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// Candidate contains the immutable fields available for custom ordering.
type Candidate struct {
	ID, Kind, Label string
	Score           int
}

// Ranker returns all candidate indexes in preferred order, once each.
// It runs before pagination. Shared implementations must be safe for concurrent calls.
type Ranker interface {
	Rank(context.Context, types.KnowledgeQuery, []Candidate) ([]int, error)
}

// Reader shares one workspace snapshot across its reads.
type Reader struct {
	eval   *types.Evaluation
	ranker Ranker
}

// Option configures a reader during Open.
type Option func(*options) error

type options struct{ ranker Ranker }

// WithRanker changes query ordering. It leaves routing and related walks alone.
func WithRanker(r Ranker) Option {
	return func(g *options) error {
		if r == nil || g.ranker != nil {
			return errors.New("graph: supply one non-nil ranker")
		}
		g.ranker = r
		return nil
	}
}

// Open starts one evaluation. Close the reader before closing its workspace.
func Open(ctx context.Context, m *magus.Magus, opts ...Option) (*Reader, error) {
	if m == nil {
		return nil, errors.New("graph: missing workspace")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if types.WorkspaceFromContext(ctx) != nil || types.EvalOnceFromContext(ctx) != nil {
		return nil, errors.New("graph: open from an unbound request context")
	}
	g := &options{}
	for _, option := range opts {
		if option == nil {
			return nil, errors.New("graph: nil option")
		}
		if err := option(g); err != nil {
			return nil, err
		}
	}
	eval, err := types.NewEvaluation(m.Context(ctx))
	if err != nil {
		return nil, err
	}
	return &Reader{eval: eval, ranker: g.ranker}, nil
}

// Close releases the snapshot. The caller owns the workspace.
func (g *Reader) Close() error {
	if g.eval != nil {
		g.eval.End()
	}
	return nil
}

// Routing returns the workspace index.
func (g *Reader) Routing(ctx context.Context) (types.KnowledgeRouting, error) {
	ctx, err := g.eval.Bind(ctx)
	if err != nil {
		return types.KnowledgeRouting{}, err
	}
	return std.MagusRouting(ctx)
}

// Related ranks the neighbors of an exact node or workspace path.
func (g *Reader) Related(ctx context.Context, focus types.KnowledgeFocus, opts types.KnowledgeRelatedOptions) (types.KnowledgeRelated, error) {
	ctx, err := g.eval.Bind(ctx)
	if err != nil {
		return types.KnowledgeRelated{}, err
	}
	return std.MagusRelated(ctx, focus, opts)
}

// Query selects eligible nodes and orders them before applying the requested page.
func (g *Reader) Query(ctx context.Context, q types.KnowledgeQuery, opts types.KnowledgeQueryOptions) (types.KnowledgeQueryOutput, error) {
	bound, err := g.eval.Bind(ctx)
	if err != nil {
		return types.KnowledgeQueryOutput{}, err
	}
	if g.ranker == nil {
		return graph.QuerySelection(bound, q, opts, nil)
	}
	return graph.QuerySelection(bound, q, opts, func(matches []types.KnowledgeMatch) error {
		return reorder(ctx, g.ranker, q, matches)
	})
}

func reorder(ctx context.Context, r Ranker, q types.KnowledgeQuery, matches []types.KnowledgeMatch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	candidates := make([]Candidate, len(matches))
	for i, m := range matches {
		candidates[i] = Candidate{ID: m.ID, Kind: m.Kind, Label: m.Label, Score: m.Score}
	}
	q.Kinds = slices.Clone(q.Kinds)
	q.Projects = slices.Clone(q.Projects)
	q.Languages = slices.Clone(q.Languages)
	q.Families = slices.Clone(q.Families)
	q.Touches = slices.Clone(q.Touches)
	order, err := r.Rank(ctx, q, candidates)
	if err != nil {
		return fmt.Errorf("graph: rank: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(order) != len(matches) {
		return fmt.Errorf("graph: rank returned %d indexes for %d matches", len(order), len(matches))
	}
	seen := make([]bool, len(matches))
	sorted := make([]types.KnowledgeMatch, len(matches))
	for i, j := range order {
		if j < 0 || j >= len(matches) || seen[j] {
			return fmt.Errorf("graph: invalid or repeated rank index %d", j)
		}
		seen[j] = true
		sorted[i] = matches[j]
	}
	copy(matches, sorted)
	return nil
}
