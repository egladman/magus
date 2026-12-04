package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/libs/apiversion"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
)

// foldCachePath is the file under a store that keeps one kind's records between reads.
// It carries no FileExt, so neither [ReadAll] nor [Prune] mistakes it for an invocation,
// and it sits beside its source so every reader shares one. One file per kind, so a
// reader of one kind never decodes another's records; the kind names the file, which is
// why [FoldKind] refuses one [ValidFileID] would.
//
// It is one JSON document rewritten whole through a rename, not JSON Lines: a derived
// snapshot, never the authority, and a reader that cannot trust it refolds from the
// invocation files.
func foldCachePath(dir, kind string) string {
	return filepath.Join(dir, fmt.Sprintf(".fold-%s.json", kind))
}

// foldCacheAPIVersion moves to a new version whenever the cached shape or what decides an entry's validity
// does, so an older cache is refolded rather than read under a new meaning.
const foldCacheAPIVersion apiversion.APIVersion = "safetyscissors.fold-cache/v1alpha1"

type foldCache struct {
	APIVersion apiversion.APIVersion `json:"api_version"`
	Schema     apiversion.APIVersion `json:"schema"`
	Kind       string                `json:"kind"`
	Files      map[string]foldEntry  `json:"files"`
}

// foldEntry is one invocation file's contribution to a kind's fold, valid while the file
// keeps the identity it was read under. It holds that kind's records only, which keeps
// the cache a fraction of the store.
type foldEntry struct {
	Size    int64    `json:"size"`
	ModNs   int64    `json:"mod_ns"`
	Ino     uint64   `json:"ino"`
	Skipped int      `json:"skipped"`
	Legacy  int      `json:"legacy"`
	Records []Record `json:"records,omitempty"`
}

func (e foldEntry) sameFile(fi os.FileInfo) bool {
	return e.Size == fi.Size() && e.ModNs == fi.ModTime().UnixNano() && e.Ino == inode(fi)
}

// FoldAgentEvents is [ReadAll] narrowed to the [KindAgentEvent] records; see [FoldKind].
// It returns ctx.Err() as is once ctx is done.
func FoldAgentEvents(ctx context.Context, dir string) (Fold, error) {
	return FoldKind(ctx, dir, KindAgentEvent)
}

// FoldKind is [ReadAll] narrowed to the records of one kind, with Invocations, Skipped
// and Legacy counted over the whole store as ReadAll counts them. It is not a pure read:
// it rewrites the kind's fold cache under dir, mode 0600, whenever the files it folded
// changed. A kind [ValidFileID] refuses is an [*InvalidIDError], since the kind names the
// cache file. Whatever kind is folded, a line stamped with the retired group is a
// [*RetiredGroupError] and a loaded event holding a retired guard decision a
// [*RetiredDecisionError].
//
// It reads only the files that changed since the last call for that kind. The cache is
// keyed by each file's name, size, modification time and inode, which suffices because
// files are append-only or absent, so a store of thousands of invocations costs a
// listing and one cache read once nothing new is written.
//
// The cache is best-effort and never the authority: a missing, torn or undecodable one
// refolds from the files, and a failed write leaves the next call to refold. Racing
// writers each replace it whole with a fold correct for the files they listed. It
// returns ctx.Err() as is once ctx is done.
func FoldKind(ctx context.Context, dir, kind string) (Fold, error) {
	var fold Fold
	if !ValidFileID(kind) {
		return fold, &InvalidIDError{Field: "kind", ID: kind}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return fold, nil
		}
		return fold, &StoreError{Op: "read store", Path: dir, Err: err}
	}
	cachePath := foldCachePath(dir, kind)
	prev := readFoldCache(cachePath, kind)
	next := foldCache{APIVersion: foldCacheAPIVersion, Schema: APIVersion, Kind: kind, Files: make(map[string]foldEntry, len(entries))}
	changed := false
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return Fold{}, err
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), FileExt) {
			continue
		}
		// Stat before the read: a writer appending in between leaves the records ahead of the
		// identity recorded, so the next call re-reads. The other order would pin the shorter
		// fold to the longer file.
		fi, err := e.Info()
		if err != nil {
			continue // pruned since the listing
		}
		entry, ok := prev.Files[e.Name()]
		if !ok || !entry.sameFile(fi) {
			path := filepath.Join(dir, e.Name())
			read := decodeFile(path)
			if read.vanished {
				continue
			}
			if read.err != nil {
				return Fold{}, &StoreError{Op: "read invocation", Path: path, Err: read.err}
			}
			records, skipped, legacy, retired := read.records, read.skipped, read.legacy, read.retired
			if retired != "" {
				return Fold{}, &RetiredGroupError{Path: path, Version: retired}
			}
			if err := refuseRetiredDecision(path, records); err != nil {
				return Fold{}, err
			}
			entry = foldEntry{Size: fi.Size(), ModNs: fi.ModTime().UnixNano(), Ino: inode(fi), Skipped: skipped, Legacy: legacy}
			for _, rec := range records {
				if rec.Kind == kind {
					entry.Records = append(entry.Records, rec)
				}
			}
			changed = true
		}
		next.Files[e.Name()] = entry
		fold.Invocations++
		fold.Records = append(fold.Records, entry.Records...)
		fold.Skipped += entry.Skipped
		fold.Legacy += entry.Legacy
	}
	sortRecords(fold.Records)
	if changed || len(next.Files) != len(prev.Files) {
		if b, err := json.Marshal(next); err == nil {
			_ = lines.Rewrite(cachePath, [][]byte{b}, 0o600)
		}
	}
	return fold, nil
}

// readFoldCache returns kind's cache at path, or an empty one for anything it cannot
// trust: absent, torn, undecodable, or written for another kind, format or schema.
func readFoldCache(path, kind string) foldCache {
	b, err := os.ReadFile(path)
	if err != nil {
		return foldCache{}
	}
	var c foldCache
	if json.Unmarshal(b, &c) != nil || c.APIVersion != foldCacheAPIVersion || c.Schema != APIVersion || c.Kind != kind {
		return foldCache{}
	}
	return c
}
