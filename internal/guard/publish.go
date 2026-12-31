package guard

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// remedyPublish lands commits on another branch. Switch, worktree and cherry-pick move a
// checkout, and the guard cannot place a clone.
const remedyPublish = "to put commits on another branch without moving this checkout, build them in the object store, one call each: " +
	"`git replay --ref-action=print --onto <base> <first>^..<last>` (or `git merge-tree --write-tree` then `git commit-tree`), " +
	"then `git push origin <new sha>:refs/heads/<branch>`; `git fetch origin <branch>` brings a base first, and `git format-patch --stdout <range>` prints them as a patch"

// objectOnlyGit reports a git command that only writes objects and prints what it made.
// An agent builds a commit for another branch this way; no ref moves until it pushes.
func objectOnlyGit(g gitCommand) bool {
	if g.configured {
		return false
	}
	switch g.sub {
	case "commit-tree":
		return true
	case "merge-tree":
		return slices.Contains(g.rest, "--write-tree")
	case "replay":
		return slices.Contains(g.rest, "--ref-action=print")
	case "format-patch":
		return slices.Contains(g.rest, "--stdout") && !slices.ContainsFunc(g.rest, func(a string) bool {
			return a == "-o" || strings.HasPrefix(a, "--output")
		})
	case "fetch":
		// git refuses to move the checked-out branch unless told to, and an upload-pack
		// or submodule flag would run or write past the object store.
		return !slices.ContainsFunc(g.rest, func(a string) bool {
			return strings.Contains(a, "upload-pack") || strings.Contains(a, "recurse-submodules") || a == "--update-head-ok" || a == "-u"
		})
	}
	return false
}

// renamesBranch reports `git branch -m [<old>] <new>` with no other flag. It moves no
// commit, and git refuses a name already taken unless forced. The branch-name denial
// hands out this command.
func renamesBranch(g gitCommand) bool {
	if g.configured || g.sub != "branch" || len(g.rest) < 2 || len(g.rest) > 3 {
		return false
	}
	return (g.rest[0] == "-m" || g.rest[0] == "--move") && !slices.ContainsFunc(g.rest[1:], func(a string) bool {
		return strings.HasPrefix(a, "-")
	})
}

// runsGit reports a line that starts git anywhere in it.
func runsGit(command string, d Dialect) bool {
	f, err := parseFile(command, d)
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok && len(call.Args) != 0 {
			for _, inv := range peelWrappers(literalWords(call.Args), d) {
				found = found || inv.Name == "git"
			}
		}
		return !found
	})
	return found
}
