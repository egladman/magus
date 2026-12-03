package guard

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/libs/clikit/command"
)

// effectReach orders the Effects by how far past the process each one reaches.
var effectReach = []command.Effect{
	command.EffectRead, command.EffectStream, command.EffectWait,
	command.EffectRun, command.EffectLocalWrite, command.EffectSharedWrite,
}

// magusEffect is the Effect the tree declares for a magus argv's deepest command, or
// for a flag the argv sets. The farthest-reaching flag wins, so a read flag cannot
// hide a write. ok is false when no Effect is declared.
func magusEffect(args []string) (command.Effect, bool) {
	c, ok := magusCommand(magusSubcommandWords(args))
	if !ok {
		return "", false
	}
	effect, rank := c.Effect, -1
	for _, f := range c.Flags {
		if f.AliasOf != "" || f.Effect == "" || !flagSet(args, f, c.Flags) {
			continue
		}
		if r := slices.Index(effectReach, f.Effect); r > rank {
			effect, rank = f.Effect, r
		}
	}
	return effect, effect != ""
}

// magusCommand is the deepest command words name from the front. The words past it
// are its operands.
func magusCommand(words []string) (command.Command, bool) {
	var found command.Command
	ok := false
	level := commands.Root.Spec.Children
	for _, w := range words {
		i := slices.IndexFunc(level, func(c command.Command) bool { return c.Name == w })
		if i < 0 {
			break
		}
		found, ok = level[i], true
		level = found.Children
	}
	return found, ok
}

// flagSet reports an argv giving f, under its name or an alias in flags, a value other
// than its Default. A bool reads as Go's flag package reads it, `--no-` included; any
// other kind is set once given.
func flagSet(args []string, f command.Flag, flags []command.Flag) bool {
	names := []string{f.Name}
	for _, a := range flags {
		if a.AliasOf == f.Name {
			names = append(names, a.Name)
		}
	}
	set := false
	for _, a := range args {
		if a == "--" {
			break
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		if trimmed == a {
			continue
		}
		name, value, joined := strings.Cut(trimmed, "=")
		on := true
		if !slices.Contains(names, name) {
			base, negated := strings.CutPrefix(name, "no-")
			if f.Kind != command.Bool || !negated || !slices.Contains(names, base) {
				continue
			}
			on = false
		}
		if f.Kind != command.Bool {
			set = true
			continue
		}
		if joined {
			v, err := strconv.ParseBool(value)
			on = err != nil || v == on
		}
		set = on != (f.Default == true)
	}
	return set
}
