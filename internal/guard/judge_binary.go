package guard

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/job"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// pinnedCheckout is the root of the checkout a live row works in, when the
// running binary is the ./magus row pins there. Its bytes must still hash
// to the pin, through at's digest cache. Any other binary leaves ok false.
func pinnedCheckout(at location, row jobtypes.Job) (root string, ok bool) {
	w := row.Worktree
	if pinnedAuthority(row) == "" || !w.Standing() || w.Binary == "" || w.BinaryDigest == "" ||
		!sameFile(w.Binary, filepath.Join(w.Root, "magus")) {
		return "", false
	}
	running, err := os.Executable()
	if err != nil || !sameFile(running, w.Binary) {
		return "", false
	}
	digest, err := job.NewStore(at.jobs()).CachedBinaryDigest(w.Binary)
	if err != nil || digest != w.BinaryDigest {
		return "", false
	}
	return w.Root, true
}

// checkoutContract is the running binary's contract against the working tree
// of row's pinned checkout. ok is false when [pinnedCheckout] finds none or
// the tree's contract does not read, so the authority's comparison stands.
func checkoutContract(at location, row jobtypes.Job) (contract.Skew, bool) {
	root, ok := pinnedCheckout(at, row)
	if !ok {
		return contract.Skew{}, false
	}
	skew, err := contract.Check(root)
	return skew, err == nil
}

// denyPinnedMismatch refuses a leased line while the ./magus its row pins
// carries neither its checkout's contract nor its authority's. The holder
// still ends its row. ok is false when another binary judges.
func denyPinnedMismatch(ctx context.Context, deps Dependencies, at location, line string, d Dialect, authority contract.Skew) (reason string, ok bool) {
	row, found := leaseRow(ctx, at, deps.lease)
	if !found {
		return "", false
	}
	own, ok := checkoutContract(at, row)
	if !ok {
		return "", false
	}
	if endsRow(line, d, deps.lease) {
		return "", true
	}
	fix, why := placementFix(ctx, at.workspace, row, own.Tree != authority.Tree)
	return denial{
		Say: fmt.Sprintf("magus workspace: %s (%s) embeds contract %.12s, and job %s's checkout %s carries %.12s and %s carries %.12s; %s.",
			deps.Binary, cmp.Or(deps.BinaryVersion, "an unknown version"), own.Binary, row.ID, own.Root, own.Tree,
			authority.TreeName(), authority.Tree, fix),
		Why: withPolicyNote(why, runPolicyNote(line, at)),
	}.full(), true
}

// placementFix is the fix naming row's placement, and why it is the fix. A
// checkout whose contract moved off its authority's loads no copy of the
// root's binary, so its placement builds there and pins the row itself.
func placementFix(ctx context.Context, root string, row jobtypes.Job, moved bool) (fix, why string) {
	why = onePerBase
	placement, ok := placementLine(ctx, root, row, moved)
	switch {
	case ok && moved:
		return fmt.Sprintf("the session that forked it builds, places and pins a matching one with `%s`, alone on its line", placement), why
	case ok:
		fix = fmt.Sprintf("the session that forked it places a matching one with `%s`, alone on its line", placement)
	default:
		fix = "no script places a matching one here"
		why += "\n" + noPlacementScript
	}
	return fix + fmt.Sprintf("; the root or an unleased caller then pins it with `%s`", job.PinCommand(row.ID)), why
}

// placementLine is the placement the workspace at root declares for row, run
// from the checkout row was forked in, else the placeholder [placementArgv]
// serves. into asks for the one that builds in row's checkout.
func placementLine(ctx context.Context, root string, row jobtypes.Job, into bool) (string, bool) {
	from := cmp.Or(row.ForkedIn, mainCheckout)
	situation, facts := placementSituation, map[string]string{"lease": row.ID, "checkout": from}
	if into {
		target := rowCheckout(row)
		if target == "" {
			return "", false
		}
		situation, facts["checkout"] = intoSituation, target
	}
	argv, ok := hint.ServingScriptArgv(workspaceCacheDir(ctx, root), situation, facts)
	if !ok {
		return "", false
	}
	words := []string{shellWord(filepath.Join(from, "magus"))}
	for _, a := range argv[1:] {
		words = append(words, shellWord(a))
	}
	return strings.Join(words, " "), true
}
