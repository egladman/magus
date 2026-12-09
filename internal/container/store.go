package container

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

// Entry is one kept process layer, one line of layers.jsonl. Env values are
// held here and nowhere else, since promote prints them back.
type Entry struct {
	Key         string
	Parent      imagetypes.Digest
	Call        containertypes.Call
	DiffID      imagetypes.Digest
	Blob        imagetypes.Digest
	Size        int64
	ExitStatus  int
	Duration    time.Duration
	Tool        string
	ToolVersion string
}

type entryLine struct {
	Key            string                 `json:"key"`
	Parent         string                 `json:"parent"`
	Args           []string               `json:"args"`
	Env            map[string]string      `json:"env,omitempty"`
	Cwd            string                 `json:"cwd"`
	UID            int                    `json:"uid"`
	GID            int                    `json:"gid"`
	Network        containertypes.Network `json:"network"`
	Mounts         []entryMount           `json:"mounts,omitempty"`
	PersistentDirs []entryDir             `json:"persistent_dirs,omitempty"`
	DiffID         string                 `json:"diff_id"`
	Blob           string                 `json:"blob"`
	Size           int64                  `json:"size"`
	ExitStatus     int                    `json:"exit_status"`
	DurationMS     int64                  `json:"duration_ms"`
	Tool           string                 `json:"tool"`
	ToolVersion    string                 `json:"tool_version"`
}

// entryMount and entryDir hold the snake_case keys the types/container structs,
// which carry only buzz tags, do not.
type entryMount struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

type entryDir struct {
	Name        string `json:"name"`
	Destination string `json:"destination"`
}

func toEntryMounts(ms []containertypes.Mount) []entryMount {
	if ms == nil {
		return nil
	}
	out := make([]entryMount, len(ms))
	for i, m := range ms {
		out[i] = entryMount{Source: m.Source, Destination: m.Destination}
	}
	return out
}

func fromEntryMounts(ms []entryMount) []containertypes.Mount {
	if ms == nil {
		return nil
	}
	out := make([]containertypes.Mount, len(ms))
	for i, m := range ms {
		out[i] = containertypes.Mount{Source: m.Source, Destination: m.Destination}
	}
	return out
}

func toEntryDirs(ds []containertypes.PersistentDir) []entryDir {
	if ds == nil {
		return nil
	}
	out := make([]entryDir, len(ds))
	for i, d := range ds {
		out[i] = entryDir{Name: d.Name, Destination: d.Destination}
	}
	return out
}

func fromEntryDirs(ds []entryDir) []containertypes.PersistentDir {
	if ds == nil {
		return nil
	}
	out := make([]containertypes.PersistentDir, len(ds))
	for i, d := range ds {
		out[i] = containertypes.PersistentDir{Name: d.Name, Destination: d.Destination}
	}
	return out
}

// MarshalJSON writes e as one layers.jsonl object, each digest in its OCI string form.
func (e Entry) MarshalJSON() ([]byte, error) {
	p := e.Call.Process
	return json.Marshal(entryLine{
		Key: e.Key, Parent: e.Parent.String(),
		Args: p.Args, Env: p.Env, Cwd: p.Cwd, UID: p.User.UID, GID: p.User.GID,
		Network: e.Call.Network, Mounts: toEntryMounts(e.Call.Mounts), PersistentDirs: toEntryDirs(e.Call.PersistentDirs),
		DiffID: e.DiffID.String(), Blob: e.Blob.String(), Size: e.Size,
		ExitStatus: e.ExitStatus, DurationMS: e.Duration.Milliseconds(),
		Tool: e.Tool, ToolVersion: e.ToolVersion,
	})
}

// UnmarshalJSON reads one layers.jsonl object, refusing a digest with no algorithm.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var l entryLine
	if err := json.Unmarshal(data, &l); err != nil {
		return err
	}
	parent, err := parseDigest(l.Parent)
	if err != nil {
		return err
	}
	diffID, err := parseDigest(l.DiffID)
	if err != nil {
		return err
	}
	blob, err := parseDigest(l.Blob)
	if err != nil {
		return err
	}
	*e = Entry{
		Key: l.Key, Parent: parent,
		Call: containertypes.Call{
			Process: containertypes.Process{
				Args: l.Args, Env: l.Env, Cwd: l.Cwd,
				User: containertypes.User{UID: l.UID, GID: l.GID},
			},
			Network: l.Network, Mounts: fromEntryMounts(l.Mounts), PersistentDirs: fromEntryDirs(l.PersistentDirs),
		},
		DiffID: diffID, Blob: blob, Size: l.Size, ExitStatus: l.ExitStatus,
		Duration: time.Duration(l.DurationMS) * time.Millisecond,
		Tool:     l.Tool, ToolVersion: l.ToolVersion,
	}
	return nil
}

// parseDigest reads "algorithm:encoded"; "" is the unset digest.
func parseDigest(s string) (imagetypes.Digest, error) {
	if s == "" {
		return imagetypes.Digest{}, nil
	}
	alg, enc, ok := strings.Cut(s, ":")
	if !ok || alg == "" || enc == "" {
		return imagetypes.Digest{}, fmt.Errorf("container: %q is not an algorithm:encoded digest", s)
	}
	return imagetypes.Digest{Algorithm: alg, Encoded: enc}, nil
}

// Store is the process layers kept under a cache directory, in one append-only
// JSON Lines file. The last line per key wins. An append holds the file's lock,
// so writers in several processes are safe. Every read opens the file again, so
// a reopened Store sees what an earlier one wrote.
type Store struct {
	lines codeclines.Store[Entry]
	// err is why the lines store could not be built; every call returns it.
	err error
}

// NewStore opens no file: it names container/layers.jsonl under cacheDir.
func NewStore(cacheDir string) *Store {
	lines, err := codeclines.NewStore(codeclines.Config[Entry]{
		Path: filepath.Join(cacheDir, "container", "layers.jsonl"),
		Perm: 0o644,
		Key:  func(e Entry) string { return e.Key },
	})
	if err != nil {
		err = fmt.Errorf("container: store: %w", err)
	}
	return &Store{lines: lines, err: err}
}

// Path is the layers.jsonl file the Store reads and appends to.
func (s *Store) Path() string { return s.lines.Path() }

// Get answers the entry kept under key, and false on a miss. A file that does
// not exist yet holds nothing.
func (s *Store) Get(key string) (Entry, bool, error) {
	entries, err := s.live()
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range entries {
		if e.Key == key {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

// Put appends e as one line, creating the file and its directory. ctx bounds
// only the wait for the file's lock.
func (s *Store) Put(ctx context.Context, e Entry) error {
	if s.err != nil {
		return s.err
	}
	err := s.lines.Update(ctx, func([]Entry) []Entry { return []Entry{e} })
	if err != nil {
		return fmt.Errorf("container: store put %s: %w", e.Key, err)
	}
	return nil
}

// Nearest answers the entry over parent with exactly args, and failing that the
// entry over any parent with exactly args. The later line wins within each. It
// answers false when no entry has those args.
func (s *Store) Nearest(args []string, parent imagetypes.Digest) (Entry, bool, error) {
	entries, err := s.live()
	if err != nil {
		return Entry{}, false, err
	}
	var anyParent *Entry
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if !slices.Equal(e.Call.Process.Args, args) {
			continue
		}
		if e.Parent == parent {
			return e, true, nil
		}
		if anyParent == nil {
			anyParent = &entries[i]
		}
	}
	if anyParent != nil {
		return *anyParent, true, nil
	}
	return Entry{}, false, nil
}

// live is each key's last line, in the order those last lines were written.
func (s *Store) live() ([]Entry, error) {
	if s.err != nil {
		return nil, s.err
	}
	entries, err := s.lines.Load()
	if err != nil {
		return nil, fmt.Errorf("container: store read: %w", err)
	}
	return entries, nil
}
