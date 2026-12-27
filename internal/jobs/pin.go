package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// VerifiedPin is the digest a pin of the ./magus in wt records. The bytes must match the
// vouched entry for the inputs of authority's tree, which the binary given last computes.
// It is "" and nil when no ./magus stands in wt.
//
// The check is not built, so every ./magus that stands is refused with
// [types.BinaryUnvouched].
func (s *Store) VerifiedPin(_ context.Context, wt job.Worktree, authority, _ string) (digest string, err error) {
	if s.err != nil {
		return "", s.err
	}
	if wt.Root == "" {
		return "", errors.New("jobs: the worktree names no checkout to pin a binary in")
	}
	bin := filepath.Join(wt.Root, binaryName)
	if _, err := os.Stat(bin); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return "", types.DiagnosticErrorf(types.BinaryUnvouched,
		"%s is not pinned: checking it against the vouched binary for the inputs at %s is not built", bin, ShortRevision(authority))
}

// PinOrAdvance is `magus job pin` and `magus job advance`, which verb says, over each of
// ids. It returns the rows the verb changed.
func PinOrAdvance(ctx context.Context, store *Store, verb string, ids []string) ([]job.Job, error) {
	var rows []job.Job
	for _, id := range ids {
		var (
			changed []job.Job
			err     error
		)
		if verb == "pin" {
			changed, err = store.PinBinary(ctx, id)
		} else {
			var row job.Job
			row, err = store.AdvanceAuthority(ctx, id)
			changed = []job.Job{row}
		}
		if err != nil {
			return nil, fmt.Errorf("magus job %s: %w", verb, err)
		}
		rows = append(rows, changed...)
	}
	return rows, nil
}

// PrintPinned writes one line per row PinOrAdvance changed.
func PrintPinned(w io.Writer, verb string, rows []job.Job) {
	for _, row := range rows {
		if verb == "pin" {
			fmt.Fprintf(w, "pinned %s for %s: %s\n", row.Worktree.Binary, row.ID, row.Worktree.BinaryDigest)
			continue
		}
		fmt.Fprintf(w, "advanced %s's authority to %s\n", row.ID, ShortRevision(row.Authority))
	}
}
