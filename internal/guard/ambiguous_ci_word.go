package guard

import (
	"path"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/text/ambiguity"
)

// topicAmbiguousCIWord marks a session whose person named the bare word "ci"
// without saying which meaning: the magus `ci` target (often via `affected ci`),
// or the host's CI/CD (GitHub Actions and the rest). Recording it says nothing
// to the model: ambiguous-ci-word reads it on the next graded call.
const topicAmbiguousCIWord hint.MarkerKind = "topic-ambiguous-ci-word"

// topicCIWordResolved marks that the person clarified which meaning of "ci"
// they meant, so later calls that pick one no longer assume.
const topicCIWordResolved hint.MarkerKind = "topic-ci-word-resolved"

// recordAmbiguousCIWord marks the session from a message the person typed.
// A clarifying message resolves an earlier ambiguity; an ambiguous one arms the
// rule. It judges nothing and returns whether the ambiguous mark is live.
func recordAmbiguousCIWord(facts hint.Gate, message string) bool {
	if facts.Session() == "" {
		return false
	}
	if ambiguity.ClarifiesCI(message) {
		facts.MarkFired(topicCIWordResolved)
		return false
	}
	if ambiguity.CI(message) < 0 {
		return facts.AlreadyFired(topicAmbiguousCIWord) && !facts.AlreadyFired(topicCIWordResolved)
	}
	facts.MarkFired(topicAmbiguousCIWord)
	return facts.AlreadyFired(topicAmbiguousCIWord) && !facts.AlreadyFired(topicCIWordResolved)
}

// ambiguousCIWordLive reports whether the session still owes a clarification.
func ambiguousCIWordLive(facts hint.Gate) bool {
	return facts.AlreadyFired(topicAmbiguousCIWord) && !facts.AlreadyFired(topicCIWordResolved)
}

// denyAmbiguousCIWord is ambiguous-ci-word: the verdict for a graded call that
// picks magus `ci` or the host's CI/CD while the person's bare "ci" is still unresolved.
func denyAmbiguousCIWord(facts hint.Gate, assumes bool) string {
	if !assumes || !ambiguousCIWordLive(facts) {
		return ""
	}
	return "\"ci\" is ambiguous here: the magus `ci` target, or the host's CI/CD.\n" +
		"The person clears it by typing `magus ci` or `GitHub Actions` in a message; an answer in a question dialog does not count."
}

// assumesCIWord reports whether a shell line picks magus `ci` or the host's CI/CD:
// a magus run or affected of the `ci` target, a host CI CLI, or a path under a
// workflow tree.
func assumesCIWord(line string) bool {
	f, err := parseFile(line, DialectBash)
	if err != nil {
		return false
	}
	assumes := false
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || assumes {
			return !assumes
		}
		for _, c := range peelWrappers(literalWords(call.Args), DialectBash) {
			if invocationAssumesCIWord(c) {
				assumes = true
				break
			}
		}
		return !assumes
	})
	return assumes
}

// invocationAssumesCIWord reports one command that picks magus `ci` or host CI/CD.
func invocationAssumesCIWord(c hint.Invocation) bool {
	name := path.Base(c.Name)
	if isMagusInvocation(c) {
		if _, target, _, ok := splitRunInvocation(magusSubcommandWords(c.Args)); ok && target == "ci" {
			return true
		}
		return false
	}
	switch name {
	case "gh":
		return ghAssumesCIWord(c.Args)
	case "glab", "act", "circleci", "buildkite-agent", "travis":
		return true
	}
	for _, p := range invocationPaths(c) {
		if hostCIPath(p) {
			return true
		}
	}
	return false
}

// ghAssumesCIWord reports a gh invocation that reaches Actions or check runs.
func ghAssumesCIWord(args []string) bool {
	for i, a := range args {
		switch a {
		case "run", "workflow":
			return true
		case "checks", "check":
			return true
		case "pr":
			if i+1 < len(args) && (args[i+1] == "checks" || args[i+1] == "check") {
				return true
			}
		}
	}
	return false
}

// hostCIPath reports a path under a host CI config tree.
func hostCIPath(p string) bool {
	slash := filepath.ToSlash(p)
	return strings.Contains(slash, ".github/workflows") ||
		strings.Contains(slash, ".github/actions") ||
		strings.HasSuffix(slash, ".gitlab-ci.yml") ||
		strings.Contains(slash, ".circleci/") ||
		strings.Contains(slash, "azure-pipelines")
}
