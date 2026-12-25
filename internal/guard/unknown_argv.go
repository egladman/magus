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

var verbosityFlag = regexp.MustCompile(`^v+$`)

// argvOutcome is what the command tree says of one magus command line.
type argvOutcome string

const (
	// argvUnjudged is a help call or a line with no command words.
	argvUnjudged argvOutcome = "unjudged"
	argvAccepted argvOutcome = "accepted"
	argvRefused  argvOutcome = "refused"
)

// argvVerdict is walkArgv's answer. refusal is set only when outcome is
// argvRefused.
type argvVerdict struct {
	outcome    argvOutcome
	resolution command.Resolution
	refusal    unknownArgv
}

// unknownArgv is a magus call the command tree does not accept.
type unknownArgv struct {
	typed   string
	nearest string
	// flag is set when the words resolved and a flag did not.
	flag bool
}

// cause says what the tree refused, for a reader who typed the call.
func (u unknownArgv) cause() string {
	switch {
	case u.flag:
		return fmt.Sprintf("no flag `%s` on `magus %s`", u.typed, u.nearest)
	case u.nearest != "":
		return fmt.Sprintf("no command `%s`; the nearest is `magus %s`", u.typed, u.nearest)
	}
	return fmt.Sprintf("no command `%s`", u.typed)
}

// unknownMagusArgv refuses a magus call the judging binary's command tree
// rejects. It never allows: a call the tree accepts keeps the rules about
// the shape around it.
func unknownMagusArgv(deps Dependencies, work []hint.Invocation) (ShellVerdict, bool) {
	for _, c := range work {
		if !isMagusInvocation(c) {
			continue
		}
		v := walkArgv(c.Args)
		if v.outcome != argvRefused {
			continue
		}
		bad := v.refusal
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
	v := walkArgv(args)
	switch v.outcome {
	case argvRefused:
		return v.refusal.cause(), false
	case argvUnjudged:
		return "", true
	case argvAccepted:
	}
	if cause, bad := badFlagValue(args, v.resolution.Chain); bad {
		return cause, false
	}
	return "", true
}

// walkArgv judges args against commands.Root. It reads no word past `--`:
// those belong to the tool a target runs.
func walkArgv(args []string) argvVerdict {
	words := magusSubcommandWords(args)
	if len(words) == 0 || words[0] == commands.Help.Name {
		return argvVerdict{outcome: argvUnjudged}
	}
	root := commands.Root.Spec.Command
	r := command.Resolve(root, words)
	if r.Unknown != "" {
		parent := root
		if len(r.Chain) > 0 {
			parent = r.Chain[len(r.Chain)-1]
		}
		typed := strings.Join(append(slices.Clone(r.Path), r.Unknown), " ")
		bad := unknownArgv{typed: typed, nearest: nearestCommand(r.Unknown, r.Path, parent.Visible().Children)}
		return argvVerdict{outcome: argvRefused, resolution: r, refusal: bad}
	}
	name, ok := unboundFlag(args, r.Chain)
	if !ok {
		return argvVerdict{outcome: argvAccepted, resolution: r}
	}
	bad := unknownArgv{typed: "--" + name, nearest: strings.Join(r.Path, " "), flag: true}
	return argvVerdict{outcome: argvRefused, resolution: r, refusal: bad}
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
