package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// The worktree-remove rule. Removing a checkout passes when the guard can prove it holds
// nothing kept nowhere else and nobody works in it. A refusal names every condition that
// failed. `git worktree unlock` is judged the same but for the lock.
// Removal is irreversible, so a fact that cannot be read refuses too, unlike the
// sibling-checkout rule, which fails open.
//
// Split from gitGuard because it reads version control and the job store, and Evaluate is
// a pure function of the command line.

// worktreeRemoveRe finds a removal or an unlock on a line that does not parse, which is
// refused as unjudged.
var worktreeRemoveRe = regexp.MustCompile(`\b` + gitOpts + `worktree\s+(?:remove|unlock)\b`)

// isWorktreeRemove reports a `git worktree remove`, whatever global options precede it, or
// a `git worktree unlock`, which leaves a removal nothing that would stop it.
func isWorktreeRemove(c hint.Invocation) bool {
	if c.Name != "git" {
		return false
	}
	g := parseGit(c.Args)
	return g.sub == "worktree" && len(g.rest) > 0 && (g.rest[0] == "remove" || g.rest[0] == "unlock")
}

// denyWorktreeRemove refuses each `git worktree remove` on command that cannot be proven
// safe. callDir is where the line starts, and the checkout it is in is the caller's own.
func denyWorktreeRemove(ctx context.Context, deps Dependencies, at location, callDir, command string, d Dialect) ShellVerdict {
	// Every command reaches this rule, so a line that cannot hold a removal skips the parse.
	if !mayRemoveWorktree(command) || helpOnlyLine(command, d) {
		return ShellVerdict{}
	}
	for _, path := range removeAllPaths(command) {
		if r := judgeRmTargets(ctx, deps, at, callDir, callDir, []string{path}); len(r.failed) > 0 {
			return worktreeRemoveDenial(r)
		}
	}
	calls, parsed := locateCalls(command, d, callDir, isWorktreeRemoval, false)
	if !parsed {
		if worktreeRemoveRe.MatchString(command) {
			return worktreeRemoveDenial(removal{verb: "removing", target: "the worktree", failed: []string{"the line does not parse, so which worktree it removes cannot be read"}})
		}
		return ShellVerdict{}
	}
	for _, c := range calls {
		if r := judgeWorktreeRemove(ctx, deps, at, callDir, c); len(r.failed) > 0 {
			return worktreeRemoveDenial(r)
		}
	}
	prunes, _ := locateCalls(command, d, callDir, isWorktreePrune, false)
	for _, c := range prunes {
		if r := judgeWorktreePrune(ctx, deps, callDir, c); len(r.failed) > 0 {
			return worktreeRemoveDenial(r)
		}
	}
	return ShellVerdict{}
}

// isWorktreePrune reports a `git worktree prune` past any global options.
func isWorktreePrune(c hint.Invocation) bool {
	if c.Name != "git" {
		return false
	}
	g := parseGit(c.Args)
	return g.sub == "worktree" && len(g.rest) > 0 && g.rest[0] == "prune"
}

// judgeWorktreePrune denies a gone checkout whose commits nothing reaches.
// Its record is the only pointer to the branch, so prune must not clear it.
func judgeWorktreePrune(ctx context.Context, deps Dependencies, callDir string, c locatedCall) removal {
	r := removal{verb: "pruning", target: "the worktree records"}
	fail := func(why string) removal {
		r.failed = []string{why}
		return r
	}
	gitDir, why := pruneSite(c, callDir)
	if why != "" {
		return fail(why)
	}

	// The command is git's, whatever else claims the directory.
	res, err := resolveNamed(ctx, deps, gitDir, "git")
	if err != nil || res.VCS == nil {
		return fail("version control is disabled or unresolvable for this workspace, so nothing about the worktree can be read")
	}
	drv := res.VCS
	all, err := drv.RegisteredCheckouts(ctx, gitDir)
	if err != nil {
		return fail("the registered worktrees cannot be read (`git worktree list --porcelain`): " + err.Error())
	}
	heads := map[string]string{}
	if bh, ok := drv.(types.BranchHeadReporter); ok {
		heads, err = bh.BranchHeads(ctx, gitDir)
		if err != nil {
			return fail("the local branches cannot be read (`git branch`): " + err.Error())
		}
	}
	for _, co := range all {
		if co.Primary || co.Head == "" {
			continue
		}
		if _, err := os.Stat(co.Root); err == nil || !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		lost := unreached(ctx, drv, gitDir, callDir, co.Head, res.Base)
		if len(lost) == 0 {
			continue
		}
		r.failed = append(r.failed, lostCheckout(co.Root, co.Head, heads, lost[0]))
	}
	return r
}

// pruneSite is the directory a located prune runs git in, or why that cannot
// be judged.
func pruneSite(c locatedCall, callDir string) (gitDir, why string) {
	switch {
	case c.unfollowed:
		return "", "it runs inside a conditional, a function, or a loop whose words are not all literal, which the guard does not follow"
	case c.args == nil:
		return "", "it is reached through a wrapper, whose arguments cannot be read as literal words"
	}
	at, _, ok := parseGitCall(c.args, c.at)
	if !ok {
		return "", "a word on it is not literal or the directory it runs in is not knowable without running it"
	}
	gitDir, err := filepath.Abs(at.dir)
	if err != nil {
		return "", "the directory it runs in cannot be resolved"
	}
	return gitDir, repositoryMismatch(callDir, gitDir, "git")
}

// resolveNamed resolves the version control called name at dir.
func resolveNamed(ctx context.Context, deps Dependencies, dir, name string) (types.VCSResolution, error) {
	opts := deps.VCS
	opts.Name = name
	return vcs.Resolve(ctx, dir, "", opts)
}

// lostCheckout names a gone checkout and how to restore it.
// With no local branch on its head, it names the commit instead.
func lostCheckout(root, head string, heads map[string]string, reason string) string {
	branch := ""
	for name, h := range heads {
		if h == head && (branch == "" || name < branch) {
			branch = name
		}
	}
	if branch == "" {
		return fmt.Sprintf("%s is lost: its directory is deleted, and %s; no local branch names %.12s, so restore it from that commit", root, reason, head)
	}
	return fmt.Sprintf("%s is lost: its directory is deleted, and %s; restore with `git worktree add %s %s`", root, reason, root, branch)
}

// removal is one judged removal or unlock: what it does to which worktree, every
// condition it fails, and the command that answers them when one does.
type removal struct {
	verb, target string
	failed       []string
	lead         string
	next         types.NextStep
}

// worktreeRemoveDenial names the first failed condition in the verdict and lists every one
// under the worktree it names in the rationale.
func worktreeRemoveDenial(r removal) ShellVerdict {
	more := ""
	if len(r.failed) > 1 {
		more = fmt.Sprintf(" (%s in the full verdict)", countNoun(len(r.failed)-1, "more condition"))
	}
	v := ShellVerdict{
		Deny: fmt.Sprintf("%s %s may lose work: %s%s.", r.verb, r.target, r.failed[0], more),
		Why: fmt.Sprintf("%s%s %s is refused until magus can prove it loses nothing:\n  - %s\n"+
			"A removal passes when the worktree is a linked worktree of this repository other than your own, clean, "+
			"taken by no live job, every change its unpublished commits made reads the same in your checkout's HEAD, "+
			"and it is unlocked or locked over a worker your session spawned for a job that finished, which git removes only with -f -f. "+
			"A checkout a job's fork made and locked is magus's to remove: `%s <job>` once its job ended, `%s <job>` before. "+
			"An unlock is judged the same, but for the lock. --force changes nothing here but that lock. "+
			"`rm -r` and fs\\removeAll of a worktree, or of a directory holding one, are judged as removing it is.",
			strings.ToUpper(r.verb[:1]), r.verb[1:], r.target, strings.Join(r.failed, "\n  - "), hint.JobReap.String(), hint.JobExit.String()),
		Rule: denyRule{Name: denyRuleWorktreeRemove},
	}
	if r.next.Run == "" {
		return v
	}
	return v.withRemedy(r.lead, r.next)
}

// judgeWorktreeRemove judges one located removal or unlock, each failed condition with
// the command that inspects it.
func judgeWorktreeRemove(ctx context.Context, deps Dependencies, at location, callDir string, c locatedCall) removal {
	if isRecursiveRm(c.inv) {
		return judgeRm(ctx, deps, at, callDir, c)
	}
	s, why := locateRemoval(c)
	r := removal{verb: "removing", target: cmp.Or(s.target, "the worktree")}
	if s.unlock {
		r.verb = "unlocking"
	}
	if why != "" {
		r.failed = []string{why}
		return r
	}
	return judgeRemovalSite(ctx, deps, at, callDir, s, r)
}

// repositoryMismatch is why name's removal at dir cannot be judged from callDir.
// It is "" when both are one repository.
func repositoryMismatch(callDir, dir, name string) string {
	if callDir == "" {
		return "which checkout this session runs in is unknown, so it cannot be told apart from the target"
	}
	here := repositoryStores(callDir)
	if len(here) == 0 {
		return fmt.Sprintf("this session runs in no %s checkout, so the repository and its job store cannot be read", name)
	}
	if slices.ContainsFunc(repositoryStores(dir), func(s string) bool { return slices.Contains(here, s) }) {
		return ""
	}
	inspect := fmt.Sprintf("%s root", name)
	if name == "git" {
		inspect = fmt.Sprintf("git -C %s rev-parse --git-common-dir", dir)
	}
	return fmt.Sprintf("%s runs against another repository than this session's, whose job store magus does not read (`%s`)", name, inspect)
}

// judgeRemovalSite judges the removal or unlock of the one worktree s names.
func judgeRemovalSite(ctx context.Context, deps Dependencies, at location, callDir string, s removalSite, r removal) removal {
	fail := func(why string) removal {
		r.failed = []string{why}
		return r
	}
	if why := repositoryMismatch(callDir, s.dir, s.vcs); why != "" {
		return fail(why)
	}

	res, co, why := removableCheckout(ctx, deps, callDir, s)
	if why != "" {
		return fail(why)
	}
	drv := res.VCS

	r.failed = append(r.failed, checkoutStateFailures(ctx, drv, s.vcs, co)...)
	rows, err := readJobRows(ctx, at)
	var tries job.Attempts
	if err == nil {
		tries, err = leaseAttempts(ctx, at)
	}
	if err != nil {
		if co.Locked && !s.unlock {
			r.failed = append(r.failed, lockHeld(co))
		}
		r.failed = append(r.failed, fmt.Sprintf("the job store cannot be read, so who works in it is unknown (`%s`): %s", hint.LsJobs.String(), err.Error()))
		return r
	}
	scan := scanCheckoutJobs(deps, rows, tries, co)
	r.failed = append(r.failed, scan.failed...)
	lock := judgeCheckoutLock(deps, rows, scan.finished, co, s)
	r.failed = append(r.failed, lock.failed...)
	if co.Head != "" {
		r.failed = append(r.failed, unreached(ctx, drv, s.dir, callDir, co.Head, res.Base)...)
	}
	r.addRemedy(scan, lock)
	return r
}

// removableCheckout resolves the version control and the registered
// checkout s names. why is "" when it is a linked worktree that this
// session does not run in.
func removableCheckout(ctx context.Context, deps Dependencies, callDir string, s removalSite) (res types.VCSResolution, co types.RegisteredCheckout, why string) {
	res, err := resolveNamed(ctx, deps, s.dir, s.vcs)
	if err != nil || res.VCS == nil {
		return res, co, "version control is disabled or unresolvable for this workspace, so nothing about the worktree can be read"
	}
	all, err := res.VCS.RegisteredCheckouts(ctx, s.dir)
	if err != nil {
		return res, co, unreadableRegistry(s.vcs, err)
	}
	i := slices.IndexFunc(all, func(co types.RegisteredCheckout) bool { return samePath(co.Root, s.target) })
	switch {
	case i < 0:
		return res, co, fmt.Sprintf("it is not a worktree of this repository (`%s`)", listCheckouts(s.vcs))
	case all[i].Primary:
		return res, co, fmt.Sprintf("it is the main worktree, which holds the repository itself (`%s`)", listCheckouts(s.vcs))
	}
	co = all[i]
	if within(callDir, co.Root) || within(s.dir, co.Root) {
		return res, co, "this session runs in it; remove it from another checkout"
	}
	return res, co, ""
}

// listCheckouts is the command that lists name's checkouts.
func listCheckouts(name string) string {
	if name == "jj" {
		return "jj workspace list"
	}
	return name + " worktree list"
}

func unreadableRegistry(name string, err error) string {
	list := listCheckouts(name)
	if name == "git" {
		list += " --porcelain"
	}
	return fmt.Sprintf("the registered worktrees cannot be read (`%s`): %s", list, err.Error())
}

// checkoutStateFailures are the conditions co fails by its directory: gone,
// unreadable or holding changes.
func checkoutStateFailures(ctx context.Context, drv types.VCSDriver, name string, co types.RegisteredCheckout) []string {
	if _, err := os.Stat(co.Root); errors.Is(err, fs.ErrNotExist) {
		clearWith := "git worktree prune"
		if name == "jj" {
			clearWith = "jj workspace forget"
		}
		return []string{fmt.Sprintf("its directory is gone, so there is nothing to remove; `%s` clears the record", clearWith)}
	}
	status := fmt.Sprintf("git -C %s status", co.Root)
	if name != "git" {
		status = fmt.Sprintf("%s -R %s status", name, co.Root)
	}
	dirty, err := drv.DirtyFiles(ctx, co.Root, nil)
	switch {
	case err != nil:
		return []string{fmt.Sprintf("its status cannot be read (`%s`): %s", status, err.Error())}
	case len(dirty) > 0:
		return []string{fmt.Sprintf("it has %d modified, staged or untracked path(s), first %s (`%s`)", len(dirty), dirty[0], status)}
	}
	return nil
}

// checkoutJobScan is what the job rows say of one checkout. exited is a job
// that exited ungraded, and unfiled one that exited with no result.
type checkoutJobScan struct {
	failed          []string
	finished        []job.Job
	exited, unfiled string
}

func scanCheckoutJobs(deps Dependencies, rows []job.Job, tries job.Attempts, co types.RegisteredCheckout) checkoutJobScan {
	var scan checkoutJobScan
	for _, row := range rows {
		if row.Worktree.Standing() && samePath(row.Worktree.Root, co.Root) && !mayWorkIn(deps, rows, row) {
			scan.failed = append(scan.failed, fmt.Sprintf("job %s's fork made it, and only that job's holder or the session that forked it removes it (`%s`)",
				row.ID, hint.DescribeJob.With(row.ID)))
		}
		if !samePath(row.CheckoutRoot, co.Root) {
			continue
		}
		switch {
		case row.State == job.StateExited && tries.Result(row.ID) == nil:
			// No result was filed: only the tree can lose work.
			scan.unfiled = row.ID
		case row.State.Live():
			scan.failed = append(scan.failed, fmt.Sprintf("job %s (%s) was taken in it (`%s`)", row.ID, row.State, hint.DescribeJob.With(row.ID)))
			if row.State == job.StateExited {
				scan.exited = row.ID
			}
		case row.State == job.StatePass || row.State == job.StateFail:
			scan.finished = append(scan.finished, row)
		}
	}
	return scan
}

// checkoutLock is how a locked checkout fails its removal. forked is the job
// whose fork made and locked it, and owned a lock over a finished worker.
type checkoutLock struct {
	failed []string
	forked *job.Job
	owned  bool
}

func judgeCheckoutLock(deps Dependencies, rows, finished []job.Job, co types.RegisteredCheckout, s removalSite) checkoutLock {
	var lock checkoutLock
	switch {
	case !co.Locked || s.unlock:
	case co.LockReason == vcs.CheckoutLockReason:
		// git removes a locked worktree only with -f -f, which would also
		// discard changes, so a fork's checkout goes through magus, which
		// removes it only once it holds no work.
		i := slices.IndexFunc(rows, func(row job.Job) bool {
			return row.Worktree.Standing() && samePath(row.Worktree.Root, co.Root) && mayWorkIn(deps, rows, row)
		})
		if i < 0 {
			lock.failed = append(lock.failed, lockHeld(co))
			break
		}
		lock.forked = &rows[i]
		lock.failed = append(lock.failed, fmt.Sprintf("it is the checkout job %s's fork made and locked, which git removes only with -f -f; magus unlocks and removes it once the job ends", lock.forked.ID))
	default:
		switch owner := lockOwner(deps, rows, finished); {
		case owner == "":
			lock.failed = append(lock.failed, lockHeld(co))
		case s.force < 2:
			lock.failed = append(lock.failed, fmt.Sprintf("it is locked over the worker your session spawned for job %s, which finished, and git removes a locked worktree only with -f -f", owner))
			lock.owned = true
		}
	}
	return lock
}

// addRemedy sets the lead and next step of the first cause that has one.
func (r *removal) addRemedy(scan checkoutJobScan, lock checkoutLock) {
	forked := lock.forked
	switch {
	case scan.unfiled != "" && len(r.failed) > 0:
		r.lead = fmt.Sprintf("job %s exited without filing a result, and %s still holds work.", scan.unfiled, r.target)
		r.next = hint.NextForDenyRemedy(string(denyRuleWorktreeRemove), hint.JobExit.Argv(scan.unfiled),
			"exit files the result the job never filed")
	case scan.exited != "":
		r.lead = fmt.Sprintf("job %s exited and is not graded yet; wait for its grade before %s %s.", scan.exited, r.verb, r.target)
		r.next = hint.NextForDenyRemedy(string(denyRuleWorktreeRemove), hint.JobReap.Argv(scan.exited),
			"a job's worktree is removable once its grade is filed")
	case forked != nil && len(r.failed) == 1 && forked.State.Terminal():
		r.lead = fmt.Sprintf("job %s ended, and magus removes the checkout its fork made, keeping it if it holds work.", forked.ID)
		r.next = hint.NextForDenyRemedy(string(denyRuleWorktreeRemove), hint.JobReap.Argv(forked.ID),
			"wait unlocks and removes the checkout of every ended job once it holds no work")
	case forked != nil && len(r.failed) == 1:
		r.lead = fmt.Sprintf("job %s owns %s; ending it removes the checkout its fork made, keeping it if it holds work.", forked.ID, r.target)
		r.next = hint.NextForDenyRemedy(string(denyRuleWorktreeRemove), hint.JobExit.Argv(forked.ID),
			"exit ends the job, then unlocks and removes its checkout once it holds no work")
	case lock.owned && len(r.failed) == 1:
		r.lead = r.target + " is locked over your finished worker; git removes a locked worktree only with -f -f."
		r.next = hint.NextForDenyRemedy(string(denyRuleWorktreeRemove), []string{"git", "worktree", "remove", "-f", "-f", r.target},
			"every condition but the lock holds, and the lock is your own finished worker's")
	}
}

// mayRemoveWorktree is the cheap test that a line can hold a removal.
func mayRemoveWorktree(command string) bool {
	return strings.Contains(command, "worktree") || strings.Contains(command, "rm") || strings.Contains(command, "removeAll")
}

// isRecursiveRm reports an rm that deletes what lies under a directory.
func isRecursiveRm(c hint.Invocation) bool {
	if c.Name != "rm" {
		return false
	}
	for _, a := range c.Args {
		switch {
		case a == "--":
			return false
		case a == "--recursive":
			return true
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && strings.ContainsAny(a, "rR"):
			return true
		}
	}
	return false
}

func isWorktreeRemoval(c hint.Invocation) bool {
	return isWorktreeRemove(c) || isRecursiveRm(c)
}

// buzzRemoveAllRe finds fs\removeAll of a literal path, as in `buzz -e`.
var buzzRemoveAllRe = regexp.MustCompile(`\bfs\\removeAll\s*\(\s*"([^"\\$]+)"\s*\)`)

func removeAllPaths(command string) []string {
	matches := buzzRemoveAllRe.FindAllStringSubmatch(command, -1)
	paths := make([]string, 0, len(matches))
	for _, m := range matches {
		paths = append(paths, m[1])
	}
	return paths
}

// judgeRm judges an rm -r by its literal operands. An unreadable one passes:
// an rm names no worktree, so refusing it would refuse every `rm -rf "$tmp"`.
func judgeRm(ctx context.Context, deps Dependencies, at location, callDir string, c locatedCall) removal {
	if c.unfollowed || c.args == nil || !c.at.known {
		return removal{}
	}
	var targets []string
	for _, w := range c.args {
		lit, ok := literalArg(w.Parts)
		if !ok || strings.HasPrefix(lit, "-") || strings.HasPrefix(lit, "~") {
			continue
		}
		targets = append(targets, lit)
	}
	return judgeRmTargets(ctx, deps, at, callDir, c.at.dir, targets)
}

// judgeRmTargets judges each registered worktree at or under a target as its
// removal is judged, and returns the first that fails. Relative targets resolve
// from dir; a glob expands to what it matches now.
func judgeRmTargets(ctx context.Context, deps Dependencies, at location, callDir, dir string, targets []string) removal {
	if dir == "" {
		return removal{}
	}
	abs := absoluteTargets(dir, targets)
	if len(abs) == 0 {
		return removal{}
	}
	for _, t := range abs {
		if why := unlistedCheckout(ctx, deps, t); why != "" {
			return removal{verb: "removing", target: t, failed: []string{why}}
		}
	}
	regDir, names := registryDir(dir, callDir, abs)
	for _, name := range names {
		if got := judgeRmRegistry(ctx, deps, at, callDir, regDir, name, abs); len(got.failed) > 0 {
			return got
		}
	}
	return removal{}
}

// judgeRmRegistry judges each checkout name registers at regDir that lies at or
// under one of abs. A version control that lists none passes: its secondary
// checkouts are refused by [unlistedCheckout].
func judgeRmRegistry(ctx context.Context, deps Dependencies, at location, callDir, regDir, name string, abs []string) removal {
	r := removal{verb: "removing", target: "the worktree"}
	res, err := resolveNamed(ctx, deps, regDir, name)
	if err != nil || res.VCS == nil {
		r.failed = []string{"version control is disabled or unresolvable for this workspace, so which worktrees the deletion reaches cannot be read"}
		return r
	}
	all, err := res.VCS.RegisteredCheckouts(ctx, regDir)
	switch {
	case errors.Is(err, types.ErrVCSUnsupported):
		return removal{}
	case err != nil:
		r.failed = []string{unreadableRegistry(name, err)}
		return r
	}
	for _, co := range all {
		if !slices.ContainsFunc(abs, func(t string) bool { return within(co.Root, t) }) {
			continue
		}
		site := removalSite{target: filepath.Clean(co.Root), dir: regDir, vcs: name}
		one := removal{verb: "removing", target: site.target}
		if got := judgeRemovalSite(ctx, deps, at, callDir, site, one); len(got.failed) > 0 {
			return got
		}
	}
	return removal{}
}

// unlistedCheckout is why target, a secondary checkout whose version control
// cannot list its checkouts, cannot be judged, or "".
func unlistedCheckout(ctx context.Context, deps Dependencies, target string) string {
	if !vcs.IsSecondaryCheckout(target) {
		return ""
	}
	_, names := claimedCheckout(target)
	for _, name := range names {
		res, err := resolveNamed(ctx, deps, target, name)
		if err != nil || res.VCS == nil || !res.VCS.IsSecondaryCheckout(target) {
			continue
		}
		if _, err := res.VCS.RegisteredCheckouts(ctx, target); errors.Is(err, types.ErrVCSUnsupported) {
			return "it is a second checkout whose work cannot be judged: " + err.Error()
		}
	}
	return ""
}

// absoluteTargets are targets cleaned and resolved from dir, a glob replaced
// by the paths it matches.
func absoluteTargets(dir string, targets []string) []string {
	var abs []string
	for _, t := range targets {
		if !filepath.IsAbs(t) {
			t = filepath.Join(dir, t)
		}
		t = filepath.Clean(t)
		if strings.ContainsAny(t, "*?[") {
			matches, _ := filepath.Glob(t)
			abs = append(abs, matches...)
			continue
		}
		abs = append(abs, t)
	}
	return abs
}

// registryDir is the first of dir, callDir and abs inside a checkout, as an
// absolute path, with the version controls claiming it. Both are empty when
// none is.
func registryDir(dir, callDir string, abs []string) (string, []string) {
	for _, cand := range append([]string{dir, callDir}, abs...) {
		if cand == "" {
			continue
		}
		_, names := claimedCheckout(cand)
		if len(names) == 0 {
			continue
		}
		if a, err := filepath.Abs(cand); err == nil {
			return a, names
		}
		return cand, names
	}
	return "", nil
}

// ownsCheckout reports whether root is a standing checkout a fork made for a job the
// caller may work in (see [mayWorkIn]). A store that cannot be read owns nothing.
func ownsCheckout(ctx context.Context, deps Dependencies, at location, root string) bool {
	return slices.ContainsFunc(ownedCheckouts(ctx, deps, at), func(owned string) bool { return samePath(owned, root) })
}

// ownedCheckouts are the roots, cleaned, of the standing checkouts forks made for jobs the
// caller may work in (see [mayWorkIn]). A store that cannot be read owns nothing.
func ownedCheckouts(ctx context.Context, deps Dependencies, at location) []string {
	rows, err := readJobRows(ctx, at)
	if err != nil {
		return nil
	}
	var roots []string
	for _, row := range rows {
		if row.Worktree.Standing() && mayWorkIn(deps, rows, row) {
			roots = append(roots, filepath.Clean(row.Worktree.Root))
		}
	}
	return roots
}

// lineOwns reports which checkouts line may run magus in: the caller's own,
// and the one of the live row its BAGGAGE names.
func lineOwns(ctx context.Context, deps Dependencies, at location, line string, d Dialect) func(root string) bool {
	lease := ""
	if f, err := parseFile(line, d); err == nil {
		lease = lineBaggageLease(f)
	}
	return func(root string) bool {
		return ownsCheckout(ctx, deps, at, root) || lineLeaseOwnsCheckout(ctx, deps, at, lease, root)
	}
}

// lineLeaseOwnsCheckout reports whether lease, the one a line's own BAGGAGE
// names, is a live row whose standing checkout is root. A caller bound to
// another row cannot claim that row's checkout by naming its lease.
func lineLeaseOwnsCheckout(ctx context.Context, deps Dependencies, at location, lease, root string) bool {
	if lease == "" || deps.lease != "" && deps.lease != lease {
		return false
	}
	rows, err := readJobRows(ctx, at)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(rows, func(row job.Job) bool { return row.ID == lease })
	return i >= 0 && rows[i].State.Live() && rows[i].Worktree.Standing() && samePath(rows[i].Worktree.Root, root)
}

// mayWorkIn reports whether the caller is row's holder or its root: the session holding row
// or a job row descends from, a caller holding no job that no session spawned, or an agent
// spawned for row whose binding the call does not carry yet.
func mayWorkIn(deps Dependencies, rows []job.Job, row job.Job) bool {
	if deps.lease == "" {
		return deps.caller.Agent == "" || spawnedAsJob(deps.facts, rows, deps.caller.Agent, row.ID)
	}
	if deps.lease == row.ID {
		return true
	}
	return slices.ContainsFunc(job.Ancestors(rows, row.ID), func(a job.Job) bool { return a.ID == deps.lease })
}

// lockHeld is the condition a lock fails when nothing proves who holds it is done.
func lockHeld(co types.RegisteredCheckout) string {
	reason := "it is locked"
	if co.LockReason != "" {
		reason += fmt.Sprintf(" (%s)", co.LockReason)
	}
	return reason + ", so whoever locked it still holds it (`git worktree list --porcelain`)"
}

// lockOwner names the finished job whose worker locked a checkout, when the caller is the
// session that spawned it: a root caller, and a spawn record in its own session facts
// naming the job. "" when nothing proves that.
func lockOwner(deps Dependencies, rows, finished []job.Job) string {
	if !deps.caller.Identified() || deps.caller.Agent != "" {
		return ""
	}
	if deps.lease != "" {
		i := slices.IndexFunc(rows, func(row job.Job) bool { return row.ID == deps.lease })
		if i < 0 || rows[i].Parent != "" {
			return ""
		}
	}
	for _, row := range finished {
		if spawnedJob(deps.facts, rows, row.ID) {
			return row.ID
		}
	}
	return ""
}

// unreached reports the commits head carries that no remote-tracking ref and no base
// reaches, unless the current commit of callDir's checkout holds their changes, as
// [vcs.Reached] answers. A base naming nothing in this clone is left out: it reaches
// nothing, so dropping it only makes the answer stricter.
func unreached(ctx context.Context, drv types.VCSDriver, dir, callDir, head, base string) []string {
	var bases []string
	if base != "" {
		if _, err := drv.FindCommit(ctx, dir, base); err == nil {
			bases = append(bases, base)
		}
	}
	inspect := strings.Join(append([]string{"git log", head, "--not --remotes"}, bases...), " ")
	if drv.Name() != "git" {
		inspect = fmt.Sprintf("%s log -r '::%s ~ ::remote_bookmarks()'", drv.Name(), head)
	}
	ids, err := drv.UnpublishedRevisions(ctx, dir, head, bases...)
	switch {
	case err != nil:
		return []string{fmt.Sprintf("which of its commits are published cannot be read (`%s`): %s", inspect, err.Error())}
	case len(ids) == 0:
		return nil
	}
	commits := fmt.Sprintf("%d commit(s) on it, newest %.12s, are on no remote-tracking ref or base branch", len(ids), ids[0])
	// git's HEAD is what its users and messages name; jj's is its working-copy commit.
	mine, shown := "HEAD", "HEAD"
	if drv.Name() != "git" {
		current, err := drv.FindCommit(ctx, callDir, "")
		if err != nil {
			return []string{fmt.Sprintf("%s, and %s cannot read your checkout's current commit: %s", commits, drv.Name(), err.Error())}
		}
		mine, shown = current.ID, "@"
	}
	reach, err := vcs.Reached(ctx, drv, callDir, mine, head)
	switch {
	case err != nil && !errors.Is(err, types.ErrVCSUnsupported):
		return []string{fmt.Sprintf("%s, and whether your checkout's %s holds their changes cannot be read (`%s`): %s", commits, shown, inspect, err.Error())}
	case reach.Held:
		return nil
	}
	diff := fmt.Sprintf("git diff %.12s HEAD -- %s", head, reach.Differ[0])
	if drv.Name() != "git" {
		diff = fmt.Sprintf("%s diff --from %.12s --to @ %s", drv.Name(), head, reach.Differ[0])
	}
	why := fmt.Sprintf("%s, and %d path(s) they changed read differently in your checkout's %s, first %s (`%s`; `%s`)",
		commits, len(reach.Differ), shown, reach.Differ[0], inspect, diff)
	if err != nil {
		why += "; whether merging them would change anything was not checked: " + err.Error()
	}
	return []string{why}
}

// removalSite is where a located removal or unlock acts.
type removalSite struct {
	// target is the worktree it names, absolute, and dir where its version control runs.
	target, dir string
	// vcs names the version control that registers target.
	vcs    string
	unlock bool
	// force counts -f and --force, since only a second one removes a locked worktree.
	force int
}

// locateRemoval resolves the site of a located removal or unlock, or why it cannot. The
// single operand is resolved against git's -C chain.
func locateRemoval(c locatedCall) (removalSite, string) {
	switch {
	case c.unfollowed:
		return removalSite{}, "it runs inside a conditional, a function, or a loop whose words are not all literal, which the guard does not follow"
	case c.args == nil:
		return removalSite{}, "it is reached through a wrapper, whose arguments cannot be read as literal words"
	}
	at, g, ok := parseGitCall(c.args, c.at)
	if !ok || len(g.rest) != len(c.args)-g.at-1 {
		return removalSite{}, "a word on it is not literal or the directory it runs in is not knowable without running it"
	}
	s := removalSite{vcs: "git", unlock: g.rest[0] == "unlock"}
	var operands []string
	rest := g.rest[1:]
	for i, a := range rest {
		if a == "--" {
			operands = append(operands, rest[i+1:]...)
			break
		}
		switch {
		case a == "--force":
			s.force++
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-"):
			// Short options bundle, so -ff is two.
			if strings.Trim(a[1:], "f") == "" {
				s.force += len(a) - 1
			}
		default:
			operands = append(operands, a)
		}
	}
	if len(operands) != 1 || strings.HasPrefix(operands[0], "~") {
		return removalSite{}, "it does not name exactly one worktree as a literal path"
	}
	s.dir = at.dir
	if !filepath.IsAbs(s.dir) {
		abs, err := filepath.Abs(s.dir)
		if err != nil {
			return removalSite{}, "the directory it runs in cannot be resolved"
		}
		s.dir = abs
	}
	s.target = operands[0]
	if !filepath.IsAbs(s.target) {
		s.target = filepath.Join(s.dir, s.target)
	}
	s.target = filepath.Clean(s.target)
	return s, ""
}

// readJobRows is leaseRows for a rule that must refuse without a store: no cache directory
// is no job store to read, not an empty one.
func readJobRows(ctx context.Context, at location) ([]job.Job, error) {
	if at.cacheDir == "" {
		return nil, errors.New("no cache directory resolved for this workspace")
	}
	return leaseRows(ctx, at)
}

// samePath reports whether a and b name one place. Strings are compared after symlinks
// resolve, then the files by device and inode: EvalSymlinks keeps a case variant on a
// case-insensitive filesystem and a macOS firmlink spelling (/System/Volumes/Data/Users)
// as written, and git accepts both.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, rb := canonicalPath(a), canonicalPath(b)
	if ra == rb {
		return true
	}
	ia, err := os.Stat(ra)
	if err != nil {
		return false
	}
	ib, err := os.Stat(rb)
	return err == nil && os.SameFile(ia, ib)
}

// within reports whether p is root or lies under it, by the same two tests as samePath.
// A part of p that does not exist yet lies wherever its nearest existing ancestor does.
func within(p, root string) bool {
	rp, rr := canonicalPath(p), canonicalPath(root)
	if rel, err := filepath.Rel(rr, rp); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	ri, err := os.Stat(rr)
	if err != nil {
		return false
	}
	for d := rp; ; d = filepath.Dir(d) {
		if di, err := os.Stat(d); err == nil && os.SameFile(di, ri) {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}
