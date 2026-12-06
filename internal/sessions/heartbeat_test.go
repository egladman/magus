package sessions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stampLines(t *testing.T, root string) int {
	t.Helper()
	store, err := heartbeatStore(root)
	require.NoError(t, err)
	read, err := codeclines.Read(store.Path())
	require.NoError(t, err)
	return len(read.Lines)
}

func TestStampHeartbeatThrottle(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	ctx := context.Background()
	at := time.Unix(1_800_000_000, 0)
	stamp := func(session, lease string, after time.Duration) {
		StampHeartbeat(ctx, root, Heartbeat{Session: session, Lease: lease, At: at.Add(after)})
	}

	stamp("s1", "job-a", 0)
	assert.Equal(t, 1, stampLines(t, root), "the first call stamps")
	stamp("s1", "job-a", 59*time.Second)
	assert.Equal(t, 1, stampLines(t, root), "a call inside the minute adds nothing")
	stamp("s1", "job-a", time.Minute)
	assert.Equal(t, 2, stampLines(t, root), "a call a minute on stamps again")
	stamp("s2", "job-a", 5*time.Second)
	stamp("s1", "job-b", 5*time.Second)
	assert.Equal(t, 4, stampLines(t, root), "another session or lease has its own throttle")

	store, err := heartbeatStore(root)
	require.NoError(t, err)
	got, err := store.Load()
	require.NoError(t, err)
	require.Len(t, got, 3, "the last line per pair is the entry")
	assert.Equal(t, at.Add(time.Minute).Unix(), got[0].At.Unix())
}

func TestStampHeartbeatSkipsWhatItCannotKey(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	StampHeartbeat(context.Background(), root, Heartbeat{Session: "", Lease: "job-a", At: time.Now()})
	StampHeartbeat(context.Background(), root, Heartbeat{Session: "s1", Lease: "", At: time.Now()})
	StampHeartbeat(context.Background(), "", Heartbeat{Session: "s1", Lease: "job-a", At: time.Now()})
	assert.Zero(t, stampLines(t, root))
}

func TestStampHeartbeatStoreErrorDoesNotPanic(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "state")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
	t.Setenv("XDG_STATE_HOME", blocker)
	assert.NotPanics(t, func() {
		StampHeartbeat(context.Background(), t.TempDir(), Heartbeat{Session: "s1", Lease: "job-a", At: time.Now()})
	})
}

func TestHeartbeatJSONRoundTrip(t *testing.T) {
	in := Heartbeat{Session: "s1", Lease: "job-a", Transcript: "/t.jsonl", At: time.Unix(1_800_000_000, 0)}
	raw, err := in.MarshalJSON()
	require.NoError(t, err)
	assert.JSONEq(t, `{"session":"s1","lease":"job-a","transcript":"/t.jsonl","at":1800000000}`, string(raw))
	var out Heartbeat
	require.NoError(t, out.UnmarshalJSON(raw))
	assert.True(t, in.At.Equal(out.At))
	out.At = in.At
	assert.Equal(t, in, out)
}

// Past heartbeatMaxEntries pairs, a stamp rewrites the store by rename to the newest pairs,
// one line each, dropping any older than heartbeatRetain.
func TestStampHeartbeatCompactsPastItsBound(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	store, err := heartbeatStore(root)
	require.NoError(t, err)

	lines := make([][]byte, 0, heartbeatMaxEntries+1)
	stale, err := Heartbeat{Session: "s", Lease: "stale", At: now.Add(-heartbeatRetain - time.Hour)}.MarshalJSON()
	require.NoError(t, err)
	lines = append(lines, stale)
	for i := range heartbeatMaxEntries {
		line, err := Heartbeat{Session: "s", Lease: fmt.Sprintf("job-%d", i), At: now.Add(time.Duration(i-heartbeatMaxEntries) * time.Second)}.MarshalJSON()
		require.NoError(t, err)
		lines = append(lines, line)
	}
	require.NoError(t, codeclines.Rewrite(store.Path(), lines, heartbeatPerm))

	StampHeartbeat(ctx, root, Heartbeat{Session: "s", Lease: "newest", At: now})
	assert.Equal(t, heartbeatMaxEntries, stampLines(t, root), "the store holds its bound, one line per pair")
	got, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, "job-1", got[0].Lease, "the stale stamp and the oldest pair went")
	assert.Equal(t, "newest", got[len(got)-1].Lease)
}
