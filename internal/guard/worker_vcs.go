package guard

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// workerVCSOp names the version-control operation a worker lease may not run, short of a
// commit placed in its own checkout, or "" for one it may. It holds a worker to a list of
// what it may run rather than vcsMutation's list of what nobody may: a verb neither list
// names, a config alias included, is refused instead of slipping through.
func workerVCSOp(c hint.Invocation) string {
	if op := vcsMutation(c); op != "" {
		return op
	}
	sub, rest := vcsSubcommand(c)
	var may bool
	switch c.Name {
	case "git":
		may = workerMayRunGit(sub, rest)
	case "hg", "sl":
		may = workerMayRunHg(sub, rest)
	case "jj":
		may = workerMayRunJJ(sub, rest)
	default:
		return ""
	}
	if sub == "" || may {
		return ""
	}
	return fmt.Sprintf("%s %s", c.Name, sub)
}

// fastForward reports `git merge --ff-only <commit>` with nothing ahead of the
// verb. The stale-binary rule reads it and cannot place a call, so a -C that
// could name another checkout is refused.
func fastForward(c hint.Invocation) bool {
	return c.Name == "git" && len(c.Args) == 3 && c.Args[0] == "merge" && fastForwardWords(c.Args[1:])
}

// fastForwardWords reads the words after `git merge` as a fast-forward to a
// commit id. git refuses a diverged branch, so nothing is rewritten. A branch
// name is refused: following one drifts onto commits nobody handed the worker.
func fastForwardWords(words []string) bool {
	if len(words) != 2 {
		return false
	}
	flag, commit := words[0], words[1]
	if flag != "--ff-only" {
		flag, commit = commit, flag
	}
	return flag == "--ff-only" && commitID(commit)
}

// workerMergeFlags are the git merge options a worker's merge of its base may carry: none
// picks a strategy, so neither side of the merge can be dropped.
var workerMergeFlags = []string{"--no-edit", "--edit", "-e", "--ff", "--no-ff", "--ff-only", "--commit", "--no-commit",
	"--squash", "--log", "--no-log", "--stat", "-n", "--no-stat", "-q", "--quiet", "-v", "--verbose"}

// workerMerge reads `git merge` as a worker may run it: `--continue` or `--abort`, which
// finish or drop the merge under way (operand ""), or one revision merged with only
// workerMergeFlags and a message. ok is false for any other merge: an octopus, a strategy,
// or an option this list does not name.
func workerMerge(inv hint.Invocation) (operand string, ok bool) {
	sub, rest := vcsSubcommand(inv)
	if inv.Name != "git" || sub != "merge" {
		return "", false
	}
	if len(rest) == 1 && (rest[0] == "--continue" || rest[0] == "--abort") {
		return "", true
	}
	// A fast-forward adds no history, so mergesBase has no operand to judge.
	if fastForwardWords(rest) {
		return "", true
	}
	var operands []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "-m" || a == "--message":
			i++
		case strings.HasPrefix(a, "--message="), slices.Contains(workerMergeFlags, a):
		case strings.HasPrefix(a, "-"):
			return "", false
		default:
			operands = append(operands, a)
		}
	}
	if len(operands) != 1 {
		return "", false
	}
	return operands[0], true
}

// mergesBase reports operand naming the base a worker may merge into its own branch: base
// itself, its origin/ form, or the revision the job was handed or reported, by id.
// The branch of a job its row depends on, or a branch its integration row names in
// integrates, counts too, so the holder merges them with a message or from a path
// integrationMerge does not read. A job id is its branch name, so a stacked job reaches the work it builds on without a
// second base.
func mergesBase(operand, base string, row job.Job) bool {
	if row.Integrating() && slices.Contains(row.Integrates, operand) {
		return true
	}
	if slices.ContainsFunc(row.DependsOn, func(dep string) bool {
		return dep != "" && (operand == dep || operand == "origin/"+dep)
	}) {
		return true
	}
	if commitID(operand) {
		for _, token := range []string{row.Checkpoint, row.ReportedBase} {
			if rev, _ := types.ParseCheckpointToken(token); rev != "" && strings.HasPrefix(rev, operand) {
				return true
			}
		}
		return row.Worktree != nil && row.Worktree.Base != "" && strings.HasPrefix(row.Worktree.Base, operand)
	}
	return base != "" && (operand == base || operand == "origin/"+path.Base(base))
}

// pickOperands is the revisions a `git cherry-pick` or `git revert` names;
// false for any other. A revert writes the paths its revisions wrote.
func pickOperands(inv hint.Invocation) (revs []string, ok bool) {
	sub, rest := vcsSubcommand(inv)
	if inv.Name != "git" || sub != "cherry-pick" && sub != "revert" {
		return nil, false
	}
	return patchFlags(rest, "mX", cherryPickLongValued, func(string, string) {}, func(string) {}), true
}

// commitID reports a full or abbreviated hexadecimal object name, as `magus version` prints a
// build's commit.
func commitID(s string) bool {
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// addsCheckout reports a call that makes a second checkout of the repository by hand: `git
// worktree add`, `hg share` or `jj workspace add`. Sapling has no such verb.
func addsCheckout(c hint.Invocation) bool {
	sub, rest := vcsSubcommand(c)
	switch c.Name {
	case "git":
		return sub == "worktree" && firstWordIs(rest, "add")
	case "hg":
		return sub == "share"
	case "jj":
		return sub == "workspace" && firstWordIs(rest, "add")
	}
	return false
}

// removesOwnCheckout reports whether each worktree removal on command names the checkout
// row's fork made for it, which its holder may remove; the worktree-remove rule still
// judges whether that loses work.
func removesOwnCheckout(command, cwd string, row job.Job) bool {
	if !row.Worktree.Standing() {
		return false
	}
	calls, ok := locateCalls(command, DialectBash, cwd, isWorktreeRemove, false)
	if !ok || len(calls) == 0 {
		return false
	}
	for _, c := range calls {
		s, why := locateRemoval(c)
		if why != "" || !samePath(s.target, row.Worktree.Root) {
			return false
		}
	}
	return true
}

// addsScratchCheckout reports whether each checkout add on command makes its checkout
// under $XDG_CACHE_HOME/magus/tmp, a temp copy outside every workspace that moves nothing
// the orchestrator reads. A target the line does not spell as a literal path fails, and so
// does a relative one after a global option, which may move where it resolves from.
func addsScratchCheckout(command, cwd string) bool {
	scratch, err := scratchCheckouts()
	if err != nil {
		return false
	}
	calls, ok := locateCalls(command, DialectBash, cwd, addsCheckout, false)
	if !ok || len(calls) == 0 {
		return false
	}
	for _, c := range calls {
		if c.unfollowed || c.args == nil {
			return false
		}
		sub, rest := vcsSubcommand(c.inv)
		target := checkoutAddTarget(c.inv.Name, rest)
		if target == "" || strings.ContainsAny(target, "$`~") {
			return false
		}
		if !filepath.IsAbs(target) {
			if !c.at.known || c.at.dir == "" || len(c.inv.Args) == 0 || c.inv.Args[0] != sub {
				return false
			}
			target = filepath.Join(c.at.dir, target)
		}
		target = filepath.Clean(target)
		if samePath(target, scratch) || !within(target, scratch) {
			return false
		}
	}
	return true
}

// scratchCheckouts is $XDG_CACHE_HOME/magus/tmp, where temp copies of a
// repository go.
func scratchCheckouts() (string, error) {
	cache, err := xdg.CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "magus", "tmp"), nil
}

// integrationScratchCall reports a git call an integration holder may run on
// a detached scratch checkout. It makes or removes one, or stages, commits or
// merges an integrated branch in it. Every job checkout has a branch.
func integrationScratchCall(ctx context.Context, row job.Job, inv hint.Invocation, site vcsSite) bool {
	if !row.Integrating() || inv.Name != "git" || site.gitDir != "" || parseGit(inv.Args).configured {
		return false
	}
	sub, rest := vcsSubcommand(inv)
	if sub == "worktree" {
		return sharesRepository(row, site.dir) && scratchWorktreeChange(ctx, row, rest, site.dir)
	}
	if !detachedScratch(ctx, row, site.dir) {
		return false
	}
	if operand, merge := workerMerge(inv); merge {
		if operand == "" {
			return slices.Contains(rest, "--continue") || slices.Contains(rest, "--abort")
		}
		return slices.Contains(row.Integrates, operand)
	}
	return recordsCommit(inv) || sub == "add"
}

// sharesRepository reports dir in a checkout of row's own repository.
func sharesRepository(row job.Job, dir string) bool {
	_, mine, ok := gitCheckout(row.CheckoutRoot)
	if !ok {
		return false
	}
	_, there, ok := gitCheckout(dir)
	return ok && samePath(mine, there)
}

// scratchWorktreeChange reports `git worktree add --detach <dir> [<rev>]` of a
// dir under scratchCheckouts, or `git worktree remove [--force] <dir>` of a
// detached checkout there. rest is the words after `worktree`. A relative dir
// resolves from cwd.
func scratchWorktreeChange(ctx context.Context, row job.Job, rest []string, cwd string) bool {
	if firstWordIs(rest, "remove") {
		return detachedScratch(ctx, row, worktreeRemoveTarget(rest, cwd))
	}
	target := worktreeAddTarget(rest, cwd)
	return target != "" && inScratch(row, target)
}

// otherRepositoryWorktreeAdd reports a worktreeAddTarget call at site whose dir
// lies outside row's checkouts and scratchCheckouts. A removal never passes:
// its proof of ownership is files a worker can plant. A symlink swapped into
// dir after the judgment is not seen.
func otherRepositoryWorktreeAdd(ctx context.Context, row job.Job, inv hint.Invocation, site vcsSite) bool {
	g := parseGit(inv.Args)
	if g.sub != "worktree" || g.configured || site.gitDir != "" {
		return false
	}
	target := worktreeAddTarget(g.rest, site.dir)
	if target == "" || inOwnCheckout(row, target) || sharesRepository(row, target) {
		return false
	}
	if scratch, err := scratchCheckouts(); err != nil || within(target, scratch) {
		return false
	}
	return !inRepositoryCheckout(ctx, row, target)
}

// inRepositoryCheckout reports dir within the main checkout or a registered
// worktree of row's repository, a nested repository there included. A list
// that cannot be read reports true.
func inRepositoryCheckout(ctx context.Context, row job.Job, dir string) bool {
	if row.CheckoutRoot == "" {
		return true
	}
	res, err := vcs.Resolve(ctx, row.CheckoutRoot, "", types.VCSOptions{Name: "git"})
	if err != nil || res.VCS == nil {
		return true
	}
	all, err := res.VCS.RegisteredCheckouts(ctx, row.CheckoutRoot)
	if err != nil || len(all) == 0 {
		return true
	}
	return slices.ContainsFunc(all, func(co types.RegisteredCheckout) bool { return within(dir, co.Root) })
}

// worktreeAddTarget is the literalDir of `git worktree add --detach <dir>`.
// It is "" for an add without --detach or -d, or one making a branch.
func worktreeAddTarget(rest []string, cwd string) string {
	if !firstWordIs(rest, "add") {
		return ""
	}
	flags, positional := splitOptions(rest[1:], gitWorktreeAddValued)
	if !anyFlag(flags, "d", "--detach") || anyFlag(flags, "bB", "--orphan") || len(positional) == 0 {
		return ""
	}
	return literalDir(positional[0], cwd)
}

// worktreeRemoveTarget is the literalDir of `git worktree remove [--force]
// <dir>`. It is "" for another flag or other than one dir.
func worktreeRemoveTarget(rest []string, cwd string) string {
	if !firstWordIs(rest, "remove") {
		return ""
	}
	var targets []string
	for _, a := range rest[1:] {
		switch {
		case a == "--force" || a == "-f":
		case strings.HasPrefix(a, "-"):
			return ""
		default:
			targets = append(targets, a)
		}
	}
	if len(targets) != 1 {
		return ""
	}
	return literalDir(targets[0], cwd)
}

// literalDir is word resolved from cwd and cleaned. It is "" for a word that
// is empty or holds ~, $ or a backtick, which may expand elsewhere.
func literalDir(word, cwd string) string {
	if word == "" || strings.ContainsAny(word, "$`~") {
		return ""
	}
	if !filepath.IsAbs(word) {
		word = filepath.Join(cwd, word)
	}
	return filepath.Clean(word)
}

// inScratch reports dir lying below scratchCheckouts and outside row's own
// checkout.
func inScratch(row job.Job, dir string) bool {
	scratch, err := scratchCheckouts()
	if err != nil || dir == "" || samePath(dir, scratch) || !within(dir, scratch) {
		return false
	}
	return !inOwnCheckout(row, dir)
}

// inOwnCheckout reports dir in row's checkout_root or recorded worktree.
func inOwnCheckout(row job.Job, dir string) bool {
	own := []string{row.CheckoutRoot}
	if row.Worktree != nil {
		own = append(own, row.Worktree.Root)
	}
	return slices.ContainsFunc(own, func(root string) bool { return root != "" && within(dir, root) })
}

// detachedScratch reports dir standing in a git checkout under
// scratchCheckouts, outside row's own, with no branch checked out.
func detachedScratch(ctx context.Context, row job.Job, dir string) bool {
	if dir == "" {
		return false
	}
	root, _, ok := gitCheckout(dir)
	if !ok || !inScratch(row, root) {
		return false
	}
	res, err := vcs.Resolve(ctx, root, "", types.VCSOptions{Name: "git"})
	if err != nil || res.VCS == nil {
		return false
	}
	ref, err := res.VCS.Ref(ctx, root)
	return err == nil && ref == ""
}

// checkoutAddTarget is the directory a checkout add names, "" when its words do not name
// exactly one. rest is the words after the subcommand.
func checkoutAddTarget(tool string, rest []string) string {
	var valued []string
	switch tool {
	case "git":
		if !firstWordIs(rest, "add") {
			return ""
		}
		rest, valued = rest[1:], gitWorktreeAddValued
	case "jj":
		if !firstWordIs(rest, "add") {
			return ""
		}
		rest, valued = rest[1:], []string{"--name", "-r", "--revision", "--sparse-patterns", "-m", "--message"}
	case "hg":
	default:
		return ""
	}
	_, positional := splitOptions(rest, valued)
	switch {
	case tool == "hg" && len(positional) == 2:
		// hg share SOURCE DEST; DEST defaults to SOURCE's name here, so it must be spelled.
		return positional[1]
	case tool != "hg" && len(positional) >= 1:
		return positional[0]
	}
	return ""
}

// gitWorktreeAddValued is each `git worktree add` option taking the word after
// it as its value.
var gitWorktreeAddValued = []string{"-b", "-B", "--reason"}

// splitOptions divides words into options and operands. Each of valued takes
// the word after it, which lands in neither list. Every word after `--` is an
// operand.
func splitOptions(words, valued []string) (flags, positional []string) {
	for i := 0; i < len(words); i++ {
		a := words[i]
		switch {
		case a == "--":
			return flags, append(positional, words[i+1:]...)
		case slices.Contains(valued, a):
			flags = append(flags, a)
			i++
		case strings.HasPrefix(a, "-"):
			flags = append(flags, a)
		default:
			positional = append(positional, a)
		}
	}
	return flags, positional
}

// workerGitVerbs read the repository, or touch only the worker's own index and branch. rm
// and mv touch the tree too, and lease-write grades each path they name.
var workerGitVerbs = []string{
	"add", "annotate", "blame", "cat-file", "check-attr", "check-ignore", "check-ref-format",
	"cherry", "commit", "count-objects", "describe", "diff", "diff-files", "diff-index",
	"diff-tree", "for-each-ref", "grep", "help", "log", "ls-files", "ls-remote", "ls-tree",
	"merge-base", "mv", "name-rev", "range-diff", "restore", "rev-list", "rev-parse", "rm",
	"shortlog", "show", "show-branch", "show-ref", "stash", "status", "var", "verify-commit",
	"verify-tag", "version", "whatchanged",
}

// workerVCSMovesRefs reports a call that moves HEAD, a branch, a bookmark or the index: a
// worker's own state only in its own checkout, and another checkout's state anywhere else.
// A listing or a read moves nothing.
func workerVCSMovesRefs(c hint.Invocation) bool {
	sub, rest := vcsSubcommand(c)
	switch c.Name {
	case "git":
		switch sub {
		case "switch", "checkout", "restore", "stash", "add", "rm", "mv":
			return true
		case "branch":
			return len(positionals(rest)) > 0 && !anyFlag(rest, "alrv", "--list", "--all", "--remotes",
				"--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--show-current")
		}
	case "hg", "sl":
		switch sub {
		case "update", "up", "checkout", "co", "goto", "add", "addremove", "remove", "rm", "forget",
			"rename", "mv", "move", "copy", "cp", "shelve", "unshelve":
			return true
		case "bookmark", "book", "branch":
			return len(positionals(rest)) > 0 && !anyFlag(rest, "l", "--list")
		}
	case "jj":
		switch sub {
		case "new", "edit", "next", "prev":
			return true
		case "bookmark", "b":
			return firstWordIs(rest, "create", "c", "set", "s", "move", "m", "rename", "r", "delete", "d", "forget", "f", "track", "t", "untrack")
		}
	}
	return false
}

// movesNamedPaths reports a git mv, or an hg or sl rename, under no alias.
// It is judged on the located call, where a literal loop binds its variable.
func movesNamedPaths(c hint.Invocation) bool {
	if vcsMutation(c) != "" {
		return false
	}
	sub, _ := vcsSubcommand(c)
	switch c.Name {
	case "git":
		return sub == "mv"
	case "hg", "sl":
		return sub == "rename" || sub == "mv"
	}
	return false
}

// refMoveRoot is the checkout row may move refs in: its own worktree, else
// an integration job's fork checkout. "" when it has neither.
func refMoveRoot(row job.Job) string {
	switch {
	case row.Worktree.Standing():
		return row.Worktree.Root
	case row.Integrating():
		return row.CheckoutRoot
	}
	return ""
}

// moveRefusal is lease-vcs's answer for a call movesNamedPaths reports.
// A row with no checkout of its own is not placed.
func moveRefusal(ctx context.Context, opts types.VCSOptions, row job.Job, inv hint.Invocation, site vcsSite, unlocated string) vcsRefusal {
	sub, _ := vcsSubcommand(inv)
	op := fmt.Sprintf("%s %s", inv.Name, sub)
	root := cmp.Or(row.CheckoutRoot, "<checkout>")
	if row.Worktree.Standing() {
		root = row.Worktree.Root
	}
	spellOut := fmt.Sprintf(" Name every path, one call each: `%s %s %s %s <old> <new>`.", inv.Name, relocateFlag[inv.Name], root, sub)
	switch {
	case unlocated != "":
		return vcsRefusal{op: op, kind: vcsOpMoves, why: strings.ReplaceAll(unlocated, "commits", "moves") + spellOut}
	case workerVCSOp(inv) != "":
		return vcsRefusal{op: op, kind: vcsOpMoves, why: "It names a path the line does not spell out: `.`, `..`, a glob, a pattern or a list read from a file." + spellOut}
	case refMoveRoot(row) == "":
		return vcsRefusal{}
	}
	r := refMoveRefusal(ctx, opts, refMoveRoot(row), inv, site, "")
	r.kind = vcsOpMoves
	return r
}

// nonLiteralWords says why a located call's words cannot be read, "" when
// they can. A word mixing text with an expansion renders as the text alone,
// so a name read off it is not the one the shell passes. A `sh -c` payload
// arrives only as that rendered text.
func nonLiteralWords(c locatedCall) string {
	if c.args == nil && c.wrapped == nil {
		return "It runs through a shell payload, so what it names cannot be read."
	}
	for _, w := range slices.Concat(c.args, c.wrapped) {
		if _, ok := literalArg(w.Parts); !ok {
			return "A word of it is not one literal string, so what it names cannot be read."
		}
	}
	return ""
}

// boundPathOperands are the paths the line's version-control removes and moves
// name once a literal loop binds its variable. Lease-write's own reading leaves
// such a word unresolved and its path ungraded.
func boundPathOperands(command string, d Dialect, start string) []placedWord {
	calls, ok := locateCalls(command, d, start, func(c hint.Invocation) bool {
		_, names := vcsPathOperands(c.Name, c.Args)
		return names
	}, false)
	if !ok {
		return nil
	}
	var out []placedWord
	for _, c := range calls {
		site, unlocated := shellCommitSite(c)
		if unlocated != "" || nonLiteralWords(c) != "" {
			continue
		}
		ops, _ := vcsPathOperands(c.inv.Name, c.inv.Args)
		for _, op := range ops {
			out = append(out, placedWord{op, site.dir})
		}
	}
	return out
}

// directoryLandings grades each destination a directory move creates. A missing
// destination holds nothing to walk; it will hold the source's files. It maps
// the destination's absolute path to the first landing me may not write.
func directoryLandings(command string, d Dialect, start, home, checkout string, me job.Job) map[string]string {
	calls, ok := locateCalls(command, d, start, movesNamedPaths, false)
	if !ok {
		return nil
	}
	landings := map[string]string{}
	for _, c := range calls {
		site, unlocated := shellCommitSite(c)
		ops, _ := vcsPathOperands(c.inv.Name, c.inv.Args)
		if unlocated != "" || nonLiteralWords(c) != "" || len(ops) != 2 {
			continue
		}
		source, placedSource := placePath(ops[0], site.dir, home)
		dest, placedDest := placePath(ops[1], site.dir, home)
		if !placedSource || !placedDest {
			continue
		}
		rel, inside := workspaceRelative(checkout, dest)
		info, err := os.Lstat(source)
		if !inside || err != nil || !info.IsDir() || !holdsDeclaredPath(me.Paths.Write, rel) {
			continue
		}
		if _, err := os.Lstat(dest); err == nil {
			continue
		}
		landings[dest] = firstUnwritableLanding(source, rel, me)
	}
	return landings
}

// firstUnwritableLanding is the first file of source, named under rel, that me
// may not write. A walk that cannot finish answers rel, so it stays refused.
func firstUnwritableLanding(source, rel string, me job.Job) string {
	outside := ""
	err := filepath.WalkDir(source, func(p string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		under, err := filepath.Rel(source, p)
		if err != nil {
			return err
		}
		landing := path.Join(rel, filepath.ToSlash(under))
		_, denied, errDeny := declarationCovering(me.Paths.Deny, landing)
		_, mine, errMine := declarationCovering(me.Paths.Write, landing)
		if errDeny != nil || errMine != nil || denied || !mine {
			outside = landing
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return rel
	}
	return outside
}

func workerVCSDecision(what string, r vcsRefusal, row job.Job, role string) denial {
	if r.preparation.Reason == "" {
		return denial{Say: workerVCSDenial(what, r, row, role)}
	}
	d := denial{Say: r.preparation.String()}
	if len(r.preparation.Argv) > 0 {
		d.Next = []types.NextStep{hint.NextForDenyRemedy(string(denyRuleLeaseVCS), r.preparation.Argv, "Attach the job branch before retrying.")}
	}
	return d
}

// preparesOwnCheckout checks the job and checkout named by a branch remedy.
func preparesOwnCheckout(next types.NextStep, row job.Job, lease string) bool {
	if next.ID != hint.DenyRemedyPrefix+string(denyRuleLeaseVCS) || row.ID != lease || !row.Worktree.Standing() || !samePath(row.CheckoutRoot, row.Worktree.Root) {
		return false
	}
	if len(next.Argv) < 3 || !samePath(next.Argv[2], row.Worktree.Root) || next.Run != hint.NextForDenyRemedy(string(denyRuleLeaseVCS), next.Argv, "").Run {
		return false
	}
	argv := []string{"git", "-C", next.Argv[2], "switch"}
	return slices.Equal(next.Argv, append(argv, lease)) || slices.Equal(next.Argv, append(argv, "-c", lease))
}

func workerMayRunGit(sub string, rest []string) bool {
	switch sub {
	case "rm", "mv":
		if anyFlag(rest, "", "--pathspec-from-file") || !namesOnlyPaths(operands(rest, "")) {
			return false
		}
	case "branch":
		return !anyFlag(rest, "dDfmMcCu", "--delete", "--force", "--move", "--copy",
			"--set-upstream-to", "--unset-upstream", "--edit-description")
	case "switch":
		return !anyFlag(rest, "Cfm", "--force-create", "--force", "--discard-changes", "--merge")
	case "checkout":
		return !anyFlag(rest, "Bfm", "--force", "--merge")
	case "fetch":
		return !anyFlag(rest, "u", "--update-head-ok") && !fetchesIntoLocalRef(rest)
	case "config":
		return firstWordIs(rest, "get", "list") ||
			anyFlag(rest, "l", "--get", "--get-all", "--get-regexp", "--get-urlmatch", "--list")
	case "tag":
		return (len(rest) == 0 || anyFlag(rest, "l", "--list")) && !anyFlag(rest, "df", "--delete", "--force")
	case "remote":
		return len(rest) == 0 || firstWordIs(rest, "-v", "--verbose", "show", "get-url")
	case "reflog":
		return len(rest) == 0 || firstWordIs(rest, "show") || strings.HasPrefix(rest[0], "-")
	case "symbolic-ref":
		return !anyFlag(rest, "d", "--delete") && len(positionals(rest)) <= 1
	case "worktree":
		return firstWordIs(rest, "list")
	case "submodule":
		return len(rest) == 0 || firstWordIs(rest, "status", "summary")
	case "sparse-checkout":
		return firstWordIs(rest, "list")
	case "notes":
		return len(rest) == 0 || firstWordIs(rest, "list", "show")
	case "apply":
		return anyFlag(rest, "", "--check", "--stat", "--numstat", "--summary") &&
			!anyFlag(rest, "3", "--apply", "--index", "--cached", "--3way")
	}
	return slices.Contains(workerGitVerbs, sub)
}

// fetchesIntoLocalRef reports whether a fetch names a refspec with a destination, which
// moves a local branch instead of a remote-tracking one. The first positional is the
// remote, and a URL carries a colon of its own.
func fetchesIntoLocalRef(rest []string) bool {
	seen := 0
	for _, a := range rest {
		if a == "--" || strings.HasPrefix(a, "-") {
			continue
		}
		seen++
		if seen > 1 && strings.Contains(a, ":") {
			return true
		}
	}
	return false
}

var workerHgVerbs = []string{
	"add", "annotate", "blame", "branch", "branches", "cat", "ci", "commit", "diff", "files",
	"grep", "heads", "help", "id", "identify", "in", "incoming", "log", "manifest", "mv", "out",
	"outgoing", "parents", "paths", "remove", "rename", "rm", "root", "show", "smartlog", "ssl",
	"st", "status", "sum", "summary", "tip", "version", "whereami",
}

func workerMayRunHg(sub string, rest []string) bool {
	switch sub {
	case "remove", "rm", "rename", "mv":
		if anyFlag(rest, "IX", "--include", "--exclude") || !namesOnlyPaths(operands(rest, "IX")) {
			return false
		}
	case "bookmark", "bookmarks", "book":
		return !anyFlag(rest, "dfm", "--delete", "--force", "--rename")
	case "update", "up", "goto", "co", "checkout":
		return !anyFlag(rest, "C", "--clean")
	case "config":
		return !anyFlag(rest, "e", "--edit") && !slices.ContainsFunc(rest, func(a string) bool {
			return !strings.HasPrefix(a, "-") && strings.Contains(a, "=")
		})
	}
	return slices.Contains(workerHgVerbs, sub)
}

var workerJJVerbs = []string{
	"commit", "desc", "describe", "diff", "evolog", "help", "interdiff", "log", "new",
	"obslog", "root", "show", "st", "status", "version",
}

func workerMayRunJJ(sub string, rest []string) bool {
	switch sub {
	case "bookmark", "b", "branch":
		return firstWordIs(rest, "list", "l")
	case "config":
		return firstWordIs(rest, "get", "list", "path", "l")
	case "file":
		return firstWordIs(rest, "show", "list", "annotate")
	case "op", "operation":
		return firstWordIs(rest, "log", "show", "diff")
	case "workspace":
		return firstWordIs(rest, "list", "root")
	case "git":
		return firstWordIs(rest, "fetch")
	case "restore":
		return hasPositional(rest)
	}
	return slices.Contains(workerJJVerbs, sub)
}

// namesOnlyPaths reports operands that are each a path the line spells out. lease-write
// grades the words, so a pathspec the VCS expands (`.`, a glob, git's `:` magic, an hg
// `glob:` pattern) or one climbing out with `..` would remove files no word names.
func namesOnlyPaths(ops []string) bool {
	if len(ops) == 0 {
		return false
	}
	for _, op := range ops {
		clean := path.Clean(filepath.ToSlash(op))
		if clean == "." || clean == "/" || clean == ".." || strings.HasPrefix(clean, "../") || strings.ContainsAny(op, "*?[:") {
			return false
		}
	}
	return true
}

// anyFlag is hasFlag over several flags: any letter of shorts, or any of longs.
func anyFlag(args []string, shorts string, longs ...string) bool {
	for _, r := range shorts {
		if hasFlag(args, r, "") {
			return true
		}
	}
	return slices.ContainsFunc(longs, func(long string) bool {
		return hasFlag(args, 0, strings.TrimPrefix(long, "--"))
	})
}

func firstWordIs(args []string, words ...string) bool {
	return len(args) > 0 && slices.Contains(words, args[0])
}

// positionals are the non-flag arguments of args.
func positionals(args []string) []string {
	var out []string
	for _, a := range args {
		if a != "--" && !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

// leaseGradesVCS reports a lone git mv, accepted rebase, or merge workerMerge reads
// that lease-write and lease-vcs grade for a live worker. Agent-authoring sees no lease,
// so it stands down. It holds only for a plain call in the worker's checkout.
func leaseGradesVCS(ctx context.Context, deps Dependencies, actingLease, command string, d Dialect) bool {
	if actingLease == "" {
		return false
	}
	call, ok := soleCall(command, d)
	if !ok || len(call.Assigns) > 0 {
		return false
	}
	words := literalWords(call.Args)
	if len(words) < 2 || slices.Contains(words, "") || path.Base(words[0]) != "git" {
		return false
	}
	inv := hint.Invocation{Name: "git", Args: words[1:]}
	if g := parseGit(inv.Args); len(g.dirs) > 0 || g.opaque || g.configured || g.alias != "" {
		return false
	}
	moves := movesNamedPaths(inv) && workerVCSOp(inv) == ""
	_, merges := workerMerge(inv)
	if !moves && !merges && !isRebase(inv) {
		return false
	}
	cwd, ok := deps.workingDir()
	if !ok {
		return false
	}
	row, ok := actingLiveLease(ctx, deps, actingLease)
	if !ok || workerRole(row, deps.caller) == "" {
		return false
	}
	// A row declaring no write paths grades none, so a move on it stays refused.
	if moves && len(row.Paths.Write) == 0 {
		return false
	}
	root := row.CheckoutRoot
	if root == "" && row.Worktree != nil {
		root = row.Worktree.Root
	}
	return root != "" && within(cwd, root)
}

// pushedRebaseRefusal is why a worker may not rebase from upstream, "" when it may.
// A remote holding a commit the rebase rewrites would fork history others fetched.
func pushedRebaseRefusal(ctx context.Context, opts types.VCSOptions, backend string, site vcsSite, upstream string) string {
	root, ok := siteCheckout(ctx, opts, backend, site)
	if !ok {
		return "Which checkout it rebases in cannot be read, so whether a remote holds the commits it rewrites cannot be shown."
	}
	// A ref git cannot resolve fails the rebase itself, before it rewrites anything.
	if _, err := gitNames(ctx, root, "rev-parse", "--verify", "--quiet", upstream+"^{commit}"); err != nil {
		return ""
	}
	span := upstream + "..HEAD"
	all, errAll := gitNames(ctx, root, "rev-list", span)
	local, errLocal := gitNames(ctx, root, "rev-list", span, "--not", "--remotes")
	if err := cmp.Or(errAll, errLocal); err != nil {
		return fmt.Sprintf("The commits %s rewrites cannot be read in %s, so whether a remote holds them cannot be shown: %v.", upstream, root, err)
	}
	for _, c := range all {
		if !slices.Contains(local, c) {
			return fmt.Sprintf("It rewrites %s, which a remote holds, and a worker rebases only commits no remote holds.", c)
		}
	}
	return ""
}
