package jobs

import (
	"context"
	"fmt"
	"slices"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
)

// endedSource is the attention source of every row magus files when it ends work whose
// owner went away or whose deadline passed.
const endedSource = "magus/ownership"

// heldSource is the attention source of a knock: a caller outside a holder's job tree needs
// a path or output the holder holds.
const heldSource = "magus/held"

// NoteEnded files one attention row in the repository at root saying magus ended work
// lease owned, for whoever reads the queue: the root session, which otherwise learns of
// it only by polling. The same message noted twice is one row (see
// [sessions.RequestID]), so two processes ending the same work raise it once.
//
// Best effort: a repository with no session store, or a write that fails, files nothing,
// since the ending itself already happened and is recorded where it happened.
func NoteEnded(ctx context.Context, root, lease, message string) {
	noteAttention(ctx, root, endedSource, lease, message)
}

// NoteHeld files one attention row in the repository at root for treeRoot, the root of a
// holder's job tree, saying what a caller outside that tree needs from it: the caller
// cannot verify or end a job outside its own tree, so only treeRoot can release it. The
// same message noted twice is one row. Best effort, as [NoteEnded] is.
func NoteHeld(ctx context.Context, root, treeRoot, message string) {
	noteAttention(ctx, root, heldSource, treeRoot, message)
}

func noteAttention(ctx context.Context, root, source, lease, message string) {
	if root == "" {
		return
	}
	dir, err := sessions.Dir(root)
	if err != nil {
		return
	}
	_, _, _ = sessions.OpenRequest(ctx, dir, source, sessions.AttentionOpen{
		Outcome:  string(types.OutcomeFailed),
		Severity: string(types.SeverityWarning),
		Source:   source,
		Lease:    lease,
		Message:  message,
	}, session.InvocationStart{Origin: recorder.LocalOrigin(ctx), Workspace: root})
}

// noteEnded is [NoteEnded] for a row this store ended.
func (s *Store) noteEnded(id, reason string) {
	NoteEnded(context.Background(), s.root, id, fmt.Sprintf("magus ended job %s: %s", id, reason))
}

// EndSession ends the job c's record binds it to, now that c's session is over, and
// turns the record into a tombstone so nothing is graded as c until a session binds
// again. It reports the row and true when it ended one. A subagent's stop never
// comes here: [Store.StampHolderStopped] takes it.
//
// Only a row c took and is still editing ends: a declared row nobody took is the
// forker's, and an exited one already returned its result. The end_reason opens with
// [job.EndReasonSessionEnded], which is what lets a resumed session's next
// `magus job exec` take the row back.
//
// An identity-less caller ends nothing: its record is the checkout's, shared by every
// such caller there, so one caller's end says nothing about the rest.
//
// An integration row (one naming Integrates) neither ends nor loses its binding: its merges
// sit in a standing checkout that outlives the holder's turn, and the holder resumed later
// carries on from them. It ends with its deadline or its exit.
func (s *Store) EndSession(ctx context.Context, c Caller) (job.Job, bool, error) {
	if !c.Identified() {
		return job.Job{}, false, nil
	}
	path := s.record(c)
	b := readBinding(path)
	if b.Job == "" || b.Gone {
		return job.Job{}, false, nil
	}
	now := s.now().Unix()
	var ended job.Job
	var outcomes endings
	integrating := false
	err := s.Rewrite(ctx, func(f *job.Rows) error {
		outcomes = endings{}
		i := slices.IndexFunc(f.Jobs, func(r job.Job) bool { return r.ID == b.Job })
		if i >= 0 && len(f.Jobs[i].Integrates) > 0 {
			integrating = true
			return job.ErrSkipWrite
		}
		if i < 0 || !Editing(f.Jobs[i]) || f.Jobs[i].Registered == 0 || f.Jobs[i].ServerRun() {
			return job.ErrSkipWrite
		}
		if err := readOnly(f.Jobs[i]); err != nil {
			return err
		}
		if err := s.pinWork(ctx, f.Jobs[i]); err != nil {
			return err
		}
		f.Jobs[i].State = job.StateNoReturn
		f.Jobs[i].EndReason = fmt.Sprintf("%s (%s); `magus job exec %s` from a resumed session takes it back",
			job.EndReasonSessionEnded, c.Host, b.Job)
		f.Jobs[i].Updated = now
		ended = f.Jobs[i].Clone()
		return outcomes.hold(ctx, s, f.Jobs, ended)
	})
	if err != nil || integrating {
		return job.Job{}, false, err
	}
	_ = file.ReplaceFile(path, fmt.Appendf(nil, "%s %s %d\n", tombstoneTag, b.Job, now), 0o600)
	if ended.ID == "" {
		return job.Job{}, false, nil
	}
	s.noteEnded(ended.ID, ended.EndReason)
	if err := outcomes.record(ctx, now*1000); err != nil {
		return ended, true, err
	}
	return ended, true, nil
}

// StampHolderStopped records that the holder of c's row ended its
// turn. The row stays running and the binding stays live, so a holder
// its host continues is still bound. Updated stays, since a stop is
// not work and jobs.stale_after reads that clock.
func (s *Store) StampHolderStopped(ctx context.Context, c Caller) error {
	if !c.Identified() {
		return nil
	}
	b := readBinding(s.record(c))
	if b.Job == "" || b.Gone {
		return nil
	}
	now := s.now().Unix()
	return s.Rewrite(ctx, func(f *job.Rows) error {
		i := slices.IndexFunc(f.Jobs, func(r job.Job) bool { return r.ID == b.Job })
		if i < 0 || !Editing(f.Jobs[i]) || f.Jobs[i].Registered == 0 || f.Jobs[i].ServerRun() {
			return job.ErrSkipWrite
		}
		if err := readOnly(f.Jobs[i]); err != nil {
			return err
		}
		f.Jobs[i].HolderStopped = now
		return nil
	})
}

// ClearHolderStopped takes the stamp off c's row, now its holder made
// a call. Updated moves: a dead-holder claim compares it, and refuses
// the take once the holder is back. It reads before it locks, since
// every hook call runs it and few rows carry a stamp.
func (s *Store) ClearHolderStopped(ctx context.Context, c Caller) error {
	if !c.Identified() {
		return nil
	}
	b := readBinding(s.record(c))
	if b.Job == "" || b.Gone {
		return nil
	}
	rows, err := s.Read(ctx)
	if err != nil {
		return err
	}
	stamped := func(r job.Job) bool { return r.ID == b.Job && r.HolderStopped != 0 }
	if !slices.ContainsFunc(rows.Jobs, stamped) {
		return nil
	}
	now := s.now().Unix()
	return s.Rewrite(ctx, func(f *job.Rows) error {
		i := slices.IndexFunc(f.Jobs, stamped)
		if i < 0 {
			return job.ErrSkipWrite
		}
		if err := readOnly(f.Jobs[i]); err != nil {
			return err
		}
		f.Jobs[i].HolderStopped = 0
		f.Jobs[i].Updated = now
		return nil
	})
}

// TreeRoot is the root of the job tree id belongs to: its topmost ancestor, or id itself
// when it has none or no row declares it. It reads the store without sweeping, so it
// writes nothing and runs no VCS probe.
func (s *Store) TreeRoot(ctx context.Context, id string) (string, error) {
	f, err := s.Read(ctx)
	if err != nil {
		return "", err
	}
	if ancestors := job.Ancestors(f.Jobs, id); len(ancestors) > 0 {
		return ancestors[len(ancestors)-1].ID, nil
	}
	return id, nil
}
