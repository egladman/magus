package edit

import "github.com/egladman/magus/types"

// removeRecursive plans the removal of every file under the
// directory c.Path.
//
// TODO: not built. It expands from the tree's tracked files to one
// remove per file, keeps each file Tree.Removable refuses in
// Expansion.Kept with its directory, notes untracked files the same
// way, and refuses the workspace root.
func (x *expander) removeRecursive(c types.SpliceChange) {
	x.refuse(c, "recursive removal is not built; plan one splice\\remove per entry, then one for the directory")
}
