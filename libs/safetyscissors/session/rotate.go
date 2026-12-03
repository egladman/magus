package session

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/libs/codec"
	"github.com/egladman/magus/libs/codec/json"
)

// DefaultRetention is a [Config.Retention] a caller may choose: thirty days past an
// invocation file's newest fact.
const DefaultRetention = 30 * 24 * time.Hour

// defaultMaxFiles caps how many invocation files a store keeps, newest fact first.
// Retention alone did not bound it: an active repository wrote about eight hundred a
// day and held seventeen thousand inside the window. It is a count because what a reader
// pays grows with the files it lists.
const defaultMaxFiles = 10000

// agentFileFloor is how many of the newest files holding loaded agent events survive the
// cap however many invocation files are newer: host sessions are few, large, and often
// the only record of what a host did.
const agentFileFloor = 500

// pruneInterval is how often [Open] prunes a store, tracked by the modification time of
// pruneStamp inside it. The stamp carries no FileExt, so no reader sees an invocation.
const (
	pruneInterval = time.Hour
	pruneStamp    = ".pruned"
)

// Tie binds records that pruning may delete only together, wherever they were written.
// Key names the group a record belongs to, or "" for none. Held names the groups pruning
// keeps at any age, handed the fold of every file pruning read. A nil Key ties nothing
// and a nil Held holds nothing back.
type Tie struct {
	Key  func(Record) string
	Held func(Fold) []string
}

// claimStalePruneStamp prunes dir and refreshes stamp under an exclusive, non-blocking
// file lock, called only after Open's cheap Stat suggested stamp is stale. It re-checks
// under the lock: a plain Stat-then-write let every concurrent Open in the same window
// see the same stale stamp and each prune. A caller that loses the race returns at once
// and skips pruning this round, which "at most once per interval" tolerates.
//
// Every error goes to c.PruneErrors and none fails the open; the next interval prunes
// again. A lost race for the lock is no error.
func claimStalePruneStamp(ctx context.Context, stamp, keep string, c Config) {
	err := codec.WithLock(ctx, stamp+".lock", 0, func() error {
		if fi, err := os.Stat(stamp); err == nil && c.now().Sub(fi.ModTime()) < pruneInterval {
			return nil // another caller pruned and refreshed the stamp while this one waited
		}
		if err := prune(ctx, c.Dir, c.Retention, defaultMaxFiles, keep, c); err != nil {
			c.PruneErrors(ctx, err)
		}
		now := c.now()
		if os.Chtimes(stamp, now, now) == nil {
			return nil
		}
		if err := os.WriteFile(stamp, nil, 0o644); err != nil {
			return &StoreError{Op: "write prune stamp", Path: stamp, Err: err}
		}
		return nil
	})
	if _, lost := errors.AsType[*codec.LockHeldError](err); err != nil && !lost {
		c.PruneErrors(ctx, err)
	}
}

// Prune deletes whole invocation files whose newest fact is older than retain, then the
// oldest of what remains past defaultMaxFiles (10000), sparing the newest agentFileFloor
// files that hold loaded agent events.
//
// A schema-1 file ages like any other, by the timestamps its lines carry. A file with no
// dated line is never deleted, since nothing says how old it is.
//
// Deleting is all it does: an invocation file is append-only or absent, and a truncated
// file would be a third state no reader expects. A retain of zero or less disables
// pruning.
//
// It returns a [*StoreError] for a store it could not list and for each file it chose but
// could not delete, joined; a store that does not exist has nothing to prune. A failure
// deletes nothing it did not mean to: a file it cannot read or that changed since it was
// read is kept. [Open] hands the error to [Config.PruneErrors] rather than return it, so
// housekeeping cannot lose a fact. An option refused is an *[OptionError], joined, and
// prunes nothing.
//
// # Ties
//
// A group of records the caller pairs, such as a request raised in one invocation's file
// and answered in another's, straddles files that age out at different times; deleting
// one changes what a reader sees. The options' [Tie] closes that with two rules decidable
// from the store alone:
//
//  1. Every file naming a group the Tie holds is exempt, at any age.
//  2. A group's records are deleted as a unit: if any file naming a group is not up for
//     deletion, every file naming it is exempt.
//
// Rule 2 delays a file rather than pinning it: the younger sibling ages out too, and then
// both go. Rule 1 pins for as long as the Tie holds the group.
//
// It returns ctx.Err() as is once ctx is done.
func Prune(ctx context.Context, dir string, retain time.Duration, opts ...Option) error {
	c, err := Config{}.applied(opts)
	if err != nil {
		return err
	}
	return prune(ctx, dir, retain, defaultMaxFiles, "", c)
}

// prune is [Prune] with the caller's own invocation file held back, so a writer never
// deletes the file it is about to append to. maxFiles of zero or less leaves the count
// uncapped.
func prune(ctx context.Context, dir string, retain time.Duration, maxFiles int, keep string, c Config) error {
	if retain <= 0 {
		return nil
	}
	cutoff := c.now().Add(-retain)

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return &StoreError{Op: "list store to prune", Path: dir, Err: err}
	}

	// Modification time is a cheap pre-filter, never the retention test: a file it calls
	// young is left alone unread, and one it calls stale must still prove it by its records
	// below. It can only spare a file that could have gone (a copy or restore rewrites a
	// modification time) and never delete one that should stay, so a store under its cap
	// costs a ReadDir and no file reads.
	var names []string
	stale := make(map[string]bool)
	modTimes := make(map[string]time.Time)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), FileExt) {
			continue
		}
		names = append(names, e.Name())
		if e.Name() == keep {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		modTimes[e.Name()] = info.ModTime()
		if !info.ModTime().After(cutoff) {
			stale[e.Name()] = true
		}
	}
	overCap := maxFiles > 0 && len(names) > maxFiles
	if len(stale) == 0 && !overCap {
		return nil
	}

	cutoffMs := cutoff.UnixMilli()
	var all []Record
	groupFiles := make(map[string]map[string]bool)
	candidates := make(map[string]bool)
	newest := make(map[string]int64)
	holdsAgentEvents := make(map[string]bool)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		records, _, legacy, _, vanished := readFile(path)
		if vanished {
			continue
		}
		all = append(all, records...)
		var last int64
		for _, rec := range records {
			if rec.Ts > last {
				last = rec.Ts
			}
			if rec.Kind == KindAgentEvent {
				holdsAgentEvents[name] = true
			}
			if id := c.tie.key(rec); id != "" {
				if groupFiles[id] == nil {
					groupFiles[id] = make(map[string]bool)
				}
				groupFiles[id][name] = true
			}
		}
		if len(records) == 0 && legacy > 0 {
			last = newestLegacyTs(path)
		}
		// A file with no dated line is never deleted: nothing says how old it is.
		if last == 0 {
			continue
		}
		newest[name] = last
		if stale[name] && last < cutoffMs {
			candidates[name] = true
		}
	}
	if overCap {
		for _, name := range pastCap(newest, holdsAgentEvents, maxFiles, keep) {
			candidates[name] = true
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	sortRecords(all)
	held := make(map[string]bool)
	for _, id := range c.tie.held(Fold{Records: all}) {
		held[id] = true
	}

	// Exempting one file can expose another (two groups can share a file), so this runs to a
	// fixed point. It only removes candidates, so it converges in at most one round per file.
	for changed := true; changed; {
		changed = false
		for id, files := range groupFiles {
			if !held[id] && prunableTogether(candidates, files) {
				continue
			}
			for name := range files {
				if candidates[name] {
					delete(candidates, name)
					changed = true
				}
			}
		}
	}

	var errs []error
	for name := range candidates {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		path := filepath.Join(dir, name)
		// An invocation idle past the window can still wake up and append. Re-stat so a file
		// that grew after the fold was read survives.
		listed, ok := modTimes[name]
		info, err := os.Stat(path)
		if !ok || err != nil || !info.ModTime().Equal(listed) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, &StoreError{Op: "prune", Path: path, Err: err})
		}
	}
	return errors.Join(errs...)
}

func (t Tie) key(rec Record) string {
	if t.Key == nil {
		return ""
	}
	return t.Key(rec)
}

func (t Tie) held(fold Fold) []string {
	if t.Held == nil {
		return nil
	}
	return t.Held(fold)
}

// pastCap names the files the count cap removes: everything past the newest maxFiles by
// newest fact, except keep and the newest agentFileFloor files holding agent events.
// Ties order by name so two prunes agree.
func pastCap(newest map[string]int64, holdsAgentEvents map[string]bool, maxFiles int, keep string) []string {
	ranked := make([]string, 0, len(newest))
	for name := range newest {
		ranked = append(ranked, name)
	}
	slices.SortFunc(ranked, func(a, b string) int {
		if c := cmp.Compare(newest[b], newest[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	var out []string
	agentFiles := 0
	for i, name := range ranked {
		if holdsAgentEvents[name] {
			agentFiles++
		}
		if i < maxFiles || name == keep || (holdsAgentEvents[name] && agentFiles <= agentFileFloor) {
			continue
		}
		out = append(out, name)
	}
	return out
}

// newestLegacyTs is the newest timestamp on a schema-1 file's lines, or zero when none
// decodes. [readFile] counts those lines without keeping them.
func newestLegacyTs(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	var newest int64
	br := bufio.NewReader(f)
	for {
		line, over, err := readLine(br, maxLineBytes)
		if !over {
			var dated struct {
				Ts int64 `json:"ts"`
			}
			if olderVersion(bytes.TrimSpace(line)) && json.Unmarshal(bytes.TrimSpace(line), &dated) == nil {
				newest = max(newest, dated.Ts)
			}
		}
		if err != nil {
			return newest
		}
	}
}

// prunableTogether reports whether every file naming one group is up for pruning, which
// is the only shape in which any of them may go.
func prunableTogether(candidates map[string]bool, files map[string]bool) bool {
	for name := range files {
		if !candidates[name] {
			return false
		}
	}
	return true
}
