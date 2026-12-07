package guard

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/hint"
)

// pythonNameRe matches python, python3 and a versioned python3.x.
var pythonNameRe = regexp.MustCompile(`^python(?:3(?:\.\d+)?)?$`)

// interpreterScriptRe is interpreterScripting's answer for a line the shell parser rejects:
// an interpreter at a command position given an inline program, stdin, or a .py file.
var interpreterScriptRe = regexp.MustCompile(`(?m)(?:^|[;&|(]|\$\()\s*(?:\S+=\S*\s+)*(?:\S*/)?` +
	`(?:(python(?:3(?:\.\d+)?)?|node|perl|ruby)(?:\s+-[A-Za-z]*[ceEi]\b|\s+--(?:eval|print)\b|\s+-(?:\s|$)|\s*<<|\s*$)` +
	`|(python)(?:3(?:\.\d+)?)?\s+(?:-\S+\s+)*\S+\.py\b)`)

// interpreterScripting names the interpreter the first command on the line scripts in, as
// interpreterScripts reads one.
func interpreterScripting(cmds []hint.Invocation, parsed bool, command string) (string, bool) {
	if !parsed {
		m := interpreterScriptRe.FindStringSubmatch(command)
		if m == nil {
			return "", false
		}
		return m[1] + m[2], true
	}
	for _, c := range cmds {
		if name, ok := interpreterScripts(c); ok {
			return name, true
		}
	}
	return "", false
}

// interpreterScripts reports c running a program in python, node, perl or ruby that it
// carries itself or reads from stdin, or a python file. A program file in node, perl or
// ruby passes here; its content is judged where the line's scripts are read.
func interpreterScripts(c hint.Invocation) (string, bool) {
	name := path.Base(c.Name)
	switch {
	case strings.HasSuffix(name, ".py"):
		return name, true
	case pythonNameRe.MatchString(name):
		return name, pythonScripts(c.Args)
	case name == "node":
		return name, nodeScripts(c.Args)
	case name == "perl":
		return name, perlScripts(c.Args)
	case name == "ruby":
		return name, rubyScripts(c.Args)
	}
	return "", false
}

// pythonScripts reports -c, a `-` operand, no program at all, or a .py program. -m runs a
// module and -V/--help print, so each ends the walk allowed.
func pythonScripts(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
			return true
		case a == "--":
			return i+1 >= len(args) || strings.HasSuffix(args[i+1], ".py")
		case a == "--version" || a == "--help":
			return false
		case a == "--check-hash-based-pycs":
			i++
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-"):
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'c':
					return true
				case 'm', 'V', 'h':
					return false
				case 'W', 'X':
					// The rest of the cluster is the option's value, else the next word is.
					if j == len(a)-1 {
						i++
					}
					j = len(a)
				}
			}
		default:
			return strings.HasSuffix(a, ".py")
		}
	}
	return true
}

// nodeValueFlags are node options whose value is the next word.
var nodeValueFlags = map[string]bool{
	"-r": true, "--require": true, "--import": true, "--loader": true, "--experimental-loader": true,
	"-C": true, "--conditions": true, "--input-type": true, "--env-file": true,
}

// nodeScripts reports -e, -p, --eval, --print, a `-` operand, or no program. --test and
// --run name files and package scripts, so they pass with a file.
func nodeScripts(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, _, valued := strings.Cut(a, "=")
		switch {
		case a == "-":
			return true
		case a == "--":
			return i+1 >= len(args)
		case name == "-e" || name == "-p" || name == "--eval" || name == "--print" || a == "-pe" || a == "-ep":
			return true
		case a == "-v" || a == "--version" || a == "-h" || a == "--help" || a == "--test" || a == "--run":
			return false
		case nodeValueFlags[name] && !valued:
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return false
		}
	}
	return true
}

// perlScripts reports a flag cluster carrying e, E or i, a `-` operand, or no program. A
// cluster stops at an option whose value is the rest of it, so `-Iinclude` is no -i.
func perlScripts(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
			return true
		case a == "--":
			return i+1 >= len(args)
		case a == "-v" || a == "-V" || a == "-h" || a == "--version" || a == "--help":
			return false
		case strings.HasPrefix(a, "-"):
			if clusterCarries(a[1:], "eEi", "IMmxdDCV") {
				return true
			}
		default:
			return false
		}
	}
	return true
}

// rubyScripts reports -e or -i in any cluster, a `-` operand, or no program.
func rubyScripts(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
			return true
		case a == "--":
			return i+1 >= len(args)
		case a == "-v" || a == "-h" || a == "--version" || a == "--help":
			return false
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-"):
			if clusterCarries(a[1:], "ei", "IrCExFKWT0") {
				return true
			}
			// A valued option alone in its cluster takes the next word.
			if len(a) == 2 && strings.ContainsRune("IrCEx", rune(a[1])) {
				i++
			}
		default:
			return false
		}
	}
	return true
}

// clusterCarries reports a flag in cluster (its letters, the dash dropped) that is one of
// flags, reading up to the first option in valued, whose value is the rest of the cluster.
func clusterCarries(cluster, flags, valued string) bool {
	for _, c := range cluster {
		if strings.ContainsRune(flags, c) {
			return true
		}
		if strings.ContainsRune(valued, c) {
			return false
		}
	}
	return false
}

// interpreterScriptVerdict is interpreter-script's refusal; interp is the interpreter the
// line named, "" for a script judged from its file.
func interpreterScriptVerdict(interp string) ShellVerdict {
	what := "this script"
	if interp != "" {
		what = interp
	}
	return ShellVerdict{
		Deny: fmt.Sprintf("script in Buzz, not %s: `%s`; load the magus-buzz-lang skill for its syntax.", what, hint.Buzz.With("-e", "'<buzz>'")),
		Why:  fmt.Sprintf("The guard reads what a Buzz program does; a python, node, perl or ruby program arrives as one string it cannot follow.\nA script worth keeping runs as `%s`. `--version`, `python -m`, `node file.js`, `perl file.pl`, bash and sh are untouched.", hint.Buzz.With("<file>")),
		Rule: denyRule{Name: denyRuleInterpreterScript},
	}
}

// buzzSpawnVerdict is the first deny a command a `magus buzz -e` body or stdin heredoc on
// the line starts earns. It reads a hooked call, never limits Buzz: proc runs anything, and
// a script run outside the harness is not judged at all.
func buzzSpawnVerdict(ctx context.Context, deps Dependencies, held *heldAdvice, command string, d Dialect) (ShellVerdict, bool) {
	for _, program := range inlineBuzzPrograms(command, d) {
		if v, ok := buzzProgramSpawnVerdict(ctx, deps, held, program); ok {
			return v, true
		}
		if v, ok := computedSpawnVerdict(deps, program); ok {
			return v, true
		}
	}
	return ShellVerdict{}, false
}

// inlineBuzzPrograms are the programs the line's `magus buzz` calls carry. --check runs
// nothing, so its program starts nothing either.
func inlineBuzzPrograms(command string, d Dialect) []string {
	f, err := parseFile(command, d)
	if err != nil {
		return nil
	}
	var out []string
	syntax.Walk(f, func(n syntax.Node) bool {
		st, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		call, ok := st.Cmd.(*syntax.CallExpr)
		if !ok {
			return true
		}
		for _, c := range peelWrappers(literalWords(call.Args), d) {
			if path.Base(c.Name) != "magus" || slices.Contains(c.Args, "--check") {
				continue
			}
			if program, ok := inlineBuzz(c.Args, heredocText(st)); ok {
				out = append(out, program)
			}
		}
		return true
	})
	return out
}

// buzzProgramSpawnVerdict judges each command program's spawning calls start by the line
// rules a typed line meets, and returns the first deny. A demoted deny is left in held.
// The rest of the typed judgment is buzz-spawn's.
func buzzProgramSpawnVerdict(ctx context.Context, deps Dependencies, held *heldAdvice, program string) (ShellVerdict, bool) {
	for _, line := range buzzSpawns(program) {
		v := evaluateLine(ctx, deps, held, line, DialectBash)
		if v.Deny == "" {
			continue
		}
		return judged(v, line, "\nJudged as the command the Buzz program starts: a command a script spawns gets the verdict it would get typed."), true
	}
	return ShellVerdict{}, false
}

// buzzSpawns are the shell lines a Buzz program's spawning calls start, spelled from
// literals. A call whose command or argument list is computed at run time proves nothing
// and is skipped; computesSpawn reports it.
func buzzSpawns(program string) []string {
	var out []string
	for _, s := range readBuzzProgram(program).spawns {
		if !s.computed {
			out = append(out, s.line)
		}
	}
	return out
}

func computesSpawn(program string) bool {
	return slices.ContainsFunc(readBuzzProgram(program).spawns, func(s programSpawn) bool { return s.computed })
}

func computedSpawnVerdict(deps Dependencies, program string) (ShellVerdict, bool) {
	if !deps.worker || !computesSpawn(program) {
		return ShellVerdict{}, false
	}
	return ShellVerdict{
		Deny: "magus workspace: this Buzz program starts a command from a computed argv; spell each proc\\exec, proc\\shell, magus\\cmd, vcs\\cmd and os\\execute from literals.",
		Why:  "A leased worker's guard reads the commands a scratch or inline Buzz program starts. A command computed at run time, such as one per file of a loop, reaches no rule. Repository scripts are reviewed in the diff and stay unjudged.",
		Rule: denyRule{Name: denyRuleInterpreterScript},
	}, true
}

// quoteArgv spells argv as the shell line that runs it.
func quoteArgv(argv []string) (string, bool) {
	words := make([]string, len(argv))
	for i, w := range argv {
		q, err := syntax.Quote(w, syntax.LangBash)
		if err != nil {
			return "", false
		}
		words[i] = q
	}
	return strings.Join(words, " "), true
}
