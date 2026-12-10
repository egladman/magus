package guard

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// keychainChild is one program whose run may raise a keychain dialog: what it may read and
// the name the dialog shows.
type keychainChild struct {
	reads, dialog string
}

var (
	childGH       = keychainChild{reads: "your login keychain", dialog: "gh"}
	childSecurity = keychainChild{reads: "your keychain", dialog: "security"}
	childOP       = keychainChild{reads: "your 1Password vault", dialog: "op"}
	// The helper is the user's own git setting, which the guard does not read.
	childGit = keychainChild{reads: "your login keychain", dialog: "your git credential helper (git-credential-osxkeychain by default)"}
)

// gitRemoteVerbs are the git subcommands that authenticate to a remote.
var gitRemoteVerbs = []string{"fetch", "pull", "push", "ls-remote", "clone"}

// promptingChild is the child c runs when it may raise a keychain dialog.
func promptingChild(c hint.Invocation) (keychainChild, bool) {
	switch filepath.Base(c.Name) {
	case "gh":
		return childGH, true
	case "security":
		return childSecurity, true
	case "op":
		return childOP, true
	case "git":
		if slices.Contains(gitRemoteVerbs, parseGit(c.Args).sub) {
			return childGit, true
		}
	}
	return keychainChild{}, false
}

// keychainShownWords caps the words after the program a notice quotes.
const keychainShownWords = 3

// keychainShown is c as a notice quotes it: the program and its leading plain words. It cuts
// at the first flag, assignment or spaced word, so a flag's value never reaches the line.
func keychainShown(c hint.Invocation) string {
	words := []string{filepath.Base(c.Name)}
	for _, a := range c.Args {
		if len(words) > keychainShownWords || strings.HasPrefix(a, "-") || strings.ContainsAny(a, "= \t\n") {
			break
		}
		words = append(words, a)
	}
	return strings.Join(words, " ")
}

// keychainNotice is the line the person reads before command runs, or "" when nothing in it
// may raise a keychain dialog. macOS names only the child, so the line names who asked.
func keychainNotice(command string, d Dialect, session, lease string) string {
	cmds, _ := ParseCommandsDialect(command, d)
	var shown, dialogs, reads []string
	for _, c := range cmds {
		child, ok := promptingChild(c)
		if !ok {
			continue
		}
		if filepath.Base(c.Name) == "git" {
			g := parseGit(c.Args)
			c = hint.Invocation{Name: c.Name, Args: append([]string{g.sub}, g.rest...)}
		}
		shown = appendNew(shown, fmt.Sprintf("`%s`", keychainShown(c)))
		dialogs = appendNew(dialogs, child.dialog)
		reads = appendNew(reads, child.reads)
	}
	if len(shown) == 0 {
		return ""
	}
	dialog := "the dialog will name " + dialogs[0]
	if len(dialogs) > 1 {
		dialog = "the dialogs will name " + strings.Join(dialogs, " and ")
	}
	return fmt.Sprintf("session %s, job %s: %s may read %s; %s",
		orNone(session), orNone(lease), strings.Join(shown, " and "), strings.Join(reads, " and "), dialog)
}

// withKeychainNotice is j carrying the keychain notice when shell says command is a shell
// line. It reads the final decision and changes none; a denied line never runs. The trail
// records j before the notice joins it.
func withKeychainNotice(j verdict.Judgment, req Request, shell bool, command string, d Dialect, session string) verdict.Judgment {
	if !shell || req.Observe || req.DryRun || j.Decision == verdict.Deny {
		return j
	}
	j.Notice = keychainNotice(command, d, session, j.Lease)
	return j
}

func appendNew(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

func orNone(v string) string {
	if v == "" {
		return "none"
	}
	return v
}
