package edit

import "github.com/egladman/magus/types"

// move plans c.Path renamed to c.To.
//
// TODO: not built. It keeps bytes and mode, and the preview shows
// `rename from` and `rename to`.
func (x *expander) move(c types.SpliceChange) {
	x.refuse(c, "move is not built yet; create the file at its new path with splice\\create, then remove this one with splice\\remove")
}
