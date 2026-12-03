package guard

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/job"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/text/plural"
	"mvdan.cc/sh/v3/syntax"
)

// denyRuleBackgroundLeft names the refusal of an agent's stop while shell commands it ran in
// the background are still running.
const denyRuleBackgroundLeft denyRuleName = "background-left"

// denyRuleBackgroundUnbounded names the refusal of a backgrounded shell command nothing ends.
const denyRuleBackgroundUnbounded denyRuleName = "background-unbounded"

// backgroundLimits are the background rules' figures as the workspace set them in its
// guard.builtins: the ceiling background-unbounded offers, and the silences past which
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

// judgeStop answers an agent's stop event from the background tasks its transcript leaves
// running, false when it has nothing to say. A subagent with any task still running is
// refused, since no notice of the task reaches anyone once it ends. A root session is
// advised of tasks older than rootBackgroundAge, since the person is there to decide.
//
// A root hears of each task once per session, held on said: a task whose end never
// reached the transcript would otherwise be named after every turn.
//
// The transcript is the host's record, read by shape; a host whose transcript records no
// background task in that shape gets no answer, never a refusal.
//
// A subagent whose host resumes it when a background task completes, at or past
// resumesFrom (see hostResumes), is let through with advice: the notice reaches the
// subagent itself.
//
// A subagent's stop that stands is recorded on said, so a later spawn on the job it held is
// not refused as a second worker (see stoppedAgent). A resumed subagent still holds its
// job, so its stop is not recorded.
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
	read, err := readBackgroundTranscript(transcript, said.CacheDir(), now)
	if err != nil {
		return verdict.Judgment{}, false, false
	}
	resumes, why := hostResumes(resumesFrom, read.hostVersion)
	if subagent && resumes && len(read.tasks) > 0 {
		return verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Advise,
			Rule:       string(denyRuleBackgroundLeft),
			Context: fmt.Sprintf("magus workspace: this stop stands and the job stays yours: %s.\n%s you ran in the background %s still running:\n%s",
				why, plural.Word(len(read.tasks), "A shell command", "Shell commands"), plural.Word(len(read.tasks), "is", "are"), stoppableTasks(read.tasks, now)),
		}, true, true
	}
	tasks := slices.DeleteFunc(slices.Clone(read.tasks), func(t backgroundTask) bool { return endsOnItsOwn(t.Command) })
	if subagent && len(tasks) == 0 && len(read.tasks) > 0 {
		// Stopping is how a subagent waits for these: each notice starts its next turn.
		return verdict.Judgment{}, false, true
	}
	if !subagent {
		// Age is checked first, so a young task never spends its one firing.
		tasks = slices.DeleteFunc(tasks, func(t backgroundTask) bool {
			return now.Sub(t.Started) < rootBackgroundAge || said.MarkFired(backgroundTaskKey(advisoryBackgroundLeft, t))
		})
	}
	if len(tasks) == 0 {
		return verdict.Judgment{}, false, false
	}
	// A subagent's notice arrives only after a stop this refuses, so stopping is its remedy.
	// A second stop passes with the refusal as advice, as a workspace stop rule's does: the
	// host overrides a stop refused too often, and the refusal would hold it open for that.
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

// hostResumes reports whether a host at version resumes a stopped subagent when a background
// task it left running completes, and says why in a clause. from is the first version that
// does, as the wiring declares it (types.Limits.ResumesOnBackgroundFrom), "" when none
// does. The hook input names no host version, so version is the one the transcript records.
func hostResumes(from, version string) (bool, string) {
	if from == "" {
		return false, "the wiring declares no host version that resumes a subagent when its background task completes"
	}
	floor, ok := parseVersion(from)
	if !ok {
		return false, fmt.Sprintf("the wiring's resume version %q is not a dotted version", from)
	}
	if version == "" {
		return false, fmt.Sprintf("the transcript names no host version to compare with %s, the first that resumes a subagent when its background task completes", from)
	}
	got, ok := parseVersion(version)
	if !ok {
		return false, fmt.Sprintf("the transcript's host version %q is not a dotted version to compare with %s", version, from)
	}
	if compareVersions(got, floor) < 0 {
		return false, fmt.Sprintf("host version %s is below %s, the first that resumes a subagent when its background task completes", version, from)
	}
	return true, fmt.Sprintf("host version %s resumes this subagent when each task completes", version)
}

// parseVersion reads a dotted version such as 2.1.299; a suffix after "-" or "+" is
// dropped, so 2.1.299-beta compares as 2.1.299.
func parseVersion(s string) ([]int, bool) {
	core, _, _ := strings.Cut(s, "-")
	core, _, _ = strings.Cut(core, "+")
	var out []int
	for part := range strings.SplitSeq(core, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// compareVersions orders a and b with a missing part read as 0, so 2.1 equals 2.1.0.
func compareVersions(a, b []int) int {
	for i := range max(len(a), len(b)) {
		if c := cmp.Compare(partAt(a, i), partAt(b, i)); c != 0 {
			return c
		}
	}
	return 0
}

func partAt(v []int, i int) int {
	if i < len(v) {
		return v[i]
	}
	return 0
}

// JobBackgroundCommands lists the background commands the session holding row
// still runs, each with the call that stops it, leaving out those that end on
// their own. "" for none, and for a transcript it cannot read.
func JobBackgroundCommands(workspace string, row jobtypes.Job, now time.Time) string {
	s, ok := newestStamp(row, workspace)
	if !ok || s.Transcript == "" {
		return ""
	}
	tasks, err := liveBackgroundTasks(s.Transcript, "", now)
	if err != nil {
		return ""
	}
	tasks = slices.DeleteFunc(tasks, func(t backgroundTask) bool { return endsOnItsOwn(t.Command) })
	return stoppableTasks(tasks, now)
}

// endsOnItsOwn reports a backgrounded line of runs under `magus job exec --timeout`, which
// check-timeout serves and which stop at their deadline, or of commits whose hooks outlast a
// foreground call. Its completion notice is how the agent hears the result, so refusing the
// stop would only send it to kill its own check or commit.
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
func endStoppedSession(ctx context.Context, store *job.Store, c job.Caller, raw, resumesFrom string, v verdict.Judgment) (bool, error) {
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
func holdsLease(store *job.Store, c job.Caller) bool {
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
	read, err := readBackgroundTranscript(env.AgentTranscriptPath, "", now)
	return err == nil && len(read.tasks) > 0
}

// resumedStop reports a subagent stop that leaves a background task running on a host that
// resumes the subagent when the task completes, whatever background-left is set to. A task
// that ends on its own resumes it on any host version: stopping is how a subagent waits for
// its bounded run, and ending its job there tombstones the binding the next turn needs. A
// subagent's transcript is short, so it is read whole, without judgeStop's checkpoint.
func resumedStop(raw, resumesFrom string, now time.Time) bool {
	env, ok := decodeStop(raw)
	if !ok || env.AgentID == "" || env.AgentTranscriptPath == "" {
		return false
	}
	read, err := readBackgroundTranscript(env.AgentTranscriptPath, "", now)
	if err != nil || len(read.tasks) == 0 {
		return false
	}
	if slices.ContainsFunc(read.tasks, func(t backgroundTask) bool { return endsOnItsOwn(t.Command) }) {
		return true
	}
	resumes, _ := hostResumes(resumesFrom, read.hostVersion)
	return resumes
}

// describeTasks lists tasks one per line: id, start, age and the command's first line.
func describeTasks(tasks []backgroundTask, now time.Time) string {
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

// stoppableTasks lists tasks as describeTasks does, each followed by the call that stops
// it, so one reply clears them all. The call is the stop tool's shape the transcript
// reader recognizes (see stoppedTask); a task with no id has none to name.
func stoppableTasks(tasks []backgroundTask, now time.Time) string {
	lines := make([]string, 0, len(tasks))
	for _, t := range tasks {
		line := describeTasks([]backgroundTask{t}, now)
		if t.ID != "" {
			line += fmt.Sprintf("\n    stop it: TaskStop {\"task_id\": %q}", t.ID)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// backgroundTaskKey names t's marker under kind: its id, or its start and command
// when the transcript never named one, hashed so the file name holds no command text.
func backgroundTaskKey(kind hint.MarkerKind, t backgroundTask) hint.MarkerKind {
	subject := t.ID
	if subject == "" {
		subject = fmt.Sprintf("%s\x00%s", t.Started.UTC().Format(time.RFC3339Nano), t.Command)
	}
	sum := sha256.Sum256([]byte(subject))
	return hint.MarkerKind(fmt.Sprintf("%s-%s", kind, hex.EncodeToString(sum[:6])))
}

// judgeBackgroundSilent is a root session's per-call word on its background tasks that
// have gone silent: a refusal naming each silent past limits.deny, else advice naming each
// silent past limits.advise, once per task on said. A watcher with an expiry is left out,
// since the host ends it. It never stops a task: the stop it names is the agent's to make.
func judgeBackgroundSilent(transcript string, limits backgroundLimits, said hint.Gate, now time.Time) (denial, advice) {
	if transcript == "" {
		return denial{}, advice{}
	}
	tasks, err := liveBackgroundTasks(transcript, said.CacheDir(), now)
	if err != nil {
		return denial{}, advice{}
	}
	silentFor := func(t backgroundTask) time.Duration { return now.Sub(lastHeard(t)) }
	tasks = slices.DeleteFunc(tasks, func(t backgroundTask) bool {
		return !t.Expires.IsZero() || silentFor(t) < limits.advise
	})
	why := fmt.Sprintf("A background task's output file and event notices are the only sign it is working. One that writes nothing for %s is more likely waiting on a stdin nobody feeds, a lock, or a prompt than doing slow work: a `python3 -` reading an unfed stdin sat that way for eight hours. Past %s of silence each call is advised, once per task; past %s each call but a read is refused until the task is stopped. Silence is measured from the task's start, its output file's last write, and its newest event notice, whichever is latest. A watcher with an expiry is not judged: the host ends it. magus never stops a task itself. The figures are background-silent's advise_minutes and deny_minutes in the workspace's magus\\guard.builtins.", limits.advise, limits.advise, limits.deny)
	if stuck := slices.DeleteFunc(slices.Clone(tasks), func(t backgroundTask) bool { return silentFor(t) < limits.deny }); len(stuck) > 0 {
		return denial{
			Say: fmt.Sprintf("magus workspace: %s this session ran in the background %s written nothing for over %s; stop %s before anything else:\n%s\n%s",
				plural.Word(len(stuck), "a shell command", "shell commands"), plural.Word(len(stuck), "has", "have"), limits.deny, plural.Word(len(stuck), "it", "each"), silentTasks(stuck, now), resumeAfterStop(limits.ceiling)),
			Why: why,
		}, advice{}
	}
	tasks = slices.DeleteFunc(tasks, func(t backgroundTask) bool {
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
	tasks, err := liveBackgroundTasks(transcript, said.CacheDir(), now)
	if err != nil {
		return advice{}
	}
	var moved []backgroundTask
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
		Say: fmt.Sprintf("magus workspace: the host moved %s to the background at its timeout, and nothing bounds %s:\n%s\nLet a run that will finish go on. Stop one that will not, and rerun it backgrounded and bounded: `magus job exec --timeout %s -- <command>`; its completion notice wakes you. Bound a command you expect to run long the same way from the start.",
			plural.Word(len(moved), "a foreground shell command", "foreground shell commands"), plural.Word(len(moved), "it", "them"), stoppableTasks(moved, now), bound),
		Why: "A host moves a foreground call that outlives its tool timeout to the background, and from then on it runs unbounded: the host stops it only when asked, and an agent that ends first leaves it running with nobody told. " +
			"PreToolUse judged the call as foreground, so background-unbounded could not refuse it; the host reports the move only in the call's result. " +
			"magus reads that result from the transcript on the session's next call and advises once per task. A magus target run and a `job exec --timeout` run are bounded already and are not named.",
	}
}

// resumeAfterStop says what stopping a background task loses and how to pick its work
// back up, so a stop is never a guess about lost output.
func resumeAfterStop(ceiling time.Duration) string {
	bound := fmt.Sprintf("%dm", int(ceiling.Minutes()))
	return fmt.Sprintf("Stopping ends only the process: its output file stays on disk, and reads still pass, so read it first if you need it. A magus run keeps its output ref and run history (`magus query output <ref>`). To pick the work back up, rerun the command bounded: `timeout %s <command>` or `magus job exec --timeout %s -- <command>`.", bound, bound)
}

// silentTasks lists tasks as stoppableTasks does, each with how long it has been silent
// and the output file a stop leaves behind.
func silentTasks(tasks []backgroundTask, now time.Time) string {
	lines := make([]string, 0, len(tasks))
	for _, t := range tasks {
		line := stoppableTasks([]backgroundTask{t}, now)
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
func lastHeard(t backgroundTask) time.Time {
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

// backgroundTask is one task a host runs in the background for
// an agent: a backgrounded shell call or a watcher's command.
type backgroundTask struct {
	// ID is the host's task id, "" when the transcript never named one.
	ID      string    `json:"id,omitzero"`
	Command string    `json:"command"`
	Started time.Time `json:"started"`
	// Expires is when the host ends the task on its own, zero when it never does.
	Expires time.Time `json:"expires,omitzero"`
	// Output is the file the host writes the task's output to, "" when it named none.
	Output string `json:"output,omitzero"`
	// Heard is the newest event notice the task sent, zero for none.
	Heard time.Time `json:"heard,omitzero"`
	// Moved marks a foreground call the host moved to the background at its timeout.
	// The guard judged it as a foreground call, so nothing bounded it then.
	Moved bool `json:"moved,omitzero"`
}

// The host's words for a shell command it runs in the background: asked for, timed out
// in the foreground, or a watcher started. Read from the call's result, the one record of
// the id. Anchored, so a result that merely prints one of these (a search over
// transcripts) starts nothing.
var backgroundIDPattern = regexp.MustCompile(`^(?:Command running in background with ID: |` + movedWords + `|Monitor started \(task )([A-Za-z0-9_-]+)`)

// movedWords open the result of a foreground call the host moved at its timeout, in
// both wordings hosts have used.
const movedWords = `Command (?:did not complete[^\n]*? |was )moved to the background \(ID: `

var movedOpening = regexp.MustCompile(`^` + movedWords)

// backgroundOutputPattern is the file the same result says the task writes to.
var backgroundOutputPattern = regexp.MustCompile(`Output is being written to: (\S+)\.(?:\s|$)`)

// A task's completion notice. Only one carrying a status reports the task ended: a
// watcher's event notices carry none.
var (
	taskNoticePattern = regexp.MustCompile(`(?s)<task-notification>(.*?)</task-notification>`)
	noticeTaskID      = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
	noticeToolUseID   = regexp.MustCompile(`<tool-use-id>([^<]+)</tool-use-id>`)
	noticeStatus      = regexp.MustCompile(`<status>([^<]+)</status>`)
)

// backgroundMarkers are the bytes a transcript line that starts or ends a task holds; a
// line without one is never decoded, which keeps a root transcript of hundreds of
// megabytes inside a hook's time.
var backgroundMarkers = [][]byte{[]byte(`"command"`), []byte(`background`), []byte(`started (task `), []byte(`task-notification`), []byte(`"task_id"`), []byte(`"shell_id"`)}

var errNotATranscript = errors.New("transcript path is not absolute")

// transcriptRecord is the part of one transcript line the task reader needs.
type transcriptRecord struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	// Version is the host's own version, which the host writes on every line.
	Version string `json:"version"`
	// Content is a queued notice's text, on a queue line.
	Content    any `json:"content"`
	Attachment struct {
		Prompt string `json:"prompt"`
	} `json:"attachment"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type transcriptBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Input     map[string]any  `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	Text      string          `json:"text"`
}

// liveBackgroundTasks reads a JSONL transcript for the shell commands its agent ran in the
// background that are still running at now, in start order.
//
// A task starts with a call carrying a command whose result names the background task it
// became: a run_in_background call, a foreground call that timed out, or a watcher. A
// call with no such result, or an errored one, started nothing. It ends with a completion
// notice carrying a status, with a call whose whole input names it by task_id or shell_id
// (the shape of a host's stop tool; one that also waits or reads, with block or timeout,
// is not a stop), or at the expiry a watcher declared.
//
// With a cacheDir, the fold of every complete line is saved there as a checkpoint, and the
// next call reads only the bytes written since: a root transcript grows to hundreds of
// megabytes, and a hook has 7 seconds. A checkpoint that cannot be saved costs the next
// call a full read, never a wrong answer.
func liveBackgroundTasks(transcript, cacheDir string, now time.Time) ([]backgroundTask, error) {
	read, err := readBackgroundTranscript(transcript, cacheDir, now)
	return read.tasks, err
}

// transcriptTasks is what one read of a transcript found: the tasks still running, and
// the host version its newest decoded line names, "" when none named one.
type transcriptTasks struct {
	tasks       []backgroundTask
	hostVersion string
}

// readBackgroundTranscript is liveBackgroundTasks with the host version the transcript
// records.
func readBackgroundTranscript(transcript, cacheDir string, now time.Time) (transcriptTasks, error) {
	if !filepath.IsAbs(transcript) {
		return transcriptTasks{}, errNotATranscript
	}
	f, err := os.Open(transcript)
	if err != nil {
		return transcriptTasks{}, err
	}
	defer f.Close()
	storePath := taskCheckpointPath(cacheDir, transcript)
	store := file.Log[taskCheckpoint]{Path: storePath, Perm: 0o644, Keep: 1, SkipSync: true}
	r, start, saved := resumeTaskReader(store, transcript, f)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return transcriptTasks{}, err
	}
	reader := bufio.NewReaderSize(f, 1<<20)
	offset := start
	var tail []byte
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// A line with no newline yet may be one the host is still writing, so it is
			// judged now but left out of the checkpoint.
			tail = line
			break
		}
		if err != nil {
			return transcriptTasks{}, err
		}
		offset += int64(len(line))
		r.fold(line)
	}
	if storePath != "" && offset > start {
		r.prune()
		if head, err := transcriptHead(f, offset); err == nil {
			r.save(store, saved, taskCheckpoint{Transcript: transcript, Offset: offset, Head: head})
		}
	}
	r.fold(tail)
	return transcriptTasks{tasks: r.result(now), hostVersion: r.version}, nil
}

// pendingCallWindow is how long a shell call stays in a checkpoint waiting for a result
// that moves it to the background. A host moves a foreground call there at its timeout,
// at most 10 minutes in the hosts measured, so twice that keeps every call that can still move
// while a checkpoint of a long session stays small.
const pendingCallWindow = 20 * time.Minute

// headBytes is how much of a transcript's start a checkpoint fingerprints.
const headBytes = 4096

// taskCheckpoint is a transcript's fold up to Offset. Head fingerprints the transcript's
// first bytes, so a file replaced or truncated under the same path is read from its start.
type taskCheckpoint struct {
	Transcript string                    `json:"transcript"`
	Offset     int64                     `json:"offset"`
	Head       string                    `json:"head"`
	Pending    map[string]backgroundTask `json:"pending,omitzero"`
	Live       []checkpointTask          `json:"live,omitzero"`
	Heard      map[string]time.Time      `json:"heard,omitzero"`
	// HostVersion is the newest host version read, so a resumed read still knows it when
	// no line written since names one.
	HostVersion string `json:"host_version,omitzero"`
}

// checkpointTask is one backgrounded call, keyed by the call id a notice may end it by.
type checkpointTask struct {
	CallID string         `json:"call_id"`
	Task   backgroundTask `json:"task"`
}

// taskCheckpointPath is transcript's checkpoint store under cacheDir, "" with no cacheDir.
// The path is hashed so the file name holds no part of the host's directory layout.
func taskCheckpointPath(cacheDir, transcript string) string {
	if cacheDir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(transcript))
	return filepath.Join(cacheDir, "background-tasks", hex.EncodeToString(sum[:8])+".jsonl")
}

// transcriptHead fingerprints the first headBytes of f, or its first n when shorter.
func transcriptHead(f *os.File, n int64) (string, error) {
	buf := make([]byte, min(n, headBytes))
	if _, err := f.ReadAt(buf, 0); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:]), nil
}

// resumeTaskReader is a reader holding store's newest checkpoint of transcript and the
// offset to read on from, or an empty reader and 0 when no checkpoint matches f. It also
// returns the store's lines as read, which save needs to append or compact.
func resumeTaskReader(store file.Log[taskCheckpoint], transcript string, f *os.File) (*taskReader, int64, savedCheckpoints) {
	r := &taskReader{
		commands: map[string]backgroundTask{},
		live:     map[string]*backgroundTask{},
		endedIDs: map[string]bool{},
		heard:    map[string]time.Time{},
	}
	if store.Path == "" {
		return r, 0, savedCheckpoints{}
	}
	entries, err := store.Load()
	if err != nil {
		// The next save starts the store over and says so.
		return r, 0, savedCheckpoints{loadErr: err}
	}
	saved := savedCheckpoints{entries: entries}
	info, err := f.Stat()
	if err != nil {
		return r, 0, saved
	}
	for _, cp := range slices.Backward(entries) {
		if cp.Transcript != transcript || cp.Offset > info.Size() {
			continue
		}
		if head, err := transcriptHead(f, cp.Offset); err != nil || head != cp.Head {
			return r, 0, saved
		}
		maps.Copy(r.commands, cp.Pending)
		for _, t := range cp.Live {
			r.start(t.CallID, t.Task)
		}
		maps.Copy(r.heard, cp.Heard)
		r.version = cp.HostVersion
		return r, cp.Offset, saved
	}
	return r, 0, saved
}

// save appends r's fold, as of cp, to store, whose lines were saved, and rewrites store
// to that one entry once it is due compaction. A failed write is dropped: the next call
// reads the transcript from the last checkpoint that did land, which is slower, never
// wrong.
func (r *taskReader) save(store file.Log[taskCheckpoint], saved savedCheckpoints, cp taskCheckpoint) {
	cp.Pending = r.commands
	cp.Heard = r.heard
	cp.HostVersion = r.version
	for _, callID := range r.order {
		cp.Live = append(cp.Live, checkpointTask{CallID: callID, Task: *r.live[callID]})
	}
	ctx := context.Background()
	if saved.loadErr != nil {
		slog.With(attr.Component("magus")).WarnContext(ctx, "background task checkpoint store is corrupt; reset it, so this read folded its transcript from the start",
			slog.String("path", store.Path), attr.Error(saved.loadErr))
		_ = os.Remove(store.Path)
	}
	if len(saved.entries) == 0 {
		sweepCheckpoints(filepath.Dir(store.Path))
	}
	if store.Append(ctx, cp) != nil {
		return
	}
	_, _ = store.Compact(ctx)
}

// savedCheckpoints is a store as resumeTaskReader read it.
type savedCheckpoints struct {
	entries []taskCheckpoint
	loadErr error
}

// checkpointRetention is how long a session's checkpoint store outlives its last write,
// as long as a resumed session's advice stays held (see hint's markerRetention).
const checkpointRetention = 7 * 24 * time.Hour

// sweepCheckpoints removes the stores in dir past checkpointRetention. It runs only when a
// session writes its first checkpoint, so an ordinary call never lists the directory.
func sweepCheckpoints(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-checkpointRetention)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// prune drops what no later line can change from r's fold: tasks a notice or a stop
// ended, watchers past their expiry, and calls too old to still move to the background.
// It measures age against the newest timestamp read, never the clock, so a transcript
// read late keeps what was live when it was written.
func (r *taskReader) prune() {
	order := r.order[:0]
	for _, callID := range r.order {
		t, ok := r.live[callID]
		ended := ok && ((t.ID != "" && r.endedIDs[t.ID]) || (!t.Expires.IsZero() && !r.latest.Before(t.Expires)))
		if ended {
			delete(r.live, callID)
		}
		if ok && !ended {
			order = append(order, callID)
		}
	}
	r.order = order
	// A stop or notice follows the result that names its task, so an id ended here is
	// never needed again.
	clear(r.endedIDs)
	ids := map[string]bool{}
	for _, t := range r.live {
		ids[t.ID] = true
	}
	maps.DeleteFunc(r.heard, func(id string, _ time.Time) bool { return !ids[id] })
	if !r.latest.IsZero() {
		maps.DeleteFunc(r.commands, func(_ string, t backgroundTask) bool { return r.latest.Sub(t.Started) > pendingCallWindow })
	}
}

// taskReader folds transcript lines into the tasks still running.
type taskReader struct {
	// commands is every shell call and spawn by its call id,
	// for a result that moves it to the background.
	commands map[string]backgroundTask
	// live is every backgrounded call by its call id, in order.
	live  map[string]*backgroundTask
	order []string
	// endedIDs holds the task ids a notice or a stop ended.
	endedIDs map[string]bool
	// heard is each task id's newest event notice.
	heard map[string]time.Time
	// latest is the newest timestamp read.
	latest time.Time
	// version is the host version the newest decoded line names.
	version string
}

// fold reads line when it holds one of backgroundMarkers; most lines hold none and are
// never decoded.
func (r *taskReader) fold(line []byte) {
	if len(line) > 0 && slices.ContainsFunc(backgroundMarkers, func(m []byte) bool { return bytes.Contains(line, m) }) {
		r.read(line)
	}
}

func (r *taskReader) read(line []byte) {
	var rec transcriptRecord
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if at.After(r.latest) {
		r.latest = at
	}
	r.version = cmp.Or(rec.Version, r.version)
	r.notices(rec.Attachment.Prompt, at)
	if s, ok := rec.Content.(string); ok {
		r.notices(s, at)
	}
	var text string
	if json.Unmarshal(rec.Message.Content, &text) == nil {
		if rec.Type != "assistant" {
			r.notices(text, at)
		}
		return
	}
	var blocks []transcriptBlock
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			r.call(b, at)
		case "tool_result":
			r.callResult(b)
		case "text":
			// An agent quoting a notice in its own reply ended nothing.
			if rec.Type != "assistant" {
				r.notices(b.Text, at)
			}
		}
	}
}

func (r *taskReader) call(b transcriptBlock, at time.Time) {
	if id, ok := stoppedTask(b.Input); ok {
		r.endedIDs[id] = true
		return
	}
	command, ok := b.Input["command"].(string)
	if !ok || command == "" {
		return
	}
	task := backgroundTask{Command: command, Started: at}
	// A watcher names how long it runs; one marked persistent runs until stopped.
	if ms, ok := b.Input["timeout_ms"].(float64); ok && ms > 0 && !truthy(b.Input["persistent"]) {
		task.Expires = at.Add(time.Duration(ms) * time.Millisecond)
	}
	r.commands[b.ID] = task
}

// truthy reads a boolean a host may send as a JSON boolean or as a string.
func truthy(v any) bool {
	return v == true || v == "true"
}

// stoppedTask is the task a stop call names: an input holding task_id or shell_id and
// nothing else.
func stoppedTask(input map[string]any) (string, bool) {
	var id string
	for key, value := range input {
		s, ok := value.(string)
		if !ok || (key != "task_id" && key != "shell_id") {
			return "", false
		}
		id = cmp.Or(id, s)
	}
	return id, id != ""
}

func (r *taskReader) start(callID string, task backgroundTask) {
	if _, ok := r.live[callID]; ok {
		return
	}
	r.live[callID] = &task
	r.order = append(r.order, callID)
}

// callResult reads a call's result for the id the host gave its background task.
// An errored result starts nothing, whatever id it quotes.
func (r *taskReader) callResult(b transcriptBlock) {
	if b.IsError {
		return
	}
	task, known := r.commands[b.ToolUseID]
	if t, ok := r.live[b.ToolUseID]; ok {
		task, known = *t, true
	}
	if !known {
		return
	}
	text := blockText(b.Content)
	m := backgroundIDPattern.FindStringSubmatch(text)
	if m == nil {
		return
	}
	r.start(b.ToolUseID, task)
	r.live[b.ToolUseID].ID = m[1]
	r.live[b.ToolUseID].Moved = movedOpening.MatchString(text)
	if out := backgroundOutputPattern.FindStringSubmatch(text); out != nil {
		r.live[b.ToolUseID].Output = out[1]
	}
}

// blockText is a result's text, whether the host wrote it as a string or as text blocks.
func blockText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []transcriptBlock
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (r *taskReader) notices(text string, at time.Time) {
	if !strings.Contains(text, "<task-notification>") {
		return
	}
	for _, m := range taskNoticePattern.FindAllStringSubmatch(text, -1) {
		if noticeStatus.FindStringSubmatch(m[1]) == nil {
			// A watcher's event: the task is alive and was heard from.
			if id := noticeTaskID.FindStringSubmatch(m[1]); id != nil {
				if key := strings.TrimSpace(id[1]); at.After(r.heard[key]) {
					r.heard[key] = at
				}
			}
			continue
		}
		if id := noticeTaskID.FindStringSubmatch(m[1]); id != nil {
			r.endedIDs[strings.TrimSpace(id[1])] = true
		}
		if use := noticeToolUseID.FindStringSubmatch(m[1]); use != nil {
			delete(r.live, strings.TrimSpace(use[1]))
		}
	}
}

func (r *taskReader) result(now time.Time) []backgroundTask {
	var out []backgroundTask
	for _, callID := range r.order {
		t, ok := r.live[callID]
		if !ok || (t.ID != "" && r.endedIDs[t.ID]) || (!t.Expires.IsZero() && !now.Before(t.Expires)) {
			continue
		}
		task := *t
		task.Heard = r.heard[t.ID]
		out = append(out, task)
	}
	return out
}

// denyUnboundedBackground refuses a shell command the host runs in the background when
// nothing in the line ends it: a backgrounded command outlives the agent that started it,
// and the host stops it only when asked. `magus job exec --timeout D -- cmd` bounds it, and
// so does a `timeout N` in front; a magus target run is bounded by its target's timeout. A
// line that does not parse is left to the host, which will not run it. The refusal names
// the bound, ceiling; it never rewrites the command.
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
