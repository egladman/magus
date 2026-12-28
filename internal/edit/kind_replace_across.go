package edit

import (
	"fmt"
	"strings"

	"github.com/egladman/magus/types"
)

// replaceAcross plans c once per path of c.Paths, as planReplace
// plans one path. A file holding neither old nor new is skipped;
// only a plan that skipped every file refuses on that account.
func (x *expander) replaceAcross(c types.SpliceChange) {
	seen := map[string]bool{}
	rels := make([]string, 0, len(c.Paths))
	for _, p := range c.Paths {
		rel, ok := localPath(p)
		switch {
		case !ok:
			x.refuse(types.SpliceChange{Path: p}, notLocal)
			return
		case seen[rel]:
			x.refuse(types.SpliceChange{Path: rel}, "path named twice; name each file once")
			return
		}
		seen[rel] = true
		rels = append(rels, rel)
	}

	var skipped []string
	for _, rel := range rels {
		before := len(x.out.Refused)
		x.planReplace(singleFile(c, rel))
		if len(x.out.Refused) == before+1 && strings.HasPrefix(x.out.Refused[before].Reason, absentFromBoth) {
			skipped = append(skipped, fmt.Sprintf("%s: %s", rel, x.out.Refused[before].Reason))
			x.out.Refused = x.out.Refused[:before]
			if before == 0 {
				x.out.Refused = nil
			}
		}
	}
	if len(skipped) == len(rels) {
		x.refuse(types.SpliceChange{Path: rels[0]}, fmt.Sprintf(
			"no file holds old or new, so nothing matched anywhere; %s", strings.Join(skipped, " | ")))
	}
}

// singleFile is c as the single-file replacement of rel.
func singleFile(c types.SpliceChange, rel string) types.SpliceChange {
	c.Paths = nil
	c.Path = rel
	return c
}
