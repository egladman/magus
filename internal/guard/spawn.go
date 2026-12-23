package guard

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// The multi-agent skill is the one piece of guidance a spawn cannot be written well
// without: it carries the lease model, the worktree rule, the model-naming rule, and the
// "never delegate git" boundary. All four are decisions the orchestrator makes BEFORE the
// child starts, and none of them can be corrected afterwards.
//
// agent.MustSkill, not a string literal: it resolves against the embedded catalog at init
// and panics on a name magus does not ship, so renaming the skill breaks the build rather
// than leaving this rule quietly unsatisfiable. A hardcoded name would deny every spawn
// forever, since no load could ever match it.
var multiAgentSkill = agent.MustSkill("magus-multi-agent")

// denySpawnWithoutBrief is the verdict for a spawn made before the multi-agent skill
// loaded, or "" when the session has loaded it.
//
// It grades SESSION STATE, never the prompt. That distinction is what lets this rule live
// on the spawn path at all: Evaluate passes every spawn unjudged because a handed-over
// prompt is prose, and a prompt that merely mentions a denied command would otherwise block
// the spawn describing it. Asking whether a file exists reads none of that prose.
//
// Fires once per session by construction: the first spawn is denied, the model loads the
// skill, the marker lands, and every later spawn passes. A session that never spawns never
// sees it.
func denySpawnWithoutBrief(markers hint.Gate, observesSkillLoads bool, workspace string) string {
	return denyUntilSkillLoaded(markers, observesSkillLoads, workspace, multiAgentSkill,
		"spawning",
		"It carries the lease, worktree, model-naming and git rules a spawn cannot be fixed for later.")
}

// adviseSharedCheckoutSpawn is the context a spawn carries when this checkout is ALREADY
// somebody's: the ids live here, the proof the new worker's write paths do not collide
// with them, and the one move that makes the proof unnecessary.
//
// It advises and never denies, for the reason every spawn rule here does: the prompt is
// prose magus cannot read, so it cannot know whether the child is a second writer or a
// read-only reviewer, and a deny on a guess is a deny agents learn to route around. What
// it CAN say is that the checkout is shared and that nothing has checked the write paths, which
// is exactly the fact three workers sharing this tree never had in front of them.
//
// Fires once per session: the orchestrator handing out a wave is told at the first spawn,
// not at each of six.
func adviseSharedCheckoutSpawn(ctx context.Context, markers hint.Gate, at location) advice {
	if at.cacheDir == "" || at.workspace == "" {
		return advice{}
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return advice{
			Say: fmt.Sprintf("magus workspace: the lease store did not read (%v), so nothing checked this checkout for live leases.", err),
			Why: "The spawn goes ahead because the guard fails open on a store it cannot read, and an unchecked shared checkout looks exactly like an empty one. " +
				"A worktree of its own keeps the new worker clear of any lease the store would have shown.",
		}
	}
	held := jobs.HeldIn(rows, at.workspace)
	if len(held) == 0 {
		return advice{}
	}
	ids := make([]string, 0, len(held))
	declared := map[string]bool{}
	for _, row := range held {
		ids = append(ids, row.ID)
		for _, p := range row.HardPaths() {
			declared[p] = true
		}
	}
	union := make([]string, 0, len(declared))
	for p := range declared {
		union = append(union, p)
	}
	slices.Sort(union)
	full := fmt.Sprintf("magus workspace: this checkout already holds %s, still live and writing %s; prove the write paths disjoint with `%s`, or give the new worker its own worktree.",
		strings.Join(ids, ", "), strings.Join(union, " "), hint.DescribeFile.With(append(union, "<the new write paths>")...))
	shown := markers.OnceOrBrief(advisorySharedCheckout, full,
		fmt.Sprintf("this checkout still holds %s: prove the write paths disjoint with `%s`, or give the new worker its own worktree",
			strings.Join(ids, ", "), hint.DescribeFile.With("<the union of the write paths>")))
	if shown != full {
		return advice{Say: shown}
	}
	return advice{
		Say: full,
		Why: "Two workers in one checkout share every file in it, and the pair nobody survives is a magusfile, magus.yaml or spell source: " +
			"half-saved, it stops the workspace loading for everybody here at once. " +
			"A worktree of its own skips the proof, and it is the answer whenever the write paths touch workspace configuration.",
	}
}

// spawnShapeKeys are the tool_input fields only a spawn carries. A message with none of
// them could be any tool's, so it is not read as a spawn.
var spawnShapeKeys = []string{"agent_type", "task_name", "fork_context", "fork_turns", "reasoning_effort", "model"}

// envelopeSpawn reads the prompt of a spawn by shape, and reports whether tool_input is one.
//
// `prompt` is the spelling most hosts use. Another host names it `message`, or sends
// `items` of text parts, and tells a spawn from a continuation by the absence of an
// addressee: a call with a target is [envelopeContinuation]'s.
func envelopeSpawn(input map[string]any) (prompt string, ok bool) {
	if p := envelopeString(input, "prompt"); p != "" {
		return p, true
	}
	if cmp.Or(envelopeString(input, "to"), envelopeString(input, "target"), envelopeString(input, "threadId")) != "" {
		return "", false
	}
	_, hasItems := input["items"].([]any)
	itemsText := envelopeItemsText(input)
	text := cmp.Or(envelopeString(input, "message"), itemsText)
	hasShape := slices.ContainsFunc(spawnShapeKeys, func(k string) bool { _, present := input[k]; return present })
	// A todo list sends `items` too, with no text part.
	if (hasShape && (text != "" || hasItems)) || itemsText != "" {
		return text, true
	}
	return "", false
}

// envelopeSpawnDescription reads the label separately from the brief. A
// collaboration call can carry an encrypted message, so a reserved task name
// can supply the label on both the pre-call and post-call envelopes.
func envelopeSpawnDescription(tool string, input map[string]any) string {
	if label := cmp.Or(envelopeString(input, "description"), envelopeString(input, "title")); label != "" {
		return label
	}
	if tool != "collaborationspawn_agent" && tool != "spawn_agent" {
		return ""
	}
	name := envelopeString(input, "task_name")
	if encoded, ok := strings.CutPrefix(name, "job__"); ok {
		parts := strings.Split(encoded, "__")
		if len(parts) != 3 {
			return ""
		}
		for i, part := range parts {
			parts[i] = strings.ReplaceAll(part, "_", "-")
			if !jobtypes.ValidID(parts[i]) || strings.ContainsAny(parts[i], "/.") {
				return ""
			}
		}
		return fmt.Sprintf("%s/%s %s", parts[0], parts[1], parts[2])
	}
	line, _, _ := strings.Cut(envelopeString(input, "message"), "\n")
	if _, _, ok := splitSpawnTitle(line); ok {
		return strings.TrimSpace(line)
	}
	return ""
}

// pendingSpawnPrefix starts the kind of a spawn that passed and has not yet been joined to
// the child it started, named by when it was judged.
const pendingSpawnPrefix = "spawn-pending-"

// pendingSpawnJoined ends the kind marking a pending spawn as joined to its child.
const pendingSpawnJoined = "-joined"

// pendingSpawnWindow is how long after its spawn a child's start is still paired with it.
// A host starts the child as the spawn runs, so a start later than this is another spawn's.
const pendingSpawnWindow = 2 * time.Minute

// pendingSpawn is what a spawn handed its child, kept until the child's start names it.
type pendingSpawn struct {
	Record  spawnedAgent `json:"record"`
	Spawner string       `json:"spawner,omitempty"`
	// AgentType is the subagent type the spawn named, "" when it named none.
	AgentType string `json:"agent_type,omitempty"`
}

// recordPendingSpawn files a spawn that passed, for the start of the child it makes to be
// joined to it. A host whose finished spawn already names the child never reads it.
func recordPendingSpawn(facts hint.Gate, env hookRequest, spawner string, now time.Time) {
	body, err := json.Marshal(pendingSpawn{
		Record:    spawnedAgent{Description: env.Spawn.Description, Name: env.Spawn.Name, Model: env.DeclaredModel},
		Spawner:   spawner,
		AgentType: env.Spawn.AgentType,
	})
	if err != nil {
		return
	}
	writeAgentMarker(facts, hint.MarkerKind(pendingSpawnPrefix+strconv.FormatInt(now.UnixNano(), 10)), body)
}

// pendingSpawnEntry is one pending spawn still waiting for its child, with the marker kind
// it is filed under.
type pendingSpawnEntry struct {
	kind  hint.MarkerKind
	spawn pendingSpawn
}

// livePendingSpawns lists, oldest first, the spawns of this session that no child has joined
// and that are not older than pendingSpawnWindow.
func livePendingSpawns(facts hint.Gate, now time.Time) []pendingSpawnEntry {
	var out []pendingSpawnEntry
	for _, kind := range facts.Kinds(pendingSpawnPrefix) {
		if strings.HasSuffix(string(kind), pendingSpawnJoined) {
			continue
		}
		nanos, err := strconv.ParseInt(strings.TrimPrefix(string(kind), pendingSpawnPrefix), 10, 64)
		if err != nil || now.Sub(time.Unix(0, nanos)) > pendingSpawnWindow {
			continue
		}
		p, ok := readMarker[pendingSpawn](facts, kind)
		if !ok {
			continue
		}
		out = append(out, pendingSpawnEntry{kind: kind, spawn: p})
	}
	return out
}

// joinStartedChild pairs a child whose start names only its own id with the oldest spawn
// in this session still waiting for one, and files the child under that spawn as a
// finished spawn call would: its title's job, its name and its model. A host whose spawn
// is answered by a name, and whose child's own calls carry an id, joins the two here.
// Nothing is joined to a child magus already has a record of, or to a spawn older than
// pendingSpawnWindow.
//
// A host that sends no start for a foreground child has only the child's first call to join
// it by, which names no spawn, and several foreground spawns can wait at once. That join
// (firstCall) guesses nothing. It reads the spawn title the host filed for the child (see
// hostSpawnTitle) and joins the pending spawn with that title, or none. A host that files
// no title leaves the lease the hook process declares (see [recorder.LeaseFromEnv]), which is
// the host's environment and not a worker's shell export. When spawns naming jobs are
// waiting and that declaration matches none, the caller runs unbound and advice says so: a
// subagent that is no worker must not be refused while spawns wait. Two waiting spawns of
// the declared job are refused, since either could be the caller's.
func joinStartedChild(ctx context.Context, at location, facts hint.Gate, who hookAttribution, child string, now time.Time, firstCall bool) (refusal, advice string) {
	if rec, known := readSpawnedAgent(facts, child); known {
		observeCorrection(ctx, at, facts, child, rec)
		return "", ""
	}
	pending := livePendingSpawns(facts, now)
	join := func(e pendingSpawnEntry) {
		if facts.MarkFired(e.kind + pendingSpawnJoined) {
			return
		}
		recordSpawnedAgent(ctx, at, facts, who, hookRequest{
			SpawnedAgent:  child,
			DeclaredModel: e.spawn.Record.Model,
			Spawn:         spawnFields{Description: e.spawn.Record.Description, Name: e.spawn.Record.Name, AgentType: e.spawn.AgentType},
		}, e.spawn.Spawner)
	}
	if !firstCall {
		if len(pending) > 0 {
			join(pending[0])
		}
		return "", ""
	}
	if title, filed := hostSpawnTitle(who.Transcript, child); filed {
		// Two spawns with one title name one job, so the oldest binds the same lease.
		if i := slices.IndexFunc(pending, func(e pendingSpawnEntry) bool { return e.spawn.Record.Description == title }); i >= 0 {
			join(pending[i])
		}
		return "", ""
	}
	var titled, matched []pendingSpawnEntry
	claim := recorder.LeaseFromEnv()
	for _, e := range pending {
		row, ok := spawnTitleJob(ctx, at, e.spawn.Record.Description)
		if !ok {
			continue
		}
		titled = append(titled, e)
		if claim != "" && row.ID == claim {
			matched = append(matched, e)
		}
	}
	switch {
	case len(titled) == 0:
		return "", ""
	case len(matched) == 1:
		join(matched[0])
		return "", ""
	case len(matched) > 1:
		return fmt.Sprintf("magus workspace: %d waiting spawns name job %s; title each spawn for its own job.",
			len(matched), claim), ""
	}
	return "", fmt.Sprintf("magus workspace: none of the %d waiting spawn(s) names this caller; it runs under no lease until it binds with `%s`.",
		len(titled), hint.JobExec.With("<job>"))
}

// observeCorrection records the submission a rejection opened on a child's attempt. A
// worker corrected on its own thread is sent no continue. A later attempt may
// be another worker's, so it is left out.
func observeCorrection(ctx context.Context, at location, facts hint.Gate, child string, rec spawnedAgent) {
	// Returns before the job store is asked anything about an agent no job was observed for.
	if rec.UntrustedJob != "" || len(rec.Executions) == 0 {
		return
	}
	last := rec.Executions[len(rec.Executions)-1].Assignment
	tries, err := leaseAttempts(ctx, at)
	if err != nil {
		return
	}
	live := tries.Live(rec.Job)
	if live.N != last.Attempt || live.Submission() <= last.Submission {
		return
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return
	}
	i := slices.IndexFunc(rows, func(row jobtypes.Job) bool { return row.ID == rec.Job })
	if i < 0 {
		return
	}
	// Dated from the rejection, not this call: the response that made the call was spent first.
	rejected := live.Status.Rejections[len(live.Status.Rejections)-1].At
	rec.observeExecution(rows[i], live, rejected*1000)
	writeSpawnedAgent(facts, child, rec)
}

// hostSpawnTitle is the spawn title the host filed for child beside the session transcript:
// the host writes <session>/subagents/agent-<id>.meta.json when the child starts, before
// its first call, with the spawn's description. ok is false for a host that files none.
func hostSpawnTitle(transcript, child string) (title string, ok bool) {
	if transcript == "" || child == "" || child != filepath.Base(child) || child == "." || child == ".." {
		return "", false
	}
	name := fmt.Sprintf("agent-%s.meta.json", child)
	dirs := []string{filepath.Join(strings.TrimSuffix(transcript, ".jsonl"), "subagents")}
	if filepath.Base(filepath.Dir(transcript)) == "subagents" {
		// A nested child's calls may name its parent's transcript, which sits in the same folder.
		dirs = append(dirs, filepath.Dir(transcript))
	}
	for _, dir := range dirs {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var meta struct {
			Description string `json:"description"`
		}
		if json.Unmarshal(body, &meta) == nil && meta.Description != "" {
			return meta.Description, true
		}
	}
	return "", false
}

// scheduleShapeKeys are the tool_input fields of a call that queues a prompt for a later
// turn of the same session: a delay, or a cron expression.
var scheduleShapeKeys = []string{"cron", "delaySeconds", "delay_seconds"}

// envelopeSchedules reports a prompt queued for later in this session, which carries a
// prompt as a spawn does and briefs no new agent.
func envelopeSchedules(tool string, input map[string]any) bool {
	if tool == "mcp__codex_app__automation_update" {
		return envelopeString(input, "kind") == "heartbeat" &&
			slices.Contains([]string{"create", "update"}, envelopeString(input, "mode")) &&
			envelopeString(input, "rrule") != "" && envelopeString(input, "prompt") != ""
	}

	return envelopeString(input, "prompt") != "" && slices.ContainsFunc(scheduleShapeKeys, func(k string) bool {
		_, present := input[k]
		return present
	})
}

// envelopeContinuation reads the addressee and text of a follow-up.
func envelopeContinuation(input map[string]any) (target, message string, ok bool) {
	target = cmp.Or(envelopeString(input, "to"), envelopeString(input, "target"), envelopeString(input, "threadId"))
	if target == "" {
		return "", "", false
	}
	_, hasItems := input["items"].([]any)
	if input["message"] == nil && input["prompt"] == nil && !hasItems {
		return "", "", false
	}
	return target, cmp.Or(envelopeString(input, "message"), envelopeString(input, "prompt"), envelopeItemsText(input)), true
}

// envelopeItemsText joins the text parts of an `items` list, the form a host uses to hand
// a prompt as parts rather than as one string. A part that is not text carries none.
func envelopeItemsText(input map[string]any) string {
	list, _ := input["items"].([]any)
	var parts []string
	for _, item := range list {
		fields, _ := item.(map[string]any)
		if text := envelopeString(fields, "text"); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

// writeShapeKeys are the tool_input fields only a write carries. The envelope cannot tell
// a read from a write by tool, so a call holding any of them is never a read.
var writeShapeKeys = []string{
	"content", "contents", "old_string", "new_string", "old_str", "new_str", "edits",
	"replace_all", "patch", "patchText", "command", "text", "insert_text",
}

// envelopeSkillRead is the skill a call reads by opening its SKILL.md, or "".
//
// A host that loads a skill by reading the file has no skill tool to report it, so the
// read is the load. Only `.../skills/<name>/SKILL.md` counts, and only from a call that
// names nothing to write: a write to that path loads nothing.
func envelopeSkillRead(input map[string]any) string {
	for _, key := range writeShapeKeys {
		if _, present := input[key]; present {
			return ""
		}
	}
	rest, ok := strings.CutSuffix(filepath.ToSlash(envelopeWritePath(input)), "/SKILL.md")
	if !ok {
		return ""
	}
	dir, name := path.Split(rest)
	if !strings.HasSuffix("/"+dir, "/skills/") || !isSkillName(name) {
		return ""
	}
	return name
}

// workspaceSpawnRule is the GuardJudgment.Rule an unnamed magus\guard.spawn answer carries, in the
// namespace workspace shell rules already use so a reader can tell it from a built-in.
const workspaceSpawnRule = workspaceShellPrefix + "spawn"

// advisorySpawnRuleFailed names the notice that a workspace spawn rule judged nothing.
// Each distinct set of failures is told in full once per session, since the rule stays
// broken on every spawn until someone edits it.
const advisorySpawnRuleFailed hint.MarkerKind = "workspace-spawn-failed"

// spawnFields is what a spawn's tool_input says about the child it asks for.
type spawnFields struct {
	ReasoningEffort string
	Effort          string
	Variant         string
	Context         string
	AgentType       string
	Description     string
	Name            string
	Background      bool
	Isolated        bool
}

// spawnedAgentID reads the id a host assigned the child from a finished spawn call's
// response, "" when the response names none. The key is the host's and magus reads it by
// shape, never by host name: `agentId`, `agent_id`, or `task_name`, the path a host that
// addresses children by name hands back in place of an id.
//
// A response may be the object itself or a string holding its JSON; a string that is not
// JSON names nothing.
func spawnedAgentID(response any) string {
	if s, ok := response.(string); ok {
		var decoded any
		if json.Unmarshal([]byte(s), &decoded) != nil {
			return ""
		}
		response = decoded
	}
	m, ok := response.(map[string]any)
	if !ok {
		return ""
	}
	return cmp.Or(envelopeString(m, "agentId"), envelopeString(m, "agent_id"), envelopeString(m, "task_name"))
}

// gradeSessionStart judges the main session starting a session. A fresh start must
// name its model, or it runs on the app's default. A fork cannot name one, so it
// is told which model it runs on.
func gradeSessionStart(deps Dependencies, env hookRequest) verdict.Judgment {
	judged := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	setting := deps.settingLookup(string(denyRuleSpawnNamesModel))
	if setting.Decision == builtin.Off {
		return judged
	}
	judged.Rule = string(denyRuleSpawnNamesModel)
	switch {
	case env.StartsProposal:
		judged.Rule = ""
	case env.Spawn.Context == "fork":
		judged.Decision = verdict.Advise
		judged.Context = "magus workspace: this session start forks this session, so it runs on this session's model: start a fresh session naming a model to run on another."
	case env.DeclaredModel == "":
		say := "magus workspace: this session start names no model, so it runs on the app's default: pass `model` with context fresh, or context fork to keep this model."
		if setting.Decision == builtin.Deny {
			judged.Decision, judged.Reason = verdict.Deny, say
		} else {
			judged.Decision, judged.Context = verdict.Advise, say
		}
	default:
		judged.Rule = ""
	}
	return judged
}

func startsSession(host, tool string) bool {
	return tool == "mcp__ccd_session__start_session" ||
		(host == "codex" && tool == "mcp__codex_app__create_thread")
}

// judgeAgentEvent answers a spawn or a continuation of a subagent.
//
// Nothing here judges the prompt: it is prose, and a prompt that merely mentions a denied
// command would otherwise block the spawn describing it. The built-in rules read session
// state; the workspace's magus\guard.spawn rule then reads the normalized request and may
// only add to what they said.
func judgeAgentEvent(ctx context.Context, deps Dependencies, req Request, env hookRequest, who hookAttribution) verdict.Judgment {
	at := hookLocation(ctx, deps)
	facts := hint.NewGate(at.cacheDir, who.factsKey())
	// A spawn call that has already run judges nothing, and judging it again would spend
	// the session's markers twice. What it carries is the id the host gave the child,
	// which is what lets that child's own later calls name their parent and their job.
	if env.AfterCall {
		if env.IsContinue {
			recordRework(ctx, at, facts, who.Host, env.Target)
			markAgentSeen(facts, env)
			if note := startNamedAttempt(ctx, at, facts, env, who.Agent, nil, time.Now()); note != "" {
				return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Context: note}
			}
		}
		if env.SpawnedAgent != "" {
			spawner, _ := resolveActingLease(who, at, req.Lease)
			recordSpawnedAgent(ctx, at, facts, who, env, spawner)
		}
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	}
	// The main session starting a session of its own is never hindered: it carries no job
	// row, so no spawn rule has anything to bind it to. A leased caller is judged as usual.
	if env.IsSpawn && who.Agent == "" && !who.conflictingCaller && startsSession(who.Host, env.Tool) {
		if lease, _ := resolveActingLease(who, at, req.Lease); lease == "" {
			return gradeSessionStart(deps, env)
		}
	}
	digest := recordPolicy(ctx, deps, at, true)
	ctx = withJobStoreRows(ctx, at)
	ctx = withOutputStore(ctx, at)
	titled := spawnTitle(sync.OnceValues(func() (jobtypes.Job, bool) {
		return spawnTitleJob(ctx, at, env.Spawn.Description)
	}))

	judged := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	decided := ""
	var failures []recorder.RuleFailure
	// The first built-in deny the workspace demoted, spoken once both built-ins have had
	// their turn.
	var held heldAdvice
	// why is the rationale of the built-in deny standing, kept behind the deny's ref.
	why := ""
	verdictRef := ""
	if env.IsSpawn {
		judged, verdictRef = spawnBuiltIns(ctx, deps, req, env, who, at)
		if judged.Decision == verdict.Deny {
			if _, refused := held.hold(deps, ShellVerdict{Deny: judged.Reason, Rule: denyRule{Name: denyRuleName(judged.Rule)}}); !refused {
				judged = verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
			}
		}
		if judged = deps.gradeAdvice(judged); judged.Decision != verdict.Defer {
			decided = decidedByBuiltin
		}
	}
	// A continuation carries a brief as much as a spawn does, so both are graded.
	if judged.Decision != verdict.Deny {
		deps.scope = scopeAt(at)
		_, bound := continuedRow(ctx, at, facts, env)
		brief := briefInput{text: env.Value, title: env.Spawn.Description, isolated: env.IsSpawn && spawnIsolated(env, titled), bound: bound}
		if v, refused := held.hold(deps, judgeBriefCommand(ctx, deps, brief)); refused {
			judged = verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: v.Deny, Rule: v.RuleName()}
			why, decided = v.Why, decidedByBuiltin
		} else if v.Context != "" && judged.Decision == verdict.Defer {
			judged = verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Context: v.Context, Rule: v.RuleName()}
			decided = decidedByBuiltin
		}
	}
	if held.v.demoted {
		gate, whys := hint.NewGate(at.cacheDir, who.callerKey()), map[string]string{}
		held.speak(gate, &judged, whys)
		if judged.Decision == verdict.Advise {
			judged.Context, verdictRef = shapeAdvice(ctx, gate, judged.Rule, judged.Context, whys, false)
		}
		if judged.Decision != verdict.Defer {
			decided = decidedByBuiltin
		}
	}
	actingLease, _ := resolveActingLease(who, at, req.Lease)
	if judged.Decision != verdict.Deny {
		judged = gradeSpawnModel(deps, judged, env, who, at, actingLease, titled)
		judged = gradeSpawnCeiling(deps, judged, env, who, at, actingLease)
		if judged.Decision != verdict.Defer && decided == "" {
			decided = decidedByBuiltin
		}
	}
	// Strengthen only, and so asked only when there is something left to strengthen: a
	// workspace allow can never lift a built-in deny.
	if judged.Decision != verdict.Deny {
		spawnReq := spawnRequest(ctx, at, facts, env, who, req.Lease, titled)
		bind := func(rule workspace.SpawnRule) ruleCall {
			if rule == nil {
				return nil
			}
			return func(ctx context.Context) (verdict.Verdict, error) { return rule(ctx, spawnReq, facts) }
		}
		var resolve func(context.Context) (ruleCall, error)
		if deps.ApprovedSpawnRule != nil {
			resolve = func(ctx context.Context) (ruleCall, error) {
				rule, err := deps.ApprovedSpawnRule(ctx)
				return bind(rule), err
			}
		}
		asked := askWorkspaceRules(ctx, seamSpawn, deps, resolve, bind(deps.SpawnRule))
		failures = asked.failures
		// A continuation hands a running child more work; only a spawn creates one the rule
		// exists to bind.
		call := judgedCall{seam: seamSpawn, what: "a subagent spawn", lease: actingLease}
		if env.IsSpawn {
			call.verb, call.changes = call.what, true
		}
		denied := asked.denyShort(ctx, func() judgedCall { return call }, at)
		judged, decided = applyWorkspaceAnswer(judged, decided, asked, workspaceSpawnRule)
		if !denied {
			note := ruleFailureNote(ctx, ruleFailureReport{
				gate: hint.NewGate(at.cacheDir, who.callerKey()), seam: seamSpawn, failures: failures, answered: asked.answered, toldInFull: asked.lapse != nil, host: who.Host,
				judging: func() string { return judgingBinaryNote(ctx, deps, at, asked.loadFailure, actingLease) },
				lead:    loadFailureLead(ctx, deps.LoadFailure, at.workspace),
			})
			judged = applyRuleFailureNote(judged, note, advisorySpawnRuleFailed)
		}
	}
	if env.IsContinue {
		judged = adviseOnly(judged)
		judged = applyRuleFailureNote(judged, adviseContinueHandedBack(ctx, at, facts, who.Host, env.Target).Say, hint.MarkerKind(advisoryLeaseState))
	}
	// Worded as the command and write seams word theirs: the verdict, at most one next and
	// the ref holding the rest. A rule the catalog does not list keeps its whole reason.
	if judged.Decision == verdict.Deny && judged.Rule != "" {
		var served []types.NextStep
		judged.Reason, verdictRef, served = shapeDeny(ctx, hint.NewGate(at.cacheDir, who.readerKey()), judged.Rule, judged.Reason, why, "", breadcrumbs(judged.NextSteps), false, deniedCall{})
		judged.NextSteps = remedies(served)
	}
	appendHookSpawn(ctx, deps, env, who, spawnVerdictRecord{
		verdictRef:   verdictRef,
		policyDigest: digest,
		decidedBy:    decided,
		target:       resolveAgentID(facts, env.Target),
		ruleFailures: failures,
	})
	if judged.Decision != verdict.Deny && judged.Decision != verdict.Ask {
		handed := ""
		if env.IsSpawn {
			if row, bound := titled(); bound {
				handed = row.ID
			}
		}
		noteMainSpawn(at, who, actingLease, handed)
		if env.IsSpawn {
			recordPendingSpawn(facts, env, actingLease, time.Now())
			if note := startNamedAttempt(ctx, at, facts, env, who.Agent, titled, time.Now()); note != "" {
				judged.Context = strings.Join(slices.DeleteFunc([]string{judged.Context, note}, func(s string) bool { return s == "" }), "\n\n")
				if judged.Decision == verdict.Defer {
					judged.Decision = verdict.Advise
				}
			}
		}
	}
	return judged
}

// startNamedAttempt records a try of the row a spawn's title or a
// continuation's worker names starting at now, and files a spawn the host
// runs in the background under spawner, the calling agent's id. It returns
// what kept the try from being recorded, "" when it was or no row is named.
func startNamedAttempt(ctx context.Context, at location, facts hint.Gate, env hookRequest, spawner string, titled spawnTitle, now time.Time) string {
	if isDryRun(ctx) {
		return ""
	}
	row, ok := continuedRow(ctx, at, facts, env)
	if env.IsSpawn {
		row, ok = titled()
	}
	if !ok {
		return ""
	}
	try, err := jobs.NewStore(at.jobs()).StartAttempt(ctx, row.ID, now)
	if err != nil {
		return fmt.Sprintf("magus workspace: this worker's try of job %s was not recorded, so the stop rule cannot count it: %s", row.ID, err)
	}
	if env.IsContinue {
		id := resolveAgentID(facts, env.Target)
		if rec, found := readSpawnedAgent(facts, id); found && rec.ID == id && len(rec.Executions) > 0 {
			rec.observeExecution(row, try, now.UnixMilli())
			writeSpawnedAgent(facts, id, rec)
		}
	}
	if env.IsSpawn && env.Spawn.Background {
		recordBackgroundSpawn(facts, backgroundSpawn{Job: try.Job, N: try.N, Spawner: spawner})
	}
	return ""
}

// backgroundSpawnPrefix opens the marker kind a background spawn's try is filed under.
const backgroundSpawnPrefix = "spawn-background-"

// backgroundSpawn is one try a spawn started with the host's background mode. The host
// tracks the child and wakes Spawner, "" for the session's main agent, when it ends.
type backgroundSpawn struct {
	Job     string `json:"job"`
	N       int    `json:"n"`
	Spawner string `json:"spawner,omitempty"`
}

func recordBackgroundSpawn(facts hint.Gate, b backgroundSpawn) {
	body, err := json.Marshal(b)
	if err != nil {
		return
	}
	writeAgentMarker(facts, hint.MarkerKind(fmt.Sprintf("%s%s-%d", backgroundSpawnPrefix, b.Job, b.N)), body)
}

// runningBackgroundSpawns lists, sorted, the jobs whose live try agent spawned in the
// background and whose end nobody has observed. A store it cannot read lists none.
func runningBackgroundSpawns(ctx context.Context, at location, facts hint.Gate, agent string) []string {
	kinds := facts.Kinds(backgroundSpawnPrefix)
	if len(kinds) == 0 {
		return nil
	}
	tries, err := leaseAttempts(ctx, at)
	if err != nil {
		return nil
	}
	var out []string
	for _, kind := range kinds {
		b, ok := readMarker[backgroundSpawn](facts, kind)
		if !ok || b.Spawner != agent {
			continue
		}
		if live := tries.Live(b.Job); live.N == b.N && live.Running() && !slices.Contains(out, b.Job) {
			out = append(out, b.Job)
		}
	}
	slices.Sort(out)
	return out
}

// handbackTool is the tool a host's subagent files its report
// through, which ends its try as the glue's HANDBACK_TOOLS reads it.
const handbackTool = "SubagentHandback"

// endHandedBack records that the caller's bound job's try ended by
// handback at now. Best effort, like every hook record: a call the
// store cannot attribute ends nothing, and the deadline bounds the try.
func endHandedBack(ctx context.Context, at location, who hookAttribution, now time.Time) {
	if b := boundJob(who, at); b.Job != "" && !b.Gone {
		_ = jobs.NewStore(at.jobs()).EndAttempt(ctx, b.Job, jobtypes.AttemptEndHandback, now) // best effort: the deadline bounds the try
	}
}

// spawnBuiltIns is the compiled half of a spawn's verdict, which reads session state and
// never the prompt.
func spawnBuiltIns(ctx context.Context, deps Dependencies, req Request, env hookRequest, who hookAttribution, at location) (verdict.Judgment, string) {
	refused := func(rule denyRuleName, d denial) verdict.Judgment {
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: d.Say, Rule: string(rule)}
	}
	// Whether the multi-agent brief was read before work was handed out: a marker file,
	// no prose, which is what lets it live on this path.
	if reason := denySpawnWithoutBrief(hint.NewGate(at.cacheDir, who.skillsKey()), req.ObservesSkillLoads, at.workspace); reason != "" {
		return refused(denySpawnUnbriefed, denial{Say: reason}), ""
	}
	facts := hint.NewGate(at.cacheDir, who.factsKey())
	if row, ok := spawnDuplicate(ctx, at, facts, hint.NewGate(at.cacheDir, who.callerKey()), env.Spawn.Description); ok {
		return refused(denyRuleSpawnDuplicate, denial{
			Say: fmt.Sprintf("job %s already has a worker (%s); continue that worker with a message, or stop it before spawning another: `%s` names it.", row.ID, string(row.State), hint.DescribeJob.With(row.ID)),
			Why: "Two workers on one job write the same paths from two contexts, and each reports a result the other never saw. " +
				"A row stays running after its worker dies until something reaps it, so a stuck row is ended first, never worked around with a second worker.",
		}), ""
	}
	row, titled := spawnTitleJob(ctx, at, env.Spawn.Description)
	if titled {
		if rule, d, denied := denyTitledSpawn(ctx, at, facts, env, row); denied {
			return refused(rule, d), ""
		}
	}
	if spawnWaitsFires(env.Spawn.Description, env.Value) {
		return refused(denyRuleSpawnWaiter, denySpawnWaiter()), ""
	}
	// Whether this checkout is already somebody's, asked the same way and for the same reason.
	gate := hint.NewGate(at.cacheDir, who.callerKey())
	if note := adviseSharedCheckoutSpawn(ctx, gate, at); note.Say != "" {
		shown, ref := shapeAdvice(ctx, gate, string(advisorySharedCheckout), note.Say, map[string]string{note.Say: note.Why}, false)
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Context: shown, Rule: string(advisorySharedCheckout)}, ref
	}
	// A subagent handing waiting to a helper of its own, said once a session.
	if who.Agent != "" && spawnNestedWordRe.MatchString(fmt.Sprintf("%s\n%s", env.Spawn.Description, env.Value[:min(len(env.Value), spawnWaiterHead)])) {
		note := advice{
			Say: "magus workspace: a worker spawning a helper to wait or watch: return to your parent, which is told when each worker ends.",
			Why: "Waiting belongs to whoever spawned the work: the host tells a parent when its child ends, and a backgrounded run announces its own end. " +
				"A helper spawned only to wait stacks a third context on the notice the first two already get.",
		}
		if said := deps.heldBy(gate, string(advisorySpawnNestedWaiter)).Once(advisorySpawnNestedWaiter, note.Say); said != "" {
			shown, ref := shapeAdvice(ctx, gate, string(advisorySpawnNestedWaiter), said, map[string]string{note.Say: note.Why}, false)
			return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Context: shown, Rule: string(advisorySpawnNestedWaiter)}, ref
		}
	}
	// The orchestrator waits for the build budget so its workers never do; a subagent
	// spawning is a worker, which reports a full budget rather than waiting on it. A read-only
	// row without a check runs no target, so its worker never queues for a seat.
	seatless := titled && row.HoldsNoBuildSeat()
	if who.Agent == "" && !seatless {
		if note := adviseBudgetFull(ctx, time.Now()); note.Say != "" {
			shown, ref := shapeAdvice(ctx, gate, string(denyRuleSleepPoll), note.Say, map[string]string{note.Say: note.Why}, false)
			return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Context: shown, Rule: string(denyRuleSleepPoll)}, ref
		}
	}
	return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}, ""
}

const denyRuleSpawnUnisolatedRow denyRuleName = "spawn-unisolated-row"

// denyTitledSpawn judges the row a spawn title names.
func denyTitledSpawn(ctx context.Context, at location, facts hint.Gate, env hookRequest, row jobtypes.Job) (denyRuleName, denial, bool) {
	if row.Validated == 0 {
		return denyRuleSpawnUnvalidated, denial{
			Say: fmt.Sprintf("job %s carries no `validated` stamp, so nothing checked its record before a worker would take it: `%s` lists its problems, then `%s` validates it.",
				row.ID, hint.JobFork.With(row.ID, "--dry-run"), hint.JobApply.With("-f", "<record>")),
			Why: "A fork or an apply validates the whole record and stamps the row; a row without the stamp was written some other way, " +
				"so its write paths, check and postconditions may hold a problem every worker would meet only after it started.",
		}, true
	}
	if d, shared := denyUnisolatedRow(env.Spawn.Isolated, row); shared {
		return denyRuleSpawnUnisolatedRow, d, true
	}
	d, warm := denyWarmSpawn(ctx, at, facts, row, env.Spawn.Description)
	return denyRuleSpawnWarmWorker, d, warm
}

// denyUnisolatedRow refuses host isolation for a writing row whose fork
// made its checkout: the worker lands in a checkout it cannot take the row in.
func denyUnisolatedRow(isolated bool, row jobtypes.Job) (denial, bool) {
	if !isolated || !takenOnlyInMadeCheckout(row) {
		return denial{}, false
	}
	return denial{
		Say: fmt.Sprintf("job %s is taken only in %s, the checkout its fork made: spawn it without isolation, or fork the record `magus job fork --dry-run` printed in another.",
			row.ID, row.Worktree.Root),
		Why: "`job exec` takes a row whose fork made a checkout there and nowhere else. " +
			"A host-isolated worker starts in a fresh checkout of its own, which exec refuses for this row, " +
			"and the host refuses its edits in the made checkout because that checkout belongs to another worktree. " +
			"A record is the whole spec, so a worker whose checkout cannot reach this store forks the same record into its own. " +
			"Forking it again without --checkout also lets any checkout take it.",
	}, true
}

// takenOnlyInMadeCheckout reports whether a writing row's worker must take
// it in the checkout its fork made. Exec adopts any other checkout for it.
func takenOnlyInMadeCheckout(row jobtypes.Job) bool {
	if row.ReadOnly {
		return false
	}
	return row.Worktree.Standing() && row.Worktree.Made
}

// spawnIsolated reports whether the child runs outside this checkout: the spawn asked for
// the host's isolation, or the row its title names owns a checkout of its own, where the
// worker is taken.
func spawnIsolated(env hookRequest, titled spawnTitle) bool {
	if env.Spawn.Isolated {
		return true
	}
	row, ok := titled()
	return ok && row.Worktree.Standing()
}

// spawnRequest normalizes one spawn or continuation for the workspace rule. Every field is
// read from the envelope or from what magus recorded; none is inferred from the host.
func spawnRequest(ctx context.Context, at location, facts hint.Gate, env hookRequest, who hookAttribution, explicitLease string, titled spawnTitle) types.SpawnRequest {
	req := types.SpawnRequest{
		Kind:            types.SpawnKindSpawn,
		Host:            who.Host,
		Session:         who.Session,
		Model:           env.DeclaredModel,
		AgentType:       env.Spawn.AgentType,
		ReasoningEffort: env.Spawn.ReasoningEffort,
		Effort:          env.Spawn.Effort,
		Variant:         env.Spawn.Variant,
		Description:     env.Spawn.Description,
		Name:            env.Spawn.Name,
		Prompt:          env.Value,
		Background:      env.Spawn.Background,
		Isolated:        spawnIsolated(env, titled),
		Checkout:        at.workspace,
		Agent:           who.Agent,
		Parent:          spawnedAs(facts, who.Agent),
	}
	if env.IsContinue {
		req.Kind = types.SpawnKindContinue
		req.Target = continueTarget(ctx, at, facts, env.Target, time.Now())
	} else if row, ok := titled(); ok {
		req.ModelTier = row.ModelTier
	}
	// The same resolution every lease-scoped rule uses, so the rule and the guard cannot
	// disagree about who is acting.
	lease, _ := resolveActingLease(who, at, explicitLease)
	req.Role, req.Lease = actingRole(ctx, at, lease, req.Parent)
	req.Thread, req.ThreadFrom, req.Window = callerCost(at, who, lease, facts)
	req.Orchestration = callerOrchestration(at, who, req.Thread, req.ThreadFrom, lease)
	return req
}

// agentSeenKind names the marker holding when magus last saw agent in a session. Hashed
// because an agent name is host-chosen text and a marker kind is a filename component.
func agentSeenKind(agentID string) hint.MarkerKind {
	return agentMarkerKind("agent-seen-", agentID)
}

// spawnedAgentPrefix starts the kind of every spawn record.
const spawnedAgentPrefix hint.MarkerKind = "agent-spawned-"

// spawnedAgentKind names the marker recording what a subagent was spawned as.
func spawnedAgentKind(agentID string) hint.MarkerKind {
	return agentMarkerKind(string(spawnedAgentPrefix), agentID)
}

func agentMarkerKind(prefix, agentID string) hint.MarkerKind {
	sum := sha256.Sum256([]byte(agentID))
	return hint.MarkerKind(prefix + hex.EncodeToString(sum[:8]))
}

// agentIdle is how long ago, in milliseconds, magus last saw agent spawned, continued or
// finish its spawn call. Nil when it never did, which the rule reads as unknown rather
// than as idle forever or not at all.
func agentIdle(facts hint.Gate, agentID string, now time.Time) *int64 {
	if agentID == "" {
		return nil
	}
	seen, ok := facts.LastSeen(agentSeenKind(agentID))
	if !ok {
		return nil
	}
	idle := max(now.Sub(seen).Milliseconds(), 0)
	return &idle
}

// markAgentSeen restarts the idle clock of the agent a continue addresses. A spawn's clock
// starts when its call finishes, since only then does the child have an id to key it on.
func markAgentSeen(facts hint.Gate, env hookRequest) {
	if env.IsContinue {
		agentID := resolveAgentID(facts, env.Target)
		facts.Touch(agentSeenKind(agentID))
		facts.Touch(agentMarkerKind("agent-continued-", agentID))
	}
}

// stoppedAgentKind names the marker judgeStop touches when a subagent's stop stands.
func stoppedAgentKind(agentID string) hint.MarkerKind {
	return agentMarkerKind("agent-stopped-", agentID)
}

// stoppedAgent reports whether the host said agentID stopped, on stops, and nothing has
// continued it since, on facts. Stops are filed under the caller key the stop hook judges
// with, facts under the session's facts key.
func stoppedAgent(facts, stops hint.Gate, agentID string) bool {
	if agentID == "" {
		return false
	}
	stopped, ok := stops.LastSeen(stoppedAgentKind(agentID))
	if !ok {
		return false
	}
	continued, ok := facts.LastSeen(agentMarkerKind("agent-continued-", agentID))
	return !ok || stopped.After(continued)
}

// agentAliasKind names the marker mapping a subagent's addressable name to its id, since a
// continue may address it by either and the record is filed under the id.
func agentAliasKind(name string) hint.MarkerKind {
	return agentMarkerKind("agent-alias-", name)
}

// resolveAgentID is the id an address names: the id a recorded name maps to, else the
// address itself, which is then either an id or a name whose spawn magus never saw finish.
// Every per-agent record is keyed on the result, so a name and an id stay one agent.
func resolveAgentID(facts hint.Gate, addressed string) string {
	if addressed == "" || facts.CacheDir() == "" {
		return addressed
	}
	id, err := os.ReadFile(hint.MarkerPath(facts.CacheDir(), facts.Session(), agentAliasKind(addressed)))
	if err != nil || len(id) == 0 {
		return addressed
	}
	return string(id)
}

// JoinSpawnUsage attaches the assignment observed at spawn, never a later
// binding that might name a different job by the time a transcript is loaded.
func JoinSpawnUsage(events []session.LoadEvent, cacheDir string) {
	type key struct{ host, parent, child string }
	records := map[key]spawnedAgent{}
	for i := range events {
		line := &events[i]
		u := line.Event.Usage
		if line.Event.Kind != session.EventUsage || u == nil || u.Parent == "" || line.Event.Assignment != nil {
			continue
		}
		k := key{line.Event.Host, u.Parent, line.Session}
		rec, found := records[k]
		if !found {
			who := hookAttribution{Host: k.host, Session: k.parent}
			rec, _ = readSpawnedAgent(hint.NewGate(cacheDir, who.factsKey()), k.child)
			records[k] = rec
		}
		if rec.ID == k.child {
			line.Event.Assignment = rec.assignmentAt(line.Event.AtMs)
		}
	}
}

// A retry can reuse the thread. A late import needs each interval.
type spawnExecution struct {
	Since      int64                   `json:"since_ms"`
	Assignment session.SpawnAssignment `json:"assignment"`
}

func (rec *spawnedAgent) observeExecution(row jobtypes.Job, try jobtypes.Attempt, since int64) {
	if row.Generation <= 0 || try.N <= 0 || try.Status.Started == 0 ||
		rec.UntrustedJob != "" || row.ID != rec.Job || try.Job != rec.Job {
		return
	}
	a := session.SpawnAssignment{Job: rec.Job, Attempt: try.N, Generation: row.Generation, Submission: try.Submission()}
	if n := len(rec.Executions); n > 0 {
		last := rec.Executions[n-1].Assignment
		a.ExecutionID = last.ExecutionID
		if a == last {
			return
		}
	}
	a.ExecutionID = rand.Text()
	rec.Executions = append(rec.Executions, spawnExecution{Since: since, Assignment: a})
}

func (rec spawnedAgent) assignmentAt(ms int64) *session.SpawnAssignment {
	if rec.UntrustedJob != "" || !jobtypes.ValidID(rec.Job) || ms == 0 && len(rec.Executions) != 1 {
		return nil
	}
	for _, e := range slices.Backward(rec.Executions) {
		if ms == 0 || ms >= e.Since {
			if e.Assignment.Job != rec.Job {
				return nil
			}
			return &e.Assignment
		}
	}
	return nil
}

// spawnedAgent is what one subagent was spawned as, recorded under the id its host gave it.
type spawnedAgent struct {
	// ID is the id the host gave the agent; the marker's kind is a hash of it.
	ID          string `json:"id,omitempty"`
	Description string `json:"description,omitempty"`
	Name        string `json:"name,omitempty"`
	// Model is the model the spawn named, "" when it named none.
	Model string `json:"model,omitempty"`
	// UntrustedJob is a live job the title named that the spawner could not hand out: the
	// spawner acted under a lease, and the job is neither that lease nor forked beneath
	// it. Kept so a reader can see the claim; it attributes nothing.
	UntrustedJob string `json:"untrusted_job,omitempty"`
	Job          string `json:"job,omitempty"`
	// Executions contains only attempts observed for this child.
	Executions []spawnExecution `json:"executions,omitempty"`
	// ContextTokens is the agent's last observed context size, nil until its host
	// reports usage for it.
	ContextTokens *int64 `json:"context_tokens,omitempty"`
	// ContextWindow is the largest context the agent's host says it can hold, 0 until a
	// host reports one alongside its usage.
	ContextWindow int64 `json:"context_window,omitempty"`
}

// recordSpawnedAgent files what a finished spawn call handed its child under the child's
// id, maps its name to that id, and starts its idle clock.
//
// A title of the form `<parent>/<role> <job>` naming a live job attributes the child to
// that job through [job.Store.Bind], and every later call carrying its id is graded
// under that job's lease from whichever checkout it runs in. The job's base is recorded
// by the child's first call, in the checkout it landed in (see registerAgentBase).
//
// The title is the spawner's claim, and any process can pipe a spawn envelope into
// `magus shell`, so it attributes only what the spawner could hand out: an unleased
// spawner (the orchestrator or a person) any live job, a leased one only its own lease or
// a job forked beneath it. Anything else is recorded as UntrustedJob and attributes
// nothing, or a worker could name another job in a title and be graded under it.
//
// Best effort like every marker: a record that cannot be written leaves the child's calls
// with an empty parent and no job, the answer a host with no subagent identity gets.
func recordSpawnedAgent(ctx context.Context, at location, facts hint.Gate, who hookAttribution, env hookRequest, spawner string) {
	facts.Touch(agentSeenKind(env.SpawnedAgent))
	if env.Spawn.Name != "" {
		writeAgentMarker(facts, agentAliasKind(env.Spawn.Name), []byte(env.SpawnedAgent))
	}
	// Usage is kept rather than replaced: a spawn that runs in the foreground returns after
	// its child stopped, so the child's usage can already be on file.
	prev, _ := readSpawnedAgent(facts, env.SpawnedAgent)
	// The child's first call may already have recorded this spawn. A late
	// completion must not rebind it to a newer attempt of the same job.
	if prev.ID == env.SpawnedAgent && (prev.Job != "" || prev.UntrustedJob != "") {
		return
	}
	rec := spawnedAgent{
		ID:            env.SpawnedAgent,
		Description:   env.Spawn.Description,
		Name:          env.Spawn.Name,
		Model:         env.DeclaredModel,
		ContextTokens: prev.ContextTokens,
		ContextWindow: prev.ContextWindow,
	}
	if row, ok := spawnTitleJob(ctx, at, env.Spawn.Description); ok {
		rows, err := leaseRows(ctx, at)
		if err != nil || !mayHandOut(rows, spawner, row.ID) {
			rec.UntrustedJob = row.ID
			writeSpawnedAgent(facts, env.SpawnedAgent, rec)
			return
		}
		rec.Job = row.ID
		if tries, err := leaseAttempts(ctx, at); err == nil {
			live := tries.Live(row.ID)
			rec.observeExecution(row, live, live.Status.Started*1000)
		}
		child := jobs.Caller{Host: who.Host, Session: who.Session, Agent: env.SpawnedAgent}
		_ = jobs.NewStore(at.jobs()).Bind(child, row.ID) // without a binding the child still resolves by its spawn record
	}
	writeSpawnedAgent(facts, env.SpawnedAgent, rec)
}

// mayHandOut reports whether a spawner acting under lease spawner may attribute a child to
// job: always when it acts under none, else when job is spawner's own row or one whose
// parent chain reaches it.
func mayHandOut(rows []jobtypes.Job, spawner, job string) bool {
	if spawner == "" {
		return true
	}
	parent := make(map[string]string, len(rows))
	for _, row := range rows {
		parent[row.ID] = row.Parent
	}
	for at, seen := job, map[string]bool{}; at != "" && !seen[at]; at = parent[at] {
		if at == spawner {
			return true
		}
		seen[at] = true
	}
	return false
}

// spawnTitleJob is the live job a spawn title names in the `<parent>/<role> <job>` form:
// the row `<job>`, else the row `<parent>/<job>`, since a job forked beneath its parent
// carries the parent in its id. A title in any other form, or naming a job the store does
// not hold live, names none.
func spawnTitleJob(ctx context.Context, at location, title string) (jobtypes.Job, bool) {
	if at.cacheDir == "" {
		return jobtypes.Job{}, false
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return jobtypes.Job{}, false
	}
	live := slices.DeleteFunc(slices.Clone(rows), func(row jobtypes.Job) bool { return !row.State.Live() })
	return spawnTitleRow(live, title)
}

// spawnTitle is spawnTitleJob for one spawn, asked once however many rules read it.
type spawnTitle func() (jobtypes.Job, bool)

// spawnTitleRow is the row of rows a spawn title in the `<parent>/<role> <job>` form names,
// tried as spawnTitleJob tries them, whatever the row's state.
func spawnTitleRow(rows []jobtypes.Job, title string) (jobtypes.Job, bool) {
	parent, leaf, ok := splitSpawnTitle(title)
	if !ok {
		return jobtypes.Job{}, false
	}
	for _, id := range []string{leaf, fmt.Sprintf("%s/%s", parent, leaf)} {
		if i := slices.IndexFunc(rows, func(row jobtypes.Job) bool { return row.ID == id }); i >= 0 {
			return rows[i], true
		}
	}
	return jobtypes.Job{}, false
}

func splitSpawnTitle(title string) (parent, leaf string, ok bool) {
	fields := strings.Fields(title)
	if len(fields) != 2 {
		return "", "", false
	}
	slash := strings.LastIndex(fields[0], "/")
	if slash <= 0 || slash == len(fields[0])-1 || !jobtypes.ValidID(fields[1]) {
		return "", "", false
	}
	return fields[0][:slash], fields[1], true
}

// spawnedJob reports whether one of the spawn records in facts attributed a worker to job:
// its title names that row of rows, and its spawner could hand the job out.
func spawnedJob(facts hint.Gate, rows []jobtypes.Job, job string) bool {
	return spawnedJobWhere(facts, rows, job, func(spawnedAgent) bool { return true })
}

// liveSpawnedJob is spawnedJob over the agents the host has not said stopped: a stopped
// worker holds its job no longer, so a replacement may be spawned on it.
func liveSpawnedJob(facts, stops hint.Gate, rows []jobtypes.Job, job string) bool {
	return spawnedJobWhere(facts, rows, job, func(rec spawnedAgent) bool { return !stoppedAgent(facts, stops, rec.ID) })
}

func spawnedJobWhere(facts hint.Gate, rows []jobtypes.Job, job string, keep func(spawnedAgent) bool) bool {
	for _, kind := range facts.Kinds(spawnedAgentPrefix) {
		rec, ok := readMarker[spawnedAgent](facts, kind)
		if !ok || rec.UntrustedJob != "" || !keep(rec) {
			continue
		}
		if row, ok := spawnTitleRow(rows, rec.Description); ok && row.ID == job {
			return true
		}
	}
	return false
}

// spawnedAsJob reports whether the spawn record filed under agentID attributed that agent to
// job, as spawnedJob does for any agent of the session.
func spawnedAsJob(facts hint.Gate, rows []jobtypes.Job, agentID, job string) bool {
	rec, ok := readMarker[spawnedAgent](facts, spawnedAgentKind(agentID))
	if !ok || rec.UntrustedJob != "" {
		return false
	}
	row, ok := spawnTitleRow(rows, rec.Description)
	return ok && row.ID == job
}

// registerAgentBase records the base of the checkout a subagent's call runs in for the
// job it was spawned for, as `magus job exec` would, when that job has reported none or
// its recorded base is superseded (see [baseSuperseded]). Reports whether it wrote, so the
// caller re-reads the rows it graded against.
//
// Done by the child's own call, not at spawn: the host picks the child's checkout, and
// only the child's hooks run in it. Without it an attributed worker's first write is
// refused for a missing exec the worker was never going to run.
//
// A registration the job store refuses (another checkout holds the job) is not tried again
// until the row changes: every call would otherwise read the checkout's base again only to
// be refused the same way.
//
// An exited row is left alone. Exec reopens it, so a call after
// `job exit` would undo the exit.
func registerAgentBase(ctx context.Context, deps Dependencies, at location, agentJob string) bool {
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return false
	}
	for _, row := range rows {
		if row.ID != agentJob {
			continue
		}
		if !row.State.Editing() || (row.Registered != 0 && !baseSuperseded(ctx, deps, at, row)) {
			return false
		}
		refusals := hint.NewGate(at.cacheDir, agentBaseRefusals)
		refused := agentBaseRefusedKind(row, at.workspace)
		if refusals.AlreadyFired(refused) {
			return false
		}
		if _, err := jobs.NewStore(at.jobs()).Exec(ctx, agentJob); err != nil {
			// Only a holder conflict lasts until the row changes. A cancelled deadline, lock
			// contention, I/O or a checkout with no revision yet may pass on the next call, so
			// it is never remembered.
			if errors.Is(err, jobs.ErrHeldElsewhere) {
				refusals.MarkFired(refused)
			}
			return false
		}
		return true
	}
	return false
}

// agentBaseRefusals keys the registrations the job store refused, for every caller alike.
const agentBaseRefusals = "guard/agent-base"

// agentBaseRefusedKind names one refused registration: row as it stood, every field of it,
// from the checkout at workspace.
func agentBaseRefusedKind(row jobtypes.Job, workspace string) hint.MarkerKind {
	body, _ := json.Marshal(row)
	sum := sha256.Sum256(append(body, "\x00"+workspace...))
	return hint.MarkerKind("agent-base-refused-" + hex.EncodeToString(sum[:8]))
}

// baseSuperseded reports a registered row whose recorded base diverged from its checkpoint
// and whose checkout has since moved to another revision: an isolated worker registers on
// its first call, at whatever its worktree was created on, and only then switches to the
// branch it was handed.
//
// Only a diverged row is refreshed. Revisions are compared exactly, so re-registering a
// worker that committed on its checkpoint would read its own commit as a divergence.
// Revisions only, through the cheap seam: the dirty digest moves on every edit.
func baseSuperseded(ctx context.Context, deps Dependencies, at location, row jobtypes.Job) bool {
	if row.BaseVerdict != jobtypes.BaseDiverged {
		return false
	}
	live := deps.revision(ctx, at.workspace, "")
	reported, _ := types.ParseCheckpointToken(row.ReportedBase)
	return live != "" && !jobs.SameRevision(live, reported)
}

// continuedRow is the live row a continue's agent was spawned for, by its spawn title; false
// for a spawn, or an agent bound to no live row.
func continuedRow(ctx context.Context, at location, facts hint.Gate, env hookRequest) (jobtypes.Job, bool) {
	if !env.IsContinue {
		return jobtypes.Job{}, false
	}
	rec, ok := readSpawnedAgent(facts, resolveAgentID(facts, env.Target))
	if !ok || rec.UntrustedJob != "" || rec.Job == "" {
		return jobtypes.Job{}, false
	}
	row, live := spawnTitleJob(ctx, at, rec.Description)
	return row, live && row.ID == rec.Job
}

// continueTarget is what magus recorded about the agent a continue addresses, by its id
// or by its name, with the entries on the job its title names.
func continueTarget(ctx context.Context, at location, facts hint.Gate, addressed string, now time.Time) *types.SpawnTarget {
	id := resolveAgentID(facts, addressed)
	target := &types.SpawnTarget{Agent: addressed, IdleMs: agentIdle(facts, id, now)}
	if rec, ok := readSpawnedAgent(facts, id); ok {
		target.Description, target.Model, target.ContextTokens = rec.Description, rec.Model, rec.ContextTokens
		if row, ok := spawnTitleJob(ctx, at, rec.Description); ok {
			target.Entries = row.Entries
		}
	}
	return target
}

// spawnedAs is the label the calling subagent was itself spawned with: its description,
// else its name. "" for a root session, for a host that reports no subagent identity, and
// for a subagent whose spawn magus never saw finish.
func spawnedAs(facts hint.Gate, agentID string) string {
	rec, _ := readSpawnedAgent(facts, agentID)
	return cmp.Or(rec.Description, rec.Name)
}

// recordAgentUsage files a subagent's last observed context size beside its spawn record.
// A transcript with no usage record changes nothing, so a size is never guessed.
func recordAgentUsage(facts hint.Gate, agentID, transcript string) {
	if agentID == "" {
		return
	}
	usage, ok := lastContextUsage(transcript)
	if !ok {
		return
	}
	rec, _ := readSpawnedAgent(facts, agentID)
	rec.ContextTokens = &usage.Tokens
	if usage.Window > 0 {
		rec.ContextWindow = usage.Window
	}
	writeSpawnedAgent(facts, agentID, rec)
}

// agentUsageTail bounds how much of a subagent transcript is read. The file grows every
// turn and only its last usage record is wanted.
const agentUsageTail = 512 << 10

// transcriptUsage is the shapes read from a transcript line: a message's token usage, model
// and content, or the token_count event and function call items another host's rollout
// records.
type transcriptUsage struct {
	Message struct {
		Model string `json:"model"`
		Usage *struct {
			Input      int64 `json:"input_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	// IsSidechain marks a subagent's line written into its parent's transcript.
	IsSidechain *bool  `json:"isSidechain"`
	SessionID   string `json:"sessionId"`
	Type        string `json:"type"`
	Payload     struct {
		Type string `json:"type"`
		// Info is null on a token_count event that reports only rate limits.
		Info *struct {
			Last *struct {
				Input int64 `json:"input_tokens"`
			} `json:"last_token_usage"`
			Window int64 `json:"model_context_window"`
		} `json:"info"`
		Name      string          `json:"name"`
		Arguments string          `json:"arguments"`
		CallID    string          `json:"call_id"`
		Output    json.RawMessage `json:"output"`
	} `json:"payload"`
}

// contextSize is what the model was handed on the line's call and the size of the window
// it was handed it in (0 when the host does not report one), or false for a line that
// reports no usage.
func (u transcriptUsage) contextSize() (tokens, window int64, ok bool) {
	if usage := u.Message.Usage; usage != nil {
		return usage.Input + usage.CacheRead + usage.CacheWrite, 0, true
	}
	if info := u.Payload.Info; u.Type == "event_msg" && u.Payload.Type == "token_count" && info != nil && info.Last != nil {
		// The count already includes the cached tokens, so nothing is added to it.
		return info.Last.Input, info.Window, true
	}
	return 0, 0, false
}

// lastContextUsage reads the latest usage record in the tail of a JSONL transcript. Its
// Tokens are input plus cache-read plus cache-write tokens: what the model was handed on
// its last call, which is the context a resume would have to rebuild. Its Window is the
// host's own figure for how large that context may grow, 0 when it names none. False when
// the tail holds no usage record.
func lastContextUsage(path string) (types.ContextWindow, bool) {
	if !filepath.IsAbs(path) {
		return types.ContextWindow{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return types.ContextWindow{}, false
	}
	defer f.Close()
	return lastContextUsageIn(f)
}

func lastContextUsageIn(f *os.File) (types.ContextWindow, bool) {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return types.ContextWindow{}, false
	}
	start := max(info.Size()-agentUsageTail, 0)
	buf := make([]byte, info.Size()-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return types.ContextWindow{}, false
	}
	// A short read must not feed the unwritten tail of buf to json.Unmarshal.
	lines := bytes.Split(buf[:n], []byte("\n"))
	if start > 0 {
		// The tail cut the first line, and half a record is not one.
		lines = lines[1:]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var rec transcriptUsage
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		if tokens, window, ok := rec.contextSize(); ok {
			return types.ContextWindow{Tokens: tokens, Window: window, Source: types.ContextFromTranscript}, true
		}
	}
	return types.ContextWindow{}, false
}

func readSpawnedAgent(facts hint.Gate, agentID string) (spawnedAgent, bool) {
	if agentID == "" {
		return spawnedAgent{}, false
	}
	return readMarker[spawnedAgent](facts, spawnedAgentKind(agentID))
}

// readMarker decodes one marker of the session. A missing cache dir, an unreadable file
// and a corrupt body all read as absent, so a half-written marker never counts as a record.
func readMarker[T any](facts hint.Gate, kind hint.MarkerKind) (T, bool) {
	var rec T
	if facts.CacheDir() == "" {
		return rec, false
	}
	body, err := os.ReadFile(hint.MarkerPath(facts.CacheDir(), facts.Session(), kind))
	if err != nil || json.Unmarshal(body, &rec) != nil {
		var zero T
		return zero, false
	}
	return rec, true
}

func writeSpawnedAgent(facts hint.Gate, agentID string, rec spawnedAgent) {
	body, err := json.Marshal(rec)
	if err != nil {
		return
	}
	writeAgentMarker(facts, spawnedAgentKind(agentID), body)
}

// writeAgentMarker writes one agent record, best effort. Replaced whole, since a
// subagent's own calls read the record while its parent's hooks may be writing it.
func writeAgentMarker(facts hint.Gate, kind hint.MarkerKind, body []byte) {
	if facts.CacheDir() == "" {
		return
	}
	_ = file.ReplaceFile(hint.MarkerPath(facts.CacheDir(), facts.Session(), kind), body, 0o644) // a lost record reads as none
}

// decidedBy names which side produced a command verdict. A workspace shell rule is the
// working tree's: it has no approved twin to be stricter than.
func decidedBy(v verdict.Judgment) string {
	switch {
	case v.Decision == verdict.Defer || v.Decision == "":
		return ""
	case strings.HasPrefix(v.Rule, workspaceShellPrefix):
		return decidedByWorktree
	}
	return decidedByBuiltin
}
