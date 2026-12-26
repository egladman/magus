package types

import (
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types/vcs"
)

// MagusWorkspace is magus\workspace(): the workspace a script reads.
// Dir is the checkout whose branch its job facts are about, Root unless
// the call named another checkout of the same repository.
type MagusWorkspace struct {
	Root string `json:"root"`
	Dir  string `json:"dir"`
}

// Change is magus\change(): a change since a base and the tree it was
// built on. At and Digests pin that tree, so a method refuses once the
// tree moves instead of answering about a different change.
type Change struct {
	// Since is the revision measured from; empty is the configured base.
	// base() resolves it.
	Since string `json:"since"`
	// Rev is a committed range, base...head, read instead of the tree.
	Rev string `json:"rev"`
	// Hunks is a unified diff read instead of the tree.
	Hunks string         `json:"hunks"`
	At    vcs.Checkpoint `json:"at"`
	// Digests holds a digest of each path dirty at construction, "" when
	// deleted. A refusal names the paths whose digest moved.
	Digests map[string]string `json:"digests"`
}

// ChangeOptions are magus\change's options: a committed range or a
// patch to review instead of the working tree.
type ChangeOptions struct {
	Rev   string `json:"rev"`
	Patch string `json:"patch"`
}

// ChangeBase is Change.base(): the base a Change measures from.
type ChangeBase struct {
	// Ref is the base as resolved. last-passed is read from the run history
	// into the revision it names.
	Ref string `json:"ref"`
	// Commit is the merge base of Ref and the Change's head.
	Commit string `json:"commit"`
	// Source names where Ref came from: change, rev, vcs.base_ref, the
	// environment variable that set it, default or last-passed.
	Source string `json:"source"`
}

// ChangedFiles is Change.files(): each path changed since the base commit.
type ChangedFiles struct {
	// Renames is false when renames went undetected. A rename then reads
	// as a delete of its old path and an add of its new one.
	Renames bool          `json:"renames"`
	Files   []ChangedFile `json:"files"`
}

// ChangedFile is one path Change.files() reports.
type ChangedFile struct {
	Path string `json:"path"`
	// Old is the path before a rename, nil for every other status.
	Old    *string          `json:"old"`
	Status job.ChangeStatus `json:"status"`
}

// History is magus\history(): the window of history its metrics read.
type History struct {
	Dir     string `json:"dir"`
	Commits int    `json:"commits"`
	Since   string `json:"since"`
	Files   bool   `json:"files"`
}

// Options is h as the history scan reads it.
func (h History) Options() HistoryMetricsOptions {
	return HistoryMetricsOptions(h)
}

// Session is magus\session(): which session's guard record a read
// covers, and inside which window, each as feedback.ReadOptions reads it.
type Session struct {
	Session string `json:"session"`
	Since   string `json:"since"`
	Until   string `json:"until"`
}

// JobRegistration is Job.register()'s answer: the stored row and the
// sentence derived from it, apart so a caller reads facts from the row.
type JobRegistration struct {
	Job    Job    `json:"job"`
	Advice string `json:"advice"`
}
