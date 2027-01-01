package guard

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs/evidence/coverage"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// workspaceCommandRule is the GuardJudgment.Rule an unnamed magus\guard.command answer carries, in the
// namespace workspace shell rules already use so a reader can tell it from a built-in.
const workspaceCommandRule = workspaceShellPrefix + "command"

// advisoryCommandRuleFailed names the notice that a workspace command rule judged nothing.
// Each distinct set of failures is told in full once per session, since the rule stays
// broken on every command until someone edits it.
const advisoryCommandRuleFailed hint.MarkerKind = "workspace-command-failed"

// workspaceRuleRecord is what the trail keeps about how a workspace command or write rule
// judged.
type workspaceRuleRecord struct {
	// decidedBy is the side whose answer stands, "" when the rule changed nothing.
	decidedBy string
	failures  []recorder.RuleFailure
}

// commandRuleInput is the one shell command the workspace rule is asked about, with who
// sent it.
type commandRuleInput struct {
	command     string
	description string
	dialect     Dialect
	// preauth is the served `next` that already cleared this command, "" for any other.
	preauth string
	lease   string
	// mcpTool is the magus MCP tool the command is the rendering of, "" for a shell line.
	mcpTool string
	// readOnly is an mcpTool call that only reads, which the command it renders as does
	// not always show.
	readOnly bool
}

// gradeWorkspaceCommand asks the workspace's magus\guard.command rule about a command the
// built-in rules did not deny, and merges its answer the way the spawn rule's is merged:
// strengthen only.
//
// A built-in ask is still graded: the person approves the one thing the ask names, so a
// deny elsewhere on the line must replace it rather than ride through on that approval.
//
// A command magus itself served stays served: the rule's advice stands down on it as every
// advisory does, while its deny still holds, like the other workspace-wide denies.
//
// The cost and stall rules are graded first: they too only add, and they read the
// verdict every compiled rule reached.
func gradeWorkspaceCommand(ctx context.Context, deps Dependencies, judged verdict.Judgment, in commandRuleInput, who hookAttribution, at location) (verdict.Judgment, workspaceRuleRecord) {
	judged = gradeStall(deps, gradeMainCommand(ctx, deps, judged, in, who, at), in.lease, at)
	if judged.Decision == verdict.Deny {
		return judged, workspaceRuleRecord{}
	}
	other := pullRequestWorkspace(deps, in, at)
	if deps.CommandRule == nil && deps.ApprovedCommandRule == nil && deps.LoadFailure == nil && other == "" {
		return judged, workspaceRuleRecord{}
	}
	facts := hint.NewGate(at.cacheDir, who.factsKey())
	req := commandRequest(ctx, in, who, at, facts)
	req.OwnedCheckouts = ownedCheckouts(ctx, deps, at)
	placeMovedCall(&req, in, at)
	if deps.CheckoutState != nil {
		if site, ok := locateCheckout(in.command, in.dialect, cmp.Or(at.dir, at.workspace)); ok {
			req.Checkout = deps.CheckoutState(ctx, site.dir)
		}
	}
	req.Push = commandPush(ctx, deps, in, at)
	req.OtherWorkspace = other
	judged, record := askCommandRule(ctx, deps, judged, in, req, who, at, facts)
	if other == "" || judged.Decision == verdict.Deny {
		return judged, record
	}
	// The pull request is another repository's, so its own policy judges it too, and
	// refuses it when that policy does not load.
	theirs := deps.RulesOf(ctx, other)
	site := locateHook(theirs, other)
	if site.cacheDir == "" {
		judged.Decision, judged.Context = verdict.Deny, ""
		judged.Reason = fmt.Sprintf("the workspace at %s, whose policy judges this pull request, has no cache directory magus can find; `%s -C %s %s` names what is wrong",
			other, hint.BinaryName(), shellQuoted(other), hint.Ls.Leaf())
		judged.Rule = string(denyRulePolicyUnloaded)
		return judged, workspaceRuleRecord{decidedBy: decidedByBuiltin, failures: record.failures}
	}
	req.OtherWorkspace = ""
	judged, asked := askCommandRule(context.WithValue(ctx, locationKey{}, site), theirs, judged, in, req, who, site, hint.NewGate(site.cacheDir, who.factsKey()))
	if judged.Decision == verdict.Deny {
		judged.Reason = fmt.Sprintf("the policy of %s refuses this pull request: %s", other, judged.Reason)
	}
	return judged, workspaceRuleRecord{decidedBy: cmp.Or(asked.decidedBy, record.decidedBy), failures: slices.Concat(record.failures, asked.failures)}
}

// askCommandRule asks deps' command rule about req and merges its answer into judged.
func askCommandRule(ctx context.Context, deps Dependencies, judged verdict.Judgment, in commandRuleInput, req types.CommandRequest, who hookAttribution, at location, facts hint.Gate) (verdict.Judgment, workspaceRuleRecord) {
	if deps.CommandRule == nil && deps.ApprovedCommandRule == nil && deps.LoadFailure == nil {
		return judged, workspaceRuleRecord{}
	}
	bind := func(rule workspace.CommandRule) ruleCall {
		if rule == nil {
			return nil
		}
		return func(ctx context.Context) (verdict.Verdict, error) { return rule(ctx, req, facts) }
	}
	var resolve func(context.Context) (ruleCall, error)
	if deps.ApprovedCommandRule != nil {
		resolve = func(ctx context.Context) (ruleCall, error) {
			rule, err := deps.ApprovedCommandRule(ctx)
			return bind(rule), err
		}
	}
	ctx = coverage.WithReader(ctx, guardUnverified(deps))
	asked := askWorkspaceRules(ctx, seamCommand, deps, resolve, bind(deps.CommandRule))
	denied := asked.denyShort(ctx, func() judgedCall { return commandCall(ctx, in, at) }, at)
	if in.preauth != "" && asked.answer.Decision != verdict.Deny {
		return judged, workspaceRuleRecord{failures: asked.failures}
	}
	decided := ""
	if judged.Decision != verdict.Defer {
		decided = decidedByBuiltin
	}
	judged, decided = applyWorkspaceAnswer(judged, decided, asked, workspaceCommandRule)
	if asked.by == "" {
		decided = ""
	}
	if denied {
		return judged, workspaceRuleRecord{decidedBy: decided, failures: asked.failures}
	}
	note := ruleFailureNote(ctx, ruleFailureReport{
		gate: hint.NewGate(at.cacheDir, who.callerKey()), seam: seamCommand, failures: asked.failures, answered: asked.answered, toldInFull: asked.lapse != nil, host: who.Host,
		judging: func() string { return judgingBinaryNote(ctx, deps, at, asked.loadFailure, in.lease) },
		lead:    loadFailureLead(ctx, deps.LoadFailure, at.workspace),
	})
	return applyRuleFailureNote(judged, note, advisoryCommandRuleFailed), workspaceRuleRecord{decidedBy: decided, failures: asked.failures}
}

// gatedVerb names, in backticks, the first call on the line that must wait while no side
// of the policy loads: a push, opening or merging a pull request, or a magus verb writing state other
// checkouts or magus versions read. "" for anything else, the rebuild included, and for a
// line that does not parse, which the built-ins already judge.
func gatedVerb(command string, d Dialect) string {
	cmds, ok := ParseCommandsDialect(command, d)
	if !ok {
		return ""
	}
	for _, c := range cmds {
		switch {
		case isPRCreate(c):
			return "`gh pr create`"
		case isPush(c):
			return fmt.Sprintf("%#q", vcsMutation(c))
		case filepath.Base(c.Name) == "gh" && len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "merge":
			return "`gh pr merge`"
		case isMagusInvocation(c):
			if verb := magusStateWrite(c.Args); verb != "" {
				return fmt.Sprintf("`magus %s`", verb)
			}
		}
	}
	return ""
}

// magusStateWrite is the state-writing verb a magus argv runs, "" for any other. The set
// is hack/policy/stale.buzz's stateWrite: a dry run, a streamed install and `init spell`
// write nothing shared.
func magusStateWrite(args []string) string {
	if magusFlag(args, "dry-run") {
		return ""
	}
	ops := magusSubcommandWords(args)
	if len(ops) == 0 {
		return ""
	}
	sub := ""
	if len(ops) > 1 {
		sub = ops[1]
	}
	switch {
	case ops[0] == "init" && sub != "spell":
		return "init"
	case ops[0] == "server" && sub == "start":
		return "server start"
	case ops[0] == "config" && sub == "set":
		return "config set"
	case ops[0] == "agent" && sub == "install" && !magusFlag(args, "tar"):
		return "agent install"
	case ops[0] == "agent" && sub == "harness" && len(ops) > 2 && (ops[2] == "install" || ops[2] == "apply" || ops[2] == "remove"):
		return "agent harness " + ops[2]
	}
	return ""
}

// commandRequest normalizes one shell command for the workspace rule. Every field is read
// from the envelope, parsed from the line, or taken from what magus recorded; none is
// inferred from the host.
func commandRequest(ctx context.Context, in commandRuleInput, who hookAttribution, at location, facts hint.Gate) types.CommandRequest {
	spawned := spawnedAs(facts, who.Agent)
	role, lease := actingRole(ctx, at, in.lease, spawned)
	thread, from, window := callerCost(at, who, in.lease, facts)
	buzz := measureBuzz(in.command, in.dialect, at, at.dir)
	return types.CommandRequest{
		Spawns:        buzz.spawns,
		Writes:        buzz.writes,
		Thread:        thread,
		ThreadFrom:    from,
		Orchestration: callerOrchestration(at, who, thread, from, in.lease),
		Window:        window,
		Host:          who.Host,
		Session:       who.Session,
		Command:       in.command,
		Description:   in.description,
		Commands:      commandInvocations(in.command, in.dialect, at.dir),
		Agent:         who.Agent,
		Parent:        spawned,
		Role:          role,
		Lease:         lease,
		Dir:           at.dir,
		Workspace:     at.workspace,
	}
}

// placeMovedCall moves req to the checkout a line enters before a push, a pull
// request call or a relink. The rule judges that tree. A directory only
// running the line can reveal leaves req where the host started and marks it
// Unplaced.
func placeMovedCall(req *types.CommandRequest, in commandRuleInput, at location) {
	moved := func(c hint.Invocation) bool {
		if isPush(c) || isPullRequestText(c) {
			return true
		}
		r, ok := parseTargetRun(c)
		return ok && runRelinks(at.declared().ix, r)
	}
	site, found, located := locateFirst(in.command, in.dialect, cmp.Or(at.dir, at.workspace), moved)
	req.Unplaced = found && !located
	if !found || !located || !site.relocated {
		return
	}
	if root := workspaceHolding(at, site.dir); root != "" {
		req.Dir, req.Workspace = site.dir, root
	}
}

// pullRequestWorkspace is the root of the workspace whose repository takes every pull
// request on the line, "" when that is the session's or in doubt. Without --repo gh
// picks at run time, and a URL overrides it.
func pullRequestWorkspace(deps Dependencies, in commandRuleInput, at location) string {
	if deps.RulesOf == nil || vcs.ConfiguredRemote(deps.PolicyRoot) == "" {
		return ""
	}
	calls, ok := locateCalls(in.command, in.dialect, cmp.Or(at.dir, at.workspace), isPullRequestText, false)
	if !ok || len(calls) == 0 {
		return ""
	}
	// The line walk skips a command substitution, which commandInvocations reads.
	all := 0
	for _, c := range commandInvocations(in.command, in.dialect, at.dir) {
		if isPullRequestText(hint.Invocation{Name: c.Program, Args: c.Args}) {
			all++
		}
	}
	if all != len(calls) {
		return ""
	}
	root := ""
	for _, c := range calls {
		site, located := placedPush(c)
		if !located || hasUnreadWord(c) || namesURL(c.inv) {
			return ""
		}
		_, repos, _ := ghOptions(c.inv.Args)
		found, err := workspace.FindRoot(site.dir)
		switch {
		case err != nil, len(repos) == 0, root != "" && found != root,
			!namesRepository(repos, found), namesRepository(repos[len(repos)-1:], deps.PolicyRoot):
			return ""
		}
		root = found
	}
	return root
}

// namesRepository reports whether each of repos, --repo values, is the repository the
// checkout at root was cloned from.
func namesRepository(repos []string, root string) bool {
	if vcs.ConfiguredRemote(root) == "" {
		return false
	}
	id, _ := vcs.StateKeys(root)
	return !slices.ContainsFunc(repos, func(repo string) bool {
		suffix := "/" + repo
		return !strings.Contains(repo, "/") || len(id) < len(suffix) || !strings.EqualFold(id[len(id)-len(suffix):], suffix)
	})
}

// namesURL reports a URL among the words of a pull request call that are not its text.
func namesURL(c hint.Invocation) bool {
	_, _, text := ghOptions(c.Args)
	for i, a := range c.Args {
		if !text[i] && strings.Contains(a, "://") {
			return true
		}
	}
	return false
}

// isPullRequestText reports `gh pr create` and `gh pr edit`, the calls whose text the
// workspace rule judges against the diff of the branch they describe.
func isPullRequestText(c hint.Invocation) bool {
	verb := ghPullRequestVerb(c)
	return verb == "create" || verb == "edit"
}

// actingRole is where a caller acting under lease, spawned as spawned, stands, and the
// lease's job row. A bound id the job store does not carry comes back with only its ID set,
// so the rule can tell a dangling binding from no binding. So does a row whose check the
// view cannot read, which is logged, since a rule given that row would otherwise judge it
// as one with no check.
func actingRole(ctx context.Context, at location, lease, spawned string) (types.AgentRole, *types.Job) {
	if lease == "" {
		return types.AgentRoleRoot, nil
	}
	row := job.Job{ID: lease}
	if rows, err := leaseRows(ctx, at); err == nil {
		for _, r := range rows {
			if r.ID == lease {
				// The rows are the pinned snapshot's own; the rule gets a copy it may keep.
				row = r.Clone()
				break
			}
		}
	}
	role := types.AgentRoleWorker
	if integrates(row, spawned, at.workspace) {
		role = types.AgentRoleIntegrator
	}
	view, err := types.NewJob(row)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("job %s's check could not be read for the workspace rule, which sees the row with its ID alone", lease), attr.Error(err), attr.Unchecked())
		view = types.Job{Job: job.Job{ID: lease}}
	}
	return role, &view
}

// commandInvocations resolves a shell line into the programs it runs, the way
// ParseCommandsDialect does, and marks each one a polling loop repeats (pollingLoop). Nil
// when the line does not parse.
//
// A wrapper's script (`sh -c 'while ...'`) is walked as its own script.
// It repeats when a polling loop of the outer line runs it.
func commandInvocations(command string, d Dialect, dir string) []types.CommandInvocation {
	var out []types.CommandInvocation
	moved := false
	repeating := map[*scriptFile]bool{}
	eachScript(command, d, func(sf *scriptFile) bool {
		scriptDir := ""
		if sf.parent == nil {
			scriptDir = dir
		} else {
			repeating[sf] = repeating[sf.parent] || pollsAround(sf.parent.file, sf.from, d)
		}
		var visit func(root syntax.Node, repeats bool)
		visit = func(root syntax.Node, repeats bool) {
			syntax.Walk(root, func(n syntax.Node) bool {
				switch n := n.(type) {
				case *syntax.WhileClause, *syntax.ForClause:
					if _, polls := pollingLoop(n, d); polls && !repeats && n != root {
						visit(n, true)
						return false
					}
				case *syntax.CallExpr:
					words := literalWords(n.Args)
					if _, handedOver := shellPayload(words); handedOver {
						return true
					}
					for _, inv := range peelWrappers(words, d) {
						out = append(out, types.CommandInvocation{
							Program: inv.Name,
							Args:    inv.Args,
							Repeats: repeats,
							Path:    programPath(n.Args, words, inv, scriptDir, moved),
							VCS:     vcsInvocation(inv),
						})
						if inv.Name == "cd" || inv.Name == "pushd" || inv.Name == "popd" {
							moved = true
						}
					}
				}
				return true
			})
		}
		visit(sf.file, repeating[sf])
		return true
	})
	return out
}

// pollsAround reports whether stmt sits inside a polling loop of f.
func pollsAround(f *syntax.File, stmt *syntax.Stmt, d Dialect) bool {
	inside := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if _, polls := pollingLoop(n, d); polls &&
			n.Pos().Offset() <= stmt.Pos().Offset() && stmt.End().Offset() <= n.End().Offset() {
			inside = true
		}
		return !inside
	})
	return inside
}

// vcsInvocation is inv split at its subcommand by the parser every built-in VCS rule reads,
// nil when inv is not git, hg, sl or jj.
func vcsInvocation(inv hint.Invocation) *types.VCSInvocation {
	if _, other := vcsGlobals[inv.Name]; !other && inv.Name != "git" {
		return nil
	}
	sub, rest := vcsSubcommand(inv)
	return &types.VCSInvocation{Tool: inv.Name, Subcommand: sub, Args: slices.Clone(rest)}
}

// programPath is the file inv runs when the line names it by a path, resolved against dir,
// or "" when that file is not known before the line runs. The program word is found by
// position: inv's arguments are the tail of words, so the word before them names it. A
// program reparsed out of a `-c` payload has no such word here and stays unknown.
func programPath(parts []*syntax.Word, words []string, inv hint.Invocation, dir string, moved bool) string {
	i := len(words) - len(inv.Args) - 1
	if i < 0 || path.Base(words[i]) != inv.Name || !slices.Equal(words[i+1:], inv.Args) {
		return ""
	}
	word := words[i]
	if !strings.Contains(word, "/") || strings.HasPrefix(word, "~") || !fixedPath(parts[i].Parts) {
		return ""
	}
	if filepath.IsAbs(word) {
		return filepath.Clean(word)
	}
	if dir == "" || moved {
		return ""
	}
	return filepath.Join(dir, word)
}

// fixedPath reports whether a word's value is fixed before the line runs: no variable,
// substitution or glob inside it. Stricter than literalOnly, which lets a glob through.
func fixedPath(parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(p.Value, "*?[") {
				return false
			}
		case *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !fixedPath(p.Parts) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
