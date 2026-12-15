package spells

import (
	"fmt"
)

func ExampleSpell_RenderCommand() {
	lint := Command{
		Bin:  "check",
		Args: []string{"."},
		Charms: map[string]Charm{
			"auto-fix": {Ops: []PatchOp{{Op: "add", Path: "/0", Value: "--fix"}}},
		},
	}
	s := New("example", Options{Operations: map[string]Op{"lint": {Command: lint}}})
	bin, args, ok, err := s.RenderCommand("lint", []string{"autoFix"})
	if err != nil || !ok {
		return
	}
	fmt.Println(bin, args)
	// Output: check [--fix .]
}
