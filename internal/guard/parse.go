package guard

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/hint"
)

// Resolving a shell line into the commands it would actually run. No policy lives
// here, which is the point of the seam: every wrong verdict this guard has produced
// was a tokenizing mistake rather than a rule mistake, so the tokenizing is worth
// reading, testing, and changing on its own. The rules that consume this are in
// internal/guard/shell.go and internal/guard/vcs.go.

// A pass-through wrapper runs ANOTHER command, with the environment or timeout
// adjusted first. It is never itself the finding: the guard peels it off and
// judges the payload, so an unapproved launcher cannot tunnel a raw tool past
// the guard.
//
// A launcher's declared task subcommand is deliberately absent: it runs a task,
// not a smuggled command, and peeling it would misattribute the task's contents.
var wrappers = map[string]bool{
	"env": true, "nohup": true, "command": true, "exec": true,
	"time": true, "timeout": true, "gtimeout": true, "nice": true, "stdbuf": true,
	"xargs": true, "setsid": true, "sudo": true, "doas": true,
	"mise": true, "rtx": true,
	"sh": true, "bash": true, "zsh": true, "ksh": true, "dash": true,
	"eval": true,
}

// ParseCommands resolves a shell line into every command it would run.
//
// A PARSER rather than a pattern because every wrong verdict this guard has
// produced was a tokenizing mistake, not a policy one: a regex cannot tell a
// pipe from a pipe inside quotes, an assignment prefix from an argument, or see
// into a shell's own -c argument. An AST answers all three structurally.
//
// The bool is false when the line does not parse, and the caller skips the
// raw-tool rules rather than guessing: less of a bypass than it looks, since
// shell that does not parse does not run either.
func ParseCommands(command string) ([]hint.Invocation, bool) {
	return ParseCommandsDialect(command, DialectBash)
}

// ParseCommandsDialect is ParseCommands with an explicit outer dialect.
func ParseCommandsDialect(command string, d Dialect) ([]hint.Invocation, bool) {
	f, err := parseFile(command, d)
	if err != nil {
		return nil, false
	}
	var out []hint.Invocation
	syntax.Walk(f, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok {
			// Assigns are deliberately not consulted: the parser has already
			// separated the VAR=value prefix from the command, which is the
			// entire reason for parsing.
			out = append(out, peelWrappers(literalWords(call.Args), d)...)
		}
		return true
	})
	for _, h := range handedScripts(f, d) {
		if h.read {
			inner, _ := ParseCommandsDialect(h.text, handedDialect(h, d))
			out = append(out, inner...)
		}
	}
	return out, true
}

// literalWords renders each word down to the text the shell would pass, as far
// as that is knowable without running anything. A word whose value comes from a
// parameter or a command substitution renders empty: its VALUE is unknown, but a
// command substitution's own commands are separate CallExpr nodes that Walk
// reaches independently, so nothing is lost by declining to guess here.
func literalWords(words []*syntax.Word) []string {
	out := make([]string, 0, len(words))
	for _, w := range words {
		out = append(out, literalWord(w.Parts))
	}
	return out
}

func literalWord(parts []syntax.WordPart) string {
	return quoteRemoved(parts, false)
}

// quoteRemoved is literalWord with quote removal applied the way the shell applies it:
// unquoted, a backslash escapes any character; inside double quotes, only $, `, ", \ and
// a newline.
func quoteRemoved(parts []syntax.WordPart, inDouble bool) string {
	var b strings.Builder
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(unescape(p.Value, inDouble))
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			b.WriteString(quoteRemoved(p.Parts, true))
		}
	}
	return b.String()
}

func unescape(lit string, inDouble bool) string {
	if !strings.Contains(lit, `\`) {
		return lit
	}
	var b strings.Builder
	for i := 0; i < len(lit); i++ {
		if lit[i] != '\\' || i+1 == len(lit) {
			b.WriteByte(lit[i])
			continue
		}
		next := lit[i+1]
		switch {
		case next == '\n':
			i++
		case !inDouble || strings.IndexByte("$`\"\\", next) >= 0:
			b.WriteByte(next)
			i++
		default:
			b.WriteByte('\\')
		}
	}
	return b.String()
}

// readsAsWritten reports a word the shell passes as written once quotes are removed. A
// backslash escape, `$'...'` with an escape, a brace or glob pattern, a parameter, a
// substitution or arithmetic makes the shell compute the word, which literalWord does not.
func readsAsWritten(parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if strings.Contains(p.Value, `\`) || expandsUnquoted(p.Value) {
				return false
			}
		case *syntax.SglQuoted:
			if p.Dollar && strings.Contains(p.Value, `\`) {
				return false
			}
		case *syntax.DblQuoted:
			if p.Dollar {
				return false
			}
			for _, inner := range p.Parts {
				if lit, ok := inner.(*syntax.Lit); !ok || strings.Contains(lit.Value, `\`) {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

// expandsUnquoted reports unquoted text the shell rewrites: a glob (`*`, `?`, a `[...]`
// class) or a brace expansion (`{a,b}`, `{1..3}`). A `[` with no `]` after it is the
// test command, and `{}` is find's placeholder.
func expandsUnquoted(text string) bool {
	if strings.ContainsAny(text, "*?") {
		return true
	}
	if i := strings.Index(text, "["); i >= 0 && strings.Contains(text[i:], "]") {
		return true
	}
	open := strings.Index(text, "{")
	if open < 0 {
		return false
	}
	body, _, closed := strings.Cut(text[open+1:], "}")
	return closed && (strings.Contains(body, ",") || strings.Contains(body, ".."))
}

// unreadMark tags a word readsAsWritten rejects, with its index in the call, so the word
// peelWrappers leaves in command position traces back to its source. It is plain text so
// that a `sh -c` script made of such a word carries it into the nested parse.
const unreadMark = "%unread%"

// unreadCommandWord returns, as written, the first word the shell would compute and then
// run as a command: a program name, or a VCS subcommand, whose value no rule can read.
// False when every such word is plain. An argument that is not one is no business of this
// check: `git commit -m "$msg"` names its command plainly.
func unreadCommandWord(command string, d Dialect) (string, bool) {
	found := ""
	eachScript(command, d, func(sf *scriptFile) bool {
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			call, ok := n.(*syntax.CallExpr)
			if found != "" || !ok {
				return found == ""
			}
			words := make([]string, len(call.Args))
			for i, w := range call.Args {
				words[i] = literalWord(w.Parts)
				if !readsAsWritten(w.Parts) {
					words[i] += fmt.Sprintf("%s%d%s", unreadMark, i, unreadMark)
				}
			}
			for _, inv := range peelWrappers(words, d) {
				if i, ok := markedWord(commandWords(inv)...); ok && i < len(call.Args) {
					found = sf.text[call.Args[i].Pos().Offset():call.Args[i].End().Offset()]
					return false
				}
			}
			return true
		})
		return found == ""
	})
	return found, found != ""
}

// commandWords are the words of inv that pick what runs: the program, and for a VCS the
// subcommand.
func commandWords(inv hint.Invocation) []string {
	switch inv.Name {
	case "git", "hg", "sl", "jj":
		sub, _ := vcsSubcommand(inv)
		return []string{inv.Name, sub}
	}
	return []string{inv.Name}
}

// markedWord is the call index unreadMark tags in the first of words carrying one.
func markedWord(words ...string) (int, bool) {
	for _, w := range words {
		_, rest, ok := strings.Cut(w, unreadMark)
		if !ok {
			continue
		}
		index, _, _ := strings.Cut(rest, unreadMark)
		if i, err := strconv.Atoi(index); err == nil {
			return i, true
		}
	}
	return 0, false
}

// peelWrappers reduces a wrapper invocation to the command it wraps, repeatedly,
// so a stack of them reduces to the program that will actually run. A -c payload
// is parsed as its own script, so it contributes the commands it contains rather
// than one opaque string.
func peelWrappers(words []string, d Dialect) []hint.Invocation {
	for len(words) > 0 {
		name := path.Base(words[0])
		switch {
		case name == "find":
			// find is not a wrapper (it still runs find) but -exec/-execdir
			// launches a command find never reparses through a shell, so the
			// payload has to be judged on its own. Keep find itself too.
			return append([]hint.Invocation{{Name: name, Args: words[1:]}}, findExecCommands(words[1:], d)...)

		case !wrappers[name]:
			return append([]hint.Invocation{{Name: name, Args: words[1:]}}, embeddedCommands(name, words[1:], d)...)

		case name == "env":
			// env -S / --split-string takes its argument AS the command line and,
			// unlike sh -c, never reparses it, so it is peeled like -c: the
			// remainder is parsed and the full ruleset runs over what it contains.
			if script, ok := envSplitString(words[1:]); ok {
				inner, _ := ParseCommandsDialect(script, d)
				return inner
			}
			rest := skipWrapperArgs(name, words[1:])
			if len(rest) == 0 {
				return []hint.Invocation{{Name: name, Args: words[1:]}}
			}
			words = rest

		case name == "mise" || name == "rtx":
			// A launcher may carry tool selectors before `--`; its short form is
			// accepted too. Both then pass the command after `--` through unchanged.
			if len(words) > 1 && (words[1] == "exec" || words[1] == "x") {
				if i := slices.Index(words, "--"); i >= 0 {
					words = words[i+1:]
					continue
				}
			}
			return []hint.Invocation{{Name: name, Args: words[1:]}}

		case shells[name]:
			script, ok := shellDashC(words[1:])
			if !ok {
				return []hint.Invocation{{Name: name, Args: words[1:]}}
			}
			inner, _ := ParseCommandsDialect(script, wrapperShellDialect(name, d))
			return inner

		case name == "eval":
			// eval concatenates its arguments and runs the result as a script.
			// Worth following for the same reason as `sh -c`: when the words are
			// literal it is an exact synonym for running them directly. When they
			// come from a variable, literalWord already rendered them empty and
			// the reparse finds nothing, which is the honest answer.
			inner, _ := ParseCommandsDialect(strings.Join(words[1:], " "), d)
			return inner

		default:
			// timeout, nice, stdbuf, xargs, nohup, command, exec, time:
			// step over the wrapper's own flags and operands to reach the
			// program it runs.
			rest := skipWrapperArgs(name, words[1:])
			if len(rest) == 0 {
				return []hint.Invocation{{Name: name, Args: words[1:]}}
			}
			words = rest
		}
	}
	return nil
}

// argvGuarded are the programs a rule judges by name and argv: the
// VCS backends and the in-place rewriters.
var argvGuarded = func() map[string]bool {
	out := map[string]bool{"git": true, "sed": true}
	for name := range vcsGlobals {
		out[name] = true
	}
	for name := range scriptedRewriteInterpreters {
		out[name] = true
	}
	return out
}()

// argvData never run their operands, like writeReaders. A guarded
// name among their arguments is text.
var argvData = map[string]bool{
	"echo": true, "printf": true, "man": true, "which": true, "type": true, "whatis": true,
	"apropos": true, "help": true, "test": true, "[": true, "true": true, "false": true, ":": true,
}

// embeddedCommands reads an unknown program's argv from its first
// guarded word on: `watch -n1 git stash` runs `git stash`. The
// wrappers allowlist fails open for every launcher it omits. This
// fails closed; `mkdir git` costs only a verdict on `git`.
func embeddedCommands(name string, args []string, d Dialect) []hint.Invocation {
	if argvData[name] || writeReaders[name] || argvGuarded[name] {
		return nil
	}
	for i, a := range args {
		if !strings.HasPrefix(a, "-") && argvGuarded[path.Base(a)] {
			return peelWrappers(args[i:], d)
		}
	}
	return nil
}

// shells are the wrappers whose -c argument is a script. Derived from wrappers
// so the two cannot disagree about what a shell is.
var shells = func() map[string]bool {
	out := map[string]bool{}
	for _, name := range []string{"sh", "bash", "zsh", "ksh", "dash"} {
		if !wrappers[name] {
			panic(fmt.Sprintf("shells: %s is not a wrapper", name))
		}
		out[name] = true
	}
	return out
}()

// writesToFile reports a redirect operator that sends a command's output at a file, so a
// rule about what a line WRITES reads all of them rather than the four everyone remembers.
// `>|`, `>&` and `<>` are writes too, and each is one character from a spelling that is
// caught. Pinned exhaustively by TestWritesToFileClassifiesEveryRedirectOperator.
func writesToFile(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.AppAll,
		syntax.RdrClob, syntax.AppClob, syntax.RdrAllClob, syntax.AppAllClob,
		syntax.RdrInOut, syntax.DplOut:
		return true
	}
	return false
}

// duplicatesDescriptor reports a `>&` aimed at a descriptor or `-`, as in `2>&1`: it
// points one stream at another, or closes it, and names no file. `>&file` still writes,
// since bash reads it as `&>file`.
func duplicatesDescriptor(r *syntax.Redirect) bool {
	if r.Op != syntax.DplOut {
		return false
	}
	target := redirectWord(r)
	if target == "-" {
		return true
	}
	_, err := strconv.Atoi(target)
	return err == nil
}

// shellPayload returns the script a line hands to another shell to parse: a `-c` argument,
// eval's joined words, or env's -S string, with any wrappers in front of it peeled.
//
// peelWrappers follows these to reach the COMMANDS inside. A rule that reads the parse
// tree itself, as the cache-dir rule does for a redirect, needs the text so it can parse
// the payload on its own; without it `sh -c 'echo x > .magus/lease'` shows a bare echo.
func shellPayload(words []string) (string, bool) {
	for len(words) > 0 {
		name := path.Base(words[0])
		switch {
		case shells[name]:
			return shellDashC(words[1:])
		case name == "eval":
			return strings.Join(words[1:], " "), true
		case name == "env":
			if script, ok := envSplitString(words[1:]); ok {
				return script, true
			}
			fallthrough
		case wrappers[name]:
			rest := skipWrapperArgs(name, words[1:])
			if len(rest) == 0 {
				return "", false
			}
			words = rest
		default:
			return "", false
		}
	}
	return "", false
}

// Which files a shell line would WRITE. Two rules ask it, the cache dir's and the lease's
// write paths, and a second extraction would drift from the first the moment either
// learned a spelling, so the walk lives here with the rest of the tokenizing and each rule
// brings only its own boundary.

// writeReaders are the commands that only READ what they are pointed at. Everything else
// is treated as a writer.
//
// A reader list rather than a writer list, which is the direction that fails safe: the
// eight-verb writer list this replaced let `dd of=`, `ln -sf`, `install`, `rmdir`,
// `chown`, `find -delete` and every inline interpreter through unseen. magus is a reader
// by construction: every magus run writes, and the guard grades the agent's tool calls
// rather than magus's own processes.
var writeReaders = map[string]bool{
	"cat": true, "bat": true, "head": true, "tail": true, "less": true, "more": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true,
	"jq": true, "wc": true, "ls": true, "stat": true, "file": true, "diff": true,
	"cut": true, "basename": true, "dirname": true, "realpath": true, "readlink": true,
	"du": true, "tree": true, "cd": true, "git": true,
	"sort": true, "awk": true, "find": true, "sed": true,
	"magus": true,
	// They print their operands; only a redirect writes a file.
	"echo": true, "printf": true,
}

// onlyReads reports a command that only reads what it was pointed at. Four of the readers
// carry one spelling that turns them into writers, and a list that ignored those would be
// the writer allowlist again with the sides swapped.
func onlyReads(name, script string, args []string) bool {
	if !writeReaders[name] {
		return false
	}
	switch name {
	case "sed":
		return !sedEditsInPlace(args)
	case "sort":
		return !hasFlag(args, 'o', "output-file")
	case "awk":
		// awk redirects in its own language, so the write is inside the program text
		// rather than on the shell line the parser walked. Asking scriptWrites rather
		// than re-deriving it: "does this program write" has one answer, and this
		// returning true is what stops commandWriteCandidates offering any target at
		// all, so a second answer here is a boundary check that never runs.
		return !scriptWrites(name, script, args)
	case "find":
		return !slices.ContainsFunc(args, func(a string) bool {
			return a == "-delete" || a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir"
		})
	case "git":
		return !gitRemovesOrMoves(args)
	}
	return true
}

// gitRemovesOrMoves reports a git line that deletes or renames files in the work tree.
func gitRemovesOrMoves(args []string) bool {
	sub := parseGit(args).sub
	return sub == "rm" || sub == "mv"
}

// vcsPathOperands are the paths a git, hg or sl remove or move is pointed at, and false for
// any other line. hg's -I and -X take the next word as a pattern.
func vcsPathOperands(name string, args []string) ([]string, bool) {
	switch name {
	case "git":
		if gitRemovesOrMoves(args) {
			return operands(parseGit(args).rest, ""), true
		}
	case "hg", "sl":
		switch v := parseVCS(name, args); v.sub {
		case "remove", "rm", "rename", "mv":
			return operands(v.rest, "IX"), true
		}
	}
	return nil, false
}

// writeScanDepth bounds how far a nested script is followed. A payload that parses to
// another payload shrinks on every hop, so the bound is for a line built not to.
const writeScanDepth = 4

// genericWriteVerbs are the write-shaped commands with no dedicated case in
// commandWriteCandidates, whose bare positional words are still worth offering as write
// candidates: each takes a path directly, unlike a command such as rsync whose flags (`
// --exclude PATTERN`) can consume the next word without writing it anywhere.
var genericWriteVerbs = map[string]bool{
	"rm": true, "rmdir": true, "mkdir": true, "touch": true, "truncate": true,
	"chmod": true, "chown": true, "tee": true, "dd": true, "ln": true, "mv": true,
	"find": true, "sort": true,
}

// placedWord is a word a line names, as placeableWord renders it, and the directory its statement
// runs in by the line's cds, "" when the line does not say.
type placedWord struct {
	word string
	dir  string
}

// place is where the shell opens w, false when the line does not determine it.
func (w placedWord) place(home string) (string, bool) { return placePath(w.word, w.dir, home) }

// nestedScript is a `sh -c` or `eval` payload and the directory it starts in.
type nestedScript struct {
	text string
	dir  string
}

// scriptFile is one parsed script: the line, or a payload another shell parses.
// from is the statement in parent that handed the payload over.
type scriptFile struct {
	file   *syntax.File
	text   string
	from   *syntax.Stmt
	parent *scriptFile
}

// eachScript calls fn with the line, then with every shellPayload and
// readable handedScript in it, depth first. fn returns false to stop.
// An unparsable payload is skipped.
func eachScript(command string, d Dialect, fn func(*scriptFile) bool) {
	f, err := parseFile(command, d)
	if err != nil {
		return
	}
	eachNestedScript(&scriptFile{file: f, text: command}, d, 0, fn)
}

func eachNestedScript(sf *scriptFile, d Dialect, depth int, fn func(*scriptFile) bool) bool {
	if !fn(sf) {
		return false
	}
	if depth >= writeScanDepth {
		return true
	}
	var payloads []*scriptFile
	syntax.Walk(sf.file, func(n syntax.Node) bool {
		stmt, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok {
			return true
		}
		if script, ok := shellPayload(literalWords(call.Args)); ok {
			if f, err := parseFile(script, d); err == nil {
				payloads = append(payloads, &scriptFile{file: f, text: script, from: stmt, parent: sf})
			}
		}
		return true
	})
	for _, h := range handedScripts(sf.file, d) {
		if !h.read {
			continue
		}
		if f, err := parseFile(h.text, handedDialect(h, d)); err == nil {
			payloads = append(payloads, &scriptFile{file: f, text: h.text, from: h.stmt, parent: sf})
		}
	}
	for _, p := range payloads {
		if !eachNestedScript(p, d, depth+1, fn) {
			return false
		}
	}
	return true
}

// scriptDirs gives the directory each statement runs in. A payload starts in
// the directory of the statement that handed it over.
type scriptDirs struct {
	start, home string
	byScript    map[*scriptFile]map[*syntax.Stmt]string
}

func newScriptDirs(start, home string) *scriptDirs {
	return &scriptDirs{start: start, home: home, byScript: map[*scriptFile]map[*syntax.Stmt]string{}}
}

func (t *scriptDirs) of(sf *scriptFile) map[*syntax.Stmt]string {
	if dirs, ok := t.byScript[sf]; ok {
		return dirs
	}
	start := t.start
	if sf.parent != nil {
		start = t.of(sf.parent)[sf.from]
	}
	dirs := stmtDirs(sf.file, sf.text, start, t.home)
	t.byScript[sf] = dirs
	return dirs
}

// shellCommands is the commands s runs, wrappers peeled, with each word rendered by render.
func shellCommands(command string, s *syntax.Stmt, d Dialect, render func(string, *syntax.Word) string) []hint.Invocation {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	words := make([]string, len(call.Args))
	for i, w := range call.Args {
		words[i] = render(command, w)
	}
	return peelWrappers(words, d)
}

// removedOrMovedOperands names the path operands of the line's removes and moves (rm, rmdir,
// mv, and git, hg and sl remove and move), nested scripts included, each with the directory
// it runs in, starting at start. Each takes a directory whole, so a boundary has to ask what
// one holds, not only what it is named.
func removedOrMovedOperands(command string, _ int, d Dialect, start, home string) []placedWord {
	var out []placedWord
	dirTable := newScriptDirs(start, home)
	eachScript(command, d, func(sf *scriptFile) bool {
		dirs := dirTable.of(sf)
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			stmt, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			keep := func(ops []string) {
				for _, op := range ops {
					out = append(out, placedWord{op, dirs[stmt]})
				}
			}
			for _, c := range shellCommands(sf.text, stmt, d, placeableWord) {
				name := path.Base(c.Name)
				if paths, ok := vcsPathOperands(name, c.Args); ok {
					keep(paths)
					continue
				}
				switch name {
				case "rm", "rmdir":
					keep(operands(c.Args, ""))
				case "mv":
					keep(mvOperands(c.Args))
				}
			}
			return true
		})
		return true
	})
	return out
}

// mvOperands are mv's sources and destination, the one `-t` or `--target-directory` names
// included. `-S` takes a backup suffix.
func mvOperands(args []string) []string {
	out := operands(args, "tS")
	for i, a := range args {
		switch {
		case a == "--":
			return out
		case a == "-t" && i+1 < len(args):
			out = append(out, args[i+1])
		case strings.HasPrefix(a, "--target-directory="):
			out = append(out, strings.TrimPrefix(a, "--target-directory="))
		}
	}
	return out
}

// destinationOperands are the files the line's calls create or overwrite
// by operand, as commandDestinations names them. Unlike a candidate, each
// is a file whether or not it exists yet.
func destinationOperands(command string, d Dialect, start, home string) []placedWord {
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
				for _, op := range commandDestinations(path.Base(c.Name), c.Args) {
					out = append(out, placedWord{op, dirs[stmt]})
				}
			}
			return true
		})
		return true
	})
	return out
}

// commandDestinations are the operands name writes as files. A cp, install
// or ln aimed at a directory with -t names no one file.
func commandDestinations(name string, args []string) []string {
	switch name {
	case "tee":
		return operands(args, "")
	case "touch":
		return operands(args, "dtr")
	case "truncate":
		return operands(args, "sr")
	case "cp", "install", "ln":
		if slices.ContainsFunc(args, func(a string) bool {
			return a == "-t" || strings.HasPrefix(a, "--target-directory")
		}) {
			return nil
		}
		ops := operands(args, "mogS")
		if len(ops) < 2 {
			return nil
		}
		return ops[len(ops)-1:]
	case "sed":
		if !sedEditsInPlace(args) {
			return nil
		}
		return sedEditedFiles(args)
	case "dd":
		var out []string
		for _, a := range args {
			if of, ok := strings.CutPrefix(a, "of="); ok {
				out = append(out, of)
			}
		}
		return out
	case "magus":
		return magusTeeFiles(args)
	case "go":
		if len(args) == 0 || args[0] != "build" {
			return nil
		}
		for i, a := range args {
			if o, ok := strings.CutPrefix(a, "-o="); ok {
				return []string{o}
			}
			if a == "-o" && i+1 < len(args) {
				return args[i+1 : i+2]
			}
		}
	}
	return nil
}

// magusTeeFiles are the files a magus argv's `--tee` names, in either flag spelling.
// Words after `--` belong to an underlying tool.
func magusTeeFiles(args []string) []string {
	var out []string
	for i, a := range args {
		if a == "--" {
			break
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		switch {
		case name != "tee" || name == a:
		case joined:
			out = append(out, value)
		case i+1 < len(args):
			out = append(out, args[i+1])
		}
	}
	return out
}

// writeTargetCandidates names every word the line's writes could be aimed at, in the order
// the walk reaches them: each writing redirect's target, and the operands of every command
// that is not a known reader.
//
// CANDIDATES rather than targets, because only a rule's own boundary can say which word is
// a path it cares about: `chmod 600 f` writes f and not 600, and nothing structural
// separates them. A rule that refused on any candidate at all would refuse `echo hi`.
//
// Any `sh -c` or `eval` payload is scanned on its own afterwards: peelWrappers hands back
// the commands inside one, but a redirect there belongs to the inner parse tree and is
// invisible to a walk of the outer one.
func writeTargetCandidates(command string, d Dialect) []string {
	placed := collectWriteCandidates(command, d, "", "", func(_ string, w *syntax.Word) string { return literalWord(w.Parts) })
	out := slices.Grow([]string(nil), len(placed)) // stays nil for a line that writes nothing
	for _, p := range placed {
		out = append(out, p.word)
	}
	return out
}

// placedWriteCandidates is writeTargetCandidates with each word as placeableWord renders it
// and the directory its statement runs in, starting at start.
func placedWriteCandidates(command string, d Dialect, start, home string) []placedWord {
	return collectWriteCandidates(command, d, start, home, placeableWord)
}

func collectWriteCandidates(command string, d Dialect, start, home string, render func(string, *syntax.Word) string) []placedWord {
	var out []placedWord
	dirTable := newScriptDirs(start, home)
	eachScript(command, d, func(sf *scriptFile) bool {
		dirs := dirTable.of(sf)
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			stmt, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			for _, r := range stmt.Redirs {
				if writesToFile(r.Op) && !duplicatesDescriptor(r) {
					out = append(out, placedWord{render(sf.text, r.Word), dirs[stmt]})
				}
			}
			for _, c := range shellCommands(sf.text, stmt, d, render) {
				for _, w := range commandWriteCandidates(c, heredocText(stmt)) {
					out = append(out, placedWord{w, dirs[stmt]})
				}
			}
			return true
		})
		return true
	})
	return out
}

// commandWriteCandidates names the words c could be pointed at when it writes.
//
// Every word is examined, not only the operands: a flag's value names a path too
// (`dd of=x`), and an interpreter's script is one argument carrying the path inside it.
//
// heredoc is the body redirected into the statement, and it counts only for an
// INTERPRETER, where the heredoc IS the program. For every other command a heredoc is
// data, and folding it in would read `cat > f <<EOF` prose as a list of write targets.
func commandWriteCandidates(c hint.Invocation, heredoc string) []string {
	name := path.Base(c.Name)
	if onlyReads(name, interpreterScript(c.Args, heredoc), c.Args) {
		return nil
	}
	if paths, ok := vcsPathOperands(name, c.Args); ok {
		// Only the paths: the subcommand and a global's value (`git -C dir`) are words a
		// write path could name without the line writing them.
		return paths
	}
	if name == "sed" {
		// Its script and a BSD backup suffix are words too, and neither is a path.
		return commandDestinations(name, c.Args)
	}
	words := c.Args
	if name == "cp" || name == "install" {
		// Their operands are not uniform: only the destination is written, so copying a
		// file OUT of a guarded tree is a read.
		ops := operands(c.Args, "m")
		if len(ops) < 2 {
			return nil
		}
		words = ops[len(ops)-1:]
	}
	// An interpreter's whole program arrives as one argument, awk's included, so a path
	// sits inside prose there: the program is offered whole for a boundary that can match
	// inside it, and its quoted strings singly for one that has to resolve a path. Either
	// one carrying whitespace is DATA the program writes, not a path it writes to: a
	// literal like `"note: lives under .magus/ during a run"` is prose the same way an
	// echo'd sentence is, and the plain branch below already draws that line.
	if scriptedRewriteInterpreters[name] || name == "awk" {
		// A path a program only reads is data, like one it prints. The broad offer
		// below is kept for a write this cannot follow to its destination.
		if targets, ok := interpreterWriteTargets(name, interpreterScript(c.Args, heredoc), c.Args); ok {
			return targets
		}
		var out []string
		for _, w := range append(slices.Clone(words), heredoc) {
			if w == "" {
				continue
			}
			if !strings.ContainsAny(w, " \t\n") {
				out = append(out, w)
			}
			for _, lit := range quotedLiterals(w) {
				if !strings.ContainsAny(lit, " \t\n") {
					out = append(out, lit)
				}
			}
		}
		return out
	}
	if name != "cp" && name != "install" && !genericWriteVerbs[name] {
		// An unlisted command's bare words are not offered at all: unlike the verbs below
		// (and cp/install, already narrowed to their destination above), nothing says
		// WHICH word is a path rather than a flag's value, and `rsync --exclude .magus`
		// names a pattern to skip, not a target to write. The verbs below all take a path
		// as a plain positional operand, so every word remains worth checking.
		return nil
	}
	var out []string
	for _, w := range words {
		// Everywhere else a word carrying whitespace is prose rather than a path, which is
		// what keeps `echo "rm -rf .magus"` a quoted mention rather than a write.
		if strings.ContainsAny(w, " \t\n") {
			continue
		}
		out = append(out, w)
		if _, value, ok := strings.Cut(w, "="); ok && value != "" {
			out = append(out, value)
		}
	}
	return out
}

// quotedLiteralRe matches a single- or double-quoted string. The outer quoting is already
// gone by the time a program word reaches it, so what is left is the interpreter's own.
var quotedLiteralRe = regexp.MustCompile(`'([^']*)'|"([^"]*)"`)

// quotedLiterals are the quoted strings inside an interpreter's program text, so the path
// in `open('x/y.go','w')` is offered as a path and not only as the program holding it.
func quotedLiterals(program string) []string {
	var out []string
	for _, m := range quotedLiteralRe.FindAllStringSubmatch(program, -1) {
		for _, group := range m[1:] {
			if group != "" {
				out = append(out, group)
			}
		}
	}
	return out
}

// wrapperValueFlags are wrapper flags that consume the NEXT word, so the
// scan does not mistake that word for the wrapped program. `env -u GOROOT go
// test` is the case that matters here. env's -S/--split-string is deliberately
// absent: its value is a command line, not an operand, so it is peeled as a
// script (see the env case in peelWrappers) rather than skipped over.
var wrapperValueFlags = map[string]bool{
	"-u": true, "-C": true, "-n": true, "-I": true,
	"-L": true, "-P": true, "-d": true, "-s": true, "-k": true,
	"--signal": true, "--kill-after": true,
}

// skipWrapperArgs consumes a wrapper's own flags and operands, returning the
// words from the wrapped program onward.
func skipWrapperArgs(wrapper string, words []string) []string {
	if wrapper == "xargs" {
		return xargsCommand(words)
	}
	for len(words) > 0 {
		w := words[0]
		switch {
		case strings.HasPrefix(w, "-"):
			if wrapperValueFlags[w] && len(words) > 1 {
				words = words[2:]
				continue
			}
			words = words[1:]
		case strings.Contains(w, "=") && !strings.HasPrefix(w, "/"):
			// `env VAR=value cmd`: an assignment operand, not the program.
			words = words[1:]
		case wrapper == "timeout" || wrapper == "gtimeout":
			// timeout's first non-flag operand is the DURATION, not the program.
			words = words[1:]
			wrapper = ""
		default:
			return words
		}
	}
	return nil
}

// envSplitString returns the command line carried by env's -S/--split-string,
// in each of its spellings: bundled (`-S'cmd'`), `=`-joined
// (`--split-string='cmd'`), and separated (`-S 'cmd'`, `--split-string 'cmd'`).
// Other env flags and VAR=value assignments may precede it; the first non-flag,
// non-assignment word is the program, at which point there is no -S to find.
func envSplitString(words []string) (string, bool) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "-S" || w == "--split-string":
			if i+1 < len(words) {
				return words[i+1], true
			}
			return "", false
		case strings.HasPrefix(w, "-S"):
			return w[len("-S"):], true
		case strings.HasPrefix(w, "--split-string="):
			return w[len("--split-string="):], true
		case strings.HasPrefix(w, "-"):
			continue
		case strings.Contains(w, "=") && !strings.HasPrefix(w, "/"):
			continue
		default:
			return "", false
		}
	}
	return "", false
}

// findExecCommands resolves the command(s) find would launch through
// -exec/-execdir (and their interactive -ok/-okdir forms). Each clause runs the
// argv from after the flag up to the terminating `;` or `+`; find execs it
// directly with no shell, so the argv is peeled as its own command rather than
// reparsed as a script, which still unwraps an inner `sh -c` payload.
func findExecCommands(args []string, d Dialect) []hint.Invocation {
	var out []hint.Invocation
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-exec", "-execdir", "-ok", "-okdir":
			var argv []string
			j := i + 1
			for ; j < len(args); j++ {
				if args[j] == ";" || args[j] == "+" {
					break
				}
				argv = append(argv, args[j])
			}
			if len(argv) > 0 {
				out = append(out, peelWrappers(argv, d)...)
			}
			i = j
		}
	}
	return out
}

// shellDashC returns the script argument of a `-c` invocation. -c consumes the next word as
// the script and, taking an argument, is always the last flag of a short bundle (`sh -ec ...`);
// a long option (`--rcfile`, `--norc`) is never -c even when it contains the letter. The scan
// does not stop at the first non-flag word: an option-argument such as the path after
// `--rcfile` would otherwise end it before the real -c and let `bash --rcfile x -c '<payload>'`
// through unjudged.
func shellDashC(args []string) (string, bool) {
	for i, a := range args {
		if len(a) >= 2 && a[0] == '-' && a[1] != '-' && a[len(a)-1] == 'c' && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// lastOfPipeline and firstOfPipeline resolve the commands immediately either
// side of one pipe, descending through a longer pipeline to reach them.
func lastOfPipeline(s *syntax.Stmt, d Dialect) []hint.Invocation {
	if bc, ok := s.Cmd.(*syntax.BinaryCmd); ok && bc.Op == syntax.Pipe {
		return lastOfPipeline(bc.Y, d)
	}
	return stmtCommands(s, d)
}

func firstOfPipeline(s *syntax.Stmt, d Dialect) []hint.Invocation {
	if bc, ok := s.Cmd.(*syntax.BinaryCmd); ok && bc.Op == syntax.Pipe {
		return firstOfPipeline(bc.X, d)
	}
	return stmtCommands(s, d)
}

func stmtCommands(s *syntax.Stmt, d Dialect) []hint.Invocation {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	return peelWrappers(literalWords(call.Args), d)
}

// busyWaitFires reports whether the line contains a polling loop that waits rather than
// works (waitsIn).
//
// Structural, not textual, for the reason at the top of this file. The first version of
// this rule was a pattern and proved the point twice within a minute: it denied `echo
// 'until grep -q x f; do sleep 1; done'`, a quoted string that runs no loop, and then
// denied a heredoc that merely quoted the rule's own test cases. An AST knows a
// WhileClause from a word that looks like one.
func busyWaitFires(command string, d Dialect) bool {
	found := false
	eachScript(command, d, func(sf *scriptFile) bool {
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			if found {
				return false
			}
			if body, ok := pollingLoop(n, d); ok && waitsIn(n, body, d) {
				found = true
				return false
			}
			return true
		})
		return !found
	})
	return found
}

// waitsIn reports whether a polling loop n, with body, waits rather than works: a while or
// until loop whose body sleeps anywhere, whatever its condition tests and whatever else
// each pass runs, or a for loop that only sleeps or sleeps until it breaks out. A while
// loop that works between sleeps is still a poll: past the tool timeout it is backgrounded
// rather than killed, and polls on.
func waitsIn(n syntax.Node, body []*syntax.Stmt, d Dialect) bool {
	if _, ok := n.(*syntax.WhileClause); ok {
		return runsIn(body, d, "sleep")
	}
	return bodyOnlySleeps(body, d) || runsIn(body, d, "break", "exit", "return")
}

// runsIn reports whether body runs any of names anywhere, nested commands included.
func runsIn(body []*syntax.Stmt, d Dialect, names ...string) bool {
	named := func(inv hint.Invocation) bool { return slices.Contains(names, path.Base(inv.Name)) }
	found := false
	for _, stmt := range body {
		syntax.Walk(stmt, func(n syntax.Node) bool {
			if call, ok := n.(*syntax.CallExpr); ok && slices.ContainsFunc(peelWrappers(literalWords(call.Args), d), named) {
				found = true
			}
			return !found
		})
	}
	return found
}

// pollingLoop reports whether n is a loop that polls, with its body. A while or until loop
// always repeats; a for loop polls when its body sleeps between passes, since one over a
// list without a sleep reads each item once. busy-wait and a command's Repeats both ask
// this, so the engine holds one notion of a polling loop.
func pollingLoop(n syntax.Node, d Dialect) ([]*syntax.Stmt, bool) {
	switch n := n.(type) {
	case *syntax.WhileClause:
		return n.Do, true
	case *syntax.ForClause:
		return n.Do, runsIn(n.Do, d, "sleep")
	}
	return nil, false
}

// bodyOnlySleeps reports whether a loop body does nothing but sleep, which is what
// separates polling from work. A loop that builds, tests or prints each pass is doing
// something however long it runs; one that only sleeps is waiting, and the host already
// waits for free.
func bodyOnlySleeps(body []*syntax.Stmt, d Dialect) bool {
	sleeps := 0
	for _, s := range body {
		for _, c := range stmtCommands(s, d) {
			if path.Base(c.Name) != "sleep" {
				return false
			}
			sleeps++
		}
	}
	return sleeps > 0
}

// processPollFires reports a command that hunts processes instead of asking magus
// about the work it already tracks. Agents reach for pgrep/ps when a run is slow;
// the lock message and status already name the holder.
func processPollFires(cmds []hint.Invocation) bool {
	for _, c := range cmds {
		if path.Base(c.Name) == "ps" || processProbe(c) {
			return true
		}
	}
	return false
}

// The rules below answer "which program runs, with what arguments", which is what the
// parser is for. They were patterns, and each one denied or advised on a line that merely
// MENTIONED the program: `echo "searching for the string sed -i in a file"` was refused as
// an in-place edit, and the same misfire caught a `grep` looking for where the rule was
// tested. Every predicate here takes the parsed commands, so a quoted string, a comment
// and a heredoc are words rather than commands.

// hasFlag reports whether args carry a long flag, or a short flag bare or packed into a
// cluster (`-rn` carries `r`). The cluster is the run of letters after the dash, so
// `-i.bak` carries `i` and its suffix is the flag's value. A word holding `=` carries no
// short flag: `-o=template=hi` is one flag and its value, never `-h`.
//
// POSIX getopt reading, for the tools the guard parses. A magus argv is read by Go's flag
// package, which does not cluster; ask magusFlag for those.
func hasFlag(args []string, short rune, long string) bool {
	for _, a := range args {
		if a == "--" {
			return false // everything after is an operand
		}
		if long != "" && (a == "--"+long || strings.HasPrefix(a, fmt.Sprintf("--%s=", long))) {
			return true
		}
		if short == 0 || len(a) < 2 || a[0] != '-' || a[1] == '-' || strings.Contains(a, "=") {
			continue
		}
		cluster := a[1:]
		if end := strings.IndexFunc(cluster, func(r rune) bool { return !isASCIILetter(r) }); end >= 0 {
			cluster = cluster[:end]
		}
		if strings.ContainsRune(cluster, short) {
			return true
		}
	}
	return false
}

func isASCIILetter(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }

// operands are the arguments that are not flags nor a flag's own value, so a rule can ask
// what a command was pointed AT rather than how it was spelled.
//
// takesValue names the short flags that consume the next word. Without it `fd -t d` reads
// as a search for a file named "d", which is what the pattern this replaced could not tell
// apart and why it deliberately said nothing about that shape. Knowing it is the point of
// parsing.
func operands(args []string, takesValue string) []string {
	var out []string
	rest, skip := false, false
	for _, a := range args {
		switch {
		case skip:
			skip = false
		case rest:
			out = append(out, a)
		case a == "--":
			rest = true
		case strings.HasPrefix(a, "--"):
			// A long flag carries its value with `=`, or takes none we care about.
		case strings.HasPrefix(a, "-") && a != "-":
			last := a[len(a)-1:]
			skip = strings.Contains(takesValue, last)
		default:
			out = append(out, a)
		}
	}
	return out
}

// sedInPlaceFires reports an in-place sed in any spelling, named files
// or not. The edit module and the editor tool plan an edit and report
// it; sed rewrites blind. Ruled 2026-11-18.
func sedInPlaceFires(cmds []hint.Invocation) bool {
	return slices.ContainsFunc(cmds, func(c hint.Invocation) bool {
		if rewritesInPlace(c) {
			return true
		}
		// A driver hands its downstream command a file list that appears nowhere on the
		// line. hint.DrivenCommand is what reads find's -exec argv and xargs' operands,
		// so the sed inside one is graded as the sed it is rather than missed because
		// the invocation magus parsed was `find`.
		driven, ok := hint.DrivenCommand(c)
		return ok && rewritesInPlace(driven)
	})
}

// rewritesInPlace reports a sed that edits files in place.
func rewritesInPlace(c hint.Invocation) bool {
	return path.Base(c.Name) == "sed" && sedEditsInPlace(c.Args)
}

// abbreviates reports a non-empty name that getopt_long would accept
// for long, as a prefix of it.
func abbreviates(name, long string) bool {
	return name != "" && len(name) <= len(long) && long[:len(name)] == name
}

// sedValuedShort and sedValuedLong take a value. A short one ends its
// cluster: `-ei` is the script `i`, not in-place.
const sedValuedShort = "efl"

var sedValuedLong = []string{"expression", "file", "line-length"}

// sedEditsInPlace reports an argv that parses to in-place. That is
// `i` or BSD's `I` before a valued option in a cluster (`-ni`), or
// any prefix getopt_long accepts for `--in-place`.
func sedEditsInPlace(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return false
		case strings.HasPrefix(a, "--"):
			name, _, joined := strings.Cut(a[2:], "=")
			if name == "" {
				continue
			}
			if abbreviates(name, "in-place") {
				return true
			}
			if !joined && slices.ContainsFunc(sedValuedLong, func(o string) bool { return strings.HasPrefix(o, name) }) {
				i++
			}
		case len(a) > 1 && a[0] == '-':
			for j, r := range a[1:] {
				if r == 'i' || r == 'I' {
					return true
				}
				if strings.ContainsRune(sedValuedShort, r) {
					if j == len(a)-2 {
						i++
					}
					break
				}
			}
		}
	}
	return false
}

// scriptedRewriteInterpreters are the inline interpreters a refused rewrite reaches for
// once `sed -i` is denied.
var scriptedRewriteInterpreters = map[string]bool{
	"python": true, "python3": true, "perl": true, "ruby": true, "node": true,
}

// heredocText is the body of every heredoc redirected into a statement.
func heredocText(st *syntax.Stmt) string {
	var b strings.Builder
	for _, r := range st.Redirs {
		if r.Hdoc == nil {
			continue
		}
		for _, part := range r.Hdoc.Parts {
			if lit, ok := part.(*syntax.Lit); ok {
				b.WriteString(lit.Value)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// scriptRewrites reports a program that substitutes and writes the result back.
func scriptRewrites(script string) bool {
	return substitutes(script) && writesBack(script)
}

// openModeRe captures the quoted literals inside an open() call, one of which is its mode:
// python's `open(p, 'w')` and `p.open('a')`, ruby's `File.open(p, 'a')`, perl's
// `open(my $fh, '>>', $p)`.
var openModeRe = regexp.MustCompile(`open\s*\(([^()]*)\)`)

// openModeLiteralRe is a literal that reads as a file mode rather than a path.
var openModeLiteralRe = regexp.MustCompile(`^(?:[rwxabt+]{1,3}|>>|>|\+<|\+>|<)$`)

// writesBack reports a program that writes a file in a mode that can change an existing
// line. An append cannot: it adds to the end and leaves every byte already there. A
// program that opens nothing with a mode and writes only to its own stdout or stderr
// writes back nothing either; any other `.write(` without a visible mode is taken as one.
func writesBack(script string) bool {
	if !strings.Contains(script, ".write(") {
		return false
	}
	var modes []string
	for _, m := range openModeRe.FindAllStringSubmatch(script, -1) {
		for _, lit := range quotedLiterals(m[1]) {
			if openModeLiteralRe.MatchString(lit) {
				modes = append(modes, lit)
			}
		}
	}
	if len(modes) > 0 {
		return slices.ContainsFunc(modes, overwritesMode)
	}
	streams := strings.NewReplacer("sys.stdout.write(", "", "sys.stderr.write(", "", "$stdout.write(", "", "$stderr.write(", "")
	return strings.Contains(streams.Replace(script), ".write(")
}

// overwritesMode reports a file mode that can rewrite existing content: any write mode
// but an append, and perl's truncating or read-write opens.
func overwritesMode(mode string) bool {
	switch mode {
	case ">>":
		return false
	case ">", "+<", "+>":
		return true
	}
	if strings.Contains(mode, "a") {
		return false
	}
	return strings.ContainsAny(mode, "wx+")
}

// scriptPaths are the quoted strings in a program that read as paths: a separator or an
// extension, and no whitespace.
func scriptPaths(script string) []string {
	var out []string
	for _, lit := range quotedLiterals(script) {
		if strings.ContainsAny(lit, " \t\n") {
			continue
		}
		if strings.Contains(lit, "/") || path.Ext(lit) != "" {
			out = append(out, lit)
		}
	}
	return out
}

// allOutside reports a non-empty set of paths every one of which lands outside the
// workspace. An empty set proves nothing, so it is never outside.
func allOutside(scope workspaceScope, paths []string) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool { return !scope.outside(p) })
}

// substitutes reports whether a script performs a regex or string substitution.
func substitutes(script string) bool {
	for _, call := range []string{"re.sub", "re.subn", "str.replace", ".replace("} {
		if strings.Contains(script, call) {
			return true
		}
	}
	return false
}

// sourceReaders dump a whole file into context. A grep is not one: the symbol-search rule
// answers a search that names an indexed symbol.
var sourceReaders = map[string]bool{
	"cat": true, "bat": true, "head": true, "tail": true, "less": true, "more": true,
}

// sourceExt is the set of suffixes whose definition/use sites SCIP indexes answer
// better than an unbounded read. Markdown is absent: no symbol index answers prose. A path that merely CONTAINS one of these strings in a flag value
// does not count; only operands do.
var sourceExt = map[string]bool{
	".go": true, ".buzz": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".rs": true, ".py": true, ".c": true, ".h": true, ".cc": true, ".cpp": true,
	".java": true, ".kt": true, ".swift": true, ".rb": true, ".cs": true, ".zig": true,
}

// sourceReadFires reports an unbounded dump of a source file (cat/head/less of a
// .go/.buzz/... path). SCIP/`magus refs` already names definition and use sites;
// reading the whole file first is the waste this advisory exists to stop. A
// line-bounded sed -n 'a,bp' is not in sourceReaders and stays silent so a
// Cursor Read that already carries offset/limit is not scolded.
func sourceReadFires(cmds []hint.Invocation) bool {
	return slices.ContainsFunc(cmds, func(c hint.Invocation) bool {
		if !sourceReaders[path.Base(c.Name)] {
			return false
		}
		return slices.ContainsFunc(operands(c.Args, ""), func(a string) bool {
			return sourceExt[strings.ToLower(path.Ext(a))]
		})
	})
}

// redirectTargets names every file a line's shell REDIRECTS write to, and nothing else.
//
// Narrower than writeTargetCandidates on purpose. That one also offers every operand of a
// command it cannot prove is a reader, and magus is not one it knows, so a file magus only
// reads comes back as a write candidate. A rule keyed on the target's EXTENSION cannot
// tolerate that: the same suffix sits on both sides of `magus buzz -t x.buzz`.
// An `sh -c` or `eval` payload is scanned on its own afterwards, bounded the same way: a
// redirect inside one belongs to the inner parse tree and is invisible to a walk of the
// outer one, which is the whole shape of a wrapper that reaches a rule keyed on redirects.
func redirectTargets(command string, _ int, d Dialect) []string {
	var out []string
	eachScript(command, d, func(sf *scriptFile) bool {
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			if stmt, ok := n.(*syntax.Stmt); ok {
				for _, r := range stmt.Redirs {
					if writesToFile(r.Op) && !duplicatesDescriptor(r) {
						out = append(out, literalWord(r.Word.Parts))
					}
				}
			}
			return true
		})
		return true
	})
	return out
}
