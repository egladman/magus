package guard

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// The sibling-checkout rule: a magus command aimed at a DIFFERENT CHECKOUT of the
// repository this session is in. It generalizes magusInThrowawayCopy, which denies
// the same mistake when the copy announces itself by living under /tmp.
//
// Split from internal/guard/shell.go because it reads the filesystem, and Evaluate
// is a pure function of the command line that is tested as one.
//
// Nothing here is magus-specific: a linked worktree is a git concept, so a
// workspace in any repository gets this rule without configuring anything.

// rankSiblingCheckout ranks the sibling-checkout reason against the verdict the
// pure rules already reached.
//
// An existing deny (pipe, throwaway handled inside Evaluate) stands; one block is
// enough.
func rankSiblingCheckout(v ShellVerdict, reason string) ShellVerdict {
	if reason == "" || v.Deny != "" {
		return v
	}
	return ShellVerdict{Deny: reason, Rule: denyRule{Name: denyRuleSiblingCheckout}}
}

// denySiblingCheckout returns the deny reason for a magus command relocated into
// another checkout of this repository, or "" when there is nothing to say.
//
// callDir is where the command runs, the hook payload's cwd. It, not the guard
// process's own working directory, is the session's checkout: a host may start its
// hooks in the repository's main checkout while the session works in a linked
// worktree, and judging from there refuses every cd into the session's own tree.
// Relative cd targets resolve against it too.
//
// It fails OPEN on every unknown: a path that cannot be resolved, a session that
// is not in a checkout at all. A guard that blocks because it could not read
// something has its priorities backwards.
//
// A cd into a DIFFERENT repository is deliberately not denied by THIS rule.
// That is legitimate in a multi-repo session, and the same as naming it with
// `--root`. Denying "other repository" here
// would export a false positive about sibling checkouts to every consumer of
// this guard to catch a mistake nobody makes.
//
// A checkout owned reports true for is the caller's own to work in: the checkout a fork made
// for its job or for a job it forked. owned may be nil, and is asked only about a sibling.
func denySiblingCheckout(callDir, command string, d Dialect, owned func(root string) bool) string {
	// No call directory is the process's own, which a relative path already resolves from.
	targets := magusCdTargets(command, d, cmp.Or(callDir, "."), userHome())
	if len(targets) == 0 {
		return ""
	}
	hereRoot, hereCommon, ok := gitCheckout(callDir)
	if !ok {
		return ""
	}
	for _, t := range targets {
		root, common, ok := gitCheckout(t)
		if !ok || common != hereCommon || root == hereRoot || (owned != nil && owned(root)) {
			continue
		}
		return fmt.Sprintf("magus guard denied a magus command relocated into %s, another checkout of this repository; run that checkout's own magus rooted there: `%s --root %s <args>`.\n\n"+
			"That is a different checkout of THIS repository, not a different workspace. A binary carries the guard rules and spell bytecode of the tree it was built from, so only that checkout's own binary judges it, and a gate that passes there says nothing about %s.\n\n"+
			"A run of a target here names the project instead. Taking a job in that checkout is `job exec` the same way, which binds this session to it. Work that belongs to the other checkout belongs to a session rooted there.",
			root, filepath.Join(root, "magus"), root, hereRoot)
	}
	return ""
}

// siblingCheckoutRemedy serves `cd <tree> && magus <args>` as that tree's own binary rooted
// there, the one command the workspace's foreign-binary rule lets through. A tree with no
// binary of its own gets no remedy.
//
// Only a verb that selects no projects and names no relative path: both resolve against
// the working directory, which the cd moved and the remedy does not.
func siblingCheckoutRemedy(callDir, command string, d Dialect) (string, []types.NextStep) {
	cmds, ok := ParseCommandsDialect(command, d)
	if !ok || len(cmds) != 2 || !isCdInvocation(cmds[0]) || len(cmds[0].Args) != 1 || !isMagusInvocation(cmds[1]) {
		return "", nil
	}
	targets := magusCdTargets(command, d, cmp.Or(callDir, "."), userHome())
	if len(targets) != 1 {
		return "", nil
	}
	_, hereCommon, ok := gitCheckout(callDir)
	if !ok {
		return "", nil
	}
	abs := canonicalPath(targets[0])
	root, common, ok := gitCheckout(abs)
	if !ok || common != hereCommon || root != abs {
		return "", nil
	}
	args := cmds[1].Args
	if magusFlag(args, "root") {
		return "", nil
	}
	if words := magusSubcommandWords(args); len(words) == 0 || isRunVerb(words[0]) || words[0] == "ls" {
		return "", nil
	}
	for _, a := range args {
		if a == "." || a == ".." || strings.HasPrefix(a, "./") || strings.HasPrefix(a, "../") {
			return "", nil
		}
	}
	bin := filepath.Join(root, "magus")
	if info, err := os.Stat(bin); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return "", nil
	}
	return fmt.Sprintf("`%s` is another checkout of this repository; run its own magus rooted there.", root),
		[]types.NextStep{hint.NextForDenyRemedy(string(denyRuleSiblingCheckout), slices.Concat([]string{bin, "--root", root}, args),
			"that checkout's own binary is the one its guard rules and spell bytecode were built from.")}
}

// resolvePath reads p as the shell would after starting in dir.
// It joins without cleaning, so a `..` stays for canonicalPath.
func resolvePath(dir, p string) string {
	if filepath.IsAbs(p) || dir == "" {
		return p
	}
	return fmt.Sprintf("%s%c%s", dir, filepath.Separator, p)
}

// gitCheckout resolves dir to the checkout containing it: the working tree's root,
// and the repository's common git directory, the one every checkout of a
// repository shares, and so the thing that makes two of them compare equal.
//
// ok is false when dir is in no checkout, or when anything about it cannot be
// read. A dir that does not exist yet still resolves through its nearest existing
// ancestor, which is what a cd into a not-yet-created subdirectory should mean.
func gitCheckout(dir string) (root, common string, ok bool) {
	// Both sides get symlinks resolved, so /var and /private/var (or a worktree
	// reached through a symlinked parent) compare as one place rather than as two
	// repositories that merely look alike.
	abs := canonicalPath(dir)
	for {
		gitPath := filepath.Join(abs, ".git")
		if info, err := os.Lstat(gitPath); err == nil {
			if info.IsDir() {
				return abs, gitPath, true
			}
			if c, ok := gitFileCommonDir(gitPath); ok {
				return abs, c, true
			}
			return "", "", false
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", "", false
		}
		abs = parent
	}
}

// claimedCheckout is the nearest claimed directory at or above dir, with each
// claimant's name: a colocated checkout has two. root is "" when none is.
func claimedCheckout(dir string) (root string, names []string) {
	abs := canonicalPath(dir)
	for {
		for _, m := range vcs.Markers() {
			if _, err := os.Lstat(filepath.Join(abs, m)); err == nil {
				names = append(names, strings.TrimPrefix(m, "."))
			}
		}
		if len(names) > 0 {
			return abs, names
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", nil
		}
		abs = parent
	}
}

// repositoryStores names the stores the checkout holding dir records into, so
// two checkouts of one repository share one.
func repositoryStores(dir string) []string {
	root, names := claimedCheckout(dir)
	var stores []string
	for _, name := range names {
		switch name {
		case "git":
			if _, common, ok := gitCheckout(root); ok {
				stores = append(stores, common)
			}
		case "jj":
			stores = append(stores, sharedStore(filepath.Join(root, ".jj"), "repo"))
		case "hg":
			stores = append(stores, sharedStore(filepath.Join(root, ".hg"), "sharedpath"))
		default:
			stores = append(stores, canonicalPath(filepath.Join(root, "."+name)))
		}
	}
	return stores
}

// sharedStore follows meta/pointer. A jj secondary workspace and an hg share
// hold a file there naming the store. Otherwise the checkout holds its own.
func sharedStore(meta, pointer string) string {
	p := filepath.Join(meta, pointer)
	info, err := os.Stat(p)
	switch {
	case err != nil:
		return canonicalPath(meta)
	case info.IsDir():
		return canonicalPath(p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return canonicalPath(p)
	}
	at := strings.TrimSpace(string(b))
	if !filepath.IsAbs(at) {
		at = filepath.Join(meta, at)
	}
	// hg names the source's .hg, which is what an unshared checkout answers.
	return canonicalPath(at)
}

// gitFileCommonDir reads the common git directory out of a `.git` FILE, the shape
// git writes for a linked worktree and for a submodule.
//
// A worktree's file points into `<common>/worktrees/<name>`; trimming that suffix
// is the whole trick, because it is what leaves two checkouts of one repository
// holding the same string. A submodule's points straight at its own git dir with
// no worktrees segment, and that dir IS its common one: a submodule is its own
// repository, so it correctly compares unequal to its parent.
func gitFileCommonDir(gitFile string) (string, bool) {
	data, err := os.ReadFile(gitFile)
	if err != nil {
		return "", false
	}
	p, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	if p = strings.TrimSpace(p); p == "" {
		return "", false
	}
	// git accepts a relative gitdir, resolved against the directory holding the file.
	if !filepath.IsAbs(p) {
		p = filepath.Join(filepath.Dir(gitFile), p)
	}
	if i := strings.LastIndex(p, string(filepath.Separator)+"worktrees"+string(filepath.Separator)); i >= 0 {
		p = p[:i]
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return filepath.Clean(p), true
}
