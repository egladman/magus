package guard

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
)

const denyRuleAgentSetAside denyRuleName = "agent-set-aside"

// agentApplyRe is the unparsable-line fallback, as agentSignOffRe is.
var agentApplyRe = regexp.MustCompile(`\bmagus\s+job\s+apply\b`)

var (
	denyAgentSetAside = fmt.Sprintf("only a person sets work aside: hand this record back, and a person runs the same `%s`, which disposes its attention request.",
		hint.JobApply.With("--stdin"))
	denyAgentSetAsideUnread = fmt.Sprintf("this `%s` feeds a record the guard cannot read, so whether it sets work aside is unknown; feed it from a heredoc, a file, or a quoted echo.",
		hint.JobApply.String())
	denyAgentSetAsideWhy = "A record carrying left_unmerged forgets work no base holds, and the apply that sets it aside answers the attention request a person would. " +
		"An agent setting work aside removes the person the request exists to reach, so every agent's such apply is refused, and so is one whose record cannot be read."
)

// personOnlyVerdicts is the denials for a line where an agent states what only a person
// may: a read receipt or a disposal, then a set-aside. It is empty for every other line.
func personOnlyVerdicts(cmds []hint.Invocation, parsed bool, command, dir string, d Dialect) []ShellVerdict {
	var out []ShellVerdict
	if agentSignOffFires(cmds, parsed, command) {
		out = append(out, ShellVerdict{Deny: denyAgentSignOff, Why: denyAgentSignOffWhy, Rule: denyRule{Name: denyRuleAgentSignOff}})
	}
	if msg := agentSetAsideFires(command, dir, d); msg != "" {
		out = append(out, ShellVerdict{Deny: msg, Why: denyAgentSetAsideWhy, Rule: denyRule{Name: denyRuleAgentSetAside}})
	}
	return out
}

// agentSetAsideFires is the denial for a `magus job apply` on command whose record sets
// work aside or cannot be read. It is "" for every other line. dir is where the line's
// relative paths resolve.
func agentSetAsideFires(command, dir string, d Dialect) string {
	f, err := parseFile(command, d)
	if err != nil {
		if agentApplyRe.MatchString(command) {
			return denyAgentSetAsideUnread
		}
		return ""
	}
	feeds := map[*syntax.Stmt]applyFeed{}
	verdict := ""
	syntax.Walk(f, func(n syntax.Node) bool {
		if verdict != "" {
			return false
		}
		switch n := n.(type) {
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				feeds[n.Y] = pipedFeed(n.X, dir)
			}
		case *syntax.Stmt:
			verdict = judgeApply(n, feeds[n], dir)
		}
		return true
	})
	return verdict
}

// applyFeed is what a pipe hands a statement on its stdin. piped is false when no pipe
// feeds it; known is false when one does and the guard cannot read what.
type applyFeed struct {
	text         string
	piped, known bool
}

func judgeApply(st *syntax.Stmt, feed applyFeed, dir string) string {
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || !literalParts(call.Args[0].Parts) || path.Base(literalWord(call.Args[0].Parts)) != "magus" {
		return ""
	}
	args, literal := callArgs(call)
	if !literal {
		return unreadIfApply(call)
	}
	if !hint.JobApply.MatchedBy(magusSubcommandWords(args)) {
		return ""
	}
	// A flag that moves one write path carries no record. It is matched by suffix so no
	// source here spells the widening flag a refusal could serve.
	if slices.ContainsFunc(args, func(a string) bool {
		flag, _, _ := strings.Cut(a, "=")
		return a == "--schema" || a == "--help" || a == "-h" || a == "--dry-run" ||
			strings.HasPrefix(flag, "--") && strings.HasSuffix(flag, "-write-path")
	}) {
		return ""
	}
	record, known := applyRecord(st, args, feed, dir)
	if !known {
		return denyAgentSetAsideUnread
	}
	records, _, err := jobs.DecodeDeclarations(strings.NewReader(record))
	if err != nil {
		// The apply refuses an invalid record itself, so only one naming the field is held here.
		if strings.Contains(record, `"left_unmerged"`) {
			return denyAgentSetAside
		}
		return ""
	}
	for _, r := range records {
		if r.LeftUnmerged != "" {
			return denyAgentSetAside
		}
	}
	return ""
}

// unreadIfApply refuses a magus call whose literal words name `job apply` beside an
// expansion. The expansion could be the record, or a file holding it.
func unreadIfApply(call *syntax.CallExpr) string {
	var words []string
	for _, w := range call.Args[1:] {
		if literalParts(w.Parts) {
			words = append(words, literalWord(w.Parts))
		}
	}
	if hint.JobApply.MatchedBy(magusSubcommandWords(words)) {
		return denyAgentSetAsideUnread
	}
	return ""
}

// callArgs is call's words after the program, and false when one holds an expansion only
// the shell can resolve.
func callArgs(call *syntax.CallExpr) ([]string, bool) {
	args := make([]string, 0, len(call.Args)-1)
	for _, w := range call.Args[1:] {
		if !literalParts(w.Parts) {
			return nil, false
		}
		args = append(args, literalWord(w.Parts))
	}
	return args, true
}

// applyRecord is the record text an apply reads: -f's file, or with --stdin a heredoc,
// a here-string, a `<` file or a readable pipe. false means it reads one the guard
// cannot see.
func applyRecord(st *syntax.Stmt, args []string, feed applyFeed, dir string) (string, bool) {
	for i, a := range args {
		var file string
		switch {
		case a == "-f" && i+1 < len(args):
			file = args[i+1]
		case strings.HasPrefix(a, "-f="):
			file = strings.TrimPrefix(a, "-f=")
		default:
			continue
		}
		if file != "-" {
			return readRecordFile(file, dir)
		}
	}
	if text := stdinRecord(st); text != "" {
		return text, true
	}
	for _, r := range st.Redirs {
		if r.Op == syntax.RdrIn && r.Word != nil {
			if !literalParts(r.Word.Parts) {
				return "", false
			}
			return readRecordFile(literalWord(r.Word.Parts), dir)
		}
	}
	if feed.piped {
		return feed.text, feed.known
	}
	return "", false
}

func readRecordFile(name, dir string) (string, bool) {
	if !filepath.IsAbs(name) && dir != "" {
		name = filepath.Join(dir, name)
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// pipedFeed is what x, the left side of a pipe, writes: a literal echo or printf '%s',
// or a cat of one file. Anything else is a pipe the guard cannot read.
func pipedFeed(x *syntax.Stmt, dir string) applyFeed {
	unread := applyFeed{piped: true}
	call, ok := x.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || !literalParts(call.Args[0].Parts) {
		return unread
	}
	args, literal := callArgs(call)
	if !literal {
		return unread
	}
	switch literalWord(call.Args[0].Parts) {
	case "echo":
		for len(args) > 0 && (args[0] == "-n" || args[0] == "-e" || args[0] == "-E") {
			args = args[1:]
		}
		return applyFeed{text: strings.Join(args, " "), piped: true, known: true}
	case "printf":
		if len(args) > 1 && (args[0] == "%s" || args[0] == `%s\n`) {
			return applyFeed{text: strings.Join(args[1:], "\n"), piped: true, known: true}
		}
	case "cat":
		if len(args) == 1 {
			text, known := readRecordFile(args[0], dir)
			return applyFeed{text: text, piped: true, known: known}
		}
	}
	return unread
}
