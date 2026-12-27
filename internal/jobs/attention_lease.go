package jobs

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
)

// FileAttention files a waiting or permission event as an attention request under the
// lease root's checkout holds. Other outcomes are news, and queued news teaches people
// to clear the queue unread.
//
// id names the request; held says the queue already held it. id is empty for news, an
// empty root, an unkeyed event with no text, an error.
func FileAttention(ctx context.Context, root string, ev types.Event, origin job.Origin, version string, place func(root string) (Location, error)) (id string, held bool, err error) {
	if ev.Outcome != types.OutcomeWaiting && ev.Outcome != types.OutcomePermission {
		return "", false, nil
	}
	log := slog.With(attr.Component("session notify"))
	if root == "" {
		log.WarnContext(ctx, "no magus workspace was found from this directory, so no attention request was opened; the queue is kept per repository",
			attr.Why("run it inside a workspace, or name one with --root <path>"))
		return "", false, nil
	}
	if ev.Source.ID == "" && strings.TrimSpace(ev.Message) == "" {
		// Under a job or a checkout only the text tells one block from the next, so
		// every empty one would merge into a single row that asks nothing.
		log.WarnContext(ctx, "the event carries neither a source.id nor any text, so no attention request was opened; a request with nothing to read asks a person nothing",
			attr.Why("pipe the question on stdin"))
		return "", false, nil
	}
	dir, err := sessions.Dir(root)
	if err != nil {
		return "", false, err
	}

	// Lease and files are not inputs to the id, on purpose; see sessions.RequestID.
	// They ride the payload so the queue can say whose work is blocked, and which
	// paths the event named, without the row's identity moving when either changes.
	loc, err := place(root)
	if err != nil {
		return "", false, fmt.Errorf("resolve the checkout's lease: %w", err)
	}
	lease, leaseFrom := RunLease(ctx, loc)
	open := sessions.AttentionOpen{
		Outcome:   string(ev.Outcome),
		Severity:  string(ev.Severity),
		Source:    sessions.SourceLabel(ev.Source.Kind, ev.Source.Sub),
		Where:     sessions.AttentionWhere(ev.Where),
		Lease:     lease,
		LeaseFrom: leaseFrom,
		Files:     sessions.AttentionFiles(ev.Where),
		Message:   ev.Message,
	}
	id, opened, err := sessions.OpenRequest(ctx, dir, requestKey(ctx, ev.Source.ID, lease, root), open, session.InvocationStart{
		Origin:    origin,
		Workspace: root,
		Version:   version,
	})
	if err != nil {
		// OpenRequest returns the id it derived even when nothing was stored.
		return "", false, err
	}
	return id, !opened, nil
}

// requestKey is the source id [sessions.RequestID] digests: the host's session id when
// the event carries one. A command cannot learn its host session, so plain text keys on
// its job, then on the checkout, and says so.
func requestKey(ctx context.Context, sourceID, lease, root string) string {
	if key := cmp.Or(sourceID, lease); key != "" {
		return key
	}
	slog.With(attr.Component("session notify")).WarnContext(ctx,
		fmt.Sprintf("the event carries no source.id and no job is named here, so the request is keyed on the checkout %s; another caller there that sends the same text shares it, and one dispose answers both", root),
		attr.Why(fmt.Sprintf("to key it narrower, send source.id in the event envelope, or raise it under a job: from the checkout that took one, or with %s in $%s", recorder.BaggageLease, recorder.EnvBaggage)))
	return root
}
