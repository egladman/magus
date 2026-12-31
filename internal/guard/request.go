package guard

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/hint"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

// lineWrites is what one shell line writes, as agent-authoring measures it.
type lineWrites struct {
	placed []string
	// unplaced are the destination words only running the line can place.
	unplaced     []string
	unreadPatch  bool
	unclassified bool
	// parseErr is why the line does not parse, nil when it does.
	parseErr error
	// unexpanded is the magus argument a shell variable supplies, when that alone
	// leaves the line unclassified.
	unexpanded unexpandedArg
	// strayPull is the first place a `magus spell pull` writes that spellPullPlace
	// refuses, "" when every pull on the line lands in one it admits.
	strayPull string
}

func measureLineWrites(command string, d Dialect, at location, dir string) lineWrites {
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
	for _, p := range spellPulls(command, d, start, home) {
		if p.word == "" {
			m.strayPull = cmp.Or(m.strayPull, "the user cache, since it names no <dir>")
			continue
		}
		switch target, placed := p.place(home); {
		case !placed:
			m.unplaced = append(m.unplaced, p.word)
		case !spellPullPlace(target, at):
			m.strayPull = cmp.Or(m.strayPull, target)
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
	_, m.parseErr = parseFile(command, d)
	m.unclassified = !lineWithinInvocations(command, d, classified) && !writesOnlyOutside(command, d, start, at.workspace, home)
	if m.unclassified {
		m.unexpanded = unexpandedMagusArg(command, d, classified)
	}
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
func agentAuthoringCommand(command string, d Dialect, at location, dir string) string {
	if _, declared := declaredFallback(at.workspace, command, cmp.Or(dir, at.dir, at.workspace)); declared {
		return ""
	}
	if reason := directAuthoringCommand(command, d, at, dir); reason != "" {
		return reason
	}
	return buzzAuthoringCommand(measureBuzz(command, d, at, dir), at)
}

// directAuthoringCommand is agent-authoring's refusal of the line an agent types, "" when
// it writes no workspace file the rule can see.
func directAuthoringCommand(command string, d Dialect, at location, dir string) string {
	m := measureLineWrites(command, d, at, dir)
	what := "this command"
	switch {
	case m.unreadPatch:
		return authoringDenial(types.AuthoringSpawnUnclassified, what+" applies a patch whose destinations do not parse", remedySplice, remedyTarget)
	case writesInWorkspace(m.placed, at):
		return authoringDenial(types.AuthoringWriteUnspliced, fmt.Sprintf("%s writes %s, a workspace file, outside splice", what, firstInWorkspace(m.placed, at)), remedySplice, remedyTarget)
	case len(m.unplaced) != 0:
		return unplacedDenial(what, m.unplaced[0])
	case m.unexpanded.word != "":
		return unexpandedDenial(m.unexpanded)
	case m.strayPull != "":
		return strayPullDenial(what, m.strayPull, at.held)
	case m.unclassified && m.parseErr != nil:
		return authoringDenial(types.AuthoringSpawnUnclassified, fmt.Sprintf("%s does not parse as bash (%s), so the guard cannot read what it runs: fix the quoting", what, m.parseErr), remedySplice, remedyTarget, remedyTemp)
	case m.unclassified && runsGit(command, d):
		return authoringDenial(types.AuthoringSpawnUnclassified, what+" runs a program whose workspace writes the guard cannot classify", remedyPublish, remedySplice, remedyTarget)
	case m.unclassified:
		return authoringDenial(types.AuthoringSpawnUnclassified, what+" runs a program whose workspace writes the guard cannot classify", remedySplice, remedyTarget, remedyTemp)
	}
	return ""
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

func measureBuzz(command string, d Dialect, at location, dir string) buzzMeasures {
	var m buzzMeasures
	start := cmp.Or(dir, at.dir, at.workspace)
	for _, program := range agentBuzzPrograms(command, d, start, at) {
		read := readBuzzProgram(program)
		for _, spawn := range read.spawns {
			s := types.CommandSpawn{Call: spawn.call, Computed: spawn.computed}
			if !spawn.computed {
				w := measureLineWrites(spawn.line, DialectBash, at, start)
				s.Line, s.Writes, s.Unplaced, s.Unclassified = spawn.line, w.placed, w.unplaced, w.unreadPatch || w.unclassified || w.strayPull != ""
			}
			m.spawns = append(m.spawns, s)
		}
		m.writes = append(m.writes, placeBuzzWrites(read.writes, start)...)
	}
	return m
}

// agentBuzzPrograms are the line's inline Buzz programs, then the scripts it runs with
// `magus buzz` that no commit reviewed. That is one outside the workspace's repository,
// or one untracked or changed in its own checkout.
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
		if inWorkspaceRepository(at.workspace, file) && at.reviewed != nil && at.reviewed(file) {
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

// inWorkspaceRepository reports whether file lies in workspace or in another checkout of
// its repository, such as a job's linked worktree. The hook's location stays the session's
// checkout while the line runs the job's script. Another repository reviewed nothing here.
func inWorkspaceRepository(workspace, file string) bool {
	if _, inside := workspaceRelative(workspace, file); inside {
		return true
	}
	if workspace == "" {
		return false
	}
	_, here, ok := gitCheckout(workspace)
	if !ok {
		return false
	}
	_, there, ok := gitCheckout(filepath.Dir(file))
	return ok && there == here
}

// placeBuzzWrites places each literal destination: an absolute one as it is, a relative
// one under start. Any other destination is marked computed.
func placeBuzzWrites(writes []programWrite, start string) []types.CommandWrite {
	out := make([]types.CommandWrite, 0, len(writes))
	for _, pw := range writes {
		w := types.CommandWrite{Call: pw.call}
		if p := pw.dest; !pw.computed && (filepath.IsAbs(p) || start != "") {
			if !filepath.IsAbs(p) {
				p = filepath.Join(start, p)
			}
			w.Path = filepath.Clean(p)
		}
		w.Computed = w.Path == ""
		out = append(out, w)
	}
	return out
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
			return authoringDenial(types.AuthoringWriteUnspliced, fmt.Sprintf("%s writes %s, a workspace file, outside splice", started, firstInWorkspace(s.Writes, at)), remedySplice, remedyTarget, remedyTemp)
		case len(s.Unplaced) != 0:
			return unplacedDenial(fmt.Sprintf("`%s` in this Buzz program starts `%s`, which", s.Call, s.Line), s.Unplaced[0])
		case s.Unclassified:
			return authoringDenial(types.AuthoringSpawnUnclassified, started+" runs a program whose workspace writes the guard cannot classify", remedySplice, remedyTarget, remedyTemp)
		}
	}
	return ""
}

// heldPaths is the acting lease's row and the checkouts its writes land in.
type heldPaths struct {
	row       jobtypes.Job
	checkouts []string
}

// authoringLocation is at holding lease's live row and checkouts, at unchanged when
// lease holds none. A worker bound by its spawn writes in its fork's worktree. Its row
// names the session's checkout, so both count.
func authoringLocation(ctx context.Context, at location, lease string) location {
	me, ok := leaseRow(ctx, at, lease)
	if !ok || !me.State.Live() {
		return at
	}
	checkouts := []string{leaseCheckout(ctx, at, lease)}
	if tree := leaseWorktree(ctx, at, lease); tree != "" {
		checkouts = append(checkouts, tree)
	}
	at.held = heldPaths{row: me, checkouts: checkouts}
	return at
}

// spellPulls are the line's `magus spell pull` calls, each as the directory it writes.
// A word of "" names none: a registry pull then writes the user cache.
func spellPulls(command string, d Dialect, start, home string) []placedWord {
	var out []placedWord
	dirTable := newScriptDirs(start, home)
	eachScript(command, d, func(sf *scriptFile) bool {
		dirs := dirTable.of(sf)
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			stmt, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			for _, c := range shellCommands(sf.text, stmt, d, placeableWord) {
				if dir, pulls := spellPullDir(c); pulls {
					out = append(out, placedWord{dir, dirs[stmt]})
				}
			}
			return true
		})
		return true
	})
	return out
}

// spellPullDir is the <dir> of `magus spell pull <reference> [<dir>]`, false for any
// other call.
func spellPullDir(call hint.Invocation) (string, bool) {
	if !isMagusInvocation(call) || magusHelpRequest(call.Args) {
		return "", false
	}
	words := magusSubcommandWords(call.Args)
	if len(words) < 2 || words[0] != "spell" || words[1] != "pull" {
		return "", false
	}
	if len(words) < 4 {
		return "", true
	}
	return words[3], true
}

// spellPullPlace reports whether a spell pull may write dir. Outside the workspaces it
// must be under a temp root; /tmp holds some hosts' agent scratchpads. Inside, the
// lease's write paths must hold its tree and no deny path touch it.
func spellPullPlace(dir string, at location) bool {
	if outsideAnyWorkspace(dir, at) {
		return slices.ContainsFunc([]string{os.TempDir(), "/tmp"}, func(root string) bool { return within(dir, root) })
	}
	me := at.held.row
	return slices.ContainsFunc(at.held.checkouts, func(checkout string) bool {
		rel, inside := workspaceRelative(checkout, dir)
		if !inside || rel == "." {
			return false
		}
		tree := rel + "/**"
		return leaseCoversGlob(me.Paths.Write, tree) && !writePathsTouch(me.Paths.Deny, tree)
	})
}

// strayPullDenial refuses a spell pull into dest, naming the places it may write.
func strayPullDenial(what, dest string, held heldPaths) string {
	var places []string
	if len(held.row.Paths.Write) != 0 {
		places = append(places, fmt.Sprintf("pull into a directory inside lease %s's write paths (%s)", held.row.ID, writePathsShown(held.row)))
	}
	places = append(places, "pull into a literal temp path, such as "+filepath.Join(os.TempDir(), "<name>"))
	return authoringDenial(types.AuthoringWriteUnspliced,
		fmt.Sprintf("%s pulls a spell into %s, which is neither inside the caller's write paths nor a temp directory", what, dest), places...)
}

// shellVarRe finds the first shell variable in a word.
var shellVarRe = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// unplacedDenial refuses a destination only the shell can place. A variable the guard's
// own environment holds is expanded in the remedy, so the literal is ready to paste.
func unplacedDenial(what, word string) string {
	word = shownWord(word)
	m := shellVarRe.FindStringSubmatch(word)
	if m == nil {
		return authoringDenial(types.AuthoringSpawnUnclassified, fmt.Sprintf("%s writes %s, which only running the line places", what, word), remedyLiteral, remedySplice, remedyTarget, remedyTemp)
	}
	return authoringDenial(types.AuthoringPathUnexpanded, fmt.Sprintf("%s writes %s, and $%s is expanded only by the shell, so the guard cannot place it", what, word, m[1]), literalRemedy(word), remedySplice, remedyTarget)
}

// literalRemedy tells the agent to write word in full, spelling the path out when the
// guard's own environment holds every variable in it.
func literalRemedy(word string) string {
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
	return literal
}

// unexpandedArg is a word of a magus call that names a shell variable, and the magus
// verb it is passed to.
type unexpandedArg struct {
	word, verb string
}

// unexpandedMagusArg finds the word that leaves a line unclassified when every other call
// is classified and each dynamic magus call would pass with literal arguments.
func unexpandedMagusArg(command string, d Dialect, classified func(hint.Invocation, bool) bool) unexpandedArg {
	if !lineWithinInvocations(command, d, func(call hint.Invocation, dynamic bool) bool {
		return classified(call, dynamic) || dynamic && call.Name == "magus" && authoringInvocation(call, false)
	}) {
		return unexpandedArg{}
	}
	f, err := parseFile(command, d)
	if err != nil {
		return unexpandedArg{}
	}
	var found unexpandedArg
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || found.word != "" || len(call.Args) == 0 || !dynamicArgs(call) {
			return found.word == ""
		}
		for _, inv := range peelWrappers(literalWords(call.Args), d) {
			if inv.Name != "magus" || classified(inv, true) {
				continue
			}
			for _, w := range call.Args[1:] {
				text := shownWord(command[w.Pos().Offset():w.End().Offset()])
				if !flagFreeParts(w.Parts) && shellVarRe.MatchString(text) {
					found = unexpandedArg{word: text}
					if words := magusSubcommandWords(inv.Args); len(words) != 0 {
						found.verb = words[0]
					}
					return false
				}
			}
		}
		return true
	})
	return found
}

// unexpandedDenial refuses a magus argument only the shell can expand. It names the
// variable so an agent already using splice is not sent to splice.
func unexpandedDenial(a unexpandedArg) string {
	name := shellVarRe.FindStringSubmatch(a.word)[1]
	call := strings.TrimSpace("magus " + a.verb)
	return authoringDenial(types.AuthoringPathUnexpanded, fmt.Sprintf("this command passes %s to `%s`, and $%s is expanded only by the shell, so the guard cannot read it", a.word, call, name), literalRemedy(a.word))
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
	remedySplice      = "for a workspace edit, use splice: " + spliceRoute
	remedyTarget      = "for generated output, run the target that declares it: `magus run <target> <project>`"
)

// spliceRoute is how to reach splice, the MCP server being down or not. The script sits
// outside the workspace because writing one inside it is itself unspliced.
const spliceRoute = "the MCP `splice` tool, or a Buzz script written outside the workspace and run with `./magus buzz <script>` that calls `splice\\create` or `splice\\replace`, then `splice\\plan` and `splice\\apply`, and throws its `.error`"

// remedyTemp names the temp directory as a literal, since a variable is what the guard
// cannot place.
var remedyTemp = "for a write outside the workspace, use a literal temp path, such as " + filepath.Join(os.TempDir(), "<name>")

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
