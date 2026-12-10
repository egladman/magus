package guard

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/jobs"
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
	digest, err := jobs.NewStore(at.jobs()).CachedBinaryDigest(w.Binary)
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
	fix := placementFix(ctx, at.workspace, row, own.Tree != authority.Tree)
	return denial{
		Say: fmt.Sprintf("magus workspace: %s (%s) embeds contract %.12s, and job %s's checkout %s carries %.12s and %s carries %.12s; %s.",
			deps.Binary, cmp.Or(deps.BinaryVersion, "an unknown version"), own.Binary, row.ID, own.Root, own.Tree,
			authority.TreeName(), authority.Tree, fix),
		Why: withPolicyNote(onePerBase, runPolicyNote(line, at)),
	}.full(), true
}

// placementFix is the fix whose reason is onePerBase: the session that forked row
// readies row's checkout. moved says its contract moved off its authority's, a change
// the checkout.bootstrap script refuses, so intoSituation's script builds there.
func placementFix(ctx context.Context, root string, row jobtypes.Job, moved bool) string {
	if moved {
		if argv, ok := intoArgv(ctx, root, row); ok {
			return fmt.Sprintf("the session that forked it builds a ./magus matching its moved contract from that checkout's own tree, changes and all, with `%s`", shellLine(argv))
		}
	}
	target := cmp.Or(rowCheckout(row), root)
	hook := config.CheckoutHookAt(target)
	if hook == "" {
		return fmt.Sprintf("this workspace declares no checkout.bootstrap script, so this falls back to a release, which the session that forked it installs with `%s`",
			config.ReleaseCommand(config.RequiredVersionAt(target)))
	}
	line := jobs.CheckoutBootstrap(hook, target)
	if exe, err := os.Executable(); err == nil {
		line = shellWord(exe) + strings.TrimPrefix(line, "./magus")
	}
	if moved {
		return fmt.Sprintf("the session that forked it builds a ./magus matching its moved contract with the checkout.bootstrap script, `%s`; "+
			"no script serves %s, so this falls back to that script, which may refuse a checkout holding changes", line, intoSituation)
	}
	return fmt.Sprintf("the session that forked it places a matching ./magus with the checkout.bootstrap script, `%s`", line)
}
