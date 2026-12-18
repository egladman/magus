package main

import (
	"context"
	"path/filepath"

	spellgen "github.com/egladman/magus/internal/generate/spells"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
)

func spellsCommand() command.Command {
	var root string
	return command.Command{
		Name:  "spells",
		Short: "Write the language spells and the spell catalog",
		Flags: []command.Flag{
			{Name: "root", Kind: command.String, Doc: "workspace `root` holding libs/spell; every output path is joined onto it", Target: &root},
		},
		Run: func(context.Context, command.Invocation) error {
			if root == "" {
				return exit.Usagef("usage: magus-utils spells -root <workspace root>")
			}
			return spellgen.Generate(filepath.Join(root, "libs", "spell"))
		},
	}
}
