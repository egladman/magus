package guard

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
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

// storeCheckout is where a live leased row that records no checkout is
// judged: the checkout its fork ran in, which the job store stamps. ok is
// false for an ended row or one with its own checkout or worktree.
func storeCheckout(row jobtypes.Job) (root string, ok bool) {
	if pinnedAuthority(row) == "" || row.CheckoutRoot != "" || row.Worktree.Standing() || row.ForkedIn == "" {
		return "", false
	}
	return row.ForkedIn, true
}

// storeContract is [checkoutContract] at row's [storeCheckout]. It holds
// only while another live row pins the running binary there.
func storeContract(ctx context.Context, at location, row jobtypes.Job) (contract.Skew, bool) {
	store, ok := storeCheckout(row)
	if !ok {
		return contract.Skew{}, false
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return contract.Skew{}, false
	}
	pinned := slices.ContainsFunc(rows, func(r jobtypes.Job) bool {
		root, ok := pinnedCheckout(at, r)
		return ok && samePath(root, store)
	})
	if !pinned {
		return contract.Skew{}, false
	}
	skew, err := contract.Check(store)
	return skew, err == nil
}

// storeRecovery is authorityRecovery for a row judged at its store checkout.
// It offers that checkout's ./magus to the hook. Whatever the hook does, the
// denial names the fork that gives the row a checkout of its own.
func storeRecovery(ctx context.Context, lease, revision, store string) denial {
	exit := "./" + hint.JobExit.With(shellWord(lease))
	fork := "./" + hint.JobFork.With(shellWord(lease), "--checkout", "<dir>")
	bin := filepath.Join(store, "magus")
	running, _ := os.Executable()
	var why string
	switch info, err := os.Stat(bin); {
	case err != nil && !isDir(store):
		why = fmt.Sprintf("%s, the checkout its job store names for it, is gone", store)
	case err != nil:
		why = fmt.Sprintf("%s, the checkout its job store names for it, holds no ./magus (%v)", store, err)
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		why = fmt.Sprintf("%s, in the checkout its job store names for it, is not an executable file", bin)
	case sameFile(running, bin):
		why = fmt.Sprintf("%s, the ./magus of the checkout its job store names for it, judges this and loads neither that checkout's contract nor the authority's", bin)
	default:
		offerStoreJudge(ctx, bin)
		why = fmt.Sprintf("the hook hands the call to %s, that checkout's ./magus, only while a live row pins it", bin)
	}
	return denial{
		Say: fmt.Sprintf("Job %s records no checkout and this magus cannot load its authority %.12s; end it with `%s`, or its forker gives it one with `%s`.",
			lease, revision, exit, fork),
		Why: fmt.Sprintf("A leased call whose row records no checkout is judged in the checkout its job store names for it, and %s. See docs/conventions.md#recovering-a-checkout-binary.", why),
	}
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

type storeJudgeKey struct{}

// storeJudge is the ./magus a judgment offers to judge its call in place of
// the running binary. The judgment can run on another goroutine than the
// hook reading it, so the slot is locked.
type storeJudge struct {
	mu  sync.Mutex
	bin string
}

// withStoreJudge gives ctx a slot for that offer. Without one an offer is dropped.
func withStoreJudge(ctx context.Context) (context.Context, *storeJudge) {
	j := &storeJudge{}
	return context.WithValue(ctx, storeJudgeKey{}, j), j
}

// binary is the offered ./magus, "" when none was offered.
func (j *storeJudge) binary() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.bin
}

func offerStoreJudge(ctx context.Context, bin string) {
	j, ok := ctx.Value(storeJudgeKey{}).(*storeJudge)
	if !ok {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.bin = bin
}

// delegateToStore hands a hook call this binary refused to the store checkout
// binary its judgment offered, through [HookEnv.delegate]. On handled false
// note says why it was not, "" when nothing was offered.
func (e HookEnv) delegateToStore(ctx context.Context, call HookCall, offered string, v verdict.Judgment, input string, out, errOut io.Writer) (handled bool, note string, err error) {
	if offered == "" || v.Decision != verdict.Deny || call.Flags.Transport == "" || delegatedBy(ctx) != "" {
		return false, "", nil
	}
	running, err := e.HookBinaryPath()
	if err != nil {
		return false, fmt.Sprintf("Judged by this binary, not by %s: its own path is unknown (%v).", offered, err), nil
	}
	handled, declined, err := e.delegate(ctx, running, offered, call.Argv, input, call.Output, out, errOut)
	return handled, declined.note, err
}

// leaseStoreCheckout resolves the call's lease as the judgment will and
// returns its row's [storeCheckout], "" for none.
func (e HookEnv) leaseStoreCheckout(ctx context.Context, call HookCall, input string) string {
	sf := call.Flags
	req := Request{Input: input, Lease: sf.Lease, Host: sf.AgentName, Form: sf.Transport,
		Session: strings.TrimSpace(sf.Session), Agent: strings.TrimSpace(sf.Agent), Transcript: sf.Transcript}
	return ResolveAuthority(ctx, Dependencies{CacheDir: e.CacheDir("")}, req).Store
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
