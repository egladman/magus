package cache

import (
	"errors"
	"slices"

	"github.com/egladman/magus/types"
)

// needFailure marks an error as the failure of one ctx.needs member and the
// ref its own run recorded, empty for one run inline. Error is the wrapped
// text unchanged: hopChain and causeSignature parse it.
type needFailure struct {
	target string
	ref    string
	err    error
}

func (e *needFailure) Error() string { return e.err.Error() }
func (e *needFailure) Unwrap() error { return e.err }

func (e *needFailure) member() types.FailedNeed {
	return types.FailedNeed{Target: e.target, Ref: e.ref}
}

// NeedMember names a ctx.needs member of a composed target and the ref its
// own run recorded. Ref is empty for a member that ran inline, which records
// no output of its own.
type NeedMember struct {
	Target string
	Ref    string
}

// WrapNeedFailure marks err as the failure of the ctx.needs member m. An err
// already carrying a deeper member's failure is returned as is: that member is
// the one that failed, with or without a ref. So is a nil err, or an m with no
// target.
func WrapNeedFailure(err error, m NeedMember) error {
	if err == nil || m.Target == "" || len(needFailures(err)) > 0 {
		return err
	}
	return &needFailure{target: m.Target, ref: m.Ref, err: err}
}

// needFailures returns every member err failed on, in error-tree order, each
// once. Nil when err is no composed target's failure.
func needFailures(err error) []types.FailedNeed {
	var out []types.FailedNeed
	var walk func(error)
	walk = func(err error) {
		if err == nil {
			return
		}
		// One link at a time: errors.As stops at the first branch of a join.
		if nf, ok := err.(interface{ member() types.FailedNeed }); ok {
			if n := nf.member(); !slices.Contains(out, n) {
				out = append(out, n)
			}
			return
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, inner := range joined.Unwrap() {
				walk(inner)
			}
			return
		}
		walk(errors.Unwrap(err))
	}
	walk(err)
	return out
}
