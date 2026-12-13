package graph

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/types"
)

// Builders connects workspace evaluation to graph reads without exposing internal configuration through the Go SDK.
type Builders struct {
	BuildGlobal            func(ctx context.Context, ws types.WorkspaceRepository, cfg config.Config, refresh bool, log *slog.Logger) (*knowledge.Graph, error)
	Build                  func(ctx context.Context, ws types.Inspector, root string, cfg config.Config, refresh bool, log *slog.Logger) (*knowledge.Graph, error)
	MergeSymbols           func(ctx context.Context, ws types.Inspector, root string, cfg config.Config, g *knowledge.Graph, log *slog.Logger) error
	MergeSymbolsForRef     func(ctx context.Context, ws types.Inspector, root string, cfg config.Config, g *knowledge.Graph, ref string, log *slog.Logger) error
	Query                  func(ctx context.Context, ws types.Inspector, root string, cfg config.Config, refresh bool, input string, budget int, log *slog.Logger) (types.KnowledgeQueryOutput, *knowledge.Graph, error)
	SymbolGaps             func(ctx context.Context, ws types.Inspector, root string, cfg config.Config, log *slog.Logger) ([]types.KnowledgeSymbolGap, bool)
	SymbolIndexTimes       func(ctx context.Context, ws types.Inspector, root string, cfg config.Config) (map[string]time.Time, bool)
	SymbolOccurrences      func(ctx context.Context, ws types.Inspector, root string, cfg config.Config, log *slog.Logger, key string) (SymbolOccurrenceRead, bool)
	RecordedTargetPolicies func(ctx context.Context, ws types.Inspector, cfg config.Config) (types.TargetPolicyIndex, bool)
	RecordTargetPolicies   func(ctx context.Context, ws types.Inspector, cfg config.Config) error
	RecordedStaleIndexes   func(ctx context.Context, ws types.Inspector, cfg config.Config) ([]types.KnowledgeStaleIndex, bool)
	UsePublishedShards     func(ws types.Inspector, r knowledge.RemoteShards)
	ReaderContext          func(ctx context.Context, ws types.Inspector, root string) ([]string, error)
}

var builders *Builders

// Register installs the root magus package's builders. It is called once, from that
// package's init; a second call panics, since two sets would make every function here
// depend on import order.
func Register(b Builders) {
	if builders != nil {
		panic("graph: Register called twice")
	}
	builders = &b
}

// linked returns the registered builders, and panics when no root magus package is
// linked, which no binary that evaluates a workspace can be.
func linked() *Builders {
	if builders == nil {
		panic("graph: no root magus package linked to build a knowledge graph")
	}
	return builders
}

// BuildGlobal unions the current workspace with each registered one
// (cfg.Knowledge.Workspaces), namespacing node IDs by workspace so repos can't collide. A
// workspace that fails to open is skipped with a warning, not fatal: the query degrades to
// what it can reach.
func BuildGlobal(ctx context.Context, ws types.WorkspaceRepository, cfg config.Config, refresh bool, log *slog.Logger) (*knowledge.Graph, error) {
	return linked().BuildGlobal(ctx, ws, cfg, refresh, log)
}

// Build reads the workspace graph from cached shards or rebuilds it when necessary.
func Build(ctx context.Context, ws types.Inspector, root string, cfg config.Config, refresh bool, log *slog.Logger) (*knowledge.Graph, error) {
	return linked().Build(ctx, ws, root, cfg, refresh, log)
}

// MergeSymbols merges every declared symbol index of the workspace into g.
func MergeSymbols(ctx context.Context, ws types.Inspector, root string, cfg config.Config, g *knowledge.Graph, log *slog.Logger) error {
	return linked().MergeSymbols(ctx, ws, root, cfg, g, log)
}

// MergeSymbolsForRef merges into g only the symbol shards that mention ref.
func MergeSymbolsForRef(ctx context.Context, ws types.Inspector, root string, cfg config.Config, g *knowledge.Graph, ref string, log *slog.Logger) error {
	return linked().MergeSymbolsForRef(ctx, ws, root, cfg, g, ref, log)
}

// Query answers input over the workspace's graph within budget, and returns the graph it
// answered from.
func Query(ctx context.Context, ws types.Inspector, root string, cfg config.Config, refresh bool, input string, budget int, log *slog.Logger) (types.KnowledgeQueryOutput, *knowledge.Graph, error) {
	return linked().Query(ctx, ws, root, cfg, refresh, input, budget, log)
}

// SymbolGaps reports the projects whose declared symbol index the workspace could not
// read, and false when the probe could not run.
func SymbolGaps(ctx context.Context, ws types.Inspector, root string, cfg config.Config, log *slog.Logger) ([]types.KnowledgeSymbolGap, bool) {
	return linked().SymbolGaps(ctx, ws, root, cfg, log)
}

// SymbolIndexTimes reports, by project path, when each project's declared symbol indexes
// were written (the oldest of several), and false when the declarations cannot be
// resolved.
func SymbolIndexTimes(ctx context.Context, ws types.Inspector, root string, cfg config.Config) (map[string]time.Time, bool) {
	return linked().SymbolIndexTimes(ctx, ws, root, cfg)
}

// SymbolOccurrences returns verified sites and reports any unreadable indexes.
func SymbolOccurrences(ctx context.Context, ws types.Inspector, root string, cfg config.Config, log *slog.Logger, key string) (SymbolOccurrenceRead, bool) {
	return linked().SymbolOccurrences(ctx, ws, root, cfg, log, key)
}

// RecordedTargetPolicies checks stored policies before opening a lazy workspace.
func RecordedTargetPolicies(ctx context.Context, ws types.Inspector, cfg config.Config) (types.TargetPolicyIndex, bool) {
	return linked().RecordedTargetPolicies(ctx, ws, cfg)
}

// RecordTargetPolicies records what ws declares as target policy, so a later
// RecordedTargetPolicies answers without an open while the tree holds still.
// It opens ws if it is not open, and fails for a ws that is no lazy workspace.
func RecordTargetPolicies(ctx context.Context, ws types.Inspector, cfg config.Config) error {
	return linked().RecordTargetPolicies(ctx, ws, cfg)
}

// RecordedStaleIndexes reports recorded stale indexes while their inputs remain unchanged.
func RecordedStaleIndexes(ctx context.Context, ws types.Inspector, cfg config.Config) ([]types.KnowledgeStaleIndex, bool) {
	return linked().RecordedStaleIndexes(ctx, ws, cfg)
}

// UsePublishedShards installs r as a read-only shard source on ws, consulted whenever the
// knowledge store reaches for a shard it does not hold. A ws the root package did not open
// is left alone: it has no store for r to back.
func UsePublishedShards(ws types.Inspector, r knowledge.RemoteShards) {
	linked().UsePublishedShards(ws, r)
}

func readerContext(ctx context.Context, ws types.Inspector, root string) ([]string, error) {
	if builders == nil {
		return nil, errors.New("graph: no root magus package linked to read the reader context")
	}
	return builders.ReaderContext(ctx, ws, root)
}

// SymbolOccurrenceRead pairs verified sites with their spellings and unreadable indexes. Missing coverage makes a negative answer inconclusive.
type SymbolOccurrenceRead struct {
	Files []types.SymbolOccurrenceFile
	// Names are the spellings an occurrence may hold; Names[0] is the identifier a rename
	// targets. See symbols.IndexOccurrences.
	Names      []string
	Unreadable []types.KnowledgeSymbolGap
}
