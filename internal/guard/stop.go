package guard

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/text/plural"
	"github.com/egladman/magus/vcs"
	"mvdan.cc/sh/v3/syntax"
)

// denyRuleStopUnfiled names the refusal of a lease holder's stop while its
// job row carries no filed result.
const denyRuleStopUnfiled denyRuleName = "stop-unfiled"

// judgeStopUnfiled refuses a lease holder's first stop while its row has no
// result, subagent or not. A stop waiting on a bounded run passes with advice
// naming it. A second stop passes with a note.
func judgeStopUnfiled(ctx context.Context, deps Dependencies, raw string, who hookAttribution, at location, lease string) (verdict.Judgment, bool) {
	setting, ok := deps.setting(string(denyRuleStopUnfiled))
	if !ok || setting.Decision == builtin.Off || lease == "" || !slices.Contains(stopEvents, who.Event) {
		return verdict.Judgment{}, false
	}
	env, ok := decodeStop(raw)
	if !ok {
		return verdict.Judgment{}, false
	}
	row, found := unfiledRow(ctx, at, lease)
	if !found {
		return verdict.Judgment{}, false
	}
	if wait, waiting := stopWait(raw, at.cacheDir, time.Now()); waiting {
		return verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Advise,
			Rule:       string(denyRuleStopUnfiled),
			Context:    fmt.Sprintf("magus workspace: job %s is waiting on %s; its completion notice resumes this session.", row.ID, wait),
		}, true
	}
	if env.StopHookActive != nil && *env.StopHookActive {
		return verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Advise,
			Rule:       string(denyRuleStopUnfiled),
			Context: fmt.Sprintf("magus workspace: job %s stopped a second time with no filed result, and stop-unfiled let it through; "+
				"`magus job reap %s` shows the row never passed.", row.ID, row.ID),
		}, true
	}
	decision := verdict.Deny
	if setting.Decision == builtin.Advise {
		decision = verdict.Advise
	}
	v := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: decision, Rule: string(denyRuleStopUnfiled)}
	say := unfiledStopReason(row)
	if decision == verdict.Deny {
		v.Reason = say
	} else {
		v.Context = say
	}
	return v, true
}

// unfiledRow is the live row lease names when its live attempt filed no result
// and did not end by handback: a delivered SubagentHandback call is its report.
func unfiledRow(ctx context.Context, at location, lease string) (jobtypes.Job, bool) {
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return jobtypes.Job{}, false
	}
	tries, err := leaseAttempts(ctx, at)
	if err != nil {
		return jobtypes.Job{}, false
	}
	i := slices.IndexFunc(rows, func(r jobtypes.Job) bool { return r.ID == lease })
	live := tries.Live(lease)
	if i < 0 || live.Status.Result != nil || live.Status.End == jobtypes.AttemptEndHandback || !rows[i].State.Live() {
		return jobtypes.Job{}, false
	}
	return rows[i], true
}

// leaseAttempts are the pinned job store's tries, read when nothing
// pinned one, as [leaseRows] reads the rows.
func leaseAttempts(ctx context.Context, at location) (jobtypes.Attempts, error) {
	if pinned, ok := jobs.SnapshotFromContext(ctx); ok {
		return jobtypes.NewAttempts(pinned.Attempts), pinned.Err
	}
	all, err := jobs.NewStore(at.jobs()).Attempts(ctx)
	return jobtypes.NewAttempts(all), err
}

// unfiledStopReason names the two commands that file the result, first line
// the one a host shows the person.
func unfiledStopReason(row jobtypes.Job) string {
	changed := "each file you changed"
	if row.ReadOnly {
		changed = `nothing: a read-only row files "changed_paths": []`
	}
	return fmt.Sprintf("magus workspace: job %s filed no result, stop refused once [%s]\n"+
		"Run `magus job exit %s --stdin` naming %s; shape: magus job exit --schema",
		row.ID, denyRuleStopUnfiled, row.ID, changed)
}

// judgeStopHeld is v after the rules that hold a stop for work left undone:
// an unfiled result, then an unpushed revision. A deny outranks advice.
func judgeStopHeld(ctx context.Context, deps Dependencies, raw string, who hookAttribution, at location, lease string, v verdict.Judgment) verdict.Judgment {
	rules := []func() (verdict.Judgment, bool){
		func() (verdict.Judgment, bool) {
			return judgeStopUnfiled(withJobStoreRows(ctx, at), deps, raw, who, at, lease)
		},
		func() (verdict.Judgment, bool) { return judgeStopUnpushed(ctx, deps, raw, who, at, lease) },
	}
	for _, rule := range rules {
		if v.Decision == verdict.Deny {
			break
		}
		if held, judged := rule(); judged && (held.Decision == verdict.Deny || v.Decision == verdict.Defer) {
			v = held
		}
	}
	return v
}

// denyRuleStopUnpushed names the refusal of a root's stop while its checkout
// holds a revision no remote has and the push rules would let out.
const denyRuleStopUnpushed denyRuleName = "stop-unpushed"

// pushLines are, per backend, the line that publishes the checkout's revision.
var pushLines = map[string]string{"git": "git push", "hg": "hg push", "sl": "sl push", "jj": "jj git push"}

// judgeStopUnpushed refuses a root session's first stop while its checkout's
// revision is on no remote and the guard would let its push out. A lease
// holder, a subagent, a second stop and a dirty tree all go unjudged.
func judgeStopUnpushed(ctx context.Context, deps Dependencies, raw string, who hookAttribution, at location, lease string) (verdict.Judgment, bool) {
	setting, ok := deps.setting(string(denyRuleStopUnpushed))
	if !ok || setting.Decision == builtin.Off || lease != "" || who.Agent != "" || !slices.Contains(stopEvents, who.Event) {
		return verdict.Judgment{}, false
	}
	env, ok := decodeStop(raw)
	if !ok || (env.StopHookActive != nil && *env.StopHookActive) {
		return verdict.Judgment{}, false
	}
	commit, push, unpushed := unpushedRevision(ctx, deps, at.workspace)
	if !unpushed {
		return verdict.Judgment{}, false
	}
	// The push is judged as the call would be, so a workspace's own push rules count.
	pushed := Judge(ctx, deps, Request{Input: push, DryRun: true, Dir: at.workspace,
		Host: who.Host, Form: who.Form, Session: who.Session, Transcript: who.Transcript, Window: who.Window})
	if pushed.Decision == verdict.Deny || pushed.Decision == verdict.Ask {
		return verdict.Judgment{}, false
	}
	v := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Rule: string(denyRuleStopUnpushed)}
	say := fmt.Sprintf("magus workspace: %s is on no remote and its push would pass, stop refused once [%s]\n"+
		"Run `%s`; stop again to leave it unpushed.", commit, denyRuleStopUnpushed, push)
	if setting.Decision == builtin.Advise {
		v.Decision, v.Context = verdict.Advise, say
		return v, true
	}
	v.Reason = say
	return v, true
}

// unpushedRevision is the revision dir's clean checkout stands at, with the
// line that publishes it. A remote is configured and none of its refs reaches it.
func unpushedRevision(ctx context.Context, deps Dependencies, dir string) (commit, push string, unpushed bool) {
	res, err := vcs.Resolve(ctx, dir, "", deps.VCS)
	if err != nil || res.VCS == nil {
		return "", "", false
	}
	push, ok := pushLines[res.VCS.Name()]
	if !ok {
		return "", "", false
	}
	if remote, err := res.VCS.ConfiguredRemote(dir); err != nil || remote == "" {
		return "", "", false
	}
	if dirty, err := res.VCS.Dirty(ctx, dir, nil); err != nil || dirty {
		return "", "", false
	}
	commit = deps.revision(ctx, dir, "")
	if commit == "" {
		return "", "", false
	}
	local, err := res.VCS.UnpublishedRevisions(ctx, dir, commit)
	if err != nil || len(local) == 0 {
		return "", "", false
	}
	return commit, push, true
}

// denyRuleBackgroundLeft names the refusal of an agent's stop while shell commands it ran in
// the background are still running.
const denyRuleBackgroundLeft denyRuleName = "background-left"

// denyRuleBackgroundUnbounded names the refusal of a backgrounded shell command nothing ends.
const denyRuleBackgroundUnbounded denyRuleName = "background-unbounded"

// backgroundLimits are the background rules' figures from the workspace's guard.builtins.
// ceiling is what background-unbounded offers. advise and deny are the silences past which
// background-silent advises, then refuses.
type backgroundLimits struct {
	ceiling time.Duration
	advise  time.Duration
	deny    time.Duration
}

func configuredBackgroundLimits(deps Dependencies) backgroundLimits {
	unbounded, _ := deps.setting(string(denyRuleBackgroundUnbounded))
	silent, _ := deps.setting(string(denyRuleBackgroundSilent))
	return backgroundLimits{ceiling: unbounded.Ceiling(), advise: silent.SilentAdvise(), deny: silent.SilentDeny()}
}

// denyRuleBackgroundSilent names the advice, then the refusal, a session gets while one
// of its background tasks has gone silent.
const denyRuleBackgroundSilent denyRuleName = "background-silent"

// rootBackgroundAge is how old a root session's background task must be before its stop
// names it. A root wakes on a task's completion notice, so a young task is one it waits on.
const rootBackgroundAge = 30 * time.Minute

// stopEnvelope is a host's stop event: an agent ending its turn. stop_hook_active is the
// field that marks one, on a Stop or SubagentStop event.
type stopEnvelope struct {
	StopHookActive       *bool  `json:"stop_hook_active"`
	ToolName             string `json:"tool_name"`
	TranscriptPath       string `json:"transcript_path"`
	AgentID              string `json:"agent_id"`
	AgentTranscriptPath  string `json:"agent_transcript_path"`
	LastAssistantMessage string `json:"last_assistant_message"`
}

// decodeStop reads raw as a stop event, false for anything else.
func decodeStop(raw string) (stopEnvelope, bool) {
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return stopEnvelope{}, false
	}
	var env stopEnvelope
	if json.Unmarshal([]byte(raw), &env) != nil || env.StopHookActive == nil || env.ToolName != "" {
		return stopEnvelope{}, false
	}
	return env, true
}

// advisoryBackgroundLeft holds a root's background-left advice to one firing per task per
// session; see backgroundTaskKey.
const advisoryBackgroundLeft hint.MarkerKind = "background-left"

// judgeStop answers a stop event from the tasks its transcript leaves running, false when
// it has nothing to say. A subagent with one running is refused, a root is advised once per
// old task.
func judgeStop(deps Dependencies, said hint.Gate, raw, resumesFrom string, now time.Time) (verdict.Judgment, bool) {
	env, ok := decodeStop(raw)
	if !ok {
		return verdict.Judgment{}, false
	}
	v, judged, resumes := judgeStopTasks(deps, said, env, resumesFrom, now)
	if env.AgentID != "" && v.Decision != verdict.Deny && !resumes {
		said.Touch(stoppedAgentKind(env.AgentID))
	}
	return v, judged
}

func judgeStopTasks(deps Dependencies, said hint.Gate, env stopEnvelope, resumesFrom string, now time.Time) (v verdict.Judgment, judged, resumes bool) {
	setting, ok := deps.setting(string(denyRuleBackgroundLeft))
	if !ok || setting.Decision == builtin.Off {
		return verdict.Judgment{}, false, false
	}
	subagent := env.AgentID != ""
	transcript := env.TranscriptPath
	if subagent {
		transcript = env.AgentTranscriptPath
	}
	if transcript == "" {
		return verdict.Judgment{}, false, false
	}
	read, err := sessions.ReadBackgroundTranscript(transcript, said.CacheDir(), now)
	if err != nil {
		return verdict.Judgment{}, false, false
	}
	resumes, why := sessions.HostResumes(resumesFrom, read.HostVersion)
	if subagent && resumes && len(read.Tasks) > 0 {
		return verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Advise,
			Rule:       string(denyRuleBackgroundLeft),
			Context: fmt.Sprintf("magus workspace: this stop stands and the job stays yours: %s.\n%s you ran in the background %s still running:\n%s",
				why, plural.Word(len(read.Tasks), "A shell command", "Shell commands"), plural.Word(len(read.Tasks), "is", "are"), stoppableTasks(read.Tasks, now)),
		}, true, true
	}
	tasks := slices.DeleteFunc(slices.Clone(read.Tasks), func(t sessions.BackgroundTask) bool { return endsOnItsOwn(t.Command) })
	if subagent && len(tasks) == 0 && len(read.Tasks) > 0 {
		// Stopping is how a subagent waits for these: each notice starts its next turn.
		return verdict.Judgment{}, false, true
	}
	if !subagent {
		// Age is checked first, so a young task never spends its one firing.
		tasks = slices.DeleteFunc(tasks, func(t sessions.BackgroundTask) bool {
			return now.Sub(t.Started) < rootBackgroundAge || said.MarkFired(backgroundTaskKey(advisoryBackgroundLeft, t))
		})
	}
	if len(tasks) == 0 {
		return verdict.Judgment{}, false, false
	}
	// A subagent's notice arrives only after a stop this refuses, so stopping is its remedy.
	// A second stop passes as advice: the host overrides a stop refused too often.
	if subagent && setting.Decision == builtin.Deny {
		refused := verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Deny,
			Rule:       string(denyRuleBackgroundLeft),
			Reason: fmt.Sprintf("magus workspace: this stop is refused while background tasks still run\nStop each, or background a wait as `magus job exec --timeout <d> -- <command>`:\n%s\n%s.",
				stoppableTasks(tasks, now), why),
		}
		if env.StopHookActive != nil && *env.StopHookActive {
			return passStop(refused, heldStop, string(denyRuleBackgroundLeft)), true, false
		}
		return refused, true, false
	}
	return verdict.Judgment{
		APIVersion: agent.GuardAPIVersion,
		Decision:   verdict.Advise,
		Rule:       string(denyRuleBackgroundLeft),
		Context: fmt.Sprintf("magus workspace: %s this session ran in the background %s still running; stop any nothing waits on:\n%s",
			plural.Word(len(tasks), "a shell command", "shell commands"), plural.Word(len(tasks), "is", "are"), stoppableTasks(tasks, now)),
	}, true, false
}

// JobBackgroundCommands lists the background commands the session holding row still runs,
// each with the call that stops it. It leaves out those that end on their own. It is empty
// for none, and for a transcript it cannot read.
func JobBackgroundCommands(workspace string, row jobtypes.Job, now time.Time) string {
	s, ok := sessions.NewestHeartbeat(row, workspace)
	if !ok || s.Transcript == "" {
		return ""
	}
	tasks, err := sessions.LiveBackgroundTasks(s.Transcript, "", now)
	if err != nil {
		return ""
	}
	tasks = slices.DeleteFunc(tasks, func(t sessions.BackgroundTask) bool { return endsOnItsOwn(t.Command) })
	return stoppableTasks(tasks, now)
}

// endsOnItsOwn reports a backgrounded `magus job exec --timeout` run or commit. Each ends on
// its own and its completion notice reports the result, so refusing the stop would only
// send the agent to kill it.
func endsOnItsOwn(command string) bool {
	f, err := parseFile(command, DialectBash)
	if err != nil {
		return false
	}
	ends, work := true, false
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CallExpr:
			words := literalWords(n.Args)
			if len(words) == 0 {
				return true
			}
			name := path.Base(words[0])
			c := hint.Invocation{Name: name, Args: words[1:]}
			switch sub, _ := vcsSubcommand(c); {
			case name == "magus" && boundedByJobExec(c.Args), (name == "git" || vcsGlobals[name] != nil) && slices.Contains([]string{"commit", "ci", "merge", "cherry-pick", "revert"}, sub):
				work = true
			case !instantBuiltins[name]:
				ends = false
			}
			// A job exec's command is bounded by it, so its words are not read as calls.
			return false
		case *syntax.WhileClause, *syntax.ForClause:
			ends = false
		}
		return ends
	})
	return ends && work
}

// sessionEnded reports whether raw is a SessionEnd. A subagent's stop
// is a pause, since its parent can continue it. A root's Stop ends a turn.
func sessionEnded(raw string) bool {
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return false
	}
	var env struct {
		HookEventName string `json:"hook_event_name"`
	}
	return json.Unmarshal([]byte(raw), &env) == nil && env.HookEventName == "SessionEnd"
}

// subagentStopped reports a subagent's stop. Cursor's stop names no
// agent, so its row reads as it did before the stop.
func subagentStopped(raw string) bool {
	stop, ok := decodeStop(raw)
	return ok && stop.AgentID != ""
}

// endStoppedSession settles c's row when the guard let raw stand. A SessionEnd
// ends it and reports true. A holder's stop stamps it unless the host resumes a
// subagent (see resumedStop) or a session waits on a bounded run.
func endStoppedSession(ctx context.Context, store *jobs.Store, c jobs.Caller, raw, resumesFrom string, v verdict.Judgment) (bool, error) {
	switch {
	case v.Decision == verdict.Deny:
		return false, nil
	case sessionEnded(raw):
		_, ended, err := store.EndSession(ctx, c)
		return ended, err
	case subagentStopped(raw):
		now := time.Now()
		resumed := resumedStop(raw, resumesFrom, now)
		var errs []error
		if !resumed {
			errs = append(errs, store.StampHolderStopped(ctx, c))
		}
		if !resumed && !waitingStop(raw, now) {
			errs = append(errs, store.EndCallerAttempt(ctx, c, jobtypes.AttemptEndStop, now))
		}
		return false, errors.Join(errs...)
	case holdsLease(store, c):
		at, _ := ctx.Value(locationKey{}).(location)
		if _, waiting := stopWait(raw, at.cacheDir, time.Now()); waiting {
			return false, nil
		}
		return false, store.StampHolderStopped(ctx, c)
	}
	return false, nil
}

// holdsLease reports a live binding for c, which a session takes with `job exec`.
func holdsLease(store *jobs.Store, c jobs.Caller) bool {
	b := store.Binding(c)
	return c.Identified() && b.Job != "" && !b.Gone
}

// waitingStop reports a subagent stop that leaves a background task running.
// Its try stays started until a handback, an exit or the deadline.
func waitingStop(raw string, now time.Time) bool {
	env, ok := decodeStop(raw)
	if !ok || env.AgentID == "" || env.AgentTranscriptPath == "" {
		return false
	}
	read, err := sessions.ReadBackgroundTranscript(env.AgentTranscriptPath, "", now)
	return err == nil && len(read.Tasks) > 0
}

// resumedStop reports a subagent stop that leaves a task running which resumes the subagent
// on completion. Ending its job then would tombstone the binding its next turn needs.
func resumedStop(raw, resumesFrom string, now time.Time) bool {
	env, ok := decodeStop(raw)
	if !ok || env.AgentID == "" || env.AgentTranscriptPath == "" {
		return false
	}
	read, err := sessions.ReadBackgroundTranscript(env.AgentTranscriptPath, "", now)
	if err != nil || len(read.Tasks) == 0 {
		return false
	}
	if slices.ContainsFunc(read.Tasks, func(t sessions.BackgroundTask) bool { return endsOnItsOwn(t.Command) }) {
		return true
	}
	resumes, _ := sessions.HostResumes(resumesFrom, read.HostVersion)
	return resumes
}

// describeTasks lists tasks one per line: id, start, age and the command's first line.
func describeTasks(tasks []sessions.BackgroundTask, now time.Time) string {
	const commandWidth = 100
	var b strings.Builder
	for _, t := range tasks {
		command := firstLine(t.Command)
		if len(command) > commandWidth {
			command = command[:commandWidth] + "..."
		}
		fmt.Fprintf(&b, "  %s  started %s, %s ago: %s\n",
			cmp.Or(t.ID, "(no id)"), t.Started.UTC().Format("15:04:05Z"), now.Sub(t.Started).Round(time.Second), command)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// stoppableTasks lists tasks as describeTasks does, each with the call that stops it. A task
// with no id has no call to name.
func stoppableTasks(tasks []sessions.BackgroundTask, now time.Time) string {
	lines := make([]string, 0, len(tasks))
	for _, t := range tasks {
		line := describeTasks([]sessions.BackgroundTask{t}, now)
		if t.ID != "" {
			line += fmt.Sprintf("\n    stop it: TaskStop {\"task_id\": %q}", t.ID)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// backgroundTaskKey names t's marker under kind: its id, or its start and command when the
// transcript named no id. It is hashed, so the file name holds no command text.
func backgroundTaskKey(kind hint.MarkerKind, t sessions.BackgroundTask) hint.MarkerKind {
	subject := t.ID
	if subject == "" {
		subject = fmt.Sprintf("%s\x00%s", t.Started.UTC().Format(time.RFC3339Nano), t.Command)
	}
	sum := sha256.Sum256([]byte(subject))
	return hint.MarkerKind(fmt.Sprintf("%s-%s", kind, hex.EncodeToString(sum[:6])))
}

// judgeBackgroundSilent is a root's per-call word on its silent background tasks: a refusal
// past limits.deny, else advice past limits.advise, once per task on said. It skips watchers
// with an expiry and never stops a task.
func judgeBackgroundSilent(transcript string, limits backgroundLimits, said hint.Gate, now time.Time) (denial, advice) {
	if transcript == "" {
		return denial{}, advice{}
	}
	tasks, err := sessions.LiveBackgroundTasks(transcript, said.CacheDir(), now)
	if err != nil {
		return denial{}, advice{}
	}
	silentFor := func(t sessions.BackgroundTask) time.Duration { return now.Sub(lastHeard(t)) }
	tasks = slices.DeleteFunc(tasks, func(t sessions.BackgroundTask) bool {
		return !t.Expires.IsZero() || silentFor(t) < limits.advise
	})
	why := fmt.Sprintf("A background task's output file and event notices are the only sign it is working. One that writes nothing for %s is more likely waiting on a stdin nobody feeds, a lock, or a prompt than doing slow work: a `python3 -` reading an unfed stdin sat that way for eight hours. Past %s of silence each call is advised, once per task; past %s each call but a read is refused until the task is stopped. Silence is measured from the task's start, its output file's last write, and its newest event notice, whichever is latest. A watcher with an expiry is not judged: the host ends it. magus never stops a task itself. The figures are background-silent's advise_minutes and deny_minutes in the workspace's magus\\guard.builtins.", limits.advise, limits.advise, limits.deny)
	if stuck := slices.DeleteFunc(slices.Clone(tasks), func(t sessions.BackgroundTask) bool { return silentFor(t) < limits.deny }); len(stuck) > 0 {
		return denial{
			Say: fmt.Sprintf("magus workspace: %s this session ran in the background %s written nothing for over %s; stop %s before anything else:\n%s\n%s",
				plural.Word(len(stuck), "a shell command", "shell commands"), plural.Word(len(stuck), "has", "have"), limits.deny, plural.Word(len(stuck), "it", "each"), silentTasks(stuck, now), resumeAfterStop(limits.ceiling)),
			Why: why,
		}, advice{}
	}
	tasks = slices.DeleteFunc(tasks, func(t sessions.BackgroundTask) bool {
		return said.MarkFired(backgroundTaskKey(hint.MarkerKind(denyRuleBackgroundSilent), t))
	})
	if len(tasks) == 0 {
		return denial{}, advice{}
	}
	return denial{}, advice{
		Say: fmt.Sprintf("magus workspace: %s this session ran in the background %s written nothing for over %s; stop any that is stuck:\n%s\n%s",
			plural.Word(len(tasks), "a shell command", "shell commands"), plural.Word(len(tasks), "has", "have"), limits.advise, silentTasks(tasks, now), resumeAfterStop(limits.ceiling)),
		Why: why,
	}
}

// movedUnboundedAdvice adds background-unbounded's half for a call the host moved after
// it was judged to judgment. Root only: a subagent's hook names its parent's transcript.
func (d Dependencies) movedUnboundedAdvice(markers hint.Gate, who hookAttribution, dryRun bool, dialect Dialect, judgment verdict.Judgment, whys map[string]string) verdict.Judgment {
	setting, ok := d.setting(string(denyRuleBackgroundUnbounded))
	if !ok || setting.Decision == builtin.Off || who.Agent != "" || dryRun || judgment.Decision == verdict.Deny {
		return judgment
	}
	a := adviseMovedUnbounded(who.Transcript, configuredBackgroundLimits(d).ceiling, dialect, d.heldBy(markers, string(denyRuleBackgroundUnbounded)), time.Now())
	if a.Say == "" {
		return judgment
	}
	whys[a.Say] = a.Why
	if judgment.Decision == verdict.Advise {
		judgment.Context += "\n\n" + a.Say
	} else {
		judgment.Decision, judgment.Context, judgment.Rule = verdict.Advise, a.Say, string(denyRuleBackgroundUnbounded)
	}
	return judgment
}

// adviseMovedUnbounded is background-unbounded's word on a foreground call the host moved
// to the background at its timeout. Only the call's result says so, so the next call
// reads it from the transcript and advises once per task, never refusing.
func adviseMovedUnbounded(transcript string, ceiling time.Duration, d Dialect, said hint.Gate, now time.Time) advice {
	if transcript == "" {
		return advice{}
	}
	tasks, err := sessions.LiveBackgroundTasks(transcript, said.CacheDir(), now)
	if err != nil {
		return advice{}
	}
	var moved []sessions.BackgroundTask
	for _, t := range tasks {
		if !t.Moved || !denyUnboundedBackground(t.Command, true, d, ceiling).refused() {
			continue
		}
		if !said.MarkFired(backgroundTaskKey(hint.MarkerKind(denyRuleBackgroundUnbounded), t)) {
			moved = append(moved, t)
		}
	}
	if len(moved) == 0 {
		return advice{}
	}
	bound := fmt.Sprintf("%dm", int(ceiling.Minutes()))
	return advice{
		Say: fmt.Sprintf("magus workspace: the host moved %s to the background at its timeout:\n%s\nStop one that will not finish; rerun it as `magus job exec --timeout %s -- <command>`.",
			plural.Word(len(moved), "a foreground shell command", "foreground shell commands"), stoppableTasks(moved, now), bound),
		Why: "A host moves a foreground call that outlives its tool timeout to the background, and from then on it runs unbounded: the host stops it only when asked, and an agent that ends first leaves it running with nobody told. " +
			"PreToolUse judged the call as foreground, so background-unbounded could not refuse it; the host reports the move only in the call's result. " +
			"magus reads that result from the transcript on the session's next call and advises once per task. A magus target run and a `job exec --timeout` run are bounded already and are not named.",
	}
}

// resumeAfterStop says what stopping a background task loses and how to pick its work back
// up. A stop is then never a guess about lost output.
func resumeAfterStop(ceiling time.Duration) string {
	bound := fmt.Sprintf("%dm", int(ceiling.Minutes()))
	return fmt.Sprintf("Stopping ends only the process: its output file stays on disk, and reads still pass, so read it first if you need it. A magus run keeps its output ref and run history (`magus query output <ref>`). To pick the work back up, rerun the command bounded: `timeout %s <command>` or `magus job exec --timeout %s -- <command>`.", bound, bound)
}

// silentTasks lists tasks as stoppableTasks does, each with how long it has been silent
// and the output file a stop leaves behind.
func silentTasks(tasks []sessions.BackgroundTask, now time.Time) string {
	lines := make([]string, 0, len(tasks))
	for _, t := range tasks {
		line := stoppableTasks([]sessions.BackgroundTask{t}, now)
		head, rest, _ := strings.Cut(line, "\n")
		line = fmt.Sprintf("%s (silent %s)", head, now.Sub(lastHeard(t)).Round(time.Second))
		if rest != "" {
			line += "\n" + rest
		}
		if t.Output != "" {
			line += "\n    output: " + t.Output
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// lastHeard is when t last showed it was working: its start, its output file's last
// write, or its newest event notice.
func lastHeard(t sessions.BackgroundTask) time.Time {
	last := t.Started
	if t.Heard.After(last) {
		last = t.Heard
	}
	if t.Output != "" {
		if info, err := os.Stat(t.Output); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

// denyUnboundedBackground refuses a background shell command nothing in the line ends. A
// `magus job exec --timeout` or `timeout N` prefix bounds it, and a magus target run has its
// own timeout. An unparsable line is left to the host.
func denyUnboundedBackground(command string, background bool, d Dialect, ceiling time.Duration) denial {
	if !background {
		return denial{}
	}
	f, err := parseFile(command, effectiveDialect(d))
	if err != nil {
		return denial{}
	}
	program := unboundedStmts(f.Stmts, d)
	if program == "" {
		return denial{}
	}
	bound := fmt.Sprintf("%dm", int(ceiling.Minutes()))
	say := fmt.Sprintf("magus workspace: `%s` runs in the background unbounded; bound it at the ceiling: `magus job exec --timeout %s -- <command>`.", program, bound)
	if wait := hostedRunWait(command, d, ceiling); wait != "" {
		say += " " + wait
	}
	return denial{
		Say: say,
		Why: "A backgrounded command outlives the agent that started it: the host stops it only when asked, and an agent that finishes first leaves it running with nobody told. " +
			"`magus job exec --timeout D -- cmd` runs it in its own process group under the broker, which names its owner (your lease) in `magus server status`, stops the whole group at the deadline or when the wrapper dies, and files one attention row when it does. " +
			"`timeout N` or `gtimeout N` in front of each command that can run long also bounds it; stock macOS ships neither, and Homebrew's coreutils installs `gtimeout`. " +
			"timeout signals its own process group, so a child that starts its own session (setsid, a daemon) escapes it, and `--foreground` narrows it to the direct child; `--kill-after` sends KILL to a command that ignores TERM. " +
			"A magus target run is bounded by its target's timeout and passes, and so do builtins that return at once (cd, export, echo). A pipeline is bounded by its first command, since the rest end with its output. Running the command in the foreground passes too, since the host times a foreground call out. " +
			"The ceiling is background-unbounded's ceiling_minutes in the workspace's magus\\guard.builtins.",
	}
}

// hostedRunWait names the wait for a hosted CI run when line reads one with `gh run` or
// `gh pr checks`, "" otherwise. Its completion notice is the only wake that costs nothing.
func hostedRunWait(line string, d Dialect, ceiling time.Duration) string {
	f, err := parseFile(line, effectiveDialect(d))
	if err != nil {
		return ""
	}
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok && !found {
			found = slices.ContainsFunc(peelWrappers(literalWords(call.Args), d), readsHostedRun)
		}
		return !found
	})
	if !found {
		return ""
	}
	bound := fmt.Sprintf("%dm", int(ceiling.Minutes()))
	return fmt.Sprintf("A hosted CI run is waited on backgrounded: `magus job exec --timeout %s -- gh run watch <run-id> --exit-status`, or `magus job exec --timeout %s -- gh pr checks <pr> --watch`; its completion notice wakes you.", bound, bound)
}

// readsHostedRun reports a `gh run` or `gh pr checks` invocation.
func readsHostedRun(c hint.Invocation) bool {
	if path.Base(c.Name) != "gh" || len(c.Args) == 0 {
		return false
	}
	return c.Args[0] == "run" || (len(c.Args) > 1 && c.Args[0] == "pr" && c.Args[1] == "checks")
}

// unboundedStmts is the first program in stmts nothing bounds, "" when every one is bounded.
func unboundedStmts(stmts []*syntax.Stmt, d Dialect) string {
	for _, s := range stmts {
		if p := unboundedStmt(s, d); p != "" {
			return p
		}
	}
	return ""
}

func unboundedStmt(s *syntax.Stmt, d Dialect) string {
	if s == nil || s.Cmd == nil {
		return ""
	}
	switch c := s.Cmd.(type) {
	case *syntax.CallExpr:
		return unboundedCall(literalWords(c.Args), d)
	case *syntax.BinaryCmd:
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			// The later stages read the first one's output and end with it.
			return unboundedStmt(c.X, d)
		}
		return cmp.Or(unboundedStmt(c.X, d), unboundedStmt(c.Y, d))
	case *syntax.Subshell:
		return unboundedStmts(c.Stmts, d)
	case *syntax.Block:
		return unboundedStmts(c.Stmts, d)
	case *syntax.IfClause:
		for clause := c; clause != nil; clause = clause.Else {
			if p := cmp.Or(unboundedStmts(clause.Cond, d), unboundedStmts(clause.Then, d)); p != "" {
				return p
			}
		}
		return ""
	case *syntax.ForClause:
		if _, ok := c.Loop.(*syntax.WordIter); ok {
			return unboundedStmts(c.Do, d)
		}
		return "for"
	case *syntax.WhileClause:
		if c.Until {
			return "until"
		}
		return "while"
	case *syntax.CaseClause:
		for _, item := range c.Items {
			if p := unboundedStmts(item.Stmts, d); p != "" {
				return p
			}
		}
		return ""
	case *syntax.TimeClause:
		return unboundedStmt(c.Stmt, d)
	case *syntax.DeclClause, *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause, *syntax.FuncDecl:
		return ""
	default:
		return "the line"
	}
}

// instantBuiltins return at once, so they need no bound.
var instantBuiltins = map[string]bool{
	"cd": true, "pushd": true, "popd": true, "export": true, "unset": true, "set": true,
	"shopt": true, "true": true, "false": true, ":": true, "echo": true, "printf": true,
	"pwd": true, "test": true, "[": true, "umask": true, "alias": true, "type": true,
	"hash": true,
}

// timeoutDuration is the duration operand timeout(1) takes: a number with an optional
// s, m, h or d suffix.
var timeoutDuration = regexp.MustCompile(`^(?:[0-9]+\.?[0-9]*|\.[0-9]+)[smhd]?$`)

// unboundedCall is the program words runs that nothing bounds, "" when it is bounded.
func unboundedCall(words []string, d Dialect) string {
	if len(words) == 0 {
		return ""
	}
	name := path.Base(words[0])
	switch {
	case words[0] == "":
		return "a command named by a parameter"
	case name == "timeout" || name == "gtimeout":
		if boundedByTimeout(words[1:]) {
			return ""
		}
		return name
	case shells[name]:
		if script, ok := shellDashC(words[1:]); ok {
			return unboundedLine(script, wrapperShellDialect(name, d))
		}
		return name
	case name == "eval":
		return unboundedLine(strings.Join(words[1:], " "), d)
	case name == "magus":
		inv := peelWrappers(words, d)[0]
		if _, ok := parseTargetRun(inv); ok || boundedByJobExec(inv.Args) {
			return ""
		}
		return name
	case wrappers[name]:
		rest := skipWrapperArgs(name, words[1:])
		if len(rest) == 0 {
			return ""
		}
		return unboundedCall(rest, d)
	case instantBuiltins[name]:
		return ""
	}
	return name
}

// boundedByTimeout reports whether timeout's arguments give it a nonzero duration and a
// program to run.
func boundedByTimeout(args []string) bool {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if wrapperValueFlags[args[0]] && len(args) > 1 {
			args = args[2:]
			continue
		}
		args = args[1:]
	}
	if len(args) < 2 || !timeoutDuration.MatchString(args[0]) {
		return false
	}
	return strings.Trim(strings.TrimRight(args[0], "smhd"), "0.") != ""
}

// boundedByJobExec reports whether magus's arguments are `job exec --timeout D -- cmd`
// with a positive D and a command after the separator. Global flags may come first.
func boundedByJobExec(args []string) bool {
	sep := slices.Index(args, "--")
	if sep < 0 || sep == len(args)-1 {
		return false
	}
	head := args[:sep]
	verb := slices.Index(head, "job")
	if verb < 0 || verb+1 >= len(head) || head[verb+1] != "exec" {
		return false
	}
	for i, a := range head {
		name, value, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || name != "timeout" {
			continue
		}
		if !joined && i+1 < len(head) {
			value = head[i+1]
		}
		d, err := time.ParseDuration(value)
		return err == nil && d > 0
	}
	return false
}

// unboundedLine parses script and reports its first unbounded program; a script that does
// not parse reports itself.
func unboundedLine(script string, d Dialect) string {
	f, err := parseFile(script, effectiveDialect(d))
	if err != nil {
		return "the script"
	}
	return unboundedStmts(f.Stmts, d)
}
