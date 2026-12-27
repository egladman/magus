package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
)

// The symbol xref routing file is a DERIVED index for scale-safe reverse lookup:
// which @symbols shards must be loaded to see a given symbol's definition and every
// reference to it. Without it, `magus refs S` loads every symbol shard; with it, an
// exact-ID lookup loads only the shards that mention S. It is a pure function of the
// symbol shards, and it is NEVER the source of truth: a missing, corrupt, STALE, or
// unhelpful routing file just falls back to loading all symbol shards, so it can only
// ever make a lookup faster, never wrong.

// symbolsRoutingFile is the derived xref index, written beside the shards.
const symbolsRoutingFile = "@symbols.routing.json"

// symbolRouting is the persisted index plus the key that binds it to the exact symbol
// shards it was built from. On read, a ShardsKey that does not match the current
// manifest means the shards moved since the file was written (a swallowed write, an
// immutable run, or a crash between the manifest and this file): it is stale and
// ignored, so a stale file degrades to load-all rather than an under-load.
type symbolRouting struct {
	// ShardsKey hashes the current symbol shards' (name, fingerprint); the Index is
	// valid exactly while it is unchanged.
	ShardsKey string `json:"shards_key"`
	// Index maps a symbol-id hash (compact at millions of symbols) to the sorted names
	// of the shards whose index mentions that symbol.
	Index map[string][]string `json:"index"`
	// Labels maps a symbol label to the sorted id hashes of every symbol carrying it, so a
	// bare name routes to the shards of the symbols it names without loading them all.
	Labels map[string][]string `json:"labels,omitempty"`
}

// symbolRefKey hashes a symbol node ID to the routing index's compact key.
func symbolRefKey(symbolID string) string {
	sum := sha256.Sum256([]byte(symbolID))
	return hex.EncodeToString(sum[:8])
}

// routingFormat versions what the routing file and the symbol names index hold. It is folded
// into symbolShardsKey, so a file written in an older format never matches and is rebuilt
// on the next sync. The numbered formats before the string were 2 (Labels) and 3 (the
// symbol names index).
const routingFormat = "magus.symbol-routing/v1alpha1"

// symbolShardsKey hashes the sorted (name, fingerprint) of every symbol shard in the
// manifest, the identity the routing index is bound to. Empty when there are none.
func symbolShardsKey(man *manifest) string {
	if man == nil {
		return ""
	}
	var names []string
	for name := range man.Shards {
		if isSymbolsShard(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	h := sha256.New()
	_, _ = h.Write([]byte(routingFormat + "\x00"))
	for _, name := range names {
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(man.Shards[name].Fingerprint))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// buildXref indexes every symbol node in the given shards to the shard names it
// appears in: the defining shard plus every shard that references it (assembleSymbols
// emits a symbol node wherever an index mentions the symbol, defined or referenced).
// Shard-name lists are sorted for deterministic output.
func buildXref(shards []Shard) map[string][]string {
	byKey := map[string]map[string]bool{}
	for _, sh := range shards {
		if !isSymbolsShard(sh.Name) {
			continue
		}
		for _, n := range sh.Nodes {
			if n.Kind != types.KindSymbol {
				continue
			}
			key := symbolRefKey(n.ID)
			if byKey[key] == nil {
				byKey[key] = map[string]bool{}
			}
			byKey[key][sh.Name] = true
		}
	}
	out := make(map[string][]string, len(byKey))
	for key, shardSet := range byKey {
		names := make([]string, 0, len(shardSet))
		for name := range shardSet {
			names = append(names, name)
		}
		slices.Sort(names)
		out[key] = names
	}
	return out
}

// buildLabelIndex maps each symbol label in the given shards to the id hashes of every
// symbol carrying it, sorted and deduplicated.
func buildLabelIndex(shards []Shard) map[string][]string {
	byLabel := map[string]map[string]bool{}
	for _, sh := range shards {
		if !isSymbolsShard(sh.Name) {
			continue
		}
		for _, n := range sh.Nodes {
			if n.Kind != types.KindSymbol || n.Label == "" {
				continue
			}
			if byLabel[n.Label] == nil {
				byLabel[n.Label] = map[string]bool{}
			}
			byLabel[n.Label][symbolRefKey(n.ID)] = true
		}
	}
	out := make(map[string][]string, len(byLabel))
	for label, keys := range byLabel {
		out[label] = slices.Sorted(maps.Keys(keys))
	}
	return out
}

func (s *Store) routingPath() string { return filepath.Join(s.dir, "shards", symbolsRoutingFile) }

// writeXref persists the routing index bound to man's symbol shards (or removes a
// stale file when no symbols exist, so it is present exactly when useful). Best-effort
// at the write layer: callers treat a failure as non-fatal (the graph still works,
// lookups just fall back to loading all symbol shards).
//
// The symbol names index a symbol query ranks from is derived from the same shards under the
// same key, so it is written here too.
func (s *Store) writeXref(shards []Shard, man manifest) error {
	key := symbolShardsKey(&man)
	if err := s.writeSymbolNames(shards, key); err != nil {
		return err
	}
	index := buildXref(shards)
	if len(index) == 0 {
		if err := os.Remove(s.routingPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(symbolRouting{ShardsKey: key, Index: index, Labels: buildLabelIndex(shards)})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "shards"), 0o755); err != nil {
		return err
	}
	return file.WriteFileAtomic(s.routingPath(), b, 0o644)
}

// readXref loads the routing index, or nil when it is absent or unreadable. It may be
// shared with other readers through the read cache, so callers never write into it.
func (s *Store) readXref() *symbolRouting {
	path := s.routingPath()
	r, info, hit, err := decodeFile(path, func(b []byte) (*symbolRouting, error) {
		var r symbolRouting
		err := json.Unmarshal(b, &r)
		return &r, err
	})
	if err != nil {
		return nil
	}
	if !hit {
		readCache.putFile(path, info, r, s.dir, "", "")
	}
	return r
}

// MergeSymbolShardsByID merges only the @symbols shards that mention the given symbol
// IDs into g, for a scale-safe reverse lookup (`magus refs S` on an exact ID loads a
// handful of shards, not all). It falls back to a FULL symbol load (never an
// under-load) whenever the routing index cannot be trusted to be both fresh and
// helpful: absent, corrupt, stale (its ShardsKey no longer matches the manifest), or
// yielding no shards for these ids (a fuzzy symbol:-prefixed ref, or an unknown id).
func (s *Store) MergeSymbolShardsByID(ctx context.Context, g *Graph, symbolIDs []string) error {
	man := s.readManifestOrNil()
	if man == nil {
		return nil
	}
	routing := s.readXref()
	if routing == nil || routing.ShardsKey != symbolShardsKey(man) {
		return s.MergeSymbolShards(ctx, g)
	}
	keys := make([]string, 0, len(symbolIDs))
	for _, id := range symbolIDs {
		keys = append(keys, symbolRefKey(id))
	}
	names := routedShards(routing, keys)
	if len(names) == 0 {
		return s.MergeSymbolShards(ctx, g)
	}
	return s.mergeShardsNamed(ctx, g, man, names)
}

// routedShards returns, sorted, the shards the routing index names for any of the given
// symbol id hashes.
func routedShards(routing *symbolRouting, keys []string) []string {
	want := map[string]bool{}
	for _, k := range keys {
		for _, name := range routing.Index[k] {
			want[name] = true
		}
	}
	return slices.Sorted(maps.Keys(want))
}

// SymbolShardsForLabel returns, sorted, every symbol shard holding a symbol labeled
// exactly label, or nil when the routing index is absent, stale, or knows no such label:
// the caller then has nothing narrower than every symbol shard.
func (s *Store) SymbolShardsForLabel(label string) []string {
	man := s.readManifestOrNil()
	routing := s.readXref()
	if man == nil || routing == nil || routing.ShardsKey != symbolShardsKey(man) {
		return nil
	}
	return routedShards(routing, routing.Labels[label])
}

// MergeSymbolShardsOfProjects merges into g, with both overlays, each scope project's own
// symbol shards. It adds any index's directory shard whose directory owner maps into scope.
// So a project the root's index covers gets its symbols. The file and directory nodes stay
// in that index's base shard, unmerged.
func (s *Store) MergeSymbolShardsOfProjects(ctx context.Context, g *Graph, scope []string, owner func(path string) string) error {
	man := s.readManifestOrNil()
	if man == nil {
		return nil
	}
	var names []string
	for name := range man.Shards {
		if !isSymbolsShard(name) {
			continue
		}
		if slices.Contains(scope, symbolsShardProject(name)) {
			names = append(names, name)
			continue
		}
		if _, dir, split := strings.Cut(name, symbolsShardSuffix+":"); split && slices.Contains(scope, owner(dir)) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return s.mergeShardsNamed(ctx, g, man, names)
}

// MergeSymbolShardsNamed merges the named symbol shards, and both overlays, into g in shard
// name order: the lazy load for a caller that already chose its shards.
func (s *Store) MergeSymbolShardsNamed(ctx context.Context, g *Graph, names []string) error {
	man := s.readManifestOrNil()
	if man == nil {
		return nil
	}
	return s.mergeShardsNamed(ctx, g, man, slices.Sorted(slices.Values(names)))
}

func (s *Store) mergeShardsNamed(ctx context.Context, g *Graph, man *manifest, names []string) error {
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, ok := man.Shards[name]; !ok {
			continue // routing named a shard the manifest no longer has; skip
		}
		if _, err := s.readMergeShard(ctx, g, man, name); err != nil {
			return err
		}
	}
	g.supersedeBuzzFunctions()
	g.citeSymbolClaims()
	// Both overlays are single small shards, so load them whenever symbols are pulled in:
	// the routed subset still gets the coverage ratio and agent contact on what it merged.
	s.mergeOverlayShard(ctx, g, man, coverageShardName)
	s.mergeOverlayShard(ctx, g, man, sessionShardName)
	return nil
}
