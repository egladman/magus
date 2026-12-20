package layout

import (
	"path"
)

// Entry is one path of a tree [Diff] compares. Key is the caller's identity
// for the content, such as a file's digest. A removed and an added path are
// one move only when their base names and Keys match.
type Entry struct {
	Path string
	Key  string
}

// TreeDiff is the result of [Diff]: the tree before the change and the tree after
// it, each ready for [Tree]. Print Before, then After under it, never side by
// side, so the output stays copyable.
type TreeDiff struct {
	Before []Branch
	After  []Branch
}

// Diff builds both trees with [PathNodes] and marks what changed. A path only
// before is ChangeRemoved; a path only after is ChangeAdded. A removed and an
// added path with one base name and one non-empty Key are a ChangeMoved pair.
// Each Note names the other side. When the pairing is not unique, Diff guesses
// no move.
func Diff(before, after []Entry) TreeDiff {
	was, now := keysByPath(before), keysByPath(after)
	gone := identities(was, now)
	came := identities(now, was)
	movedTo := map[string]string{}
	for id, from := range gone {
		if to := came[id]; len(from) == 1 && len(to) == 1 {
			movedTo[from[0]] = to[0]
		}
	}
	movedFrom := make(map[string]string, len(movedTo))
	for from, to := range movedTo {
		movedFrom[to] = from
	}
	return TreeDiff{
		Before: marked(was, now, movedTo, ChangeRemoved, "moves to "),
		After:  marked(now, was, movedFrom, ChangeAdded, "was "),
	}
}

func keysByPath(entries []Entry) map[string]string {
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[path.Clean(e.Path)] = e.Key
	}
	return out
}

type identity struct{ base, key string }

// identities groups the keyed paths of side that other lacks by what a move
// would keep.
func identities(side, other map[string]string) map[identity][]string {
	out := map[identity][]string{}
	for p, key := range side {
		if _, ok := other[p]; ok || key == "" {
			continue
		}
		id := identity{base: path.Base(p), key: key}
		out[id] = append(out[id], p)
	}
	return out
}

func marked(side, other, moved map[string]string, only Change, notePrefix string) []Branch {
	paths := make([]string, 0, len(side))
	for p := range side {
		paths = append(paths, p)
	}
	branches, fulls := pathBranches(paths)
	for i, full := range fulls {
		if full == "" {
			continue
		}
		if peer, ok := moved[full]; ok {
			branches[i].Change, branches[i].Note = ChangeMoved, notePrefix+peer
		} else if _, ok := other[full]; !ok {
			branches[i].Change = only
		}
	}
	return branches
}
