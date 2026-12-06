package guard

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// integrationMerge reports the one merge an integrate row exists to run:
// a listed branch, with --no-ff, --no-edit and -m. Anything else is judged
// as for every worker.
func integrationMerge(c hint.Invocation, row job.Job) bool {
	if c.Name != "git" || !row.Integrating() || len(c.Args) < 2 || c.Args[0] != "merge" {
		return false
	}
	branch := ""
	args := c.Args[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--no-ff", a == "--no-edit":
		case a == "-m" || a == "--message":
			if i+1 >= len(args) {
				return false
			}
			i++
		case strings.HasPrefix(a, "--message="):
		case strings.HasPrefix(a, "-") || branch != "":
			return false
		default:
			branch = a
		}
	}
	return branch != "" && slices.Contains(integrationSpellings(row.Integrates), branch)
}

// integrationSpellings lists each name git resolves to a listed branch.
func integrationSpellings(branches []string) []string {
	out := make([]string, 0, 4*len(branches))
	for _, b := range branches {
		out = append(out, b, "origin/"+b, "refs/heads/"+b, "refs/remotes/origin/"+b)
	}
	return out
}

// integratorLands reports a call an integrator lands in its own checkout:
// a rebase rebaseCall reads, a cherry-pick or a revert.
func integratorLands(inv hint.Invocation) bool {
	if _, ok := rebaseCall(inv); ok {
		return true
	}
	sub, _ := vcsSubcommand(inv)
	return inv.Name == "git" && (sub == "cherry-pick" || sub == "revert")
}

// isRebase reports a rebase rebaseCall reads: one that moves only the checked-out branch.
func isRebase(inv hint.Invocation) bool {
	_, ok := rebaseCall(inv)
	return ok
}

// ownBranchRefusal is why a worker may not rebase the branch site has checked out, "" when
// that is its job's own branch. A paused rebase leaves HEAD detached, so it is judged as
// the branch it returns to.
func ownBranchRefusal(ctx context.Context, opts types.VCSOptions, row job.Job, backend string, site vcsSite) string {
	root, ok := siteCheckout(ctx, opts, backend, site)
	if !ok {
		return "Which checkout it rebases in cannot be read."
	}
	opts.Name = backend
	res, err := vcs.Resolve(ctx, root, "", opts)
	if err != nil || res.VCS == nil {
		return fmt.Sprintf("Version control is disabled or unresolvable for %s, so its branch cannot be read.", root)
	}
	ref, err := res.VCS.Ref(ctx, root)
	if err != nil {
		return fmt.Sprintf("Cannot read the branch in %s: %v.", root, err)
	}
	if ref == "" && backend == "git" {
		ref = pausedRebaseBranch(root)
	}
	if branch := strings.TrimPrefix(ref, "refs/heads/"); branch != row.ID {
		return fmt.Sprintf("It rebases %s, and a worker rebases only its own job's branch, %s.", cmp.Or(branch, "a detached HEAD"), row.ID)
	}
	return ""
}

// rebaseOptions are the options an integrator's rebase may carry. None runs
// a command, stashes, or moves a ref but the checked-out branch.
var rebaseOptions = []string{"-q", "--quiet", "-v", "--verbose", "--stat", "-n", "--no-stat",
	"--autosquash", "--no-autosquash", "--keep-empty", "--no-keep-empty", "--reapply-cherry-picks",
	"--no-reapply-cherry-picks", "--fork-point", "--no-fork-point", "--rebase-merges", "--no-rebase-merges",
	"--committer-date-is-author-date", "--reset-author-date", "--signoff", "--no-verify", "--verify",
	"--no-update-refs", "--no-autostash"}

// rebaseCall reads `git rebase` as an integrator may run it. operand
// is where the branch lands: --onto, else the one upstream. It is "" for
// --continue, --abort or --skip. ok is false for any other rebase.
func rebaseCall(inv hint.Invocation) (operand string, ok bool) {
	onto, positional, ok := rebaseParts(inv)
	if !ok || len(positional) == 0 {
		return "", ok
	}
	return cmp.Or(onto, positional[0]), true
}

// rebaseUpstream is the revision a rebase rewrites from: the commits after it are
// replayed. It is "" for --continue, --abort or --skip, which finish a rebase already
// graded, and for a rebase rebaseCall does not read.
func rebaseUpstream(inv hint.Invocation) string {
	_, positional, _ := rebaseParts(inv)
	return strings.Join(positional, "")
}

// rebaseParts splits a rebase rebaseCall reads into its --onto and its one upstream,
// which --continue, --abort and --skip leave absent.
func rebaseParts(inv hint.Invocation) (onto string, positional []string, ok bool) {
	sub, rest := vcsSubcommand(inv)
	if inv.Name != "git" || sub != "rebase" {
		return "", nil, false
	}
	if len(rest) == 1 && slices.Contains([]string{"--continue", "--abort", "--skip"}, rest[0]) {
		return "", nil, true
	}
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--onto" && i+1 < len(rest):
			i++
			onto = rest[i]
		case strings.HasPrefix(a, "--onto="):
			onto = strings.TrimPrefix(a, "--onto=")
		case slices.Contains(rebaseOptions, a):
		case strings.HasPrefix(a, "-"):
			return "", nil, false
		default:
			positional = append(positional, a)
		}
	}
	// A second positional switches to another branch first.
	if len(positional) != 1 {
		return "", nil, false
	}
	return onto, positional, true
}
