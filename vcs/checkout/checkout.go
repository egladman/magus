package checkout

// Kind is who a checkout belongs to, which fixes its default [Policy].
type Kind string

const (
	// KindPrimary is the repository's main checkout.
	KindPrimary Kind = "primary"
	// KindMagus is a checkout magus made. It has a known maker or magus's own lock
	// reason, as a review or merge checkout does.
	KindMagus Kind = "magus"
	// KindManaged is a checkout under a directory magus may remove from, whoever made it.
	KindManaged Kind = "managed"
	// KindOther is anything else, a checkout magus only adopted included.
	KindOther Kind = "other"
)

// Policy is what happens to a checkout once nobody is working in it.
type Policy string

const (
	// PolicyRemove lets magus remove it once nothing protects it.
	PolicyRemove Policy = "remove"
	// PolicyKeep leaves it standing.
	PolicyKeep Policy = "keep"
)

// Phase is where a checkout stands in its lifecycle.
type Phase string

const (
	// PhaseUsed is a checkout somebody is working in.
	PhaseUsed Phase = "used"
	// PhaseUnused is a checkout nobody is working in.
	PhaseUnused Phase = "unused"
)

// Checkout is one checkout the repository has registered, as magus sees it now. Its
// state is on disk and changes under the caller: read it again rather than keep it.
type Checkout struct {
	// Path is absolute and clean.
	Path   string `json:"path"`
	Kind   Kind   `json:"kind"`
	Branch string `json:"branch"`
	// Head is the commit checked out, all zeros for a checkout with no commit yet.
	Head string `json:"head"`
	// MadeBy names who made the checkout, "" when unknown.
	MadeBy string `json:"made_by"`
	// UsedBy names who is working in the checkout now.
	UsedBy []string `json:"used_by"`
	Phase  Phase    `json:"phase"`
	Policy Policy   `json:"policy"`
	// Protections are why magus may not remove the checkout now, empty when nothing
	// stops it. Each clears by itself once its cause goes.
	Protections []Protection `json:"protections"`
	// Touched is the unix second the checkout or its index, HEAD or reflog last changed.
	// It is 0 for a checkout that is gone or has no commit.
	Touched int64 `json:"touched"`
	// KiB is the checkout's size on disk, -1 when it was not measured.
	KiB int64 `json:"kib" buzz:"kib"`
}

// Protection is one reason a checkout cannot be removed now. Key is one of own, unborn,
// gone, locked, dirty, unpublished, used, process and recent; Reason says it in words.
type Protection struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// ListOptions narrows checkout\list.
type ListOptions struct {
	// Paths selects checkouts by directory, relative to the working directory or
	// absolute. A path naming no registered checkout fails the read. Empty lists every
	// checkout.
	Paths []string `json:"paths"`
	// Measure fills each checkout's KiB, which reads every file under it.
	Measure bool `json:"measure"`
}
