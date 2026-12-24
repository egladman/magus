package command

import "slices"

// Resolution is what Resolve found for one command line.
type Resolution struct {
	Path    []string  // the words that named commands, in order
	Chain   []Command // the commands Path names
	Unknown string    // the first word a Closed command refused, "" when none
}

// Resolve walks words, a command line with its flags taken out, down root's
// tree. It stops at a leaf. A word that names no child ends the walk: a
// Closed command refuses it as Unknown, any other reads it as an operand.
// Execute dispatches through Resolve, so a hook that judges a command line
// reads it as the program will.
func Resolve(root Command, words []string) Resolution {
	var r Resolution
	c := root
	for _, w := range words {
		if len(c.Children) == 0 {
			break
		}
		i := slices.IndexFunc(c.Children, func(child Command) bool { return child.Name == w })
		if i < 0 {
			if c.Closed {
				r.Unknown = w
			}
			break
		}
		c = c.Children[i]
		r.Path = append(r.Path, w)
		r.Chain = append(r.Chain, c)
	}
	return r
}
