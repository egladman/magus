package bindings

import (
	"context"
	"errors"
	"fmt"
	"github.com/egladman/magus/types/diff"
	"sync"
	"time"

	"github.com/egladman/magus/internal/interp/bindings/gen/providerops"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

// errNoReviewProvider is what both outward-facing calls refuse with. One sentence, in one
// place, because the two are the same situation and a reader who meets it from publish and
// again from reply must not be left wondering whether they are different problems.
var errNoReviewProvider = errors.New(
	"no review provider wired, a magusfile selects one with magus\\review.provider(<spell>)")

// FindReview asks the selected spell which review is open for a branch.
//
// A workspace with no provider, a branch with no pull request, and a host that could not be
// reached are all the SAME answer here: an empty ID and a reason. None of them is an error,
// because none of them is a thing the reader did wrong, and a diff that refuses to open
// because a review lookup failed would be a worse tool than one that shows the change.
//
// The branch and remote are passed IN rather than discovered by the spell; see
// diff.ReviewOrigin for why.
func FindReview(ctx context.Context, branch, remote string) diff.ReviewTarget {
	drv, ok := reviewDriver()
	if !ok {
		return diff.ReviewTarget{Reason: "no review provider wired"}
	}
	// Ask who the credential belongs to ONCE per process, then never again.
	//
	// The answer needs a second round trip on every host magus ships for (GitHub names the PR's
	// author in the payload it already returns, but not the token's owner), and this call sits
	// under opening a diff: the path where latency is the product. A token's owner does not
	// change while a server runs, so the second call is paid once and the cache spares every
	// lookup after it. A provider that answers nothing leaves it empty, which reads as unknown.
	want := cachedViewer()
	op := providerops.FindReview
	at, exported, err := CallOp(ctx, drv, op, providerTarget(ctx, op.Name, ""),
		types.FindReviewRequest{Branch: branch, Remote: remote, WantViewer: want == ""})
	if err != nil {
		// A malformed answer becomes a REASON rather than a zero target, because those two
		// render identically and mean opposite things. Silently emptying `id` would say
		// "no pull request for this branch", sending the reader to look at their branch when
		// the fault is in their spell.
		return diff.ReviewTarget{Reason: "review provider: " + err.Error()}
	}
	if !exported {
		return diff.ReviewTarget{Reason: "review provider: the spell does not export " + op.Name}
	}
	// Remember what the provider named, or reuse what it named earlier. Either way the answer
	// carries it, so a caller never has to know which lookup paid for it.
	if at.Viewer != "" {
		rememberViewer(at.Viewer)
	} else {
		at.Viewer = want
	}
	return at
}

// viewer caches the credential owner for the life of the process. See FindReview for why it is
// worth caching and why a stale value is not a risk: a token's owner does not change, and a
// different token means a different server.
var viewer struct {
	sync.RWMutex
	name string
}

// ReviewViewer is the forge login the review provider named for its credential, "" until a
// review lookup in this process has asked. It never asks.
func ReviewViewer() string { return cachedViewer() }

func cachedViewer() string {
	viewer.RLock()
	defer viewer.RUnlock()
	return viewer.name
}

func rememberViewer(name string) {
	viewer.Lock()
	defer viewer.Unlock()
	viewer.name = name
}

// PublishReview sends drafts as ONE review.
//
// The batch is the unit for the reason spells/review.go gives: self-review is a pass, and
// publishing each remark as it is written would send the first thought before the fifth
// changed your mind about it.
//
// An error here is REAL and propagates, unlike the read paths. Publishing is the one thing in
// this file that changes something a colleague can see, so a caller must never be told it
// happened when it did not.
//
// want is the verdict the person asked for; what goes is [diff.ReviewTarget.PermittedVerdict]'s
// answer, decided HERE rather than in the spell because a spell is workspace-authored and a rule
// living there could be edited out by the person it constrains.
//
// It returns the verdict actually published, so a caller that asked to approve can see it became
// a comment and say so, rather than being left to assume either outcome.
func PublishReview(ctx context.Context, at diff.ReviewTarget, summary string, want types.ReviewVerdict, drafts []diff.Comment) (types.ReviewVerdict, error) {
	drv, ok := reviewDriver()
	if !ok {
		return "", errNoReviewProvider
	}
	verdict := at.PermittedVerdict(want)
	rows := make([]types.ReviewDraft, 0, len(drafts))
	for _, d := range drafts {
		// Line, never the hunk index, which means nothing outside this changeset. The spell
		// drops a zero Line: a comment on the wrong line is worse than one the host rejected.
		rows = append(rows, types.ReviewDraft{Path: d.Path, Line: d.Line, Body: d.Body})
	}
	op := providerops.PublishReview
	ack, exported, err := CallOp(ctx, drv, op, providerTarget(ctx, op.Name, ""), types.PublishReviewRequest{
		Repo: at.Repo, ID: at.ID, Summary: summary, Drafts: rows,
		// The RESOLVED verdict, never the requested one: a spell is handed a decision that
		// has already been checked, so it has nothing to get wrong.
		Verdict: verdict,
	})
	if err != nil {
		return "", err
	}
	// Coded: the caller marks every draft published on a nil error, so a write to an op
	// nobody implemented would lose the remarks permanently, the asymmetry MGS1102 documents.
	if !exported {
		return "", types.DiagnosticErrorf(types.ReviewOpMissing,
			"the review provider's %s is not implemented by this spell, so nothing was sent", op.Name)
	}
	if !ack.OK {
		return "", fmt.Errorf("review provider: %s did not accept the review", op.Name)
	}
	// What came back is not read beyond that. A review posts as ONE request, so a per-draft
	// count could only restate the length of what was sent, which the caller already has. See
	// the handler's publish for why every draft in the batch is one the provider could place.
	return verdict, nil
}

// ListPulls asks the selected spell for the open pull requests on a base.
//
// No provider and an unexported op are errors, unlike FindReview. A poller
// must tell "no pull requests" from "nothing could ask". An unreachable host
// is the spell's to report in Reason.
func ListPulls(ctx context.Context, req types.ListPullsRequest) (types.PullList, error) {
	drv, ok := reviewDriver()
	if !ok {
		return types.PullList{}, errNoReviewProvider
	}
	op := providerops.ListPulls
	list, exported, err := CallOp(ctx, drv, op, providerTarget(ctx, op.Name, ""), req)
	if err != nil {
		return types.PullList{}, err
	}
	if !exported {
		return types.PullList{}, types.DiagnosticErrorf(types.ReviewOpMissing,
			"the review provider's %s is not implemented by this spell, so no pull requests were read", op.Name)
	}
	return list, nil
}

// ReplyReview answers one existing thread, so a conversation can be finished without leaving.
//
// Loud, like PublishReview and unlike the two read paths: a reply is a sentence a colleague is
// waiting for, and a caller told it was sent when it was not will believe the conversation is
// finished. A spell that answers false without erroring is reported as a refusal here rather
// than passed off as success: the ONLY thing this function may not do is stay quiet.
func ReplyReview(ctx context.Context, at diff.ReviewTarget, thread, body string) error {
	drv, ok := reviewDriver()
	if !ok {
		return errNoReviewProvider
	}
	op := providerops.ReplyReview
	ack, exported, err := CallOp(ctx, drv, op, providerTarget(ctx, op.Name, ""),
		types.ReplyReviewRequest{Repo: at.Repo, ID: at.ID, Thread: thread, Body: body})
	if err != nil {
		return err
	}
	if !exported {
		return types.DiagnosticErrorf(types.ReviewOpMissing,
			"the review provider's %s is not implemented by this spell, so nothing was sent", op.Name)
	}
	if !ack.OK {
		return fmt.Errorf("review provider: %s did not accept a reply to thread %s", op.Name, thread)
	}
	return nil
}

// OriginReviewComments finds the review open for from and reads its comments.
//
// bound limits the two forge calls together and nothing the caller does afterwards: a client
// asked for a changeset must not wait on a stranger's outage to get one, but its own work on
// that changeset is not the stranger's to cut short.
//
// at is not Open when there is nothing to read, and at.Reason says why. err is
// [ReviewComments]'s.
func OriginReviewComments(ctx context.Context, from diff.ReviewOrigin, bound time.Duration) (at diff.ReviewTarget, comments []diff.ReviewComment, err error) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	at = FindReview(ctx, from.Branch, from.Remote)
	if !at.Open() {
		return at, nil, nil
	}
	comments, err = ReviewComments(ctx, at)
	return at, comments, err
}

// ReviewComments reads the comments already on the review, a thread's replies included.
//
// Empty on an unreachable host, for the reason FindReview gives about itself: this is the one
// call that makes a local client depend on a host being reachable, and the client has to keep
// working when it is not. Nil error, empty list; ReviewCommentsReached is for the caller that
// cannot afford to lose that distinction.
//
// A MALFORMED answer is different, and is reported. The list decodes strictly, so one bad
// comment fails the whole answer and none come back: a provider bug shows as an error,
// never as a review a colleague said nothing on.
func ReviewComments(ctx context.Context, at diff.ReviewTarget) ([]diff.ReviewComment, error) {
	comments, _, err := ReviewCommentsReached(ctx, at)
	return comments, err
}

// ReviewCommentsReached is ReviewComments plus the one fact ReviewComments deliberately
// swallows: whether the host answered at all.
//
// For the caller that turns the comments into a NUMBER rather than rendering the ones it got. A
// count taken from an empty list says "nothing was said" about a review nobody could read, and
// those are opposite facts. A client that RENDERS wants ReviewComments: staying up against a
// host it cannot reach is the whole point of that contract.
//
// reached is false only when the host was asked and did not answer. Nothing to ask (no provider
// wired, no review open) reports true, because no host failed.
func ReviewCommentsReached(ctx context.Context, at diff.ReviewTarget) (comments []diff.ReviewComment, reached bool, err error) {
	drv, ok := reviewDriver()
	if !ok || !at.Open() {
		return nil, true, nil
	}
	op := providerops.ReviewThreads
	comments, exported, err := CallOp(ctx, drv, op, providerTarget(ctx, op.Name, ""), types.ReviewRef{Repo: at.Repo, ID: at.ID})
	if err != nil {
		if errors.Is(err, errMalformedAnswer) {
			return nil, true, err
		}
		// An unreachable host is not a failure of this call; see the doc above.
		return nil, false, nil
	}
	if !exported {
		return nil, true, nil
	}
	for i := range comments {
		// UNPLACED until something places it. The zero value is a valid hunk index, so leaving
		// it would render every comment against the first hunk of its file on any path that
		// does not reach changeset.PlaceThreads.
		comments[i].Hunk = -1
	}
	return comments, true, nil
}

func reviewDriver() (*spell.Spell, bool) {
	name := ReviewProvider()
	if name == "" {
		return nil, false
	}
	return project.DefaultSpellRegistry().Lookup(name)
}
