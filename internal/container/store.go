package container

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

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
	Key            string                         `json:"key"`
	Parent         string                         `json:"parent"`
	Args           []string                       `json:"args"`
	Env            map[string]string              `json:"env,omitempty"`
	Cwd            string                         `json:"cwd"`
	UID            int                            `json:"uid"`
	GID            int                            `json:"gid"`
	Network        containertypes.Network         `json:"network"`
	Mounts         []containertypes.Mount         `json:"mounts,omitempty"`
	PersistentDirs []containertypes.PersistentDir `json:"persistent_dirs,omitempty"`
	DiffID         string                         `json:"diff_id"`
	Blob           string                         `json:"blob"`
	Size           int64                          `json:"size"`
	ExitStatus     int                            `json:"exit_status"`
	DurationMS     int64                          `json:"duration_ms"`
	Tool           string                         `json:"tool"`
	ToolVersion    string                         `json:"tool_version"`
}

// MarshalJSON writes e as one layers.jsonl object, each digest in its OCI string form.
func (e Entry) MarshalJSON() ([]byte, error) {
	p := e.Call.Process
	return json.Marshal(entryLine{
		Key: e.Key, Parent: e.Parent.String(),
		Args: p.Args, Env: p.Env, Cwd: p.Cwd, UID: p.User.UID, GID: p.User.GID,
		Network: e.Call.Network, Mounts: e.Call.Mounts, PersistentDirs: e.Call.PersistentDirs,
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
			Network: l.Network, Mounts: l.Mounts, PersistentDirs: l.PersistentDirs,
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
// JSON Lines file. The last line per key wins. It is safe for concurrent use
// within one process; every read opens the file again, so a reopened Store sees
// what an earlier one wrote.
type Store struct {
	path string
	mu   sync.Mutex
}

// NewStore opens no file: it names container/layers.jsonl under cacheDir.
func NewStore(cacheDir string) *Store {
	return &Store{path: filepath.Join(cacheDir, "container", "layers.jsonl")}
}

// Path is the layers.jsonl file the Store reads and appends to.
func (s *Store) Path() string { return s.path }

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

// Put appends e as one line, creating the file and its directory.
func (s *Store) Put(e Entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("container: store put %s: %w", e.Key, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("container: store put: %w", err)
	}
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("container: store put: %w", err)
	}
	_, werr := f.Write(append(line, '\n'))
	cerr := f.Close()
	if werr != nil {
		return fmt.Errorf("container: store put: %w", werr)
	}
	if cerr != nil {
		return fmt.Errorf("container: store put: %w", cerr)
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

// live reads the file and keeps each key's last line, in the order those last
// lines were written.
func (s *Store) live() ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("container: store read: %w", err)
	}
	defer f.Close()
	var all []Entry
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, rerr := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var e Entry
			if err := json.Unmarshal(line, &e); err != nil {
				return nil, fmt.Errorf("container: %s line %d: %w", s.path, n, err)
			}
			all = append(all, e)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, fmt.Errorf("container: store read: %w", rerr)
		}
	}
	seen := map[string]bool{}
	var kept []Entry
	for i := len(all) - 1; i >= 0; i-- {
		if seen[all[i].Key] {
			continue
		}
		seen[all[i].Key] = true
		kept = append(kept, all[i])
	}
	slices.Reverse(kept)
	return kept, nil
}
