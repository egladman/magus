package container

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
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
// JSON Lines file. The last line per key wins.
type Store struct {
	path string
}

// NewStore opens no file: it names container/layers.jsonl under cacheDir.
func NewStore(cacheDir string) *Store {
	return &Store{path: filepath.Join(cacheDir, "container", "layers.jsonl")}
}

// Path is the layers.jsonl file the Store reads and appends to.
func (s *Store) Path() string { return s.path }

// Get answers the entry kept under key, and false on a miss.
//
// The first slice has not built the reader: every key misses.
func (s *Store) Get(key string) (Entry, bool, error) {
	return Entry{}, false, nil
}

// Put appends e as one line.
func (s *Store) Put(e Entry) error {
	return notBuilt("store put")
}

// Nearest answers the entry over parent whose args are closest to args, and false
// when none is.
//
// The first slice has not built the reader: every call misses.
func (s *Store) Nearest(args []string, parent imagetypes.Digest) (Entry, bool, error) {
	return Entry{}, false, nil
}
