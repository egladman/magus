package jobs

import (
	"context"
	"slices"
	"time"

	"github.com/egladman/magus/libs/safetyscissors/job"
)

// Snapshot is the job store as one reader already read it, pinned onto a context so code
// running inside that reader sees the same rows instead of opening the store again.
type Snapshot struct {
	Rows []job.Job
	// Attempts are the tries the store held, as [Store.Attempts] read them.
	Attempts []job.Attempt
	// Err is why the store could not be read, nil when it could.
	Err error
}

// Clone returns a copy whose rows share nothing with s, for a reader that may keep or
// edit them.
func (s Snapshot) Clone() Snapshot {
	rows := make([]job.Job, len(s.Rows))
	for i, row := range s.Rows {
		rows[i] = row.Clone()
	}
	tries := make([]job.Attempt, len(s.Attempts))
	for i, a := range s.Attempts {
		tries[i] = a.Clone()
	}
	return Snapshot{Rows: rows, Attempts: tries, Err: s.Err}
}

// ReadSnapshot reads store's rows, swept as [Store.List] sweeps them, and
// its tries as [Store.HeldAttempts] reads them.
func ReadSnapshot(ctx context.Context, store *Store) Snapshot {
	rows, err := store.List(ctx, job.IncludingEnded())
	if err != nil {
		return Snapshot{Err: err}
	}
	tries, err := store.HeldAttempts(ctx, rows, time.Now().Unix())
	return Snapshot{Rows: rows, Attempts: tries, Err: err}
}

// HeldAttempts is [Store.Attempts] with each running try of a row [Store.Unheld] names
// in rows read as ended at now. Such a read carries no End, only an end reason saying so: it
// is read, never written, as a deadline's end is.
func (s *Store) HeldAttempts(ctx context.Context, rows []job.Job, now int64) ([]job.Attempt, error) {
	tries, err := s.Attempts(ctx)
	if err != nil {
		return tries, err
	}
	return unheldAttempts(tries, s.Unheld(rows), now), nil
}

// unheldEndReason is the end_reason [Store.HeldAttempts] reads onto the try of a row
// nobody holds.
const unheldEndReason = "no binding names its job, so no session holds it"

// unheldAttempts is attempts with each running try of a job in unheld read at now.
func unheldAttempts(attempts []job.Attempt, unheld []string, now int64) []job.Attempt {
	if len(unheld) == 0 {
		return attempts
	}
	out := make([]job.Attempt, len(attempts))
	for i, a := range attempts {
		out[i] = a
		if a.Running() && slices.Contains(unheld, a.Job) {
			out[i].Status.Ended = max(now, a.Status.Started)
			out[i].Status.EndReason = unheldEndReason
		}
	}
	return out
}

type snapshotKey struct{}

// WithSnapshot pins snap onto ctx. A job-store member reached under it answers from the
// pinned rows and refuses every write.
func WithSnapshot(ctx context.Context, snap Snapshot) context.Context {
	return context.WithValue(ctx, snapshotKey{}, snap)
}

// SnapshotFromContext returns the pinned snapshot, and false when nothing is pinned. Its
// rows are the pinned ones, shared with every other reader under ctx: read them, and
// Clone before handing them to code that may keep or edit them.
func SnapshotFromContext(ctx context.Context) (Snapshot, bool) {
	snap, ok := ctx.Value(snapshotKey{}).(Snapshot)
	return snap, ok
}

// HasSnapshot reports whether a snapshot is pinned.
func HasSnapshot(ctx context.Context) bool {
	_, ok := ctx.Value(snapshotKey{}).(Snapshot)
	return ok
}
