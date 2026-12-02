package guard

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/types"
	"mvdan.cc/sh/v3/syntax"
)

// lineWrites is what one shell line writes, as agent-authoring measures it.
type lineWrites struct {
	placed []string
	// unplaced are the destination words only running the line can place.
	unplaced     []string
	unreadPatch  bool
	unclassified bool
}

func measureLineWrites(command string, d Dialect, dir string, at location) lineWrites {
	home := userHome()
	start := cmp.Or(dir, at.dir, at.workspace)
	writes, unread := patchWrites(command, 0, d, start, home)
	m := lineWrites{unreadPatch: len(unread) != 0}
	for _, w := range slices.Concat(writes, placedWriteCandidates(command, d, start, home), destinationOperands(command, d, start, home)) {
		if strings.HasPrefix(w.word, "-") {
			continue
		}
		if target, placed := w.place(home); placed {
			m.placed = append(m.placed, target)
		} else {
			m.unplaced = append(m.unplaced, w.word)
		}
	}
	seen := map[string]bool{}
	m.placed = slices.DeleteFunc(m.placed, func(p string) bool {
		dup := seen[p]
		seen[p] = true
		return dup
	})
	classified := func(call hint.Invocation, dynamic bool) bool {
		return authoringInvocation(call, dynamic) || !dynamic && measuredWriter(call)
	}
	m.unclassified = !lineWithinInvocations(command, d, classified) && !writesOnlyOutside(command, d, start, at.workspace, home)
	return m
}

// measuredWriter reports a program that writes no file but the destinations
// commandDestinations names, which measureLineWrites has already placed. A shell builtin
// that only sets variables writes none.
func measuredWriter(call hint.Invocation) bool {
	switch call.Name {
	case "export", "unset", "set", "declare", "local", "readonly":
		return true
	case "tee", "touch", "truncate", "cp", "install", "ln", "dd":
		return len(commandDestinations(call.Name, call.Args)) != 0
	}
	return false
}

// agentAuthoringCommand is agent-authoring's refusal of a shell line: what the line itself
// writes, then what its Buzz programs start and write.
func agentAuthoringCommand(command string, d Dialect, dir string, at location) string {
	if reason := directAuthoringCommand(command, d, dir, at); reason != "" {
		return reason
	}
	return buzzAuthoringCommand(measureBuzz(command, d, dir, at), at)
}

// directAuthoringCommand is agent-authoring's refusal of the line an agent types, "" when
// it writes no workspace file the rule can see.
func directAuthoringCommand(command string, d Dialect, dir string, at location) string {
	m := measureLineWrites(command, d, dir, at)
	what := "this command"
	switch {
	case m.unreadPatch:
		return authoringDenial(types.AuthoringSpawnUnclassified, what+" applies a patch whose destinations do not parse", remedySplice, remedyTarget)
	case writesInWorkspace(m.placed, at):
		return authoringDenial(types.AuthoringWriteUnspliced, what+" writes "+firstInWorkspace(m.placed, at)+", a workspace file, outside splice", remedySplice, remedyTarget)
	case len(m.unplaced) != 0:
		return unplacedDenial(what, m.unplaced[0])
	case m.unclassified && runsGit(command, d):
		return authoringDenial(types.AuthoringSpawnUnclassified, what+" runs a program whose workspace writes the guard cannot classify", remedyPublish, remedySplice, remedyTarget)
	case m.unclassified:
		return authoringDenial(types.AuthoringSpawnUnclassified, what+" runs a program whose workspace writes the guard cannot classify", remedySplice, remedyTarget, remedyTemp)
	}
	return ""
}

// runsGit reports a line that starts git anywhere in it.
func runsGit(command string, d Dialect) bool {
	f, err := parseFile(command, d)
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok && len(call.Args) != 0 {
			for _, inv := range peelWrappers(literalWords(call.Args), d) {
				found = found || inv.Name == "git"
			}
		}
		return !found
	})
	return found
}

func writesInWorkspace(paths []string, at location) bool {
	return firstInWorkspace(paths, at) != ""
}

func firstInWorkspace(paths []string, at location) string {
	for _, p := range paths {
		if !outsideAnyWorkspace(p, at) {
			return p
		}
	}
	return ""
}

// buzzMeasures are what an agent's Buzz programs on one line start and write. A program
// is read when the line carries it inline or runs it from outside the workspace. A
// workspace's own scripts are reviewed in the diff.
type buzzMeasures struct {
	spawns []types.CommandSpawn
	writes []types.CommandWrite
}

func measureBuzz(command string, d Dialect, dir string, at location) buzzMeasures {
	var m buzzMeasures
	start := cmp.Or(dir, at.dir, at.workspace)
	for _, program := range agentBuzzPrograms(command, d, start, at) {
		for _, match := range spawnCallRe.FindAllStringSubmatchIndex(program, -1) {
			s := types.CommandSpawn{Call: program[match[2]:match[3]]}
			line, ok := spawnCallLine(program, match)
			if !ok {
				s.Computed = true
				m.spawns = append(m.spawns, s)
				continue
			}
			w := measureLineWrites(line, DialectBash, start, at)
			s.Line, s.Writes, s.Unplaced, s.Unclassified = line, w.placed, w.unplaced, w.unreadPatch || w.unclassified
			m.spawns = append(m.spawns, s)
		}
		m.writes = append(m.writes, buzzFsWrites(program, start)...)
	}
	return m
}

// agentBuzzPrograms are the line's inline Buzz programs, then the scratch scripts it runs
// with `magus buzz`: the ones outside the workspace.
func agentBuzzPrograms(command string, d Dialect, start string, at location) []string {
	programs := inlineBuzzPrograms(command, d)
	for _, run := range scriptRuns(command, d) {
		file := run.path
		if !filepath.IsAbs(file) {
			if start == "" {
				continue
			}
			file = filepath.Join(start, file)
		}
		if _, inside := workspaceRelative(at.workspace, file); inside {
			continue
		}
		body, ok := readScript(file)
		if !ok {
			continue
		}
		if lang := cmp.Or(run.lang, detectScriptLang(file, body)); lang == scriptBuzz {
			programs = append(programs, body)
		}
	}
	return programs
}

// buzzFsWriterRe finds the fs members that create, change or remove a path. The groups
// say which arguments are destinations: the second for a copy or link, both for a rename,
// otherwise the first.
var buzzFsWriterRe = regexp.MustCompile(`\b(fs\\(?:(writeFileAtomic|writeFile|writeLines|appendFile|mkdirAll|removeAll|remove|chmod|trimOldest)|(copyFile|copyDir|symlink)|(rename)))\s*\(`)

// buzzFsWrites are the destinations a Buzz program's fs writers name. A literal relative
// path is placed under start; any other destination is marked computed.
func buzzFsWrites(program, start string) []types.CommandWrite {
	var writes []types.CommandWrite
	for _, m := range buzzFsWriterRe.FindAllStringSubmatchIndex(program, -1) {
		call := program[m[2]:m[3]]
		args, ok := callArguments(program, m[1]-1)
		if !ok {
			writes = append(writes, types.CommandWrite{Call: call, Computed: true})
			continue
		}
		parts := splitArguments(args)
		var at []int
		switch {
		case m[4] >= 0:
			at = []int{0}
		case m[6] >= 0:
			at = []int{1}
		default:
			at = []int{0, 1}
		}
		for _, i := range at {
			w := types.CommandWrite{Call: call}
			if i < len(parts) {
				dest := parts[i]
				if label := buzzLabelRe.FindString(dest); label != "" {
					dest = dest[len(label):]
				}
				if p, ok := buzzString(dest); ok && p != "" && (filepath.IsAbs(p) || start != "") {
					if !filepath.IsAbs(p) {
						p = filepath.Join(start, p)
					}
					w.Path = filepath.Clean(p)
				}
			}
			w.Computed = w.Path == ""
			writes = append(writes, w)
		}
	}
	return writes
}

// buzzAuthoringCommand is agent-authoring's refusal of what the line's Buzz programs
// start and write, read from the measures alone; "" when none reaches a workspace file.
func buzzAuthoringCommand(m buzzMeasures, at location) string {
	for _, w := range m.writes {
		switch {
		case w.Computed:
			return authoringDenial(types.AuthoringPathComputed, fmt.Sprintf("`%s` in this Buzz program writes to a path computed at run time, which the guard cannot place", w.Call), remedyLiteral, remedySplice, remedyTarget, remedyTemp)
		case !outsideAnyWorkspace(w.Path, at):
			return authoringDenial(types.AuthoringWriteUnspliced, fmt.Sprintf("`%s` in this Buzz program writes %s, a workspace file, outside splice", w.Call, w.Path), remedySplice, remedyTarget, remedyTemp)
		}
	}
	for _, s := range m.spawns {
		started := fmt.Sprintf("`%s` in this Buzz program starts `%s`, which", s.Call, s.Line)
		switch {
		case s.Computed:
			return authoringDenial(types.AuthoringArgvComputed, fmt.Sprintf("`%s` in this Buzz program starts a command whose argv is computed at run time, which the guard cannot read", s.Call), remedyLiteralArgv, remedySplice, remedyTarget, remedyTemp)
		case writesInWorkspace(s.Writes, at):
			return authoringDenial(types.AuthoringWriteUnspliced, started+" writes "+firstInWorkspace(s.Writes, at)+", a workspace file, outside splice", remedySplice, remedyTarget, remedyTemp)
		case len(s.Unplaced) != 0:
			return unplacedDenial(fmt.Sprintf("`%s` in this Buzz program starts `%s`, which", s.Call, s.Line), s.Unplaced[0])
		case s.Unclassified:
			return authoringDenial(types.AuthoringSpawnUnclassified, started+" runs a program whose workspace writes the guard cannot classify", remedySplice, remedyTarget, remedyTemp)
		}
	}
	return ""
}

// shellVarRe finds the first shell variable in a word.
var shellVarRe = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// unplacedDenial refuses a destination only the shell can place. A variable the guard's
// own environment holds is expanded in the remedy, so the literal is ready to paste.
func unplacedDenial(what, word string) string {
	word = shownWord(word)
	m := shellVarRe.FindStringSubmatch(word)
	if m == nil {
		return authoringDenial(types.AuthoringSpawnUnclassified, what+" writes "+word+", which only running the line places", remedyLiteral, remedySplice, remedyTarget, remedyTemp)
	}
	literal := "write the full path as a literal"
	set := true
	expanded := os.Expand(word, func(name string) string {
		v := os.Getenv(name)
		set = set && v != ""
		return v
	})
	if set {
		literal += ", such as " + filepath.Clean(expanded)
	}
	return authoringDenial(types.AuthoringPathUnexpanded, fmt.Sprintf("%s writes %s, and $%s is expanded only by the shell, so the guard cannot place it", what, word, m[1]), literal, remedySplice, remedyTarget)
}

// shownWord is an unplaced word as the agent typed it: placeableWord's unresolved marker
// dropped, and one pair of enclosing quotes with it.
func shownWord(word string) string {
	word = strings.TrimPrefix(word, unresolved)
	if len(word) >= 2 && (word[0] == '"' || word[0] == '\'') && word[len(word)-1] == word[0] {
		word = word[1 : len(word)-1]
	}
	return word
}

const (
	remedyLiteral     = "write the path as a literal, so the guard can place it"
	remedyLiteralArgv = "spell the command and each argument as literals, so the guard can read it"
	remedySplice      = "for a workspace edit, use splice: the MCP `splice` tool, or `splice\\create` or `splice\\replace` then `splice\\plan` and `splice\\apply`"
	remedyTarget      = "for generated output, run the target that declares it: `magus run <target> <project>`"
)

// remedyTemp names the temp directory as a literal, since a variable is what the guard
// cannot place.
var remedyTemp = "for a write outside the workspace, use a literal temp path, such as " + filepath.Join(os.TempDir(), "<name>")

// remedyPublish lands commits on another branch. Switch, worktree and cherry-pick move a
// checkout, and the guard cannot place a clone.
const remedyPublish = "to put commits on another branch without moving this checkout, build them in the object store, one call each: " +
	"`git replay --ref-action=print --onto <base> <first>^..<last>` (or `git merge-tree --write-tree` then `git commit-tree`), " +
	"then `git push origin <new sha>:refs/heads/<branch>`; `git format-patch --stdout <range>` prints them as a patch"

// authoringDenial is one agent-authoring refusal: the code, what was refused, and the
// remedies in the order to try them.
func authoringDenial(code types.DiagnosticCode, what string, remedies ...string) string {
	var b strings.Builder
	b.WriteString(what)
	// One line: a host shows a denial's first line, and the remedies are the point.
	b.WriteString(". Instead:")
	for i, r := range remedies {
		sep := ";"
		if i == len(remedies)-1 {
			sep = "."
		}
		fmt.Fprintf(&b, " %d. %s%s", i+1, r, sep)
	}
	return types.FormatDiagnostic(code, b.String())
}
