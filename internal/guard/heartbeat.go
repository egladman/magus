package guard

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/sessions"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// SilentLeaseAfter is how long a lease's session must go without a judged
// tool call before `magus server status` reports the lease as silent. A
// session waiting on a long foreground command makes no call, so a short
// figure would report a slow worker as dead. It is a starting figure for the
// shadow measurement to tune. Background commands count as alive separately.
const SilentLeaseAfter = 30 * time.Minute

// deadOwners is each of owners other than exclude holding rel whose holder [deadHolder]
// judges dead at now.
func deadOwners(at location, owners []jobtypes.Job, rel, exclude string, now time.Time) []jobs.DeadHolder {
	var out []jobs.DeadHolder
	store := jobs.NewStore(at.jobs())
	for _, row := range owners {
		if row.ID == exclude {
			continue
		}
		if _, ok, err := declarationCovering(row.HardPaths(), rel); err != nil || !ok {
			continue
		}
		if d, ok := deadHolder(store, at, row, now); ok {
			out = append(out, d)
		}
	}
	return out
}

// clearHolderStopped takes the stamp off who's row. A store error is
// logged, since it must never fail a judgment.
func clearHolderStopped(ctx context.Context, at location, who hookAttribution) {
	if at.cacheDir == "" {
		return
	}
	if err := jobs.NewStore(at.jobs()).ClearHolderStopped(ctx, who.caller()); err != nil {
		slog.With(attr.Component("magus")).WarnContext(ctx, "holder's stop stamp not cleared", attr.Error(err))
	}
}

// deadHolder judges row's holder dead at now: its session ended, its
// stop passed [SilentLeaseAfter], or it went silent that long with no
// background command. An untaken row, a server's and an unread
// transcript are never dead.
func deadHolder(store *jobs.Store, at location, row jobtypes.Job, now time.Time) (jobs.DeadHolder, bool) {
	if !jobs.Editing(row) || row.Registered == 0 || row.ServerRun() {
		return jobs.DeadHolder{}, false
	}
	if since, ok := store.SessionEnded(row.ID); ok {
		return jobs.DeadHolder{Row: row, Since: since, Why: "its holder's session ended"}, true
	}
	if stopped := time.Unix(row.HolderStopped, 0); row.HolderStopped != 0 && now.Sub(stopped) > SilentLeaseAfter {
		return jobs.DeadHolder{Row: row, Since: row.HolderStopped, Why: fmt.Sprintf("its holder stopped %s ago, past %s, and nobody continued it",
			now.Sub(stopped).Round(time.Second), SilentLeaseAfter)}, true
	}
	s, ok := sessions.NewestHeartbeat(row, at.workspace)
	if !ok || now.Sub(s.At) <= SilentLeaseAfter || s.Transcript == "" {
		return jobs.DeadHolder{}, false
	}
	if tasks, err := sessions.LiveBackgroundTasks(s.Transcript, at.cacheDir, now); err != nil || len(tasks) > 0 {
		return jobs.DeadHolder{}, false
	}
	return jobs.DeadHolder{Row: row, Since: s.At.Unix(), Why: fmt.Sprintf("its session %s made no judged call for %s, past %s, and runs no background command",
		s.Session, now.Sub(s.At).Round(time.Second), SilentLeaseAfter)}, true
}

// SilentLease is a leased row whose session made no judged call for longer than the
// threshold, and had no background command running.
type SilentLease struct {
	Lease   string `json:"lease"`
	Session string `json:"session"`
	// LastSeen is the session's newest stamp under the lease.
	LastSeen time.Time `json:"last_seen"`
	// SilentSeconds is how long before the report the session was last seen.
	SilentSeconds int64 `json:"silent_seconds"`
	// BackgroundNote says the transcript could not be read for background commands, so the
	// row is reported without knowing whether one still runs. Empty when it was read.
	BackgroundNote string `json:"background_note,omitempty"`
}

// SilentLeases reports the rows of rows still being edited whose session was last stamped
// more than after before now and whose transcript shows no background command running.
// It reports and ends nothing. A row never stamped is not silent, only unobserved: stamps
// begin with the guard that writes them, and a row older than that has none.
//
// The workspace's stamps are read from the user state dir; cacheDir is the host-scratch
// directory the transcript reader keeps its own state in.
func SilentLeases(root, cacheDir string, rows []jobtypes.Job, now time.Time, after time.Duration) ([]SilentLease, error) {
	stamps, err := sessions.Heartbeats(root)
	if err != nil {
		return nil, err
	}
	newest := map[string]sessions.Heartbeat{}
	for _, s := range stamps {
		if cur, ok := newest[s.Lease]; !ok || s.At.After(cur.At) {
			newest[s.Lease] = s
		}
	}
	var out []SilentLease
	for _, row := range rows {
		s, ok := newest[row.ID]
		if !ok || !jobs.Editing(row) || row.ServerRun() || now.Sub(s.At) <= after {
			continue
		}
		silent := SilentLease{Lease: row.ID, Session: s.Session, LastSeen: s.At, SilentSeconds: int64(now.Sub(s.At).Seconds())}
		if s.Transcript != "" {
			tasks, err := sessions.LiveBackgroundTasks(s.Transcript, cacheDir, now)
			if err != nil {
				silent.BackgroundNote = fmt.Sprintf("transcript not read for background commands: %v", err)
			} else if len(tasks) > 0 {
				continue
			}
		} else {
			silent.BackgroundNote = "the host named no transcript, so background commands were not counted"
		}
		out = append(out, silent)
	}
	return out, nil
}
