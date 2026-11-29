package types

import (
	"context"
	"slices"
)

// OutputRecord is one target run's captured log, the value magus\output returns.
type OutputRecord struct {
	Ref        string `json:"ref"         yaml:"ref"`
	Project    string `json:"project"     yaml:"project"`
	Target     string `json:"target"      yaml:"target"`
	Failed     bool   `json:"failed"      yaml:"failed"`
	DurationMs int64  `json:"duration_ms" yaml:"duration_ms"`
	Output     string `json:"output"      yaml:"output"`
}

type outputCacheDirKey struct{}

// WithOutputCacheDir pins the cache directory whose output store magus\output reads when
// ctx carries no workspace. The guard pins the checkout it judges, so a guard rule can
// look up the runs a command cites without gaining any other workspace member.
func WithOutputCacheDir(ctx context.Context, cacheDir string) context.Context {
	return context.WithValue(ctx, outputCacheDirKey{}, cacheDir)
}

// OutputCacheDirFromContext returns the cache directory WithOutputCacheDir pinned, "" when
// none is.
func OutputCacheDirFromContext(ctx context.Context) string {
	dir, _ := ctx.Value(outputCacheDirKey{}).(string)
	return dir
}

// StoredOutputAPIVersion is the [StoredOutput] shape this build writes
// and the only one it reads.
const StoredOutputAPIVersion APIVersion = "magus.output-record/v1alpha1"

// StoredOutput is one stored run as `magus query output <ref> -o json|jsonl` writes it;
// the output rides in Output when it is valid UTF-8 and in OutputBase64 otherwise.
type StoredOutput struct {
	Schema
	OutputDescriptor
	// ClassDigests are the run's per-class cache key digests, as `--identity` prints them.
	ClassDigests []ClassDigest `json:"class_digests,omitempty"`
	Output       string        `json:"output"`
	OutputBase64 []byte        `json:"output_base64,omitempty"`
}

// Bytes returns the captured output exactly as the record carries it.
func (r StoredOutput) Bytes() []byte {
	if r.OutputBase64 != nil {
		return slices.Clone(r.OutputBase64)
	}
	return []byte(r.Output)
}

// FailedNeed is one ctx.needs member a composed target failed on, and the ref its
// own run recorded: the deepest member when members compose further.
// A member that ran inline records no output and has no Ref. That is every member
// of a cached composer and every cross-project one; the composer's error holds it.
type FailedNeed struct {
	Target string `json:"target"`
	Ref    string `json:"ref,omitempty"`
}

// OutputDescriptor is a stored target execution's identity and outcome, the metadata
// behind a target-output ref. Its json names match cache.OutputDescriptor's.
type OutputDescriptor struct {
	Ref         string `json:"ref"`
	Project     string `json:"project"`
	Target      string `json:"target,omitempty"`
	Inv         string `json:"inv,omitempty"` // invocation id of the run that produced this output
	Failed      bool   `json:"failed"`
	ErrMsg      string `json:"error,omitempty"` // failure message; empty on success
	TimestampMs int64  `json:"timestamp_ms"`    // unix milliseconds
	DurationMs  int64  `json:"duration_ms"`

	FailedNeeds []FailedNeed `json:"failed_needs,omitempty"` // every ctx.needs member a composed target failed on

	Key          string `json:"key,omitempty"`         // full cache key hash (64 hex)
	KeyVersion   string `json:"key_version,omitempty"` // key hashing-scheme version that produced Key
	SettledKey   string `json:"settled_key,omitempty"` // key after a run rewrote only its declared updates
	Attempt      string `json:"attempt,omitempty"`     // execution-unique id
	MagusVersion string `json:"magus_version,omitempty"`

	Revision string `json:"revision,omitempty"` // full VCS revision inputs were read at; "" when unknown
	Dirty    bool   `json:"dirty,omitempty"`    // working tree had uncommitted changes at capture time

	Spell     string   `json:"spell,omitempty"`      // spell::op filter that selected the definition
	ExtraArgs []string `json:"extra_args,omitempty"` // trailing args forwarded after --
	VCSName   string   `json:"vcs,omitempty"`        // provider Revision came from: git, hg, sl, jj
	Platform  string   `json:"platform,omitempty"`   // GOOS/GOARCH the run executed on
	Lease     string   `json:"lease,omitempty"`      // job lease the run acted under; "" for none
}

// ClassDigest summarizes one component class of a cache key: every key input shares a
// label prefix ("src", "env", "tool", ...), and the digest hashes the class's lines in
// key order. Comparing digests names WHICH class disagrees without shipping the lines.
type ClassDigest struct {
	Class  string `json:"class"`
	Digest string `json:"digest"` // sha256 over the class's lines, truncated to 12 hex
	Count  int    `json:"count"`  // how many key inputs the class contributes
}
