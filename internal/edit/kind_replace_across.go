package edit

import "github.com/egladman/magus/types"

// replaceAcross plans one replacement over every file in c.Paths.
//
// TODO: not built. It skips a file with no match and refuses only
// when nothing matched anywhere.
func (x *expander) replaceAcross(c types.SpliceChange) {
	c.Path = c.Paths[0]
	x.refuse(c, "replaceAcross is not built yet; plan one splice\\replace per path")
}
