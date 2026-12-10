package guard

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/clikit/command"
)

// closedGroupUsage matches a usage line that enumerates its subcommands.
// Such a group takes no free positional. `ls` and `query` do, and the tree
// does not describe them.
var closedGroupUsage = regexp.MustCompile(`<[^<>]*\|[^<>]*>`)

var verbosityFlag = regexp.MustCompile(`^v+$`)

// unknownArgv is a magus call the command tree does not accept.
type unknownArgv struct {
	typed   string
	nearest string
	// flag is set when the words resolved and a flag did not.
	flag bool
}

// unknownMagusArgv refuses a magus call the judging binary's command tree
// rejects. It never allows: a call the tree accepts keeps the rules about
// the shape around it.
func unknownMagusArgv(deps Dependencies, work []hint.Invocation) (ShellVerdict, bool) {
	for _, c := range work {
		if !isMagusInvocation(c) {
			continue
		}
		bad, ok := resolveUnknownArgv(c.Args)
		if !ok {
			continue
		}
		bin := hint.BinaryName()
		deny := fmt.Sprintf("%s (%s) has no command or flag `%s`",
			cmp.Or(deps.Binary, "this magus"), cmp.Or(deps.BinaryVersion, "an unknown version"), bad.typed)
		if bad.nearest != "" {
			deny += fmt.Sprintf("; the nearest is `%s %s`", bin, bad.nearest)
		}
		why := fmt.Sprintf("`%s help` lists the commands this build has.", bin)
		if bad.flag {
			why = fmt.Sprintf("magus exits 2 on a flag the command does not bind. `%s %s -h` lists the ones it does.", bin, bad.nearest)
		}
		argv := strings.Join(append([]string{c.Name}, c.Args...), " ")
		return ShellVerdict{
			Deny: deny + ".",
			Why:  why,
			Rule: denyRule{Name: denyRuleUnknownMagusArgv, Arg: argv},
		}, true
	}
	return ShellVerdict{}, false
}

// unacceptedArgv reports why this binary's command tree refuses args, a magus
// command line without the leading magus word. ok is true when the tree takes it.
//
// Values are checked by kind only. Custom and OptionalBool flags pass unchecked.
func unacceptedArgv(args []string) (cause string, ok bool) {
	path, chain, bad, refused := walkArgv(args)
	if refused {
		switch {
		case bad.flag:
			return fmt.Sprintf("no flag `%s` on `%s`", bad.typed, strings.Join(append([]string{"magus"}, path...), " ")), false
		case bad.nearest != "":
			return fmt.Sprintf("no command `%s`; the nearest is `magus %s`", bad.typed, bad.nearest), false
		}
		return fmt.Sprintf("no command `%s`", bad.typed), false
	}
	if len(chain) == 0 {
		return "", true
	}
	if cause, bad := badFlagValue(args, chain); bad {
		return cause, false
	}
	return "", true
}

// resolveUnknownArgv resolves args against commands.Root. Words past `--`
// belong to the tool a target runs, so they are not read.
func resolveUnknownArgv(args []string) (unknownArgv, bool) {
	_, _, bad, ok := walkArgv(args)
	return bad, ok
}

// walkArgv is resolveUnknownArgv that also returns the words it resolved and
// the commands they name. Both are empty for a line with no words or a help call.
func walkArgv(args []string) (path []string, chain []command.Command, bad unknownArgv, refused bool) {
	words := magusSubcommandWords(args)
	if len(words) == 0 || words[0] == commands.Help.Name {
		return nil, nil, unknownArgv{}, false
	}
	level := commands.Root.Spec.Children
	for _, w := range words {
		i := slices.IndexFunc(level, func(c command.Command) bool { return c.Name == w })
		if i < 0 {
			if len(chain) > 0 && !closedGroupUsage.MatchString(chain[len(chain)-1].Usage) {
				break
			}
			return path, chain, unknownArgv{typed: strings.Join(append(slices.Clone(path), w), " "), nearest: nearestCommand(w, path, level)}, true
		}
		chain = append(chain, level[i])
		path = append(path, w)
		level = level[i].Children
		if len(level) == 0 {
			break
		}
	}
	name, ok := unboundFlag(args, chain)
	if !ok {
		return path, chain, unknownArgv{}, false
	}
	return path, chain, unknownArgv{typed: "--" + name, nearest: strings.Join(path, " "), flag: true}, true
}

// listVerbs are the words that ask to enumerate.
var listVerbs = map[string]bool{"ls": true, "list": true}

// nearestCommand is the command path to offer for the unknown word w under path, ""
// for none. A word asking to list never gets a command that writes: `job ls` points at
// `ls jobs`, never the nearer `job rm`.
func nearestCommand(w string, path []string, level []command.Command) string {
	reads := listVerbs[strings.ToLower(w)]
	if reads && len(path) > 0 {
		if noun, ok := lsNoun(path[0]); ok {
			return "ls " + noun
		}
	}
	var names []string
	for _, c := range level {
		if !reads || c.Effect == command.EffectRead {
			names = append(names, c.Name)
		}
	}
	near := hint.Nearest(w, names)
	if near == "" {
		return ""
	}
	return strings.Join(append(slices.Clone(path), near), " ")
}

// lsNoun is the noun `magus ls` takes for group, plural first.
func lsNoun(group string) (string, bool) {
	root := commands.Root.Spec.Children
	i := slices.IndexFunc(root, func(c command.Command) bool { return c.Name == "ls" })
	if i < 0 {
		return "", false
	}
	for _, want := range []string{group + "s", group} {
		if slices.ContainsFunc(root[i].Children, func(c command.Command) bool { return c.Name == want }) {
			return want, true
		}
	}
	return "", false
}

// unboundFlag returns the first flag in args that no command on the path,
// no global flag and no help flag binds.
func unboundFlag(args []string, chain []command.Command) (string, bool) {
	bound := map[string]command.Flag{}
	for _, c := range slices.Concat([]command.Command{commands.Root.Spec.Command}, chain) {
		for _, f := range c.Flags {
			bound[f.Name] = f
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return "", false
		}
		if len(a) < 2 || a[0] != '-' {
			continue
		}
		name, _, joined := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		takes, global := MagusFlagTakesValue(name)
		f, own := bound[name]
		if own {
			takes = f.Kind != command.Bool && f.Kind != command.Custom
		}
		if !own && !global {
			base := strings.TrimPrefix(name, "no-")
			bf, negates := bound[base]
			_, globalBase := MagusFlagTakesValue(base)
			switch {
			case name == "h" || name == "help" || verbosityFlag.MatchString(name):
			case negates && base != name && bf.Kind == command.Bool:
			case globalBase && base != name:
			default:
				return name, true
			}
		}
		if takes && !joined {
			i++
		}
	}
	return "", false
}

// badFlagValue returns the first flag in args whose value its kind does not
// take. It reads flags as unboundFlag does and assumes that check passed.
func badFlagValue(args []string, chain []command.Command) (string, bool) {
	bound := map[string]command.Flag{}
	for _, c := range slices.Concat([]command.Command{commands.Root.Spec.Command}, chain) {
		for _, f := range c.Flags {
			bound[f.Name] = f
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return "", false
		}
		if len(a) < 2 || a[0] != '-' {
			continue
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		f, own := bound[name]
		if !own {
			if takes, global := MagusFlagTakesValue(name); global && takes && !joined {
				i++
			}
			continue
		}
		takes := f.Kind != command.Bool && f.Kind != command.Custom
		if takes && !joined {
			if i+1 >= len(args) {
				return fmt.Sprintf("flag `--%s` needs a value", name), true
			}
			i++
			value = args[i]
		}
		if (takes || joined) && !validFlagValue(f, value) {
			return fmt.Sprintf("flag `--%s` does not take '%s'", name, value), true
		}
	}
	return "", false
}

// validFlagValue is false only when value does not parse as f's kind.
func validFlagValue(f command.Flag, value string) bool {
	var err error
	switch f.Kind {
	case command.Bool:
		_, err = strconv.ParseBool(value)
	case command.Int:
		_, err = strconv.Atoi(value)
	case command.Float:
		_, err = strconv.ParseFloat(value, 64)
	case command.Duration:
		_, err = command.ParseDuration(value, f.Unit)
	case command.Custom, command.OptionalBool, command.String, command.StringList, command.StringMap, command.Text:
	}
	return err == nil
}
