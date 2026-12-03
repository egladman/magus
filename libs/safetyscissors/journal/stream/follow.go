package stream

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/safetyscissors/journal"
)

// runLogExt is the suffix of one invocation's union event log.
const runLogExt = ".jsonl"

// Follower turns the workspace's run-log directory into a live event stream. The
// directory is the bus: every magus process appends its invocation to
// <cacheDir>/runs/<inv>.jsonl, so a follower sees runs from any terminal, editor or the
// server, with no socket or token. A subscriber wanting lower latency than a poll can
// take the server socket instead.
//
//   - Output lines lag: the file sink flushes every kind but output, so output arrives
//     when a bufio page fills or the run ends.
//   - A partially written line is never emitted: reads stop at the last newline and
//     resume there.
//
// A Follower is not safe for concurrent use; one goroutine drives it.
type Follower struct {
	dir       string
	workspace string
	offsets   map[string]int64
}

// NewFollower returns a Follower over runsDir, stamping workspace on every event. It
// touches no files until Replay or Follow, so a workspace that never ran anything is not
// an error.
func NewFollower(runsDir, workspace string) *Follower {
	return &Follower{dir: runsDir, workspace: workspace, offsets: map[string]int64{}}
}

// Replay emits the events already on disk from the newest limit invocations, oldest
// event first, and leaves the Follower at the end of each file so a later Follow does
// not repeat them. A limit of 0 or less replays every retained invocation. Order is by
// file modification time, since a running invocation has no final timestamp.
func (f *Follower) Replay(ctx context.Context, limit int, emit func(Event) error) error {
	logs, err := f.logs()
	if err != nil {
		return err
	}
	if limit > 0 && len(logs) > limit {
		// Follow re-lists the whole directory, so an excluded log left at offset zero
		// drains in full on the first tick.
		f.skip(logs[:len(logs)-limit])
		logs = logs[len(logs)-limit:]
	}
	for _, name := range logs {
		if err := f.drain(ctx, name, emit); err != nil {
			return err
		}
	}
	return nil
}

// Skip positions the Follower at the end of every log on disk without emitting, so
// Follow reports only what happens next.
func (f *Follower) Skip() error {
	logs, err := f.logs()
	if err != nil {
		return err
	}
	f.skip(logs)
	return nil
}

// skip positions the Follower past the current end of each named log. One it cannot
// stat stays unpositioned, so it replays whole rather than being lost.
func (f *Follower) skip(names []string) {
	for _, name := range names {
		info, err := os.Stat(filepath.Join(f.dir, name))
		if err != nil {
			continue
		}
		f.offsets[name] = info.Size()
	}
}

// Follow polls the run-log directory every interval and emits what appears, blocking
// until ctx is cancelled, and returns nil then. An interval of zero or less is an error.
// An emit error, which is the subscriber's pipe closing, stops the follow and is
// returned, as is a directory or log that does not read. A log removed between listing
// and read is passed over, since rotation removes logs.
func (f *Follower) Follow(ctx context.Context, interval time.Duration, emit func(Event) error) error {
	if interval <= 0 {
		return fmt.Errorf("follow %s: the poll interval must be positive, got %s", f.dir, interval)
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			logs, err := f.logs()
			if err != nil {
				return err
			}
			for _, name := range logs {
				if err := f.drain(ctx, name, emit); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
			}
		}
	}
}

// logs lists the run logs oldest-modified first. A missing directory is an empty list: a
// follower attached to a workspace never run should wait rather than exit.
func (f *Follower) logs() ([]string, error) {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	type stamped struct {
		name string
		mod  time.Time
	}
	var found []stamped
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != runLogExt {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found = append(found, stamped{e.Name(), info.ModTime()})
	}
	slices.SortFunc(found, func(a, b stamped) int { return a.mod.Compare(b.mod) })
	names := make([]string, len(found))
	for i, s := range found {
		names[i] = s.name
	}
	return names, nil
}

// drain reads whatever is new in one log and emits it, advancing the stored offset to
// the last complete line. A log that is gone is forgotten; any other read failure is the
// error.
func (f *Follower) drain(ctx context.Context, name string, emit func(Event) error) error {
	records, next, err := journal.RecordsSince(ctx, f.dir, strings.TrimSuffix(name, runLogExt), f.offsets[name])
	if errors.Is(err, fs.ErrNotExist) {
		delete(f.offsets, name)
		return nil
	}
	if err != nil {
		return err
	}
	f.offsets[name] = next
	for r, err := range records {
		// A line that does not decode is skipped here and nowhere else: magus
		// doctor reads with Records and reports it.
		if errors.Is(err, lines.ErrUndecodable) {
			continue
		}
		if err != nil {
			return err
		}
		se, ok := fromJournal(f.workspace, r)
		if !ok {
			continue
		}
		if err := emit(se); err != nil {
			return err
		}
	}
	return nil
}
