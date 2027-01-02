---
title: "Guard rules"
description: "Every rule the guard enforces: what each one catches, whether it denies or advises by default, and where the reasoning lives."
tags: [guard, rules, reference]
---

# Guard rules

What this workspace enforces. A **deny** refuses the call and names the
replacement; an **advise** attaches context and blocks nothing. The tables
show each rule's compiled default, and a workspace sets any of them with
`magus\guard.builtins`.

Every verdict names its rule in brackets (`deny [stage-all]: ...`), and that
name is the entry below. `magus describe rules` prints the same list.

Rules for written text, such as pull request descriptions and docs, are the
[proofread rules](../proofread/index.md).

## Denies by default

| Rule                                                        | Catches                                                                                              |
| ----------------------------------------------------------- | ---------------------------------------------------------------------------------------------------- |
| [agent-authoring](agent-authoring.md)                       | an agent writing a workspace file outside splice                                                     |
| [agent-set-aside](agent-set-aside.md)                       | an agent applying a job record that carries left_unmerged, or one whose record the guard cannot read |
| [agent-sign-off](agent-sign-off.md)                         | an agent stamping a read receipt or closing an attention request, which only a person may do         |
| [ambiguous-ci-word](ambiguous-ci-word.md)                   | a call that picks magus `ci` or host CI/CD while the bare word "ci" is unresolved                    |
| [architecture-before-skill](architecture-before-skill.md)   | a write after a structure question, or into a new directory, before the architecture skill           |
| [background-left](background-left.md)                       | an agent finishing while shell commands it ran in the background are still running                   |
| [background-silent](background-silent.md)                   | a background task of the session that has written nothing for advise_minutes (30 unset)              |
| [background-unbounded](background-unbounded.md)             | a shell command run in the background with nothing to end it                                         |
| [backtick-substitution](backtick-substitution.md)           | a backtick command substitution, which inside double quotes runs a command                           |
| [busy-wait](busy-wait.md)                                   | a while or until loop that sleeps, or a for loop that sleeps until it breaks out                     |
| [buzz-before-skill](buzz-before-skill.md)                   | the first Buzz a session authors, by file write or `magus buzz -e`, before reading the Buzz skill    |
| [cache-clear](cache-clear.md)                               | clearing a build cache by hand, which a trim to its declared budget does and keeps what is in use    |
| [cache-dir-write](cache-dir-write.md)                       | a write into this checkout's magus cache dir, which magus alone owns                                 |
| [capture-filter](capture-filter.md)                         | a filter over a run capture or log, which cuts the failure block apart                               |
| [chained-run](chained-run.md)                               | magus runs sequenced with `&&` or `;`, which a pipe of the same stages runs ordered and fail-fast    |
| [change-unplaced](change-unplaced.md)                       | a version control change or pull request whose directory is known only by running the line           |
| [check-timeout](check-timeout.md)                           | a bound worker's magus run whose timeout is shorter than the target's last real run allows for       |
| [checkpoint-state](checkpoint-state.md)                     | a command reaching for a tree's identity, which a revision alone cannot give                         |
| [claimed-declaration](claimed-declaration.md)               | a leased edit landing in a declaration another live job claims (`run.go#executeStages`)              |
| [conflict-commit](conflict-commit.md)                       | a `git commit` recording a merge conflict marker on a line it adds                                   |
| [conflict-rewrite](conflict-rewrite.md)                     | an inline interpreter rewriting a file that holds merge conflict markers                             |
| [consent-is-a-persons](consent-is-a-persons.md)             | an agent changing the person's own magus settings, which list the workspaces that may run rules      |
| [copy-write](copy-write.md)                                 | a file copied into the workspace from outside it, judged as the file write it is                     |
| [credential-verb](credential-verb.md)                       | an agent minting, printing, rotating or revoking a credential through the CLI                        |
| [dependency-install](dependency-install.md)                 | a raw package install that the cached install target already runs                                    |
| [dependency-update](dependency-update.md)                   | a raw dependency update outside a target's update charm                                              |
| [deviation-author](deviation-author.md)                     | an agent adding a line to a `*.deviations.jsonl` ledger, in any spelling and any role                |
| [edit-ungraded](edit-ungraded.md)                           | a rewrite a magus process makes itself, through splice or a Buzz fs write, that no lease grades      |
| [exit-status-echo](exit-status-echo.md)                     | a line ending by printing an exit status, which the harness already reports                          |
| [filter-without-input](filter-without-input.md)             | a filter or interpreter with no file, script, pipe or redirect, which reads a stdin nothing feeds    |
| [focus-read](focus-read.md)                                 | a read outside the paths a focus lease was given                                                     |
| [generated-write](generated-write.md)                       | a hand edit to a declared output, which the next run overwrites                                      |
| [grant-is-a-persons](grant-is-a-persons.md)                 | an agent running `magus job grant`, in any spelling and any role                                     |
| [graph-pipe](graph-pipe.md)                                 | a read-only graph verb piped into a text filter, when magus projects the record itself               |
| [grep-reader](grep-reader.md)                               | a definition lookup with a context flag (`grep -A40 'func X'`), which uses grep to read the body     |
| [heredoc-write](heredoc-write.md)                           | a here-document written to a file, judged as the file write it is                                    |
| [hook-impersonation](hook-impersonation.md)                 | an agent posing as a host's hook: a piped or caller-named `magus shell`, or a harness glue script    |
| [hook-wiring-write](hook-wiring-write.md)                   | a leased or agent-attributed write to the host hook wiring or the workspace's ./magus                |
| [hooks-off](hooks-off.md)                                   | a git call with the repository's hooks switched off                                                  |
| [inline-alias](inline-alias.md)                             | a VCS alias defined inline (`git -c alias.x=...`), which hides the command it runs                   |
| [installed-skill](installed-skill.md)                       | a write to an installed skill copy, which re-installing discards                                     |
| [interpreter-rewrite](interpreter-rewrite.md)               | an inline interpreter rewriting a file this tree already carries                                     |
| [interpreter-script](interpreter-script.md)                 | an ad-hoc script in python, node, perl or ruby, where Buzz is the workspace's scripting language     |
| [job-record-read](job-record-read.md)                       | a text tool or the host's read tool over a job record                                                |
| [lease-authority](lease-authority.md)                       | a state-changing call under a live lease whose row records no authority                              |
| [lease-checkout](lease-checkout.md)                         | a worker holding a checkout running magus outside it                                                 |
| [lease-claim](lease-claim.md)                               | a leased write outside its write paths that magus proves belongs to the job                          |
| [lease-gate](lease-gate.md)                                 | a leased worker running the gate instead of the check it was assigned                                |
| [lease-harness](lease-harness.md)                           | a leased worker rewriting the harness skill trees that steer it                                      |
| [lease-invalid](lease-invalid.md)                           | a call naming a lease this workspace's job store does not declare                                    |
| [lease-paused](lease-paused.md)                             | a leased worker starting a magus run while a person has its job paused                               |
| [lease-rebind](lease-rebind.md)                             | a leased worker rewriting who it is or what its own job row says                                     |
| [lease-row-unknown](lease-row-unknown.md)                   | a leased call judged by a magus older than the job row it reads                                      |
| [lease-undeclared](lease-undeclared.md)                     | a call graded under a lease id the job store has no row for, or a binding it tombstoned              |
| [lease-vcs](lease-vcs.md)                                   | a worker lease mutating version control, or committing outside its own branch and checkout           |
| [lease-write](lease-write.md)                               | a leased write outside its write paths, or into a path it was denied or another lease owns           |
| [magus-timeout](magus-timeout.md)                           | a magus call wrapped in coreutils `timeout` or `gtimeout`, which kills it from outside               |
| [merge-side-checkout](merge-side-checkout.md)               | a checkout of one merge side over a conflicted file, which discards the merge                        |
| [model-tier-context-cap](model-tier-context-cap.md)         | a leased worker writing past the context its job's model tier caps                                   |
| [monitor-duplicate](monitor-duplicate.md)                   | a second live watcher on one subject, or one on work the agent backgrounded itself                   |
| [monitor-pile](monitor-pile.md)                             | an agent arming a waiter while several of its own are already live                                   |
| [needs-approval](needs-approval.md)                         | a magus run reaching a needs_approval target: it waits for approval, a leased worker is refused      |
| [notes-author](notes-author.md)                             | an agent authoring a human's note, whose only provenance is who wrote it                             |
| [orchestrator-groundwork](orchestrator-groundwork.md)       | a session that hands out work doing its own groundwork: reads, searches, edits, runs                 |
| [output-pipe](output-pipe.md)                               | magus output piped into a filter, when magus projects the record itself                              |
| [output-redirect](output-redirect.md)                       | magus output sent to a file or discarded, which the run log already holds                            |
| [person-advisory](person-advisory.md)                       | a root session ending its turn with an open `magus session advise` advisory it has not been shown    |
| [policy-unloaded](policy-unloaded.md)                       | a call that changes state while the guard policy that judges it does not load                        |
| [process-lookup](process-lookup.md)                         | pgrep or pidof used to look up a process by name                                                     |
| [process-poll](process-poll.md)                             | a process table inspected to wait on magus work the lock already reports                             |
| [process-signal](process-signal.md)                         | kill, pkill or killall used to signal a process identified only by PID or name                       |
| [pull-request-checkout](pull-request-checkout.md)           | a `gh pr` call that changes a pull request of a repository its checkout is not a clone of            |
| [push-unverified](push-unverified.md)                       | a push or `gh pr create` at a commit no green gate or passing narrow run covers                      |
| [raw-tool](raw-tool.md)                                     | a toolchain command a spell already wraps, run outside the cache                                     |
| [read-navigation](read-navigation.md)                       | a whole read of a Go, Buzz or Markdown file past the workspace's line limit                          |
| [read-paging](read-paging.md)                               | a mapped file read window by window, past two windows of it                                          |
| [reply-blocks](reply-blocks.md)                             | a stopping reply that hands the person shell work as a sequence of steps                             |
| [search-translation](search-translation.md)                 | a text search whose pattern a graph query provably answers with the same entities                    |
| [sed-in-place](sed-in-place.md)                             | an in-place sed in any spelling (`-i`, `-i.bak`, `-ni`, `--in-pl`), named files or not               |
| [shared-stash](shared-stash.md)                             | a bare stash push or pop, on a stack every worktree shares                                           |
| [sibling-checkout](sibling-checkout.md)                     | a magus command relocated into another checkout, judging a tree nobody ships                         |
| [sleep-poll](sleep-poll.md)                                 | a sleep before a status read, a call that only sleeps, or a wait on or retry into a full budget      |
| [spawn-before-skill](spawn-before-skill.md)                 | a subagent spawned before the multi-agent skill loaded                                               |
| [spawn-command](spawn-command.md)                           | a spawn prompt or stopping reply that hands over a command the guard denies                          |
| [spawn-duplicate](spawn-duplicate.md)                       | a spawn for a job that already has a worker                                                          |
| [spawn-nested-waiter](spawn-nested-waiter.md)               | a subagent spawning a helper whose title or brief opening speaks of waiting or watching              |
| [spawn-plain-commands](spawn-plain-commands.md)             | a spawn prompt for an isolated worker that teaches a substitution, a loop or an exec                 |
| [spawn-unisolated-row](spawn-unisolated-row.md)             | an isolated spawn for a writing job whose fork made its checkout                                     |
| [spawn-unvalidated](spawn-unvalidated.md)                   | a spawn for a job whose record was never validated                                                   |
| [spawn-waiter](spawn-waiter.md)                             | a spawn whose child exists to wait on, poll or watch other work                                      |
| [spawn-warm-worker](spawn-warm-worker.md)                   | a fresh spawn for follow-up work while the worker that wrote the code is still warm                  |
| [stage-all](stage-all.md)                                   | a whole-tree `git add` (-A, -u, ., --all, --update), which sweeps in regenerated output              |
| [stale-binary](stale-binary.md)                             | a state change while magus cannot load the tree, or a pick or merge of a load-contract change        |
| [step-input](step-input.md)                                 | a judged step whose input fails its row's schema, or holds the wrong type where the row points       |
| [stop-unfiled](stop-unfiled.md)                             | a lease holder stopping before it filed its job's result                                             |
| [symbol-search](symbol-search.md)                           | a text search of the tree for a symbol, a declaration or a diagnostic code the graph answers         |
| [throwaway-copy](throwaway-copy.md)                         | a run inside a temp or scratchpad copy, which leaves the real tree unverified                        |
| [token-state](token-state.md)                               | an agent reading or writing the token secrets: the operator token file or the token store            |
| [unjudged-step](unjudged-step.md)                           | a step nothing declares: a tool call whose input no rule reads, or a step of an undeclared kind      |
| [unknown-env](unknown-env.md)                               | a retired or misspelled MAGUS_* variable handed to a command                                         |
| [unknown-magus-argv](unknown-magus-argv.md)                 | a magus command or flag the judging binary's command tree does not have                              |
| [unread-command](unread-command.md)                         | a program or VCS subcommand the shell computes before it runs, which no rule can read                |
| [vcs-off-switch](vcs-off-switch.md)                         | an agent's write setting vcs.enabled: false in a magus.yaml this workspace reads                     |
| [verify-repeat](verify-repeat.md)                           | the gate run again over a tree its last verdict already covers, red or green                         |
| [whole-tree](whole-tree.md)                                 | a whole-tree VCS reset, checkout, restore or clean, which cannot be undone                           |
| [worker-background-run](worker-background-run.md)           | a bound worker running a magus target in the background                                              |
| [worker-check-only](worker-check-only.md)                   | a bound worker running other than its check or a writer of its write paths, or writing past them     |
| [workspace-unlisted](workspace-unlisted.md)                 | a commit, push, pull request or file write into another repository the person has not listed         |
| [workspace-version-mismatch](workspace-version-mismatch.md) | a call into a repository whose policy this session's magus may not run                               |
| [worktree-remove](worktree-remove.md)                       | removing a worktree magus cannot prove holds nothing that would be lost                              |

## Advises by default

| Rule                                                    | Catches                                                                                         |
| ------------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| [buzz-spawn](buzz-spawn.md)                             | a command an agent's Buzz program starts that would be refused typed                            |
| [compat-marker](compat-marker.md)                       | a leased worker adding a marker that keeps code for older data or callers                       |
| [echo-on-success](echo-on-success.md)                   | an `&& echo` that restates what the exit status already says                                    |
| [focus](focus.md)                                       | a read or write outside the paths the running job declared                                      |
| [graph-stale](graph-stale.md)                           | a graph read, or a graph-backed deny, while the graph describes another tree                    |
| [guard-unfinished](guard-unfinished.md)                 | guard checks that never finished, so no rule judged their calls                                 |
| [hook-wiring](hook-wiring.md)                           | a write to the host wiring that decides whether these rules run at all                          |
| [instruction-write](instruction-write.md)               | a write to a cross-host instruction file, which every session loads whole                       |
| [lease-state](lease-state.md)                           | a leased write on a diverged base, re-entered path or bad pattern; a continue to a returned job |
| [lease-terminal](lease-terminal.md)                     | a call naming a lease whose row has already finished                                            |
| [leased-path](leased-path.md)                           | a write into paths a running lease owns, by a caller that names no lease                        |
| [model-tier-scope](model-tier-scope.md)                 | a fork whose scope its model tier's context cap may not hold                                    |
| [new-file](new-file.md)                                 | a new file in a directory whose naming has settled                                              |
| [new-source-dir](new-source-dir.md)                     | a new file that opens a directory, which is a boundary rather than a file                       |
| [precedent-search](precedent-search.md)                 | a hunt for one distinctive name, which refs answers with verified sites                         |
| [push-gate](push-gate.md)                               | a push or `gh pr create` the run log cannot prove ungated; names the gate                       |
| [read-symbol](read-symbol.md)                           | a bounded read inside one indexed declaration, which refs --source prints checked               |
| [regen-source](regen-source.md)                         | a hand edit to a file a target regenerates                                                      |
| [release-requested](release-requested.md)               | a job holding write paths another fork was refused for, with a release request open             |
| [revert-classify](revert-classify.md)                   | a revert that has not classified what it is reverting                                           |
| [scope-drift](scope-drift.md)                           | a write into a project this session has no dependency edge to                                   |
| [session-rule-absent](session-rule-absent.md)           | a call into another repository when no rule of this workspace follows the session there         |
| [shared-checkout](shared-checkout.md)                   | a spawn into a checkout a live job already holds and writes                                     |
| [skill-source](skill-source.md)                         | a write to an installed skill copy rather than to its source                                    |
| [source-read](source-read.md)                           | an unbounded source read the symbol index has already answered                                  |
| [spawn-above-parent-tier](spawn-above-parent-tier.md)   | a subagent spawned on a model whose tier ranks above its spawner's                              |
| [spawn-unplaced](spawn-unplaced.md)                     | a subagent's first call that no waiting spawn names, which then runs under no lease             |
| [split-run](split-run.md)                               | the same target run again on a different project set, as a separate call                        |
| [stage-classify](stage-classify.md)                     | staging without classifying, when generated and source differ                                   |
| [timed-magus](timed-magus.md)                           | `time` around a silent magus run, which already reports its own durations                       |
| [unleased-write](unleased-write.md)                     | a write magus cannot attribute while a fleet is running                                         |
| [workspace-command-failed](workspace-command-failed.md) | a command the workspace's rule could not judge, so only the built-in rules graded it            |
| [root-context-budget](root-context-budget.md)           | a session's main thread whose context has grown past its level's size                           |
| [root-heavy-command](root-heavy-command.md)             | a main thread running delegable commands one after another without spawning                     |
| [root-repeat](root-repeat.md)                           | a main thread running the same delegable command again with no write since                      |
| [root-result-cap](root-result-cap.md)                   | one tool result too large for a main thread's context, said on its next call                    |
| [spawn-above-model-tier](spawn-above-model-tier.md)     | a subagent spawned on a model whose tier ranks above the tier its job was forked at             |
| [spawn-names-model](spawn-names-model.md)               | a spawn omitting its model, or (at deny) using a model outside its row's tier                   |
| [workspace-spawn-failed](workspace-spawn-failed.md)     | a spawn the workspace's rule could not judge, so only the built-in rules graded it              |
| [workspace-write-failed](workspace-write-failed.md)     | a file write the workspace's rule could not judge, so only the built-in rules graded it         |
| [stall](stall.md)                                       | a leased worker refused by something only the root can clear                                    |
