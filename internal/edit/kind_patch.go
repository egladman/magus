package edit

import "github.com/egladman/magus/types"

// patch plans the unified diff in c.Diff.
//
// TODO: not built. Hunks group by file and match by context from a
// moving cursor, with line numbers as hints; create, delete and
// rename headers are read.
func (x *expander) patch(c types.SpliceChange) {
	x.refuse(c, "patch is not built yet; plan each edit with splice\\replace, splice\\create or splice\\remove")
}
