package edit

import "github.com/egladman/magus/types"

// createExecutable plans c as a new file with its executable bit set.
//
// TODO: not built. It plans as create does: Creation.Mode carries
// the mode, and Resolve stages the file 0o755.
func (x *expander) createExecutable(c types.SpliceChange) {
	x.refuse(c, "create mode is not built yet; leave mode unset to create a regular file")
}
