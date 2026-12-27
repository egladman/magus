package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/state"
	magustypes "github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// SchemaSnapshot names the document [WriteSnapshot] keeps.
const SchemaSnapshot = "mergequeue.snapshot/v1alpha1"

// Snapshot is the newest provider read for one base, kept so every reader after it
// answers without the network. `magus queue ls` writes it, having paid for the call,
// and `magus queue plan` adds its plan to it.
type Snapshot struct {
	Schema  string             `json:"schema"`
	Fetched jobs.InflightFetch `json:"fetched"`
	Changes types.Changes      `json:"changes"`
	Plan    *types.Plan        `json:"plan,omitempty"`
}

// snapshotDir is the repository's queue state: every worktree and clone of it reads the
// one read any of them made.
func snapshotDir(root string) (string, error) {
	base, err := xdg.StateDir()
	if err != nil {
		return "", fmt.Errorf("queue: resolve state dir: %w", err)
	}
	id, legacy := vcs.StateKeys(root)
	return state.Dir(base, "queue", id, legacy)
}

func snapshotName(base string) string { return fmt.Sprintf("changes-%s.json", url.PathEscape(base)) }

// WriteSnapshot replaces the snapshot of s's base for the repository at root.
func WriteSnapshot(root string, s Snapshot) error {
	dir, err := snapshotDir(root)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	s.Schema = SchemaSnapshot
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return file.WriteFileAtomic(filepath.Join(dir, snapshotName(s.Fetched.Base)), append(b, '\n'), 0o644)
}

// ReadSnapshot returns base's snapshot for the repository at root, and false when no
// read of it was ever kept.
func ReadSnapshot(root, base string) (Snapshot, bool, error) {
	dir, err := snapshotDir(root)
	if err != nil {
		return Snapshot{}, false, err
	}
	return readSnapshot(filepath.Join(dir, snapshotName(base)))
}

// NewestSnapshot returns the most recently fetched snapshot of any base, and false when
// there is none.
func NewestSnapshot(root string) (Snapshot, bool, error) {
	dir, err := snapshotDir(root)
	if err != nil {
		return Snapshot{}, false, err
	}
	paths, err := filepath.Glob(filepath.Join(dir, "changes-*.json"))
	if err != nil {
		return Snapshot{}, false, err
	}
	var newest Snapshot
	found := false
	for _, p := range paths {
		s, ok, err := readSnapshot(p)
		if err != nil {
			return Snapshot{}, false, err
		}
		if ok && (!found || s.Fetched.At > newest.Fetched.At) {
			newest, found = s, true
		}
	}
	return newest, found, nil
}

func readSnapshot(path string) (Snapshot, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Snapshot{}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, err
	}
	var s Snapshot
	err = decode(bytes.NewReader(b), SchemaSnapshot, &s, &s.Schema)
	if err != nil && s.Schema == preFoldSnapshot {
		s, err = readPreFoldSnapshot(b)
	}
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("%s: %w", path, err)
	}
	return s, true, nil
}

// preFoldSnapshot is the name an older magus wrote snapshots under.
// compat(until: the next release): every worktree reads one snapshot,
// and a binary built before the rename keeps writing it.
const preFoldSnapshot = "mergequeue.snapshot/v1"

// readPreFoldSnapshot decodes b as a preFoldSnapshot document, then names
// it and the documents inside it as this build does.
func readPreFoldSnapshot(b []byte) (Snapshot, error) {
	var s Snapshot
	if err := decode(bytes.NewReader(b), preFoldSnapshot, &s, &s.Schema); err != nil {
		return Snapshot{}, err
	}
	s.Schema = SchemaSnapshot
	if s.Changes.Schema == "mergequeue.changes/v1" {
		s.Changes.Schema = types.SchemaChanges
	}
	if s.Plan == nil {
		return s, nil
	}
	if s.Plan.Schema == "mergequeue.plan/v1" {
		s.Plan.Schema = types.SchemaPlan
	}
	for i := range s.Plan.Verdicts {
		if s.Plan.Verdicts[i].Schema == "mergequeue.verdict/v1" {
			s.Plan.Verdicts[i].Schema = types.SchemaVerdict
		}
	}
	return s, nil
}

// RecordPlan adds p to its base's snapshot. With no snapshot there are no changes for
// the plan to place, so it records nothing.
func RecordPlan(root string, p types.Plan) error {
	s, ok, err := ReadSnapshot(root, p.Base)
	if err != nil || !ok {
		return err
	}
	s.Plan = &p
	return WriteSnapshot(root, s)
}

// JoinInflight joins list to the newest snapshot of the repository at root, as me sees
// it. It reads the snapshot and each job checkout's branch, and never the network.
func JoinInflight(ctx context.Context, root string, list jobtypes.List, me jobs.Identity) (jobs.InflightList, error) {
	s, ok, err := NewestSnapshot(root)
	if err != nil {
		return jobs.InflightList{List: list}, err
	}
	if !ok {
		return jobs.Inflight(list, jobs.InflightInput{Me: me}), nil
	}
	return jobs.Inflight(list, jobs.InflightInput{
		Fetch: &s.Fetched, Changes: s.Changes, Plan: s.Plan, Branches: checkoutBranches(ctx, list.Jobs), Me: me,
	}), nil
}

// OpenChanges is the newest snapshot's change list for a placement read
// ([job.Placements]), with a nil Fetch when no read was ever kept.
func OpenChanges(root string) (jobs.OpenChanges, error) {
	s, ok, err := NewestSnapshot(root)
	if err != nil || !ok {
		return jobs.OpenChanges{}, err
	}
	return jobs.OpenChanges{Fetch: &s.Fetched, Changes: s.Changes}, nil
}

// checkoutBranches reads the branch each distinct job checkout is on. A checkout that is
// gone, or on no branch, is left out.
func checkoutBranches(ctx context.Context, rows []jobtypes.Job) map[string]string {
	out := map[string]string{}
	seen := map[string]bool{}
	for _, row := range rows {
		dir := row.CheckoutRoot
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		res, err := vcs.Resolve(ctx, dir, "", magustypes.VCSOptions{})
		if err != nil || res.VCS == nil {
			continue
		}
		if st, err := res.VCS.CheckoutState(ctx, dir); err == nil && st.Branch != nil {
			out[dir] = *st.Branch
		}
	}
	return out
}
