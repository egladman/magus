package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
	"github.com/egladman/magus/vcs"
)

func (r *runner) checkJobHeads(ctx context.Context) check.Check {
	return checkJobHeads(ctx, r.jobPlace())
}

// checkJobHeads fails naming each job head nothing durable holds: a commit only a reflog
// reaches, or one the store lost. A landed row's work is on a base, so its head is not
// asked after.
func checkJobHeads(ctx context.Context, loc jobs.Location) check.Check {
	const name = "job-heads"
	rows, err := checkRows(ctx, loc)
	if err != nil {
		return check.Check{Name: name, Status: check.Fail, Evidence: check.EvidenceUnknown,
			Message: fmt.Sprintf("could not read the job store: %v", err)}
	}
	owner := map[string][]string{}
	var heads []string
	for _, row := range rows {
		if row.Head == "" || row.Landed {
			continue
		}
		if _, seen := owner[row.Head]; !seen {
			heads = append(heads, row.Head)
		}
		owner[row.Head] = append(owner[row.Head], row.ID)
	}
	if len(heads) == 0 {
		return check.Check{Name: name, Status: check.OK, Message: "no unlanded job records a head"}
	}
	res, err := vcs.Resolve(ctx, loc.Root, "", types.VCSOptions{})
	if err != nil || res.VCS == nil || res.Source == types.VCSSourceDefault || res.Source == types.VCSSourceDisabled {
		return check.Check{Name: name, Status: check.Fail, Evidence: check.EvidenceUnknown,
			Message: fmt.Sprintf("%d job head(s) cannot be checked: no version control answered in %s: %v", len(heads), loc.Root, err)}
	}
	loose, err := res.VCS.Unreferenced(ctx, loc.Root, heads...)
	if err != nil {
		return check.Check{Name: name, Status: check.Fail, Evidence: check.EvidenceUnknown,
			Message: fmt.Sprintf("which job heads a ref holds cannot be read: %v", err)}
	}
	if len(loose) == 0 {
		return check.Check{Name: name, Status: check.OK, Evidence: check.EvidenceMeasured,
			Message: fmt.Sprintf("a ref holds each of %d unlanded job head(s)", len(heads))}
	}
	var lost []string
	details := []string{"`magus job ls` pins each head it has not pinned before and says why it could not; for one still named here, run its line"}
	for _, head := range loose {
		for _, id := range owner[head] {
			lost = append(lost, fmt.Sprintf("%s at %.12s", id, head))
			details = append(details, pinLine(res.VCS.Name(), id, head))
		}
	}
	details = append(details, "a head the store no longer has is lost; the line above then fails, and the row's checkout or a clone is where its work may remain")
	return check.Check{Name: name, Status: check.Fail, Evidence: check.EvidenceMeasured,
		Message: fmt.Sprintf("%d job head(s) no ref holds, so the next gc may drop them: %s", len(lost), strings.Join(lost, ", ")),
		Details: details}
}

// pinLine is the command that pins head as magus pins id's work, in backend's own terms.
func pinLine(backend, id, head string) string {
	pin := "magus/jobs/" + id
	switch backend {
	case "git":
		// The empty old value makes git refuse a name already holding a commit.
		return fmt.Sprintf(`git update-ref refs/%s %s ""`, pin, head)
	case "jj":
		return fmt.Sprintf("jj bookmark set %s -r %s --allow-backwards", pin, head)
	default:
		return fmt.Sprintf("%s bookmark --force --inactive --rev %s %s", backend, head, pin)
	}
}
