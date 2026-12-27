package sessions

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
)

// Kinds carrying the attention queue: an agent raises a block and a person answers it.
// Its raiser may withdraw it with evidence, since a request can outlive its reason. A
// withdrawal is never an answer, and nothing expires.
const (
	KindAttentionOpen     = "attention_open"
	KindAttentionDispose  = "attention_dispose"
	kindAttentionWithdraw = "attention_withdraw"
)

// AttentionOpen is the payload of a raised block: one normalized attention event,
// plus the request id it stays addressable by.
//
// The event is flattened to strings rather than embedded as a types.Event. A session
// file is read by binaries older than the one that wrote it, and nesting an envelope
// that carries its own schema version would leave such a reader two versions to
// reconcile for one fact.
// Lease is the lease the RAISING session acted under, which is what lets a person reading
// the queue see which slice of a fleet's work is blocked, and LeaseFrom is which source
// answered it. It is attribution and not identity: see [RequestID] for why it stays out of
// the id.
type AttentionOpen struct {
	Request   string          `json:"request"`
	Outcome   string          `json:"outcome"`
	Severity  string          `json:"severity,omitempty"`
	Source    string          `json:"source,omitempty"`
	Where     string          `json:"where,omitempty"`
	Lease     string          `json:"lease,omitempty"`
	LeaseFrom job.LeaseSource `json:"lease_from,omitempty"`
	// Files are the paths the event named: the subject a person judges. They stay
	// out of RequestID for the same reason Lease does. A re-fire that adds a path
	// must not re-key the row someone is about to close, and the first open is the
	// one the queue keeps.
	Files   []types.FileRef `json:"files,omitempty"`
	Message string          `json:"message"` // clamped to MaxMessageBytes when written
	// Detail, Options and Evidence are what a raiser said beyond the one line.
	Detail   string                  `json:"detail,omitempty"`
	Options  []types.AttentionOption `json:"options,omitempty"`
	Evidence []string                `json:"evidence,omitempty"`
	// Job is the job the request concerns, as magus stamped it when the request was raised.
	Job *types.AttentionJob `json:"job,omitempty"`
}

// MaxMessageBytes bounds the Message one [AttentionOpen] may carry into the store.
//
// The message is whatever a producer piped to `magus session notify` on stdin, and in
// practice that is a hook forwarding an agent's text: a prompt, a tool argument, a
// transcript tail. The store is grow-only and every reader folds the WHOLE store
// into memory, so one unbounded message is a cost every later read of this repository
// pays. 4 KiB is far past what a person can act on from a queue row and far short of
// a line that makes the fold expensive.
const MaxMessageBytes = 4 << 10

// messageTruncated ends a message that was cut, so a reader can tell a short message
// from a long one nobody kept.
const messageTruncated = "... [truncated]"

// bounded clamps Message to [MaxMessageBytes], cutting on a rune boundary so the
// stored line stays valid UTF-8. The marker is appended past the bound rather than
// carved out of it: the constant says what a producer may send, and a marker
// competing for that budget would make the two harder to reason about than either.
//
// The request id is derived from the message the producer SENT (see [RequestID]), not
// from this copy, so two long blocks that share a 4 KiB prefix stay two requests.
func (o AttentionOpen) bounded() AttentionOpen {
	o.Message = boundMessage(o.Message)
	o.Detail = boundMessage(o.Detail)
	return o
}

// Bound is the open as the store keeps it, which makes it a [session.Bounder]: the
// writer applies the bound, so it holds for a producer that never heard of it.
func (o AttentionOpen) Bound() any { return o.bounded() }

// boundMessage clamps one stored string to [MaxMessageBytes]. Shared by every payload
// that carries prose a producer supplied: the bound is a property of the store, not of
// any one record, and two copies of this rule would rot apart on the first change to
// either.
func boundMessage(s string) string {
	if len(s) <= MaxMessageBytes {
		return s
	}
	cut := MaxMessageBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + messageTruncated
}

// AttentionDispose is the payload of a person closing a request.
//
// The disposing invocation is the enclosing [session.Record.Invocation]; repeating it in the
// payload would be a second copy of one fact, free to disagree with the envelope.
type AttentionDispose struct {
	Request string `json:"request"`
	Note    string `json:"note,omitempty"`
	// Option is the label of the request's option the answer named, empty for free text.
	Option string `json:"option,omitempty"`
}

// attentionWithdraw is the payload of a raiser withdrawing its own request. Exactly one
// of Evidence, Job and Repeats says why; see [WithdrawRequest]. It is its own kind so no
// reader, old or new, can take a withdrawal for an answer.
type attentionWithdraw struct {
	Request  string   `json:"request"`
	Evidence []string `json:"evidence,omitempty"`
	Job      string   `json:"job,omitempty"`
	Repeats  string   `json:"repeats,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// RequestID derives the identity of one blocked request from sourceID, the id the raising
// source goes by (an agent host's session id), and what o says. Exactly three of o's
// fields are read (Source, Where and Message), and the result is stable: the same source
// id and the same three values
// always name the same request, on any machine and in any worktree.
//
// That determinism is the whole dedupe mechanism. An agent re-fires a block freely
// (a hook that runs on every prompt, a retried tool call), and each re-fire has to
// land on the id already in the queue rather than adding another row a person has to
// dispose of separately.
//
// The outcome class is deliberately NOT an input. An agent that reports one block
// first as "waiting" and then as "permission" is describing the same wait, and two
// rows for it would be two interruptions for one event.
//
// The LEASE is not an input either, for a different reason. A lease says which slice of work the
// raising session belongs to; it is attribution, and identity here is "which block is this".
// Feeding it in would re-key every open request the moment a fleet re-partitioned its leases: the
// row a person was about to dispose of would vanish and an identical one would appear under a new
// id, from a change that did not touch the block at all.
//
// Files stay out for that same reason. They are the subject the row shows, not a
// second identity. A hook that learns a path between two fires of one block must
// not mint a new request for it.
//
// Fields are joined with NUL, which none of them can contain, so no pair of values
// can concatenate into another pair's digest.
func RequestID(sourceID string, o AttentionOpen) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s", sourceID, o.Source, o.Where, o.Message)))
	return "att-" + hex.EncodeToString(sum[:])[:12]
}

// AttentionRequest is one request as a reader meets it: what was raised, and whether
// anybody has disposed of it.
type AttentionRequest struct {
	ID         string `json:"id"`
	Invocation string `json:"invocation"` // the invocation that raised it
	OpenedMs   int64  `json:"opened_ms"`
	Outcome    string `json:"outcome"`
	Severity   string `json:"severity,omitempty"`
	Source     string `json:"source,omitempty"`
	Where      string `json:"where,omitempty"`
	Lease      string `json:"lease,omitempty"`
	// LeaseFrom is which source answered Lease; see job.LeaseSource.
	LeaseFrom job.LeaseSource `json:"lease_from,omitempty"`
	// Files are the paths the raising event named. Empty when it named none, which
	// leaves the message as the only line the row has.
	Files   []types.FileRef `json:"files,omitempty"`
	Message string          `json:"message"`

	Disposed   bool   `json:"disposed"`
	DisposedMs int64  `json:"disposed_ms,omitempty"`
	DisposedBy string `json:"disposed_by,omitempty"` // the invocation that closed it
	Note       string `json:"note,omitempty"`
	// Disposes counts the dispose records naming this id since it was last raised.
	// The FIRST one closed the request and is the one reported above; a count over 1
	// means two people answered the same request, which is worth showing rather than
	// discarding.
	Disposes int `json:"disposes,omitempty"`

	Detail   string                  `json:"detail,omitempty"`
	Options  []types.AttentionOption `json:"options,omitempty"`
	Evidence []string                `json:"evidence,omitempty"`
	Job      *types.AttentionJob     `json:"job,omitempty"`
	// Origin is who raised it. Answer and Withdrawal are how it closed, each nil while
	// it has not closed that way.
	Origin     types.AttentionOrigin      `json:"origin"`
	Answer     *types.AttentionAnswer     `json:"answer,omitempty"`
	Withdrawal *types.AttentionWithdrawal `json:"withdrawal,omitempty"`
}

// Closed reports a request a person answered or its raiser withdrew.
func (r AttentionRequest) Closed() bool { return r.Disposed || r.Withdrawal != nil }

// Record is r as a listing prints it and a typed caller reads it: nested, with one way
// of saying how it closed.
func (r AttentionRequest) Record() types.AttentionRequest {
	record := types.AttentionRequest{
		ID:         r.ID,
		Invocation: r.Invocation,
		OpenedMs:   r.OpenedMs,
		Outcome:    r.Outcome,
		Severity:   r.Severity,
		Source:     r.Source,
		Where:      r.Where,
		Files:      r.Files,
		Summary:    r.Message,
		Detail:     r.Detail,
		Options:    r.Options,
		Evidence:   r.Evidence,
		Job:        r.Job,
		Origin:     r.Origin,
		Answer:     r.Answer,
		Withdrawal: r.Withdrawal,
	}
	if record.Job == nil && r.Lease != "" {
		record.Job = &types.AttentionJob{ID: r.Lease}
	}
	return record
}

// Attention folds a store into one entry per raising of a request, oldest first.
//
// Three rules, all decided HERE rather than at write time, because the producers are
// separate processes in separate worktrees and nothing serializes them:
//
//   - An open of an id that is already open collapses into the request the earlier
//     open created. An open of an id that has closed raises it again as a new
//     entry: the block came back, and the closed entry keeps its answer.
//   - The first dispose closes the request. A later dispose of the same id is still a
//     record in the store (nothing here rewrites one), but it only advances
//     Disposes, and cannot change who closed the request or when.
//   - A dispose naming an id with no open counts for nothing. It is not corruption:
//     the open may sit in a file another process has not finished writing, or in a
//     kind this build does not know.
//
// "First" is well defined because [session.ReadAll] has already ordered the fold by
// (Ts, Invocation, Seq). Records are consumed in that order and must not be handed to
// this function out of it; the returned slice is sorted separately, by when each
// request was last raised.
func Attention(fold session.Fold) []AttentionRequest {
	var order []string
	var closed []AttentionRequest
	byID := make(map[string]*AttentionRequest)
	starts := make(map[string]session.InvocationStart)

	for _, rec := range fold.Records {
		switch rec.Kind {
		case session.KindInvocationStart:
			var start session.InvocationStart
			if json.Unmarshal(rec.Payload, &start) == nil {
				starts[rec.Invocation] = start
			}
		case KindAttentionOpen:
			var open AttentionOpen
			if json.Unmarshal(rec.Payload, &open) != nil || open.Request == "" {
				continue
			}
			req := byID[open.Request]
			if req != nil && !req.Closed() {
				continue
			}
			if req == nil {
				req = &AttentionRequest{}
				byID[open.Request] = req
				order = append(order, open.Request)
			} else {
				closed = append(closed, *req)
			}
			*req = AttentionRequest{
				ID:         open.Request,
				Invocation: rec.Invocation,
				OpenedMs:   rec.Ts,
				Outcome:    open.Outcome,
				Severity:   open.Severity,
				Source:     open.Source,
				Where:      open.Where,
				Lease:      open.Lease,
				LeaseFrom:  open.LeaseFrom,
				Files:      open.Files,
				Message:    open.Message,
				Detail:     open.Detail,
				Options:    open.Options,
				Evidence:   open.Evidence,
				Job:        open.Job,
				Origin:     raiserOrigin(starts[rec.Invocation], open.Lease, open.LeaseFrom),
			}
		case KindAttentionDispose:
			var dispose AttentionDispose
			if json.Unmarshal(rec.Payload, &dispose) != nil || dispose.Request == "" {
				continue
			}
			req := byID[dispose.Request]
			if req == nil {
				continue
			}
			req.Disposes++
			if req.Closed() {
				continue
			}
			req.Disposed = true
			req.DisposedMs = rec.Ts
			req.DisposedBy = rec.Invocation
			req.Note = dispose.Note
			req.Answer = &types.AttentionAnswer{
				Text:   dispose.Note,
				Option: dispose.Option,
				Origin: attentionOrigin(starts[rec.Invocation], "", ""),
				Time:   rec.Ts,
			}
		case kindAttentionWithdraw:
			var withdraw attentionWithdraw
			if json.Unmarshal(rec.Payload, &withdraw) != nil {
				continue
			}
			req := byID[withdraw.Request]
			if req == nil || req.Closed() {
				continue
			}
			req.Withdrawal = &types.AttentionWithdrawal{
				Evidence: withdraw.Evidence,
				Job:      withdraw.Job,
				Repeats:  withdraw.Repeats,
				Note:     withdraw.Note,
				Origin:   raiserOrigin(starts[rec.Invocation], "", ""),
				Time:     rec.Ts,
			}
		}
	}

	out := make([]AttentionRequest, 0, len(closed)+len(order))
	out = append(out, closed...)
	for _, id := range order {
		out = append(out, *byID[id])
	}
	// By OpenedMs rather than by first appearance: a request raised again after being
	// disposed carries the NEW open's timestamp, and leaving it at its original
	// position would put a fresh block above requests that have waited longer.
	slices.SortStableFunc(out, func(a, b AttentionRequest) int {
		if c := cmp.Compare(a.OpenedMs, b.OpenedMs); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// attentionOrigin is who an invocation was, as a request shows it. lease and from stand
// in for a start that recorded no lease of its own.
func attentionOrigin(start session.InvocationStart, lease string, from job.LeaseSource) types.AttentionOrigin {
	origin := types.AttentionOrigin{User: start.User, Harness: start.Harness, Session: start.Session, Agent: start.Agent}
	if start.Lease != "" {
		lease, from = start.Lease, start.LeaseFrom
	}
	if lease != "" {
		origin.Lease = &types.AttentionLease{Job: lease, Source: leaseSourceWord(from), Contested: from == job.LeaseSourceContested}
	}
	return origin
}

// raiserOrigin is [attentionOrigin] for a raising or a withdrawing. It is unverified
// unless a record the guard wrote names its lease: a claim is not a proof.
func raiserOrigin(start session.InvocationStart, lease string, from job.LeaseSource) types.AttentionOrigin {
	origin := attentionOrigin(start, lease, from)
	held := origin.Lease
	origin.Unverified = held == nil || (!held.Contested && held.Source != "binding" && held.Source != "checkout")
	return origin
}

// leaseSourceWord spells a lease source as a request shows it. A contested lease names
// no source: the record that won is not kept.
func leaseSourceWord(from job.LeaseSource) string {
	switch from {
	case job.LeaseSourceBinding:
		return "binding"
	case job.LeaseSourceCheckout:
		return "checkout"
	case job.LeaseSourceEnvironment:
		return "environment"
	case job.LeaseSourceFlag:
		return "flag"
	case job.LeaseSourceContested:
	}
	return ""
}

// AttentionQueue is [Attention] narrowed to the requests nobody has closed: the
// queue itself. Oldest first, so whatever has been waiting longest reads at the top.
func AttentionQueue(fold session.Fold) []AttentionRequest {
	all := Attention(fold)
	out := make([]AttentionRequest, 0, len(all))
	for _, req := range all {
		if !req.Closed() {
			out = append(out, req)
		}
	}
	return out
}

// Latest is the newest raising of id in all, which [Attention] folded. A request raised
// again after it closed has more than one entry, and only the newest can be open.
func Latest(all []AttentionRequest, id string) (AttentionRequest, bool) {
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].ID == id {
			return all[i], true
		}
	}
	return AttentionRequest{}, false
}

// SourceLabel renders an event's producer as one addressable label.
//
// It lives beside [RequestID] because it feeds it: the label is one of the three digest
// inputs, so the queue's SOURCE column and a request's identity are the same string by
// construction. Splitting the two apart is how they would come to disagree, and a
// disagreement there re-keys every open request without touching a block.
func SourceLabel(kind, sub string) string {
	if sub == "" {
		return kind
	}
	return fmt.Sprintf("%s/%s", kind, sub)
}

// ErrNoRequest reports a request reference that names nothing in the store.
var ErrNoRequest = errors.New("no such attention request")

// AmbiguousRequestError reports a prefix matching more than one request. It names every
// candidate, because the next thing the caller has to do is pick one and the ids differ
// only past the prefix they typed.
type AmbiguousRequestError struct {
	Prefix     string
	Candidates []string
}

func (e *AmbiguousRequestError) Error() string {
	return fmt.Sprintf("%q matches %d requests (%s)", e.Prefix, len(e.Candidates), strings.Join(e.Candidates, ", "))
}

// DisposedError reports a request that was already closed, and by whom. A request closes
// once: a second dispose is recorded but changes nothing, so refusing here is what keeps
// the caller from reporting a closure it did not perform.
type DisposedError struct {
	ID         string
	DisposedBy string
	DisposedMs int64
}

func (e *DisposedError) Error() string {
	return fmt.Sprintf("request %s was already disposed by invocation %s at %s",
		e.ID, e.DisposedBy, time.UnixMilli(e.DisposedMs).Format(time.RFC3339))
}

// ResolveRequestID resolves ref (a full request id or an unambiguous prefix of one)
// against every request in fold, disposed ones included.
//
// The prefix form exists because the id is a truncated digest: it is unguessable, so it
// has to be copied off a listing, and typing twelve hex characters to close a queue of
// three is friction with no safety in it. Git settled this convention and a person
// already reads short hashes that way.
//
// Ambiguity is an error naming the candidates rather than a pick. An id addresses a
// person's decision to close a block, and resolving a tie by any rule this function
// could invent (oldest, first sorted) closes a request nobody chose.
//
// Disposed requests are candidates on purpose: a prefix that resolves to a closed
// request has to report THAT (see [DisposeRequest]), not read as a typo.
func ResolveRequestID(fold session.Fold, ref string) (string, error) {
	return resolveRequestID(Attention(fold), ref)
}

// resolveRequestID resolves against an already-folded queue, so a caller holding one
// does not fold it twice.
func resolveRequestID(all []AttentionRequest, ref string) (string, error) {
	ids := make([]string, 0, len(all))
	for _, req := range all {
		// A request raised again has one entry per raising, and one id.
		if !slices.Contains(ids, req.ID) {
			ids = append(ids, req.ID)
		}
	}
	id, candidates := resolveIDPrefix(ids, ref)
	switch {
	case id != "":
		return id, nil
	case len(candidates) == 0:
		return "", ErrNoRequest
	default:
		return "", &AmbiguousRequestError{Prefix: ref, Candidates: candidates}
	}
}

// resolveIDPrefix resolves ref, a full id or a prefix of one, against ids.
// It returns the id ref names, or "" and every id ref prefixes, sorted. No
// candidates means ref names nothing. Directive ids resolve through it too.
func resolveIDPrefix(ids []string, ref string) (id string, candidates []string) {
	if ref == "" {
		return "", nil
	}
	// An exact id wins over the prefix scan. Without that, an id that
	// prefixes another's could never be addressed at all.
	if slices.Contains(ids, ref) {
		return ref, nil
	}
	for _, id := range ids {
		if strings.HasPrefix(id, ref) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	slices.Sort(candidates)
	return "", candidates
}

// OpenRequest files a raised block under dir as a durable open request, so a
// notification nobody happened to be looking at is still answerable afterwards, from any
// worktree of the repository.
//
// sourceID is the raising source's id (an agent host's session id), not this magus
// invocation's: a re-fire is a second magus process, and keying on that would mint a
// fresh id every time. It fills
// open.Request via [RequestID], so the caller must not set that field.
//
// Re-filing a block that is already open is a no-op reporting opened=false. An agent
// hook may fire on every prompt, and the queue has to hold one row per block rather than
// one per attempt. A block that was raised, disposed, and has come back opens again;
// see [Attention] for why.
//
// start describes the writing invocation; its Command is set here, and its id is minted
// by [NewID]. The returned id is the request's, addressable whether or not this call
// wrote anything.
func OpenRequest(ctx context.Context, dir, sourceID string, open AttentionOpen, start session.InvocationStart) (id string, opened bool, err error) {
	open.Request = RequestID(sourceID, open)
	fold, err := readAllReclaimingRetired(ctx, dir)
	if err != nil {
		return open.Request, false, err
	}
	if slices.ContainsFunc(AttentionQueue(fold), func(req AttentionRequest) bool { return req.ID == open.Request }) {
		return open.Request, false, nil
	}
	if err := AppendRequest(ctx, dir, sourceID, open, start); err != nil {
		return open.Request, false, err
	}
	return open.Request, true, nil
}

// AppendRequest is [OpenRequest] without its dedupe, which folds the whole
// store: for a hook's caller that already knows the block is new. A repeat
// collapses in the fold.
func AppendRequest(ctx context.Context, dir, sourceID string, open AttentionOpen, start session.InvocationStart) error {
	open.Request = RequestID(sourceID, open)
	start.Command = "session notify"
	w, err := openWriter(ctx, dir, NewID(), start)
	if err != nil {
		return err
	}
	return w.Append(ctx, KindAttentionOpen, open)
}

// DisposeRequest closes the request ref names under dir and returns it as the store now
// reads it. ref is a full id or an unambiguous prefix ([ResolveRequestID]).
//
// A request closes once. An already-closed one is a [DisposedError] rather than a second
// closure: [Attention] would record the extra dispose and keep the first one's answer, so
// reporting success here would credit this caller with a closure it did not perform.
// Unresolvable refs surface as [ErrNoRequest] or [AmbiguousRequestError].
//
// The disposal writes its OWN invocation file: it is what makes the store say which run
// of magus closed the request, and start's origin says whose account it ran as and
// through which entry point. start describes it; its Command is set here.
//
// The returned request is re-read from the store rather than patched in memory: the
// disposal's timestamp and invocation are whatever landed on disk, and a hand-assembled
// answer could disagree with what every other worktree is about to read.
func DisposeRequest(ctx context.Context, dir, ref, reason string, start session.InvocationStart) (AttentionRequest, error) {
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return AttentionRequest{}, err
	}
	all := Attention(fold)
	id, err := resolveRequestID(all, ref)
	if err != nil {
		return AttentionRequest{}, err
	}
	req, _ := Latest(all, id)
	if err := closedError(req); err != nil {
		return req, err
	}

	start.Command = "session dispose " + id
	w, err := openWriter(ctx, dir, NewID(), start)
	if err != nil {
		return AttentionRequest{}, err
	}
	dispose := AttentionDispose{Request: id, Note: reason, Option: optionLabel(req.Options, reason)}
	if err := w.Append(ctx, KindAttentionDispose, dispose); err != nil {
		return AttentionRequest{}, err
	}
	return reread(ctx, dir, req)
}

// WithdrawRequest closes the open request ref names under dir as withdrawn and returns
// it as the store reads it afterwards. It never answers one: nothing that reads answers
// sees a withdrawal.
//
// why sets exactly one of evidence, job and repeats, and a repeated request must be
// another one in this store. The caller proves who withdraws and that the rest resolves.
func WithdrawRequest(ctx context.Context, dir, ref string, why types.AttentionWithdrawal, start session.InvocationStart) (AttentionRequest, error) {
	if err := citesOne(why); err != nil {
		return AttentionRequest{}, err
	}
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return AttentionRequest{}, err
	}
	all := Attention(fold)
	id, err := resolveRequestID(all, ref)
	if err != nil {
		return AttentionRequest{}, err
	}
	req, _ := Latest(all, id)
	if err := closedError(req); err != nil {
		return req, err
	}
	if why.Repeats != "" {
		if _, known := Latest(all, why.Repeats); !known || why.Repeats == id {
			return req, fmt.Errorf("request %s cannot be withdrawn as a repeat of %q, which is not another request in this store: %w", id, why.Repeats, ErrNoRequest)
		}
	}

	start.Command = "attention withdraw " + id
	w, err := openWriter(ctx, dir, NewID(), start)
	if err != nil {
		return AttentionRequest{}, err
	}
	withdraw := attentionWithdraw{Request: id, Evidence: why.Evidence, Job: why.Job, Repeats: why.Repeats, Note: boundMessage(why.Note)}
	if err := w.Append(ctx, kindAttentionWithdraw, withdraw); err != nil {
		return AttentionRequest{}, err
	}
	return reread(ctx, dir, req)
}

// errUncited reports a withdrawal that cites nothing, or more than one thing.
var errUncited = errors.New("a withdrawal cites exactly one of evidence, job and repeats")

// citesOne checks that why sets exactly one of its three citations.
func citesOne(why types.AttentionWithdrawal) error {
	cited := 0
	for _, set := range []bool{len(why.Evidence) > 0, why.Job != "", why.Repeats != ""} {
		if set {
			cited++
		}
	}
	if cited != 1 {
		return fmt.Errorf("%w: this one cites %d, say what made the request moot with the output refs or paths, the job, or the request that show it", errUncited, cited)
	}
	return nil
}

// closedError is why req takes no answer and no withdrawal, nil while it is open.
func closedError(req AttentionRequest) error {
	switch {
	case req.Disposed:
		return &DisposedError{ID: req.ID, DisposedBy: req.DisposedBy, DisposedMs: req.DisposedMs}
	case req.Withdrawal != nil:
		return &withdrawnError{ID: req.ID, WithdrawnMs: req.Withdrawal.Time}
	}
	return nil
}

// reread is req as the store reads it after a write. It is read back rather than
// patched in memory, so the answer agrees with what every other worktree reads.
func reread(ctx context.Context, dir string, req AttentionRequest) (AttentionRequest, error) {
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return AttentionRequest{}, err
	}
	if latest, ok := Latest(Attention(fold), req.ID); ok {
		return latest, nil
	}
	return req, nil
}

// optionLabel is the label of the option answer names, "" when it names none.
func optionLabel(options []types.AttentionOption, answer string) string {
	for _, o := range options {
		if strings.EqualFold(strings.TrimSpace(answer), o.Label) {
			return o.Label
		}
	}
	return ""
}

// RenderAttentionText prints the open queue, oldest first.
func RenderAttentionText(w io.Writer, requests []AttentionRequest, dir string) error {
	if len(requests) == 0 {
		// An empty queue is the good state, so this says how a request would get here
		// rather than reporting a fault.
		fmt.Fprintf(w, "no open attention requests in %s\n", dir)
		fmt.Fprintf(w, "requests arrive through `%s`: an agent hook raising an event whose outcome is waiting or permission opens one, and it stays open until someone runs `%s`\n", hint.SessionNotify.String(), hint.SessionAnswer.With("<id>", "<text>"))
		return nil
	}

	now := time.Now()
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tAGE\tOUTCOME\tSOURCE\tLEASE\tWHERE\tFILES\tMESSAGE")
	for _, req := range requests {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			req.ID,
			OrDash(FormatDur(now.Sub(time.UnixMilli(req.OpenedMs)))),
			OrDash(req.Outcome),
			OrDash(req.Source),
			leaseCell(req),
			OrDash(req.Where),
			OrDash(attentionFileList(req.Files)),
			OneLine(req.Message))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, req := range requests {
		renderAsked(w, req)
	}
	fmt.Fprintf(w, "\n%d open request(s); answer one with `%s`. Nothing here closes on its own.\n", len(requests), hint.SessionAnswer.With("<id>", "<text>"))
	return nil
}

// leaseCell is the lease a row shows, marked when no guard record backs the claim.
func leaseCell(req AttentionRequest) string {
	if req.Lease != "" && req.Origin.Unverified {
		return fmt.Sprintf("%s (unverified)", req.Lease)
	}
	return OrDash(req.Lease)
}

// renderAsked prints what a request says beyond its one line, under its id. A request
// that is only a line prints nothing here.
func renderAsked(w io.Writer, req AttentionRequest) {
	if req.Detail == "" && len(req.Options) == 0 && len(req.Evidence) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", req.ID)
	if req.Detail != "" {
		fmt.Fprintf(w, "  detail:   %s\n", OneLine(req.Detail))
	}
	for _, o := range req.Options {
		line := o.Label
		if o.Means != "" {
			line = fmt.Sprintf("%s: %s", o.Label, OneLine(o.Means))
		}
		if o.Recommended {
			line += " (recommended)"
		}
		fmt.Fprintf(w, "  option:   %s\n", line)
	}
	if len(req.Evidence) > 0 {
		fmt.Fprintf(w, "  evidence: %s\n", strings.Join(req.Evidence, ", "))
	}
}

// RenderClosedText prints the closed requests of all, oldest first: each answer with its
// text, each withdrawal with what it cited. Text is flattened to a line; -o json carries
// it verbatim.
func RenderClosedText(w io.Writer, all []AttentionRequest) {
	closed := slices.DeleteFunc(slices.Clone(all), func(req AttentionRequest) bool { return !req.Closed() })
	if len(closed) == 0 {
		fmt.Fprintln(w, "\nno closed requests: none was answered or withdrawn")
		return
	}
	now := time.Now()
	fmt.Fprintf(w, "\n%d closed request(s), oldest first:\n", len(closed))
	for _, req := range closed {
		if req.Withdrawal != nil {
			fmt.Fprintf(w, "%s  withdrawn %s ago, raised by %s, lease %s\n", req.ID, OrDash(FormatDur(now.Sub(time.UnixMilli(req.Withdrawal.Time)))), OrDash(req.Source), OrDash(req.Lease))
			fmt.Fprintf(w, "  asked:     %s\n", OneLine(req.Message))
			fmt.Fprintf(w, "  withdrawn: %s\n", cited(*req.Withdrawal))
			continue
		}
		fmt.Fprintf(w, "%s  answered %s ago, raised by %s, lease %s\n", req.ID, OrDash(FormatDur(now.Sub(time.UnixMilli(req.DisposedMs)))), OrDash(req.Source), OrDash(req.Lease))
		fmt.Fprintf(w, "  asked:  %s\n", OneLine(req.Message))
		fmt.Fprintf(w, "  answer: %s\n", OrDash(OneLine(req.Note)))
	}
}

// cited is a withdrawal's citation on one line, with its note after it.
func cited(why types.AttentionWithdrawal) string {
	var line string
	switch {
	case len(why.Evidence) > 0:
		line = fmt.Sprintf("the answer is in %s", strings.Join(why.Evidence, ", "))
	case why.Job != "":
		line = fmt.Sprintf("job %s ended or carries it now", why.Job)
	case why.Repeats != "":
		line = fmt.Sprintf("it repeats %s", why.Repeats)
	}
	if why.Note != "" {
		line = fmt.Sprintf("%s; %s", line, OneLine(why.Note))
	}
	return OrDash(line)
}

// OneLine flattens a message onto the row it belongs to. An agent writes
// whatever it likes, newlines included, and one row per request is what makes the
// queue scannable; -o json carries the message verbatim.
func OneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// attentionFileList is the paths a row leads with. Empty when the event named
// none, and the message stays the only line. Paths stay comma-separated inside
// one cell so a tabwriter does not split them into columns. [AttentionFiles]
// already dropped empty values before the row was stored.
func attentionFileList(files []types.FileRef) string {
	if len(files) == 0 {
		return ""
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		path := f.Value
		if f.IsDir && !strings.HasSuffix(path, "/") {
			path += "/"
		}
		paths = append(paths, path)
	}
	return strings.Join(paths, ", ")
}

// DisposeError gives each refusal from [DisposeRequest] its next step. The
// store decides WHICH refusal applies (that is the identity contract), and this decides
// what a person does about it, which is why the store path and the listing command are
// added here rather than baked into the sentinel.
func DisposeError(err error, ref, dir string) error {
	var (
		ambiguous *AmbiguousRequestError
		disposed  *DisposedError
		withdrawn *withdrawnError
	)
	switch {
	case errors.Is(err, ErrNoRequest):
		return fmt.Errorf("magus session attention answer: no request matches %q in the session store at %s, run `%s` to list the open ids", ref, dir, hint.SessionAttention.String())
	case errors.As(err, &ambiguous):
		return fmt.Errorf("magus session attention answer, name one of them or add enough characters to tell them apart: %w", ambiguous)
	case errors.As(err, &disposed):
		return fmt.Errorf("magus session attention answer, a request closes once and stays closed so run `%s` to see what is still open: %w", hint.SessionAttention.String(), disposed)
	case errors.As(err, &withdrawn):
		return fmt.Errorf("magus session attention answer, its raiser withdrew it so run `%s` to read why: %w", hint.SessionAttention.With("--all"), withdrawn)
	}
	return err
}

// withdrawnError reports a request its raiser already withdrew. A closed request takes
// no answer and no second withdrawal.
type withdrawnError struct {
	ID          string
	WithdrawnMs int64
}

func (e *withdrawnError) Error() string {
	return fmt.Sprintf("request %s was withdrawn at %s", e.ID, time.UnixMilli(e.WithdrawnMs).Format(time.RFC3339))
}

// AttentionFiles is the paths the event named, dropped by [AttentionWhere] because
// where is the checkout and the paths are the subject. Empty values are omitted.
// A nil where, the ordinary case for a prose notification, names none.
func AttentionFiles(where *types.EventLocation) []types.FileRef {
	if where == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(where.Files), func(f types.FileRef) bool { return f.Value == "" })
}

// AttentionWhere renders where a person has to go to act. The workspace is always
// part of it: two worktrees of one repo share this store, and a block raised in one
// checkout is not the same block as the identical one raised in another.
func AttentionWhere(where *types.EventLocation) string {
	if where == nil {
		return ""
	}
	if where.Project != nil && where.Project.Path != "" && where.Project.Path != "." {
		return fmt.Sprintf("%s [%s]", where.Workspace.Value, where.Project.Path)
	}
	return where.Workspace.Value
}

// readAllReclaimingRetired is [session.ReadAll] for a caller that must not stop on a file
// from a retired group or holding a retired guard decision. Such a file is set aside and
// warned about, and the read goes on.
func readAllReclaimingRetired(ctx context.Context, dir string) (session.Fold, error) {
	fold, err := session.ReadAll(ctx, dir)
	var group *session.RetiredGroupError
	var decision *session.RetiredDecisionError
	if !errors.As(err, &group) && !errors.As(err, &decision) {
		return fold, err
	}
	aside, rmErr := session.SetAsideRetired(ctx, dir)
	for _, path := range aside {
		slog.WarnContext(ctx, "set aside a session file this build no longer reads", "path", path, "cause", err.Error())
	}
	if rmErr != nil {
		return session.Fold{}, rmErr
	}
	return session.ReadAll(ctx, dir)
}
