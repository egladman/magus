package cache

import (
	"errors"
	"slices"

	"github.com/egladman/magus/types"
)

// needFailure marks an error as the failure of one ctx.needs member, with
// the member's target and the ref its own run recorded. Error is the wrapped
// text unchanged: hopChain and causeSignature parse it.
type needFailure struct {
	target string
	ref    string
	err    error
}

func (e *needFailure) Error() string { return e.err.Error() }
func (e *needFailure) Unwrap() error { return e.err }

// NeedMember names a ctx.needs member of a composed target and the ref its
// own run recorded.
type NeedMember struct {
	Target string
	Ref    string
}

// WrapNeedFailure marks err as the failure of the ctx.needs member m. An err
// already carrying a deeper member's failure is returned as is: that member
// is the one worth reading. So is a nil err, or one whose member's output
// was not persisted (m.Ref empty).
func WrapNeedFailure(err error, m NeedMember) error {
	if err == nil || m.Ref == "" {
		return err
	}
	var nf *needFailure
	if errors.As(err, &nf) {
		return err
	}
	return &needFailure{target: m.Target, ref: m.Ref, err: err}
}

// needFailures returns every member err failed on, in error-tree order, each
// ref once. Nil when err is no composed target's failure.
func needFailures(err error) []types.FailedNeed {
	var out []types.FailedNeed
	var walk func(error)
	walk = func(err error) {
		// WrapNeedFailure never wraps a member inside another, so a join found
		// below a member holds none and its empty walk falls through to the member.
		var joined interface{ Unwrap() []error }
		if errors.As(err, &joined) {
			before := len(out)
			for _, inner := range joined.Unwrap() {
				walk(inner)
			}
			if len(out) > before {
				return
			}
		}
		var nf *needFailure
		if errors.As(err, &nf) && !slices.ContainsFunc(out, func(n types.FailedNeed) bool { return n.Ref == nf.ref }) {
			out = append(out, types.FailedNeed{Target: nf.target, Ref: nf.ref})
		}
	}
	walk(err)
	return out
}
