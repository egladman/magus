package types

import (
	"context"
	"errors"
	"fmt"

	magustypes "github.com/egladman/magus/types"
)

// ReadVCS is the version control planning gets: it fetches from the remote into the
// local store and reads what the store holds, and changes no checkout, branch or remote
// ref.
type ReadVCS interface {
	magustypes.RevisionFetcher
	magustypes.AncestryReporter
	magustypes.RangeReporter
	magustypes.TreeReporter
	magustypes.TreeMerger
	magustypes.RevisionFileReader
	// FindCommit is magus's VCSDriver's own; no capability carries it.
	FindCommit(ctx context.Context, dir, rev string) (magustypes.Commit, error)
}

// BuildVCS is the version control validation gets: ReadVCS, plus checkouts of its own
// in which it merges and commits locally. It reaches the remote only to fetch.
type BuildVCS interface {
	ReadVCS
	magustypes.CheckoutProvisioner
	magustypes.MergeStarter
	magustypes.ConflictResolver
	magustypes.CommitWriter
	// Bundler carries a regenerated candidate from validation to applying as a file.
	magustypes.Bundler
	// DirtyFiles is magus's VCSDriver's own; no capability carries it.
	DirtyFiles(ctx context.Context, dir string, paths []string) ([]string, error)
}

// PushVCS is the version control applying gets: BuildVCS, plus a push under a lease.
type PushVCS interface {
	BuildVCS
	magustypes.Pusher
}

// Candidate is one speculative merge commit and the checkout it was built in, or a
// checkout of a commit as it stands.
type Candidate struct {
	Commit string
	// Change is the id of the change merged to make Commit; empty for a checkout of a
	// commit as it stands, such as the one a red candidate was built onto.
	Change string
	Dir    string
	// Home and TempDir are private to this candidate, beside Dir in a box of its own:
	// the HOME, which holds every cache, and the TMPDIR of the hooks run on it. Nothing
	// another candidate's hooks wrote is in either.
	Home    string
	TempDir string
	// AllUnits says the units gated are [BuildFacts.AllUnits]'s answer, the one source
	// whose words a hook may take as options. Never set for units a change named.
	AllUnits bool
}

// GateResult is one gate run's outcome.
type GateResult struct {
	Green   bool
	Summary string // one line naming what failed, for the kick-back report
	Fault   Fault  // set on a red the machine may have caused
	// Argv is the command run, units included, and ExitCode its status; both zero when
	// the gate ran nothing.
	Argv     []string
	ExitCode *int
}

// Fault is a machine condition a red gate ran under. Such a red says nothing
// about the change or the base it ran on.
type Fault string

const (
	FaultNone     Fault = ""
	FaultDisk     Fault = "disk"     // ENOSPC in the output, disk under its floor
	FaultTempFail Fault = "tempfail" // exit 75 outlasted its retries
	FaultKilled   Fault = "killed"   // SIGKILL only; any other signal is the change's
)

// Cause says what the fault was, for a verdict's reason. FaultNone and a value
// this build does not know are errors: neither is a cause to wait on.
func (f Fault) Cause() (string, error) {
	switch f {
	case FaultDisk:
		return "the disk is full, MGS3052", nil
	case FaultTempFail:
		return "the gate kept exiting 75, a temporary failure: no memory seat or a held lock", nil
	case FaultKilled:
		return "the gate was killed by SIGKILL", nil
	case FaultNone:
		return "", errors.New("no machine fault")
	}
	return "", fmt.Errorf("unknown machine fault %q", string(f))
}

// Gate validates units, never empty, in a checkout: a candidate, or the commit
// a red candidate was built onto, which tells whether the red is the change's.
// An error means the gate could not run, a failure the queue can prove is the
// machine's. What the checkout's code did is a result: red, with a Fault when
// the machine may have caused it.
type Gate interface {
	Validate(ctx context.Context, cand Candidate, units []string) (GateResult, error)
}

// BuildFacts is the build tool's side of the queue, read from the base's declarations,
// never from a change's.
type BuildFacts interface {
	// Affected returns the units (projects, or whatever the caller partitions by) paths
	// reach, and, when that set is not a proof, why: the paths edit the declarations it
	// was computed from, or files nothing claims. A nil affected set is unbounded.
	Affected(ctx context.Context, c Change, paths []string) (affected []string, unboundedBy string, err error)
	// Classify reports how the build tool writes each of paths. A path absent from the
	// result is plain source. Only an Output is generated: a path a VCS attribute or
	// anything else marks generated is source, and a reviewer has to see it.
	Classify(ctx context.Context, paths []string) (map[string]Writes, error)
	// Generation reports what regenerating outputs runs, and which of changed it would
	// run as code.
	Generation(ctx context.Context, outputs, changed []string) (Generation, error)
	// AllUnits is how the build tool names every unit (magus: "--all"), which a hook is
	// handed in place of an affected set that is not a proof. It may be an option, which
	// [CheckUnit] refuses from any other source: whoever hands it to a hook sets AllUnits
	// on the [Candidate] or [Regeneration].
	AllUnits(ctx context.Context) ([]string, error)
	// AutoResolvable reports whether a conflicted source path a three-way merge settled
	// may merge without a person: base is the merge base's content and merged the
	// settled content. verdict is the build tool's one line on the path, its class and
	// why (magus: `<path>: <class> (<why>)`), either way.
	AutoResolvable(ctx context.Context, path string, base, merged []byte) (verdict string, ok bool, err error)
	// ClassifyEdit reports the tier of one path's edit from old to cur, and why:
	// generated, prose, comment-only or code, never rebase. A nil side is the path absent
	// there, which no comment-only edit is. Whatever the build tool cannot classify is
	// code.
	ClassifyEdit(ctx context.Context, path string, old, cur []byte) (ClassifiedPath, error)
}

// Writes is what the build tool knows about how it writes one path.
type Writes struct {
	// Output says a target writes the whole file: it is generated.
	Output bool
	// Updated says a target rewrites part of the file in place. The file stays source.
	Updated bool
	// Maintained says the build tool rewrites the file itself on every run, whatever
	// the change holds.
	Maintained bool
}

// Declared reports whether the build tool writes the path at all.
func (w Writes) Declared() bool { return w.Output || w.Updated || w.Maintained }

// Generation is the build tool's account of regenerating some outputs.
type Generation struct {
	// Units are what the build tool regenerates the outputs by, handed to the
	// regeneration hook.
	Units []string
	// Code lists the changed paths the regeneration would run as code: its targets'
	// definitions, their spell and op sources, toolchain pins and lockfiles, and every
	// input those targets read. No extension makes a path data: a generator may run
	// what a .txt or .md file holds.
	Code []string
	// Unbounded, when set, says why the build tool cannot bound what the regeneration
	// runs.
	Unbounded string
}

// Regeneration is one run of a regeneration hook.
type Regeneration struct {
	Dir     string // the checkout to regenerate in
	Home    string // that checkout's candidate's (see Candidate)
	TempDir string // likewise
	Change  Change
	Paths   []string // the generated files to rewrite
	// Units are what the build tool regenerates Paths by, handed to the hook as its
	// arguments: the change's in validation, and in apply only units proven to run none
	// of the change's code.
	Units []string
	// AllUnits says Units is [BuildFacts.AllUnits]'s answer, as on a [Candidate].
	AllUnits bool
}

// RegenerateFunc rewrites generated files in a checkout. A *[RefusedError] says the
// regeneration failed on the change's code; any other error is the machine's. Without
// one, a generated file both sides changed keeps the change's side, and one either side
// deleted stays deleted.
type RegenerateFunc func(ctx context.Context, r Regeneration) error

// ErrNoCommitter stops applying when a change needs an update commit and neither the
// provider nor the applier's configuration names who commits it. The change waits with
// [CodeWaitNoCommitter].
var ErrNoCommitter = errors.New("no committer for the update commit: the provider names none and none was configured")

// RefusedError is a refusal the author has to fix, such as a regeneration that failed on
// the change's code. The change is kicked back with Reason, Paths name the files at issue
// when there are any, and Remedy, when set, tells the author what to do, in the report.
type RefusedError struct {
	Reason string
	Paths  []string
	Remedy string
	// Code is the kick-back's code; empty means [CodeKickRefused].
	Code Code
}

func (e *RefusedError) Error() string { return e.Reason }

// VerdictSource supplies validation's verdicts to applying as they appear.
type VerdictSource interface {
	// Poll returns what appeared since the last call. A source must read its
	// end-of-verdicts signal before the verdicts, so a final poll sees everything.
	Poll(ctx context.Context) (VerdictBatch, error)
}

// VerdictBatch is one [VerdictSource.Poll].
type VerdictBatch struct {
	Verdicts []Verdict
	// Bundles maps a change to the absolute path of the bundle validation left beside its
	// verdict: the regenerated candidate, on the merge it regenerated. A job that ran the
	// change's code wrote it, so an Applier checks every commit it takes from one.
	Bundles map[string]string
	// Rejected are the changes whose verdict could not be read. Each waits alone.
	Rejected []RejectedVerdict
	// Done says no more verdicts will arrive.
	Done bool
}

// RejectedVerdict is a change whose verdict a [VerdictSource] could not read.
type RejectedVerdict struct {
	Change string
	Reason string
}
