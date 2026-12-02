package edit

import "github.com/egladman/magus/types"

// jsonPatch plans the RFC 6902 operations in c.Ops over c.Path.
//
// TODO: not built. JSON takes every op. YAML takes replace and test
// of a scalar as a byte-span rewrite that keeps comments, and
// refuses the rest.
func (x *expander) jsonPatch(c types.SpliceChange) {
	x.refuse(c, "jsonPatch is not built yet; replace the text with splice\\replace")
}
