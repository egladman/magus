package command

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Resolution is what Resolve found for one command line.
type Resolution struct {
	Path    []string  // the words that named commands, in order
	Chain   []Command // the commands Path names
	Unknown string    // the first word a Closed command refused, "" when none
}

// Resolve walks words, a command line without flags, down root's tree to a
// leaf. A word no child names ends the walk: a Closed command refuses it as
// Unknown, and otherwise it is an operand. Invoke takes children by the same
// lookup. A program's own dispatch calls Resolve, so a hook reads a line as the
// program will.
func Resolve(root Command, words []string) Resolution {
	var r Resolution
	c := root
	for _, w := range words {
		if len(c.Children) == 0 {
			break
		}
		child, ok := c.child(w)
		if !ok {
			if c.Closed {
				r.Unknown = w
			}
			break
		}
		c = child
		r.Path = append(r.Path, w)
		r.Chain = append(r.Chain, c)
	}
	return r
}

func (c Command) child(name string) (Command, bool) {
	i := slices.IndexFunc(c.Children, func(child Command) bool { return child.Name == name })
	if i < 0 {
		return Command{}, false
	}
	return c.Children[i], true
}

// usageAlternation is the <a|b> a Usage line spells a choice of words with.
var usageAlternation = regexp.MustCompile(`<([^<>|]+(?:[|][^<>|]+)+)>`)

// checkClosed refuses a Closed command with no Children, which would refuse
// every word. It refuses a Usage alternation that lists other words than the
// children help lists: help would offer a word Resolve refuses.
func checkClosed(command string, c Command) error {
	if !c.Closed {
		return nil
	}
	if len(c.Children) == 0 {
		return fmt.Errorf("command:%s is Closed with no Children, so it refuses every word", command)
	}
	m := usageAlternation.FindStringSubmatch(c.Usage)
	if m == nil {
		return nil
	}
	listed := strings.Split(m[1], "|")
	visible := c.Visible().Children
	children := make([]string, len(visible))
	for i, child := range visible {
		children[i] = child.Name
	}
	slices.Sort(listed)
	slices.Sort(children)
	if !slices.Equal(listed, children) {
		return fmt.Errorf("command:%s is Closed and its Usage lists <%s>, but its children are <%s>", command, m[1], strings.Join(children, "|"))
	}
	return nil
}
