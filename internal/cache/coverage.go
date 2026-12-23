package cache

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json/lines"
)

// CoverageFile is the coverage store's file under the store directory, which every
// checkout of a repository shares.
const CoverageFile = "coverage.jsonl"

// coverageAge is how long a coverage line stays live.
const coverageAge = 14 * 24 * time.Hour

// Coverage is what one recorded run read, the line its invocation writes to the coverage
// store when it finishes. A reader compares content ids against it and reads no file.
type Coverage struct {
	Ref       string   `json:"ref"`
	Project   string   `json:"project"`
	Target    string   `json:"target"`
	Spell     string   `json:"spell,omitempty"`
	ExtraArgs []string `json:"extra_args,omitempty"`
	Lease     string   `json:"lease,omitempty"`
	Key       string   `json:"key,omitempty"`
	// Revision is what the run's tree was checked out at, and Dirty that the tree held
	// uncommitted edits. A path Edited and Unknown leave out was, at the run, as Revision
	// holds it.
	Revision    string `json:"revision,omitempty"`
	Dirty       bool   `json:"dirty,omitempty"`
	Failed      bool   `json:"failed,omitempty"`
	Cached      bool   `json:"cached,omitempty"`
	TimestampMs int64  `json:"timestamp_ms"`
	DurationMs  int64  `json:"duration_ms"`
	// Edited maps each workspace path the run read or wrote, and its tree held unlike
	// Revision, to its content id. "" marks a path the tree lacked. Unknown lists the
	// edited paths whose content at the run has no id. Unidentified marks a run whose
	// edits have none. A failed run's line has none of them.
	Edited       map[string]string `json:"edited,omitempty"`
	Unknown      []string          `json:"unknown,omitempty"`
	Unidentified bool              `json:"unidentified,omitempty"`
}

// storeKey is one input state of one step: a rerun of it replaces the line.
func (c Coverage) storeKey() string {
	return strings.Join([]string{c.Key, c.Revision, c.Lease, strings.Join(c.ExtraArgs, "\x00")}, "\x01")
}

// AgedStore is the JSON Lines store of T in file under storeDir. A rerun of a key
// replaces its line, and a line stays live for age past the time stamp names.
func AgedStore[T any](storeDir, file string, key func(T) string, stamp func(T) time.Time, age time.Duration) (lines.Store[T], error) {
	now := time.Now()
	return lines.NewStore(lines.Config[T]{
		Path: filepath.Join(storeDir, file),
		Perm: 0o644,
		Key:  key,
		Log:  slog.With(attr.Component("magus")),
	}, lines.WithLive(func(v T) bool { return now.Sub(stamp(v)) < age }))
}

func coverageStore(storeDir string) (lines.Store[Coverage], error) {
	return AgedStore(storeDir, CoverageFile, Coverage.storeKey, func(c Coverage) time.Time { return time.UnixMilli(c.TimestampMs) }, coverageAge)
}

// ReadCoverage is every live line of the coverage store under storeDir, none when it
// holds no store yet.
func ReadCoverage(storeDir string) ([]Coverage, error) {
	store, err := coverageStore(storeDir)
	if err != nil {
		return nil, err
	}
	return store.Load()
}

// EditedFile is one workspace path the tree held unlike the run's revision when the
// invocation finished. Sum is its sha256 as a cache key's src line spells one.
type EditedFile struct {
	ID, Sum        string
	Present, Known bool
	ModMs          int64
}

// pendingCoverage is a recorded step whose line waits for the invocation's edited files.
// sources is the content sum its key held per workspace path, nil when a source moved
// while it ran.
type pendingCoverage struct {
	line    Coverage
	sources map[string]string
}

type coverageQueue struct {
	mu      sync.Mutex
	pending []pendingCoverage
}

func (q *coverageQueue) add(p pendingCoverage) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = append(q.pending, p)
}

func (q *coverageQueue) take() []pendingCoverage {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.pending
	q.pending = nil
	return out
}

// queueCoverage holds d's line until RecordCoverage. keyLines are the lines d's key
// hashed, and settled is false when a source moved while it ran.
func (c *Cache) queueCoverage(d OutputDescriptor, keyLines []string, settled bool) {
	p := pendingCoverage{line: Coverage{
		Ref: d.Ref, Project: d.Project, Target: d.Target, Spell: d.Spell, ExtraArgs: slices.Clone(d.ExtraArgs),
		Lease: d.Lease, Key: d.Key, Revision: d.Revision, Dirty: d.Dirty, Failed: d.Failed, Cached: d.Cached,
		TimestampMs: d.TimestampMs, DurationMs: d.DurationMs,
	}}
	if settled {
		p.sources = map[string]string{}
		for _, line := range keyLines {
			if path, sum, ok := keyedSource(line); ok {
				p.sources[path] = sum
			}
		}
	}
	c.coverage.add(p)
}

// keyedSource is the path and content sum of a key's src line.
func keyedSource(line string) (path, sum string, ok bool) {
	identity, value := splitKeyInput(line)
	path, ok = strings.CutPrefix(identity, "src:")
	if !ok || identity == line {
		return "", "", false
	}
	sum, _, _ = strings.Cut(value, ":")
	return path, sum, sum != ""
}

// RecordCoverage writes the line of every step this cache recorded since the last call.
// edited is the tree's edits against the runs' revision at the invocation's end, keyed by
// workspace path. identified is false when the version control names no content ids, and
// a dirty run then records none.
func (c *Cache) RecordCoverage(ctx context.Context, edited map[string]EditedFile, identified bool) error {
	pending := c.coverage.take()
	if len(pending) == 0 || c.store == "" {
		return nil
	}
	out := make([]Coverage, len(pending))
	for i, p := range pending {
		out[i] = p.settle(edited, identified)
	}
	store, err := coverageStore(c.store)
	if err != nil {
		return err
	}
	return store.Update(ctx, func([]Coverage) []Coverage { return out })
}

// settle fills a passing dirty run's Edited and Unknown. A path counts as read when its key holds
// the path's sum, and as written when it changed during the run. A path gone and never
// keyed was gone then.
func (p pendingCoverage) settle(edited map[string]EditedFile, identified bool) Coverage {
	line := p.line
	if !line.Dirty || line.Failed {
		return line
	}
	if !identified || p.sources == nil {
		line.Unidentified = true
		return line
	}
	started, finished := line.TimestampMs-line.DurationMs, line.TimestampMs
	line.Edited = map[string]string{}
	for path, f := range edited {
		sum, keyed := p.sources[path]
		switch {
		case !f.Known:
			line.Unknown = append(line.Unknown, path)
		case !f.Present && !keyed:
			line.Edited[path] = ""
		case f.Present && keyed && sum == f.Sum, f.Present && f.ModMs >= started && f.ModMs <= finished:
			line.Edited[path] = f.ID
		default:
			line.Unknown = append(line.Unknown, path)
		}
	}
	slices.Sort(line.Unknown)
	return line
}
