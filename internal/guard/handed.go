package guard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// factsShellBlocksPending names the marker a root stop that hands the person a shell
// block leaves, and the person's next message clears. A marker kind on the facts gate, as
// factsLastRun is, so the retention sweep reaps it with the rest.
const factsShellBlocksPending hint.MarkerKind = "shell-blocks-pending"

// handedReply is what a stopping reply hands the person.
type handedReply struct {
	blocks []handedBlock
	// pending is true when the root's previous stop also handed a block and no message
	// from the person came between.
	pending bool
	// again is the host's report that a hook already refused this stop once.
	again bool
}

// handedBlock is one runnable shell block, with the refusal owed when the guard denies it.
type handedBlock struct {
	types.ShellBlock
	denied string
}

type handedReplyKey struct{}

// gradeHandedStop asks the workspace's stop rule about the stop in req, then refuses a
// handed sequence or denied block; judged stands when it denies already. The reply rides
// on ctx because gradeWorkspaceStop builds the rule's request without the hook's request.
func gradeHandedStop(ctx context.Context, deps Dependencies, req Request, judged verdict.Judgment, who hookAttribution, at location, lease string) (verdict.Judgment, handedReply) {
	facts := hint.NewGate(at.cacheDir, who.factsKey())
	h := readHandedReply(ctx, deps, req, at.dir, req.Input, facts, who.Agent, judged.Decision != verdict.Deny)
	judged = gradeWorkspaceStop(context.WithValue(ctx, handedReplyKey{}, h), deps, judged, req.Input, who, at, lease)
	if judged.Decision == verdict.Deny {
		return judged, h
	}
	if refused, ok := judgeHandedReply(ctx, deps, at.workspace, h); ok {
		return refused, h
	}
	return judged, h
}

// pinnedShellBlocks is the reply gradeHandedStop pinned on ctx, as the stop rule reads
// it, and nil and false when none was pinned.
func pinnedShellBlocks(ctx context.Context) ([]types.ShellBlock, bool) {
	h, _ := ctx.Value(handedReplyKey{}).(handedReply)
	if len(h.blocks) == 0 {
		return nil, h.pending
	}
	blocks := make([]types.ShellBlock, 0, len(h.blocks))
	for _, b := range h.blocks {
		blocks = append(blocks, b.ShellBlock)
	}
	return blocks, h.pending
}

// readHandedReply collects the runnable shell blocks the stop in raw hands the person,
// each judged as the person's call when judge is set. Only the root (agent "") reads the
// marker, since only its replies reach the person.
func readHandedReply(ctx context.Context, deps Dependencies, req Request, dir, raw string, facts hint.Gate, agent string, judge bool) handedReply {
	var h handedReply
	if agent == "" && facts.CacheDir() != "" {
		_, err := os.Stat(hint.MarkerPath(facts.CacheDir(), facts.Session(), factsShellBlocksPending))
		h.pending = err == nil
	}
	env, isStop := decodeStop(raw)
	if !isStop {
		return h
	}
	h.again = env.StopHookActive != nil && *env.StopHookActive
	for _, block := range shellBlocks(env.LastAssistantMessage) {
		cmd := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(block), "!"))
		if cmd == "" {
			continue
		}
		b := handedBlock{ShellBlock: types.ShellBlock{Text: cmd}}
		if judge {
			v := Judge(ctx, deps, Request{Input: cmd, DryRun: true, Dir: dir, Authority: req.Authority})
			b.Decision, b.Rule = v.Decision, v.Rule
			if v.Decision == verdict.Deny && !agentOnlyRule(v.Rule) {
				first, _, _ := strings.Cut(v.Reason, "\n")
				b.denied = fmt.Sprintf("this reply hands the person `%s`, a command the guard denies [%s]: %s\nA person's command reaches no hook, so fix the command before handing it over.",
					elideCommand(cmd), v.Rule, first)
			}
		}
		h.blocks = append(h.blocks, b)
	}
	return h
}

// judgeHandedReply refuses a stop whose reply hands the person a sequence (reply-blocks)
// or a block the guard denies (spawn-command). A stop following a refused one passes.
func judgeHandedReply(ctx context.Context, deps Dependencies, root string, h handedReply) (verdict.Judgment, bool) {
	if h.again {
		return verdict.Judgment{}, false
	}
	denied := ""
	for _, b := range h.blocks {
		if b.denied != "" {
			denied = b.denied
			break
		}
	}
	if reason, ok := replyBlocksRefusal(ctx, deps, root, h); ok {
		// The host lets the next stop through, so a denied block is named now or never.
		if denied != "" {
			reason += "\n" + denied
		}
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: reason, Rule: string(denyRuleReplyBlocks)}, true
	}
	if denied != "" {
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: denied, Rule: string(denyRuleBriefCommand)}, true
	}
	return verdict.Judgment{}, false
}

// replyBlocksRefusal is the reply-blocks reason for h, false when h hands no sequence.
// One block passes, `a && b` included. It does not when the root's last stop handed one
// too, or when it is a shell script.
func replyBlocksRefusal(ctx context.Context, deps Dependencies, root string, h handedReply) (string, bool) {
	var counted string
	joined := " The steps joined in one block (`a && b`) also pass."
	switch {
	case len(h.blocks) > 1:
		counted = fmt.Sprintf("this reply hands the person %d shell blocks to run one after another", len(h.blocks))
	case len(h.blocks) == 1 && h.pending:
		counted = "this reply hands the person a shell block, and so did this session's last stop, with no message from the person between them: that is 2 steps handed one at a time"
	case len(h.blocks) == 1 && handedShellScript(h.blocks[0].Text) != "":
		counted = "this reply hands the person " + handedShellScript(h.blocks[0].Text)
		joined = ""
	default:
		return "", false
	}
	var cmds []hint.Invocation
	for _, b := range h.blocks {
		parsed, _ := ParseCommands(b.Text)
		cmds = append(cmds, parsed...)
	}
	next := "`magus buzz <script> [-- args]`, one Buzz script holding every step"
	if served := servedScripts(ctx, root, denyRuleReplyBlocks, cmds); len(served) > 0 {
		next = fmt.Sprintf("`%s`, this workspace's script to %s", served[0].Run, served[0].Why)
	}
	graded := deps.grade(ShellVerdict{
		Deny: fmt.Sprintf("%s.\nHand the person one command: %s.%s", counted, next, joined),
		Rule: denyRule{Name: denyRuleReplyBlocks},
	})
	return graded.Deny, graded.Deny != ""
}

// handedShellScript names the shell script a handed block is, "" when the block is one
// command. A script file's language comes from its shebang when it can be read, else
// from its extension.
func handedShellScript(text string) string {
	f, err := parseFile(text, DialectBash)
	if err != nil {
		return ""
	}
	if len(f.Stmts) > 1 {
		return fmt.Sprintf("a shell script of %d commands to run", len(f.Stmts))
	}
	for _, run := range scriptRuns(text, DialectBash) {
		lang := run.lang
		if lang == scriptNone {
			body, _ := readScript(run.path)
			lang = detectScriptLang(run.path, body)
		}
		if lang == scriptShell {
			return fmt.Sprintf("`%s`, a shell script to run", elideCommand(text))
		}
	}
	return ""
}

// recordHandedReply leaves the pending marker when the root's stop handed a block and
// removes it when the stop handed none. Best-effort, like writeLastRun: a marker magus
// cannot write means the next handing stop is not refused, the smaller failure.
func recordHandedReply(facts hint.Gate, agent string, h handedReply) {
	if agent != "" || facts.CacheDir() == "" {
		return
	}
	if len(h.blocks) == 0 {
		clearHandedReply(facts)
		return
	}
	path := hint.MarkerPath(facts.CacheDir(), facts.Session(), factsShellBlocksPending)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(path, nil, 0o644) // a lost marker costs one refusal, never a wrong one
}

// clearHandedReply removes the pending marker: the person has answered.
func clearHandedReply(facts hint.Gate) {
	if facts.CacheDir() == "" {
		return
	}
	_ = os.Remove(hint.MarkerPath(facts.CacheDir(), facts.Session(), factsShellBlocksPending)) // absent already is the goal
}

// agentOnlyRule reports whether rule's catalog row binds an agent alone. A workspace
// rule has no row, so it refuses a handed command.
func agentOnlyRule(rule string) bool {
	return slices.ContainsFunc(ruleDocRegistry, func(e ruleDocEntry) bool {
		return e.doc.Name == rule && e.audience == audienceAgent
	})
}
