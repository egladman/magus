//go:build !wasm

package std

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/edit"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/workspace/graph"
	"github.com/egladman/magus/types"
)

// SpliceRename describes a symbol edit. Keep the query in the plan so
// diff and apply verify the indexes and the source ranges again.
func SpliceRename(_ context.Context, symbol, to string) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeRename, Symbol: symbol, To: to}, nil
}

type renameWorkspace interface {
	graph.Source
	Root() string
	SymbolIndexStatusByStamp(context.Context) []types.SymbolIndexStatus
	SymbolOccurrences(context.Context, string) (types.SymbolOccurrenceRead, bool)
}

// renameDestinations indexes declarations by their proposed name. Keep their
// original IDs so RenameCollisions can compare package and receiver scopes.
type renameDestinations map[string][]types.KnowledgeMatch

func (destinations renameDestinations) renameSites(ctx context.Context, root, symbol, to string) ([]edit.Site, []types.Refusal) {
	ws, ok := types.WorkspaceFromContext(ctx).(renameWorkspace)
	if !ok {
		return nil, []types.Refusal{{Reason: "splice\\rename needs a workspace with symbol indexes"}}
	}
	if root != ws.Root() {
		return nil, []types.Refusal{{Reason: fmt.Sprintf("symbol paths resolve from the workspace root %s, run there", ws.Root())}}
	}
	// Collision checks need symbols beyond those matching the query.
	g, err := loadGraph(ctx, ws, true)
	if err != nil {
		return nil, []types.Refusal{{Reason: err.Error()}}
	}
	id, err := edit.ResolveRenameSymbol(symbol, edit.RenameCandidates(g, symbol), func(id string) bool {
		refs, ok := g.Refs(id)
		return ok && len(refs.Defs) > 0
	})
	if err != nil {
		return nil, []types.Refusal{{Reason: err.Error()}}
	}
	language := g.SymbolLanguage(id)
	coverage := graphCoverage(ctx, ws, id, true)
	if !coverage.Probed {
		return nil, []types.Refusal{{Reason: "cannot verify symbol index coverage"}}
	}
	for _, idx := range ws.SymbolIndexStatusByStamp(ctx) {
		if idx.Freshness == types.SymbolIndexStale {
			coverage.Stale = append(coverage.Stale, types.KnowledgeStaleIndex{
				Project: idx.Project.Path, Language: idx.Language, Op: idx.Op, Changed: idx.Changed, ChangedCount: idx.ChangedCount,
			})
		}
	}
	refused := edit.RenameBlindSpots(id, language, coverage)
	if len(refused) != 0 {
		return nil, refused
	}
	read := func(key string) types.SymbolOccurrenceRead {
		r, ok := ws.SymbolOccurrences(ctx, strings.TrimPrefix(key, types.KindSymbol+":"))
		if !ok {
			refused = append(refused, types.Refusal{Reason: "cannot read the symbol indexes for " + key})
		}
		for _, gap := range knowledge.NarrowGaps(r.Unreadable, language) {
			refused = append(refused, types.Refusal{Reason: fmt.Sprintf("project %s: symbol index %s, rebuild with %s", gap.Project.Path, gap.Describe(), hint.GraphBuild)})
		}
		for _, f := range r.Files {
			if err := checkRead(ctx, filepath.Join(root, filepath.FromSlash(f.File))); err != nil {
				refused = append(refused, types.Refusal{Path: f.File, Reason: err.Error()})
			}
		}
		return r
	}
	r := read(id)
	if len(r.Names) == 0 {
		return nil, append(refused, types.Refusal{Reason: "the index records no spelling for " + id})
	}
	from := r.Names[0]
	sites, problems := edit.RenameSites(r.Files, from, to)
	refused = append(refused, problems...)
	embedded := edit.EmbeddedFields(id, from, g.Resolve(from, 0), func(field string) map[string][]int {
		lines := map[string][]int{}
		if refs, ok := g.Refs(field); ok {
			for _, d := range refs.Defs {
				lines[d.File] = append(lines[d.File], d.Lines...)
			}
		}
		return lines
	}, sites)
	for _, field := range embedded {
		more, problems := edit.RenameSites(read(field).Files, from, to)
		refused = append(refused, problems...)
		for _, s := range more {
			if !slices.Contains(sites, s) {
				sites = append(sites, s)
			}
		}
	}
	if len(refused) != 0 {
		return nil, refused
	}
	definedIn := func(id string) []string {
		var files []string
		if refs, ok := g.Refs(id); ok {
			for _, d := range refs.Defs {
				files = append(files, d.File)
			}
		}
		return files
	}
	renamed := append([]string{id}, embedded...)
	refused = edit.RenameCollisions(renamed, to, g.Resolve(to, 0), definedIn, sites)
	for _, collision := range edit.RenameCollisions(renamed, to, destinations[to], definedIn, sites) {
		refused = append(refused, types.Refusal{
			Path: collision.Path, Reason: fmt.Sprintf("renames to %q in the same scope would collide", to),
		})
	}
	importers := knowledge.BuzzImporters(g)
	readFile := func(file string) ([]byte, error) {
		path := filepath.Join(root, filepath.FromSlash(file))
		if err := checkRead(ctx, path); err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	}
	refused = append(refused, edit.BuzzNameCaptures(to, sites, importers, readFile)...)
	refused = append(refused, edit.BuzzLabelUses(from, definedIn(id), sites, importers, readFile)...)
	if len(refused) == 0 {
		for _, symbol := range renamed {
			destinations[to] = append(destinations[to], types.KnowledgeMatch{ID: symbol, Kind: types.KindSymbol, Label: to})
		}
	}
	return sites, refused
}
