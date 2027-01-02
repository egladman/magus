package guard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/types"
)

// The rule catalog: what this workspace enforces, as data a reader can list.
//
// Until this existed there was no way to ask the question. A rule announced itself only
// by firing, so the only route to the set was to trip each one, and a verdict naming
// `stage-all` gave a reader a string with nowhere to take it. That is the gap
// docs/design/judgment/automation-you-can-interrogate.md calls out: a verdict magus
// cannot account for is a defect in the same class as a wrong answer.
//
// It is a registry of rows rather than a method on each rule because the rules are not
// objects: they are functions returning prose, spread over four files and matched in a
// switch. A row beside the constants is the one shape where a missing entry is visible,
// and TestEveryRuleIsCatalogued is what makes it visible. Each row is its own top-level
// declaration that ruleDocRegistry names, so a row the registry leaves out is an unused
// variable the linter reports.
//
// Catches is deliberately short and deliberately not the verdict text. The verdict tells
// one caller what to run instead; this tells a reader what the rule is FOR, so a list of
// thirty-eight reads as a set of conventions rather than a wall of remediation.

// ruleDocEntry is one registered row and the tier it was filed under. A row that is not
// advisory is a rule named by a denyRuleName constant, whatever it does by default: the
// decision a row shows is builtin.Defaults', never a literal kept here.
type ruleDocEntry struct {
	doc types.RuleDoc
	// advisory rows EXPLAIN unless set to deny, which a notice never is.
	// Several are agent-shaped by construction (a lease, a focus boundary, host wiring):
	// they are catalogued anyway, because a reader asking what this workspace enforces is
	// owed the whole set rather than the half that happens to apply to them today.
	advisory bool
	// enrolled advisories skip the repeat suppression. A gate holds them to
	// one firing, or they speak in full every time.
	enrolled bool
	// audience is who the rule binds; a row left undeclared fails the catalog tests.
	audience ruleAudience
}

// ruleAudience is who a rule binds: an agent alone, or anyone who types the command.
type ruleAudience int

const (
	// The zero value is no audience, so a row that omits the field declares none.
	_ ruleAudience = iota
	// audienceAgent binds an agent's session, lease, role, spawns or cost, or reserves an
	// act for the person. A person's terminal is the way out of an agent's lockout, so it
	// never refuses a command a reply hands the person.
	audienceAgent
	// audiencePerson binds the command itself, whoever runs it.
	audiencePerson
)

var ruleDocRegistry = []ruleDocEntry{
	{doc: ruleDocBackgroundLeft, audience: audienceAgent},
	{doc: ruleDocStopUnfiled, audience: audienceAgent},
	{doc: ruleDocBackgroundSilent, audience: audienceAgent},
	{doc: ruleDocBackgroundUnbounded, audience: audienceAgent},
	{doc: ruleDocBacktickSubstitution, audience: audiencePerson},
	{doc: ruleDocBusyWait, audience: audiencePerson},
	{doc: ruleDocCacheClear, audience: audiencePerson},
	{doc: ruleDocCacheDirWrite, audience: audiencePerson},
	{doc: ruleDocChainedRun, audience: audiencePerson},
	{doc: ruleDocClaimedDeclaration, audience: audienceAgent},
	{doc: ruleDocExitStatusEcho, audience: audiencePerson},
	{doc: ruleDocFilterWithoutInput, audience: audiencePerson},
	{doc: ruleDocGrepReader, audience: audiencePerson},
	{doc: ruleDocInterpreterRewrite, audience: audiencePerson},
	{doc: ruleDocJobRecordRead, audience: audienceAgent},
	{doc: ruleDocInterpreterScript, audience: audiencePerson},
	{doc: ruleDocConflictRewrite, audience: audiencePerson},
	{doc: ruleDocConflictCommit, audience: audiencePerson},
	{doc: ruleDocSpawnBeforeSkill, audience: audienceAgent},
	{doc: ruleDocBuzzBeforeSkill, audience: audienceAgent},
	{doc: ruleDocAmbiguousCiWord, audience: audienceAgent},
	{doc: ruleDocArchitectureBeforeSkill, audience: audienceAgent},
	{doc: ruleDocPushUnverified, audience: audiencePerson},
	{doc: ruleDocNeedsApproval, audience: audienceAgent},
	{doc: ruleDocGrantIsAPersons, audience: audienceAgent},
	{doc: ruleDocConsentIsAPersons, audience: audienceAgent},
	{doc: ruleDocWorkspaceUnlisted, audience: audienceAgent},
	{doc: ruleDocWorkspaceVersionMismatch, audience: audienceAgent},
	{doc: ruleDocPullRequestCheckout, audience: audienceAgent},
	{doc: ruleDocChangeUnplaced, audience: audienceAgent},
	{doc: ruleDocInlineAlias, audience: audiencePerson},
	{doc: ruleDocMagusTimeout, audience: audiencePerson},
	{doc: ruleDocUnknownMagusArgv, audience: audiencePerson},
	{doc: ruleDocMergeSideCheckout, audience: audiencePerson},
	{doc: ruleDocNotesAuthor, audience: audienceAgent},
	{doc: ruleDocDeviationAuthor, audience: audienceAgent},
	{doc: ruleDocCredentialVerb, audience: audienceAgent},
	{doc: ruleDocTokenState, audience: audienceAgent},
	{doc: ruleDocOutputPipe, audience: audiencePerson},
	{doc: ruleDocOutputRedirect, audience: audiencePerson},
	{doc: ruleDocProcessLookup, audience: audiencePerson},
	{doc: ruleDocProcessPoll, audience: audiencePerson},
	{doc: ruleDocProcessSignal, audience: audiencePerson},
	{doc: ruleDocPolicyUnloaded, audience: audienceAgent},
	{doc: ruleDocRawTool, audience: audiencePerson},
	{doc: ruleDocAgentSignOff, audience: audienceAgent},
	{doc: ruleDocHookImpersonation, audience: audienceAgent},
	{doc: ruleDocAgentSetAside, audience: audienceAgent},
	{doc: ruleDocPersonAdvisory, audience: audienceAgent},
	{doc: ruleDocSedInPlace, audience: audiencePerson},
	{doc: ruleDocSharedStash, audience: audiencePerson},
	{doc: ruleDocSiblingCheckout, audience: audiencePerson},
	{doc: ruleDocStaleBinary, audience: audienceAgent},
	{doc: ruleDocStageAll, audience: audiencePerson},
	{doc: ruleDocSymbolSearch, audience: audiencePerson},
	{doc: ruleDocSearchTranslation, audience: audiencePerson},
	{doc: ruleDocThrowawayCopy, audience: audiencePerson},
	{doc: ruleDocVcsOffSwitch, audience: audienceAgent},
	{doc: ruleDocUnknownEnv, audience: audiencePerson},
	{doc: ruleDocUnreadCommand, audience: audiencePerson},
	{doc: ruleDocSpawnCommand, audience: audienceAgent},
	{doc: ruleDocReplyBlocks, audience: audienceAgent},
	{doc: ruleDocFocusRead, audience: audienceAgent},
	{doc: ruleDocHookWiringWrite, audience: audienceAgent},
	{doc: ruleDocLeaseCheckout, audience: audienceAgent},
	{doc: ruleDocLeaseGate, audience: audienceAgent},
	{doc: ruleDocLeaseHarness, audience: audienceAgent},
	{doc: ruleDocLeasePaused, audience: audienceAgent},
	{doc: ruleDocLeaseRebind, audience: audienceAgent},
	{doc: ruleDocLeaseRowUnknown, audience: audienceAgent},
	{doc: ruleDocEditUngraded, audience: audienceAgent},
	{doc: ruleDocAgentAuthoring, audience: audienceAgent},
	{doc: ruleDocLeaseUndeclared, audience: audienceAgent},
	{doc: ruleDocLeaseAuthority, audience: audienceAgent},
	{doc: ruleDocLeaseVcs, audience: audienceAgent},
	{doc: ruleDocLeaseWrite, audience: audienceAgent},
	{doc: ruleDocLeaseClaim, audience: audienceAgent},
	{doc: ruleDocWholeTree, audience: audiencePerson},
	{doc: ruleDocWorkerCheckOnly, audience: audienceAgent},
	{doc: ruleDocWorkerBackgroundRun, audience: audienceAgent},
	{doc: ruleDocWorktreeRemove, audience: audiencePerson},
	{doc: ruleDocReadNavigation, audience: audienceAgent},
	{doc: ruleDocSleepPoll, audience: audiencePerson},
	{doc: ruleDocReadPaging, audience: audienceAgent},
	{doc: ruleDocHeredocWrite, audience: audiencePerson},
	{doc: ruleDocCopyWrite, audience: audiencePerson},
	{doc: ruleDocBuzzSpawn, audience: audiencePerson},
	{doc: ruleDocHooksOff, audience: audiencePerson},
	{doc: ruleDocSpawnPlainCommands, audience: audienceAgent},
	{doc: ruleDocUnjudgedStep, audience: audienceAgent},
	{doc: ruleDocStepInput, audience: audienceAgent},
	{doc: ruleDocMonitorDuplicate, audience: audienceAgent},
	{doc: ruleDocMonitorPile, audience: audienceAgent},
	{doc: ruleDocSpawnWaiter, audience: audienceAgent},
	{doc: ruleDocSpawnDuplicate, audience: audienceAgent},
	{doc: ruleDocSpawnUnvalidated, audience: audienceAgent},
	{doc: ruleDocSpawnUnisolatedRow, audience: audienceAgent},
	{doc: ruleDocSpawnWarmWorker, audience: audienceAgent},
	{doc: ruleDocReleaseRequested, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocCaptureFilter, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocCheckpointState, audience: audiencePerson, advisory: true},
	{doc: ruleDocCheckTimeout, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocDependencyInstall, audience: audiencePerson, advisory: true},
	{doc: ruleDocDependencyUpdate, audience: audiencePerson, advisory: true},
	{doc: ruleDocEchoOnSuccess, audience: audiencePerson, advisory: true},
	{doc: ruleDocLeaseState, audience: audienceAgent, advisory: true},
	{doc: ruleDocTimedMagus, audience: audiencePerson, advisory: true},
	{doc: ruleDocReadSymbol, audience: audienceAgent, advisory: true},
	{doc: ruleDocSpawnUnplaced, audience: audienceAgent, advisory: true},
	{doc: ruleDocFocus, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocVerifyRepeat, audience: audiencePerson},
	{doc: ruleDocGeneratedWrite, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocGraphPipe, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocGraphStale, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocHookWiring, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocInstalledSkill, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocLeaseInvalid, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocLeaseTerminal, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocLeasedPath, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocInstructionWrite, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocNewFile, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocNewSourceDir, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocPrecedentSearch, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocSpawnNestedWaiter, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocPushGate, audience: audiencePerson, advisory: true},
	{doc: ruleDocRegenSource, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocRevertClassify, audience: audiencePerson, advisory: true},
	{doc: ruleDocScopeDrift, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocSkillSource, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocSourceRead, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocSplitRun, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocSharedCheckout, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocStageClassify, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocUnleasedWrite, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocWorkspaceCommandFailed, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocSessionRuleAbsent, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocWorkspaceWriteFailed, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocWorkspaceSpawnFailed, audience: audiencePerson, advisory: true, enrolled: true},
	{doc: ruleDocGuardUnfinished, audience: audiencePerson, advisory: true},
	{doc: ruleDocOrchestratorGroundwork, audience: audienceAgent},
	{doc: ruleDocRootContextBudget, audience: audienceAgent, advisory: true},
	{doc: ruleDocRootHeavyCommand, audience: audienceAgent, advisory: true},
	{doc: ruleDocRootResultCap, audience: audienceAgent, advisory: true},
	{doc: ruleDocRootRepeat, audience: audienceAgent, advisory: true},
	{doc: ruleDocSpawnNamesModel, audience: audienceAgent},
	{doc: ruleDocSpawnAboveModelTier, audience: audienceAgent, advisory: true},
	{doc: ruleDocSpawnAboveParentTier, audience: audienceAgent},
	{doc: ruleDocModelTierScope, audience: audienceAgent},
	{doc: ruleDocModelTierContextCap, audience: audienceAgent, advisory: true, enrolled: true},
	{doc: ruleDocCompatMarker, audience: audienceAgent, advisory: true},
	{doc: ruleDocStall, audience: audienceAgent, advisory: true},
}

var ruleDocStopUnfiled = types.RuleDoc{
	Name:    string(denyRuleStopUnfiled),
	Catches: "a lease holder stopping before it filed its job's result",
	Why: "A parent reads what its child did through `magus job reap`, which waits on the row's filed JobResult; a child that stops without one leaves nothing to wait on, and a rule nobody is required to follow is one nobody follows (ADR 0043). " +
		"At any stop by a caller holding a lease whose live row has no result, the stop is refused once, naming `magus job exit <job> --stdin` and `magus job exit --schema`. The lease decides, not how the caller was started: a session another session started is a worker while it holds a row. A read-only row files one too, with an empty changed_paths, so a scout is held to the same rule. " +
		"A stop that waits on its own `magus job exec --timeout` run passes with advice naming the run and its deadline, since its completion notice resumes the holder. " +
		"The second stop passes with a note, since the host marks it as one a stop rule already held: nothing re-prompts the child, and `magus job reap` shows the row never passed. " +
		"Where the host's stop hook can block, the refusal blocks the stop, so the child files the record itself. A host that reports no child stop never reaches it. Set to advise, the stop stands and the note says what was not filed.",
}

var ruleDocBackgroundLeft = types.RuleDoc{
	Name:    string(denyRuleBackgroundLeft),
	Catches: "an agent finishing while shell commands it ran in the background are still running",
	Why: "A host does not stop a finished subagent's background tasks, and once the subagent has reported nobody is told when one ends or that it is still running: a transcript search left behind by a scout ran for four hours. " +
		"At a subagent's stop magus reads the subagent's own transcript for the shell commands it ran in the background (run_in_background, a foreground call the host moved to the background, a watcher's command) that no completion notice, stop call or watcher expiry has ended, and refuses the stop naming each by id, start time, age and command. A run under `magus job exec --timeout`, which check-timeout sends a worker to background and which stops at its deadline, and a commit the host moved to the background while its hooks run, end on their own: their completion notice is how the agent hears the result, so neither holds a stop. A subagent whose only live tasks are these keeps its job and its binding at its stop on any host version, since the notice starts its next turn: stopping is how it waits. Every refusal ends naming that wait. " +
		"A host that resumes a stopped subagent when its background task completes declares the first version that does, and magus reads the version from the transcript, since the hook input carries none. At or past it the stop stands with advice naming each task, and the subagent keeps its job instead of ending it no_return. Below it, with no version recorded, or with none declared, the stop is refused and the refusal says why. " +
		"At a root session's stop it advises instead, and only of tasks older than 30 minutes: a root wakes on a task's completion notice, so a young task is one it is waiting on, and the person is there to decide. " +
		"Reads the host's transcript by shape, so a host whose transcript records no background task in that shape is never refused. Set to advise, a subagent's stop is advised too.",
}

var ruleDocBackgroundSilent = types.RuleDoc{
	Name:    string(denyRuleBackgroundSilent),
	Catches: "a background task of the session that has written nothing for advise_minutes (30 unset)",
	Why: "A background task's output file and event notices are the only sign it is working, and one that writes nothing for half an hour is more likely waiting on a stdin nobody feeds, a lock or a prompt than doing slow work: a `python3 -` reading an unfed stdin sat for eight hours that way. " +
		"On each shell call of a root session magus reads the session's transcript for the background tasks still running, as background-left does, and measures each one's silence from the latest of its start, its output file's last write and its newest event notice. " +
		"It reads only the bytes written since its last call, resuming from a checkpoint in the workspace cache, so a transcript of hundreds of megabytes costs a hook call no more than a small one. " +
		"Past 30 minutes of silence the call is advised, once per task per session; past 60 minutes every shell call that is not a read is refused, naming each task's id, age, silence, command, output file and the TaskStop call that ends it. " +
		"magus never stops a task itself. The text says what a stop loses: only the process; the output file stays on disk, reads still pass, and a magus run keeps its output ref and history. It names how to pick the work back up, bounded at background-unbounded's ceiling. " +
		"advise_minutes and deny_minutes set the two thresholds (30 and 60 unset); deny_minutes must be more than advise_minutes. " +
		"A watcher with an expiry is not judged, since the host ends it. A subagent's tasks are background-left's at its stop. The host's hook input carries no list of background tasks, so the transcript is the record read.",
}

var ruleDocBackgroundUnbounded = types.RuleDoc{
	Name:    string(denyRuleBackgroundUnbounded),
	Catches: "a shell command run in the background with nothing to end it",
	Why: "A backgrounded command outlives the agent that started it, and the host stops it only when asked. " +
		"It fires when the wiring reports that the host runs the call in the background and some command in the line is not bounded: `timeout N` or `gtimeout N` in front of it (stock macOS ships neither; Homebrew's coreutils installs `gtimeout`), a magus target run (bounded by its target's timeout), or a builtin that returns at once. A pipeline is bounded by its first command; a while or until loop never is. " +
		"The refusal names a ceiling, `timeout 30m` unless ceiling_minutes sets another, the span after which background-silent starts speaking of a quiet task. " +
		"timeout signals its own process group, so a child that starts its own session escapes it; `--kill-after` ends a command that ignores TERM. A watcher's command is bounded by its own expiry and is not judged here. " +
		"A foreground call the host moves to the background at its tool timeout was judged as foreground, and the host reports the move only in the call's result. On a root session's next call magus reads that result from the transcript, as background-silent does, and advises once per task when nothing bounds the moved command, naming its id and the bound form. It never refuses that call: the moved run may be work that will finish.",
}

var ruleDocBacktickSubstitution = types.RuleDoc{
	Name:    string(denyRuleBacktickSubstitution),
	Catches: "a backtick command substitution, which inside double quotes runs a command",
	Why: "Inside double quotes a backtick starts a command substitution, so a pattern or a message carrying a literal backtick runs code: the backtick pairs with the next one anywhere on the line, and everything between them becomes one command. " +
		"A `grep` whose pattern and a later stage's pattern each hold a triple backtick pair them into ONE substitution that swallows the file operand and the rest of the pipeline. What is left is a `grep` with no file, reading a stdin that never closes. " +
		"A literal backtick belongs in single quotes, where it is text. A substitution is written `$(...)`, which nests and cannot pair with a stray backtick. " +
		"A line that does not parse fires too when it parses once its backticks are removed, because the backtick is the cause. " +
		"Backticks inside single quotes and inside a quoted heredoc (`<<'EOF'`) are text and never fire.",
}

var ruleDocBusyWait = types.RuleDoc{
	Name:    string(denyRuleBusyWait),
	Catches: "a while or until loop that sleeps, or a for loop that sleeps until it breaks out",
	Why: "A backgrounded command is tracked and announces its own completion, so starting it and doing something else is strictly better than watching it. " +
		"Whatever the loop tests (a process, a file test on a task's output file, a grep of it) and whatever else each pass runs, a loop that sleeps is waiting. " +
		"The one wait for work the caller started is that work's completion notice: a run backgrounded as `magus job exec --timeout <d> -- <command>` is announced when it ends, and a subagent may stop while it runs, since the notice resumes it with its job still bound (background-left). " +
		"A loop waiting on one target run is served that run under `magus job exec --timeout`, bounded by the target's last run here plus half, or by background-unbounded's ceiling when nothing measures it. " +
		"A loop probing a process the caller did not start (`kill -0`, the process table, `magus server status` or a job row) gets no such announcement, so its deny names the record magus keeps of that work instead: `magus describe job <job>` for a job, one `magus server status` for the project lock. " +
		"The loop also has no bound of its own: past the tool timeout it is BACKGROUNDED rather than killed, and goes on polling a condition that may never arrive, because a run that failed early never prints the line being grepped for. " +
		"Several have had to be killed by hand. A host's watcher running the same loop is judged the same way, since it is the same poll that also wakes the agent on every line and at expiry. " +
		"A shell script is judged by its content, so `bash wait.sh` and a write of wait.sh get the verdict the loop would get typed inline; so do the output-pipe, output-redirect and unknown-env rules. " +
		"A sleep is `sleep`, and also `caffeinate -t`, `read -t`, `timeout N sleep` and a perl, python, ruby or node one-liner that sleeps.",
}

var ruleDocCacheClear = types.RuleDoc{
	Name:    string(denyRuleCacheClear),
	Catches: "clearing a build cache by hand, which a trim to its declared budget does and keeps what is in use",
	Why:     "A raw clear throws away what the next build wants, and it frees nothing a trim would not. The trim keeps files inside a fence, and it says what it did, so a person learns why the disk filled.",
}

var ruleDocCacheDirWrite = types.RuleDoc{
	Name:    string(denyRuleCacheDirWrite),
	Catches: "a write into this checkout's magus cache dir, which magus alone owns",
}

var ruleDocChainedRun = types.RuleDoc{
	Name:    string(denyRuleChainedRun),
	Catches: "magus runs sequenced with `&&` or `;`, which a pipe of the same stages runs ordered and fail-fast",
	Why: "A pipe of magus runs keeps what the chain was for: stages whose projects overlap run in order, a failed stage stops the ones after it, and the last stage exits with the first failure (MGS3030), so no `set -o pipefail` is needed. " +
		"It differs from `&&` in one way, which the deny states: a stage on disjoint projects runs alongside the others and finishes even after an upstream stage fails. The pipeline still exits red. " +
		"The same target chained over several project sets is served the pipe too, which keeps the order the chain chose; the deny names the one call for when order does not matter. " +
		"It advises instead, and says why, wherever the pipe would do something else. That covers `||`, a redirect or any other command on the line, and a later `affected` stage, which reads its projects from the diff before the upstream's writes land: `affected generate:rw` stays its own call ahead of `affected ci`. " +
		"It also covers a later `run` naming no projects, which would inherit the upstream's; a stage that reads stdin, takes no locks, or writes -o output upstream; stages on different binaries or roots; " +
		"a stage after `go-build` or `build` in magus's own checkout, since every stage starts at once and would run the ./magus being replaced; and Windows, where no pipe proves its upstream.",
}

var ruleDocClaimedDeclaration = types.RuleDoc{
	Name:    string(denyRuleClaimedDeclaration),
	Catches: "a leased edit landing in a declaration another live job claims (`run.go#executeStages`)",
	Why: "A write path may claim one declaration of a file, so two jobs can start on one file and integrate in order. " +
		"The claim holds only if an edit into the other job's declaration is caught before it lands, because afterwards both diffs touch it and neither applies over the other. " +
		"The edit is applied to the file in memory, or a whole-file write's content is compared with the file it replaces, and the changed lines are placed by the same diff-driver matching the job footprint uses, so the declaration this names is the one `magus job reap` would report. " +
		"It fires only for a job-bound writer whose own claims in the file do not name the declaration, and only when another live job claims a declaration of that file; a write that lands in the writer's claims, in no one's, or above the first declaration passes. " +
		"An edit that does not apply to the file on disk, and a file whose lines cannot be placed, stay graded by path alone.",
}

var ruleDocExitStatusEcho = types.RuleDoc{
	Name:    string(denyRuleExitStatusEcho),
	Catches: "a line ending by printing an exit status, which the harness already reports",
	Why: "The harness reports a nonzero exit on its own and success needs no confirmation, so `cmd; echo \"rc=$?\"` adds lines and no information. " +
		"It also misreports: the echo exits 0, so the line as a whole passes whatever `cmd` did. " +
		"Every spelling of that ending fires: `echo`/`printf` of `$?` with literal text, to the console or stderr; the same through a capture (`rc=$?; echo $rc`); `cmd || echo \"failed $?\"`, where the echo runs exactly when cmd failed; and `${PIPESTATUS[...]}`, whose answer is `set -o pipefail` or no pipe. " +
		"`exit $?`, `[ $? -ne 0 ]`, an echo mid-script, one after `&&`, and one redirected to a file keep the status for later logic and are untouched. " +
		"Chain with `&&`, or make separate calls, when a failure must not be masked.",
}

var ruleDocFilterWithoutInput = types.RuleDoc{
	Name:    string(denyRuleFilterWithoutInput),
	Catches: "a filter or interpreter with no file, script, pipe or redirect, which reads a stdin nothing feeds",
	Why: "A filter given no input reads stdin, and under an agent harness stdin is the harness's own: where the harness holds it open, nothing writes to it and nothing closes it, so the call waits past the tool timeout and goes on waiting in the background. " +
		"Name the input: a file operand, a pipe into the command, or a `<`, `<<` or `<<<` redirect on it or on a loop or block around it. " +
		"It reads each tool's own flag grammar, so `grep -e pat file`, `jq --arg k v . f` and `head -n 5 file` are fed, and `tr`, `tee` and `xargs` fire whenever nothing feeds them, because their operands are never input. " +
		"python, node, perl, ruby and the shells fire given `-` or no script and no inline program, and a shell given `-s`: a `python3 -` whose heredoc sat on a later `cat` waited eight hours. `read` fires without `-t` or `-u`. " +
		"A recursive grep with no path passes: GNU grep, macOS's BSD grep and the ugrep a host may put behind `grep` all search the working directory then. " +
		"What the guard cannot classify passes, because it refuses only what it can prove: an unknown flag, an unquoted expansion that may split into several words, `jq -n`, an awk program with a BEGIN block, a command inside a function body. " +
		"ripgrep with no path passes for the same reason: it searches the working directory unless stdin is a pipe or a file, which a hook cannot see.",
}

var ruleDocGrepReader = types.RuleDoc{
	Name:    string(denyRuleGrepReader),
	Catches: "a definition lookup with a context flag (`grep -A40 'func X'`), which uses grep to read the body",
	Why: "A context count guesses at a declaration's length: too short cuts the body off and costs another call, too long spends lines on whatever follows. " +
		"`magus refs X --source` prints the declaration whole, numbered and checked against the index. Where the index cannot vouch for the name, the deny serves `sed -n <first>,<last>p <file>` instead, the declaration's own lines from a parse of the file the search reads (a named file or glob, or under a directory the files the index last saw name it). " +
		"The single-file allowance symbol-search gives `grep -n 'func X' f.go` does not apply: with -A, -B or -C the search is the read. " +
		"A deny resting on the index advises instead while the graph describes another tree, as graph-stale; one parsed from a named file does not. " +
		"It fires only when every alternative is a definition lookup (`func X`, `func (r *T) X`, `type X`, `type X struct`) and a declaration of each name is found; a search for uses, a case-insensitive one, or one with any text alternative is left to the search rules. A pipe after it is named as not reproduced.",
}

var ruleDocJobRecordRead = types.RuleDoc{
	Name:    string(denyRuleJobRecordRead),
	Catches: "a text tool or the host's read tool over a job record",
	Why: "cat, jq, head, tail, grep, sed, awk, less and the like print a record as escaped JSON, the instructions on one line and every write path in full. " +
		"The refusal names `magus describe job --stdin < <path>`, which prints the record the way a live job reads and lists what a fork would refuse it for, without forking it. " +
		"A record is known by its content: a .json or .jsonl file whose first value carries an id and an api_version in the safetyscissors.job group. Only the first 64 KiB are read. " +
		"A job store's first line is its header, which carries no id, so reading a store is not refused; nor is a job result, whose group is another.",
}

var ruleDocInterpreterRewrite = types.RuleDoc{
	Name:    string(denyRuleInterpreterRewrite),
	Catches: "an inline interpreter rewriting a file this tree already carries",
	Why: "A `python -c` or `node -e` that reads a tracked file, substitutes, and writes it back is an edit nobody reviewed: it lands before a diff exists, and the script that produced it is gone the moment the line ends. " +
		"The editor tool reads the file first and reports what it changed, which is the same edit with a record of itself. " +
		"It fires on the WRITE, not the interpreter: a one-liner that computes something, prints it, or creates a file the tree does not carry is untouched, and so is anything under a scratch path. " +
		"Only a write's destination counts: the path an `open(..., 'w')`, a pathlib or `writeFile` writer, an in-place flag or an awk redirect names, a variable read through its assignment. A tracked path the program carries as data, in a list it prints to stdout or a report it writes to scratch, is not one. A destination spelled from no literal at all, such as argv, is read as the interpreter's operands.",
}

var ruleDocInterpreterScript = types.RuleDoc{
	Name:    string(denyRuleInterpreterScript),
	Catches: "an ad-hoc script in python, node, perl or ruby, where Buzz is the workspace's scripting language",
	Why: "Buzz is the one scripting language here: `magus buzz -e '<buzz>'` runs a program with fs, json and proc built in, the magus-buzz-lang skill carries its syntax, and the guard reads what the program does. " +
		"A python or perl one-liner arrives as one string the guard cannot follow, and its commonest shape, a substitute-and-write, cannot tell your identifier from a dependency's of the same name. " +
		"It denies python, python3 and python3.x given -c, a `-` operand, no program at all (a heredoc or piped stdin), or a .py file, and a .py file run directly; node given -e, -p, --eval, --print, `-` or no program; perl with any flag cluster carrying e, E or i, or reading its program from stdin; ruby given -e or -i, or reading stdin. " +
		"Untouched: --version, -V and --help, `python -m`, `node file.js`, `perl file.pl`, bash and sh, `magus run` and `magus buzz`. " +
		"A script file is judged by its program too: a node, perl or ruby file that substitutes and writes back a path in the workspace, and a write that leaves one, get this verdict; a program whose every named path lies outside the workspace is untouched. " +
		"A Buzz program is held to the line it would be typed as: every proc\\exec and proc\\shell a `magus buzz -e` body, stdin heredoc or `magus buzz <script>` file starts, spelled from literals, is judged as that command, so `proc\\exec(\"go\", args: [\"test\", \"./...\"])` meets raw-tool the way `go test ./...` does. " +
		"That is the guard reading a hooked agent call, not a limit on Buzz: the proc module runs anything, and a command a script starts outside the harness is never judged. " +
		"A leased worker's inline program, or its script outside the workspace, whose proc\\exec or proc\\shell is spelled from a computed argv is refused, since no rule could read the command; a script in the repository is reviewed in its diff and passes. " +
		"A file write is judged at the hook when its destination is spelled from literals, and at the write in every case, a computed destination included: fs\\writeFile, writeFileAtomic, writeLines, appendFile and the copy methods grade a rewrite of an existing workspace file the way splice grades its edits: a declared output is refused, and the lease, claim and policy verdicts are the Edit tool's.",
}

var ruleDocConflictCommit = types.RuleDoc{
	Name:    string(denyRuleConflictCommit),
	Catches: "a `git commit` recording a merge conflict marker on a line it adds",
	Why: "Staging a file marks it resolved, so git commits one still holding hunks, and after that every checkout carries them. " +
		"It reads what the commit would record through `git diff --check`: the index, or the working tree for `-a`, named paths and an `add` earlier on the line. " +
		"Only added lines count, so a marker already committed charges nobody, and a fixture that must hold one sets git's `conflict-marker-size` attribute.",
}

var ruleDocConflictRewrite = types.RuleDoc{
	Name:    string(denyRuleConflictRewrite),
	Catches: "an inline interpreter rewriting a file that holds merge conflict markers",
	Why: "A script that opens a file for writing truncates it there, so one that raises before it writes leaves the file empty, and mid-merge the working copy is the only copy of the half-resolved file. " +
		"It denies by default because the policy that would raise interpreter-rewrite to deny is often what fails to load mid-merge, its own files conflicted too. " +
		"It fires on two shapes: a write whose destination, read the way interpreter-rewrite reads one, is a file in the workspace holding conflict markers; and a write whose destination cannot be read at all, from a program that names such a file or carries a conflict marker itself, which is resolving hunks by script. " +
		"A destination under a scratch path, a new file, and a program that only reads are untouched. Your editor tool reads the file first and reports what it changed; where the workspace carries a script that resolves hunks, the verdict names it.",
}

var ruleDocSpawnBeforeSkill = types.RuleDoc{
	Name:    string(denySpawnUnbriefed),
	Catches: "a subagent spawned before the multi-agent skill loaded",
	Why: "Four decisions a spawn cannot be corrected for later are made before the child starts: which worktree it is cut from, which lease grades its writes, which model it runs, and that git stays with the orchestrator. The magus-multi-agent skill carries all four. " +
		"A skill nobody is required to read is a skill nobody reads, so the spawn waits on the load instead of trusting it. " +
		"It grades the session, never the prompt: it asks whether a marker file exists, so a handed-over prompt that merely mentions a denied command is untouched. Load Skill(magus-multi-agent) once and every later spawn in the session passes.",
}

var ruleDocBuzzBeforeSkill = types.RuleDoc{
	Name:    string(denyBuzzUnbriefed),
	Catches: "the first Buzz a session authors, by file write or `magus buzz -e`, before reading the Buzz skill",
	Why: "Buzz is in no model's training data, so what gets written is Go or TypeScript with the serial numbers filed off, and enough of it parses to reach review. " +
		"Typical errors of an agent with this repository open throughout: fs\\glob indexed as strings when it returns [Path]; .append on a list declared without mut; the ternary form, which upstream-strict parsing rejects outside --embedded; archive\\extract, which does not exist; a missing `import \"fs\"`; and .sub sliced by character on BYTE-indexed strings. Reading first supplies every one of them. " +
		"It grades the session, not the file: one Skill(magus-buzz-lang) and every later Buzz write passes. Reads are never gated, since reading is how the language gets learned, so `magus buzz <file>` and `magus buzz -t <file>` run something that already exists and go untouched.",
}

var ruleDocArchitectureBeforeSkill = types.RuleDoc{
	Name:    string(denyArchitectureUnbriefed),
	Catches: "a write after a structure question, or into a new directory, before the architecture skill",
	Why: "A structure question is answered from the workspace's own edges: what imports what, where a cycle closes, which layer a package sits in, how far a change reaches. An agent reading files one at a time answers it from the files it happened to open, and proposes a boundary nobody needed. The magus-architecture-review skill is how the graph gets asked. " +
		"Two acts arm it. A message the person submits with structure vocabulary (architecture, boundaries, layering, coupling, imports, a new package, where something belongs, blast radius) marks the session, and the agent's next write waits on the load. A write that creates a new directory waits on it too, since that write draws a boundary whatever was asked. " +
		"A shell line that searches, reads or lists the workspace's source is advised once and never refused: reading a design page or a plan is how the answer gets learned. " +
		"A load counts for the agent that made it: a subagent in that session loads the skill itself, and a parent's load does not brief its child. Load Skill(magus-architecture-review) once and the agent's later calls pass. " +
		"It stands down on a host whose wiring does not report skill loads, where nothing could ever clear it; the new-directory advisory still speaks there. " +
		"Every agent is asked alike, a shipped read-only type included: its render denies the host's write tools and keeps the Skill tool.",
}

var ruleDocAmbiguousCiWord = types.RuleDoc{
	Name:    string(denyRuleAmbiguousCIWord),
	Catches: "a call that picks magus `ci` or host CI/CD while the bare word \"ci\" is unresolved",
	Why: "The bare word \"ci\" names two different things in a magus workspace: the reserved `ci` target (often reached as `magus affected ci`), and the host's CI/CD run (GitHub Actions, GitLab CI, and the rest). " +
		"An agent that assumes either burns a turn on the wrong gate, then another clarifying with the person. " +
		"A message the person submits with bare \"ci\" and no disambiguator marks the session; the next call that runs `magus run ci` / `magus affected ci`, a host CI CLI (`gh run`, `act`, ...), or touches a workflow path is refused until they say which. " +
		"A clarifying message (\"affected ci\", \"github actions\", \"the gate\", \"CI/CD\") resolves the mark and later calls pass. " +
		"It is not a skill-load rule: the remedy is to ask, not to read a skill first.",
}

var ruleDocPushUnverified = types.RuleDoc{
	Name:    string(denyRulePushUnverified),
	Catches: "a push or `gh pr create` at a commit no green gate or passing narrow run covers",
	Why: "The advisory this replaced fired on EVERY push, having read nothing: it told a caller who had just gated and a caller who had never gated the same sentence, which is a toll rather than a reminder. " +
		"This one reads the run log, so the finding is a fact: which invocations ran the gate, which commit each was built from, and how it finished. That is what makes stopping the call legitimate here where the rest of this tier only advises. " +
		"It matches on the COMMIT and not the exact tree, deliberately: an exact match would expire on the first comment typo after a green run, which is the delta the cadence already says to push, and a rule that fires there is one people route around. " +
		"A full local `affected ci` takes the machine's whole build budget while the pull request's CI runs the same gate, so narrow runs count as evidence too. " +
		"A gate whose only failures are a tool or service this host lacks (MGS3003, MGS3004), such as a stopped docker daemon, records those targets as could not run here rather than failed. Its push passes, and the verdict names each target PR CI owes. " +
		"With no green gate at the commit, and none there that failed, the push passes when every file it changed since the newest ancestor with a passing `ci` (with none, since the merge base with the base ref) is covered: " +
		"a passing run, recorded in this checkout's output store, of a target whose declared inputs hold the file, that read the file as the pushed commit holds it. A narrow `go-test -- -run ...` counts, and a file-scoped `lint -- <files>` covers the files it names. " +
		"A generated output no target reads is covered by the run that wrote it: a passing run of a target whose declared outputs hold the file, with the file as the pushed commit holds it. " +
		"A Go file this host does not build, by file name or build constraint, can never be covered here: it passes, and the verdict names it as built only on its platforms and left to CI. " +
		"Any other file no passing run covers refuses the push, and the refusal names each one with the narrow run that would cover it. " +
		"`gh pr create --head <branch>` is graded at the commit that branch names, at the remote when it holds the branch, and never at the checkout's own. A head nothing here resolves is refused. A fork's `me:topic` is read as the local `topic`. Opened after a push of another branch on the same line, it is refused: that push's gate does not cover it. " +
		"A session no job lease binds is the orchestrator. It used to be asked, and two pull requests went out with no local gate because the rule only asked, so it is now refused with the narrow runs and the gate named: `magus affected ci`, which waits for the build budget itself. Opening a pull request with `gh pr create` meets the same gate at the head commit. " +
		"A session bound to a lease is a worker, and workers do not publish: its refusal also sends the commit to the orchestrator. " +
		"A push that follows a commit, merge, cherry-pick, am, rebase, reset or pull on the same line (git, hg, sl or jj; joined by `;`, `&&`, `||`, a newline or a subshell) is denied for everyone: the revision is read before the line runs, so a gate recorded at that HEAD says nothing about the commit that goes out. Run the commit alone and push in the next call, where the push is graded at the real HEAD. " +
		"A person who skips the gate on purpose types `magus job grant --commit <commit> push-unverified --reason \"...\"`: a push or `gh pr create` of that commit, and of no other, then passes, and the verdict names who waived it, when and why. A revoked waiver covers nothing.",
}

var ruleDocNeedsApproval = types.RuleDoc{
	Name:    string(denyRuleNeedsApproval),
	Catches: "a magus run reaching a needs_approval target: it waits for approval, a leased worker is refused",
	Why: "Some targets cost what an agent may not decide to spend on its own: a benchmark against a paid model API, a suite that drives real hosts on real logins. " +
		"A magusfile marks one with `needs_approval` and a reason saying what a run costs. Each `magus run` and `magus affected` on the line is expanded the way the engine would run it: over the projects it names, or every project for `affected` or a run naming none, and down each target's ctx.needs chain. " +
		"A run naming a needs-approval target itself, from a session no job lease binds, gets the verdict `ask`: the host's own approval prompt shows the reason, the target's recorded p75 and run count and whether it is cached, and approving runs it once. A hook that cannot render an ask refuses instead. " +
		"A leased worker is refused and nobody is asked: workers do not spend for the orchestrator. " +
		"A run that reaches one through another target's chain is refused for everyone, naming each needs-approval target it reaches: a run reporting green over work it skipped is a pass the push gate would trust. " +
		"A command magus itself suggested is judged too, since the approver, not the suggestion, owns the cost. " +
		"A shell no agent drives never meets the guard, so nothing changes there. Set to advise, the reason is told and the run proceeds.",
}

var ruleDocInlineAlias = types.RuleDoc{
	Name:    string(denyRuleInlineAlias),
	Catches: "a VCS alias defined inline (`git -c alias.x=...`), which hides the command it runs",
	Why: "git expands `git -c alias.x='reset --hard' x` into `git reset --hard`, so the word every git rule reads as the subcommand names nothing, and a reset, clean or push would pass unjudged. " +
		"The guard refuses the line rather than judging it as every destructive verb at once: the arguments those rules read come from the alias body too, and `--config-env` or an inline `include.path`, which loads a file that may define aliases, keeps the body off the line altogether. " +
		"The other backends are held to the same bar: hg's and sl's `--config alias.x=...`, jj's `--config aliases.x=...`, and the options that load config from a file or a TOML string (`--config-file`, sl's `--configfile`, jj's `--config-toml`). " +
		"Spell out the command the alias stands for. Any other config setting is untouched, and each tool's global options (`git -C`, `hg -R`, `jj --at-op`, `--no-pager`) are read past the way the tool reads them.",
}

var ruleDocMagusTimeout = types.RuleDoc{
	Name:    string(denyRuleMagusTimeout),
	Catches: "a magus call wrapped in coreutils `timeout` or `gtimeout`, which kills it from outside",
	Why: "A timeout wrapper ends magus with a signal from outside, so the run log records no cause, a target's tools can outlive the process that started them, and the next reader sees a run that stopped rather than one that timed out. " +
		"magus bounds a run itself: `--timeout <dur>` bounds the whole run and cancels its own process tree, `--target-timeout <dur>` caps each target, and `--stall-timeout <dur>` stops a run making no progress. " +
		"A `run` or `affected` is served the same argv with `--timeout` and the wrapper's duration (600 becomes 10m). Any other verb is served bare: it holds no lock worth waiting on, since a held lock refuses at once (MGS3009). " +
		"`magus buzz` has no bound of its own, so a wrapped script is advised rather than refused. " +
		"It reads every flag the wrapper takes and the launchers around it (`env`, `nice`, `nohup`, `sh -c`, `eval`). " +
		"A wrapper sending QUIT or ABRT is left alone, since that is how a goroutine dump is taken from a hung run, and so is a verb that runs until interrupted: `watch`, `events`, `job watch` and `--version`.",
}

var ruleDocMergeSideCheckout = types.RuleDoc{
	Name:    string(denyRuleMergeSideCheckout),
	Catches: "a checkout of one merge side over a conflicted file, which discards the merge",
	Why: "It reads like \"undo my edit to this file\" and is not: during a merge the working-tree copy IS the merge, and this replaces it wholesale with one side. " +
		"`git checkout MERGE_HEAD -- magusfile.buzz` during a conflict resolution silently drops the branch's own half of a merged feature: nothing fails, the gate stays green, and the loss surfaces only when someone reads the code. " +
		"For a generated file, `magus vcs resolve` settles every conflicted one by regenerating. To take one side deliberately, say which: `git checkout --ours` or `--theirs`. To keep the merged result, it is already in the file.",
}

var ruleDocNotesAuthor = types.RuleDoc{
	Name:    string(denyRuleNotesAuthor),
	Catches: "an agent authoring a human's note, whose only provenance is who wrote it",
	Why: "A note is the one thing in the knowledge graph nothing here corroborates later, so its only provenance is the person who wrote it and signed the commit. " +
		"That is why it is refused however the write is spelled: `capture` files a review transcript as a note, where the commit puts a person's name on prose they never read. " +
		"Read the store instead, and say what belongs in it so the person can write it.",
}

var ruleDocDeviationAuthor = types.RuleDoc{
	Name:    string(denyRuleDeviationAuthor),
	Catches: "an agent adding a line to a `*.deviations.jsonl` ledger, in any spelling and any role",
	Why: "A line says a person decided a break is worth shipping, and no checker can judge that from its bytes. The failing gate prints the line, and a person fills in the reason and adds it. " +
		"It is refused whoever asks, the root included. Name the line in your result, and a person adds it. " +
		"Deleting an unused line is not refused, since the gate asks for it and it permits nothing. " +
		"This is a seatbelt for a harness that opted in, not a boundary, and a person's merge is the check. The gate's verdict reads only the file's contents, so CI sees the same bytes whoever wrote them.",
}

var ruleDocCredentialVerb = types.RuleDoc{
	Name:    string(denyRuleCredentialVerb),
	Catches: "an agent minting, printing, rotating or revoking a credential through the CLI",
	Why: "An agent holds the token it was given, and a session that mints another holds a grant nobody handed it. " +
		"Refused: the console and connector token `create` and `revoke` commands, `magus graph export --open --follow` (its link carries a sign-in code), and `magus config token print`, `generate` and `revoke`, the operator token that reaches token management. " +
		"It holds however the binary is spelled: `./magus`, a path, `go run ./cmd/magus`, or inside a `$(...)` substitution. " +
		"This is a seatbelt for a harness that opted in, not a boundary: a process running as the user can reach the same files.",
}

var ruleDocTokenState = types.RuleDoc{
	Name:    string(denyRuleTokenState),
	Catches: "an agent reading or writing the token secrets: the operator token file or the token store",
	Why: "The operator token file (`magus/mcp_token` in the user state dir) and the token store (`magus/tokens.d`) are the credentials the server checks, so reading one hands a session a grant and writing one mints a token. " +
		"Refused for file writes and shell commands alike: an editor write aimed at them, and any shell line that names them, whatever the command (`cat`, `cp`, a redirect, an interpreter's inline script). A path is matched by name anywhere in a word and by resolving it against where the call runs. " +
		"A bare listing passes (`ls`, `du`, `stat`, `test` of the state dir or a token file), alone or piped into a text filter such as `head` or `grep`: it shows file names, and none is a secret, since the operator file is always `mcp_token` and a store entry is `<token name>.json`, the name `magus config mcp connector ls` already prints. A listing inside a substitution, or piped into anything else (`| xargs cat`), is refused like any mention. " +
		"The state dir itself is refused only under a command that walks it (`find`, `rg`, `grep -r`, `ls -R`, `cp -r`, an archiver) and for a glob that would match a token file (`magus/*`); a direct path to another file there, such as the forecast history beside the store, passes. " +
		"Reads through a host's read tool are not graded: that hook only records, by contract. This is a seatbelt, not a boundary against a process running as the user.",
}

var ruleDocOutputPipe = types.RuleDoc{
	Name:    string(denyRuleOutputPipe),
	Catches: "magus output piped into a filter, when magus projects the record itself",
	Why: "magus projects its own record, so the filter is answering a question the command takes a flag for: `-o name` for ids, `-o json` for the whole record, `-o template='{{.field}}'` for one field, `-s` to silence progress. " +
		"The half a reader cannot discover by trying again is the exit status: a pipe takes it from the LAST stage, so a failing magus reads as exit 0 and nothing says so. " +
		"It denies on `run`, `affected`, `x` and every verb that is not a graph read. A read-only graph verb (`refs`, `query`, `explain`, `describe`) gets the same answer as the graph-pipe advisory, and a help request (`--help`, `-h`) passes: neither loses a failure.",
}

var ruleDocOutputRedirect = types.RuleDoc{
	Name:    string(denyRuleOutputRedirect),
	Catches: "magus output sent to a file or discarded, which the run log already holds",
	Why: "Silencing and keeping are the only two intents and magus has a lever for each: `--silent` says nothing until something fails, and `-o json --tee <file>` keeps the STRUCTURED output rather than console text, which is not a format anything should parse. " +
		"A target run persists its whole log either way and prints a ref for it, so capturing the console is redundant. " +
		"It judges where each stream ENDS. Either stream landing in a file fires, and so does stdout landing in /dev/null. `2>/dev/null` fires on `run`, `affected` and `x`, which write their failure block (cause, output ref, reproduce line) to stderr, and passes on every other verb, whose stderr carries at most an error line the exit status also reports. " +
		"`2>&1` alone passes: both streams still reach the reader.",
}

var ruleDocProcessLookup = types.RuleDoc{
	Name:    string(denyRuleProcessLookup),
	Catches: "pgrep or pidof used to look up a process by name",
	Why: "A name cannot tell your process from another session's, and the lookup fails on this host as operation not permitted. " +
		"Wait on the host's background-task notification for work you started, `magus server status` for magus runs, or `magus job reap <job>` for a job.",
}

var ruleDocProcessPoll = types.RuleDoc{
	Name:    string(denyRuleProcessPoll),
	Catches: "a process table inspected to wait on magus work the lock already reports",
	Why: "A magus run holds a project lock and announces itself, and one `magus server status` reads that same lock state: holder PID, command, age. A second run into the lock exits 75 at once, and a run the caller backgrounded under `magus job exec --timeout` announces its own end, so the wait is that completion notice. " +
		"`ps` and `kill -0` invent a poll with no bound of its own that answers a question the lock message already answered.",
}

var ruleDocProcessSignal = types.RuleDoc{
	Name:    string(denyRuleProcessSignal),
	Catches: "kill, pkill or killall used to signal a process identified only by PID or name",
	Why: "A PID or process-name pattern cannot establish ownership: a pkill of a slow fork or MCP process can stop another session's work or the host's connection. " +
		"Cancel the shell task through the host that started it, or have the person stop it. `magus server status` inspects the tracked work without signaling it. " +
		"When the target is in a process group the broker recorded for a job, the remedy is `magus job stop <job>`, which signals only that job's recorded groups after checking each is still the one recorded. " +
		"Signal-list requests pass; `kill -0` is a process-poll instead.",
}

var ruleDocPolicyUnloaded = types.RuleDoc{
	Name:    string(denyRulePolicyUnloaded),
	Catches: "a call that changes state while the guard policy that judges it does not load",
	Why: "Misconfiguration is an error: when neither the working tree nor its approved copy loads, the workspace rules that judge these calls are not running, and letting the call through would read as judged. " +
		"A push, merge, spawn or state-writing magus verb is refused when the last policy that did load in this cache registered the seam's rule; the verdict names the likeliest fix for the caller: a rebuild in a checkout of magus, a placed binary for a leased worker, an update elsewhere. " +
		"When the policy fails on an error of its own, one no other binary fixes (a typo, or a rule a stricter Buzz checker now refuses), every other call that changes state is refused too, quoting the error, as long as the workspace registers or once registered a rule. " +
		"Reads, `git status`, edits to the policy's own sources, writes outside any workspace, VCS recovery (`--abort` or `--continue`) and a rebuild of ./magus still run, so the fix stays runnable. " +
		"A gated verb (a commit, a push, a pull request created or merged) is refused while a command rule for its seam raises, quoting the raise, and while no policy record says whether the workspace declares one: a missing record cannot tell a rule never declared from one that stopped loading. " +
		"A load failure a newer binary fixes is stale-binary's instead.",
}

var ruleDocRawTool = types.RuleDoc{
	Name:    string(denyRuleRawTool),
	Catches: "a toolchain command a spell already wraps, run outside the cache",
	Why: "magus covers these exactly and adds cache, sandbox and affected tracking, so the refusal costs nothing: `magus run <target> <project>`, and `magus describe targets -o name` lists what this workspace calls them. " +
		"Tool flags go after `--`. A raw WRITE (codegen, a formatter with -w/--write/--fix, `go mod tidy`, build output landing on a tracked path) is the firm half: it leaves the owning target reporting drift it did not cause, and that has no exceptions. " +
		"The guard reads the command being RUN, so a wrapper, a `VAR=value` prefix or `bash -c` reaches the same verdict, and `go -C <dir> <verb>` reads the same as `go <verb> -C <dir>`. " +
		"Asking a tool for its usage or version runs nothing over the tree and passes: `go clean --help`, `gofmt -h`, `go help clean`, `govulncheck -V`. The help flag has to be the tool's own, last on the line, after a subcommand a spell renders; one handed to a program is work, so `go run main.go --help` and `go test ./... -args --help` are refused. " +
		"`gofmt -l` and `gofmt -d` pass too, without `-w`: they list or diff and write nothing, so they leave no drift for the format target to report. `go list` passes because no spell renders it. " +
		"One command is exempt, in a checkout of magus itself: `GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .`, alone on its line with no wrapper and no other prefix, in a checkout root that has no `magus` binary yet, is advised rather than refused, because a fresh checkout has no other way to get its first binary. " +
		"It runs the real go-build target (its generate steps and stamped link) instead of a bare link, so the first binary is the one every later build would make. `--no-cache` because that target's key cannot express the embedded-spell ordering and once replayed a binary missing tools; Go's content-addressed build cache stays on, `-trimpath` matches the target's own build so packages compile once, and `GOEXPERIMENT=jsonv2` because magus refuses to compile without it and a fresh checkout cannot count on mise to set it. " +
		"Every other raw go command in that root, a bare `go build -o magus ./cmd/magus` included, is refused and served the bootstrap. Once the binary exists the deny applies again and names `./magus run go-build .`. " +
		"None of this is a leased worker's: there is one binary per base, the checkout's integrator builds it and a copy is placed in each worker checkout, so a worker is refused every build of it and served the one command that copies the main checkout's binary into its own: the script the workspace declares as serving rule:stale-binary, run with `--job <id> --from <main checkout>`. " +
		"A checkout that cannot load its own sources (MGS1021) has a second exemption, because no target can run there and the bootstrap fails to compile against generated files that lag their sources: " +
		"alone on its line, with no environment prefix but `GOEXPERIMENT`, the relink MGS1021 prints (`go build [-trimpath] -o magus ./cmd/magus`) and the generators the `*_generate` targets run (`go generate <package>` inside the checkout) are advised rather than refused, with a binary or without. " +
		"The guard learns this by loading the workspace, and only for one of those lines; the binary judging is the checkout's own `./magus` when there is one. Once the workspace loads, they are refused again. " +
		"A run outside the target also leaves the Go build cache holding uninstrumented results.",
}

var ruleDocAgentSignOff = types.RuleDoc{
	Name:    string(denyRuleAgentSignOff),
	Catches: "an agent stamping a read receipt or closing an attention request, which only a person may do",
	Why: "This is not a permission an agent is missing: there is no spelling of either an agent may use, because an agent stamping the changeset or closing its own block would make the measure mean nothing for everybody, including the human relying on it. " +
		"Report what is unread instead: `magus diff --impact` names every changed file carrying no receipt, and `magus diff -o json` puts read_state on each file for a caller to branch on. " +
		"Waiting on a request instead: say you are waiting on its id and hand it back; `magus session attention answer <id> <text>` is a person's to run.",
}

var ruleDocHookImpersonation = types.RuleDoc{
	Name:    string(denyRuleHookImpersonation),
	Catches: "an agent posing as a host's hook: a piped or caller-named `magus shell`, or a harness glue script",
	Why:     fmt.Sprintf("%s %s", denyHookImpersonationWhy, hookImpersonationScope),
}

// hookImpersonationScope is what hook-impersonation leaves alone, and what it cannot see.
const hookImpersonationScope = "The refused flags are `--session`, `--agent`, `--agent-name` and `--after-call`. `magus shell '<command>'` stays allowed, and so does any dry run. " +
	"A host starts its hooks itself, so the guard never judges a hook's own command line and the installed hooks do not meet this rule. " +
	"It reads the command an agent typed. A script or another binary that pipes an envelope is not seen, so this is a seatbelt, not a boundary."

var ruleDocAgentSetAside = types.RuleDoc{
	Name:    string(denyRuleAgentSetAside),
	Catches: "an agent applying a job record that carries left_unmerged, or one whose record the guard cannot read",
	Why: denyAgentSetAsideWhy +
		" Hand the record back instead: a person runs `magus job apply --stdin` with it, which settles the row and disposes the request in one step.",
}

var ruleDocPersonAdvisory = types.RuleDoc{
	Name:    string(denyRulePersonAdvisory),
	Catches: "a root session ending its turn with an open `magus session advise` advisory it has not been shown",
	Why: "An advisory is a person's directive to every session in the repository, and a stop is the one moment every host hands text back to the model. " +
		"So a root session's stop that nothing else refuses is held once per advisory, with the advisory's text as the reason, and the session keeps working with it in front of it. " +
		"Where the host renders a prompt's context, the next prompt shows it first and the stop does not repeat it. A subagent's stop shows nothing, so a child cannot spend its root's one showing. " +
		"Nothing closes an advisory but `magus session retract <id>`, which is a person's to run. The rule is fixed: a workspace setting would let a checkout silence the person.",
}

var ruleDocSedInPlace = types.RuleDoc{
	Name:    string(denyRuleSedInPlace),
	Catches: "an in-place sed in any spelling (`-i`, `-i.bak`, `-ni`, `--in-pl`), named files or not",
	Why: "`sed -i` is not portable and the two spellings destroy each other's work. " +
		"GNU reads `sed -i 's/x/y/' f` as an edit; BSD and macOS read that same script as the BACKUP SUFFIX and take the next argument as the script. " +
		"`sed -i '' ...` is the macOS spelling and makes GNU edit nothing. " +
		"So a command that works here mangles the file on the next machine, by WRITING, before anyone reads a diff. " +
		"A suffix does not make it safe: it still writes before anyone reads a diff, and the rule is judged by the in-place option, not by one spelling of it. " +
		"An editor tool, or a Buzz script with the `edit` module, reads the file first and reports what it changed, and for a whole-tree rename `magus refs <symbol> --occurrences` gives column-precise sites a pattern cannot. Reading with sed is untouched.",
}

var ruleDocSharedStash = types.RuleDoc{
	Name:    string(denyRuleSharedStash),
	Catches: "a bare stash push or pop, on a stack every worktree shares",
	Why: "The stash stack is shared across every worktree of a repository, so a bare `pop` can take an entry another session pushed, and a bare `push` can bury one. " +
		"Prefer a temporary commit to set work aside. If you must stash, push with a unique `-m` tag, capture your entry's SHA, and restore with `apply <sha>` rather than `pop`.",
}

var ruleDocSiblingCheckout = types.RuleDoc{
	Name:    string(denyRuleSiblingCheckout),
	Catches: "a magus command relocated into another checkout, judging a tree nobody ships",
	Why: "A binary links the spell sources of the tree it was built from, so a verdict it reaches about a DIFFERENT checkout describes a tree that exists nowhere, and anything it regenerates lands there unmarked. " +
		"Run magus from the workspace it belongs to and name the project as an argument; a different workspace is `--root <path>`. " +
		"A checkout a job made or adopted is its holder's and its root's own. So is the checkout of a live job the line's own BAGGAGE lease names, unless the caller is bound to another job.",
}

var ruleDocStaleBinary = types.RuleDoc{
	Name:    string(denyRuleStaleBinary),
	Catches: "a state change while magus cannot load the tree, or a pick or merge of a load-contract change",
	Why: "A magus older than the tree, or one answering for a checkout with no ./magus, cannot load the magusfile, so none of the workspace's rules run and a fresh worktree has no record of them to fall back on. The magusfile visibly registering a guard rule is enough to refuse. " +
		"Edits, spawns, pushes, writing MCP tools and every command that changes state wait until a magus loads the tree. A line passes only when it proves read-only (every program reads, a substitution's programs included, and no redirect writes a file), is the fix (`./magus run go-build .`, the relink, the bootstrap over a ./magus that cannot load the tree, each alone on its line), or is a read-only scout recording its work (`magus job exec`, `magus job exit`, `magus buzz --record`). " +
		"A call that puts back a file the load error names as an unresolved import (`git mv` onto it, `git restore` or `git checkout --` of it, or a write to it) also runs, with an advisory that says so; the bootstrap runs for that failure too. " +
		"A leased worker is never told to rebuild the main checkout's binary: there is one binary per base and the main session places it with the script the workspace declares as serving rule:stale-binary, run with `--job <id> --from <main checkout>`. A placement can be older than a tree the worker's own commits moved. Then the checkout is rebuilt with the hook magus.yaml declares as checkout.bootstrap, `./magus buzz <checkout.bootstrap> -- -C <its checkout>`, which only the root or that checkout's integrator runs: a worker asks the root for it. A workspace with no checkout.bootstrap declared has no such route, and a placement is the way in. A load failure no newer binary fixes, such as a typo in a checkout with its own ./magus, is policy-unloaded's instead. " +
		"The load contract is what a binary built before a change needs to load the tree after it: the host declarations, the API locks, the generated boundary bindings, and the Buzz checker and compiler. " +
		"A binary that still loads the tree is not refused for carrying another contract than the tree does, though the job store refuses its writes (MGS1021). " +
		"A `git cherry-pick` or `git merge` that brings a load-contract change straight into a checkout of magus whose tree still loads is refused: it lands in a checkout of its own first (`magus job fork <integration> --checkout <dir>`), where the whole change is applied, ./cmd/magus compiled and the guard policy loaded before this branch moves to it, because a prefix of a series can leave a tree no binary builds from. " +
		"While the tree does not load, the pick is the way out, and it runs.",
}

var ruleDocStageAll = types.RuleDoc{
	Name:    string(denyRuleStageAll),
	Catches: "a whole-tree `git add` (-A, -u, ., --all, --update), which sweeps in regenerated output",
	Why: "A magus target writes its declared outputs as it runs, so the tree here is routinely dirty with files you did not edit. " +
		"`-A` sweeps those and any build residue into a commit about something else, with no signal that it happened, and `-u` reaches the same outputs: it stages every TRACKED change across the whole tree, which is the same sweep minus files that are merely untracked, and a target's declared outputs are ordinarily tracked already. " +
		"One such call has put a whole regenerated docs site and untouched source files into a commit about something else. " +
		"`magus vcs ls-files -o name | git add --pathspec-from-file=-` stages the list magus classified against the declared output globs: dirty source paths no other job holds, with each class it left out named on stderr beside the flag that adds it.",
}

var ruleDocSymbolSearch = types.RuleDoc{
	Name:    string(denyRuleSymbolSearch),
	Catches: "a text search of the tree for a symbol, a declaration or a diagnostic code the graph answers",
	Why: "Each alternative of the pattern is classified by what it looks for, and the deny names every classification and why, so a false positive is disputable from the message alone. " +
		"A name is a declaration lookup (`func X`, `type X`, `class X`, `function X`, `const X`), a CamelCase identifier, or a short name the syntax marks as one: a word search (`\\bX\\b`, -w), a qualified member (`pkg.X`, `\\.X`) or an assignment, when it is capitalized. " +
		"Text is everything else: a plain word, which is as likely prose; snake_case, which in this tree is a config key, a JSON tag or a Buzz function; a lowercase call or member (`Mkdir(` is os.Mkdir as often as a local function); a standard-library member (`os.Rename`); a declaration of a lowercase word many share (`func main`); a string literal, a path, a hyphenated word or a regular expression. With -i a plain or marked short name widens to text, and a CamelCase one stays a name. " +
		"The deny fires when ANY alternative is a name the index defines, serving `magus refs X --occurrences` per name (`--source` for a declaration lookup, which prints the body in place of the grep-then-sed pair) and `magus refs --text <literal> <paths>` for each literal text alternative, and `magus explain diagnostic:<code>` for a code the graph holds a node for. " +
		"A stale index still answers, and refs refreshes it as it answers: it still knows the names it held, and it vouches for a declaration lookup or a CamelCase call it has not indexed yet, since that is the name a branch is adding; a bare word it does not hold stays text. An index goes stale on the first edit, so a rule that stood down for a stale one would let every symbol search through. Only a workspace with no symbol index at all is advised instead, since a deny there routes nowhere. " +
		"An index built at another revision is stale on the same terms; a rebase still underway turns the deny into graph-stale's advice, since a rebuild then would describe a tree about to move. " +
		"The search must reach the tree: a directory, a glob, or several files. One named file is a read and runs, with refs advised when the index vouches for the name; a definition lookup carrying -A, -B or -C is a read of the body, and grep-reader refuses it. " +
		"The files refs answers for are the languages a spell declares a symbol indexer for (here Go and TypeScript), read from the spell catalog. A search of stdin, Markdown, a log, Buzz (source no indexer reads, so a Buzz `fun` or `object` lookup is text too), a directory holding none of those languages (a skills tree, fixtures), a dot-directory (.github, .git), node_modules, a revision, or a tree outside the workspace runs. " +
		"A search of the tree carries the index's own answer when the index is current: every file under the searched paths with its occurrence count and lines, as `magus refs` prints them. It is refs' answer, not grep's: comments, strings and prose are not in it. " +
		"A pipe after the search is not reproduced. The deny still carries the unfiltered answer and says so: a model of sort, sed or awk substituted for the real tool diverges from it.",
}

var ruleDocSearchTranslation = types.RuleDoc{
	Name:    string(denyRuleSearchTranslation),
	Catches: "a text search whose pattern a graph query provably answers with the same entities",
	Why: "The pattern is compiled in the tool's own dialect (BRE, ERE or fixed) and run against the graph's ids when the command is judged, so the deny names a query that was checked rather than one that looks equivalent, and carries that query's answer, bounded to twenty results and a count, so the refused search costs nothing. " +
		"These shapes qualify. A pattern that can only match MGS codes (`MGS30[23]`, `MGS30..`, `MGS302[0-9]\\|MGS303[0-9]`), over any path in the workspace, becomes `magus query kind=diagnostic 'id=~^diagnostic:...$'`, and a single literal code keeps symbol-search's `magus explain diagnostic:<code>`. " +
		"A pattern selecting every Markdown heading of the files searched (`^#`, `^#\\+`), when those lines match the section nodes the graph holds file for file and none sits in a code fence, becomes `magus query kind=docsection 'id=~^docsection:<file>#'`. " +
		"A search of a magusfile whose every hit declares a target the graph holds becomes `magus explain target:<project>:<name>`. " +
		"A search of one Go file whose every hit declares a symbol the index holds (`^func`, `^func Test`, `func (s \\*Store)`) becomes `magus explain file:<path>`, with the names and their lines inline. " +
		"A file-finding call whose every file is a node the graph holds becomes `magus query kind=file 'id=~^file:...'`: a pattern when one selects exactly those files, else the files enumerated when there are twenty or fewer. The proof walks what the call walks, so it holds whatever revision the index was built at. It covers `find` (-name, -path, their negations, -type f, -maxdepth), `fd` (a name pattern or glob, -e, -t f, -d, smart case), `rg --files` (-g and -t), `ls -R <dir>`, and an `ls <dir>` whose every visible entry is a file node or a directory holding one, which becomes `magus query 'id=~^(?:file|dir):<dir>/[^/]+$'`. " +
		"`git ls-files [<dir|glob>]`, alone or piped into a search of its paths, is proved against what version control tracks: the graph indexes only some tracked files and never an untracked one, so the deny answers for the indexed ones and names every other match; past twenty such files it is silent. " +
		"A metadata flag (-l, -a, -t, -S), hidden or ignored files (fd -H, rg -uu), an untracked-files question (`--others`), one named file (a tracked check), an inverted or counted filter, a file the graph does not index, or a walk past the budget is silent. " +
		"A host's own content and file search tools are judged as the rg and find lines they stand for, read by the shape of their input. " +
		"A pipe after the search is not reproduced, except the search a tracked listing is piped into: the deny carries the query's unfiltered answer and says so, rather than a model of the filter that could diverge from the real tool. " +
		"Anything else stays silent: -i, -v, -c, -l, -x, context flags, a stale index, a level-specific heading pattern, a BZZ code, a line anchor on a code, a heading inside a fence, one hit that is a call or a comment, stdin, or a tree outside the workspace. A graph describing another tree advises, as graph-stale, except for a listing, which the walk proves.",
}

var ruleDocThrowawayCopy = types.RuleDoc{
	Name:    string(denyRuleThrowawayCopy),
	Catches: "a run inside a temp or scratchpad copy, which leaves the real tree unverified",
	Why: "A run inside a temp or scratchpad copy judges a tree nobody ships: a green gate leaves the real tree unverified, generated files land in the copy, and the cache splits. " +
		"No magus run needs a clean tree; run from the workspace and name the project. If you genuinely need a pristine tree, use a throwaway `git worktree add`, not a copy.",
}

var ruleDocVcsOffSwitch = types.RuleDoc{
	Name:    string(denyRuleVCSOffSwitch),
	Catches: "an agent's write setting vcs.enabled: false in a magus.yaml this workspace reads",
	Why: "With vcs off, vcs.Resolve returns no VCS, so the guard has no approved copy to compare a policy edit against and every workspace rule is read from the working tree alone. " +
		"Decided by parsing the proposed magus.yaml content, never by matching text. A person editing their own checkout, with no lease and no spawn ancestry, is untouched.",
}

var ruleDocUnknownMagusArgv = types.RuleDoc{
	Name:    string(denyRuleUnknownMagusArgv),
	Catches: "a magus command or flag the judging binary's command tree does not have",
	Why: "magus exits 2 on an unknown subcommand or a flag the command does not bind, so the call would not run. " +
		"The guard reads the same tree as the binary that judges, names the nearest command or flag, and says which build judged. " +
		"Words past `--` belong to the tool a target runs and are not read.",
}

var ruleDocUnknownEnv = types.RuleDoc{
	Name:    string(denyRuleUnknownEnv),
	Catches: "a retired or misspelled MAGUS_* variable handed to a command",
	Why: "A retired or misspelled name is ignored without a word, so the setting the caller meant never takes effect and nothing says so. " +
		"It fires on the names a command's environment receives: a `NAME=value` prefix, `env NAME=value`, `env -u NAME`, and `export`. It asks config.EnvVarProblem, the check magus's own startup refuses on (MGS1046), so a name the guard denies is one the binary would refuse, and one it cannot prove wrong passes both.",
}

var ruleDocUnreadCommand = types.RuleDoc{
	Name:    string(denyRuleUnreadCommand),
	Catches: "a program or VCS subcommand the shell computes before it runs, which no rule can read",
	Why: "Every shell rule reads the program and its subcommand as written, and the shell rewrites some words first: `\\git` and `g\\it` drop the escape, `$'g\\x69t'` decodes it, `{git,push}` and `gi?` expand, `$x`, `${x}` and `$(echo git)` substitute. Each runs a command none of the rules judged. " +
		"Spell the command plainly. Quotes are fine, since removing them changes nothing (`\"git\"`, `'git'`, `$'git'`), and so is an expansion in an argument (`git commit -m \"$msg\"`, `cd \"$dir\"`): only the words that pick what runs are read. " +
		"A wrapper's program (`env \\git`), a `sh -c` script and an `eval` are read the same way.",
}

var ruleDocSpawnCommand = types.RuleDoc{
	Name:    string(denyRuleBriefCommand),
	Catches: "a spawn prompt or stopping reply that hands over a command the guard denies",
	Why: "A worker runs the commands in its spawn prompt as written, so a denied one is refused in every worker the prompt reaches, or teaches each of them a way around the refusal. " +
		"Only what the prompt presents as a command is graded, a fenced shell block or an inline code span, with the same rules a shell line gets. A line naming a command to forbid it (never, do not, denied, instead of) is passed over, and a `<placeholder>` reads as a word rather than a redirect. " +
		"A command the person runs reaches no hook, so a reply's fenced shell blocks are judged at stop as if the agent ran them, and the first denied one refuses the stop once. Its inline spans are not: a reply names commands in prose.",
}

var ruleDocReplyBlocks = types.RuleDoc{
	Name:    string(denyRuleReplyBlocks),
	Catches: "a stopping reply that hands the person shell work as a sequence of steps",
	Why: "A person handed one command, then the next, then a nudge for the one after, does the agent's sequencing by hand. " +
		"A stop is refused once when its reply holds more than one runnable shell block, or when it hands a block and the session's previous stop handed one too with no message from the person between them. " +
		"One block passes whatever it holds, `a && b` included, and a block a line forbidding it introduces is not counted. " +
		"The refusal counts the steps and names one command to hand instead: the workspace's served script for them, or `magus buzz <script>` with every step in one script. " +
		"A magus\\guard.stop rule reads the blocks and their verdicts as ShellBlocks and ShellBlocksPending, and may only strengthen this.",
}

var ruleDocFocusRead = types.RuleDoc{
	Name:    string(denyRuleFocusRead),
	Catches: "a read outside the paths a focus lease was given",
}

var ruleDocHookWiringWrite = types.RuleDoc{
	Name:    string(denyRuleHookWiringWrite),
	Catches: "a leased or agent-attributed write to the host hook wiring or the workspace's ./magus",
	Why: "The wiring and the binary it runs decide whether any rule runs at all from the host's next call or session on, so no scope anybody hands out includes them. " +
		"A write tool and a shell line are judged alike: a redirect, `cp`, `mv`, `ln`, `tee`, `dd of=`, `install` or `rm` whose target is `.claude/settings.json`, `.claude/settings.local.json`, another host's hook file or the workspace root's `magus` is refused, after the line's `cd`s. " +
		"A person's own session goes ahead, told which wiring file it is editing, and so does a magus command a person runs in a job's checkout: a lease merely held there never binds it. A line that runs `go` is left to raw-tool, which advises the one relink of `./magus` a checkout that cannot load its sources needs.",
}

var ruleDocLeaseCheckout = types.RuleDoc{
	Name:    string(denyRuleLeaseCheckout),
	Catches: "a worker holding a checkout running magus outside it",
	Why: "A host shell can start a subagent in its parent directory, and a cd never persists between calls, so the guard places each magus call by its line and judges it there. " +
		"The holder of a row with a standing checkout runs magus in that checkout: name it on the line with `-C <root>` or a cd before the call, and the refusal quotes that line. " +
		"A call whose directory cannot be read is placed where the host started. A plan, a dry run, a graph or help runs nothing and passes, and so does a caller with no lease, a row with no checkout and the root session.",
}

var ruleDocLeaseGate = types.RuleDoc{
	Name:    string(denyRuleLeaseGate),
	Catches: "a leased worker running the gate instead of the check it was assigned",
}

var ruleDocLeaseHarness = types.RuleDoc{
	Name:    string(denyRuleLeaseHarness),
	Catches: "a leased worker rewriting the harness skill trees that steer it",
}

var ruleDocLeasePaused = types.RuleDoc{
	Name:    string(denyRuleLeasePaused),
	Catches: "a leased worker starting a magus run while a person has its job paused",
}

var ruleDocLeaseRebind = types.RuleDoc{
	Name:    string(denyRuleLeaseRebind),
	Catches: "a leased worker rewriting who it is or what its own job row says",
}

var ruleDocGrantIsAPersons = types.RuleDoc{
	Name:    string(denyRuleGrantIsAPersons),
	Catches: "an agent running `magus job grant`, in any spelling and any role",
	Why: "A grant is a person's one-time approval: `magus job grant <job> <rule> [--for <duration>]` lowers one rule to advice for one job's calls until the duration passes or the job ends, and `--revoke` ends it early. " +
		"Every call the hook judges is an agent's, so a grant reaching it is not a person's, and it is refused whoever runs it, the root included. The job store also refuses a grant from a process carrying a lease, and no MCP tool exposes one. " +
		"Only hooks-off is grantable to a job; any other rule is refused, naming the grantable ones. The advice a granted rule gives names who typed the grant, when, and until when. " +
		"`magus job grant --commit <commit> push-unverified --reason \"...\"` is the one commit-scoped form: a person's waiver of the push gate for that commit alone, ended by `--revoke`. The store refuses it from a process carrying a lease, as it does a grant.",
}

var ruleDocConsentIsAPersons = types.RuleDoc{
	Name:    string(denyRuleConsentIsAPersons),
	Catches: "an agent changing the person's own magus settings, which list the workspaces that may run rules",
	Why: "`user.knowledge_workspaces` is the person's consent for another repository's Buzz to run in their sessions, so an agent that could add an entry would be consenting for them. " +
		"The rule covers every `user.` key and each way to the file: a file write, a redirect, a move, copy, removal or link of it or of a folder above it, `magus config set`, a Buzz program, the client and splice tools, and moving the settings folder by setting XDG_CONFIG_HOME or HOME in the host's settings. " +
		"Reads pass. It holds for every role, and no workspace can set or loosen it. " +
		"Ask the person to make the change; the refusal names the file.",
}

var ruleDocWorkspaceUnlisted = types.RuleDoc{
	Name:    string(denyRuleWorkspaceUnlisted),
	Catches: "a commit, push, pull request or file write into another repository the person has not listed",
	Why: "The repository a call changes judges it, and judging runs that repository's Buzz. The person consents by listing it under `user.knowledge_workspaces`; one entry covers every worktree of its repository. " +
		"The refusal prints the entry to add. A session started in that repository needs none. " +
		"A repository with no magusfile has no rules to run, so a call into it passes this rule.",
}

var ruleDocWorkspaceVersionMismatch = types.RuleDoc{
	Name:    string(denyRuleWorkspaceVersionMismatch),
	Catches: "a call into a repository whose policy this session's magus may not run",
	Why: "A policy judged by a magus it was not written for can pass what it refuses. So the versions must match: this magus meets that workspace's `required_version`, and carries the same contract when that checkout is magus's own source. " +
		"The refusal names both sides, and no Buzz of that repository has run. " +
		"A session started in that checkout always works, since its own magus judges it.",
}

var ruleDocPullRequestCheckout = types.RuleDoc{
	Name:    string(denyRulePullRequestCheckout),
	Catches: "a `gh pr` call that changes a pull request of a repository its checkout is not a clone of",
	Why: "The checkout a call runs in says whose rules judge it, so `--repo`, `-R`, `GH_REPO` or a pull request URL cannot name another repository. Any remote of the checkout counts, so a fork may open a pull request on its upstream. " +
		"A name only running the line reveals is refused too. Reads pass. " +
		"The fix is the same call from a checkout of that repository.",
}

var ruleDocChangeUnplaced = types.RuleDoc{
	Name:    string(denyRuleChangeUnplaced),
	Catches: "a version control change or pull request whose directory is known only by running the line",
	Why: "The repository a change lands in judges it, so a change magus cannot place would be judged by the wrong one, or reach a repository the person has not listed. " +
		"A directory in a variable or a substitution, a `~user`, a `cd` inside a conditional, and a git call moved by `--git-dir` or GIT_DIR are not placed. `~/...` and `$HOME/...` are, unless the line sets HOME. Reads such as `git status` pass, and so does a fetch that writes no local branch. A workspace that turns this off has such a change judged by the session's rules, whichever repository it lands in. " +
		"The fix is the same call with its directory spelled as a literal path.",
}

var ruleDocAgentAuthoring = types.RuleDoc{
	Name:    string(denyRuleAgentAuthoring),
	Catches: "an agent writing a workspace file outside splice",
	Why: "Splice grades the planned contents and the lease before publishing the file. " +
		"Commits for another branch, such as a fix for an open pull request, need no checkout at all: `git replay --ref-action=print`, `git merge-tree --write-tree`, `git commit-tree` and `git format-patch --stdout` write only objects and print what they made, so they pass, and `git push origin <sha>:refs/heads/<branch>` publishes the result. " +
		"A refused git line names that route, since switch, worktree, cherry-pick and a clone all move or write a checkout.",
}

var ruleDocEditUngraded = types.RuleDoc{
	Name:    string(denyRuleEditUngraded),
	Catches: "a rewrite a magus process makes itself, through splice or a Buzz fs write, that no lease grades",
	Why: "Such a process knows no host session, so it acts under its checkout's record, else the lease its magus.lease BAGGAGE names. A lease merely held in the checkout binds nobody, so a person's process stays unbound. " +
		"The shell hook refuses a caller bound by its session a line that would rewrite with no claim, and the process itself refuses when the lease store does not read: either way nothing would grade the write, and passing it would make every lease boundary advice. " +
		"Name the lease on the line: `export BAGGAGE=magus.lease=<id>; magus ...`.",
}

var ruleDocLeaseRowUnknown = types.RuleDoc{
	Name:    string(denyRuleLeaseRowUnknown),
	Catches: "a leased call judged by a magus older than the job row it reads",
	Why: "A row member this build does not declare may widen or narrow what the row permits, and the build cannot tell which, so judging as if the member were absent is a silent default. " +
		"The refusal names each such member, the binary judging the call and its version, and the remedy: rebuild the ./magus the host hook runs and restart the daemon. " +
		"Only the root can take that remedy, which ADR 0013 would make a notice; this rule denies anyway because a call the guard cannot judge has no safe default, and passing it would let an old binary approve what a newer row forbids. " +
		"The spawn gate refuses a spawn bound to such a row, so the root meets the remedy before a worker does. " +
		"For a call that still arrives, the hook hands a recovery line to the checkout's own ./magus when it was built at or after HEAD or the hook's binary. " +
		"A row with no checkout, a read-only one, is told to stop and report the risk, since only the root can rebuild.",
}

var ruleDocLeaseUndeclared = types.RuleDoc{
	Name:    string(denyRuleLeaseUndeclared),
	Catches: "a call graded under a lease id the job store has no row for, or a binding it tombstoned",
}

var ruleDocLeaseAuthority = types.RuleDoc{
	Name:    string(denyRuleLeaseAuthority),
	Catches: "a state-changing call under a live lease whose row records no authority",
	Why: "The store records an authority on every fork (ADR 0045): the root checkout's committed revision for a fork by the root, the parent's authority for a worker's child. " +
		"A row without one was forked by an older magus or where the root's version control named no revision, so nothing says which revision may judge the worker, and judging from the worker's own tree would let it approve its own loosening. " +
		"Reading the tree, printing a schema or a usage line, and the job verbs still run, as lease-undeclared passes them. The orchestrator ends the job and forks it again.",
}

var ruleDocLeaseVcs = types.RuleDoc{
	Name:    string(denyRuleLeaseVCS),
	Catches: "a worker lease mutating version control, or committing outside its own branch and checkout",
	Why: "The orchestrator lands every unit from the worker's tree, so a worker that pushes, stashes, reverts, resets, cleans, rebases, merges or removes a worktree changes the state it is integrated from, and a whole-tree revert destroys a sibling's uncommitted work. " +
		"A worker may run only what reads the repository or touches its own index and branch: status, diff, log and the other reads, add, restore of named paths, switch or checkout without a force, branch creation, a fetch into remote-tracking refs; any other verb, an alias from config included, is refused. " +
		"A remove or move of named paths (git rm and mv, hg and sl remove and rename) is allowed too, and lease-write grades each path as it grades rm and mv; one whose paths the line does not spell out, through `.`, a glob, pathspec magic, an hg pattern or a list read from a file, is refused. " +
		"A move gets one verdict however the line repeats it: alone, chained, or in a `for` loop over literal words, whose variable is read as each word and whose paths lease-write grades one by one. A word left unread, a shell payload or a call in a conditional is refused and names `git -C <checkout> mv <old> <new>`. A directory move to a new name is graded by the files landing under that name. " +
		"A commit is the one exception beyond those: allowed only in the lease's checkout_root, when that is a secondary checkout on a named branch other than the base, with any backend. " +
		"A git cherry-pick, a git revert and a git apply are graded as a commit is, since `git diff | git apply -3 && git commit -C` lands the same change as the cherry-pick; a pick or revert also by the paths its revisions wrote. " +
		"The checkout's integrator (a subagent holding an integration row, or spawned `<parent>/integrate <job>` for its row) may also rebase there onto its base, origin/<base>, a depends_on branch or a branch it integrates, and cherry-pick or revert any commit; " +
		"a rebase that runs a command (-x, --exec), stashes, moves another ref (--update-refs), names a second branch or names no upstream is refused, and the root still pushes. " +
		"A shell script the line runs is judged line by line, so a commit or a reset inside it gets the same verdict as one typed on the line; a script not on disk yet cannot be read, so it is refused: write it, then run it in a call of its own. " +
		"A refusal for the primary checkout names committing or merging in a checkout of the job's own and reporting the commit id. " +
		"On a detached HEAD the refusal identifies who can prepare the checkout. A worker can create its job branch at HEAD or attach it at the same commit in its fork's checkout. Force-creating a branch stays with the orchestrator. " +
		"Every spelling is placed alike: `git -C <dir>`, `--git-dir`, `GIT_DIR=`, a `cd` before it, and vcs\\cmd from a Buzz script under the lease. " +
		"Paths compare by device and inode, so a case variant or a firmlinked spelling of a checkout is that checkout. " +
		"A commit whose checkout cannot be read is refused, since it cannot be shown to be the worker's own. " +
		"vcs\\cmd may also run any git operation but a push or a worktree change in a repository standing wholly outside the job's checkout, such as a script's scratch repository: its directory, -C and the work tree a --git-dir implies are outside the checkout, its common git directory is not the job's, git reports that directory as its work tree, and neither -c nor --config-env nor GIT_DIR, GIT_WORK_TREE, GIT_COMMON_DIR or GIT_INDEX_FILE is set. " +
		"There it may also run `git worktree add --detach <dir>`, or `-d`, when <dir> is spelled without ~, $ or a backtick and lies outside the lease's checkout, the main checkout and every registered worktree of its repository, nested repositories in them included, and $XDG_CACHE_HOME/magus/tmp, where job checkouts live. " +
		"-b, -B and --orphan are refused, and a --detach that is the value of --reason, or follows --, detaches nothing. " +
		"<dir> is judged as the line spells it when the call is judged, so a symlink swapped into its path before git runs is not seen. " +
		"It may not run `git worktree remove` there: nothing a worker cannot plant shows the tree is the scratch repository's own, so a script removes its scratch trees with the directory holding them. " +
		"A worker may create a repository in a directory that neither lies in the lease's checkout nor belongs to a checkout of its repository, with no GIT_DIR, --git-dir or -C pointing back into it, and may run version control inside what it creates on the same line. " +
		"A scratch repository inside the checkout, under .magus/ say, is refused like a submodule there: it holds the job's files under another git directory. " +
		"The holder of an integration row may run `git merge --no-ff <branch>` for each branch its `integrates` names, and through vcs\\cmd it may also merge them in a scratch tree: add a detached worktree under $XDG_CACHE_HOME/magus/tmp, stage, commit and merge only those branches there, and remove it. A worktree there on a branch is a job's checkout, never scratch. A plain worker and the root are refused all of it. " +
		"A commit by a row whose checkout the fork made or adopted, before `magus job exec` stamped checkout_root, is refused naming `cd <checkout> && magus job exec <job>`. " +
		"proc\\exec and proc\\shell refuse git, hg, sl and jj outright and name the vcs\\cmd call to make instead, so a Buzz script's version control is judged here. " +
		"A worker is a row with a parent, a lease a subagent holds, or a caller that names no session; only an identified root session holding a parentless row is the root.",
}

var ruleDocLeaseWrite = types.RuleDoc{
	Name:    string(denyRuleLeaseWrite),
	Catches: "a leased write outside its write paths, or into a path it was denied or another lease owns",
	Why: "The boundary is the orchestrator's declaration in the job store; the guard reads it back for a file write and for a shell line, in the same words. " +
		"A shell line's relative paths resolve from the directory it runs in. A remove or move (rm, rmdir, mv, git rm and mv, hg and sl remove and rename) is graded by every path it reaches: each operand, and everything a directory operand holds, must be inside the write paths and outside the deny paths. " +
		"A git apply or patch is graded by the files its patch names, and a git cherry-pick by the files its commits write; one the guard cannot read before the line runs is refused. " +
		"A leased write before the job has reported the base it landed on is refused under the same name, since nothing yet records which revision the work applies to. " +
		"Only a declared or running lease owns its paths: one that filed its result holds nothing against another. " +
		"A writer outside the owner's job tree can neither verify nor end the owner, so its refusal names the root of the owner's tree and files one attention row for that root, the same row however often the write is retried.",
}

var ruleDocLeaseClaim = types.RuleDoc{
	Name:    string(denyRuleLeaseClaim),
	Catches: "a leased write outside its write paths that magus proves belongs to the job",
	Why: "A write outside the write paths is still refused: the boundary is the declaration, and the guard never changes it inside a hook. " +
		"When magus can prove the path belongs to the job, the refusal names the proof and serves the one `magus job apply` line that claims the path for the job, instead of sending the worker to its orchestrator. " +
		"A proof is one of four: refs:<symbol>, a Go file referencing a declaration the job's diff changed or removed inside its write paths; " +
		"test:<file>, a test beside a file the job changed (a _test file in its directory, or a file under its testdata) that names what the file defines; " +
		"output:<project>:<target>, a declared output of a target whose sources the job changed; and released, a path this attempt's holder released. " +
		"The store proves the record again under its lock when it applies, and refuses a path another live job holds (MGS3032), a deny path, " +
		"a path outside the checkout, and any claim past the job's cap: its max_claims, or jobs.max_claims in magus.yaml (default 10) when it names none, which is also the most a job may name.A write no proof covers stays lease-write. " +
		"Every message is rendered by magus from the row and the tree; no model is asked.",
}

var ruleDocWholeTree = types.RuleDoc{
	Name:    string(denyRuleWholeTree),
	Catches: "a whole-tree VCS reset, checkout, restore or clean, which cannot be undone",
	Why: "These destroy uncommitted and untracked work across the WHOLE tree, including a concurrent session's, and nothing recorded anywhere can give it back. " +
		"It is the one category where an over-eager refusal is the safe direction, which is why an unparsable line falls back to the pattern rather than passing. " +
		"Verify in place instead: no magus run needs a clean tree. " +
		"git's own help passes, because git documents that it prints usage without running: `git stash --help`, `git reset -h`, `git help stash`. It has to be the whole line, with nothing between the verb and the flag, so `git reset --hard --help`, `git -c ... stash --help`, a `VAR=value` prefix, `sh -c` or a pipe are judged as work.",
}

var ruleDocWorkerCheckOnly = types.RuleDoc{
	Name:    string(denyRuleWorkerCheckOnly),
	Catches: "a bound worker running other than its check or a writer of its write paths, or writing past them",
	Why: "A worker's row names one check, and the checkout's integrator runs every other target serially, in its own tree, after the units land. " +
		"The integrator is a role, never a check: the subagent spawned `<parent>/integrate <job>` whose row was taken in the checkout the call runs in builds ./magus, regenerates and gates there, whatever its row's check names. A row whose check is the gate is refused it like any worker, since a job's check is never the gate. The root holds no spawn title, so it never integrates, and one build at a time per checkout is the project lock's: a second run of a project the checkout is already running is refused, naming the run holding it. " +
		"Two workers running the same target at once from two worktrees double the load and prove nothing the integrator's one run does not: the cache replays a run that has landed and never two in flight, and two trees share no key. " +
		"Allowed under a live lease: the row's check, with or without a charm and forwarded args; a `magus run` of a target that declares an output, or a formatter's update (ctx.writesFiles with editsExistingSource, from a target whose every op takes forwarded files through path_scope; another update target, a codemod say, runs only as the check), among the row's write paths, read from the workspace's own declarations (a `-generate` name or a charm stands in when the workspace cannot load); any target read-only, with --no-default-charms and no rw charm, over projects holding the row's write or read paths or named by its checks; and every other verb, and every run that only reports (--plan, --dry-run, --graph). " +
		"A `magus run` whose target names the rw charm, the check included, is held to the write paths as well: it passes only when every glob that target declares writing (ctx.writesFiles, with or without editsExistingSource), and every file each target its ctx.needs chain reaches in the same project declares modifying, lies inside them. A needed step's outputs and another project's steps build what the run consumes, and are not counted. A target whose chain declares no write passes, since nothing says what it touches, so a formatter declares the files it rewrites. A target declaring no output, handed only existing files its update globs match, is held to those files when every op it calls maps them through path_scope and no target it needs declares an update, so `format:rw . -- a.go` passes where `a.go` is a write path. Otherwise it is held to its globs: an op without path_scope keeps its sources walk, and a forwarded file it ignores formats nothing. The refusal names the globs and a narrowed run when every op the target calls maps a forwarded file to its operands through path_scope and no target it needs rewrites: the files it was forwarded that the write paths cover, or with none forwarded the write-path files its update globs match. An op without path_scope keeps its sources walk, and its tool may drop a forwarded file, so otherwise the refusal names the same run with neither the charm nor the default charms, and says why no narrowed run exists. A run the workspace's default_charms give rw is judged the same way, unless it passes --no-default-charms. " +
		"A spell op run on its own under the rw charm (`markdown::dprint:rw`, or a target no magusfile it selects exports) is refused even when the check composes it: an op declares no writes, so it would always pass and what it rewrites shows only after the write, as MGS3001. The refusal names the magusfile target that calls the op, whose declarations are judged, or the run without the charm when none does. An op whose spell declares no rw charm runs unpatched under default_charms [rw] and passes. " +
		"The exception is an op whose path_scope maps a forwarded file to its operands, since the runner then hands the tool those operands in place of its sources walk: `go::go-fmt:rw . -- a.go` rewrites a.go alone. Such a run passes when every forwarded arg is an existing file the op's path_scope_files take, in every project it selects, and every operand it maps to lies inside the write paths and outside the deny paths; it is refused naming each operand that does not. A flag, a directory, a missing file or one the op takes no operand for leaves the walk in place, so that run is refused as an op. " +
		"A run regenerating an output another declared or running lease holds is refused, so the two never overwrite each other's copy; a lease that filed its result holds no output. The refusal names `magus job reap` for a holder below the caller, and otherwise the root of the holder's job tree, for which it files one attention row. " +
		"`magus affected` is never the check, since it takes its projects from the diff. Rebuilding magus's own binary (`go-build .`, the target whose relinks policy names it) is refused too: there is one binary per base, the integrator builds it and a copy is placed in the worker's checkout. That holds in a checkout the caller's job owns too: the root's hook runs only a ./magus a live job row pins, so a worker's build would judge nothing. An unbound caller, the checkout's integrator and a row declaring no check are untouched. " +
		"The same rule grades a spawn prompt naming a live row (by `magus.lease=`, `job exec` or its JOB ID line): a prompt telling that worker to run another target is refused under spawn-command, quoting the line, before any worker exists. " +
		"A run it lets through is still refused unless it carries `--budget-wait 0`, since a claim otherwise queues for the budget's 30m default and a worker never waits: the refusal names the check with the flag. " +
		"A continuation to a worker already bound to a live row is not graded against the row: that worker's own runs are.",
}

var ruleDocWorkerBackgroundRun = types.RuleDoc{
	Name:    string(denyRuleWorkerBackgroundRun),
	Catches: "a bound worker running a magus target in the background",
	Why: "A worker that backgrounds its check ends its turn with the run pending and parks there: nothing reports the result to the session that spawned it, and the background tasks pile up. " +
		"It fires when the wiring reports that the host runs the call in the background, for a `magus run` or `magus affected` by a worker under a live lease that does not integrate the checkout. A run that only reports (--plan, --dry-run, --graph, --help) passes. " +
		"A wiring that does not report how the host runs a call leaves it silent, and so does a pre-authorized next, since the host's choice is the call's and not the line's. " +
		"The answer is a foreground call with a timeout that covers the run; check-timeout names one from the target's last real run, and a check longer than the host's foreground maximum runs under `magus job exec --timeout`, which this rule passes in the background: its completion notice is the wait, and background-left does not refuse the stop while it runs.",
}

var ruleDocWorktreeRemove = types.RuleDoc{
	Name:    string(denyRuleWorktreeRemove),
	Catches: "removing a worktree magus cannot prove holds nothing that would be lost",
	Why: "A worktree may be where another session is working right now, and what it holds may exist nowhere else. " +
		"`git worktree remove` passes only when every condition holds: the path is a linked worktree of this repository (per `git worktree list`), not the main one and not the checkout the session runs in; " +
		"it has no modified, staged or untracked files (ignored files do not count); " +
		"every commit its HEAD carries is on a remote-tracking ref or the base branch, or every path those commits changed reads the same in the HEAD of the session's own checkout, so a cherry-pick under a new id counts, whatever state the job taken in it ended in; " +
		"no live job was taken in it, and an exited one serves `magus job reap <id>`; " +
		"and it is not locked, unless the session is the root and spawned that worktree's worker for a job that ended pass or fail, as its own spawn record shows. " +
		"That lock is the one thing `-f -f` reaches past, and a plain removal of such a worktree is served the `git worktree remove -f -f <path>` line; a `magus checkout` lock never is. " +
		"`git worktree unlock` is judged by the same conditions but the lock, since an unlocked worktree has nothing else stopping its removal. " +
		"The refusal names each failed condition and the command that inspects it, and `--force` changes nothing else. " +
		"Removal cannot be undone, so a fact that cannot be read refuses too: an unreadable job store, a line that does not parse, a path that is not a literal word, a removal inside a conditional or behind a wrapper. " +
		"`git worktree prune` passes, since it only clears records of directories already gone, and `git worktree remove --help` and `-h`, alone on the line, print usage and pass. " +
		"`jj workspace forget` stays refused: the jj driver cannot yet report a workspace's registration or which of its commits are published, so nothing proves a forget loses nothing.",
}

var ruleDocReadNavigation = types.RuleDoc{
	Name:    string(denyRuleReadNavigation),
	Catches: "a whole read of a Go, Buzz or Markdown file past the workspace's line limit",
	Why: "The deny carries the file's declarations or headings with their lines, and the command that prints one of them, so the refused read costs nothing. " +
		"The map is parsed from the file itself, so a stale index still gets one: where the index vouches for every name, `magus refs <name> --source` prints one checked against it and the graph lists the map; where it does not, and for Buzz, which nothing indexes for refs, `sed -n <first>,<last>p <file>` prints one by its lines. " +
		"A Go declaration spans its doc comment to its closing brace, each member of a grouped var, const or type is its own entry, and a method is named `Type.Method`. A Buzz entry is a top-level fun, test, object or enum, from its doc comment to the line before the next statement. " +
		"Every file a `cat` or `nl` prints is judged, so `cat a.go b.go` is refused for whichever mapped file is over the threshold. A host's read tool is restated as the same line (`cat <file>`, or `sed -n` over its offset and limit, a limit over 300 counting as whole) and judged the same way. " +
		"The size worth flagging is the rule's `lines` setting, which a workspace sets: the binary ships no number for it. " +
		"A whole read of the generated workspace MAGUS.md alone advises once per session to use the live routing view. The file reaches the reader unchanged. " +
		"Otherwise silent on a short file, TypeScript (no parser here), SKILL.md, AGENTS.md and a host's own instruction file (written to be read whole), a generated output, a path outside the workspace, a file that does not parse, and a read feeding a pipe or redirect. " +
		"It refuses each caller once per file: the same caller asking for the same file again has the map in hand and chose the whole read, so that read passes.",
}

var ruleDocSleepPoll = types.RuleDoc{
	Name:    string(denyRuleSleepPoll),
	Catches: "a sleep before a status read, a call that only sleeps, or a wait on or retry into a full budget",
	Why: "Both are a wait whose loop is the caller's own next call. A sleep of ten seconds or more followed on the same line by a status read (`kill -0`, the process table, `magus server status` or a job row, a pull request's checks, a CI run) looks once and leaves the next look to the next call. " +
		"A call whose only work is sleeping, printing and reading a file once (`sleep 300; echo tick`, `sleep 120 && tail -5 out.log`, a `for` loop of sleeps and echoes) is a timer: its notice says only that time passed, where the work's own backgrounded call is announced with its result. " +
		"Backgrounded it is refused at any length; in the foreground from ten seconds, since a foreground sleep past the tool timeout is moved to the background and becomes one. A shorter foreground sleep is a settle, and a line that also builds, tests or runs a script is work. " +
		"A watch (`--watch`) is not a status read, and a loop is busy-wait's. " +
		"A sleep before one target run is served that run the way busy-wait serves it, under `magus job exec --timeout` with the same bound. " +
		"A worker waiting on its own check has one wait, the one busy-wait names: the check backgrounded as `magus job exec --timeout <d> -- <command>`, whose completion notice resumes it after it stops. " +
		"A worker (a session whose lease is a child row or a subagent's) waits for the build budget only inside the run that spends it: a magus claim waits in the broker's queue for budget_wait, 30m by default (`--budget-wait`, `MAGUS_BUDGET_WAIT` or `budget_wait` in `magus.yaml`), so a worker's check runs with `--budget-wait 0` and is refused at once. A status `--watch`, a status read beside a sleep or inside a watcher, a wait on a holder's pid, or a magus run after a sleep of ten seconds or more is refused. " +
		"A worker whose check was refused commits, files the check owed `no seat`, and stops; a spawn or `magus job fork` into a full budget tells the orchestrator how full the budget is and which run has held it longest. " +
		"A `magus run` or `magus affected` whose argv matches one this checkout's run log recorded refused with MGS3009 or MGS3053 in the last 60 seconds is the same poll with no sleep at all. After MGS3009 the run already waited as long as budget_wait allows, so it is refused with freeing a holder as the next line, or for a worker with the owed filing. After MGS3053 no seat clears it, so it is refused with freeing memory as the next line, or for a job with freeing memory if it integrates and the owed filing otherwise. " +
		"Only run logs written inside the minute are opened. " +
		"It compares argv exactly, so the same run with a flag added, removed or reordered is a different command. " +
		"It cannot tell a one-off settle before a single check from the tenth look of a poll; the served watch answers both. " +
		"`caffeinate -t`, `read -t`, `timeout N sleep` and a perl, python, ruby or node one-liner that sleeps count as sleeps.",
}

var ruleDocReadPaging = types.RuleDoc{
	Name:    string(denyRuleReadPaging),
	Catches: "a mapped file read window by window, past two windows of it",
	Why: "read-navigation refuses a whole read and serves the file's map; paging through the file instead spends the same lines over several calls. " +
		"Each caller's windows of each Go, Buzz or Markdown file are counted, and the third distinct one is refused with the map. " +
		"A window inside one declaration or heading is a targeted read and never counts, nor does a repeat of a window already read, a whole read, or a file short enough for read-navigation to pass whole. " +
		"The refusal names one concrete declaration or heading to read, the one holding the refused window's first line or the next one down, as the `sed -n` span or the `refs` command that prints it. Reading that span is a declaration read, so the suggested window never counts as a page; a window one line either side of a declaration (the Read tool's offset and limit land one off) counts as inside it. " +
		"It cannot tell a walk through the file from reads of three spans that each cross a declaration's edge.",
}

var ruleDocHeredocWrite = types.RuleDoc{
	Name:    string(denyRuleHeredocWrite),
	Catches: "a here-document written to a file, judged as the file write it is",
	Why: "`cat > f.go <<'EOF'` and `tee f.go <<'EOF'` write a file the way a host's write tool does, so the body is judged as that write: the comment, lease and workspace write rules hold on either channel. " +
		"A refused write refuses the line under this name, with the write rule's own in brackets, and advice about the write rides the line. " +
		"Only a literal body is judged: one that expands a parameter or runs a substitution is text nobody can read before it runs. A target in /dev, a stderr redirect and a heredoc feeding a command's stdin are not writes. " +
		"It cannot tell a scratch file the same line deletes from a file meant to stay.",
}

var ruleDocCopyWrite = types.RuleDoc{
	Name:    string(denyRuleCopyWrite),
	Catches: "a file copied into the workspace from outside it, judged as the file write it is",
	Why: "`cp`, `mv` and `install` from a scratch file into the workspace write that file's bytes the way a host's write tool does, so the source is read and judged as that write: the comment, lease and workspace write rules hold on either channel. " +
		"A refused write refuses the line under this name, with the write rule's own in brackets. A source over 1 MiB, or one that cannot be read, is refused, since its bytes cannot be judged; a binary source is judged by its destination alone. " +
		"A source already inside the workspace met the write rules on its way in and is not read again. It cannot read a source a variable or substitution names.",
}

var ruleDocBuzzSpawn = types.RuleDoc{
	Name:    string(denyRuleBuzzSpawn),
	Catches: "a command an agent's Buzz program starts that would be refused typed",
	Why: "`proc\\exec`, `proc\\shell`, `magus\\cmd`, `vcs\\cmd` and `os\\execute` start a command the line never spells, so each one spelled from literals is judged as the typed call it would be, by every rule a typed line meets. " +
		"The program is read from its parse, so an aliased, flat or selective import and a constant argument are read as what they bind. " +
		"Programs read are the line's inline ones and the scripts it runs that no commit reviewed: one outside the workspace, or one inside it that is untracked or changed. " +
		"It advises by default; a workspace that sets it to deny refuses the line under this name, with the typed rule's own in brackets. " +
		"It cannot read a command computed at run time, which agent-authoring refuses, nor what a spawned program itself starts.",
}

var ruleDocHooksOff = types.RuleDoc{
	Name:    string(denyRuleHooksOff),
	Catches: "a git call with the repository's hooks switched off",
	Why: "Hooks are the checks a repository puts in front of a commit or push, and `--no-verify`, `git commit -n` and `-c core.hooksPath=/dev/null` (or an empty path) skip every one of them. " +
		"A hooks path naming a directory is a different set of hooks rather than none, so it passes; `-n` counts only on commit, where it means `--no-verify`. " +
		"It cannot tell a repository with no hooks installed, where the flag skips nothing, from one where it skips them all.",
}

var ruleDocSpawnPlainCommands = types.RuleDoc{
	Name:    string(denyRuleBriefPlainCommands),
	Catches: "a spawn prompt for an isolated worker that teaches a substitution, a loop or an exec",
	Why: "A host that runs a worker in a worktree of its own refuses each command it cannot prove stays inside that worktree, and a substitution, a loop or an exec is one it cannot. " +
		"A worker writes its commands the way its spawn prompt shows them, so a spawn into its own worktree must not show a command of those shapes. " +
		"A prompt need not say how to write commands: the host's refusal teaches that. A spawn into a shared checkout passes.",
}

var ruleDocUnjudgedStep = types.RuleDoc{
	Name:    string(denyRuleUnjudgedStep),
	Catches: "a step nothing declares: a tool call whose input no rule reads, or a step of an undeclared kind",
	Why: "Every harness wires every tool to the guard, which judges a call by the shape of its input: a command line, a file path read or written, a search, a spawn's prompt, a skill load. " +
		"A tool whose input has none of those shapes, and which the host's tool rows do not list, could do whatever a rule exists to stop with no rule seeing it; a tool the rows list as touching nothing (a todo list, a plan, a web lookup) passes. " +
		"The harness spell declares the rows (mgs_listTools) and `magus agent harness install` writes them, one file per capability with one tool name per line; with no rows to read, no tool is known and the refusal names that install. " +
		"An unknown host tool advises the unleased main session, so it can investigate missing harness capabilities. A delegated agent or leased caller is denied by default. " +
		"A tool row supplies the missing capability. A workspace that accepts unjudged tools for workers sets it to advise. A finished call is never named. " +
		"A program judging its agent's steps through magus.Judge declares each kind with magus.WithStepSpecs, and a step no spec covers is refused under this rule too.",
}

var ruleDocStepInput = types.RuleDoc{
	Name:    string(denyRuleStepInput),
	Catches: "a judged step whose input fails its row's schema, or holds the wrong type where the row points",
	Why: "A program that judges its agent's steps through magus.Judge declares each kind once, with JSON Pointers to the command and paths the built-in rules read and an optional JSON Schema for the input. " +
		"A rule that reads a malformed input reads a guess, so the step is refused before any rule runs, and the reason names the schema path or the pointer. " +
		"The agent can correct its input, so it is a deny rather than an error.",
}

var ruleDocMonitorDuplicate = types.RuleDoc{
	Name:    string(denyRuleMonitorDuplicate),
	Catches: "a second live watcher on one subject, or one on work the agent backgrounded itself",
	Why: "A watcher is a host tool that runs a command in the background and wakes the agent on each line it prints, and again when it expires. " +
		"Its subject is what its command reads: a process pattern, a pid, a file, a job, the project lock, a CI run; a command naming none is its own subject. " +
		"A second watcher while the first is live wakes the agent twice per event; one on a host task capture, or on the process of a command this agent backgrounded, repeats the notice the host already gives. " +
		"A backgrounded call that watches without end (`magus server status --watch`, `tail -f`, `watch`) is judged the same way, and a leased worker is refused one outright, since its waits are its own runs. " +
		"Re-arming a watcher that expired passes. It cannot tell a process pattern that also matches someone else's run from one matching only the agent's own.",
}

var ruleDocMonitorPile = types.RuleDoc{
	Name:    string(denyRuleMonitorPile),
	Catches: "an agent arming a waiter while several of its own are already live",
	Why: "Every live waiter, a watcher, a backgrounded sleep or an endless backgrounded watch, wakes its agent on its own schedule, and the ones still armed after the work ends wake a finished agent until they expire. " +
		"The third live waiter of one agent is advised against and the fifth refused. " +
		"A waiter counts from when it is armed until its own timeout, so it cannot tell a watcher whose command already exited from one still running.",
}

var ruleDocSpawnWaiter = types.RuleDoc{
	Name:    string(denyRuleSpawnWaiter),
	Catches: "a spawn whose child exists to wait on, poll or watch other work",
	Why: "A host tells a parent when each child ends, and a root waits on a job with `magus job reap`, so an agent spawned to wait spends a context on a notice that already comes. " +
		"It reads only the title and the opening of the brief: one that opens on wait, poll, monitor, watch or babysit, or says to wait for, on or until an agent, worker or job. " +
		"It cannot tell a brief opening on a feature named for watching (\"Monitor endpoint: add a route\") from one whose child only waits.",
}

var ruleDocSpawnDuplicate = types.RuleDoc{
	Name:    string(denyRuleSpawnDuplicate),
	Catches: "a spawn for a job that already has a worker",
	Why: "A spawn titled `<parent>/<role> <job>` hands that job to its child. When an earlier spawn in this session was already attributed to that job and its row is still declared or running, a second worker would write the same paths from a second context. " +
		"Continue the worker with a message instead, or stop it first. " +
		"A running row alone does not fire it, since a row stays running after its worker dies; another session's worker is not this rule's to see. " +
		"It cannot tell this session's worker that died from one still alive.",
}

var ruleDocCaptureFilter = types.RuleDoc{
	Name:    string(advisoryCaptureFilter),
	Catches: "a filter over a run capture or log, which cuts the failure block apart",
	Why: "A failure prints five lines together: the target, the cause, an output ref, the command that reads that ref, and the command to reproduce it. " +
		"A filter keeps the one line it matched and drops the rest, so `grep 'cause:'` keeps the symptom and discards the ref that reads the whole log two lines below it. " +
		"A range print (`sed -n '1,200p'`) is a filter too: it cuts by POSITION, and the block sits wherever the run left it. " +
		"The better route is an output contract up front, `-o jsonl --tee <file>`, queried with `jq`. " +
		"It denies by default and names `magus query output <ref>`, which reads the whole log the filter was cutting, and `magus query invocation <inv>`, which reads the whole run. A workspace whose readers need such searches sets it to advise. " +
		"It fires only on a file a filter READS: a host task capture (`tasks/<id>.output`) or a run log (`.magus/logs/<hex>.log`). A pattern shaped like one, such as `grep 'global\\.output' cmd/`, is not a capture.",
}

var ruleDocCheckpointState = types.RuleDoc{
	Name:    string(advisoryCheckpointState),
	Catches: "a command reaching for a tree's identity, which a revision alone cannot give",
}

var ruleDocCheckTimeout = types.RuleDoc{
	Name:    string(advisoryCheckTimeout),
	Catches: "a bound worker's magus run whose timeout is shorter than the target's last real run allows for",
	Why: "A call the host times out moves to the background, and a worker that then ends its turn parks until the run ends, with nobody told the result. " +
		"The duration is the newest run of that target and project that really ran, from the newest invocations in the repository's session store; a replay or a run refused before it started does not count. " +
		"It names a timeout of half again that duration, rounded up to a minute and capped at the host's foreground maximum. When the run needs longer than the maximum it names the same run under `magus job exec --timeout`, to run in the background and wait on by its completion notice. " +
		"It reads the host's foreground default and maximum from the wiring, which declares them, and the call's own timeout, and is silent when either limit is undeclared, when the target has no recorded run, and for anyone but a worker under a live lease that does not integrate the checkout. " +
		"Held to one firing per target per session, refusing included: after it a rerun of the same target, narrowed or not, goes through.",
}

var ruleDocDependencyInstall = types.RuleDoc{
	Name:    string(advisoryDependencyInstall),
	Catches: "a raw package install that the cached install target already runs",
}

var ruleDocDependencyUpdate = types.RuleDoc{
	Name:    string(advisoryDependencyUpdate),
	Catches: "a raw dependency update outside a target's update charm",
}

var ruleDocEchoOnSuccess = types.RuleDoc{
	Name:    string(advisoryEchoOnSuccess),
	Catches: "an `&& echo` that restates what the exit status already says",
}

var ruleDocLeaseState = types.RuleDoc{
	Name:    string(advisoryLeaseState),
	Catches: "a leased write on a diverged base, re-entered path or bad pattern; a continue to a returned job",
}

var ruleDocTimedMagus = types.RuleDoc{
	Name:    string(advisoryTimedMagus),
	Catches: "`time` around a silent magus run, which already reports its own durations",
}

var ruleDocReadSymbol = types.RuleDoc{
	Name:    string(advisoryReadSymbol),
	Catches: "a bounded read inside one indexed declaration, which refs --source prints checked",
	Why:     "Silent inside a method: refs resolves bare names, so its command would print every method of that name.",
}

var ruleDocSpawnUnplaced = types.RuleDoc{
	Name:    string(advisorySpawnUnplaced),
	Catches: "a subagent's first call that no waiting spawn names, which then runs under no lease",
	Why:     "Advice, not a refusal: the caller may be no worker at all, and spawns wait for their child up to two minutes.",
}

var ruleDocSpawnUnisolatedRow = types.RuleDoc{
	Name:    string(denyRuleSpawnUnisolatedRow),
	Catches: "an isolated spawn for a writing job whose fork made its checkout",
	Why: "`magus job exec` takes a job whose fork made a checkout there and nowhere else, so a worker the host isolates in a fresh checkout cannot take it, and the host refuses its edits in the made checkout. " +
		"Host isolation is how a writing job gets a checkout of its own: a job with none, or with one its fork adopted, adopts the host's checkout at exec, so its spawn passes. " +
		"Read-only jobs and spawns without isolation pass.",
}

var ruleDocSpawnUnvalidated = types.RuleDoc{
	Name:    string(denyRuleSpawnUnvalidated),
	Catches: "a spawn for a job whose record was never validated",
	Why: "A spawn titled `<parent>/<role> <job>` hands that job to its child, and `magus job fork` and `magus job apply` are the doors that validate a record whole and stamp the row. " +
		"A row with no stamp skipped that check, so its problems would surface in the worker, after the work began. " +
		"A title naming no live row is spawn-unplaced's, not this rule's. " +
		"It cannot tell a row an older magus wrote, before rows were stamped, from one a test or a catalog seeded straight into the store: both carry no stamp, and both are re-validated by applying the record again.",
}

var ruleDocSpawnWarmWorker = types.RuleDoc{
	Name:    string(denyRuleSpawnWarmWorker),
	Catches: "a fresh spawn for follow-up work while the worker that wrote the code is still warm",
	Why: "Within the prompt-cache TTL a resumed worker re-reads its context at the cache-read price and has already paid its orientation, so it costs no more than a fresh agent, which pays the prefix and the orientation again. " +
		"Context size is not cost: a large context read from cache is cheaper than a small one written fresh. " +
		"A spawn whose job names an ended job in `follows`, or shares its write paths, is refused while that job's worker is warm, naming the agent to continue and the TTL left. " +
		"It passes once the TTL has passed, when the warm worker's context is near its model's long-context price step, or when the job record names a new worker in agent.worker. " +
		"It sees only the workers this session spawned, and measures warmth from the worker's last call, or from its job's last write when magus never saw one.",
}

var ruleDocReleaseRequested = types.RuleDoc{
	Name:    string(advisoryReleaseRequested),
	Catches: "a job holding write paths another fork was refused for, with a release request open",
	Why: "A fork refused for a file a live job holds (MGS3032, MGS3036, MGS3046) files a request on that job's row and in the attention queue, naming the write paths its diff has not touched. " +
		"The holder is told once a lease, on its own calls and never on a deny, which fork wanted what and the `magus job apply -f <record>` that narrows it. " +
		"It reads the row, never a diff or the session store, and a session with no lease never sees it. Narrowing past the file or disposing of the request silences it.",
}

var ruleDocFocus = types.RuleDoc{
	Name:    string(advisoryFocus),
	Catches: "a read or write outside the paths the running job declared",
}

var ruleDocVerifyRepeat = types.RuleDoc{
	Name:    string(advisoryVerifyRepeat),
	Catches: "the gate run again over a tree its last verdict already covers, red or green",
	Why: "From the third gate run inside two hours, the run is refused when the newest verdict the branch recorded passed and no file that differs from that verdict's commit was written after it: such a gate can only pass again. " +
		"When that newest verdict failed, the next gate over the same tree is refused at once, naming each failing target and its narrow `magus run`, until each of them passes on its own or a file changes: such a gate can only fail again on the same targets. " +
		"Short of that, the rule states what the gate has cost so far and the command that sizes the risk, once per session, and refuses nothing. " +
		"A run log, a session store or version control it cannot read refuses nothing.",
}

var ruleDocGeneratedWrite = types.RuleDoc{
	Name:    string(advisoryGeneratedWrite),
	Catches: "a hand edit to a declared output, which the next run overwrites",
}

var ruleDocGraphPipe = types.RuleDoc{
	Name:    string(advisoryGraphPipe),
	Catches: "a read-only graph verb piped into a text filter, when magus projects the record itself",
	Why: "The same answer output-pipe gives: `-o name` for ids, `-o json` for the whole record, `-o template='{{.field}}'` for one field. " +
		"It is its own rule on `refs`, `query`, `explain` and `describe` because they change nothing and their pipe loses no failure, so a workspace whose readers go back to `grep -rn` when refused can set this one to advise and keep output-pipe denying.",
}

var ruleDocGraphStale = types.RuleDoc{
	Name:    string(advisoryGraphStale),
	Catches: "a graph read, or a graph-backed deny, while the graph describes another tree",
	Why: "symbol-search, grep-reader and search-translation deny in favor of a graph answer, so they first ask whether the graph describes the tree on disk: no merge, rebase, cherry-pick or revert underway, read through the workspace's version control, and a guard index built at the current revision. " +
		"When either fails the search runs, and this names why and `magus graph build`, to run once the operation is finished: a rebuild mid-rebase would describe a tree about to change. " +
		"An index that records another revision is stale for every kind, so after a history rewrite the next lookup waits for a rebuild rather than trusting it.",
}

var ruleDocHookWiring = types.RuleDoc{
	Name:    string(advisoryHookWiring),
	Catches: "a write to the host wiring that decides whether these rules run at all",
}

var ruleDocInstalledSkill = types.RuleDoc{
	Name:    string(advisoryInstalledSkill),
	Catches: "a write to an installed skill copy, which re-installing discards",
}

var ruleDocLeaseInvalid = types.RuleDoc{
	Name:    string(advisoryLeaseInvalid),
	Catches: "a call naming a lease this workspace's job store does not declare",
}

var ruleDocLeaseTerminal = types.RuleDoc{
	Name:    string(advisoryLeaseTerminal),
	Catches: "a call naming a lease whose row has already finished",
}

var ruleDocLeasedPath = types.RuleDoc{
	Name:    string(advisoryLeasedPath),
	Catches: "a write into paths a running lease owns, by a caller that names no lease",
	Why: "The writer is either that lease, not saying so, or someone about to collide with whoever took it, a person or not; magus cannot tell which, so it advises rather than refuses, and says where the job was taken. " +
		"It speaks once per session per lease: repeating it on every write would tell the writer nothing the first did not.",
}

var ruleDocInstructionWrite = types.RuleDoc{
	Name:    string(advisoryInstruction),
	Catches: "a write to a cross-host instruction file, which every session loads whole",
	Why: "A cross-host instruction file is read in full at the start of every session on every host, so a sentence there costs context forever. " +
		"A rule the guard already refuses or doctor already reports is restated context: delete it the moment the tool starts saying it.",
}

var ruleDocNewFile = types.RuleDoc{
	Name:    string(advisoryNewFile),
	Catches: "a new file in a directory whose naming has settled",
}

var ruleDocNewSourceDir = types.RuleDoc{
	Name:    string(advisoryNewSourceDir),
	Catches: "a new file that opens a directory, which is a boundary rather than a file",
}

var ruleDocPrecedentSearch = types.RuleDoc{
	Name:    string(advisoryPrecedent),
	Catches: "a hunt for one distinctive name, which refs answers with verified sites",
	Why: "A precedent hunt is a search for one distinctive name, and it is the search the graph answers best: refs lists verified sites, so you land on working code instead of assembling it from grep hits. " +
		"In a workspace with no symbol index yet it advises once and stays quiet after: a repeat saying the index is still missing changes nothing.",
}

var ruleDocSpawnNestedWaiter = types.RuleDoc{
	Name:    string(advisorySpawnNestedWaiter),
	Catches: "a subagent spawning a helper whose title or brief opening speaks of waiting or watching",
	Why: "Waiting belongs to whoever spawned the work: the host tells a parent when its child ends. A worker handing that to a helper of its own stacks a third context on a notice two already get. " +
		"A worker spawning a child to build a watch feature reads the same and rewords its title; a workspace where that is common sets the rule to advise, which says it once a session.",
}

var ruleDocPushGate = types.RuleDoc{
	Name:    string(advisoryPushGate),
	Catches: "a push or `gh pr create` the run log cannot prove ungated; names the gate",
}

var ruleDocRegenSource = types.RuleDoc{
	Name:    string(advisoryRegenSource),
	Catches: "a hand edit to a file a target regenerates",
}

var ruleDocRevertClassify = types.RuleDoc{
	Name:    string(advisoryRevertClassify),
	Catches: "a revert that has not classified what it is reverting",
	Why: "Reverting regenerated output is the wrong default. An agent that did not hand-edit a `gen/` file concludes it is not \"its\" change and discards it, but a generate target rewriting its declared outputs is the system working, and those outputs belong in the same commit as the source that moved them. " +
		"The honest test is whether the SOURCE changed, not whether anyone typed into the output. Revert only when regenerating reproduces the same diff with the target's declared inputs unchanged; that drift is environmental and worth reporting rather than discarding.",
}

var ruleDocScopeDrift = types.RuleDoc{
	Name:    string(advisoryScopeDrift),
	Catches: "a write into a project this session has no dependency edge to",
}

var ruleDocSkillSource = types.RuleDoc{
	Name:    string(advisorySkillSource),
	Catches: "a write to an installed skill copy rather than to its source",
}

var ruleDocSourceRead = types.RuleDoc{
	Name:    string(advisorySourceRead),
	Catches: "an unbounded source read the symbol index has already answered",
}

var ruleDocSplitRun = types.RuleDoc{
	Name:    string(advisorySplitRun),
	Catches: "the same target run again on a different project set, as a separate call",
	Why: "`magus run` and `magus affected` take one target and many projects, so the same target run twice on two project sets is usually one call typed as two: `magus run lint . docs` covers what `magus run lint .` and `magus run lint docs` would otherwise cost as two workspace loads. " +
		"It compares the session's last magus run/affected invocation against this one: same target, same charms, a different project set, inside a ten-minute window. The one-line shape (`magus run lint . && magus run lint docs`) is chained-run's, which refuses it and names the combined call. " +
		"Charms count as part of the target identity, so `lint` and `lint:rw` are never combined into one call. Held to one firing per session.",
}

var ruleDocSharedCheckout = types.RuleDoc{
	Name:    string(advisorySharedCheckout),
	Catches: "a spawn into a checkout a live job already holds and writes",
	Why: "Two workers in one checkout share every file in it, and the pair nobody survives is a magusfile, magus.yaml or spell source: half-saved, it stops the workspace loading for everybody there at once. " +
		"It fires on the spawn, the one moment the choice between one checkout and two is still free to make. " +
		"Prove the write paths disjoint with `magus describe file`, or give the new worker its own worktree, which is the answer whenever the write paths touch workspace configuration.",
}

var ruleDocStageClassify = types.RuleDoc{
	Name:    string(advisoryStageClassify),
	Catches: "staging without classifying, when generated and source differ",
}

var ruleDocUnleasedWrite = types.RuleDoc{
	Name:    string(advisoryUnleasedWrite),
	Catches: "a write magus cannot attribute while a fleet is running",
}

var ruleDocSessionRuleAbsent = types.RuleDoc{
	Name:    string(advisorySessionRuleAbsent),
	Catches: "a call into another repository when no rule of this workspace follows the session there",
	Why: "That repository's rules judge the call, and this workspace's `magus\\guard.command` and `magus\\guard.write` do not. A rule about who may act belongs in `magus\\guard.session`, which is asked about every call. " +
		"It is said once per session.",
}

var ruleDocWorkspaceCommandFailed = types.RuleDoc{
	Name:    string(advisoryCommandRuleFailed),
	Catches: "a command the workspace's rule could not judge, so only the built-in rules graded it",
	Why: "A workspace command rule that fails to load or errors judges nothing, and a command reaching a verdict without it must say so rather than read as fully judged. " +
		"Every notice names each failing side and its error, in full, and says what applied. " +
		"It stands alone only when the built-in rules passed the command; on any other verdict the note is appended to that verdict. " +
		"Standing alone, it is said in full on every call; nothing holds it to one firing." +
		"A workspace cannot set it: magus\\guard.builtins refuses the name, since the notice is how the workspace learns its own rule judged nothing.",
}

var ruleDocWorkspaceWriteFailed = types.RuleDoc{
	Name:    string(advisoryWriteRuleFailed),
	Catches: "a file write the workspace's rule could not judge, so only the built-in rules graded it",
	Why: "A workspace write rule that fails to load or errors judges nothing, and a write reaching a verdict without it must say so rather than read as fully judged. " +
		"Every notice names each failing side and its error, in full, and says what applied. " +
		"It stands alone only when the built-in rules passed the write; on any other verdict the note is appended to that verdict. " +
		"A workspace cannot set it: magus\\guard.builtins refuses the name, since the notice is how the workspace learns its own rule judged nothing.",
}

var ruleDocWorkspaceSpawnFailed = types.RuleDoc{
	Name:    string(advisorySpawnRuleFailed),
	Catches: "a spawn the workspace's rule could not judge, so only the built-in rules graded it",
	Why: "A workspace spawn rule that fails to load or errors judges nothing, and a spawn or continuation reaching a verdict without it must say so rather than read as fully judged. " +
		"Every notice names each failing side and its error, in full, and says what applied. " +
		"It stands alone only when the built-in rules passed the call; on any other verdict the note is appended to that verdict. " +
		"A workspace cannot set it: magus\\guard.builtins refuses the name, since the notice is how the workspace learns its own rule judged nothing.",
}

var ruleDocGuardUnfinished = types.RuleDoc{
	Name:    string(advisoryUnfinished),
	Catches: "guard checks that never finished, so no rule judged their calls",
	Why: "A host stops waiting on a hook that has not answered within its hook timeout, with no trail row and no word to the agent. " +
		"So a check that has not answered within the guard's own budget, 7s against the host's 10s, stops waiting on its rules and answers unjudged: " +
		"a call that changes state is denied, to be retried, and one that only reads runs with a note saying no rule judged it. The trail records the check as lapsed. " +
		"A lapse deny is told in full every time; it is retried, never a standing refusal. " +
		"Past two such checks in a row in a session, a call that changes state runs too, with a notice, until a check finishes in time; a guard always late would otherwise refuse every edit and spawn. " +
		"A lapse never degrades a push, a run of a person-only target or of a target whose policy did not read in time, a bound worker's command, or a subagent's call reaching a live job's checkout. " +
		"The built-in rules that read only the call still judge it through a lapse, the ledger's among them. " +
		"Each check leaves a mark when it starts, before the workspace's rules load, and removes it when it answers while the host still waits. " +
		"The host stopped waiting when the hook process it started is gone, or past the hook timeout the host's harness declares in mgs_getLimits; a host whose harness declares none is not taken to have given up on a slow check. " +
		"The next check in the session reports and clears every mark whose process ended without removing it, and every one still running past the declared timeout. " +
		"It stands alone only when the rules passed the call; on any other verdict the note is appended to that verdict. " +
		"A workspace cannot set it: magus\\guard.builtins refuses the name, since the notice is how the workspace learns a guard check of its own judged nothing.",
}

var ruleDocOrchestratorGroundwork = types.RuleDoc{
	Name:    string(denyRuleOrchestratorGroundwork),
	Catches: "a session that hands out work doing its own groundwork: reads, searches, edits, runs",
	Why: "A session that hands out work keeps to planning and coordinating. Reading and searching source, editing it and running checks belong to the workers it spawns, at any context size: a worker starts small and returns its findings, while every result the orchestrator reads itself stays in the context each later call re-sends. " +
		"magus judges the role from the session's history, regardless of context size or guard level. A session orchestrates from the first row it hands out, for the rest of the session: a row a spawn's title bound, or one `magus job fork` (or magus\\workspace().putJob) wrote and the job store then showed live. Every row passing, failing or being reaped does not end the role, and neither does taking a row with `magus job exec`: a session that has delegated does groundwork only as a row's holder, between `magus job exec <row>` and its `magus job exit`. That is proven on a main thread its host reported, and inferred on one it did not. " +
		"Proven, its groundwork is refused; inferred, it is advised once per kind of work. A session that has handed out no row, a leased worker, a subagent and a person are never judged, and the off level leaves the rule on. When no spawn could pass (spawn-names-model at deny, and a harness the model-tier declaration maps no model for), the refusal names `magus job exec <row>` instead of a spawn. " +
		"Groundwork is a recursive search, a read of a file or of `magus vcs ls-files` inside a checkout of the repository (Markdown included, except AGENTS.md, MAGUS.md, SKILL.md and a host's own instruction file such as ./CLAUDE.md), a full diff, a target run with or without `-s`, a `magus buzz` script that reaches beyond the job store (magus\\job(id) and the job methods of magus\\workspace()), a fetch, a write inside a checkout, and integration, one class: merge, rebase, pull, am, reset, stash, restore, checkout, `switch -c`, cherry-pick, `git add`, a commit, the build of ./magus and the generate targets. Integration belongs to the checkout's integrator, the subagent spawned `<parent>/integrate <job>` for a row taken in that checkout; the one exception is `./magus run go-build .` or the bootstrap alone on its line while ./magus is older than its sources or absent, which the root runs itself. " +
		"Orchestration work passes: the job verbs, graph reads (`magus query`, `explain`, `refs`, `path`, `describe`, `affected --plan`), branch work (a plain `git switch`, `branch` and `worktree`), the final gate, the check of a live row the session forked, `git push`, `gh pr`, `magus query output <ref>` alone on its line, with only --identity, --problems or a global flag other than --tee, since checking a worker's acceptance evidence by its ref is the orchestrator's own job, and refusing it leaves the root relaying refs to workers instead of reading the evidence it must check, short status, a read of files a filed job result names in its changed_paths, unresolved.risks or follow_ups, which is the evidence the result cites, and reads, searches and writes of paths outside every checkout, such as a plan or a memory, with a `~/` path placed under the home directory. " +
		"A refused merge or checkout names the line that already passes: `git merge --ff-only <commit id>` under the conditions of a root's refresh, or `git switch <branch>`. " +
		"A write while its checkout is midway through a merge, a cherry-pick or a rebase is advised and never refused, since resolving a conflict is integration. Set to advise, proof is advised too.",
}

var ruleDocRootContextBudget = types.RuleDoc{
	Name:    string(denyRuleRootContextBudget),
	Catches: "a session's main thread whose context has grown past its level's size",
	Why: "Every call of a session re-sends its whole context, mostly as cache reads, so its cost grows with the square of its length, and a main thread that does its own reading pays for each result on every call after it. " +
		"The size is the last usage the main transcript recorded, read after each call. At light it advises once at half the model's window, and says nothing for a model the table does not know; at standard it advises once at a fixed size, and at strict at a lower one, each lower when the account bills per token than on a subscription quota. The advice names `magus job fork` and a spawn. " +
		"It never refuses: size tunes how often a session hears this, never whether its work is refused, which orchestrator-groundwork decides by the session's role. A tokens parameter replaces the level's sizes. It judges only the unleased main thread. " +
		"A call whose output is a ref or one line is never judged by this rule, so a main thread past its budget can still build ./magus and file its work: the bootstrap build command, `magus run` or `magus affected` with `-s` or `--silent`, `magus run go-build` or `go::go-build`, `magus job fork`, `exit`, `apply` and `wait`, `magus query output --identity`, any magus command asked for `-o name` or `-o template=`, `git commit`, `cherry-pick` and `branch`, `git status -s`, and `git log --oneline` with a count (`-n`, `--max-count` or `-N`). A line that changes directory first is judged by the rest of it.",
}

var ruleDocRootHeavyCommand = types.RuleDoc{
	Name:    string(denyRuleRootHeavyCommand),
	Catches: "a main thread running delegable commands one after another without spawning",
	Why: "A recursive search, a whole-file read of source, a full diff, a target run or a web fetch is work a subagent does from a small context, returning only what matters. " +
		"Each delegable call since the main thread last spawned or continued a subagent counts; at standard it advises once at the eighth, and at strict at the fifth. It never refuses, and it judges only a session with no record of handing work out: it is the nudge to start, and a session already orchestrating is judged by orchestrator-groundwork. " +
		"Spawning, the final gate, loading a skill, reading Markdown and editing never count, and neither does a command whose output is a ref or one line: the bootstrap build command, `magus run` or `magus affected` with `-s` or `--silent`, `magus run go-build` or `go::go-build`, `magus job fork`, `exit`, `apply` and `wait`, `magus query output --identity`, any magus command asked for `-o name` or `-o template=`, `git commit`, `cherry-pick` and `branch`, `git status -s`, and `git log --oneline` with a count (`-n`, `--max-count` or `-N`). Reading a run's whole output with `magus query output` does count. A calls parameter replaces the level's count.",
}

var ruleDocRootResultCap = types.RuleDoc{
	Name:    string(denyRuleRootResultCap),
	Catches: "one tool result too large for a main thread's context, said on its next call",
	Why: "A tool result stays in the context every later call re-sends. The main transcript is read after each call for the results it gained, and one past the level's size is said on the next call: once a session at light, once per tool at standard and strict, with lower sizes at each. " +
		"It never refuses, since the result has already arrived. A chars parameter replaces the level's size.",
}

var ruleDocRootRepeat = types.RuleDoc{
	Name:    string(denyRuleRootRepeat),
	Catches: "a main thread running the same delegable command again with no write since",
	Why: "An identical search, read, diff, run or fetch with no file written since returns what the context already holds. " +
		"At standard and strict the second run is advised once, and a file write starts the count over. It never refuses, and it skips a session that hands out work: there every repeat is groundwork, which orchestrator-groundwork judges. A calls parameter replaces the level's count.",
}

var ruleDocSpawnNamesModel = types.RuleDoc{
	Name:    string(denyRuleSpawnNamesModel),
	Catches: "a spawn omitting its model, or (at deny) using a model outside its row's tier",
	Why: "Off by default; a workspace may set it to advise, deny or off. " +
		"With advise, a missing model is advised once. With deny, a reported spawning thread is refused for a missing model, while an inferred caller is advised. " +
		"At deny, a reported spawn bound to a tiered row is refused when its model does not resolve to that row's rank; an inferred mismatch is advised. " +
		"A model recorded on the row remains accepted. Other models resolve through the host's alias for that tier or an exact mgs_listModels id or alias; a host without a tier alias is named for configuration. " +
		"Without a bound tiered row, a named model is not compared.",
}

var ruleDocSpawnAboveModelTier = types.RuleDoc{
	Name:    string(denyRuleSpawnAboveModelTier),
	Catches: "a subagent spawned on a model whose tier ranks above the tier its job was forked at",
	Why: "A job row records the model tier it was forked at and why. A spawn of a model the declaration ranks above that tier spends more than the row chose, and the row no longer says why. " +
		"It compares ranks in the workspace's declaration, never model names or prices, and says nothing for a model no tier maps. " +
		"It never refuses: work can outgrow its row, and the remedy is re-forking the row at the tier it needs so the choice is recorded, which only the root can judge.",
}

var ruleDocSpawnAboveParentTier = types.RuleDoc{
	Name:    string(denyRuleSpawnAboveParentTier),
	Catches: "a subagent spawned on a model whose tier ranks above its spawner's",
	Why: "The root session runs on the model the person picked, and a child above that tier spends more than its parent chose. The way up is allowed: the spawn is advised once, naming both tiers and ranks, " +
		"what each model costs per million input and output tokens by its mgs_listModels row (a price no row gives is said to be unknown), the alias that stays at the parent's tier, and that setting the rule off in magus\\guard.builtins stops the advice. " +
		"Both models resolve to tiers by an exact alias of the spawning host in the workspace's model-tier declaration, or by the exact id of a mgs_listModels row that names a tier, and compare by rank, never by name or price. A spawn naming no model is never judged. " +
		"Any other model has an unknown tier: magus never infers one from a name, and advises once naming the model, the aliases the declaration maps and the mgs_listModels row to add. " +
		"Set to deny, a spawn whose spawner's model is proven is refused and told to spawn at the parent's alias or lower. The model is proven when its host reported it: a main thread's from its transcript once the host has reported the thread, a subagent's from the model its spawn named. A subagent spawned on no model is taken to run on the session's, which is inferred and only advised. " +
		"`magus job fork` follows the same setting for a child row above its parent's tier: advised by default, refused under deny, and silent when off.",
}

var ruleDocModelTierContextCap = types.RuleDoc{
	Name:    string(advisoryModelTierContextCap),
	Catches: "a leased worker writing past the context its job's model tier caps",
	Why: "A model tier's bounds in the workspace's declaration can cap the context a worker at that tier reaches (maxContext), because a smaller model past a large context does worse work and resends all of it every turn. " +
		"When a leased worker's context, as its host last reported it, passes the cap of the tier its row was forked at, every write under the lease is refused, as a lease past its deadline is, and the refusal says to report what it has and stop. " +
		"Set to advise, the next write is told so once. A tier with no cap, a row with no tier, or a host that reports no context is never judged.",
}

var ruleDocModelTierScope = types.RuleDoc{
	Name:    string(denyRuleModelTierScope),
	Catches: "a fork whose scope its model tier's context cap may not hold",
	Why: "A worker reads at least its instructions and every file its write paths name, and a scope its tier's context cap cannot hold ends in a stopped worker and a redone job. " +
		"`magus job fork` sizes that scope in bytes from the checkout. Reading a byte costs at most one token, so a scope within the cap in bytes is never judged. " +
		"Past that, its tokens are predicted from the median context per byte of scope that the workspace's recorded outcomes at the tier reached, and with no such outcome the fork is told the scope was not judged. " +
		"The advice names the cheapest tier above whose cap holds the scope, or says to split the job. A prediction is not what the host reports, so it advises by default and model-tier-context-cap refuses on the reported context. " +
		"Set to deny, a fork predicted past the cap is refused; one that could not be judged is still only advised.",
}

var ruleDocCompatMarker = types.RuleDoc{
	Name:    string(denyRuleCompatMarker),
	Catches: "a leased worker adding a marker that keeps code for older data or callers",
	Why: "Whether code stays for an old caller is a judgment about who still consumes the old behavior, which a worker cannot see from its write paths and the root can. " +
		"When a write a worker's lease allowed leaves more of a marker than it found (`compat(until:` and `Deprecated:` unless a markers parameter names others), the worker is told the root decides and to name it in unresolved.risks, and one attention row per lease states the job, the file, the marker and the model it ran on. " +
		"It never refuses and never asks the host: the write is not wrong, the decision is not the worker's. A session acting under no lease, a person or the root, is never told.",
}

var ruleDocStall = types.RuleDoc{
	Name:    string(denyRuleStall),
	Catches: "a leased worker refused by something only the root can clear",
	Why: "A worker blocked on its lease's boundary or on a magus that cannot load the tree waits and reports again, and the root hears late. " +
		"When lease-write, lease-vcs, lease-harness, lease-rebind, lease-undeclared, lease-authority or stale-binary refuses a leased worker, the refusal's verdict line ends with the job's exit, the block named as an unresolved risk, and one attention row per lease and rule states the facts: the job, the rule, the model it ran on and how often it was refused. It names no remedy, and never refuses anything itself. " +
		"A refusal repeating the last one, and a run of refused calls (a calls parameter sets its length), are recorded per lease and said to no one.",
}

// Rules returns the whole catalog, denies first and each tier sorted by name: the order a
// reader scans, with the tier that blocks them at the top. Each row's Decision is the
// rule's compiled default; a workspace's own setting is applied where the rule fires.
func Rules() []types.RuleDoc {
	defaults := builtin.Defaults()
	out := make([]types.RuleDoc, 0, len(ruleDocRegistry))
	for _, e := range ruleDocRegistry {
		out = append(out, e.doc)
	}
	for i := range out {
		out[i].Decision = defaults[out[i].Name].String()
		out[i].Fixed = builtin.Fixed(out[i].Name)
		out[i].Verdicts = builtin.Verdicts(out[i].Name)
	}
	slices.SortFunc(out, func(a, b types.RuleDoc) int {
		// Deny sorts before advise, which is neither alphabetical nor accidental: a
		// reader opening this list is asking what stops them first.
		if a.Decision != b.Decision {
			if a.Decision == builtin.Deny.String() {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// Rule looks one rule up by name, reporting false for a name nobody declares. The
// comparison is exact: a near-miss that resolved would report a different rule's terms
// as this one's.
func Rule(name string) (types.RuleDoc, bool) {
	name = strings.TrimSpace(name)
	for _, r := range Rules() {
		if r.Name == name {
			return r, true
		}
	}
	return types.RuleDoc{}, false
}

// Advisories that spoke on every match with no name, so their verdicts recorded none.
// Named without enrolling: a kind would hold each to one firing, which none asked for.
const (
	advisoryLeaseState        denyRuleName = "lease-state"
	advisoryDependencyUpdate  denyRuleName = "dependency-update"
	advisoryDependencyInstall denyRuleName = "dependency-install"
	advisoryEchoOnSuccess     denyRuleName = "echo-on-success"
	advisoryTimedMagus        denyRuleName = "timed-magus"
)

// advisoryNames is every advisory's name, held or not: the set the catalog must cover.
func advisoryNames() []string {
	var out []string
	for _, e := range ruleDocRegistry {
		if e.advisory {
			out = append(out, e.doc.Name)
		}
	}
	return out
}

// enrolledAdvisories is the name of every advisory filed as enrolled.
func enrolledAdvisories() []string {
	var out []string
	for _, e := range ruleDocRegistry {
		if e.enrolled {
			out = append(out, e.doc.Name)
		}
	}
	return out
}
