package sessions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/xdg"
)

// heartbeatInterval is the most often a (session, lease) pair is stamped. A stamp costs a
// lock, a read and an append, too much for every tool call.
const heartbeatInterval = time.Minute

// Heartbeat is one stamp: the session made a call under lease at At. The last stamp per
// (session, lease) is the entry.
type Heartbeat struct {
	Session string
	Lease   string
	// Transcript is the host's transcript of the session, which the silent-row report
	// reads for background commands still running. Empty when the host named none.
	Transcript string
	At         time.Time
}

type heartbeatJSON struct {
	Session    string `json:"session"`
	Lease      string `json:"lease"`
	Transcript string `json:"transcript,omitempty"`
	At         int64  `json:"at"`
}

// MarshalJSON writes At as unix seconds, which is all the throttle and the report resolve.
func (h Heartbeat) MarshalJSON() ([]byte, error) {
	return json.Marshal(heartbeatJSON{Session: h.Session, Lease: h.Lease, Transcript: h.Transcript, At: h.At.Unix()})
}

// UnmarshalJSON reads a stamp written by MarshalJSON.
func (h *Heartbeat) UnmarshalJSON(b []byte) error {
	var raw heartbeatJSON
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*h = Heartbeat{Session: raw.Session, Lease: raw.Lease, Transcript: raw.Transcript, At: time.Unix(raw.At, 0)}
	return nil
}

func (h Heartbeat) key() string { return fmt.Sprintf("%s\x00%s", h.Session, h.Lease) }

// heartbeatStore is the stamps of the workspace at root, one file per workspace under the
// user state dir. No cache wipe should erase a fact about a live session.
func heartbeatStore(root string) (file.JSONL[Heartbeat], error) {
	stateBase, err := xdg.StateDir()
	if err != nil {
		return file.JSONL[Heartbeat]{}, fmt.Errorf("resolve the user state dir for the session heartbeat: %w", err)
	}
	sum := sha256.Sum256([]byte(root))
	return file.NewJSONL(codeclines.Config[Heartbeat]{
		Log:  slog.With(attr.Component("magus")),
		Path: filepath.Join(stateBase, "magus", "heartbeat", fmt.Sprintf("%s.jsonl", hex.EncodeToString(sum[:8]))),
		Perm: heartbeatPerm,
		Key:  Heartbeat.key,
	})
}

// heartbeatPerm is the stamp file's mode: a session id is private to its owner.
const heartbeatPerm os.FileMode = 0o600

// StampHeartbeat records a call by h's session under its lease, at most once per
// [heartbeatInterval] for the pair. A store error is logged and never fails the caller.
func StampHeartbeat(ctx context.Context, root string, h Heartbeat) {
	if root == "" || h.Session == "" || h.Lease == "" {
		return
	}
	if err := stampHeartbeatAt(ctx, root, h); err != nil {
		slog.With(attr.Component("magus")).WarnContext(ctx, "session heartbeat not stamped", attr.Error(err))
	}
}

func stampHeartbeatAt(ctx context.Context, root string, h Heartbeat) error {
	store, err := heartbeatStore(root)
	if err != nil {
		return err
	}
	// Read without the lock first: nearly every call finds its pair already stamped.
	entries, err := store.Load()
	if err == nil && fresh(entries, h) {
		return nil
	}
	if err := store.Update(ctx, func(entries []Heartbeat) []Heartbeat {
		if fresh(entries, h) {
			return nil
		}
		return []Heartbeat{h}
	}); err != nil {
		return err
	}
	if len(entries) < heartbeatMaxEntries {
		return nil
	}
	return compactHeartbeats(ctx, store, h.At)
}

// fresh reports whether entries already hold a stamp for h's pair inside the interval.
func fresh(entries []Heartbeat, h Heartbeat) bool {
	return slices.ContainsFunc(entries, func(e Heartbeat) bool {
		return e.key() == h.key() && h.At.Sub(e.At) < heartbeatInterval
	})
}

// heartbeatMaxEntries bounds the pairs the store keeps. Nothing ends a pair, so past this
// the oldest go.
const heartbeatMaxEntries = 1024

// heartbeatRetain is how old a stamp a compaction keeps whatever the count.
const heartbeatRetain = 7 * 24 * time.Hour

// compactHeartbeats rewrites the store by rename to its last line per pair. It drops each
// stamp older than [heartbeatRetain] before now, then the oldest past
// [heartbeatMaxEntries].
func compactHeartbeats(ctx context.Context, store file.JSONL[Heartbeat], now time.Time) error {
	return file.WithLock(ctx, fmt.Sprintf("%s.lock", store.Path()), file.LockWait, func() error {
		entries, err := store.Load()
		if err != nil {
			return err
		}
		kept := slices.DeleteFunc(entries, func(e Heartbeat) bool { return now.Sub(e.At) > heartbeatRetain })
		slices.SortStableFunc(kept, func(a, b Heartbeat) int { return a.At.Compare(b.At) })
		kept = kept[max(0, len(kept)-heartbeatMaxEntries):]
		lines := make([][]byte, 0, len(kept))
		for _, e := range kept {
			line, err := e.MarshalJSON()
			if err != nil {
				return err
			}
			lines = append(lines, line)
		}
		return codeclines.Rewrite(store.Path(), lines, heartbeatPerm)
	})
}

// NewestHeartbeat is the newest stamp under row's lease, read from the store of the checkout
// its holder took it in and from workspace's. False when neither holds one.
func NewestHeartbeat(row jobtypes.Job, workspace string) (Heartbeat, bool) {
	var newest Heartbeat
	for _, root := range slices.Compact([]string{row.CheckoutRoot, workspace}) {
		if root == "" {
			continue
		}
		store, err := heartbeatStore(root)
		if err != nil {
			continue
		}
		stamps, err := store.Load()
		if err != nil {
			continue
		}
		for _, s := range stamps {
			if s.Lease == row.ID && s.At.After(newest.At) {
				newest = s
			}
		}
	}
	return newest, newest.Lease != ""
}

// Heartbeats is every stamp in the store of the workspace at root.
func Heartbeats(root string) ([]Heartbeat, error) {
	store, err := heartbeatStore(root)
	if err != nil {
		return nil, err
	}
	return store.Load()
}
