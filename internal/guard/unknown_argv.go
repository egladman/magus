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

// magusRoot is commands.Root, Closed: magus dispatches its first word to a
// command, never to an operand.
var magusRoot = func() command.Command {
	root := commands.Root.Spec.Command
	root.Closed = true
	return root
}()

var verbosityFlag = regexp.MustCompile(`^v+$`)

// unknownArgv is a magus call the command tree does not accept. The zero
// value, with typed empty, is a call it accepts.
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
		_, bad := walkArgv(c.Args)
		if bad.typed == "" {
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
	r, bad := walkArgv(args)
	switch {
	case bad.flag:
		return fmt.Sprintf("no flag `%s` on `%s`", bad.typed, strings.Join(append([]string{"magus"}, r.Path...), " ")), false
	case bad.nearest != "":
		return fmt.Sprintf("no command `%s`; the nearest is `magus %s`", bad.typed, bad.nearest), false
	case bad.typed != "":
		return fmt.Sprintf("no command `%s`", bad.typed), false
	}
	if len(r.Chain) == 0 {
		return "", true
	}
	if cause, bad := badFlagValue(args, r.Chain); bad {
		return cause, false
	}
	return "", true
}

// walkArgv resolves args against commands.Root and names what it refuses. It
// reads no word past `--`: those belong to the tool a target runs. A help call
// or an empty line resolves nothing.
func walkArgv(args []string) (command.Resolution, unknownArgv) {
	words := magusSubcommandWords(args)
	if len(words) == 0 || words[0] == commands.Help.Name {
		return command.Resolution{}, unknownArgv{}
	}
	r := command.Resolve(magusRoot, words)
	if r.Unknown != "" {
		parent := magusRoot
		if len(r.Chain) > 0 {
			parent = r.Chain[len(r.Chain)-1]
		}
		typed := strings.Join(append(slices.Clone(r.Path), r.Unknown), " ")
		return r, unknownArgv{typed: typed, nearest: nearestCommand(r.Unknown, r.Path, parent.Children)}
	}
	name, ok := unboundFlag(args, r.Chain)
	if !ok {
		return r, unknownArgv{}
	}
	return r, unknownArgv{typed: "--" + name, nearest: strings.Join(r.Path, " "), flag: true}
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
