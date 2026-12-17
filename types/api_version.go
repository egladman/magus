package types

import (
	"errors"
	"fmt"
	"strings"

	"github.com/egladman/magus/libs/pure/revision"
)

// APIVersion names a versioned format Kubernetes-style, as
// `safetyscissors.job/v1alpha1`: a group, a slash, then v<major> with an
// optional alpha<n> or beta<n>. Within a group the versions order
// v1alpha1 < v1alpha2 < v1beta1 < v1 < v2alpha1.
//
// A reader refuses every version but its own. Nothing migrates.
type APIVersion string

// Stability is what a version promises. Alpha may break in any
// release, beta breaks only after a deprecation, stable never breaks.
type Stability string

const (
	StabilityAlpha  Stability = "alpha"
	StabilityBeta   Stability = "beta"
	StabilityStable Stability = "stable"
)

// Valid reports whether v parses.
func (v APIVersion) Valid() bool { return revision.APIVersion(v).Valid() }

func (v APIVersion) String() string { return string(v) }

// Group is `magus.job` in `safetyscissors.job/v1alpha1`. It is "" when v is
// malformed.
func (v APIVersion) Group() string { return revision.APIVersion(v).Group() }

// Version is `v1alpha1` in `safetyscissors.job/v1alpha1`. It is "" when v is
// malformed.
func (v APIVersion) Version() string {
	if !v.Valid() {
		return ""
	}
	_, version, _ := strings.Cut(string(v), "/")
	return version
}

// Stability is alpha, beta or stable. It is "" when v is malformed.
func (v APIVersion) Stability() Stability {
	return Stability(revision.APIVersion(v).Stability())
}

// Compare orders by group, then by version within the group. A
// malformed version sorts first.
func (v APIVersion) Compare(w APIVersion) int {
	return revision.APIVersion(v).Compare(revision.APIVersion(w))
}

// RefuseVersion wraps revision's refusal of got where the reader reads
// only want. It is nil when got is want. what names the record; fix is
// what the person does next, such as deleting the store. A newer version
// of the same group asks for a newer magus instead.
func RefuseVersion(want, got APIVersion, what, fix string) error {
	err := revision.APIVersion(want).Refuse(revision.APIVersion(got))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, revision.ErrNewer):
		return fmt.Errorf("%s: %w", what, refusal{err: err, fix: "upgrade magus"})
	default:
		return fmt.Errorf("%s: %w", what, refusal{err: err, fix: fix})
	}
}

// refusal is revision's refusal followed by what the person does next.
type refusal struct {
	err error
	fix string
}

func (r refusal) Error() string { return fmt.Sprintf("%s: %s", r.err, r.fix) }

func (r refusal) Unwrap() error { return r.err }
