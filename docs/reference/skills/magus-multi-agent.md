---
title: magus-multi-agent
generated_from: internal/agent/skills/magus-multi-agent/SKILL.md
description: "Load BEFORE your first subagent spawn in a magus workspace: an Agent or Task tool call, a background worker, parallel workers, fanning out, or delegating part of a task."
tags: [agents, skills, magus-multi-agent]
---

# magus-multi-agent

Load BEFORE your first subagent spawn in a magus workspace: an Agent or Task tool call, a background worker, parallel workers, fanning out, or delegating part of a task. Covers forking the job row each worker is bound to (magus job fork with FILE or glob write paths, a check, criteria and a model), the spawn description <parent>/<role> <job>, partitioning by WRITE SET from graph evidence (magus refs --occurrences, explain, affected --plan --stdin), proving the jobs cannot collide, and matching each job's model to its work. Do NOT fan out one coherent edit just because it invalidates many projects: a shard plan partitions VALIDATION, not editing.

Install the catalog with its provenance stamps so `magus doctor` can check for changes.

```sh
magus agent install .claude/skills
```

## What an installed copy carries

`magus agent install` writes this frontmatter above the body. `magus doctor` reads it to report whether your installed skills are current.

| field | value |
| --- | --- |
| `license` | `GPL-3.0-or-later` |
| `compatibility` | `any-agent` |
| `source` | `magus` |
| `skill-stamp-format` | `magus.skill-stamp/v1alpha1` |
| `knowledge-api-version` | `magus.knowledge/v1alpha1` |
| `skill-content` | `887f5d6e3cb2` |
| `skill-variant` | `short` |

The `skill-content` digest covers the source of this skill and its reference.

## SKILL.md

```sh
magus agent install --tar | tar -xO -f - magus-multi-agent/SKILL.md
```

````markdown
# Splitting work across agents

Count the WRITE SETS your change needs (the distinct groups of files to edit), not the
projects it invalidates. Getting this backwards is the standard fan-out failure. A
one-line edit in a central package invalidates half the workspace and is still one
edit.

`magus affected <target> --plan` partitions VALIDATION: which targets to run, grouped
for runner balance. It is neither an edit assignment nor a proof of write isolation.
So it can veto a fan-out and never license one. One shard means keep the work local.

Before any edits exist, the shard plan is empty and proves nothing. Finding the
candidate paths IS the partitioning work, done with the graph:

```sh
magus graph build                           # first in a fresh worktree, or refs answers "unknown, not absent"
magus refs <symbol> --occurrences -o json   # every edit site, column-precise
magus explain <node>                        # one node's edges and blast radius
magus affected ci --plan --stdin            # plan PROPOSED paths, before editing
```

Respect the host's delegation permissions and the person's instructions and budget.
If the host requires an explicit request, check for one before spawning.
Keep the work local when permission is missing or the person asks you to work alone.

Say what a round
costs when the user is deciding, and prefer the smallest fan-out that covers the work.

Fan out only after the collision check below REPORTS the jobs disjoint; looking
separate is not that check. With only one coherent write set, keep the work local.

The root agent owns the goal, the budget, the topology, integration and final
verification, and never hands those out. Above the root is the human in the loop. What
lands, what is published and what a round may spend are the person's calls: the root
reports to them and does not decide them.

While a row it handed out is live, the root does no groundwork: no reading, searching or editing
of source, no runs of its own. It plans from the graph and moves jobs; a scout and integration are jobs.
The guard enforces this by role, and the role is the live lease: the root may take ONE row with
`magus job exec <row>` until `magus job exit <row>` ([the root's role](reference.md#the-roots-role)).

[Details](reference.md#splitting-work-across-agents)

## Plan from the interfaces first

Before any partitioning, the plan lists its interfaces in one table. An interface is
anything two pieces of work both touch: a function, a type, an event, a file's row
shape, a config key, a command's arguments. One row each, with columns name, file (one file, no consumer's
code), signature, stub (what it answers, what it refuses and how), test, filled by (the
chunk, or `final`) and used by.

An honest stub is a minimal real implementation: it answers what it can correctly and
refuses the rest loudly. It is never a panic, a mock or a zero value. A stub that needs more than a
screen of code is too wide: cut the interface thinner. Only an interface edge yields to a
stub. A shared file or a behavior edge stays an order.

Then cut chunks in these six steps, in order:

1. Moves and renames first, alone, while nothing else is open.
2. One contract chunk per layer a single narrow run can check. It writes the `file`
   column and the tests, and switches no caller.
3. One filler chunk per row not marked `final`, writing that row's file.
4. One consumer chunk per group of files that share no file with another group. A file
   two groups need goes to one of them, or to the integration row if both only add to it.
5. Each chunk's check runs its own side against the stub, never through a sibling chunk.
6. Last: deletions, steps a person takes, and anything outside the repository.

Fork the contract chunk first. When it passes, run `magus graph build`, then fork every
filler and consumer at once, each naming the contract in `depends_on`. A consumer never
names a filler: if it must, step 5 failed for that pair and the two run in order.

[Details](reference.md#plan-from-the-interfaces-first)

## Coalesce what the write sets allow

Disjoint write sets LICENSE parallelism; they do not require it. Every worker carries
a fixed load before it reads a line of the diff.

- A depends-on chain is ONE worker in sequence, not two workers in turn.
- For the rest, read the grouping metric (`grouping history` in `magus describe job <job>`) and weigh each measured shape
  against the others. It reports
  and never decides.
- Where the lens answers unknown, apply these defaults and say in the plan that you
  did. Merge small disjoint units inside one project. Spawn only when more than one
  independent unit survives the merge. Fill idle root time from that pool, never by
  splitting finer.

[Details](reference.md#coalesce-what-the-write-sets-allow)

## Run the graph-engineering loop

Prove it before you plan it. A claim a plan or brief rests on cites the output ref of
a run that settled it. A guess nobody ran stays out of the plan.

Define, partition, delegate, observe, evaluate, correct, integrate.

- Root reopens evidence (`magus query output <ref>`), never trusts worker prose alone.
- Completion requires criteria and assigned check to pass.
- Root decides whether goal is complete.

[Details](reference.md#run-the-graph-engineering-loop)

## Keep worker records out of the user update

Keep the worker's job id, outcome, changed paths, validation refs and unresolved risks.
Save full records separately. Reuse the spec in `$job_spec` for retries.

```sh
magus job fork --stdin --dry-run -o 'template={{range .problems}}{{.code}} {{.message}}{{println}}{{end}}' < "$job_spec"
```

Tell person: what changed, passed, remains unverified, decisions needed. Routine claim, handled denial, recorded deviation: not an update; collapse repeats into current blocker + next action.
Waiver skipping validation or accepting material risk: one plain sentence + evidence link, never pasted waiver objects, claim lists, guard transcripts.

[Details](reference.md#keep-worker-records-out-of-the-user-update)

## Make the names gradeable before any job forks

The table's names are the ROOT's before any edit. Add the EXISTING symbols each must
reuse, not restate.

Workers implement the names they were handed and never coin a public one. A name
invented at each call site is how one concept ends up with five spellings.

Then make the declaration gradeable:

- `symbol` + `present` for each new exported name.
- `symbol` + `absent` for the name a second copy would predictably take beside a
  symbol the work must reuse. No gate grades reuse itself.
- `symbol` + `unreferenced` for each helper the shared API replaces.

A job that adds or changes an exported API gets `symbol` + `signature` postconditions by
default. A stub job lands the stub, and the root runs `magus graph build`. The root
then forks the `signature` one empty. The fork records the indexed stub as the
contract, beside a `changed` one on the same name.

A job's `breaks` list names the flags, JSON keys, exported symbols or stored formats
you approved it breaking. A worker that finds a break outside it stops and reports.
Each unreferenced symbol `magus job fork` lists in the write paths
(`deletion_candidates`) or `magus job reap` reports is finished or deleted. Confirm
first.

Check each declared name with `magus refs` before forking.

This applies with zero workers. A solo change across several call sites is a one-job
tree. Skipping the declaration because nothing is forked is the same failure.

[Details](reference.md#make-the-names-gradeable-before-any-job-forks)

## Set one topology boundary

Before spawning, state the topology: the model per job, and whether isolated worktrees are available.

- No cap on fan-out or depth unless magus.yaml `jobs` sets one (`magus config view`, `config`): `max_depth`, `max_live` refuse past them; `default_timeout` bounds a fork with no `--timeout`. User-stated cap: same.
- Editing is free. A check, `magus job fork` (1 slot, 2 GiB per row) and `magus session --brief` take machine-budget seats; a stale-index read starts a refresh that does too. Wait up to `budget_wait` (default 30m). Worker checks use `--budget-wait 0` for immediate refusal. Spawn or `magus job fork` reports full budget.
- Every claim under a lease takes the tree's validation seat first (`jobs.max_validations`, default 1); past it, it waits with no bound, `--budget-wait 0` included.
- Serialize validations sharing a worktree, even with disjoint write sets.

Assign check from composed pipeline, never convention: `magus describe target ci <project>` names what `ci` chains, in order.

- Job: narrowest target covering its edits, scoped with runner filter after `--` (`go::go-test . -- ./pkg/... -run 'Store'`). Never full suite.
- Integration job: full `go-test`, `lint`, every check a merged worker filed owed; re-runs described order; `magus affected ci` re-proves composition.

A job's check is that narrow target, never the gate. The root gates ONCE, in its own
tree, after every unit lands.

Decide each job's validation PLANE with its target. Some worker environments cannot
execute magus at all. Such a worker cannot validate what it
writes. Mark that job's check ROOT-DEFERRED when you fork it:

- the worker writes the tests, stops at the static checks its environment does run,
  and says so;
- the root executes the job's target centrally before verifying.

A worker may fork part of its own job. It may not hand it out without shrinking the
problem. These instructions give it a
definitive end without capping depth:

- **Every level narrows.** A child's scope is a strict subset of its parent's. A
  worker that would hand on its whole job does the work instead.
- **Every job carries acceptance criteria down.** A child inherits its parent's
  criteria plus its own.
- **A retry is `magus job fork <same id>`, never a new id.** The next holder reads the previous
  attempt in `magus describe job`, never a transcript. One marked not retryable names
  what changes first (`magus job apply` to widen, a config edit, or you). Make it, or
  do the job locally; never re-fork it unchanged.

  A postcondition unmet twice marks it so: the root re-scopes the job, or serializes it behind
  whatever keeps breaking it.
- **Whatever the parent does not hand out, the parent still owns.** A strict subset
  leaks by construction. Carry a remainder row at each level and close it explicitly.

START EVERY SPAWN AT THE ECONOMY TIER, and SAY which model you picked. Move a job up
only for work the table below assigns higher. The fit still runs both ways: an
ambiguous API boundary does not get the cheapest model because it looked like less
work.

Naming it is the checkable half: every spawn names a model, or an agent definition
that names one. Inheriting the parent's model on
purpose is fine; by omission is the failure, since it records no choice.

When the tier is unclear, start at routine. A job that fails its criteria there is
re-forked one tier up, not retried at the same one.

Tiers are the workspace's. `--model` takes a tier
or a model. magus never picks a model live: re-fork to change a tier.

| Shipped tier | Assign |
|---|---|
| frontier | work moved up after it failed its criteria at design |
| design | architecture, ambiguous ownership, public APIs, migrations, security, integration |
| bounded | isolated implementation with a clear contract and a bounded set of projects, and tracing behavior through code |
| bulk | routine work whose scope is too large for routine's context cap, which `magus job fork` advises |
| routine | mechanical edits, fixtures, docs, inventory, and lookups the graph answers (exists, depends-on, is-generated) |

If the host cannot select models or reasoning effort, keep its default. Tool access
is a separate axis: evidence gathering, scouting, and review get read-only tools
where the host offers them. Never downgrade the root integration pass or final
release gate.

To prove something, brute-force it at routine: fork one read-only job per claim, input
or variant, all at once, each with a script check so `magus job reap` can pass it, or the `magus-scout`
agent where installed. Each reports its command and output ref; the design tier only
reconciles disagreements.

Keep routine jobs short-lived. The brief points at evidence (paths, output refs, the
row) and carries no transcript.
Where the brief names that size, the worker reports and stops before passing it.

Nesting is allowed when the host supports it, but it creates no new budget and no
private ownership map. A child reports its proposed descendants to its parent before it
spawns them.

Descendants inherit the ancestor's deny paths and may subdivide only its write paths. A
cap the user sets applies to the whole tree, not once per parent.

Keep one integration owner per landing checkout, the integrator, never the root. A
child coordinates its descendants but may not accept changes outside its own job or
relax the root's criteria.

[Details](reference.md#set-one-topology-boundary)

## Seed the partition with magus

Choose the target that will validate the work. `ci` is the release gate, but any
target `magus affected <target>` accepts can be planned:

```sh
magus affected <target> --plan
```

For a proposed change whose paths are known but not yet edited, plan those paths
instead of the current diff (`--stdin --plan`, one repo-relative path per line). Use a shard only as the first partition.

[Details](reference.md#seed-the-partition-with-magus)

## Prove that jobs do not collide

Classify the union of every job's proposed paths in one call:

```sh
magus describe file <both jobs' paths>... -o json
```

Read the facts:

- `overlaps` lists each declaration covering more than one proposed path: a shared
  write set by construction.
- `claims[].target` names the target that regenerates a path. Generated outputs have
  one integration owner and are never hand-edited by workers.
- `depends_on` carries the owner's direct edges.
- Affinity stays with `client` (`magus\history().affinity`). Without MCP,
  run `magus buzz -e` printing `magus\history().affinity()`.
- Use `magus refs <symbol>` when two jobs may touch the same API.

Two jobs may run together only when:

- The combined classification reports no overlaps. Source write sets and declared
  outputs are disjoint, or share a file by claiming DIFFERENT declarations of it
  (`<file>#<declaration>`, the default). `--depends-on` is for the SAME one.
- Neither consumes an API or generated artifact the other changes.
- Shared manifests, lockfiles, schemas, and agent instructions have one owner. A
  magusfile or magus.yaml is shared by key claims (`magusfile.buzz#project.targets.test`).
- Dependency and temporal-affinity evidence does not say they should move together.

ONE WORKTREE PER WORKER wherever a write path touches workspace configuration: any
project's magusfile, its `magus.yaml`, or a spell source a magusfile imports.

magus READS those files to load the workspace. A half-saved one stops the workspace
loading for everybody in that checkout.
When `magus job fork` refuses one, the answer is a separate worktree, not a narrower
boundary: fork with `--checkout <dir>` outside the workspace, never by hand.

Fork records what it could prove in `write_proof` (`alone`, `disjoint` or
`overlapping`). An overlap is recorded, not refused: sequencing two jobs onto one path
is your call. Answer the guard's shared-checkout reminder with a proof or a
worktree, not a judgment that it looks fine.

Project boundaries alone are insufficient. A declared dependency means group the work
or serialize producer before consumer. Treat strong hidden affinity as a warning.
When evidence is incomplete, reduce parallelism.

## Fork the job, then spawn the worker

The order is fixed: fork the row, spawn the worker with a description naming it, and
only then does the worker take the lease. A spawn whose description names no live row
binds its child to nothing.

1. Record the checkpoint you are handing out: `magus vcs checkpoint -o name` prints
   the revision, plus a dirty-patch digest when the tree is not clean.
2. Fork one job per unit, from flags (`--model`, `--instructions`, `--write-paths`, `--check`,
   `--checkpoint`) or from a record with `magus job fork --stdin` ([reference.md](reference.md)).

   Before every fork, run `magus job fork --stdin --dry-run`: it lists every problem with its code and fix, and writes nothing.
   `magus job fork --schema` prints every field and the newest `api_version`.
3. Spawn the worker with the description `<parent>/<role> <job>`: two words, a parent id and a role joined by `/`, then the job id.
   - A root job has no parent row, so its first word takes any label
     (`orchestrator/feat api-store`).
   - The role is a word for the work (`feat`, `fix`, `review`). A workspace spawn
     rule may restrict it, and its refusal names the list.
   - A title naming a row that no fork or apply validated is refused (`spawn-unvalidated`).
   - Resume first: follow-up on code a worker just wrote goes back to that worker as a message while its prompt cache is warm, at any context size; a fresh spawn is refused (`spawn-warm-worker`), and [reference.md](reference.md#resume-the-warm-worker) says when fresh is right.

Write paths name exact FILES; a glob too broad is refused as MGS3043 unless permitted. The
check is `<target> <project> [-- args]`, never the gate. [reference.md](reference.md)
covers claiming one declaration in a shared file and forking from a leased worker.

A fork refuses a job whose sources regenerate an output outside its write paths (MGS3044).
Add the output to the write paths, or permit it when the root regenerates it after integration.

Render the prompt FROM the row; never type it. `magus describe job <job>` prints the
job's own criteria, boundary and check, plus what the workspace knows and nobody wrote
down.

The guard grades every command a spawn prompt presents in a shell fence or a code span. One
it would deny refuses the spawn. A line that names a command to forbid it ("never ...") is not graded.

### What a spawn prompt leaves out

Spawn prompt carries only: JOB ID, goal and why, decisions made, evidence refs.
Leave out: skill loads, command style, `BAGGAGE` export, write paths, check, how to commit and push, attribution; guard, harness, `magus describe job` supply or enforce each.
Restated guard rule costs every worker tokens, goes stale. Worker keeps missing something -> fix guard rule or its message, never prompt.
Follow-up message to bound worker: only what changed.

Every worker prompt includes its row, its JOB ID, relevant graph evidence, and
any cap the user set for the tree. Require the worker to:

- export `BAGGAGE=magus.lease=<its id>` before it works: the guard grades its writes only
  when that is set;
- preserve unrelated changes, stay inside write paths, and avoid generated outputs;
- run only its assigned magus target, in the foreground with a timeout that covers it, and never end its turn while a run is pending;
- never wait for the build budget. Its check runs with `--budget-wait 0`, so a refused check (MGS3009) returns at once; it commits and files the check as owed, `"owed": "no seat"` in `validation` or its `verification_evidence`, with no output ref. `magus job reap` passes that result and the integration runs the check. Before the budget, its run takes the tree's validation seat, a wait `--budget-wait 0` does not bound;
- never exit its row while it waits on a reply from you: ending its turn with the question as its final text leaves the row open and the worker resumable.

End every spawn prompt with the step that files the result, as the worker's LAST act
before it reports back. `stop-unfiled` refuses a leased child's first stop until it files
one, and a prompt that leaves it out gets a prose report and a row that never
moves. The step: `magus job exit <job> --stdin`, filing the shape `magus job exec <row>` printed.
Never inline the result fields in a prompt; the row prints them filled in.
Keep unresolved risks mandatory.
`unresolved.risks` are caveats on the work; `follow_ups` are work someone must still do.

A worker writes only its own row and the children it forks. Every other store write
is the orchestrator's; a refused worker reports it as an unresolved risk and stops.

After the spawn, the row carries the job:

- A denied worker coordinates and never works around.
- Every row ends in pass, fail, or NO-RETURN, and the root writes which: silence is
  not a pass.
- Fork a scout `--read-only`. A leased scout files its result with `magus job exit`.
  The orchestrator verifies it with `magus job reap`, even when the scout has no check.
  A row ended without a result is recorded no_return.

[reference.md](reference.md) covers bases, read paths, releasing a path, moving a live
job's boundary, how magus ends abandoned jobs, and what `magus job reap` checks.

[Details](reference.md#fork-the-job-then-spawn-the-worker)

## Declare the criteria magus can check for you

A POSTCONDITION is the part of a job's criteria magus grades from evidence the worker
cannot author. It is a check that passed, or paths or symbols changed, present, absent
or unreferenced. Write them in the record's `postconditions`. `magus job reap` refuses pass until
each verifies. [reference.md](reference.md) has the table and the rename pattern.

## Observe through the correct control plane

Run workers non-blocking; block on one only when your next action needs its result.
`magus server status --watch=15s` is for a person, never an agent's background task: an agent waits
for its own run's completion notice.

The root reads `magus describe job <job>` or `magus job watch <job>` only when it needs to know.
Never message a worker to ask how it is going, only to CHANGE what it was handed.
[reference.md](reference.md) covers blocked workers and auditing what a job ran.

## Integrate and verify

The root never builds. The integrator is a role, never a check: spawned `<parent>/integrate
<job>` unisolated in the landing checkout, it cherry-picks, builds, regenerates and commits.
Its merge (`hack/dev/merge-job-branches.buzz --apply`) then recomposes the landing
branch's unpushed commits into one per merged job, each output beside its source, with no
merge commit left and the merged tree byte-identical. A commit a remote ref already holds stays.

Compare store with diff since each checkpoint.
Run `magus job reap <job>` before reading result.
On rejection, return same job and `magus describe job <job>` feedback to worker.
Resolve shared seams and regenerate declared outputs once.
If partition broke, re-plan with `magus affected <target> --plan`.
Validate once per wave. Finish with `magus affected ci`.
[reference.md](reference.md#integrate-and-verify) has the mechanical wait checks and the wave loop.

[Details](reference.md#details-on-integrate-and-verify)
````

## reference.md

```sh
magus agent install --tar | tar -xO -f - magus-multi-agent/reference.md
```

````markdown
# magus-multi-agent reference

The detail behind the magus-multi-agent skill: what a job record may claim, what happens to a job after its spawn, the postconditions magus grades, and how to watch the fleet without interrupting it.

## Contents

- Write paths, claims and checks
- Check the record before the fork
- The exit record
- The root's role
- Resume the warm worker
- After the spawn
- Declare the criteria magus can check for you
- Observe a running job
- Integrate and verify
- Splitting work across agents
- Plan from the interfaces first
- Coalesce what the write sets allow
- Run the graph-engineering loop
- Keep worker records out of the user update
- Make the names gradeable before any job forks
- Set one topology boundary
- Seed the partition with magus
- Fork the job, then spawn the worker
- Details on Integrate and verify

## Write paths, claims and checks

Write paths name FILES: a file, a file the job creates, or a file glob
(`internal/queue/*.go`, `docs/**/*.md`). A directory, a project root, or a glob that
matches one (`api`, `internal/**`) is refused with [MGS3018](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3018/), because it
claims every file under it and so overlaps every job editing anything there.

Two jobs share one file by claiming declarations in it: `<file>#<declaration>`, such
as `internal/agent/catalog.go#SkillVersion`. This is the default whenever two jobs touch
different declarations of a file; `--depends-on` is for two jobs on the SAME one.

- A claim names one file, never a glob.
- The file needs a diff driver (`magus doctor` lists the managed ones); otherwise
  fork refuses with [MGS3031](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3031/).
- The word must name exactly one declaration of the file. `ctx` or `String` names every
  line that holds it, so fork refuses it with [MGS3031](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3031/) and prints words that
  name one each. A word that names none is accepted, because the declaration may not be
  written yet; check its spelling.
- A fork refused with [MGS3032](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3032/) (another checkout holds the file) prints the
  claim pair it computed: the declarations the holder has touched so far, and the symbols
  the new job's postconditions name, with whether the two are disjoint. Re-fork both rows with the
  pair, or follow the other advice it prints. Neither row is written for you.
- A project's magusfile or magus.yaml is never held whole: fork refuses it with
  [MGS3036](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3036/) and lists its claims. Inside the `magus\project({...})` call, and
  in magus.yaml, a claim is a key path: `magusfile.buzz#project.targets.test` holds only
  the `test` entry of `targets`, `magus.yaml#jobs.stale_after` one job setting.
  A job holding the file through a glob (`**/*.buzz`) narrows to the keys and declarations
  its first write changes and releases the rest. A fork refused over a held one opens one
  release request for the holder (`magus session attention`).
- Two jobs that must edit the SAME declaration still have one owner. Give it to one
  job, or order them with `--depends-on`. Claiming the whole file, or a glob over its directory, is
  what serializes every other job that needed one function in it.
- Deleting is a valid route. When removing a code path, flag, fallback or test reaches
  the goal, the job that owns that declaration deletes it and declares `absent`
  beside it; no job adds a parallel path beside one it replaces.

The check is `<target> <project> [-- args]` with the `magus run` implied (`"test ."`,
`"go-test api -- -run TestStore"`), never the gate or a target that chains to it.
A record's check may name a Buzz script instead, `{"script": "<probe>.buzz"}`, which a
run of `magus buzz --record <probe>.buzz` satisfies.

Fork with `client` (`magus\workspace().putJob`) from an agent, or `magus job fork` from a
terminal: the same store and the same authorization either way, so a
job forked by hand and one an agent forked are indistinguishable to everything that
reads them. A worker holding a lease forks its own units the same way, naming its
job with `--parent` and paths inside its own.

The same checkpoint is what a later incremental re-review diffs from (see the
magus-change-summary skill); review time and pickup time read the same object.

## Check the record before the fork

`magus job fork --stdin --dry-run` runs the fork's validation and writes nothing. It lists
every problem at once, each with its code and the edit that clears it, and exits 1 while any
remains. Fix every listed problem, then fork the same record.

A problem whose edit is one postcondition or deviation also carries it as `problems[].postcondition` or
`problems[].deviation` in `-o json`; magus never applies them. Under `ci.remote_gate`, one glob
deviation per target (`test *`) settles it; a postcondition the guard denies ([MGS3040](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3040/)) takes it too.

A glob write path past `jobs.max_claim_files` (default 50 files) or `jobs.max_claim_projects`
(default 1 project) is refused as [MGS3043](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3043/). Name the files the job edits. A sweep
that really needs the whole glob permits it in the record:

```json
"deviations": [{"code": "MGS3043", "subject": "**/*.go", "reason": "renames the type everywhere"}]
```

Only [MGS3043](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3043/), [MGS3044](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3044/) and [MGS3045](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3045/) can be permitted. The
subject is the write path, the output path, or `target project` for MGS3045. A deviation on any other
code is refused. Magus checks that the reason is not blank; a reviewer reads it.

## The exit record

A worker files its result as its last act:

```sh
magus job exit <job> --stdin <<'EOF'
{"api_version": "safetyscissors.job-result/v1alpha2", "job": "<job>",
 "changed_paths": ["api/store.go", "api/store_test.go"],
 "validation": {"command": "magus run go-test api -- -run TestStore", "output_ref": "<ref>"},
 "verification_evidence": [{"gate_id": "go-test", "output_ref": "<ref>"}, {"gate_id": "lint", "output_ref": "<ref>"}],
 "descendants": [],
 "unresolved": {"risks": ["what is left, or what the worker could not verify"]}}
EOF
```

`validation` carries one command. `verification_evidence` carries one `{gate_id, output_ref}` per gate
the brief names, so each gate keeps its own ref.

A check its worker found no seat for is owed, not run: `"validation": {"command":
"<the check>", "output_ref": "", "owed": "no seat"}`, or the same `owed` on a postcondition's
`verification_evidence` entry. `magus job reap` passes the result with the postcondition marked
`[owed]`, and the integration that merges the branch runs it. "no seat" is the only
reason, and an integration may not owe its own checks.

## The root's role

The guard judges the root by the live lease, never by the session's history. The root
orchestrates while a row it handed out (a fork the job store showed, or a row a titled
spawn bound) is declared, running or exited; once every one has passed or failed, it is
judged as any session is.

- Integration is one class: merge, rebase, pull, am, reset, stash, restore, checkout,
  `switch -c`, cherry-pick, add and commit. A plain switch, a branch, `worktree add`,
  a push and the job verbs are orchestration.
- The root may take ONE row: `magus job exec <row>` makes it that row's holder,
  under the row's write paths and check. It spawns nothing while it holds the row, and
  `magus job exit <row>` returns it to orchestrating whatever other rows still hold.
- A root holding a parentless row may still run the gate.
- When no spawn can pass, such as a harness the model-tier declaration maps no model
  for, the groundwork refusal names `magus job exec <row>` instead of a spawn.
- While ./magus is older than its sources or absent, the root rebuilds it itself:
  `./magus run go-build .` or the bootstrap, alone on its line.
- A refusal repeated after a role change or a rebuild prints its new remedy in full.

## Resume the warm worker

Follow-up work on code a worker just wrote, a regression fix or a review round, goes back
to that worker as a message while its prompt cache is warm. Context size is not cost: a
resumed worker reads its context at the cache-read price and has already oriented, while a
fresh agent pays the prefix and the orientation again.

- Name the link: `follows: <job>` in the new job's record. A job sharing a write path with
  an ended job is linked without it.
- The guard refuses a fresh spawn for a linked job while the ended job's worker is inside
  the prompt-cache TTL (`spawn-warm-worker`). The refusal names the agent to message and the
  TTL left, and says where the TTL came from: the provider's 5-minute default, or
  `agents.prompt_cache_ttl` in magus.yaml for a host on the one-hour cache.
- A fresh spawn passes once the TTL has passed, or when the warm worker's context is within
  10% of its model's long-context price step.
- When the old context is wrong for the job (it read code the job replaces, or it is
  stuck), fork with `--new-worker <reason>`, or set `agent.worker` to `{"type": "new", "reason": ...}` on the record. A context that is only large is
  not a reason: at 300k tokens read from cache a resumed worker still costs less
  than a fresh one at 70k written.

## After the spawn

The checkpoint you recorded is what you HANDED the job; the base it LANDED ON is a
separate fact. Hosts that isolate workers in per-worker trees routinely branch them
from an older revision than the tree you partitioned, and every diff-since-checkpoint in Integrate and verify
silently lies when the recorded base is not the real one.

- A worker whose spawn title names its job (`<parent>/<role> <job>`) is bound and
  records its base on its first call. Any other worker runs `magus job exec <its id>`
  once to record it.
- The guard binds the caller that ran it, keyed on the host's session and subagent
  ids. Workers sharing a tree each hold their own lease, and none binds you. Nothing to pass: the
  CLI cannot tell a subagent from its parent, which is why the binding is the
  guard's, and a host that names neither id binds the checkout for every caller like
  it.
- The answer is a status on the row: match, revision-match (same revision, different
  uncommitted patch), diverged, or unknown. A reading names both tokens and the next
  step.
- It is a FACT, not a gate: every status records, diverged included, because refusing would leave the orchestrator
  with no record that a worker went to the wrong base, which is the one case the
  record exists for.
- Acting on it is yours. Respawn from the right revision. Or have the worker
  materialize the files it builds on from the intended one, and re-fork the job
  with the right checkpoint. Materialize with `git show <rev>:<path> > <path>`, verifying
  each blob against `git rev-parse <rev>:<path>`. A worker
  that edits stale content without noticing reports clean validation against a tree
  nobody ever merges.

Name any fact that will READ as drift to the worker's snapshot (a project deleted
this session, a rename, an index regenerated underneath it). Never write a generic
"expect drift" line, which only primes the worker to dismiss real
anomalies: the specific fact is what keeps unexplained tree state from costing
an investigation or a helpful revert of something correct.

Write paths bound READS too: a worker may read its projects and what they declare
`depends_on`. When a worker must READ something it must not WRITE, put that path in the
row's `paths.read` instead of widening `paths.write`: one list cannot say
both, and widening the write paths to open a read is how two workers end up owning
one file.

Ownership ends when EDITING ends, not when the worker exits. A worker done writing a
contested path announces the release at once, then carries on validating. It shrinks
the job's `paths.write` with another `client` (`magus\workspace().putJob`) write, or messages
the orchestrator if the host supports it. A waiting job
starts against the released file while the first is still running tests, which
is most of a worker's lifetime; holding every path to exit serializes agents on
time they spend not editing.

That write records each dropped path with its digest at that moment. Hand the digest
to the job taking the path over. One that no longer matches at verification means the
waiter built on a tree the releaser never saw.

Moving a live job's boundary is yours. Change its record and run `magus job apply -f
<file>` (`-f -` reads stdin).

- The record is the whole spec: one write widens or revokes write paths and adds
  postconditions, and the job keeps its state. A re-fork would hand a taken job out again as
  declared.
- `--dry-run` prints the spec diff and writes nothing.
- A check you find the job owes, mid-flight or after its exit, is a postcondition you add this way.
  The write bumps the job's `generation`, so its check must run again before
  `magus job reap` passes: the wait refuses evidence filed earlier and prints the check to
  rerun.
- A revoked path is recorded as a release with its digest. The worker's next write
  there is refused, naming the revocation.
- Ending a whole job stays `magus job exit <job>`. A worker never widens: its refusal
  names `magus describe job` and tells it to ask you.

A job that ended is retried by forking its id again, `magus job fork <id>`. That starts
its next attempt and folds the one that ended into the row's `prior`: its unmet postconditions,
violations, the guard's denials, unresolved risks and failing run refs, which
`magus describe job` prints for the next holder. A new id loses that history. magus never
retries on its own; it marks an attempt not retryable when repeating it unchanged cannot
help, and names what changes first: widen with `magus job apply`, edit the config, or
decide it yourself. Then fork it, or do the job locally. A spec change bumps the row's
`generation`, and `magus job reap` never passes evidence filed at an earlier one: rerun the
check it names. `max_attempts` on the record caps the forks; past it a fork is refused
until its record raises the cap.

Advance the row on every state change. `magus ls jobs` then shows which live jobs
claim intersecting `paths.write` and how long since each row was touched. A reported
overlap is a pair you either intended or must repartition.

magus ENDS a live job itself, as `no_return` with an `end_reason`, on every read of the
store when it can prove nobody holds it:

- an ancestor ended;
- the checkout `magus job exec` took it in no longer exists;
- it is still `declared`, nobody ever took it, and it was not updated within
  `jobs.stale_after` (default 2h, `0` for never). A root outlives children still working under it;
  the guard noting somebody else's write in a job's paths does not count as an
  update.

Each ended job prints `ended <id>: <reason>` on stderr. So remove a worker's worktree
only once its job is done, and advance a root you are still using. What magus cannot
prove it leaves live, and ending those stays yours. A taken job that went quiet reads
`stale`, one past its timeout `overdue`, each with `magus job exit <id>`.

`--timeout <duration>` on fork is OPTIONAL and unset by default. Past it the guard
denies every write graded under that lease, and its paths stop blocking other jobs.
The row stays live until you end it. A job with acceptance criteria needs no bound: the postconditions end it, and a timeout only helps where a stuck worker
would otherwise hold paths nobody else can write.

`magus job reap` holds a writing job's `changed_paths` to the diff magus observes since
its checkpoint:

- Every claimed path must be in that diff, and something in it must be inside the
  write paths.
- A diff it cannot read FAILS, so fork writing jobs with a checkpoint.
- It refuses pass while any descendant is still live.
- It grades a child against its own symbol postconditions and its ancestors'.

The guard grades each write of a worker that exported `magus.lease` against these rows
and denies one outside them, naming the owner. A writer magus cannot attribute is only
ADVISED, and every uncertainty fails open: a seatbelt, not a sandbox.

So a denied worker COORDINATES and never works around. A worker refused a build, a
regeneration or a target outside its check names it in its result: the checkout's
integrator, the subagent spawned `<parent>/integrate <job>` in that checkout, runs those, never
the worker and never the root. Ask the orchestrator to
re-partition, or have the owning job release the path, then retry. Editing
anyway from an un-enrolled shell, or dropping the lease id to buy advisory
treatment, turns a denial you could have acted on into a collision nobody sees
until integration. Step 1 of Integrate and verify checks the same boundary against
the checkpoint: the half that does not depend on a worker cooperating.

A read-only job carries an abbreviated row: no write paths, no deny paths. Fork it
`--read-only`: `magus job fork` refuses a row naming no write paths otherwise. An
empty write set bounds nothing, and a writing row that changed nothing never passes.

To verify a read-only scout with a script, fork it with
`--stdin`, run the probe with `magus buzz --record` after the fork, and cite its
printed ref as the result's `output_ref`:

```sh
magus job fork --stdin <<'EOF'
{"api_version": "safetyscissors.job/v1alpha1", "id": "api-store/callers", "parent": "api-store", "read_only": true,
 "criteria": "no caller outside api names AccountStore",
 "check": {"script": "probes/callers.buzz"}}
EOF
```

A scout returning findings can file them without a check. A leased scout uses
`magus job exit <job> --stdin` to submit the result. Its orchestrator reads it
with `magus job reap <job>` and judges the findings. An unbound caller can
finish a read-only job on submission when it has no check, postcondition or
unresolved risk. Ending it without a result records no_return.

Every row ends in pass, fail, or NO-RETURN, and the root writes which: silence
is not a pass, and a worker that dies, stalls, or is killed is a different state
from one that failed its criteria.

Acceptance criteria must be observable. Prefer named tests, generated
artifacts, diagnostics, API behavior, or specific review checks over phrases such
as "works correctly." A child that hands work on remains responsible for evaluating
its descendants before reporting upward. The root still verifies the combined
result independently.

## Declare the criteria magus can check for you

A job's acceptance criteria are prose a reader grades. A POSTCONDITION is the part magus grades
itself, from evidence the worker cannot author. `magus job reap` refuses to record pass
until every one verifies.

- Postconditions are data: write them in the job record's `postconditions`, never as flags.
- `magus job fork` refuses a job that writes and declares neither a check nor a postcondition.
- `client` (`magus\workspace().putJob`) takes the same `postconditions` array.

A record on stdin declares a `paths` postcondition and two `symbol` postconditions:

```sh
magus job fork --stdin <<'EOF'
{"api_version": "safetyscissors.job/v1alpha1", "id": "api-store/migrate", "parent": "api-store", "model": "<model>",
 "criteria": "accounts move to the new store; nothing names the old one",
 "paths": {"write": ["db/migrations/*.sql", "api/migrate.go"]},
 "check": {"target": "go-test", "project": "api", "args": ["-run", "TestMigrate"]},
 "postconditions": [
   {"id": "migration", "kind": "paths", "expect": "changed", "paths": ["db/migrations/*.sql"]},
   {"id": "store", "kind": "symbol", "expect": "present", "symbols": ["AccountStore"]},
   {"id": "gone", "kind": "symbol", "expect": "absent", "symbols": ["LegacyAccountStore"]}
 ]}
EOF
```

A postcondition names WHAT it examines and what must be true of it:

| kind     | expects                                         | read from                                      |
| -------- | ----------------------------------------------- | ---------------------------------------------- |
| `check`  | `passed`                                        | a recorded run, captured after the declaration |
| `paths`  | `changed`, `present`, `absent`                  | the diff since the checkpoint, or the tree now |
| `symbol` | `changed`, `present`, `absent`, `unreferenced`, `signature` | the knowledge graph, below file granularity |

One entry reads `{"id": "gone", "kind": "symbol", "expect": "absent", "symbols": ["LegacyAccountStore"]}`.
Each kind has a default expectation (`passed` for a check, `changed` otherwise), so the
common postcondition names only its kind and subject.

Reach for `symbol` + `unreferenced` when partitioning a rename: the REMAINDER instruction made
checkable. Split per project, and the callers in no project belong to no job. Every
job passes and the rename is unfinished.

- Grade it while the old name is still defined. The graph counts references into a
  definition; once the definition is gone, `unreferenced` FAILS rather than guess.
- The job that deletes it declares `absent` beside a check that builds the callers.

Every kind reads what magus already holds, which makes a postcondition a contract, not an
attestation. There is no postcondition for "this command exited 0", deliberately: magus
did not record that run and cannot attribute it, so it would be the easiest postcondition to
satisfy falsely. Declare a target and use `check`.

The worker's own `changed_paths` is its account, never the evidence. The diff and the
tree are read in the checkout that took the job, so wait from your own tree while the
worker's still exists. An observation magus could not MAKE fails the postcondition: otherwise the cheapest way past
a postcondition would be to break the observation.

Ask where a job stands without advancing it:

```sh
magus describe job <job>
```

It prints where each postcondition stands beside the terms: the same grading `magus job reap`
does, recording nothing. Use it instead of asking a worker how it is going.

SEQUENCE postconditions with `depends_on` between them; a failed prerequisite propagates. Do
NOT nest them: a postcondition that wants children is a JOB that wants splitting, which the instructions above cover. Flat postconditions keep
the job tree the only hierarchy with an owner.

Run workers non-blocking by default. Block on one only when your next action needs its
result. An agent spawned only to wait, poll, or repeat the root's discovery is not an
edit job and spends budget for nothing.

## Observe a running job

Use the provider's task view for agent state and completion. For job progress,
read the events in `magus job watch <job>`. It combines recorded calls,
runs and changes under the write paths. A contested path credits neither holder.
Use `magus describe job <job>` for completion and the console link for a
person following the job. Message a worker to change its assignment.

A worker blocked on input or approval raises a request from a
`magus buzz` script and keeps its row open:

```buzz
_ = magus\session().raise(magus\AttentionRaise{ summary = "Which flag name?" });
```

The guard's after-call hook files it under the worker's identity, so leave the
run's output unsilenced for the hook to read. A request no hook filed is listed
as unverified. Across worktrees, `magus session attention` lists the
repository's requests. Its `-q` form exits 1 when empty.

Only a person answers, with `magus session attention answer <id> <text>`.
The orchestrator never does. A worker whose own request no longer needs an answer
calls `magus\session().withdraw` with its id and a `magus\AttentionReason` that
sets exactly one of `evidence`, `job` or `repeats`.

Audit runs across worktrees with `magus session --since 2h -o json`.
Each invocation records target outcomes and the caller's claimed lease,
spawner and parent span. An empty lease leaves the run unattributed.

Revisit ownership and ordering when a new dependency, repeated failure or
resource conflict affects the plan. Pause the affected branch and update its
jobs. Tightening a running worker's constraints requires cancelling and
respawning it. Use current status before acting on a process.

## Integrate and verify

`magus job reap <job>` checks what is mechanical before you read a result:

- every changed path inside the declared write paths and outside the denied ones;
- a change set that is not empty on a row that writes;
- the descendants the store carries;
- the output ref, bound to a run of THAT JOB'S OWN CHECK which the store recorded
  as PASSING. There is no `passed` field on the result: wait reads the
  ref's own recorded attempt from the output store and derives the outcome from
  it, never from what the worker claims.

A rejection sends the work back to the same job. Read `magus describe job <id>`
for its feedback and current write paths. Have the worker correct the result, or
give a fresh worker that job and its brief. File the corrected result and run
`magus job reap <id>` again before accepting the work.

A job that verifies is recorded `pass`. A rejection exits 1 naming every violation;
a result that will not decode exits 2. A holder does not verify its own job, or a
sibling's. Then reopen the evidence yourself (`magus query output <ref>`).
Wait proves the ref names a passing run of this job's own check, never that the
work meets the job's POSTCONDITION. A worker's prose about its criteria is not that evidence.

Also: resolve cross-job API changes centrally; regenerate declared outputs once
after source converges; re-run `magus affected <target> --plan` over the actual
diff and stop parallel integration if the partition broke; read
`magus diff --impact` as context never a verdict (empty section means
nobody could measure it, not that nothing was found).

The integrator does not hand the reviewer the workers' history. After merging and
regenerating, `hack/dev/merge-job-branches.buzz --apply` recomposes the commits the
landing branch made above its base: one commit per merged job branch, in merge order,
a declared output in the commit of the first job whose source its target reads (per `magus describe file`), and no merge
commit. Each subject joins that job's heaviest worker clauses with `;`, within 72 characters. A commit a remote
ref of the branch already holds is never rewritten, and a tree that differs after
recomposing fails the merge. Per-commit detail is lost on purpose: main
squashes each PR anyway, and the PR branch is what a reviewer reads.

Validate once per wave, not once per fix: after a failed full run, reopen it and
rerun only the failing tests (runner filter after `--`) until green, then the full
suite once; name an outside-reason failure once and do not rerun it; a failing set
that repeats unchanged stops the wave. Finish with `magus affected ci`.

## Splitting work across agents

Count the WRITE SETS your change needs (the distinct groups of files to edit), not the
projects it invalidates. Getting this backwards is the standard fan-out failure. A
one-line edit in a central package invalidates half the workspace and is still one
edit; fanned out, it puts several agents on one file.

`magus affected <target> --plan` partitions VALIDATION: which targets to run, grouped
for runner balance. It is neither an edit assignment nor a proof of write isolation.
So it can veto a fan-out and never license one. One shard means keep the work local.
Several mean the testing parallelizes, and the editing is still your question.

Before any edits exist, the shard plan is empty and proves nothing. Finding the
candidate paths IS the partitioning work, done with the graph, not by intuition:

```sh
magus graph build                           # first in a fresh worktree, or refs answers "unknown, not absent"
magus refs <symbol> --occurrences -o json   # every edit site, column-precise
magus explain <node>                        # one node's edges and blast radius
magus affected ci --plan --stdin            # plan PROPOSED paths, before editing
```

Respect the host's delegation permissions and the person's instructions and budget.
If the host requires an explicit request, check for one before spawning.
Keep the work local when permission is missing or the person asks you to work alone.

What costs is unbounded fan-out, not fan-out: a hand-on without a shrinking scope,
a job with no criteria, a design model on mechanical edits. Say what a round
costs when the user is deciding, and prefer the smallest fan-out that covers the work.

Fan out only after the collision check below REPORTS the jobs disjoint; looking
separate is not that check. With only one coherent write set, keep the work local.

The root agent owns the goal, the budget, the topology, integration and final
verification, and never hands those out. Above the root is the human in the loop. What
lands, what is published and what a round may spend are the person's calls: the root
reports to them and does not decide them.

While a row it handed out is live, the root does no groundwork: no reading, searching or editing
of source, no runs of its own. It plans from the graph and moves jobs; a scout and integration are jobs.
The guard enforces this by role, and the role is the live lease: the root may take ONE row with
`magus job exec <row>` until `magus job exit <row>` ([the root's role](reference.md#the-roots-role)).

## Plan from the interfaces first

Before any partitioning, the plan lists its interfaces in one table. An interface is
anything two pieces of work both touch: a function, a type, an event, a file's row
shape, a config key, a command's arguments. One row each:

| column | holds |
| --- | --- |
| name | the symbol as `magus refs` resolves it, or the key, flag or row shape |
| file | the one file it lives in, with no consumer's code in it |
| signature | the declaration, as the index renders it |
| stub | one sentence: what it answers correctly, what it refuses and with what message |
| test | the test that runs the stub |
| filled by | the chunk that replaces the body, or `final` when the stub is the body |
| used by | the chunks that call it |

An honest stub is a minimal real implementation: it answers what it can correctly and
refuses the rest loudly. It is never a panic, a mock or a zero value, which pass
a consumer's check and then fail in the integration run. A stub that needs more than a
screen of code is too wide: cut the interface thinner. Only an interface edge yields to a
stub. A shared file or a behavior edge stays an order.

Then cut chunks in these six steps, in order:

1. Moves and renames first, alone, while nothing else is open.
2. One contract chunk per layer a single narrow run can check. It writes the `file`
   column and the tests, and switches no caller.
3. One filler chunk per row not marked `final`, writing that row's file.
4. One consumer chunk per group of files that share no file with another group. A file
   two groups need goes to one of them, or to the integration row if both only add to it.
5. Each chunk's check runs its own side against the stub, never through a sibling chunk.
6. Last: deletions, steps a person takes, and anything outside the repository.

Fork the contract chunk first. When it passes, run `magus graph build`, then fork every
filler and consumer at once, each naming the contract in `depends_on`. A consumer never
names a filler: if it must, step 5 failed for that pair and the two run in order.

## Coalesce what the write sets allow

Disjoint write sets LICENSE parallelism; they do not require it. Every worker carries
a fixed load before it reads a line of the diff (system prompt, instruction
file, routing index, skills, its own graph queries), so ask whether each unit is big
enough to be worth one.

- A depends-on chain is ONE worker in sequence, not two workers in turn.
  Two is two loads for one unit of work, and the second starts by rediscovering
  what the first just learned.
- For the rest, read the grouping metric (`magus\workspace().grouping` through `client`,
  or `grouping history` in `magus describe job <job>`) and weigh each measured shape
  against the others: chained, split and solo each report the load before a
  first write and the context, wall time and collisions per group. It reports
  and never decides; a person writes any standing grouping policy.
- Where the lens answers unknown, apply these defaults and say in the plan that you
  did. Merge small disjoint units inside one project. Spawn only when more than one
  independent unit survives the merge. Fill idle root time from that pool, never by
  splitting finer.

## Run the graph-engineering loop

Prove it before you plan it. A claim a plan or brief rests on cites the output ref of
a run that settled it. A guess nobody ran stays out of the plan.

The loop: state the goal and acceptance criteria, partition, hand out, observe,
evaluate against the evidence, revise ownership or ordering, then integrate. Graph engineering
is a natural evolution of loop engineering: it improves the partition, never replaces the loop.

Acceptance evidence is an output ref the root reopens (`magus query output <ref>`),
never a worker's prose: a worker that ran a filtered subset, or restated its criteria
into ones it passed, reports success either way. No job is complete until its criteria
and assigned check pass, and the root, not a worker, decides whether the top-level goal
is complete.

## Keep worker records out of the user update

Read a worker's structured result, not its whole event stream. Keep its job id,
outcome, changed paths, validation refs and unresolved risks; reopen the relevant
evidence when verification needs it. Persist the complete JSON or JSONL in the
host capture or result file. Do not echo it into another tool call or the reply.

For a job validation, select the fields you need with an output template.
Inspect individual permitted deviations only when they affect a
decision; `--dry-run` text intentionally previews the full record. Prepare the
spec once in a scratch file (`job_spec` below); do not retype its full exception
list on every retry:

```sh
magus job fork --stdin --dry-run -o 'template={{range .problems}}{{.code}} {{.message}}{{println}}{{end}}' < "$job_spec"
```

Tell the person what changed, what passed, what remains unverified, and any decision
they need to make. A routine claim, handled denial, or recorded deviation is not an
update; collapse repeats into the current blocker and next action. A waiver that skips
validation or accepts a material risk gets one plain sentence and its evidence link,
never pasted waiver objects, claim lists or guard transcripts.

## Make the names gradeable before any job forks

The table's names are the ROOT's before any edit. Add the EXISTING symbols each must
reuse, not restate.

Workers implement the names they were handed and never coin a public one. A name
invented at each call site is how one concept ends up with five spellings, and how a plan that says "collapse two state types into one" ships
a third: each site made a locally sensible choice and nobody owned the set.

Then make the declaration gradeable, so the names are a contract, not a suggestion:

- `symbol` + `present` for each new exported name.
- `symbol` + `absent` for the name a second copy would predictably take beside a
  symbol the work must reuse. No gate grades reuse itself: `present`
  holds for a symbol that existed before the job began, and a reference count
  cannot tell the defining file or an import from real use.
- `symbol` + `unreferenced` for each helper the shared API replaces.

A job that adds or changes an exported API gets `symbol` + `signature` postconditions by
default. A stub job lands the stub, and the root runs `magus graph build`. The root
then forks the `signature` one empty. The fork records the indexed stub as the
contract, beside a `changed` one on the same name.

A job's `breaks` list names the flags, JSON keys, exported symbols or stored formats
you approved it breaking. A worker that finds a break outside it stops and reports.
Each unreferenced symbol `magus job fork` lists in the write paths
(`deletion_candidates`) or `magus job reap` reports is finished or deleted. Confirm
first: the graph cannot see reflection, interface dispatch or outside consumers.

Check each declared name with `magus refs` before forking. A bare name that resolves
to more than one definition is graded against one of them, silently.

This applies with zero workers. A solo change across several call sites is a one-job
tree. Skipping the declaration because nothing is forked is the same failure: write
the table, check it with `magus refs` when the edits land, then report the change done.

## Set one topology boundary

Before spawning, state the topology: the model per job, and whether isolated worktrees are available.

- Fan-out and depth are not capped unless the workspace sets a cap. Spawn as many
  jobs, nested as deep, as the partition supports.
- A limit exists only when magus.yaml's `jobs` section sets one. Read it with
  `magus config view` or `config`. `max_depth` and `max_live` make
  `magus job fork` refuse past them, naming the key; `default_timeout` bounds a fork
  that names no `--timeout`. Honor a cap the user states the same way.
- Editing costs the workspace nothing. Executing work takes a seat in the machine
  budget: a job's check, `magus job fork` while it validates the row (1 slot and
  2 GiB, read-only rows included), and `magus session --brief` at session start. A
  read on a stale symbol index starts a background refresh whose indexers claim seats
  too. A run kept out waits in its own call up to `budget_wait` (default 30m;
  `--budget-wait 0` refuses at once, MGS3009) and names who holds it; a fork waits the
  same way. A spawn into a full budget says how full, unless the row is read-only with
  no check.
- Every claim under a lease takes the job tree's validation seat first:
  `jobs.max_validations` runs at once per tree, default 1. A claim past it waits for a
  sibling's run with no bound, and `--budget-wait 0` does not refuse it. Serialize
  validations that share a worktree, even when their write sets are disjoint.

Assign the check from the pipeline the workspace composed, not from convention.
`magus describe target ci <project>` names what `ci` chains and in what order.

- A job gets the narrowest check that covers its edits: the target from that
  decomposition. Scope it to the job's own tests with the runner's filter after `--`
  where one exists. A go test check naming exactly the packages of the write paths
  (`go::go-test . -- ./pkg/... -run 'Store'`) may filter their tests too. Never the full suite.
- The integration job owns the full `go-test` and `lint`, and runs every check a merged
  worker filed as owed. The integrator re-runs the described order, and `magus affected ci` re-proves the whole composition.

A job's check is that narrow target, never the gate. The root gates ONCE, in its own
tree, after every unit lands.

Decide each job's validation PLANE with its target. Some worker environments cannot
execute magus at all, such as an isolated tree with no usable binary. Such a worker cannot validate what it
writes. Mark that job's check ROOT-DEFERRED when you fork it:

- the worker writes the tests, stops at the static checks its environment does run,
  and says so;
- the root executes the job's target centrally before verifying. Otherwise each
  worker reports "done" with nothing executed, which `magus job reap` refuses to pass.

A worker may fork part of its own job. It may not hand it out without shrinking the
problem; that shape does not terminate. These instructions give it a
definitive end without capping depth:

- **Every level narrows.** A child's scope is a strict subset of its parent's. A
  worker that would hand on its whole job does the work instead.
- **Every job carries acceptance criteria down.** A child inherits its parent's
  criteria plus its own. A job nobody can evaluate cannot end; that, not the nesting,
  makes depth dangerous.
- **A retry is `magus job fork <same id>`, never a new id.** The next holder reads the previous
  attempt in `magus describe job`, never a transcript. One marked not retryable names
  what changes first (`magus job apply` to widen, a config edit, or you). Make it, or
  do the job locally; never re-fork it unchanged.

  A postcondition unmet twice marks it so: the root re-scopes the job, or serializes it behind
  whatever keeps breaking it: two jobs with an undeclared dependency can break
  each other's criteria and alternate forever until the budget ends it.
- **Whatever the parent does not hand out, the parent still owns.** A strict subset
  leaks by construction. Split "no caller of X remains" into per-project jobs
  and the callers in no project belong to nobody. Carry a remainder row at each level and close it explicitly.

START EVERY SPAWN AT THE ECONOMY TIER, and SAY which model you picked. Move a job up
only for work the table below assigns higher. The fit still runs both ways: an
ambiguous API boundary does not get the cheapest model because it looked like less
work.

Naming it is the checkable half: every spawn names a model, or an agent definition
that names one.

- Inheriting the parent's model ON PURPOSE is fine and often right, such as a hard review under a cheaper coordinator.
- Inheriting it BY OMISSION is the failure. A host defaulting to "same as the parent"
  makes every unnamed spawn the most expensive one, and records no choice.

When the tier is unclear, start at routine. A job that fails its criteria there is
re-forked one tier up, not retried at the same one. Routine is a starting
point, not a ceiling: same-strength offload is legitimate.

Tiers are the workspace's: a magusfile enum (`magus\modelTiers`) maps each to every
harness's model alias, and the guard compares a spawn's tier by rank. `--model` takes a tier
or a model. magus never picks a model live: re-fork to change a tier.

| Shipped tier | Assign |
|---|---|
| frontier | work moved up after it failed its criteria at design |
| design | architecture, ambiguous ownership, public APIs, migrations, security, integration |
| bounded | isolated implementation with a clear contract and a bounded set of projects, and tracing behavior through code |
| bulk | routine work whose scope is too large for routine's context cap, which `magus job fork` advises |
| routine | mechanical edits, fixtures, docs, inventory, and lookups the graph answers (exists, depends-on, is-generated) |

If the host cannot select models or reasoning effort, keep its default. Tool access
is a separate axis: evidence gathering, scouting, and review get read-only tools
where the host offers them. Never downgrade the root integration pass or final
release gate.

To prove something, brute-force it at routine: fork one read-only job per claim, input
or variant, all at once, each with a script check so `magus job reap` can pass it.
Spawn the `magus-scout` agent for each where your harness installed it. Each reports its
command and output ref, so evidence settles the claim and not a worker's reading.
The design tier only reconciles the claims where workers disagree.

Keep routine jobs short-lived. The brief points at evidence (paths, output refs, the
row) and carries no transcript. Some providers raise a tier's price past a prompt size.
Where the brief names that size, the worker reports and stops before passing it.

Nesting is allowed when the host supports it, but it creates no new budget and no
private ownership map. A child reports its proposed descendants to its parent before it
spawns them. The store carries each with its parent, model, criteria and write paths.

Descendants inherit the ancestor's deny paths and may subdivide only its write paths. A
cap the user sets applies to the whole tree, not once per parent.

Keep one integration owner per landing checkout, the integrator, never the root. A
child coordinates its descendants but may not accept changes outside its own job or
relax the root's criteria.

## Seed the partition with magus

Choose the target that will validate the work. `ci` is the release gate, but any
target `magus affected <target>` accepts can be planned:

```sh
magus affected <target> --plan
```

For a proposed change whose paths are known but not yet edited, plan those paths
instead of the current diff (`--stdin --plan`, one repo-relative path per line).
Read the JSON fields `count`, `max_parallel`, `source`, and `matrix`.
Use a shard only as the first partition. If paths are unknown, query the task's symbols,
files, and projects before producing a stdin plan.

## Fork the job, then spawn the worker

The order is fixed: fork the row, spawn the worker with a description naming it, and
only then does the worker take the lease. A spawn whose description names no live row
binds its child to nothing, so every write it makes is graded as
an editor magus cannot attribute.

1. Record the checkpoint you are handing out: `magus vcs checkpoint -o name` prints
   the revision, plus a dirty-patch digest when the tree is not clean.
2. Fork one job per unit, from flags:

   ```sh
   magus job fork api-store --model <tier or model> \
     --instructions "accounts move to the new store; nothing names the old one" \
     --write-paths 'api/store.go,api/store_test.go,db/migrations/*.sql' \
     --check "go-test api -- -run TestStore" \
     --checkpoint <checkpoint>
   ```

   Or fork from a record with `magus job fork --stdin`, the form that sets them;
   [reference.md](reference.md) shows one.

   Before every fork, run `magus job fork --stdin --dry-run`: it lists every problem with its code and fix, and writes nothing.
   `magus job fork --schema` prints every field and the newest `api_version`.
3. Spawn the worker with the description `<parent>/<role> <job>`: two words, a parent id and a role joined by `/`, then the job id.
   - A root job has no parent row, so its first word takes any label
     (`orchestrator/feat api-store`).
   - A child reads `api-store/fix migrate`; the guard resolves the job as `migrate`,
     else `api-store/migrate`.
   - The role is a word for the work (`feat`, `fix`, `review`). A workspace spawn
     rule may restrict it, and its refusal names the list.
   - A title naming a row that no fork or apply validated is refused (`spawn-unvalidated`).
   - Resume first: follow-up on code a worker just wrote goes back to that worker as a message while its prompt cache is warm, at any context size; a fresh spawn is refused (`spawn-warm-worker`), and [reference.md](reference.md#resume-the-warm-worker) says when fresh is right.

Write paths name exact FILES; a glob too broad is refused as MGS3043 unless permitted. The
check is `<target> <project> [-- args]`, never the gate. [reference.md](reference.md)
covers claiming one declaration in a shared file and forking from a leased worker.

A fork refuses a job whose sources regenerate an output outside its write paths (MGS3044).
Add the output to the write paths, or permit it when the root regenerates it after integration.

Render the prompt FROM the row; never type it. `magus describe job <job>` prints the
job's own criteria, boundary and check, plus what the workspace knows and nobody wrote
down: the projects the write paths reach, the declared
output globs that land inside them, the paths a sibling job is holding, the build
inputs and workspace configuration that have one owner, and the projects that
change alongside the leased ones without declaring a dependency. Two renders of one
row are byte-identical; hand-typed prompts are not.

The guard grades every command a spawn prompt presents in a shell fence or a code span. One
it would deny refuses the spawn, since the worker runs its prompt's
commands as written. A line that names a command to forbid it ("never ...") is not graded.

### What a spawn prompt leaves out

A spawn prompt is the parent's own words: the JOB ID, the goal and why, the decisions made, and evidence refs.
It leaves out skill loads, command style, the `BAGGAGE` export, write paths, the check,
how to commit and push, and attribution: the guard, the harness and `magus describe job`
supply or enforce each. A restated guard rule costs every worker tokens and goes stale;
when a worker keeps missing something, fix the guard rule or its message, not the prompt.
A follow-up message to a bound worker carries only what changed.

Every worker prompt includes its row, its JOB ID, relevant graph evidence, and
any cap the user set for the tree. Require the worker to:

- export `BAGGAGE=magus.lease=<its id>` before it works: the guard grades its writes only
  when that is set. Add `magus.spawner=<your label>` to the baggage, and
  `TRACEPARENT` where the host has one: magus records them as claims for
  `magus session ls`, and no verdict is keyed on them;
- preserve unrelated changes, stay inside write paths, and avoid generated outputs;
- run only its assigned magus target, in the foreground with a timeout that covers it, and never end its turn while a run is pending;
- never wait for the build budget. Its check runs with `--budget-wait 0`, so a refused check (MGS3009) returns at once; it commits and files the check as owed, `"owed": "no seat"` in `validation` or its `verification_evidence`, with no output ref. `magus job reap` passes that result and the integration runs the check. Before the budget, its run takes the tree's validation seat, a wait `--budget-wait 0` does not bound;
- never exit its row while it waits on a reply from you: ending its turn with the question as its final text leaves the row open and the worker resumable.

End every spawn prompt with the step that files the result, as the worker's LAST act
before it reports back. `stop-unfiled` refuses a leased child's first stop until it files
one, and a prompt that leaves it out gets a prose report and a row that never
moves. The step: `magus job exit <job> --stdin`, filing the shape `magus job exec <row>` printed.
Never inline the result fields in a prompt; the row prints them filled in, and
[reference.md](reference.md) shows a record.
Keep unresolved risks mandatory, so a
mis-scoped worker can say so instead of widening silently.
`unresolved.risks` are caveats on the work; `follow_ups` are work someone must still do.

A worker writes only its own row and the children it forks. Every other store write
is the orchestrator's; a refused worker reports it as an unresolved risk and stops.

After the spawn, the row carries the job:

- A worker records the base it LANDED on, which can differ from the checkpoint you
  handed it.
- A denied worker coordinates and never works around.
- Every row ends in pass, fail, or NO-RETURN, and the root writes which: silence is
  not a pass.
- Fork a scout `--read-only`. A leased scout files its result with `magus job exit`.
  The orchestrator verifies it with `magus job reap`, even when the scout has no check.
  A row ended without a result is recorded no_return.

[reference.md](reference.md) covers bases, read paths, releasing a path, moving a live
job's boundary, how magus ends abandoned jobs, and what `magus job reap` checks.

## Details on Integrate and verify

The root never builds. The integrator is a role, never a check: spawned `<parent>/integrate
<job>` unisolated in the landing checkout, it cherry-picks, builds, regenerates and commits.
Its merge (`hack/dev/merge-job-branches.buzz --apply`) then recomposes the landing
branch's unpushed commits into one per merged job, each output beside its source, with no
merge commit left and the merged tree byte-identical. A commit a remote ref already holds stays.

As jobs finish: compare the store to the ACTUAL diff since each checkpoint; run
`magus job reap <job>` before reading each result. On rejection, give the
same job and its `magus describe job <job>` feedback to the worker handling
the correction. Verify the corrected result on that job. Reopen evidence with
`magus query output <ref>`; resolve shared seams once; regenerate declared outputs
once; re-plan with `magus affected <target> --plan` if the partition broke; read
`magus diff --impact` for context only; validate once per wave; finish with
`magus affected ci`.
[reference.md](reference.md#integrate-and-verify) has the mechanical wait checks and the wave loop.
````

