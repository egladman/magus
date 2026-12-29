package spell

// A selected spell can implement any subset of these review operations. Look up
// each name on demand so a missing capability leaves other operations available.
// Only the spell knows the vendor API. GitHub reviews can run locally, so their
// spell is separate from the runner-only Actions provider.
//
// Read threads independently of publication. Publish all drafts in one batch so
// the author can revise the entire review before confirming a single outward
// action.
const (
	// FindReviewContract reports the review open for a branch, or nothing when there is none.
	// A branch with no pull request is the ordinary state, not an error.
	//
	// A lookup, never a creation: no name here opens a review, and `find` says so to the next
	// spell author, who would otherwise read `open` as the verb and implement one.
	//
	// It may also report `state`: "open", "merged" or "closed". Answering it is optional and an
	// empty answer reads as open. magus asks rather than working it out from git because a squash
	// merge leaves nothing git can follow: the branch becomes one new commit that is neither an
	// ancestor of the base nor patch-equivalent to it, so a workspace that squash-merges would
	// never see its own merges.
	FindReviewContract = "find_review"

	// ReviewThreadsContract lists the comment threads already on that review, so they can be
	// read and replied to without leaving. It returns a list of records; nothing at all means
	// no threads, and is not an error.
	ReviewThreadsContract = "review_threads"

	// PublishReviewContract sends a batch of drafts as one review.
	PublishReviewContract = "publish_review"

	// ReplyReviewContract answers one existing thread. It returns a BOOL: true when the host
	// took the reply. Stated because a spell that answered with anything else is read as a
	// refusal, and a refusal reported after the reply already posted is how the same sentence
	// reaches a colleague twice.
	ReplyReviewContract = "reply_review"
)
