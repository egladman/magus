package jobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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

// requestKey is the source id [sessions.RequestID] digests: the harness's session id when
// the event carries one. A command cannot learn its harness session, so a request with
// none keys on its job, then on the checkout, and says so.
func requestKey(ctx context.Context, sourceID, lease, root string) string {
	if key := cmp.Or(sourceID, lease); key != "" {
		return key
	}
	slog.With(attr.Component("attention")).WarnContext(ctx,
		fmt.Sprintf("the request names no source.id and no job, so it is keyed on the checkout %s; another caller there that raises the same text shares it, and one answer closes both", root),
		attr.Why(fmt.Sprintf("to key it narrower, name the job the request concerns, or raise it from the checkout that took one, or with %s in $%s", recorder.BaggageLease, recorder.EnvBaggage)))
	return root
}

// raiseSource labels a request raised through [raiseAttention] in a listing.
const raiseSource = "magus/raise"

// errBadRaise reports a raised request a person could not answer as written.
var errBadRaise = errors.New("the request cannot be raised as written")

// raiseAttention files raise as a waiting request and returns it as the store reads it.
// start is who raises it, as the caller established. The request concerns raise.Job,
// else the lease start names, else only the checkout.
func raiseAttention(ctx context.Context, loc Location, raise types.AttentionRaise, start session.InvocationStart) (sessions.AttentionRequest, error) {
	if err := checkRaise(raise); err != nil {
		return sessions.AttentionRequest{}, err
	}
	dir, err := sessions.Dir(loc.Root)
	if err != nil {
		return sessions.AttentionRequest{}, err
	}
	open := sessions.AttentionOpen{
		Outcome:  string(types.OutcomeWaiting),
		Severity: string(types.SeverityWarning),
		Source:   raiseSource,
		Where:    loc.Root,
		Message:  strings.TrimSpace(raise.Summary),
		Detail:   raise.Detail,
		Options:  raise.Options,
		Evidence: raise.Evidence,
	}
	switch {
	case raise.Job != "":
		open.Lease, open.LeaseFrom = raise.Job, job.LeaseSourceFlag
	case start.Lease != "":
		open.Lease, open.LeaseFrom = start.Lease, start.LeaseFrom
	}
	if open.Lease != "" {
		stamped, err := stampJob(ctx, loc, open.Lease, raise.Job != "")
		if err != nil {
			return sessions.AttentionRequest{}, err
		}
		open.Job = stamped
	}
	start.Workspace = loc.Root
	id, _, err := sessions.OpenRequest(ctx, dir, requestKey(ctx, "", open.Lease, loc.Root), open, start)
	if err != nil {
		return sessions.AttentionRequest{}, err
	}
	return storedRequest(ctx, dir, id)
}

// checkRaise refuses a request a person could not answer. It has no summary, an option
// has no label, two share a label, or several are recommended.
func checkRaise(raise types.AttentionRaise) error {
	if strings.TrimSpace(raise.Summary) == "" {
		return fmt.Errorf("%w: it has no summary, the one line a person reads in the listing", errBadRaise)
	}
	recommended := 0
	for i, o := range raise.Options {
		if strings.TrimSpace(o.Label) == "" {
			return fmt.Errorf("%w: option %d has no label, the word a person answers with", errBadRaise, i+1)
		}
		same := func(other types.AttentionOption) bool { return strings.EqualFold(other.Label, o.Label) }
		if slices.ContainsFunc(raise.Options[:i], same) {
			return fmt.Errorf("%w: two options are labeled %q, so an answer naming it would pick neither", errBadRaise, o.Label)
		}
		if o.Recommended {
			recommended++
		}
	}
	if recommended > 1 {
		return fmt.Errorf("%w: %d options are recommended, and at most one may be", errBadRaise, recommended)
	}
	return nil
}

// stampJob is the job record a request about id carries: its parent, the live jobs that
// depend on it, and the checkout's checkpoint. A named job with no row is refused; a
// lease with none keeps what is known.
func stampJob(ctx context.Context, loc Location, id string, named bool) (*types.AttentionJob, error) {
	stamped := &types.AttentionJob{ID: id, Checkpoint: committedRevisionAt(ctx, loc.Root)}
	f, err := NewStore(loc).Read(ctx)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(f.Jobs, func(row job.Job) bool { return row.ID == id })
	if at < 0 {
		if named {
			return nil, fmt.Errorf("%w: it names job %q, and the job store holds no such row", errBadRaise, id)
		}
		return stamped, nil
	}
	stamped.Parent = f.Jobs[at].Parent
	for _, row := range f.Jobs {
		if !row.State.Terminal() && slices.Contains(row.DependsOn, id) {
			stamped.Dependents = append(stamped.Dependents, row.ID)
		}
	}
	return stamped, nil
}

// storedRequest is the newest raising of id as dir's store reads it.
func storedRequest(ctx context.Context, dir, id string) (sessions.AttentionRequest, error) {
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return sessions.AttentionRequest{}, err
	}
	req, ok := sessions.Latest(sessions.Attention(fold), id)
	if !ok {
		return sessions.AttentionRequest{}, fmt.Errorf("request %s: %w", id, sessions.ErrNoRequest)
	}
	return req, nil
}

// errUnresolved reports a withdrawal whose citation names something magus cannot find.
var errUnresolved = errors.New("the withdrawal cites something that does not resolve")

// withdrawAttention withdraws the open request ref names once what why cites resolves.
// An evidence entry is an output ref run finds, or a path in the checkout. A job is a
// row of the store. start is who withdraws it.
//
// TODO: refuse a caller that did not raise the request, once how a caller is tied to
// the guard's record is settled.
func withdrawAttention(ctx context.Context, loc Location, ref string, why types.AttentionWithdrawal, start session.InvocationStart, run func(ctx context.Context, ref string) (job.CapturedRun, error)) (sessions.AttentionRequest, error) {
	dir, err := sessions.Dir(loc.Root)
	if err != nil {
		return sessions.AttentionRequest{}, err
	}
	for _, cited := range why.Evidence {
		if err := resolveEvidence(ctx, loc.Root, cited, run); err != nil {
			return sessions.AttentionRequest{}, err
		}
	}
	if why.Job != "" {
		if err := resolveCitedJob(ctx, loc, dir, ref, why.Job); err != nil {
			return sessions.AttentionRequest{}, err
		}
	}
	start.Workspace = loc.Root
	return sessions.WithdrawRequest(ctx, dir, ref, why, start)
}

// resolveEvidence checks one cited entry: an output ref a run recorded here, or a path
// that exists inside the checkout.
func resolveEvidence(ctx context.Context, root, cited string, run func(ctx context.Context, ref string) (job.CapturedRun, error)) error {
	if strings.HasPrefix(cited, "out") && !strings.ContainsAny(cited, "/.") {
		captured, err := run(ctx, cited)
		if err != nil {
			return err
		}
		if !captured.Found {
			return fmt.Errorf("%w: no run in this checkout recorded output %s, so cite a ref a run printed here, or a path", errUnresolved, cited)
		}
		return nil
	}
	if !filepath.IsLocal(cited) {
		return fmt.Errorf("%w: %q is not a path inside the checkout, so cite it relative to %s", errUnresolved, cited, root)
	}
	if _, err := os.Stat(filepath.Join(root, cited)); err != nil {
		return fmt.Errorf("%w: %s does not exist in %s: %w", errUnresolved, cited, root, err)
	}
	return nil
}

// resolveCitedJob checks the job a withdrawal cites is a row of the store. The job the
// request itself concerns must also have ended.
func resolveCitedJob(ctx context.Context, loc Location, dir, ref, cited string) error {
	f, err := NewStore(loc).Read(ctx)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(f.Jobs, func(row job.Job) bool { return row.ID == cited })
	if at < 0 {
		return fmt.Errorf("%w: the job store holds no row %q, so cite the job that ended or carries the work now", errUnresolved, cited)
	}
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return err
	}
	id, err := sessions.ResolveRequestID(fold, ref)
	if err != nil {
		return err
	}
	req, _ := sessions.Latest(sessions.Attention(fold), id)
	if req.Lease == cited && !f.Jobs[at].State.Terminal() {
		return fmt.Errorf("%w: job %s is the one request %s concerns, and it has not ended, so cite the job that carries the work now, or the evidence that answers it", errUnresolved, cited, id)
	}
	return nil
}
