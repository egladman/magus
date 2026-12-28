package guard

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types/diff"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/config/gen/env"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/clikit/command"
	codecjson "github.com/egladman/magus/libs/codec/json"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
	"mvdan.cc/sh/v3/syntax"
)

// The shell-command rules of `magus shell`: the rules that judge a shell line,
// minus the two large pieces that earned their own files. Tokenizing is in
// internal/guard/parse.go and the git rules are in internal/guard/vcs.go.
//
// Evaluate is a pure function of its inputs (the command line, plus the
// hint translator the caller built), and is tested as one, so a rule that has to read
// live workspace state lives beside its own reader instead (internal/guard/lease.go). The
// file-write rules are in internal/guard/write.go.
//
// HOW LONG A DENY MAY BE: three lines. The first is the replacement command; the rest
// are facts the reader cannot discover by trying again. That is the whole budget.
//
// It is a budget because a refusal is read under interruption, by someone who wanted to
// run something else, and length is what makes it skimmed instead of read. Everything
// these messages used to carry and no longer do was true and still cost more than it
// returned: why magus is better, what the guard also catches, which skill to load, what
// is still allowed. A reader who needs the argument can find the rule; a reader who needs
// the command needs it in the first line. An advisory (Context) may run longer, since
// nothing was blocked and the reader chose to keep going.

// ShellVerdict classifies one shell command line. Deny blocks the call with a
// reason the model sees; Context lets it proceed and injects a reminder.
//
// Kind names an advisory that is held to one firing per session (internal/guard/advisory.go).
// It is empty for the advisories that correct the command in front of the reader, where
// a second firing reports a second mistake rather than repeating a standing fact, and it
// is always empty on a deny: a refusal explains itself every time it refuses, and Judge
// alone decides how briefly (denial.go).
//
// Brief is what Kind ships on a repeat firing, and it is empty for a kind that
// should go quiet instead. It names the command and nothing else, because a repeat
// is read by someone who already declined the full text once.
//
// Rule NAMES the rule, on either arm. It is set on every deny, and an advisory sets it
// when it wants to be nameable WITHOUT being held: naming and holding are separable, and
// conflating them is how enrolling three VCS advisories to give them names quietly turned
// them from every-time into once-per-session. An advisory that sets Kind is named by it
// and needs no Rule; one that sets Rule alone speaks every time and still reports itself.
//
// Next is a deny's remedy, the complete command the rule computed from the refused line,
// and Lead the one line that replaces Deny when Judge serves it. Deny stays whole on its
// own: a remedy the acting role may not run is dropped, and the reader then needs the
// prose that names the lever.
//
// demoted marks an advisory that is a deny the workspace set to advise; see
// Dependencies.grade.
type ShellVerdict struct {
	Deny string
	// Why is the rationale, kept only behind the stored verdict's ref; Deny or Context is
	// the one sentence printed inline. See shapeDeny and shapeAdvice.
	Why     string
	Context string
	Kind    hint.MarkerKind
	Brief   string
	Rule    denyRule
	Next    []types.NextStep
	Lead    string
	demoted bool
}

// withRemedy attaches next to a deny, or leaves v alone when the rule computed none.
func (v ShellVerdict) withRemedy(lead string, next ...types.NextStep) ShellVerdict {
	if len(next) == 0 || lead == "" {
		return v
	}
	v.Next, v.Lead = next, lead
	return v
}

// RuleName is the name this verdict reports, preferring the marker kind when it has one:
// a held advisory's kind IS its name, and a rule set beside it would be a second spelling
// of the same thing.
func (v ShellVerdict) advisoryName() string {
	if v.Kind != "" {
		return string(v.Kind)
	}
	return string(v.Rule.Name)
}

// RuleName names the rule that refused, or "" when nothing did. The rule's ARGUMENT is
// not reported: it renders the resolved argv, which is the content a replay path exists
// to keep out of a store.
func (v ShellVerdict) RuleName() string { return string(v.Rule.Name) }

// AdvisoryKind names the advisory that matched, or "" when none did.
func (v ShellVerdict) AdvisoryKind() string { return string(v.Kind) }

// denyRuleName identifies WHICH guard rule refused a command, the deny arm's
// counterpart to hint.MarkerKind. Deny prose is for the reader; the rule is what a
// test compares, so rewording a reason never churns a test.
type denyRuleName string

const (
	denyRuleNotesAuthor       denyRuleName = "notes-author"
	denyRuleAgentSignOff      denyRuleName = "agent-sign-off"
	denyRuleHookImpersonation denyRuleName = "hook-impersonation"
	denyRuleSedInPlace        denyRuleName = "sed-in-place"
	denyRuleBusyWait          denyRuleName = "busy-wait"
	denyRuleProcessPoll       denyRuleName = "process-poll"
	denyRuleMergeSideCheckout denyRuleName = "merge-side-checkout"
	denyRuleInterpreterScript denyRuleName = "interpreter-script"
	denyRuleRawTool           denyRuleName = "raw-tool"
	denyRuleThrowawayCopy     denyRuleName = "throwaway-copy"
	denyRuleSiblingCheckout   denyRuleName = "sibling-checkout"
	denyRuleOutputPipe        denyRuleName = "output-pipe"
	denyRuleOutputRedirect    denyRuleName = "output-redirect"
	denyRuleWholeTree         denyRuleName = "whole-tree"
	denyRuleSharedStash       denyRuleName = "shared-stash"
	denyRuleWorktreeRemove    denyRuleName = "worktree-remove"
	denyRuleInlineAlias       denyRuleName = "inline-alias"
	denyRuleStageAll          denyRuleName = "stage-all"
	denyRuleCacheDirWrite     denyRuleName = "cache-dir-write"
	denyRuleCacheClear        denyRuleName = "cache-clear"
	denyRuleSymbolSearch      denyRuleName = "symbol-search"
	denyRuleSearchTranslation denyRuleName = "search-translation"
	denyRuleReadNavigation    denyRuleName = "read-navigation"
	denyRuleGrepReader        denyRuleName = "grep-reader"
	denyRuleExitStatusEcho    denyRuleName = "exit-status-echo"
	denyRuleChainedRun        denyRuleName = "chained-run"
	denyRuleMagusTimeout      denyRuleName = "magus-timeout"
	denyRuleCredentialVerb    denyRuleName = "credential-verb" //nolint:gosec // a rule's name, not a credential

	denyRuleBacktickSubstitution denyRuleName = "backtick-substitution"
	denyRuleFilterWithoutInput   denyRuleName = "filter-without-input"

	denyRuleInterpreterRewrite denyRuleName = "interpreter-rewrite"
	denyRuleConflictRewrite    denyRuleName = "conflict-rewrite"
	denyRuleUnknownEnv         denyRuleName = "unknown-env"
	denyRuleUnknownMagusArgv   denyRuleName = "unknown-magus-argv"

	// Not shell rules: one fires on a SPAWN and one on a FILE WRITE, and neither reaches a
	// shell parser. They live in this block because denyRuleName is the one namespace every
	// verdict's Rule field is drawn from, and the catalog test reads this block to find what
	// must be documented. See internal/guard/spawn.go and internal/guard/buzz.go.
	denySpawnUnbriefed   denyRuleName = "spawn-before-skill"
	denyBuzzUnbriefed    denyRuleName = "buzz-before-skill"
	denyRuleBriefCommand denyRuleName = "spawn-command"
	// A stopping reply that hands the person shell work in steps; see
	// internal/guard/handed.go.
	denyRuleReplyBlocks denyRuleName = "reply-blocks"
	// Any graded call, shell line or write; see internal/guard/architecture.go.
	denyArchitectureUnbriefed denyRuleName = "architecture-before-skill"
	// A graded call that picks magus `ci` or the host's CI/CD while the person's
	// bare word "ci" is still unresolved; see internal/guard/ambiguous_ci_word.go.
	denyRuleAmbiguousCIWord denyRuleName = "ambiguous-ci-word"
	// A write turning vcs off, which removes the guard's approval authority; see
	// internal/guard/write.go.
	denyRuleVCSOffSwitch denyRuleName = "vcs-off-switch"
	// An edit landing in a declaration another live lease claims; see
	// internal/guard/claim.go.
	denyRuleClaimedDeclaration denyRuleName = "claimed-declaration"
	// Upgraded from the push-gate ADVISORY when the run log proves no green gate covers
	// this commit; see internal/guard/push.go.
	denyRulePushUnverified denyRuleName = "push-unverified"
	// Both kinds of call, like cache-dir-write: a file write and a shell line; see
	// internal/guard/credential.go.
	denyRuleTokenState denyRuleName = "token-state"
	// The acting lease's boundaries, as the job store declares them; see
	// internal/guard/lease.go and internal/guard/write.go.
	denyRuleLeaseUndeclared denyRuleName = "lease-undeclared"
	denyRuleLeaseAuthority  denyRuleName = "lease-authority"
	denyRuleLeaseWrite      denyRuleName = "lease-write"
	denyRuleLeaseGate       denyRuleName = "lease-gate"
	denyRuleLeaseVCS        denyRuleName = "lease-vcs"
	denyRuleLeaseRebind     denyRuleName = "lease-rebind"
	denyRuleLeaseHarness    denyRuleName = "lease-harness"
	denyRuleFocusRead       denyRuleName = "focus-read"
	// A row carrying members this build does not declare; see internal/guard/row_unknown.go.
	denyRuleLeaseRowUnknown denyRuleName = "lease-row-unknown"
	// A whole-file rewrite a magus verb makes that no lease would grade;
	// see judgeEdit.
	denyRuleEditUngraded   denyRuleName = "edit-ungraded"
	denyRuleAgentAuthoring denyRuleName = "agent-authoring"
	// `magus job grant` reaching the hook; see internal/guard/grant.go.
	denyRuleGrantIsAPersons denyRuleName = "grant-is-a-persons"
	// The refusing arm of hook-wiring; see internal/guard/wiring.go.
	denyRuleHookWiringWrite denyRuleName = "hook-wiring-write"
)

// denyRule is the rule plus what it fired on, so a rule that renders a verb or a
// resolved argv is still compared exactly rather than by substring.
type denyRule struct {
	Name denyRuleName
	Arg  string // the op, verb, or resolved argv; empty when the rule takes none
}

// cmdPos anchors a pattern to a COMMAND position (line start or just after a
// shell separator), so a pattern cannot match its own name appearing as text.
// `go test` and `git add -A` show up constantly in test data and commit messages.
//
// Deliberately NOT applied to the whole-tree VCS patterns: those deny work that
// cannot be recovered, so a rare false positive there is the safe direction.
//
// A separator preceded by a BACKSLASH is an escape inside a quoted argument, not
// a separator (commonly a grep alternation). RE2 has no lookbehind, so the
// preceding char is consumed by a negated class; `^` keeps the start-of-string
// case.
const cmdPos = `(?:^|[^\\][;&|(]\s*|\s&&\s*|\s\|\|\s*|` + "`" + `)\s*`

// gitOpts is `git` and the global options before its subcommand, each flag optionally
// followed by one value word, so a fallback pattern reads `git -C . stash` as `git stash`.
// It is the text counterpart of parseGit, looser in the safe direction.
const gitOpts = `git(?:\s+-\S+(?:\s+[^\s-]\S*)?)*\s+`

// chainedRunRe matches a second `magus run` sequenced after another on a line that does
// not parse, where readRunChain cannot answer. A pipe is not a sequence: it is the remedy.
//
// `affected` counts as a second one: the gate runs the whole pipeline over everything the diff
// reaches, so building a project immediately before it is asking for the same work twice. That
// spelling slipped past the first version of this rule, which only looked for `run`, and the
// author of the rule then made exactly that mistake within the hour.
var chainedRunRe = regexp.MustCompile(
	cmdPos + `(?:\./)?magus\s+(?:run|affected)\s[^;&|]*(?:;|&&?|\|\|)\s*(?:\./)?magus\s+(?:run|affected)\s`)

// runStage is one `magus run` or `magus affected` invocation read off a chained line.
type runStage struct {
	argv     []string // binary first, as typed
	verb     string
	target   string
	projects []string
	at       []int    // where each project sits in argv
	flags    []string // every flag name given before `--`, dashes and value stripped
	root     string   // the --root or -C value, "" for the cwd's workspace
}

// runStageFlags are the flag sets a stage's own flags are read against, so a value flag
// never reads its value as a project.
var runStageFlags = sync.OnceValue(func() map[string]*flag.FlagSet {
	run := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.BindRun(run)
	run.String(flags.FlagRunSkip, "", "")
	affected := flag.NewFlagSet("affected", flag.ContinueOnError)
	flags.BindAffected(affected)
	return map[string]*flag.FlagSet{"run": run, "affected": affected}
})

// stageFlagTakesValue reports whether flag name consumes the next word in verb's argv.
// A name neither set knows is read as boolean, which fails toward a misread project and
// so toward the advisory.
func stageFlagTakesValue(verb, name string) bool {
	f := runStageFlags()[verb].Lookup(name)
	if f == nil {
		takes, _ := MagusFlagTakesValue(name)
		return takes
	}
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return !ok || !b.IsBoolFlag()
}

// readRunStage reads c as a magus run or affected invocation, false for anything else.
func readRunStage(c hint.Invocation) (runStage, bool) {
	if !isMagusInvocation(c) {
		return runStage{}, false
	}
	s := runStage{argv: append([]string{c.Name}, c.Args...)}
	for i := 0; i < len(c.Args); i++ {
		a := c.Args[i]
		if a == "--" {
			break
		}
		if a == "" || a == "-" || a[0] != '-' {
			switch {
			case s.verb == "" && (a == "run" || a == "affected"):
				s.verb = a
			case s.verb == "":
				return runStage{}, false
			case s.target == "":
				s.target = a
			default:
				s.projects = append(s.projects, a)
				s.at = append(s.at, i+1)
			}
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		s.flags = append(s.flags, name)
		takes, _ := MagusFlagTakesValue(name)
		if s.verb != "" {
			takes = stageFlagTakesValue(s.verb, name)
		}
		if takes && !hasValue && i+1 < len(c.Args) {
			i++
			value = c.Args[i]
		}
		if name == "root" || name == "C" {
			s.root = value
		}
	}
	return s, s.verb != "" && s.target != ""
}

// runChain is a shell line read as magus stages. sequenced is a `&&` or `;` between two
// of them; breaks is why a pipe of the same stages would not do what the line does, ""
// when it would.
type runChain struct {
	stages    []runStage
	sequenced bool
	breaks    string
}

// readRunChain reads a line built only from magus run/affected stages joined by `&&`,
// `;` or a pipe. ok is false for a line that does not parse or holds fewer than two
// stages. A line holding anything else keeps its stages and says why in breaks.
func readRunChain(command string, d Dialect) (runChain, bool) {
	f, err := parseFile(command, d)
	if err != nil {
		return runChain{}, false
	}
	var ch runChain
	runs := 0
	var walk func(s *syntax.Stmt)
	walk = func(s *syntax.Stmt) {
		if s.Background || s.Negated || len(s.Redirs) > 0 {
			ch.breakWith("a redirect, `&` or `!` on the line")
		}
		switch c := s.Cmd.(type) {
		case *syntax.BinaryCmd:
			switch c.Op {
			case syntax.AndStmt:
				ch.sequenced = true
			case syntax.OrStmt:
				ch.sequenced = true
				ch.breakWith("`||` runs the next stage only when one FAILS")
			}
			walk(c.X)
			walk(c.Y)
		case *syntax.CallExpr:
			stage, ok := readRunStage(literalInvocation(c))
			if ok {
				ch.stages = append(ch.stages, stage)
			} else {
				ch.breakWith("a command other than a plain magus run on the line")
			}
			if words := literalWords(c.Args); ok || len(words) > 0 && isRunStage(words) {
				runs++
			}
		default:
			ch.breakWith("a compound command on the line")
		}
	}
	for i, s := range f.Stmts {
		if i > 0 {
			ch.sequenced = true
		}
		walk(s)
	}
	if runs < 2 {
		return runChain{}, false
	}
	if ch.breaks == "" {
		ch.breaks = pipeBreaks(ch.stages)
	}
	return ch, true
}

// isRunStage reports a magus run or affected call however its words expand, so a stage
// the chain cannot render back still counts toward the chain.
func isRunStage(words []string) bool {
	_, ok := readRunStage(hint.Invocation{Name: words[0], Args: words[1:]})
	return ok
}

// literalInvocation is c as the argv it runs, or an empty one when an assignment prefix or
// an expansion means the stage cannot be rendered back exactly.
func literalInvocation(c *syntax.CallExpr) hint.Invocation {
	if len(c.Assigns) > 0 || len(c.Args) == 0 {
		return hint.Invocation{}
	}
	words := make([]string, 0, len(c.Args))
	for _, w := range c.Args {
		word, ok := literalArg(w.Parts)
		if !ok {
			return hint.Invocation{}
		}
		words = append(words, word)
	}
	return hint.Invocation{Name: words[0], Args: words[1:]}
}

func (ch *runChain) breakWith(why string) {
	if ch.breaks == "" {
		ch.breaks = why
	}
}

// pipeStdioFlags change what a stage reads from stdin or writes to stdout, or stop it
// taking the project locks a pipe orders stages by.
var pipeStdioFlags = []string{
	flags.FlagRunStdin, flags.FlagRunStep, flags.FlagRunDetach, flags.FlagRunGraph,
	"plan", "impact", "explain", "bisect", "dry-run", "h", "help",
}

// pipesProveStages is whether this platform proves who writes a pipe. Windows cannot, so
// its stages meet as strangers: no ordering, no fail-fast.
var pipesProveStages = runtime.GOOS != "windows"

// pipeBreaks names what a pipe of stages would do differently from running them one
// after another, or "" when nothing.
func pipeBreaks(stages []runStage) string {
	if !pipesProveStages {
		return "this platform cannot prove a pipe's upstream, so a pipe would neither order nor stop the stages"
	}
	first := stages[0]
	for i, s := range stages {
		last := i == len(stages)-1
		switch {
		case s.argv[0] != first.argv[0] || s.root != first.root:
			return "the stages run different magus binaries or workspaces, which a pipe cannot prove to each other"
		case s.target == "ls":
			return "`run ls` takes no locks, so a pipe would not wait on it"
		case slices.ContainsFunc(s.flags, func(f string) bool { return slices.Contains(pipeStdioFlags, f) }):
			return "a stage's flags read stdin, write elsewhere or take no locks"
		case !last && slices.ContainsFunc(s.flags, func(f string) bool { return f == "o" || f == "output" || f == "tee" }):
			return "an upstream stage's -o output would feed the next stage instead of the terminal"
		case i > 0 && s.verb == "run" && len(s.projects) == 0:
			return "a downstream run naming no projects would inherit the upstream's projects in a pipe"
		case i > 0 && s.verb == "affected":
			return "a downstream `affected` reads its projects from the diff before the upstream's writes land"
		}
	}
	return ""
}

// relinkingStage is the binary a stage before the last replaces, by its target's declared
// relinks, "" when none declares one, and the note declaredPolicies gave. Every stage of a
// pipe starts at once, so a stage after one would run the binary it replaces.
func relinkingStage(ctx context.Context, deps Dependencies, stages []runStage) (binary, note string) {
	root := deps.scope.root
	if root == "" {
		return "", ""
	}
	ix, note, ok := declaredPolicies(ctx, deps, root, lazyWorkspace(ctx, deps, root))
	if !ok {
		return "", note
	}
	for _, s := range stages[:len(stages)-1] {
		r := targetRun{verb: s.verb, target: s.target, projects: s.projects}
		if runRelinks(ix, r) {
			pol, _ := runPolicy(ix, r)
			return pol.Relinks, note
		}
	}
	return "", note
}

// chainedRunVerdict judges magus runs sequenced with `&&` or `;`. The same target on
// several projects is refused toward the one invocation naming them all, any other chain
// toward the pipe of its stages. A chain the pipe would change keeps the advisory and
// says why. ok is false for a line that sequences fewer than two magus runs.
func chainedRunVerdict(deps Dependencies, command string, d Dialect) (ShellVerdict, bool) {
	ch, parsed := readRunChain(command, d)
	if !parsed {
		if chainedRunRe.MatchString(command) {
			return ShellVerdict{Context: adviseChainedRun, Why: adviseChainedRunWhy, Rule: denyRule{Name: denyRuleChainedRun}}, true
		}
		return ShellVerdict{}, false
	}
	if !ch.sequenced {
		return ShellVerdict{}, false
	}
	why := ch.breaks
	if why == "" {
		binary, note := relinkingStage(context.Background(), deps, ch.stages)
		if binary != "" {
			why = fmt.Sprintf("a pipe starts every stage at once, so a stage after one that relinks %s would run the binary it replaces", binary)
			if note != "" {
				why += ". " + strings.TrimSuffix(note, ".")
			}
		}
	}
	if why != "" {
		said := advice{Say: adviseChainedRun, Why: adviseChainedRunWhy}
		if argv, ok := combinedStage(ch.stages); ok {
			render := func(args []string) string {
				return hint.NextForDenyRemedy(string(denyRuleChainedRun), args, "").Run
			}
			said = splitRunAdvice(render(ch.stages[0].argv), render(ch.stages[1].argv), render(argv))
		}
		return ShellVerdict{Context: said.Say, Why: fmt.Sprintf("Not refused, because %s.\n%s", why, said.Why), Rule: denyRule{Name: denyRuleChainedRun}}, true
	}
	stages := make([][]string, len(ch.stages))
	for i, s := range ch.stages {
		stages[i] = s.argv
	}
	pipe := hint.NextForDenyRemedyPipeline(string(denyRuleChainedRun), stages, "a pipe orders stages whose projects overlap and exits with the first that fails.")
	more := chainedRunComposeNote
	// The pipe is served even here: it keeps the order the chain chose, and one call
	// orders projects only by their declared edges.
	if argv, ok := combinedStage(ch.stages); ok {
		more = fmt.Sprintf("One call runs the same target on all of them when their order does not matter: `%s`.", hint.NextForDenyRemedy(string(denyRuleChainedRun), argv, "").Run)
	}
	return ShellVerdict{
		Deny: fmt.Sprintf("magus runs chained with `&&` or `;` run one at a time; pipe them: `%s`.", pipe.Run),
		Why:  fmt.Sprintf("%s\n%s", chainedRunPipeNote, more),
		Rule: denyRule{Name: denyRuleChainedRun},
	}.withRemedy("magus runs chained with `&&` or `;` run one at a time; pipe them instead.", pipe), true
}

// combinedStage is the one invocation that covers a chain of the same target on several
// project sets: every stage alike but for its projects, each naming some. Its argv is the
// first stage's with every stage's projects where its own were.
func combinedStage(stages []runStage) ([]string, bool) {
	if len(stages) < 2 {
		return nil, false
	}
	first := stages[0]
	shape := func(s runStage) []string {
		out := slices.Clone(s.argv)
		for i := len(s.at) - 1; i >= 0; i-- {
			out = slices.Delete(out, s.at[i], s.at[i]+1)
		}
		return out
	}
	projects := slices.Clone(first.projects)
	for _, s := range stages {
		if len(s.projects) == 0 || !slices.Equal(shape(s), shape(first)) {
			return nil, false
		}
		projects = mergeProjects(projects, s.projects)
	}
	return slices.Insert(shape(first), first.at[0], projects...), true
}

// toolMatch is one command spell operation Magus can run on the caller's
// behalf. It is derived from the registered spell catalog, never a hand-kept
// list in the guard: adding a spell operation automatically teaches the hook
// which raw command it replaces.
type toolMatch struct {
	spell     string
	operation string
	// rewrites reports that the rendering matched was the rw one, so the verdict can
	// name the charm that makes the write legal instead of routing to a target that
	// would refuse to do it.
	rewrites bool
	// exact reports that the op runs what was typed: the bare subcommand, or the op's
	// own arguments. Arguments forwarded after `--` are appended to the op's, so any
	// other spelling has no exact magus form.
	exact bool
}

// textFilters are the shell commands whose purpose is to trim, slice, or
// search text. Piping magus into one is always a missing output flag.
//
// `jq` and `magus` are deliberately absent. Both consume a CONTRACT rather than
// scraping a layout (`jq` over `-o json`, and magus-into-magus over `--stdin`),
// which is composition, the opposite of the antipattern. `tee` is absent too: it
// duplicates a stream without trimming it.
var textFilters = map[string]bool{
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true,
	"head": true, "tail": true, "awk": true, "sed": true, "tr": true,
	"cut": true, "sort": true, "uniq": true, "wc": true, "column": true,
}

// magusPipedToFilter reports a magus command whose output is being trimmed by a
// shell text filter. Denied rather than advised, but for a graph read: as an advisory it fired
// repeatedly and was read straight past, the same trained-reflex result the
// raw-tool advisory produced.
//
// `magus query output <ref>` is the ONE exemption: it returns a raw captured
// log with no schema for magus to project, so searching it is a real need. Every
// other verb emits a structured record that -o shapes exactly.
// It returns the magus VERB and the FILTER rather than a bool, for the reason
// firstRawToolDenied gives below: a reader told only that a pipe was denied has to work
// out which half offended and what to do instead, and a correction becomes a hunt. The
// verb lets the message name the command in front of them; the filter says what they were
// actually trying to do, which is what decides the answer. `| head` wants less output and
// `| grep` wants fewer rows, and those are different levers.
//
// A read-only graph verb (graphReadVerbs) is reported apart, as read, for an advisory:
// its pipe loses no failure, and refusing it sent the reader to a text search instead.
// read is set only when no other pipe on the line matched.
func magusPipedToFilter(command string, d Dialect) (denied, read pipedMagus) {
	f, err := parseFile(command, d)
	if err != nil {
		return pipedMagus{}, pipedMagus{}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		if denied.ok {
			return false
		}
		pipe, isPipe := n.(*syntax.BinaryCmd)
		if !isPipe || pipe.Op != syntax.Pipe {
			return true
		}
		left := lastOfPipeline(pipe.X, d)
		if !trimmableMagus(left) {
			return true
		}
		filter, isFilter := firstTextFilter(firstOfPipeline(pipe.Y, d))
		if !isFilter {
			return true
		}
		match := pipedMagus{verb: magusVerb(left), filter: filter.Name, filterArgs: filter.Args, ok: true}
		if i := slices.IndexFunc(left, isMagusInvocation); i >= 0 {
			match.bin, match.args = left[i].Name, left[i].Args
		}
		if !graphReadOnly(left) {
			denied = match
		} else if !read.ok {
			read = match
		}
		return true
	})
	if denied.ok {
		return denied, pipedMagus{}
	}
	return pipedMagus{}, read
}

// pipedMagus is one magus invocation piped into a text filter: the verb and the filter
// for the message's lead, both argvs for the rewrite, which is only exact when it reads
// the noun, the flags and the count the reader typed.
type pipedMagus struct {
	verb, filter     string
	bin              string
	args, filterArgs []string
	ok               bool
}

// graphReadVerbs are the verbs that read the knowledge graph and change nothing. Measured
// 2026-09-26: 819 output-pipe denies landed on these, and the refused agent went back to
// `grep -rn`, which answers with less than the piped graph read it was denied.
var graphReadVerbs = map[string]bool{"refs": true, "query": true, "explain": true, "describe": true}

// renamesSymbol reports `refs --rename` without the global `--dry-run` (or its `-u`
// short form), the one graph verb that writes.
func renamesSymbol(args []string) bool {
	return namesRename(args) && !magusFlag(args, "dry-run", "u")
}

// authoringInvocation admits reads and the operations that grade their effects separately.
func authoringInvocation(call hint.Invocation, dynamic bool) bool {
	if readOnlyInvocation(call, dynamic, magusReadOnly) {
		return true
	}
	if dynamic {
		return false
	}
	if isPush(call) {
		return true
	}
	switch call.Name {
	case "gh":
		// Both write only to GitHub; --body-file reads its path.
		return slices.Contains([]string{"edit", "comment"}, ghPullRequestVerb(call))
	case "git":
		g := parseGit(call.Args)
		return !g.opaque && (slices.Contains([]string{"add", "commit"}, g.sub) || objectOnlyGit(g) || switchKeepsWork(g.sub, g.rest) || fastForwardKeepsWork(g.sub, g.rest))
	case "magus":
		words := magusSubcommandWords(call.Args)
		if len(words) == 0 {
			return false
		}
		// `refs --rename` grades each file it rewrites through judgeEdit.
		switch words[0] {
		case "run", "affected", "buzz", "refs":
			return true
		case "job":
			return len(words) > 1 && (words[1] != "exec" || !slices.Contains(words, "--"))
		case "session":
			return len(words) > 1 && (words[1] == "checkpoint" || len(words) > 2 && words[1] == "attention" && words[2] == "answer")
		case "graph":
			// It writes only magus's own index, and a stale-index refusal names it as the fix.
			return len(words) > 1 && words[1] == "build"
		case "spell":
			// measureLineWrites judges where it writes, by spellPullPlace.
			return len(words) > 1 && words[1] == "pull"
		}
	}
	return false
}

func namesRename(args []string) bool {
	return magusFlag(args, flags.FlagRefsRename)
}

// buzzGradedWriterRe finds the fs members std/fs.go asks the edit judge about.
var buzzGradedWriterRe = regexp.MustCompile(`\bfs\\(?:writeFileAtomic|writeFile|writeLines|appendFile|copyFile|copyDir)\s*\(`)

// denyUngradedRewrite refuses a bound caller a rewrite no lease would grade.
// A hook shares no environment with the process and rewrites no command.
// So the line names the claim. A person's terminal never reaches this hook.
func denyUngradedRewrite(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	// A forking row has no record yet: `job exec` writes its holder's.
	if actingLease == "" || pendingRowID(ctx) == actingLease {
		return denial{}
	}
	d := effectiveDialect(deps.ShellDialect)
	f, err := parseFile(command, d)
	if err != nil {
		return denial{}
	}
	at := hookLocation(ctx, deps)
	// A checkout record outranks any claim, so it grades the process already.
	if record, _ := jobs.ActingLease(at.jobs(), ""); record != "" {
		return denial{}
	}
	if cmp.Or(lineBaggageLease(f), recorder.LeaseFromEnv()) == actingLease {
		return denial{}
	}
	var heredoc strings.Builder
	syntax.Walk(f, func(n syntax.Node) bool {
		if st, ok := n.(*syntax.Stmt); ok {
			heredoc.WriteString(heredocText(st))
		}
		return true
	})
	calls, ok := locateCalls(command, d, cmp.Or(deps.callDir, at.dir, at.workspace), isMagusInvocation, false)
	hook, placement := checkoutHook(at.workspace), readPlacementScript(ctx, at.workspace)
	if !ok || !slices.ContainsFunc(calls, func(c locatedCall) bool { return rewritesThroughGrader(c, heredoc.String(), hook, placement) }) {
		return denial{}
	}
	if _, live := actingLiveLease(ctx, deps, actingLease); !live {
		return denial{}
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: lease %s would not grade what `%s` rewrites; start the line with `export %s=%s;`.",
			actingLease, elideCommand(command), envHookLease, actingLease),
		Why: "The process cannot see your session. A hook shares no environment with the process it lets run, and the guard rewrites no command, so the line carries the claim. " +
			"The process then grades each file against the lease's row, a dry run included.",
	}
}

// rewritesThroughGrader reports a magus call that reaches judgeEdit itself.
// A dry-run rename counts, since it grades the same files.
// An unreadable program or an imported write reads as no rewrite.
// The bootstrap scripts are recovery lines: they take no assignment.
func rewritesThroughGrader(c locatedCall, heredoc, hook, placement string) bool {
	args := withoutRelocation(c.inv.Args)
	if magusHelpRequest(args) {
		return false
	}
	words := magusSubcommandWords(args)
	switch {
	case len(words) == 0:
		return false
	case words[0] == "refs":
		return namesRename(args)
	case words[0] != "buzz":
		return false
	}
	if script, ok := inlineBuzz(args, heredoc); ok {
		return buzzGradedWriterRe.MatchString(script)
	}
	file, ok := buzzScriptFile(args)
	if !ok || file == placement || jobs.RunsCheckoutHook(file, hook) {
		return false
	}
	if dir, placed := magusCallDir(c); placed && !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	script, ok := readScript(file)
	return ok && buzzGradedWriterRe.MatchString(script)
}

// judgeEdit judges a whole-file rewrite a magus verb makes itself, exactly as the host edit
// hook judges the same edit. The process has no agent attribution, so it acts
// under the lease its checkout record or claim names. A lease merely held
// there is never inferred. An unreadable store is a deny.
// dryRun judges as [Request.DryRun] does.
func judgeEdit(ctx context.Context, deps Dependencies, root, rel string, before, after []byte, dryRun bool) verdict.Judgment {
	envelope, _ := codecjson.Marshal(map[string]any{
		"cwd": root,
		"tool_input": map[string]any{
			"file_path":  filepath.Join(root, filepath.FromSlash(rel)),
			"old_string": string(before),
			"new_string": string(after),
		},
	})
	at := hookLocation(withHookContext(ctx, deps, root), deps)
	ungraded := func(say, why string) verdict.Judgment {
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny,
			Rule: string(denyRuleEditUngraded), Reason: denial{Say: say, Why: why}.full()}
	}
	if _, err := leaseRows(ctx, at); err != nil {
		return ungraded(fmt.Sprintf("magus workspace: the lease store did not read (%v), so this edit is refused.", err),
			"An unread store hides the leases that would grade the edit.")
	}
	lease, from := jobs.RunLease(ctx, at.jobs())
	v := Judge(ctx, deps, Request{Input: string(envelope), DryRun: dryRun, Lease: lease})
	if lease != "" && v.Lease == lease {
		v.LeaseFrom = string(from)
	}
	return v
}

// EditGrade says how GradeEdit grades one rewrite.
type EditGrade struct {
	// DryRun judges as [Request.DryRun] does.
	DryRun bool
	// InRun passes a declared output:
	// a target run is how one gets made.
	InRun bool
}

// GradeEdit grades a whole-file rewrite of rel in ws
// that a magus process makes itself.
// It refuses a declared output, then asks judgeEdit.
// rule and reason are empty on a pass;
// a declared output is refused with no rule.
func GradeEdit(ctx context.Context, deps Dependencies, ws types.WorkspaceRepository, rel string, before, after []byte, o EditGrade) (rule, reason string) {
	output, reason := declaredOutput(ctx, ws, rel)
	switch {
	case output && o.InRun:
		return "", ""
	case reason != "":
		return "", reason
	}
	v := judgeEdit(ctx, deps, ws.Root(), rel, before, after, o.DryRun)
	switch v.Decision {
	case verdict.Deny, verdict.Ask:
		return v.Rule, strings.TrimSpace(v.Reason)
	case "", verdict.Defer, verdict.Advise:
		return "", ""
	}
	return v.Rule, fmt.Sprintf("cannot grade edit: unknown decision %q", v.Decision)
}

// declaredOutput reports a path the workspace declares as an output,
// with the reason a hand edit of it is refused.
// A failed classification refuses too:
// an unknown role is no license to hand-edit.
func declaredOutput(ctx context.Context, ws types.WorkspaceRepository, path string) (bool, string) {
	const unclassified = "could not classify it against the workspace's declarations"
	entries, err := ws.ClassifyFiles(ctx, []string{path})
	switch {
	case err != nil:
		return false, fmt.Sprintf("%s: %v", unclassified, err)
	case len(entries) != 1:
		return false, fmt.Sprintf("%s: it gave %d answers, not 1", unclassified, len(entries))
	}
	e := entries[0]
	if e.Role != diff.RoleOutput {
		return false, ""
	}
	var by []string
	for _, c := range e.Claims {
		if c.Role == diff.RoleOutput {
			by = append(by, strings.TrimSuffix(fmt.Sprintf("%s:%s", c.Project, c.Target), ":"))
		}
	}
	return true, fmt.Sprintf("a declared output of %s: change its source and regenerate it", strings.Join(by, ", "))
}

// graphReadOnly reports a pipeline stage whose every magus invocation is a graph read.
func graphReadOnly(cmds []hint.Invocation) bool {
	saw := false
	for _, c := range cmds {
		if !isMagusInvocation(c) {
			continue
		}
		if !graphReadVerbs[magusSubcommand(c.Args)] || renamesSymbol(c.Args) {
			return false
		}
		saw = true
	}
	return saw
}

// firstTextFilter is the filter the output was piped into.
func firstTextFilter(cmds []hint.Invocation) (hint.Invocation, bool) {
	for _, c := range cmds {
		if textFilters[c.Name] {
			return c, true
		}
	}
	return hint.Invocation{}, false
}

// magusVerb is the subcommand path a magus invocation names, at most two words
// ("agent install", "affected ci"), so a message can quote the command the reader ran
// rather than the word "magus".
func magusVerb(cmds []hint.Invocation) string {
	for _, c := range cmds {
		if !strings.HasSuffix(c.Name, "magus") {
			continue
		}
		var words []string
		for _, a := range c.Args {
			if strings.HasPrefix(a, "-") {
				break
			}
			if words = append(words, a); len(words) == 2 {
				break
			}
		}
		return strings.Join(words, " ")
	}
	return ""
}

// magusRedirected reports a magus command whose output ends up in a file, or whose
// stdout, or a run's stderr, ends up in /dev/null.
//
// Denied for the pipe rule's reason. `--silent > /dev/null 2>&1` is the worst
// case: silent mode stays quiet UNTIL something fails, then prints the likely
// diagnostics and the full-log path, and the redirect discards exactly that.
//
// It judges where each stream ENDS, not whether a redirect appears. `2>&1` alone
// moves stderr onto a console stdout, where both still reach the reader, and a
// `2>/dev/null` on a verb that does no run work drops at most an error line the
// exit status also reports. A run's failure block (cause, output ref, reproduce
// line) is written to stderr, so discarding a run's stderr is refused.
//
// `magus query output <ref>` is exempt, as with the pipe rule. Note --tee is NOT
// the escape hatch a reader might assume (it mirrors STRUCTURED output only),
// so the message points at the persisted log instead.
// It returns the magus VERB and the redirect DESTINATION for the reason the pipe rule
// returns its filter: what the redirect was aiming at is what decides the answer.
// `> /dev/null` wants silence, a named file wants the output kept, and magus has a
// different lever for each.
func magusRedirected(command string, d Dialect) (verb, dest string, ok bool) {
	r := magusRedirect(command, d)
	return r.verb, r.dest, r.ok
}

// redirectedMagus is one magus invocation whose output a redirect loses: the verb and
// destination for the message, the argv and which stream for the remedy.
type redirectedMagus struct {
	verb, dest string
	// file is the redirect's literal target, "" when the shell computes it.
	file string
	bin  string
	args []string
	// stdout is set when the lost stream is stdout, the only one --tee can keep.
	stdout bool
	ok     bool
}

func magusRedirect(command string, d Dialect) (found redirectedMagus) {
	f, err := parseFile(command, d)
	if err != nil {
		return redirectedMagus{}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		if found.ok {
			return false
		}
		stmt, isStmt := n.(*syntax.Stmt)
		if !isStmt || len(stmt.Redirs) == 0 || !trimmableMagus(stmtCommands(stmt, d)) {
			return true
		}
		cmds := stmtCommands(stmt, d)
		if r := discardingRedirect(stmt.Redirs, magusDoesRunWork(cmds)); r != nil {
			found = redirectedMagus{verb: magusVerb(cmds), dest: redirectTarget(r), file: redirectWord(r), stdout: redirectFd(r) == "1", ok: true}
			if i := slices.IndexFunc(cmds, isMagusInvocation); i >= 0 {
				found.bin, found.args = cmds[i].Name, cmds[i].Args
			}
			return false
		}
		return true
	})
	return found
}

// streamEnd is where one output stream lands once every redirect has applied.
type streamEnd struct {
	sink sinkKind
	// by is the redirect that sent the stream there, for the message to quote.
	by *syntax.Redirect
}

type sinkKind int

const (
	sinkConsole sinkKind = iota
	sinkNull
	sinkFile
)

// discardingRedirect replays a statement's redirects over stdout and stderr and returns
// the one that loses output: either stream landing in a file, stdout landing in
// /dev/null, or stderr landing there on a command doing run work. nil when both streams
// still reach the console, which is what `2>&1` alone, `1>&2` and `2>/dev/null` on a
// read verb leave.
func discardingRedirect(redirs []*syntax.Redirect, runWork bool) *syntax.Redirect {
	fds := map[string]streamEnd{"1": {}, "2": {}}
	for _, r := range redirs {
		if !writesToFile(r.Op) {
			continue
		}
		target := redirectWord(r)
		switch r.Op {
		case syntax.RdrAll, syntax.AppAll, syntax.RdrAllClob, syntax.AppAllClob:
			end := streamEnd{sink: classifySink(target), by: r}
			fds["1"], fds["2"] = end, end
			continue
		case syntax.DplOut:
			// `>&2` duplicates a descriptor; `>&file` is bash's spelling of `&>file`.
			if src, isFd := fds[target]; isFd {
				fds[redirectFd(r)] = src
				continue
			}
			if target == "-" {
				fds[redirectFd(r)] = streamEnd{sink: sinkNull, by: r}
				continue
			}
			if r.N == nil {
				end := streamEnd{sink: classifySink(target), by: r}
				fds["1"], fds["2"] = end, end
				continue
			}
		}
		fds[redirectFd(r)] = streamEnd{sink: classifySink(target), by: r}
	}
	for _, fd := range []string{"1", "2"} {
		if fds[fd].sink == sinkFile {
			return fds[fd].by
		}
	}
	if fds["1"].sink == sinkNull {
		return fds["1"].by
	}
	if runWork && fds["2"].sink == sinkNull {
		return fds["2"].by
	}
	return nil
}

// redirectFd is the descriptor a redirect writes: its explicit number, else stdout.
func redirectFd(r *syntax.Redirect) string {
	if r.N != nil {
		return r.N.Value
	}
	return "1"
}

// redirectWord is a redirect's literal target, or "" when it is computed.
func redirectWord(r *syntax.Redirect) string {
	if r.Word == nil {
		return ""
	}
	return r.Word.Lit()
}

// classifySink classifies a redirect target. A computed target is a file: it names somewhere
// that is not the console, and the guard cannot see where.
func classifySink(target string) sinkKind {
	switch target {
	case "/dev/null":
		return sinkNull
	case "/dev/stdout", "/dev/stderr", "/dev/tty":
		return sinkConsole
	}
	return sinkFile
}

// magusDoesRunWork reports a magus invocation whose verb runs targets, the verbs whose
// failure block is written to stderr.
func magusDoesRunWork(cmds []hint.Invocation) bool {
	return slices.ContainsFunc(cmds, func(c hint.Invocation) bool {
		return isMagusInvocation(c) && isRunVerb(magusSubcommand(c.Args))
	})
}

// isRunVerb names the verbs that run targets and mint a log per run.
func isRunVerb(verb string) bool {
	return verb == "run" || verb == "affected" || verb == "x"
}

// magusSubcommand is the first word of a magus argv that is not a global flag or its
// value, or "" when a flag it cannot place comes first.
func magusSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			return a
		}
		name, _, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
		takesValue, known := MagusFlagTakesValue(name)
		if !known {
			return ""
		}
		if takesValue && !joined {
			i++
		}
	}
	return ""
}

// redirectTarget names where the output was being sent, for the message to quote. The
// word is the reader's own, so an unprintable or computed target degrades to the operator
// rather than to a guess.
func redirectTarget(r *syntax.Redirect) string {
	op := r.Op.String()
	if r.N != nil {
		op = r.N.Value + op
	}
	if r.Word == nil {
		return op
	}
	return op + r.Word.Lit()
}

// capturePathRe matches the files that hold magus console output verbatim:
// the host's task capture for a backgrounded command (`tasks/<id>.output`) and a
// persisted run log.
//
// It is the same shape the busy-wait rule is pinned against, which polls a
// capture by grepping it.
var capturePathRe = regexp.MustCompile(`(?:^|/)(?:tasks/[^/.]+\.output|\.magus/logs/[0-9a-f]+\.log)$`)

// captureFilterFires reports a text filter aimed at one of those files.
//
// The capture is magus output one step removed, so the pipe rule's reasoning
// reaches it: the filter drops the output ref and the inspect line that sit two
// lines under the `cause:` an agent greps for. Measured twice in one session,
// with nothing on the line the pipe rule could recognize as magus.
//
// It advises rather than refuses: measured 2026-09-26, about three in four denies
// were a search the reader needed, and the refused agent read the whole file
// instead, which is the context cost the rule meant to spare.
//
// `cat <capture>` alone is not a filter and stays allowed, which is why the
// pipeline arm asks what the SOURCE of the pipe named rather than only what each
// command was pointed at.
func captureFilterFires(cmds []hint.Invocation, command string, d Dialect) bool {
	if slices.ContainsFunc(cmds, func(c hint.Invocation) bool {
		return textFilters[c.Name] && namesCapture(c)
	}) {
		return true
	}
	f, err := parseFile(command, d)
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		pipe, ok := n.(*syntax.BinaryCmd)
		if !ok || pipe.Op != syntax.Pipe {
			return true
		}
		if slices.ContainsFunc(lastOfPipeline(pipe.X, d), namesCapture) && isTextFilter(firstOfPipeline(pipe.Y, d)) {
			found = true
		}
		return true
	})
	return found
}

// namesCapture reports whether a command reads a capture: a file operand, never the
// pattern or script a filter takes first. `grep 'global\.output' cmd/` searches for
// text shaped like a capture's name and reads no capture.
func namesCapture(c hint.Invocation) bool {
	return slices.ContainsFunc(fileOperands(c), capturePathRe.MatchString)
}

// fileOperands are the positionals a filter reads as files, by the tool's grammar in
// stdinReaders: flag values are skipped, and so is the leading program (grep's
// pattern, awk's and sed's script) unless a flag supplied it. A tool the table does
// not model yields every positional.
func fileOperands(c hint.Invocation) []string {
	r, modeled := stdinReaders[filepath.Base(c.Name)]
	var out []string
	programFromFlag, done := false, false
	for i := 0; i < len(c.Args); i++ {
		a := c.Args[i]
		switch {
		case done || a == "-" || !strings.HasPrefix(a, "-"):
			out = append(out, a)
			continue
		case a == "--":
			done = true
			continue
		case !modeled:
			continue
		}
		name, _, joined := strings.Cut(a, "=")
		kind := r.kind(name)
		takesNext := !joined && (strings.HasPrefix(a, "--") || len(a) == 2)
		switch kind {
		case flagValue:
			if takesNext {
				i++
			}
		case flagProgram:
			programFromFlag = true
			if takesNext {
				i++
			}
		case flagPair:
			i += 2
		case flagBool, flagOptional, flagSettles, flagUnknown:
			continue
		}
	}
	if modeled && !programFromFlag && r.program > 0 {
		out = out[min(r.program, len(out)):]
	}
	return out
}

// backtickSubstFires reports a backtick command substitution anywhere on the line, or a
// stray backtick that alone keeps it from parsing. Only the parse tells text from a command.
func backtickSubstFires(command string, d Dialect) bool {
	f, err := parseFile(command, d)
	if err != nil {
		_, withoutBackticks := parseFile(strings.ReplaceAll(command, "`", ""), d)
		return strings.Contains(command, "`") && withoutBackticks == nil
	}
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if cs, ok := n.(*syntax.CmdSubst); ok && cs.Backquotes {
			found = true
		}
		return !found
	})
	return found
}

// throwawayDirRe matches a path under a temp root, or any path with a scratchpad
// segment: the places a COPY of a workspace gets made rather than checked out.
var throwawayDirRe = regexp.MustCompile(`^(/private)?/(tmp|var/folders)/|/scratchpad(/|$)`)

// assignmentRe recovers a `NAME=value` made earlier on the same line.
var assignmentRe = regexp.MustCompile(`(?:^|[;&|]\s*|\s)([A-Za-z_]\w*)=("?)([^"'\s;&|]+)`)

// magusCdTargets returns the directories a line relocates to before running
// magus, resolving same-line variable assignments: the observed shape chains a
// whole pipeline onto one, so a literal `cd /tmp/...` would be missed.
//
// Empty when the line does not RUN magus, so a rule built on this cannot fire on
// one that merely names a directory.
//
// Each target is placed where the shell lands, from callDir and the cds before it, with `~`
// and $HOME the home's; one that cannot be placed is left out. Unlike placeMagusCalls it
// keeps a cd inside a conditional: its rules deny on any target, and placement must not guess.
func magusCdTargets(command string, d Dialect, callDir, home string) []string {
	if !mentionsMagusCommand(command, d) {
		return nil
	}
	f, err := parseFile(command, d)
	if err != nil {
		return nil
	}
	vars := map[string]string{}
	for _, m := range assignmentRe.FindAllStringSubmatch(command, -1) {
		vars[m[1]] = m[3]
	}
	var out []string
	cwd := callDir
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || len(call.Args) < 2 || literalWord(call.Args[0].Parts) != "cd" {
			return true
		}
		word := placeableWord(command, call.Args[1])
		if strings.HasPrefix(word, unresolved) {
			if expanded := expandGuardVars(rawWord(command, call.Args[1]), vars); !strings.ContainsAny(expanded, "$`") {
				word = expanded
			}
		}
		dir, ok := placePath(word, cwd, home)
		if !ok {
			cwd = ""
			return true
		}
		cwd = dir
		out = append(out, dir)
		return true
	})
	return out
}

func isCdInvocation(c hint.Invocation) bool {
	return c.Name == "cd" || filepath.Base(c.Name) == "cd"
}

// isMagusInvocation reports a command that runs magus. The base name is compared exactly,
// not by suffix, so `./magus` and an absolute path both count while `notmagus` does not.
func isMagusInvocation(c hint.Invocation) bool {
	return filepath.Base(c.Name) == "magus"
}

// isMagusWork reports a magus invocation that lands on a project: anything but a help request.
func isMagusWork(c hint.Invocation) bool {
	return isMagusInvocation(c) && !magusHelpRequest(c.Args)
}

// rawWord returns a word's SOURCE text, quotes stripped.
//
// The parser renders `$WT` as empty, since its value is unknowable without running
// anything, and that is the one form expandGuardVars can still resolve from a
// same-line assignment. So the raw text is what it needs, not the rendered word.
func rawWord(command string, w *syntax.Word) string {
	start, end := int(w.Pos().Offset()), int(w.End().Offset())
	if start < 0 || end > len(command) || start >= end {
		return ""
	}
	return strings.Trim(command[start:end], `"'`)
}

// magusInThrowawayCopy reports a magus command being run from a COPY of a
// workspace in a temp or scratchpad directory.
//
// Denied because of what it produces: a verdict about a tree nobody will ship. A
// gate that passes in a stale duplicate is worse than no gate. It also splits the
// cache, strands generated files inside the copy, and duplicates spell sources
// (MGS1002).
//
// A genuinely different workspace is `--root <path>`, which keeps one cache.
//
// A temp path announces itself by name, so this rule stays pure. The other
// instance of the same mistake (a sibling checkout of this repository) can only
// be recognized by reading the filesystem, so it lives in internal/guard/checkout.go and
// shares magusCdTargets rather than growing a second cd scanner.
//
// A line whose every magus call is a help request judges no tree, so it passes.
func magusInThrowawayCopy(command string, d Dialect) bool {
	cmds, parsed := ParseCommandsDialect(command, d)
	if parsed && !slices.ContainsFunc(cmds, isMagusWork) {
		return false
	}
	return slices.ContainsFunc(magusCdTargets(command, d, "", userHome()), throwawayDirRe.MatchString)
}

// expandGuardVars substitutes $NAME and ${NAME} from assignments made earlier on
// the same line. Anything it cannot resolve is left as written, so an unknown
// variable fails to match rather than matching everything.
func expandGuardVars(s string, vars map[string]string) string {
	for name, val := range vars {
		s = strings.ReplaceAll(s, fmt.Sprintf("${%s}", name), val)
		s = strings.ReplaceAll(s, "$"+name, val)
	}
	return s
}

// mentionsMagusCommand reports whether the line actually RUNS magus, so the
// throwaway-copy rule cannot fire on a line that merely names a temp path.
func mentionsMagusCommand(command string, d Dialect) bool {
	cmds, parsed := ParseCommandsDialect(command, d)
	if !parsed {
		return false
	}
	return slices.ContainsFunc(cmds, func(c hint.Invocation) bool { return c.Name == "magus" })
}

// trimmableMagus reports a magus invocation whose output the pipe and redirect
// rules should catch: a structured record with a `-o` shape a text filter has no
// business reaching for.
//
// Three exemptions carry the same reasoning: `magus query output <ref>` (a raw
// captured log with no schema to project), `magus refs <pattern> --text` (a
// raw grep replacement whose whole purpose is being piped or redirected), and a
// help request, whose usage text is neither a record nor in any run log. Every
// OTHER refs invocation is a symbol lookup that renders a structured record
// `-o` already shapes, so only the --text spelling is let through.
//
// Both checks go through magusInvokes rather than anchoring on Args[0]/[1]: magus
// accepts its global flags before the verb, and a position anchor missed the exemption
// whenever one was there (`magus --root <dir> query output <ref>`).
func trimmableMagus(cmds []hint.Invocation) bool {
	for _, c := range cmds {
		if c.Name != "magus" {
			continue
		}
		one := []hint.Invocation{c}
		if magusInvokes(one, "query", "output") {
			continue
		}
		if magusInvokes(one, "refs") && magusFlag(c.Args, flags.FlagRefsText) {
			continue
		}
		if magusHelpRequest(c.Args) {
			continue
		}
		return true
	}
	return false
}

func isTextFilter(cmds []hint.Invocation) bool {
	return slices.ContainsFunc(cmds, func(c hint.Invocation) bool { return textFilters[c.Name] })
}

// firstRawToolDenied parses the line and returns the FIRST command it would run
// that magus already covers. A line that does not parse skips this rule.
//
// It returns the command rather than a bool so the verdict can name it: told only
// that `bash -c '...'` was denied, a reader has to work out which part offended,
// and a denial becomes a wrapper hunt instead of a correction.
func firstRawToolDenied(deps Dependencies, command string) (hint.Invocation, bool) {
	cmds, ok := ParseCommands(command)
	if !ok {
		return hint.Invocation{}, false
	}
	for _, c := range cmds {
		if _, ok := rawToolMatch(deps, c); ok {
			return c, true
		}
	}
	return hint.Invocation{}, false
}

// resolvedCommand renders a parsed command back as argv text: what the shell
// would actually run, wrappers and quoting stripped. It is both what explainDeny
// shows the reader and what the raw-tool rule carries as its Arg, so the two can
// never disagree about which command was judged.
func resolvedCommand(c hint.Invocation) string {
	return strings.TrimSpace(fmt.Sprintf("%s %s", c.Name, strings.Join(c.Args, " ")))
}

// explainDeny opens a rule's verdict with the resolved command that tripped it, and says
// so explicitly when that differs from what was typed, which is the whole point of peeling
// wrappers, made visible instead of implied. verdict completes the sentence.
//
// It does not repeat that re-wrapping will not help: runGuardContext already says the
// guard reads the command being RUN, in the stored verdict.
//
// Both spellings are ELIDED, because the reader wrote the command and is looking at
// it: the prefix identifies which one was judged, it does not quote it back. A line
// carrying a heredoc replayed the whole body here, which made the refusal longer than
// the script that tripped it.
func explainDeny(typed string, c hint.Invocation, verdict string) string {
	resolved := resolvedCommand(c)
	var b strings.Builder
	fmt.Fprintf(&b, "magus guard denied `%s`", elideCommand(resolved))
	if strings.TrimSpace(typed) != resolved {
		fmt.Fprintf(&b, " (what `%s` resolves to)", elideCommand(strings.TrimSpace(typed)))
	}
	fmt.Fprintf(&b, "; %s", verdict)
	return b.String()
}

// maxEchoedCommand bounds a command quoted back to its author, in bytes.
const maxEchoedCommand = 120

// elideCommand shortens a command for quoting back, keeping the head (the verb and
// its first arguments, which is what names it) and collapsing the rest to one line.
func elideCommand(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) <= maxEchoedCommand {
		return s
	}
	return strings.TrimSpace(s[:maxEchoedCommand]) + " ..."
}

// rawToolDenied reports whether one resolved command has a registered spell-op
// equivalent. It intentionally allows a tool that Magus does not expose; a
// guard may funnel an available capability, never remove one.
func rawToolDenied(deps Dependencies, c hint.Invocation) bool {
	_, ok := rawToolMatch(deps, c)
	return ok
}

// rawToolMatch finds the operation whose rendered base command matches c. Both the
// ordinary and rw renderings participate, so the verdict can name the charm the caller
// needs. The catalog is read for every process, so a newly registered spell operation
// requires no guard edit.
//
// A rendering that carries a SUBCOMMAND is matched on it, which is what keeps `go env`
// available in a workspace whose spells render `go test`. A rendering that carries none is
// a single-purpose program, and then every spelling of it is the covered one: a check
// (`govulncheck ./...`, `shellcheck`) bypasses the cache, the sandbox and the affected set
// exactly as the rewriting form does. gofmt's listing and diff (gofmtReadOnly) are the one
// exemption: they read files and print, where the others run an analysis.
//
// A program with many uses and no subcommand declares the args that select the op instead
// (spells.Op.ModeArgs): `node --test` is node-test, while `node -e` and `node app.mjs` run
// something no spell does.
//
// A help or version request passes (helpRequest): it reads the tool's documentation and
// runs nothing over the tree, and a guard funnels a capability rather than removing one.
func rawToolMatch(deps Dependencies, c hint.Invocation) (toolMatch, bool) {
	if helpRequest(deps, c) || gofmtReadOnly(c) {
		return toolMatch{}, false
	}
	// Read once: every rendering that reaches the comparison below has already been
	// checked to name this same program, so the invocation reads the same way for all of
	// them. Computed inside the loops it cost a scan per spell, per operation, per charm.
	have := afterGlobalFlags(c.Name, c.Args)
	var best *toolCandidate
	for _, spell := range deps.spells() {
		for _, operation := range spell.Targets() {
			op, _ := spell.Op(operation)
			// Installs are advised, never denied: see installAdvised. A symbol index op
			// is graph build's to run, and its command can be a read: matching the Go
			// indexer's `go list ./...` would deny every `go list`.
			if op.Kind == spells.OpKindInstall || op.Kind == spells.OpKindSymbolIndex || !carriesModeArgs(op.ModeArgs, c.Args) {
				continue
			}
			for _, charms := range [][]string{nil, {"rw"}} {
				cmd, ok := spell.Command(operation)
				if !ok {
					continue
				}
				args, err := cmd.PreviewArgs(charms)
				if err != nil || cmd.Bin == "" || filepath.Base(cmd.Bin) != c.Name {
					continue
				}
				program := cmd.Bin
				prefix := commandPrefix(program, args)
				if len(prefix) > 0 && (len(have) < len(prefix) || !slices.Equal(have[:len(prefix)], prefix)) {
					continue
				}
				exact := len(have) == len(c.Args) && (len(have) == len(prefix) || slices.Equal(have, args))
				next := toolCandidate{
					match:   toolMatch{spell: spell.Name(), operation: operation, rewrites: len(charms) > 0, exact: exact},
					missing: missingArgs(args[len(prefix):], have),
					shared:  sharedPrefix(args, have),
				}
				if best == nil || next.beats(*best) {
					best = &next
				}
				break
			}
		}
	}
	if best == nil {
		return toolMatch{}, false
	}
	return best.match, true
}

// carriesModeArgs reports whether args carry every one of want ahead of the first operand.
// Past the operand an arg belongs to the script: `node app.mjs --test` runs app.mjs.
func carriesModeArgs(want, args []string) bool {
	for _, w := range want {
		i := slices.Index(args, w)
		if i < 0 || slices.ContainsFunc(args[:i], func(a string) bool {
			return a == "--" || !strings.HasPrefix(a, "-") && !slices.Contains(want, a)
		}) {
			return false
		}
	}
	return true
}

// toolCandidate is one operation whose rendering matched, with how close it came.
type toolCandidate struct {
	match toolMatch
	// missing counts the op's own arguments the invocation leaves out; shared is the
	// argument prefix the two have in common.
	missing, shared int
}

// beats ranks two operations rendering the same subcommand (go-test and go-fuzz both
// render `go test`), so the catalog's order never decides which one a verdict names: an
// exact match, then the fewest missing arguments, then the longest shared prefix, then
// the names.
func (a toolCandidate) beats(b toolCandidate) bool {
	if a.match.exact != b.match.exact {
		return a.match.exact
	}
	if a.missing != b.missing {
		return a.missing < b.missing
	}
	if a.shared != b.shared {
		return a.shared > b.shared
	}
	if a.match.spell != b.match.spell {
		return a.match.spell < b.match.spell
	}
	return a.match.operation < b.match.operation
}

// missingArgs counts the arguments of want that have does not carry anywhere.
func missingArgs(want, have []string) int {
	n := 0
	for _, a := range want {
		if !slices.Contains(have, a) {
			n++
		}
	}
	return n
}

func sharedPrefix(a, b []string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// gofmtReadOnly reports a gofmt that lists (-l) or diffs (-d) and does not write (-w). It
// changes nothing on disk, so it leaves no drift for the owning target to report, and a
// refusal sends the reader through a target whose check form prints the same list.
// gofmt parses its flags with Go's flag package: no clusters, `-w=false` writes nothing.
func gofmtReadOnly(c hint.Invocation) bool {
	if filepath.Base(c.Name) != "gofmt" {
		return false
	}
	lists := false
	for _, a := range c.Args {
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") {
			continue
		}
		switch name {
		case "w":
			if !hasValue || (value != "false" && value != "0") {
				return false
			}
		case "l", "d":
			lists = lists || !hasValue || (value != "false" && value != "0")
		}
	}
	return lists
}

// helpRequest reports an invocation whose only effect is printing the tool's usage or
// version. The rules that route WORK through magus (raw-tool, process-poll, output-pipe,
// output-redirect, throwaway-copy and the dependency and install advisories) let one
// through; the rules guarding credentials, destructive operations, human sign-off and
// other checkouts never consult it.
//
// It reads the argv the tool itself would read, and anything it cannot place is work:
//
//   - A help or version flag must be the LAST word, so `go test ./... -args --help` and
//     `go run main.go --help` hand the flag to a program rather than to the tool.
//   - A help flag may follow a subcommand path only when a spell renders that exact path
//     (`go clean`, `go mod tidy`, `golangci-lint run`). A path the catalog does not name
//     cannot be told from an operand: `go run foo --help` runs foo.
//   - A version flag counts only alone (`go --version`): `go test --version` hands it to
//     the test binary, which is compiled first.
//   - `--help` and `--version` hold for any program. `-h`, `-help`, `-V` and `-version`
//     hold only for one a spell renders, whose grammar magus models: elsewhere `grep -h`
//     drops file names, `ps -h` drops the header and `sort -V` sorts versions.
//   - `<tool> help [<sub>...]` holds for a program a spell renders WITH subcommands. A
//     single-purpose program reads the word as an operand: `gofmt help` formats a file.
//
// A program in helpSafePrograms is read by its own recognizer first, which also accepts
// the subcommand paths no spell renders.
//
// `man <tool>` and `<tool> version` are not recognized. No routing rule judges `man`,
// whose own name is the program, and a `version` verb reaches raw-tool only when a spell
// renders it as an operation, which makes it work.
func helpRequest(deps Dependencies, c hint.Invocation) bool {
	if isMagusInvocation(c) {
		return magusHelpRequest(c.Args)
	}
	if recognize, ok := helpSafePrograms[c.Name]; ok && recognize(c.Args) {
		return true
	}
	if len(c.Args) == 0 {
		return false
	}
	path, last := c.Args[:len(c.Args)-1], c.Args[len(c.Args)-1]
	helpFlag := slices.Contains([]string{"--help", "-h", "-help"}, last)
	versionFlag := slices.Contains([]string{"--version", "-V", "-version"}, last)
	if !helpFlag && !versionFlag && !slices.Contains(c.Args, "help") {
		return false
	}
	paths, rendered := renderedSubcommands(deps, c.Name)
	if helpFlag || versionFlag {
		if !rendered && last != "--help" && last != "--version" {
			return false
		}
		if len(path) == 0 {
			return true
		}
		have := afterGlobalFlags(c.Name, path)
		return helpFlag && slices.ContainsFunc(paths, func(p []string) bool { return slices.Equal(p, have) })
	}
	have := afterGlobalFlags(c.Name, c.Args)
	return len(paths) > 0 && len(have) > 0 && have[0] == "help" &&
		!slices.ContainsFunc(have[1:], func(a string) bool { return !subcommandWord(a) })
}

// helpSafePrograms are the programs whose help request is documented never to run the
// command it names, so helpOnlyLine lets one through the destructive-command rules too.
// A BSD tool that ignores an unknown `--help` and does the work is why this is an
// allowlist rather than every program.
//
// jj, hg and sl are absent: each expands a user alias before it reads `--help` (jj's to
// `util exec`, hg's and sl's to a `!` shell command), and neither documents otherwise.
var helpSafePrograms = map[string]func(args []string) bool{
	"git": gitHelpRequest,
}

// gitOptionParsers are git builtins that parse their argv with parse-options, which
// prints usage and exits 129 on `--help` or a lone `-h` without running (gitcli(7),
// "ENHANCED OPTION PARSER"). An alias cannot stand in for one: git ignores aliases that
// hide existing commands (git-config(1), alias.*). The set is the verbs the git rules
// judge.
var gitOptionParsers = map[string]bool{
	"add": true, "checkout": true, "cherry-pick": true, "clean": true, "commit": true,
	"merge": true, "push": true, "rebase": true, "reset": true, "restore": true,
	"revert": true, "stash": true, "worktree": true,
}

// gitHelpRequest reads a git argv with no global options: `git help [<cmd>...]`,
// `git --help`, `git -h`, and a path of bare words ending in `--help` or `-h`.
//
// `git <word> --help` holds for any word: git rewrites it to `git help <word>` before
// dispatch (git-help(1): "git --help ... is identical to git help ... because the former
// is internally converted into the latter"), which for an alias prints its definition. A
// deeper path, or `-h`, reaches the command itself, so its first word must be a
// gitOptionParsers builtin: `git x -h` runs a `!` alias x with `-h` appended.
//
// A global option is work: `-c alias.x=...` defines what the next word runs and
// `--exec-path` chooses the binaries.
func gitHelpRequest(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "help" {
		return !slices.ContainsFunc(args[1:], func(a string) bool { return !subcommandWord(a) })
	}
	path, last := args[:len(args)-1], args[len(args)-1]
	if last != "--help" && last != "-h" {
		return false
	}
	if slices.ContainsFunc(path, func(a string) bool { return !subcommandWord(a) }) {
		return false
	}
	return len(path) == 0 || len(path) == 1 && last == "--help" || gitOptionParsers[path[0]]
}

// helpOnlyLine reports a line that is exactly one help request for a helpSafePrograms
// program, which the destructive-command rules let through. Anything the shell adds
// around it is work: a pipe, a list, a redirect, a VAR=value prefix (GIT_EXEC_PATH picks
// the binaries), a wrapper or `sh -c`, and a word the shell expands.
func helpOnlyLine(command string, d Dialect) bool {
	f, err := parseFile(command, d)
	if err != nil || len(f.Stmts) != 1 {
		return false
	}
	st := f.Stmts[0]
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) > 0 || len(call.Args) == 0 || len(st.Redirs) > 0 ||
		st.Negated || st.Background || st.Coprocess || st.Disown {
		return false
	}
	words := make([]string, 0, len(call.Args))
	for _, w := range call.Args {
		lit := w.Lit()
		if lit == "" {
			return false
		}
		words = append(words, lit)
	}
	recognize, ok := helpSafePrograms[words[0]]
	return ok && recognize(words[1:])
}

// magusHelpRequest reads a magus argv the way cmd/magus does (wantsUsage there): `-h` or
// `--help` anywhere before `--` is usage, since no subcommand takes either as a
// positional. The bare word `help` is usage only where magus dispatches it: at the root,
// right after a top-level command, or right after a group. After a leaf it is data, as in
// `magus notes get help`.
func magusHelpRequest(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	level, depth := commands.Root.Spec.Children, 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if depth == 0 && strings.HasPrefix(a, "-") {
			name, _, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
			takesValue, known := MagusFlagTakesValue(name)
			if !known {
				return false
			}
			if takesValue && !joined {
				i++
			}
			continue
		}
		if a == "help" {
			return depth <= 1 || len(level) > 0
		}
		j := slices.IndexFunc(level, func(cmd command.Command) bool { return cmd.Name == a })
		if j < 0 {
			return false
		}
		level, depth = level[j].Children, depth+1
	}
	return false
}

// renderedSubcommands reads the spell catalog for how magus itself runs program: whether
// any operation renders it, and the subcommand path of each rendering that names one.
func renderedSubcommands(deps Dependencies, program string) (paths [][]string, rendered bool) {
	for _, spell := range deps.spells() {
		for _, operation := range spell.Targets() {
			for _, charms := range [][]string{nil, {"rw"}} {
				cmd, ok := spell.Command(operation)
				if !ok {
					continue
				}
				args, err := cmd.PreviewArgs(charms)
				if err != nil || cmd.Bin == "" || filepath.Base(cmd.Bin) != program {
					continue
				}
				rendered = true
				if p := commandPrefix(cmd.Bin, args); p != nil {
					paths = append(paths, p)
				}
			}
		}
	}
	return paths, rendered
}

// installAdvised reports a command that is some spell's declared install run bare, such
// as `pnpm install` or `npm ci`. Every manifest's installs are read, not the install op's
// rendering, which names only the first. An operand after the install's own words names
// packages (`pnpm install <pkg>`), which is a dependency edit, not an install.
func installAdvised(deps Dependencies, c hint.Invocation) bool {
	have := afterGlobalFlags(c.Name, c.Args)
	for _, spell := range deps.spells() {
		for _, man := range spell.Manifests() {
			for _, in := range man.Installs {
				if filepath.Base(in.Command.Bin) != c.Name {
					continue
				}
				prefix := commandPrefix(in.Command.Bin, in.Command.Args)
				if len(prefix) == 0 || len(have) < len(prefix) || !slices.Equal(have[:len(prefix)], prefix) {
					continue
				}
				if !slices.ContainsFunc(have[len(prefix):], func(a string) bool { return !strings.HasPrefix(a, "-") }) {
					return true
				}
			}
		}
	}
	return false
}

// commandPrefix extracts the semantic subcommand from an operation's rendered argv,
// preserving compound verbs (`go mod tidy`, `go tool govulncheck`). It is empty when the
// rendering names no subcommand, which rawToolMatch reads as a single-purpose program.
//
// It consumes a valued global flag's OPERAND as well as its name: leaving the operand in
// place makes it read as the subcommand, and a nil answer here claims the program has NO
// subcommands, which covers every spelling of it.
//
// An unknown flag is SKIPPED here and ends the read on the invocation side. The asymmetry
// is the point: this argv is magus's own rendering, where a misread costs a rule that
// matches nothing, while there it would invent a deny.
func commandPrefix(program string, args []string) []string {
	valued := valuedGlobalFlags[filepath.Base(program)]
	first := 0
	for first < len(args) && strings.HasPrefix(args[first], "-") {
		if valued[args[first]] {
			first++
		}
		first++
	}
	// >=, not ==: an argv ending on a valued flag (["-C"]) advances past the end.
	if first >= len(args) || !subcommandWord(args[first]) {
		return nil
	}
	prefix := []string{args[first]}
	if (args[first] == "mod" || args[first] == "tool") && first+1 < len(args) && subcommandWord(args[first+1]) {
		prefix = append(prefix, args[first+1])
	}
	return prefix
}

// valuedGlobalFlags names, per program, the flags that precede a subcommand and take a
// SEPARATE operand. Per program because the word after one is otherwise indistinguishable
// from the subcommand, and reading it wrong invents a deny rather than missing one.
//
// `npm -w <pkg> test` and its siblings still walk past their denies. The gap is left open
// deliberately: a wrong entry here is worse than a missing one.
var valuedGlobalFlags = map[string]map[string]bool{
	"go": {"-C": true, "--C": true},
}

// afterGlobalFlags drops the options a tool takes BEFORE its subcommand, so a rule matches
// the command rather than one spelling of it: `go -C <dir> test ./...` is `go test ./...`.
// It answers nil when it cannot tell.
//
// An UNKNOWN flag ends the read, because skipping it cannot distinguish a lone flag from
// one whose operand follows: `npx --package nx some-bin` would present `nx` as the
// subcommand and earn a deny nobody invoked. Missing a deny beats inventing one.
//
// A `--flag=value` carries its operand, so nothing follows it, but the value still has to
// be READ: `-C=../sibling` otherwise spells its way around the escape check.
func afterGlobalFlags(program string, args []string) []string {
	valued := valuedGlobalFlags[filepath.Base(program)]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			// go also takes -C as the first flag AFTER its subcommand, into the same
			// directory, so both spellings have to reach one verdict.
			if dir, ok := valuedOperand(valued, args[i+1:]); ok && escapesWorkspace(dir) {
				return nil
			}
			return args[i:]
		}
		if name, value, joined := strings.Cut(arg, "="); joined {
			if valued[name] && escapesWorkspace(value) {
				return nil
			}
			continue
		}
		if !valued[arg] {
			return nil
		}
		// The operand of a valued flag, and the one case where reading it decides more
		// than where to resume: a directory outside this workspace means the invocation
		// is pointed at another tree, which no target here can run for the caller.
		if i+1 >= len(args) || escapesWorkspace(args[i+1]) {
			return nil
		}
		i++
	}
	return nil
}

// valuedOperand reads the operand of a valued flag leading args, joined (`-C=dir`) or
// separate (`-C dir`).
func valuedOperand(valued map[string]bool, args []string) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	if name, value, joined := strings.Cut(args[0], "="); joined && valued[name] {
		return value, true
	}
	if valued[args[0]] && len(args) > 1 {
		return args[1], true
	}
	return "", false
}

// escapesWorkspace reports a path that names something outside the workspace. Textual: it
// touches no filesystem. Cleaned first because a raw prefix test reads `./..` and
// `a/../..` as in-tree.
func escapesWorkspace(path string) bool {
	clean := filepath.Clean(path)
	return filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

// subcommandWord reports an argv word that names a subcommand rather than a path or a
// pattern: a bare word with no separator, glob or extension. `./...`, `.` and
// `scripts/x.sh` are operands a rendering points the tool AT, not verbs it selects.
func subcommandWord(arg string) bool {
	return arg != "" && !strings.HasPrefix(arg, "-") && !strings.ContainsAny(arg, "/*?.")
}

// The guard patterns. [^&|;]* keeps a flag search inside one segment of a
// compound command, so `git reset && tool --hard-mode` does not false-positive.
//
// These remain ONLY as the unparsable-line fallback: gitGuard above is the
// primary path, and it reads an AST instead of the raw text.
var (
	stashRe = regexp.MustCompile(`\b` + gitOpts + `stash\b`)
	// Reading a stash is safe; RESTORING one is not, and the parsed rule denies the bare
	// restore forms. Listing pop/apply/drop/branch as safe here left the destructive
	// spellings with no verdict at all on a line that does not parse, which is the one
	// place an over-eager deny is the right answer.
	stashSafeRe = regexp.MustCompile(`\b` + gitOpts + `stash\s+(list|show)\b`)
	resetRe     = regexp.MustCompile(`\b` + gitOpts + `reset\b[^&|;]*--hard`)
	checkoutRe  = regexp.MustCompile(`\b` + gitOpts + `checkout\s+(--\s+)?\.(\s|$)`)
	restoreRe   = regexp.MustCompile(`\b` + gitOpts + `restore\b[^&|;]*\s\.(\s|$)`)
	cleanRe     = regexp.MustCompile(`\b` + gitOpts + `clean\b[^&|;]*\s-\w*[fdxX]`)
	stageRe     = regexp.MustCompile(`\b` + gitOpts + `(commit|add)\b`)
	// `git add -A` / `git add .` / `git add --all` / `git add -u`: stage-everything
	// forms. Split out from stageRe because these DENY; see Evaluate.
	stageAllRe = regexp.MustCompile(cmdPos + gitOpts + `add\s+(-A\b|--all\b|-u\b|--update\b|\.(\s|$))`)
	// An alias defined inline, which parseGit refuses on a line that parses.
	inlineAliasRe = regexp.MustCompile(`\bgit\s(?:[^&|;]*\s)?(?:-c|--config-env)(?:\s+|=)['"]?((?i:alias|include|includeif)\.[^\s='"]*)`)
	// Push, NOT commit. Committing in a half-finished state is ordinary and
	// sometimes necessary; a gate there would fire constantly and be tuned out.
	// Publishing is where the work stops being yours alone, so that is where the
	// reminder earns its place, and it stays an advise, because a push can
	// legitimately carry a work-in-progress branch.
	// Every backend's push, with any global options before the subcommand (git -C <dir>,
	// hg -R <repo>, jj -R <repo>): a relocated push the fallback misses publishes unasked.
	pushRe = regexp.MustCompile(`\b(?:git|hg|sl|jj(?:\s+-\S+(?:\s+[^\s-]\S*)?)*\s+git)(?:\s+-\S+(?:\s+[^\s-]\S*)?)*\s+push\b`)
	// A SCOPED revert: `git checkout -- <paths>` / `git restore <paths>`. The
	// whole-tree forms above already deny; this one is legitimate often enough
	// that it only advises, but it is the shape of the most common wrong reflex
	// an agent has about generated files.
	// `git checkout ... -- <paths>` needs the `--` separator to be a revert at
	// all; without it the argument is a branch (`git checkout main`, `-b foo`),
	// which is not this rule's business. `git restore` targets worktree files by
	// definition, so its bare form counts.
	scopedRevertRe = regexp.MustCompile(`\b` + gitOpts + `checkout\b[^&|;]*\s--\s|\b` + gitOpts + `restore\b`)

	// notesWriteRe matches an invocation that would AUTHOR a note. It is the
	// unparsable-line fallback for notesWriteFires below, the way gitGuardFallback is for
	// gitGuard: anchoring the verb to the program misses every global flag in between.
	//
	// The path rule refuses an agent write into a notes store, but it sees file writes
	// only, and these verbs write through magus. It also resolves the SHARED store alone,
	// so `capture`, which defaults to the private one, has no other rule that sees it.
	notesWriteRe = regexp.MustCompile(`\bmagus\s+notes\s+(edit|capture)\b`)

	// agentSignOffRe matches an invocation of either verb this package folds into one
	// rule: minting a read receipt, or closing an attention request.
	// Posting or retracting an advisory joins them: sessions read one as the
	// person's own words.
	//
	// A receipt is a claim that a PERSON read something, and a disposed request is a
	// claim that a PERSON answered it; both are the only fact in their measure that no
	// analysis can supply. An agent able to record either turns the measure into a
	// formality it satisfies on the way past, and it would, because stamping the
	// changeset or clearing its own block is the obvious tidy-up at the end of a task.
	//
	// The guard is the right place precisely because of what it sees: it is wired into
	// agent hosts, so every command reaching it came from an agent by construction. A
	// person at a terminal never meets this rule.
	// The unparsable-line fallback for magusInvokes, as above.
	agentSignOffRe = regexp.MustCompile(`\bmagus\s+diff\b[^&|;]*\s--ack\b|\bmagus\s+session\s+(attention\s+answer|advise|retract)\b`)

	// hookImpersonationRe is the unparsable-line fallback, as above. It cannot see
	// --dry-run, so it refuses a dry run too.
	hookImpersonationRe = regexp.MustCompile(`\|&?\s*(\S*/)?magus\s+shell\b|\bmagus\s+shell\b[^&|;]*(\s--?(session|agent|agent-name|after-call)\b|<)|\bmagus\s+buzz\b[^&|;]*\.magus/harness/hooks/`)

	// An IN-PLACE stream edit. Reading with sed is untouched; only -i is refused.
	//
	// The flag is not portable and the two spellings silently destroy each other's work:
	// GNU takes `sed -i 's/x/y/' f`, BSD/macOS reads that same line's `s/x/y/` as the
	// BACKUP SUFFIX and then has no script, while the portable `sed -i '' ...` makes GNU
	// treat `''` as the script and edit nothing. A command that works on the author's
	// machine mangles the file on the next one, and it does it by writing, so the damage is
	// already on disk when it is noticed.
	//
	// Every host driving this guard has a structured editor tool that reads the file,
	// applies an exact replacement, and reports what changed, which is the same operation
	// without the portability trap or the blind write.
	sedInPlaceRe = regexp.MustCompile(`\bsed\b[^|;&]*\s(-[a-zA-Z]*[iI]|--i(n(-(p(l(a(ce?)?)?)?)?)?)?(\s|=|$))`)

	// sourceReadRe is the fallback when the argv parse fails: an unbounded dump of a
	// source file. Keep the extension list in sync with sourceExt in parse.go.
	sourceReadRe = regexp.MustCompile(`\b(cat|bat|head|tail|less|more)\b[^|&;]*\.(go|buzz|ts|tsx|js|jsx|rs|py|c|h|cc|cpp|java|kt|swift|rb|cs|zig)\b`)

	// `magus ... && echo "TESTS GREEN"`. The exit status already carries that, which
	// is what an exit status is for; the echo adds a line that is true by
	// construction and tells a reader nothing the command did not.
	echoOnSuccessRe = regexp.MustCompile(`(?:^|[;&|]\s*)(\S*/)?magus\s[^&|;]*&&\s*echo\b`)
	// Read off the raw line, not the parsed command: the wrapper peeling that lets
	// `time go test` be judged as `go test` would erase the very token this rule is
	// about.
	timedMagusRe = regexp.MustCompile(`(?:^|[;&|]\s*)time\s+(\S*/)?magus\s`)

	// A magus invocation whose own output is truncated or filtered by the shell.
	// magus has output flags for this; a pipe throws away the parts the agent
	// then has to guess at. jq is deliberately absent: it composes with -o json
	// rather than fighting it.
)

// Rendered through hint rather than spelled out, so a subcommand rename is a compile
// error here instead of a verdict that names a command nobody can run. That makes these
// vars rather than consts: a Command renders through a method call.
var (
	vcsGuardContext    = fmt.Sprintf("magus workspace: list the paths this change wants first with `%s`, then stage the reviewed paths explicitly.", hint.VCSLsFiles.String())
	vcsGuardContextWhy = "Stage them by name: `git add -- <paths>`. role=output paths are generated: never hand-edit them, and commit them with the source change that moved them."
	// The tail of runGuardContextFor, which supplies the replacements. This half
	// carries only the WHY and the anti-retry line.
	//
	// DENIED, not advised: every tool matched here has an exact magus equivalent,
	// so the deny costs nothing, and an advisory loses to a trained reflex. As an
	// advisory it changed behavior zero times over a long session and left the Go
	// build cache poisoned by uninstrumented raw runs.
	runGuardContext = "A wrapper, a `VAR=value` prefix or `bash -c` reaches the same verdict."
	// Reverting regenerated output is the wrong default. An agent that did not
	// hand-edit a gen/ file concludes it is not "its" change and discards it,
	// but a generate target rewriting its declared outputs is the system working,
	// and those outputs belong in the same commit as the source that moved them.
	// The honest test is whether the SOURCE changed, not whether the agent typed
	// into the output.
	revertGuardContext    = fmt.Sprintf("magus workspace: classify before reverting with `%s`, and do not revert a file just because you did not hand-edit it.", hint.DescribeFile.With("<paths>"))
	revertGuardContextWhy = "A role=output path moved by a source change is correct: it belongs in the SAME commit as that source, and reverting it is what makes CI fail on drift. Revert only when regenerating reproduces the same diff with the target's declared inputs unchanged. That drift is environmental, and worth reporting rather than discarding."
	// Shared by every advisory that routes to refs. A not-indexed verdict is the one
	// answer a reader can misread as "absent" and fall back to grep on, so whichever
	// advisory sent them to refs owes them this sentence.
	searchColdIndexRouting = fmt.Sprintf("If refs reports a project not-indexed, that verdict is \"unknown, not absent\": run `%s` and ask again rather than falling back to a text match.", hint.GraphBuild.String())

	// A precedent hunt is a search for one distinctive name, and it is the search the
	// graph answers best: refs lists verified sites, so the reader lands on working code
	// instead of assembling it from grep hits. Measured over 1,499 sessions: 42% of new
	// files were preceded by one of these, 71% in subagent sessions, where only 12.9%
	// reached for a magus verb at all.
	precedentSearchAdvice = fmt.Sprintf("magus workspace: the knowledge graph answers \"what already does this\":\n"+
		"  EVERY VERIFIED SITE:  %s\n"+
		"  DOES IT EXIST, and as what:  %s", hint.Refs.With("%s", "--occurrences"), hint.Query.With("%s"))
	precedentSearchAdviceWhy = fmt.Sprintf("A text match finds the name. refs finds the USES, generated and cross-language ones included, which is what a precedent hunt is actually asking for. "+
		"An empty result means it was text rather than a symbol, and grep is right after all. %s", searchColdIndexRouting)

	// Shared with Cursor's Read synthesis: an unbounded source dump before refs/query.
	sourceReadAdvice    = fmt.Sprintf("magus workspace: `%s` answers where a symbol is defined and used; read only the path+line range it returns, not the whole file.", hint.Refs.With("<symbol>"))
	sourceReadAdviceWhy = fmt.Sprintf("This workspace has SCIP symbol indexes, and an unbounded source read wastes the context they already answered. "+
		"Add `--occurrences` for edit-precise ranges. A DOMAIN ENTITY (projects, targets, spells, ops) is `%s`.\n"+
		"If you already have that range from refs, a bounded read is fine. %s", hint.Query.With("\"<terms>\""), searchColdIndexRouting)

	sourceReadBrief = fmt.Sprintf("magus workspace: `%s` before reading whole source files.", hint.Refs.With("<sym>"))

	// `ci` is the one target name magus ENFORCES (docs/recommendations.md), so it is
	// the one literal a shipped verdict may carry; every other target name is
	// workspace vocabulary and routes through discovery.
	pushGuardContext    = fmt.Sprintf("magus workspace: run `%s` before publishing if you have not since your last change.", hint.Affected.With("ci"))
	pushGuardContextWhy = "The gate runs over every project the diff reaches, including ones you never edited.\n" +
		"Already ran it, or pushing deliberate work-in-progress? Push."

	denyHookImpersonation = fmt.Sprintf("only a host's own hook may name a caller to `%s`, pipe it a call, or run a harness glue script; to ask about a command: `%s`.",
		hint.Shell.String(), hint.Shell.With("'<command>'"))
	denyHookImpersonationWhy = fmt.Sprintf("The guard records who did what from the envelope a host's hook hands it. An agent that writes its own envelope can act, take a job or raise a request as another session.\n"+
		"To judge a call that arrives on stdin or as another caller, `%s` answers and records nothing.",
		dryRunShell())

	denyAgentSignOff    = fmt.Sprintf("only a person may stamp a read receipt, answer an attention request, or post or retract an advisory; report what is unread: `%s`.", hint.Diff.With("--impact"))
	denyAgentSignOffWhy = fmt.Sprintf("A read receipt records that a PERSON read a change, disposing an attention request records that a PERSON answered it, and an advisory is shown to every session as a PERSON's own words, so every spelling of each is refused.\n"+
		"`%s` names every changed file carrying no receipt (`%s` puts read_state on each one). Say you cannot ack and hand back the unread list.\n"+
		"Waiting on a request instead: say you are waiting on its id and hand it back; `%s` is a person's to run.",
		hint.Diff.With("--impact"), hint.Diff.With("-o", "json"), hint.SessionAnswer.With("<id>", "<text>"))

	denyCredentialVerb    = "minting, printing, rotating or revoking a credential is a person's to do; use the token you were given."
	denyCredentialVerbWhy = fmt.Sprintf("`%s` mints one holding mcp=write, and the person runs it for you.\n"+
		"A session that mints a token, or holds a console link's code, holds a grant nobody handed it; the operator token also reaches token management, so whoever reads it can mint any grant.",
		hint.ConfigMCPConnectorCreate.With("--name", "<client>"))

	denyNotesAuthor    = "an agent may not author a note; if it belongs in the notes, say so and let the person run it."
	denyNotesAuthorWhy = "Notes are human-authored by design, so every spelling of the write is denied: `capture` files a review transcript as a note, which puts a person's name on prose they never read."

	denySedInPlace    = "an in-place sed rewrites files blind; use your editor tool, or a Buzz script with the `edit` module (`edit.replace_all`)."
	denySedInPlaceWhy = fmt.Sprintf("The editor tool and the `edit` module read the file first, plan the change and report what it did; the module writes every file or none. Whole-tree mechanical edit? `%s` gives column-precise sites.\n"+
		"Every in-place spelling is refused, named files or not: GNU reads `sed -i 's/x/y/' f` as an edit, macOS reads that script as the BACKUP SUFFIX. Reading with sed, or editing under a scratch path, is untouched.",
		hint.Refs.With("<symbol>", "--occurrences"))

	// boundedRunWait is the one wait an agent has for work it starts: a backgrounded run the
	// host announces when it ends, which a subagent's stop leaves standing (refuseLeftStop).
	boundedRunWait = hint.JobExec.With("--timeout", "<d>", "--", "<command>")

	denyBusyWait = fmt.Sprintf("this loop polls for work the host announces when it ends; background that work as `%s` and wait for its notice.",
		boundedRunWait)
	denyBusyWaitWhy = "Past the tool timeout this loop is BACKGROUNDED rather than killed, and keeps polling a condition a failed run never prints.\n" +
		"A watcher running the same loop is the same poll, and it wakes you again each time it fires or expires."

	// Says only what the guard can prove about a probe of someone else's process: nothing
	// here announces that process's end to the caller, so it is sent to the record magus
	// keeps of that work instead. Sending it to "your host's monitor" built piles of
	// watchers, each running this loop.
	denyBusyWaitForeign = fmt.Sprintf("this loop waits on work you did not start, which announces nothing to you; read its record once with `%s`, or background your own call as `%s`.",
		hint.DescribeJob.With("<job>"), boundedRunWait)
	denyBusyWaitForeignWhy = "Past the tool timeout it is backgrounded rather than killed, and polls on. " +
		"A watcher running the same loop is the same poll; if nothing else records the work, one watcher, armed once, is the most it earns."

	denyProcessPoll    = fmt.Sprintf("`pgrep`, `pidof` and `ps` poll for what the project lock already records; background your call as `%s` and wait for its notice.", boundedRunWait)
	denyProcessPollWhy = "A second run on a held project lock exits 75 and never waits, so retry it after the notice. A run backgrounded that way is announced when it ends, where the process table invents an unbounded poll."

	// Names what the filter cuts, or the reader corrects the spelling instead of the
	// mistake: the ref two lines under each failure's cause.
	captureFilterAdvice    = fmt.Sprintf("magus workspace: a filter drops the output: out<hex> ref under cause:; read it with `%s`, or the whole run with `%s`.", hint.QueryOutput.With("<ref>"), hint.QueryInvocation.With("<inv>"))
	captureFilterAdviceWhy = "Next time give the run a contract up front: `-o jsonl --tee <file>`, then `jq` over that.\n" +
		"A range print (`sed -n '1,200p'`) is a filter too: it cuts by POSITION."
	captureFilterBrief = "magus workspace: a filter over a run capture drops the `output:` ref under `cause:`; `-o jsonl --tee <file>` gives the run a contract."

	denyBacktickSubstitution    = "a backtick inside double quotes runs a command; write a substitution as `$(...)`."
	denyBacktickSubstitutionWhy = "Put a literal backtick in single quotes, as in grep -n '```' README.md. " +
		"Inside double quotes a backtick pairs with the next backtick anywhere on the line, and everything between them, file operands and pipes included, becomes that command."

	// `git add -A` is the single command most likely to turn a focused change into an
	// unreviewable one: it sweeps every regenerated output and every unrelated formatting
	// fix a target just wrote into a commit about something else. Measured: one such call
	// put 69 files (a whole regenerated docs site plus five untouched source files) into a
	// commit about four collection methods.
	denyStageAll    = fmt.Sprintf("a whole-tree `git add` sweeps in regenerated output; list the paths, then stage them: `%s | git add --pathspec-from-file=-`.", hint.VCSLsFiles.With("-o", "name"))
	denyStageAllWhy = fmt.Sprintf("`%s` lists the dirty source paths no other job holds and says which classes it left out and the flag that adds each (`--include-generated`, `--include-untracked`); it stages nothing, so you read the list before git does.\n"+
		"A hand-picked `git add -- <paths>` is still fine. Targets write declared outputs as they run, so the tree is routinely dirty with files you did not edit.",
		hint.VCSLsFiles.String())

	// The advisory a chain keeps when a pipe of its stages would change what it does; see
	// pipeBreaks for each case.
	adviseChainedRun    = "magus workspace: run the LAST target and let its dependencies pull the rest in: targets compose through ctx.needs, so a chain is usually ONE invocation."
	adviseChainedRunWhy = fmt.Sprintf("Here `lint` needs `format` needs `generate`, and `%s` alone runs all three in order.\n"+
		"Check what a target already pulls in before chaining: `%s` prints the plan without executing it.\n"+
		"`%s` counts as one of these: it runs the whole pipeline over everything the diff reaches, so a build immediately before it does that work twice, and the second run can trip MGS4007 on an output the first one left behind.\n"+
		"What it does NOT do is regenerate. A workspace whose default charms the gate strips (`--no-default-charms`) turns the composed `generate` into a drift GATE, so stale outputs fail it rather than being rewritten. Regenerate first, in ONE invocation across every affected project: `%s`.\n"+
		"Each extra invocation reloads the workspace and re-evaluates every magusfile. And `%s` takes one TARGET and many PROJECTS (`%s`), so two targets never belong in one call either.",
		hint.Run.With("lint", "."), hint.Run.With("<target>", "<project>", "--dry-run"), hint.Affected.With("ci"),
		hint.Affected.With("generate:rw"), hint.Run.String(), hint.Run.With("build", "api", "web"))

	// The facts the chained-run deny owes about the pipe it serves, where it differs from
	// `&&`: a disjoint stage is not held back by a failure upstream.
	chainedRunPipeNote    = "Stages whose projects overlap run in order and a failed stage stops the rest (MGS3030). A stage on disjoint projects runs alongside and still finishes after an upstream fails; the pipeline exits red either way."
	chainedRunComposeNote = fmt.Sprintf("The last target may cover the chain alone, since targets compose through ctx.needs: `%s` prints its plan.", hint.Run.With("<target>", "<project>", "--dry-run"))
	// Both messages LEAD with the replacement, per this file's rule: the agent
	// reached for a filter because it wanted one specific thing, so the actionable
	// correction is the flag that returns that thing, not the prohibition.
	// The exit-status fact is the half a reader cannot discover by trying again: the pipe
	// SUCCEEDS, so a failing gate reads as exit 0 and nothing ever says so.
	pipeExitNote         = "A pipe also takes the exit status from the last stage, so a failing magus reads as exit 0."
	throwawayCopyDeny    = fmt.Sprintf("a run inside a temp or scratchpad copy leaves the real tree unverified; run from the workspace: `%s`.", hint.Run.With("<target>", "<project>"))
	throwawayCopyDenyWhy = "A copy judges a tree nobody ships: a green gate there says nothing here, generated files land in the copy, and the cache splits.\n" +
		"A different workspace is `--root <path>`; a pristine tree is a throwaway `git worktree`, not a copy."
)

// pipeDeny is pipeAnswer for a pipe known only by its verb and filter.
func pipeDeny(verb, filter string) string {
	return pipeAnswer(pipedMagus{verb: verb, filter: filter}).Say
}

// pipeAnswer answers the question the filter was asking, about the command that was run.
//
// The menu this replaced listed -o name, -o json and -o template on every pipe, whatever
// the reader piped or which command they piped it from. It was wrong as often as it was
// right: `magus agent install | head` emits advisory lines with no record to project, so
// every option offered was inapplicable, and a reader who tries one and gets nothing
// learns the advice is noise. Three lines nobody reads are worse than one that lands.
// Where the record the verb renders is known (pipeRewrite), the answer names its fields.
func pipeAnswer(p pipedMagus) denial {
	// The verb is quoted WITHOUT the binary name: a compiled-in verdict that spells
	// `magus run lint` reads as an instruction, and lint/test/build/generate are this
	// repository's target names rather than magus vocabulary, so in most workspaces that
	// instruction names nothing. Quoting the reader's own verb identifies the command
	// without minting a command line to copy.
	lead := fmt.Sprintf("`%s | %s` needs no pipe: ", p.verb, p.filter)
	if p.verb == "" {
		lead = "this needs no pipe: "
	}
	answer, ok := pipeRewrite(p)
	if !ok {
		switch p.filter {
		case "head", "tail", "less", "more":
			// Fewer LINES. -s is the only lever every command has, because it suppresses
			// progress rather than projecting a record the command may not have.
			answer = "`-s` stays quiet until something fails, then prints the diagnostics and the log path."
		case "wc":
			answer = "`-o name` prints one id per line, which is what a count of them reads."
		case "jq":
			answer = "`-o json` IS the record, and `-o json --tee <file>` writes it where jq can read it."
		case "grep", "egrep", "fgrep", "rg", "ag":
			answer = "`-o name` for the ids alone, `-o json` for the whole record, `-o template='{{.field}}'` for one field; a bare `-o template` lists the fields this command has."
		default:
			answer = "`-o name`, `-o json`, or `-o template='{{.field}}'` project the record; `-s` silences progress instead."
		}
	}
	return denial{Say: lead + answer, Why: pipeExitNote}
}

// graphPipeAdvice is pipeAnswer's answer, offered rather than imposed.
func graphPipeAdvice(p pipedMagus) advice {
	answer := pipeAnswer(p)
	return advice{Say: "magus workspace: " + answer.Say, Why: answer.Why}
}

const graphPipeBrief = "magus workspace: a graph read projects its own record with `-o name`, json or a template, and needs no pipe."

// redirectDeny answers what the redirect was for, about the command that was run.
//
// There is no legitimate shape of this against magus, which is what makes one tailored
// answer possible where the pipe rule needed several. Silencing and keeping are the only
// two intents, magus has a lever for each, and both leave the full log on disk either way.
func redirectDeny(verb, dest string) string {
	subject := fmt.Sprintf("`%s %s`", verb, dest)
	if verb == "" {
		subject = "this redirect of magus output"
	}
	say := subject + " keeps console text, not a format to parse; `-o json --tee <file>` keeps the STRUCTURED output."
	why := "Console text is not a format anything should parse."
	if strings.HasSuffix(dest, "/dev/null") {
		say = subject + " discards the diagnostics a failure prints; `--silent` keeps only those."
		why = "`--silent` says nothing until something fails, then prints the diagnostics this would have discarded."
	}
	return fmt.Sprintf("%s\n%s%s", say, why, mintedLogNote(verb))
}

// A deny's remedy is the reader's own command with the refused construct replaced, and
// only where that command is exact: a remedy is served as `next` and pre-authorized, so
// one that answers a different question is worse than the prose it stands in for.

// magusWithFlags is a magus argv with flags added ahead of any `--`, which belongs to a spell.
//
// The binary is spelled as every other breadcrumb spells it: the parser reduces the
// reader's to its base name, and a bare `magus` may resolve to another checkout's build.
func magusWithFlags(args []string, flags ...string) []string {
	argv := append([]string{hint.BinaryName()}, args...)
	if i := slices.Index(argv, "--"); i >= 0 {
		return slices.Concat(argv[:i], flags, argv[i:])
	}
	return append(argv, flags...)
}

// magusOutputFormat is the value of -o/--output, "" when none was given.
func magusOutputFormat(args []string) string {
	for i, a := range args {
		if a == "--" {
			return ""
		}
		name, value, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || (name != "o" && name != "output") {
			continue
		}
		if joined {
			return value
		}
		if i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// pipeRemedy is the piped magus command answering on its own: -s for a run trimmed to its
// tail, else the projection pipeRewrite names, read out of its first quoted span so the
// prose and the served command cannot drift apart.
func pipeRemedy(p pipedMagus) (string, []types.NextStep) {
	if p.bin == "" || magusOutputFormat(p.args) != "" {
		return "", nil
	}
	lead := fmt.Sprintf("`%s | %s` needs no pipe, which would read a failing magus as exit 0.", p.verb, p.filter)
	var flags []string
	var why string
	words := magusSubcommandWords(p.args)
	switch {
	case len(words) > 0 && isRunVerb(words[0]) && slices.Contains([]string{"head", "tail", "less", "more"}, p.filter):
		if magusFlag(p.args, "s", "silent") {
			return "", nil
		}
		flags, why = []string{"-s"}, "-s stays quiet until something fails, then prints the diagnostics and the log path."
	// A search, sort or cut keeps a subset the projection does not choose, so only the
	// count, the first N and the join are exact.
	case slices.Contains([]string{"head", "wc", "tr"}, p.filter):
		rewrite, ok := pipeRewrite(p)
		if !ok {
			return "", nil
		}
		flags, why = quotedFlags(rewrite), "-o projects the record itself, so nothing parses console text."
	}
	if len(flags) == 0 {
		return "", nil
	}
	return lead, []types.NextStep{hint.NextForDenyRemedy(string(denyRuleOutputPipe), magusWithFlags(p.args, flags...), why)}
}

// quotedFlags reads the flags out of prose's first backtick span, nil unless every word
// there is a literal and the span leads with a flag.
func quotedFlags(prose string) []string {
	_, rest, ok := strings.Cut(prose, "`")
	if !ok {
		return nil
	}
	span, _, ok := strings.Cut(rest, "`")
	if !ok {
		return nil
	}
	argv := servedArgv("magus " + span)
	if len(argv) < 2 || !strings.HasPrefix(argv[1], "-") {
		return nil
	}
	return argv[1:]
}

// redirectRemedy drops the redirect for the lever that does what it was for: --silent
// for a discard, --tee for stdout kept in a file.
func redirectRemedy(r redirectedMagus) (string, []types.NextStep) {
	if r.bin == "" {
		return "", nil
	}
	format := magusOutputFormat(r.args)
	var flags []string
	var lead, why string
	switch {
	case r.file == "/dev/null":
		lead = fmt.Sprintf("`%s %s` discards the diagnostics a failure prints.", r.verb, r.dest)
		why = "--silent says nothing until something fails, then prints what the redirect would have discarded."
		if !magusFlag(r.args, "s", "silent") {
			flags = []string{"--silent"}
		}
	case r.stdout && r.file != "" && !magusFlag(r.args, "tee"):
		lead = fmt.Sprintf("`%s %s` keeps console text, which is not a format anything should parse.", r.verb, r.dest)
		why = "--tee writes the structured record to the file and still prints it."
		switch format {
		case "":
			structured := "json"
			if words := magusSubcommandWords(r.args); len(words) > 0 && isRunVerb(words[0]) {
				structured = "jsonl"
			}
			flags = []string{"-o", structured, "--tee", r.file}
		case "json", "jsonl":
			flags = []string{"--tee", r.file}
		default:
			return "", nil
		}
	default:
		return "", nil
	}
	return lead, []types.NextStep{hint.NextForDenyRemedy(string(denyRuleOutputRedirect), magusWithFlags(r.args, flags...), why)}
}

// rawToolRemedy is the spell op run bare, when the typed command is the op's own. A
// rewriting form is left to the prose: its charm belongs on the workspace's target.
func rawToolRemedy(deps Dependencies, c hint.Invocation, match toolMatch) (string, []types.NextStep) {
	if !match.exact || match.rewrites || helpRequest(deps, c) {
		return "", nil
	}
	lead := fmt.Sprintf("magus guard denied `%s`; the %s spell runs it cached, sandboxed and tracked by affected.", elideCommand(resolvedCommand(c)), match.spell)
	return lead, []types.NextStep{hint.NextForDenyRemedy(string(denyRuleRawTool),
		hint.Run.Argv(fmt.Sprintf("%s::%s", match.spell, match.operation)),
		"the op runs the same command in the project you are in.")}
}

// stageAllRemedy serves the list-then-stage pipeline for the same operands. `git add .` is
// left to the prose: it stages the working directory's subtree, which no ls-files
// spelling equals.
func stageAllRemedy(command string, d Dialect) (string, []types.NextStep) {
	cmds, ok := ParseCommandsDialect(command, d)
	if !ok {
		return "", nil
	}
	for _, c := range cmds {
		if c.Name != "git" || len(c.Args) == 0 || c.Args[0] != "add" || !slices.ContainsFunc(c.Args[1:], isStageAllOperand) {
			continue
		}
		argv := make([]string, 0, len(c.Args)+4)
		if slices.Contains(c.Args[1:], "-A") || slices.Contains(c.Args[1:], "--all") {
			argv = append(argv, "--include-untracked")
		}
		argv = append(argv, "--include-generated")
		for _, a := range c.Args[1:] {
			switch {
			case a == ".":
				return "", nil
			case a == "-A" || a == "--all" || a == "--" || isStageAllOperand(a):
			case strings.HasPrefix(a, "-"):
				return "", nil
			default:
				argv = append(argv, a)
			}
		}
		argv = append(argv, "-o", "name")
		step := hint.NextForDenyRemedy(string(denyRuleStageAll), hint.VCSLsFiles.Argv(argv...),
			"ls-files lists the source changes with the outputs they produced and names what it left out; git stages exactly that list.")
		step.Run += " | git add --pathspec-from-file=-"
		return "`git add` of everything sweeps outputs and other work you did not edit into the commit.", []types.NextStep{step}
	}
	return "", nil
}

// foreignWaitFires reports a sleeping while or until loop whose condition probes a
// process by pid or through magus's pool and job rows, which a caller's own backgrounded
// command never needs: the host announces that one's end.
func foreignWaitFires(command string, d Dialect) bool {
	found := false
	eachScript(command, d, func(sf *scriptFile) bool {
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			loop, ok := n.(*syntax.WhileClause)
			if found || !ok || !runsSleeper(loop.Do, d) {
				return !found
			}
			for _, cond := range loop.Cond {
				syntax.Walk(cond, func(m syntax.Node) bool {
					if call, ok := m.(*syntax.CallExpr); ok {
						found = found || slices.ContainsFunc(peelWrappers(literalWords(call.Args), d), probesForeignProcess)
					}
					return !found
				})
			}
			return !found
		})
		return !found
	})
	return found
}

// probesForeignProcess reports `kill -0`, a process-table read, or a magus read of the
// pool or a job.
func probesForeignProcess(c hint.Invocation) bool {
	switch filepath.Base(c.Name) {
	case "kill":
		return slices.Contains(c.Args, "-0")
	case "pgrep", "pidof", "ps":
		return true
	}
	if !isMagusInvocation(c) {
		return false
	}
	words := magusSubcommandWords(c.Args)
	return hint.ServerStatus.MatchedBy(words) || hint.LsJobs.MatchedBy(words) || hint.DescribeJob.MatchedBy(words) ||
		(len(words) > 0 && words[0] == "job")
}

// mintedLogNote names where the output already lives, and ONLY for a verb that mints one.
//
// A target run persists its whole log and prints a ref for it, so capturing the console is
// redundant there and saying so is the point. Every other verb mints nothing: `magus ls`
// has no ref and no run log, so offering `query output <ref>` would send the reader after
// an id that does not exist. That is the same failure the flat menu made on the pipe rule,
// and it is worth more care here because the suggestion LOOKS specific.
func mintedLogNote(verb string) string {
	head, _, _ := strings.Cut(verb, " ")
	if !isRunVerb(head) {
		return ""
	}
	return fmt.Sprintf("\nThe run already wrote its full log: `%s` reads it back, and a failure prints the .magus/logs/ path itself.", hint.QueryOutput.With("<ref>"))
}

var (

	// ADVISE, never deny: reading the revision is legitimate, and checkpoint is a
	// strict SUPERSET rather than a substitute, so there is nothing to block. That
	// also rules out the third deny trigger, which needs an exact equivalent.
	checkpointGuardContext    = fmt.Sprintf("magus workspace: `%s` identifies the working state, dirty or clean, so a later reader knows what the work was looking at.", hint.VCSCheckpoint.String())
	checkpointGuardContextWhy = "`-o name` prints `<revision>` clean, `<revision>+<digest>` dirty. It PRINTS; the value reaches a store only when you register it with a lease or record it with `magus session checkpoint`.\n" +
		"A revision alone cannot identify a DIRTY tree: two workers on the same commit with different uncommitted work read as identical, and the patch digest is what separates them. checkpoint RESOLVES AND RECORDS with no tag, no stash, no ref, and no file, so one nobody keeps has cost nothing."

	// ADVISE, never deny: re-resolving dependencies is legitimate work with no
	// exact magus equivalent to route to, so the third deny trigger does not apply.
	// It is here because update is under-discoverable (a reserved charm nothing
	// prompts for), and a lockfile refreshed outside magus is a write the cache and
	// the affected set never saw.
	//
	// The covering TARGET is not named and cannot be: update is magus vocabulary,
	// but which target carries the dependency work is the workspace's.
	//
	// Shared with the raw-tool deny, which appends it when the denied command is
	// also a re-resolution (`go mod tidy` is both), so the charm is named whichever
	// rule answers first.
	updateAdvice = fmt.Sprintf("Run the covering target with the update charm (`%s`) so the dependency rewrite happens inside magus, cached and visible to affected tracking. `%s` lists what this workspace defines.\n"+
		"update is the reserved charm for moving PINNED UPSTREAM state forward, the way rw covers derived output: reproducible from a clean checkout is rw, dependent on what a registry or a vulnerability feed serves today is update. ci strips both, so a gate verifies the committed lockfile rather than refreshing it.",
		hint.Run.With("<target>:update", "<project>"), hint.DescribeTargets.String())
	updateGuardContext    = fmt.Sprintf("magus workspace: run the covering target with the update charm (`%s`) so magus sees the dependency rewrite.", hint.Run.With("<target>:update", "<project>"))
	updateGuardContextWhy = updateAdvice

	// Advice, not a deny: a raw install is correct, only uncached. "install" is the
	// project's own top-level target (magusfile convention, not a spell op name: a
	// spell's install op is named per binary, pnpm-install/go-mod-download/...).
	installGuardContext = fmt.Sprintf("magus workspace: `%s` runs the same install, keyed on the lockfile, and replays it when nothing changed.", hint.Run.With("install", "<project>..."))

	// Advice, not a deny: it wastes a line, it does not break anything.
	echoOnSuccessAdvice = "Drop the `&& echo ...` and read the exit status: it already says the command passed, and a message that prints only on success adds nothing."

	// Advise, not deny: timing a command is legitimate, and the point is that magus
	// already answered the question better than the shell can.
	timedMagusAdvice    = "magus workspace: magus times itself; drop `-s` and it prints each target's duration and whether it was cached or ran."
	timedMagusAdviceWhy = "Each target prints a `(cached, 320ms)` or `(ran, 5m28s)` verdict. `time` around a silent run measures the wall clock magus already reported, and hides which targets replayed, which is usually the thing being asked."
)

// denyWholeTree refuses an operation that discards the whole tree, op naming which
// one: in the reason and, for the same reason as above, in the rule.
func denyWholeTree(op string) ShellVerdict {
	return ShellVerdict{
		Deny: fmt.Sprintf("whole-tree %s destroys uncommitted work, a concurrent agent's included; verify in place: `%s`.", op, hint.Run.With("<target>", "<project>")),
		Why: fmt.Sprintf("No magus run needs a clean tree, and `%s` covers everything the diff reaches. "+
			"If you truly need a pristine tree, use %s.", hint.Affected.With("ci"), scratchCheckout(op)),
		Rule: denyRule{Name: denyRuleWholeTree, Arg: op},
	}
}

// scratchCheckoutFor names the disposable checkout for the backend op belongs to. This
// line used to say "a throwaway git worktree" unconditionally, which is advice an hg or
// sl user cannot follow, and the guard now denies their commands too, so it would be the
// first thing they were told and it would be wrong.
//
// Only git gets a verb, because only git has one for this. Naming `hg share` would point
// at an extension that may not be enabled; a clone is what always works.
func scratchCheckout(op string) string {
	if strings.HasPrefix(op, "git ") {
		return "a throwaway `git worktree add`"
	}
	return "a throwaway clone"
}

// magusInvokes reports whether any resolved command runs magus carrying all of the given
// words among its arguments.
//
// Position-free among magus's OWN arguments on purpose: magus accepts its global flags
// before the verb, so `magus --root . notes edit x` and `magus -o json diff --ack` are the
// same invocations the anchored patterns are written for, and both walked past them. Tokens
// after a bare `--` are passed through to a spell's tool, not read by magus, so they are
// excluded: otherwise `magus run go::go-test . -- notes edit` reads as note-authoring.
func magusInvokes(cmds []hint.Invocation, words ...string) bool {
	for _, c := range cmds {
		if c.Name != "magus" {
			continue
		}
		args := c.Args
		if i := slices.Index(args, "--"); i >= 0 {
			args = args[:i]
		}
		if !slices.ContainsFunc(words, func(w string) bool { return !slices.Contains(args, w) }) {
			return true
		}
	}
	return false
}

// ruleFires asks a parsed rule when the line parsed, and its pattern when it did not.
//
// The fallback is for a line the shell parser rejects, not a second opinion: a rule that
// consulted both would keep every false positive the pattern has, which is the whole reason
// these moved. An unparseable line is rare and cannot be judged structurally at all, so
// there the pattern is the only answer available.
func ruleFires(cmds []hint.Invocation, parsed bool, command string,
	rule func([]hint.Invocation) bool, fallback *regexp.Regexp,
) bool {
	if parsed {
		return rule(cmds)
	}
	return fallback.MatchString(command)
}

// notesWriteVerbs are the `magus notes` subcommands that AUTHOR a note; `ls`, `get` and
// `verify` read and stay allowed.
var notesWriteVerbs = []string{"edit", "capture"}

// notesWriteFires is magusRuleFires over a set of verbs, which it cannot reuse because
// magusInvokes requires every word it is handed and these verbs are alternatives.
func notesWriteFires(cmds []hint.Invocation, parsed bool, command string) bool {
	if !parsed {
		return notesWriteRe.MatchString(command)
	}
	return slices.ContainsFunc(notesWriteVerbs, func(verb string) bool {
		return magusInvokes(cmds, "notes", verb)
	})
}

// agentSignOffFires is magusRuleFires over two shapes it cannot express as one word set:
// minting a read receipt (`diff --ack`) and closing an attention request (`session
// attention answer`) are verbs recording different acts, but both record that a PERSON
// did something, so one rule and one deny cover both rather than a third rule per verb.
func agentSignOffFires(cmds []hint.Invocation, parsed bool, command string) bool {
	if !parsed {
		return agentSignOffRe.MatchString(command)
	}
	return magusInvokes(cmds, "diff", "--ack") || magusInvokes(cmds, "session", "attention", "answer") ||
		magusInvokes(cmds, "session", "advise") || magusInvokes(cmds, "session", "retract")
}

// hookImpersonationVerdicts is hook-impersonation's denial of a line, empty when it does
// not fire.
func hookImpersonationVerdicts(cmds []hint.Invocation, parsed bool, command string) []ShellVerdict {
	if !hookImpersonationFires(cmds, parsed, command) {
		return nil
	}
	return []ShellVerdict{{Deny: denyHookImpersonation, Why: denyHookImpersonationWhy, Rule: denyRule{Name: denyRuleHookImpersonation}}}
}

// hookImpersonationFires reports a line that runs what only a host's hook runs. A host
// starts its hooks itself, so their own command lines are never judged.
func hookImpersonationFires(cmds []hint.Invocation, parsed bool, command string) bool {
	return ruleFires(cmds, parsed, command, func(cmds []hint.Invocation) bool {
		return slices.ContainsFunc(cmds, func(c hint.Invocation) bool {
			return isMagusInvocation(c) && (posesAsHook(c.Args) || runsHookGlue(c.Args))
		})
	}, hookImpersonationRe)
}

// hookOnlyFlags are the `magus shell` flags that name a caller or file as one.
var hookOnlyFlags = []string{flags.FlagShellSession, flags.FlagShellAgent, flags.FlagShellAgentName, flags.FlagShellAfterCall}

// posesAsHook reports a magus argv whose `magus shell` names its caller or reads stdin,
// as it does with no operand. An operand holding an envelope names its caller too. A dry
// run records nothing.
func posesAsHook(args []string) bool {
	words, set := shellArgv(args)
	if len(words) == 0 || words[0] != hint.Shell.Leaf() || set["dry-run"] || set["h"] || set["help"] {
		return false
	}
	if len(words) == 1 || slices.ContainsFunc(hookOnlyFlags, func(name string) bool { return set[name] }) {
		return true
	}
	var envelope map[string]any
	return codecjson.Unmarshal([]byte(words[1]), &envelope) == nil && envelope != nil
}

var shellCommandFlags = sync.OnceValue(func() *flag.FlagSet {
	fs := flag.NewFlagSet(hint.Shell.Leaf(), flag.ContinueOnError)
	flags.BindShell(fs)
	return fs
})

// shellArgv is the words of a `magus shell` argv and the flags it leaves set. A flag that
// takes a value takes the next word whatever it looks like, so `--session --dry-run` names
// a session and is no dry run.
func shellArgv(args []string) (words []string, set map[string]bool) {
	set = map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(words, args[i+1:]...), set
		}
		if len(a) < 2 || a[0] != '-' {
			words = append(words, a)
			continue
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(a[1:], "-"), "=")
		if name == "u" {
			name = "dry-run"
		}
		takesValue, _ := MagusFlagTakesValue(name)
		if f := shellCommandFlags().Lookup(name); f != nil {
			b, isBool := f.Value.(interface{ IsBoolFlag() bool })
			takesValue = !isBool || !b.IsBoolFlag()
		}
		on, err := strconv.ParseBool(value)
		set[name] = takesValue || !joined || err != nil || on
		if takesValue && !joined {
			i++
		}
	}
	return words, set
}

// runsHookGlue reports a magus argv that runs a harness glue script: any file where magus
// installs glue, or one named as the glue it ships. Checking or testing one runs no hook.
func runsHookGlue(args []string) bool {
	words := magusSubcommandWords(args)
	if len(words) < 2 || words[0] != hint.Buzz.Head() || magusFlag(args, "check", "t", "test") {
		return false
	}
	script := filepath.ToSlash(filepath.Clean(words[1]))
	if strings.Contains("/"+script, "/.magus/harness/hooks/") {
		return true
	}
	_, err := agent.GlueAsset(agent.GlueSource + filepath.Base(script))
	return err == nil
}

// precedentIdentRe is the identifier shape the transcript mining classified as a
// precedent hunt: CamelCase, or snake_case with a real separator. A run of lowercase
// letters is as likely to be prose, and routing that to refs spends the session's one
// firing on a miss.
var precedentIdentRe = regexp.MustCompile(`^(?:[A-Za-z0-9]*[a-z0-9][A-Z][A-Za-z0-9]*|[a-z0-9]+(?:_[a-z0-9]+)+)$`)

// precedentIdentMin is the length floor from the same classifier. Short names collide
// with ordinary words often enough that the graph answer would be wrong as often as it
// was useful.
const precedentIdentMin = 6

// Evaluate applies the guard rules in severity order, against the facts deps supplies
// (the spell catalog the raw-tool rule matches against, among them).
//
// magus denies on three independent triggers and explains everything else:
//
//  1. it cannot be UNDONE: the whole-tree git rules;
//  2. it WRITES INTO THE WORKING TREE: codegen, formatters with -w/--fix,
//     dependency files, build output landing on a tracked path;
//  3. it has an EXACT WORKING EQUIVALENT: raw `go test` against `magus run test`.
//
// Trigger 2 is the firm one: reading through the wrong tool costs a cache hit,
// writing through it corrupts the workspace's account of itself. Trigger 3 is
// denied not because the command is dangerous but because the replacement is
// complete, which makes the deny free.
//
// A deny is only legitimate once the replacement it names actually works: the
// reverted grep deny removed a capability magus had nothing to route to. Do not
// add one without checking that path end to end.
func Evaluate(ctx context.Context, deps Dependencies, command string) ShellVerdict {
	d := effectiveDialect(deps.ShellDialect)
	builtin := evaluateRules(ctx, deps, command, d)
	// Here rather than in gitGuard, which answers for every backend and names no paths.
	if builtin.Deny != "" && builtin.Rule.Name == denyRuleStageAll {
		lead, next := stageAllRemedy(command, d)
		builtin = builtin.withRemedy(lead, next...)
	}
	// A built-in advisory is about this workspace, so a line that only touches paths
	// outside it has nothing to be advised about. Denies are exempt: each one decides for
	// itself whether a path outside the tree changes its answer, and so does a deny demoted
	// to advise. So is capture-filter: a host keeps its task captures outside the tree,
	// and what they hold is a run of it.
	if builtin.Deny == "" && builtin.Context != "" && !builtin.demoted && builtin.Kind != advisoryCaptureFilter && deps.scope.lineOutside(command, d) {
		builtin = ShellVerdict{}
	}
	v := strengthenWithWorkspace(builtin, matchWorkspaceShell(deps.ShellRules, command, d))
	// A remedy runs where the caller stands, and after a cd that is not where the refused
	// command would have run.
	if len(v.Next) > 0 && changesDirectory(command, d) {
		v.Next, v.Lead = nil, ""
	}
	// A deny refuses the WHOLE line, and the reason only ever discusses the one construct
	// that earned it. On a line holding several commands that reads as a partial refusal:
	// the writer fixes the named command and assumes the others ran. They did not.
	//
	// Measured 2026-09-08: five times in one session an edit was chained ahead of a magus
	// call carrying a redirect, the redirect denied, and the edit silently never happened,
	// each caught only when a later step failed for an unrelated-looking reason. The reason
	// text was correct and complete about the redirect every time. What it never said was
	// how much else went with it.
	if v.Deny != "" {
		v.Deny += servedScriptsNote(ctx, deps.scope.root, v.Rule.Name, command, d) + nothingRanNote(command, d)
	}
	return v
}

// servedScriptsNote is referenceScriptNote with the scripts declaring they replace a
// command the line runs, each named once.
func servedScriptsNote(ctx context.Context, root string, rule denyRuleName, command string, d Dialect) string {
	cmds, _ := ParseCommandsDialect(command, d)
	return scriptLines(servedScripts(ctx, root, rule, cmds))
}

// servedScripts is what the scripts index of the workspace at root serves for rule, then
// for each command shape cmds carry; rule "" asks only for the shapes.
func servedScripts(ctx context.Context, root string, rule denyRuleName, cmds []hint.Invocation) []types.NextStep {
	cacheDir := workspaceCacheDir(ctx, root)
	var next []types.NextStep
	if rule != "" {
		next, _ = hint.MatchScripts(cacheDir, hint.SituationRule+string(rule), nil)
	}
	for _, n := range hint.MatchReplaced(cacheDir, cmds, nil) {
		if !slices.ContainsFunc(next, func(o types.NextStep) bool { return o.ID == n.ID }) {
			next = append(next, n)
		}
	}
	return next
}

// scriptLines is one line per served script, each opening with a newline.
func scriptLines(next []types.NextStep) string {
	var b strings.Builder
	for _, n := range next {
		fmt.Fprintf(&b, "\nThis workspace's script for it, to %s: `%s`", n.Why, n.Run)
	}
	return b.String()
}

// workspaceCacheDir is where `magus graph build` wrote the scripts index of the workspace
// at root, "" outside one. It resolves as config.CacheDir does from the root's magus.yaml
// and the environment: the callers hold a root, not Dependencies.CacheDir.
func workspaceCacheDir(ctx context.Context, root string) string {
	if root == "" {
		return ""
	}
	cfg, err := config.LoadWorkspaceOnly(root)
	cfg, err = skipUnknownKeys(ctx, cfg, err)
	if err != nil || env.ApplyEnv(&cfg, os.Getenv) != nil {
		return ""
	}
	return config.CacheDir(root, cfg)
}

// changesDirectory reports a cd or pushd anywhere on the line, or a line that does not parse.
func changesDirectory(command string, d Dialect) bool {
	cmds, ok := ParseCommandsDialect(command, d)
	return !ok || slices.ContainsFunc(cmds, func(c hint.Invocation) bool {
		return isCdInvocation(c) || filepath.Base(c.Name) == "pushd"
	})
}

// nothingRanNote is the line a deny carries when it refused several commands at once, or ""
// for a single one, where the refusal already says it did not run.
func nothingRanNote(command string, d Dialect) string {
	if cmds, parsed := ParseCommandsDialect(command, d); parsed && len(cmds) > 1 {
		return fmt.Sprintf("\nnothing ran (%d commands)", len(cmds))
	}
	return ""
}

// evaluateRules grades every rule site on the line: a deny the workspace demoted is held
// while the rules after it take their turn, and outranks whatever advisory the line ends
// on.
func evaluateRules(ctx context.Context, deps Dependencies, command string, d Dialect) ShellVerdict {
	var held heldAdvice
	v := deps.grade(evaluateLine(ctx, deps, &held, command, d))
	return stronger(v, held.v)
}

// ends grades v, one rule site's verdict, and reports whether it ends the line's
// evaluation: a deny still refusing, or an advisory still speaking. A demoted deny is
// held instead.
func (h *heldAdvice) ends(deps Dependencies, v ShellVerdict) (ShellVerdict, bool) {
	v, _ = h.hold(deps, v)
	return v, v.Deny != "" || v.Context != "" && !v.demoted
}

// busyWaitVerdict is busy-wait's refusal of command, naming the bounded wait for a
// hosted CI run when command reads one.
func busyWaitVerdict(ctx context.Context, deps Dependencies, command string, d Dialect) ShellVerdict {
	wait := ShellVerdict{Deny: denyBusyWait, Why: denyBusyWaitWhy, Rule: denyRule{Name: denyRuleBusyWait}}
	if foreignWaitFires(command, d) {
		wait.Deny, wait.Why = denyBusyWaitForeign, denyBusyWaitForeignWhy
	} else {
		wait = wait.withRemedy(waitRemedy(ctx, deps, denyRuleBusyWait, command, d))
	}
	if hosted := hostedRunWait(command, d, configuredBackgroundLimits(deps).ceiling); hosted != "" {
		wait.Deny += " " + hosted
	}
	return wait
}

func evaluateLine(ctx context.Context, deps Dependencies, held *heldAdvice, command string, d Dialect) ShellVerdict {
	// The program rules judge PARSED commands; the rest read the line as written,
	// because they are about its SHAPE (a pipe, a redirect, a magus call in a
	// throwaway copy) rather than which program runs.
	//
	// A matched git rule that only ADVISES is held, not returned: returning here
	// let a trailing `git commit` downgrade a deny to an advisory. Deny always
	// outranks advise, whichever rule saw the line first.
	cmds, parsed := ParseCommandsDialect(command, d)
	// The rules that route work through magus judge only the commands that do some.
	work := slices.DeleteFunc(slices.Clone(cmds), func(c hint.Invocation) bool { return helpRequest(deps, c) })
	// Authoring a note is refused before anything else, because it is the one rule whose
	// whole point is that it holds for EVERY kind of call: the path rule sees file writes, and
	// these verbs are commands.
	if notesWriteFires(cmds, parsed, command) {
		if v, ok := held.ends(deps, ShellVerdict{Deny: denyNotesAuthor, Why: denyNotesAuthorWhy, Rule: denyRule{Name: denyRuleNotesAuthor}}); ok {
			return v
		}
	}
	// Beside the notes rule and for the same reason: both refuse an agent AUTHORING a
	// human's statement, and both have to hold however the command is spelled.
	for _, verdict := range append(personOnlyVerdicts(cmds, parsed, command, deps.callDir, d), hookImpersonationVerdicts(cmds, parsed, command)...) {
		if v, ok := held.ends(deps, verdict); ok {
			return v
		}
	}
	// A credential rule, so it holds however the line is spelled, before any rule about shape.
	if credentialVerbFires(cmds, parsed, command) {
		if v, ok := held.ends(deps, ShellVerdict{Deny: denyCredentialVerb, Why: denyCredentialVerbWhy, Rule: denyRule{Name: denyRuleCredentialVerb}}); ok {
			return v
		}
	}
	// Both rewrite rules promise to leave a scratch file alone, and the promise has to hold
	// however the path was spelled, including relative to a scratch directory cd'd into.
	if ruleFires(cmds, parsed, command, sedInPlaceFires, sedInPlaceRe) && !rewriteStaysOutside(deps.scope, command, d) {
		if v, ok := held.ends(deps, ShellVerdict{Deny: denySedInPlace, Why: denySedInPlaceWhy, Rule: denyRule{Name: denyRuleSedInPlace}}); ok {
			return v
		}
	}
	if parsed && processSignalFires(work) {
		if v, ok := held.ends(deps, processSignalDenial(ctx, work)); ok {
			return v
		}
	}
	if busyWaitFires(command, d) {
		if v, ok := held.ends(deps, busyWaitVerdict(ctx, deps, command, d)); ok {
			return v
		}
	}
	// Before process-poll: a name lookup is refused for what it cannot prove, not for the
	// poll it may be part of.
	if parsed && processLookupFires(work) {
		if v, ok := held.ends(deps, processLookupVerdict); ok {
			return v
		}
	}
	// Beside busy-wait: both invent a waiter for work magus already tracks. This one is
	// the process-table form (pgrep/ps/pidof); that one is the sleep-loop form.
	if parsed && processPollFires(work) {
		poll := ShellVerdict{Deny: denyProcessPoll, Why: denyProcessPollWhy, Rule: denyRule{Name: denyRuleProcessPoll}}
		if lead, next := waitRemedy(ctx, deps, denyRuleProcessPoll, command, d); lead != "" {
			poll = poll.withRemedy(lead, next)
		} else {
			// The one-shot read, not --watch: a watch never exits, and a served command that
			// holds the caller's tool slot until it times out is the poll again.
			poll = poll.withRemedy("process-table reads and `kill -0` answer what the project lock already records.",
				hint.NextForDenyRemedy(string(denyRuleProcessPoll), hint.ServerStatus.Argv(),
					"status reads the live pool once and exits, where the process table only guesses at it."))
		}
		if v, ok := held.ends(deps, poll); ok {
			return v
		}
	}
	// The same poll with the loop left to the caller's next call.
	if parsed && sleepPollFires(work) {
		poll := ShellVerdict{Deny: denySleepPoll, Why: denySleepPollWhy, Rule: denyRule{Name: denyRuleSleepPoll}}
		if v, ok := held.ends(deps, poll.withRemedy(waitRemedy(ctx, deps, denyRuleSleepPoll, command, d))); ok {
			return v
		}
	}
	// Beside busy-wait too: each is a line that hangs past the tool timeout and goes on
	// waiting in the background. The backtick is judged first because a stray one is how a
	// filter loses its file operand in the first place.
	if backtickSubstFires(command, d) {
		if v, ok := held.ends(deps, ShellVerdict{Deny: denyBacktickSubstitution, Why: denyBacktickSubstitutionWhy, Rule: denyRule{Name: denyRuleBacktickSubstitution}}); ok {
			return v
		}
	}
	for _, reader := range readerVerdicts(cmds, parsed, command, d, deps.callDir) {
		if v, ok := held.ends(deps, reader); ok {
			return v
		}
	}
	// Beside busy-wait for the other half of the same story: that rule refuses WAITING on
	// a task capture, this one advises against trimming it once it arrives. It is held
	// until every deny has had its turn, then answers above the search advisories, which
	// would otherwise speak for the grep and say nothing about what it was cutting away.
	var captureAdvice ShellVerdict
	if parsed && captureFilterFires(cmds, command, d) {
		captureAdvice = ShellVerdict{Context: captureFilterAdvice, Why: captureFilterAdviceWhy, Kind: advisoryCaptureFilter, Brief: captureFilterBrief}
	}
	if interp, ok := interpreterScripting(cmds, parsed, command); ok {
		if v, ok := held.ends(deps, interpreterScriptVerdict(interp)); ok {
			return v
		}
	}
	// A Buzz program's proc calls start commands this line never spells, so each one is
	// judged here as the line it would be typed as.
	if v, ok := buzzSpawnVerdict(ctx, deps, held, command, d); ok {
		return v
	}
	var advisory, chained ShellVerdict
	// Held rather than returned, like the git advisories below: the rules that name a
	// command outrank a deny about how commands are joined.
	if v, ok := chainedRunVerdict(deps, command, d); ok {
		if v.Deny != "" {
			chained = v
		} else {
			advisory = v
		}
	}
	// A help request for a program documented never to run on one prints usage, so the
	// destructive-command rules have nothing to guard.
	grade := func(v ShellVerdict) (ShellVerdict, bool) { return held.ends(deps, v) }
	// The parse does not track a cd, so after one only a plain
	// relative path is proven narrower than the tree.
	vcsScope := deps.scope
	if changesDirectory(command, d) {
		vcsScope.dir = ""
	}
	if parsed && !helpOnlyLine(command, d) {
		if v, matched := gitGuard(cmds, vcsScope, grade); matched {
			if v.Deny != "" {
				return v
			}
			advisory = v
		}
		// Same bar, the other backends. Only the parsed path: their verbs have no unanchored
		// fallback because clean, update, revert, goto, restore and abandon are ordinary English
		// that a commit message or a skill body would carry, and matching prose is the
		// false positive gitGuard's own doc says the AST exists to avoid.
		if v, matched := nonGitVCSGuard(cmds, vcsScope, grade); matched {
			if v.Deny != "" {
				return v
			}
			advisory = v
		}
		// The push gate reads the verdict's rule, so a commit or add earlier on the line must
		// not speak in its place: `git commit -m x && git push` reached the push ungated
		// because the commit's advisory was the one the line returned.
		if advisory.Rule.Name != advisoryPushGate && slices.ContainsFunc(cmds, isPush) {
			advisory = ShellVerdict{Context: pushGuardContext, Why: pushGuardContextWhy, Rule: denyRule{Name: advisoryPushGate}}
		}
	} else if !parsed {
		if v, matched := gitGuardFallback(command, grade); matched {
			if v.Deny != "" {
				return v
			}
			advisory = v
		}
	}

	rawToolCmd, rawToolDeny := firstRawToolDenied(deps, command)
	piped, pipedRead := magusPipedToFilter(command, d)
	redir := magusRedirect(command, d)
	// In this order, each graded in turn: a demoted one hands the line to the next.
	if magusInThrowawayCopy(command, d) {
		if v, ok := held.ends(deps, ShellVerdict{Deny: throwawayCopyDeny, Why: throwawayCopyDenyWhy, Rule: denyRule{Name: denyRuleThrowawayCopy}}); ok {
			return v
		}
	}
	if rawToolDeny {
		match, _ := rawToolMatch(deps, rawToolCmd)
		d := denial{
			Say: fmt.Sprintf("run it through magus: `%s`.", hint.Run.With(fmt.Sprintf("<target>%s", charmSuffix(match)), "<project>")),
			Why: fmt.Sprintf("`%s` lists this workspace's targets. Tool flags go after `--`: `%s`.\n%s",
				hint.DescribeTargets.With("-o", "name"),
				hint.Run.With(fmt.Sprintf("%s::%s", match.spell, match.operation), "[<project>]", "--", "<tool-args>"),
				runGuardContext),
		}
		// `go mod tidy` is both a covered spell op and a dependency re-resolution.
		// Routing into magus without naming the charm that makes the write legal sends
		// the reader to a target that would refuse to do it.
		//
		// The WHOLE line is scanned, not just the denied command: `go test ./... &&
		// npm update` denies on the first half, and the reader was never told the
		// second half rewrites a lockfile.
		if isDependencyMutation(rawToolCmd) {
			d.Say = fmt.Sprintf("run it with the update charm: `%s`.", hint.Run.With("<target>:update", "<project>"))
		}
		if isDependencyMutation(rawToolCmd) || slices.ContainsFunc(work, isDependencyMutation) {
			d.Why += fmt.Sprintf("\n%s", updateAdvice)
		}
		v := ShellVerdict{
			Deny: explainDeny(command, rawToolCmd, d.Say),
			Why:  d.Why,
			Rule: denyRule{Name: denyRuleRawTool, Arg: resolvedCommand(rawToolCmd)},
		}
		// Not for a dependency rewrite: its covering target carries the update charm,
		// which a spell op cannot.
		if !isDependencyMutation(rawToolCmd) {
			lead, next := rawToolRemedy(deps, rawToolCmd, match)
			v = v.withRemedy(lead, next...)
		}
		if v, ok := held.ends(deps, v); ok {
			return v
		}
	}
	if inv, why, ok := toolCacheUnscoped(deps.scope, command, d); ok {
		if v, ok := held.ends(deps, ShellVerdict{
			Deny: explainDeny(command, inv, fmt.Sprintf("[%s] %s; run `magus run golangci-lint <project>`, which keeps the cache in %s",
				types.ToolCacheUnscoped, why, filepath.Join(deps.scope.root, ".magus", "golangci-lint"))),
			Why:  "A cache shared with other checkouts answers from their results and hides findings this checkout would report: one shared lint cache held 10,202 paths from 5 other checkouts.",
			Rule: denyRule{Name: denyRuleRawTool, Arg: resolvedCommand(inv)},
		}); ok {
			return v
		}
	}
	if piped.ok {
		lead, next := pipeRemedy(piped)
		answer := pipeAnswer(piped)
		if v, ok := held.ends(deps, ShellVerdict{Deny: answer.Say, Why: answer.Why, Rule: denyRule{Name: denyRuleOutputPipe}}.withRemedy(lead, next...)); ok {
			return v
		}
	}
	if redir.ok {
		lead, next := redirectRemedy(redir)
		if v, ok := held.ends(deps, ShellVerdict{Deny: redirectDeny(redir.verb, redir.dest), Rule: denyRule{Name: denyRuleOutputRedirect}}.withRemedy(lead, next...)); ok {
			return v
		}
	}
	if chained.Deny != "" {
		if v, ok := held.ends(deps, chained); ok {
			return v
		}
	}
	if name, msg, ok := misconfiguredMagusEnv(command, d, 0); ok {
		if v, ok := held.ends(deps, ShellVerdict{Deny: denyMisconfiguredMagusEnv(msg), Rule: denyRule{Name: denyRuleUnknownEnv, Arg: name}}); ok {
			return v
		}
	}
	if v, ok := unknownMagusArgv(deps, work); ok {
		if v, ok := held.ends(deps, v); ok {
			return v
		}
	}
	// Below the rules that name what the magus call does, whose remedies keep the
	// wrapper: the next call is judged here once they are fixed.
	var timeoutAdvice ShellVerdict
	if v, ok := magusTimeoutVerdict(command, d); ok {
		if v.Deny == "" {
			timeoutAdvice = v
		} else if v, ok := held.ends(deps, v); ok {
			return v
		}
	}
	// Below the rules that name the command itself: on `go test ./...; echo $?` the raw
	// tool is the correction worth reading first.
	if echo := exitStatusEchoFires(command, d); echo != exitEchoNone {
		if v, ok := held.ends(deps, ShellVerdict{Deny: exitEchoDenial(echo), Rule: denyRule{Name: denyRuleExitStatusEcho}}); ok {
			return v
		}
	}
	if timeoutAdvice.Context != "" {
		return timeoutAdvice
	}
	if captureAdvice.Context != "" {
		return captureAdvice
	}
	if pipedRead.ok {
		a := graphPipeAdvice(pipedRead)
		return ShellVerdict{Context: a.Say, Why: a.Why, Kind: advisoryGraphPipe, Brief: graphPipeBrief}
	}
	if parsed {
		if v, ok := readVerdict(deps, command, d); ok {
			if v, ok := held.ends(deps, v); ok {
				return v
			}
		}
		if v, ok := grepReaderVerdict(deps, cmds); ok {
			if v, ok := held.ends(deps, v); ok {
				return v
			}
		}
	}
	switch {
	case parsed && slices.ContainsFunc(work, isDependencyMutation):
		return ShellVerdict{Context: updateGuardContext, Why: updateGuardContextWhy, Rule: denyRule{Name: advisoryDependencyUpdate}}
	case parsed && slices.ContainsFunc(work, func(c hint.Invocation) bool { return installAdvised(deps, c) }):
		return ShellVerdict{Context: installGuardContext, Rule: denyRule{Name: advisoryDependencyInstall}}
	case ruleFires(cmds, parsed, command, sourceReadFires, sourceReadRe):
		return ShellVerdict{Context: sourceReadAdvice, Why: sourceReadAdviceWhy, Kind: advisorySourceRead, Brief: sourceReadBrief}
	}
	// Each translation weighs a stale graph itself: a listing proved against the disk holds
	// at any revision, and a diagnostic code is symbol-search's.
	if v, ok := translateVerdict(deps, cmds); ok {
		if v, ok := held.ends(deps, v); ok {
			return v
		}
	}
	if v, ok := searchVerdict(ctx, deps, cmds); ok {
		if v, ok := held.ends(deps, v); ok {
			return v
		}
	}
	switch {
	case echoOnSuccessRe.MatchString(command):
		return ShellVerdict{Context: echoOnSuccessAdvice, Rule: denyRule{Name: advisoryEchoOnSuccess}}
	case timedMagusRe.MatchString(command):
		return ShellVerdict{Context: timedMagusAdvice, Why: timedMagusAdviceWhy, Rule: denyRule{Name: advisoryTimedMagus}}
	}
	// Nothing denied, so a held git advisory is the answer after all.
	return advisory
}

// charmSuffix spells the rewrite charm into the suggested target, because the same target
// answers both forms and routing a rewrite at the checking one sends it at a target that
// would refuse to do it. The charm is named rather than the target: a workspace calls its
// targets whatever it likes, and `rw` is magus's own vocabulary. A check needs no suffix,
// which is why only the rewrite arm spends a word on it.
func charmSuffix(match toolMatch) string {
	if match.rewrites {
		return ":rw"
	}
	return ""
}
