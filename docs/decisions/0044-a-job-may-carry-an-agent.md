---
title: "ADR 0044: a job may carry an agent, and an attempt is one try of it"
order: 44
description: Two kinds in group batch.magus/v1alpha1. A Job is the unit of work, and its graded part names no model. Agentic work adds one optional spec.agent section (requested model, instructions, decisions, evidence, and whether a new worker or the warm one takes it). In Go that section is agent.Spec in types/agent, beside the model tier types that move there, and types.Job.Agent holds it. An Attempt is one try, and the job result becomes its status. The records are Kubernetes CRD-shaped; each has an unexported persistence type in internal/job beside jobs.jsonl, as ADR 0030 lays a store out. There is no Task kind.
tags: [adr, decision, jobs, agents, records, stores]
status: proposed
date: 2026-11-11
---

# ADR 0044: a job may carry an agent, and an attempt is one try of it

## Context

Measured on main at 5f0df014d, 2026-11-11, with `magus refs` and reads of
`libs/safetyscissors/job/job.go` and `internal/job`:

- `types.Job` (2872 lines in `libs/safetyscissors/job/job.go`) carries the agent fields `Model`,
  `ModelTier`, `FreshReason` and `Criteria` as flat members beside what magus grades.
  `types.JobPut` carries `Model`, `Criteria` and `FreshReason`. `magus refs Job.Model`
  names 30 files, `Job.FreshReason` 8. `Job.ModelTier` and `Job.Criteria` also reach the
  proto (`proto/gen/go/magus/job/v1alpha1/job.pb.go`) and the job service
  (`internal/handler/job/service.go`).
- `Job.Holder` (`server` or `session`, 17 files) tells the server's maintenance runs
  apart from work a session handed out. Neither kind needs a second record: a server
  run is a Job with no agent.
- `jobs.jsonl` stores `types.Job` directly (`jobsFile.Jobs []types.Job`,
  `internal/jobs/store.go`). `job.Store` already owns a sibling file: `grants.jsonl`
  through `file.JSONL[types.JobGrant]` (`libs/safetyscissors/job/store.go`).
- `types/` already has domain packages (`types/trail`, `types/daemon`, `types/diff`,
  `types/events`, `types/image`). `types/daemon` imports `types`.
- PR #734 put flat `model` and `criteria` members on the job row, and Eli rejected it on
  2026-11-11. The worker that followed added a middle `Task` kind, `internal/apis/job/v1alpha1`,
  `internal/taskstore` and agent fields in `types/task`. Eli rejected that for ignoring
  the layout above. A redesign on 2026-11-11 first kept `Task` as a kind of its own,
  exactly one per Job. Eli then dropped it: a record that always maps one to one to its
  Job is a join with nothing gained, and the Job is already magus's unit of work.

## Decision

### 1. Two kinds: job and attempt

- A **Job** is a unit of work, agentic or not. Its graded part (paths, the check,
  the success rules, `needs`) names no model, tier or prose.
- An **agent** is one optional section of a Job, `spec.agent`: the requested model
  `{id, tier}`, the instructions, the decisions with their reasons, the evidence, and
  `worker {type, reason}`. `type` is `Resumed` or `New` and is always written. `reason`
  says why a new worker starts instead of the warm one of the job this one
  `follows`. It replaces `fresh_reason` (Eli, 2026-11-11). A Job without the section
  is ordinary work, such as a server maintenance run.
- An **Attempt** is one try of a Job. The job result becomes its `status`. What the
  workspace resolved the model to (`status.agent.model.resolved`) and what the
  harness's own record observed (`status.agent.model.observed`) are per try, so both
  live on the Attempt.

Eli chose these on 2026-11-11.

### Corrections within an attempt

A rejected verification can return a job to its holder for rework. The job ID,
attempt number and acceptance criteria still identify the work. Safety Scissors
keeps the rejection each resubmission addressed, in filing order on the attempt.
Each rejection names its submission, generation, unmet conditions and violations.
The attempt holds the latest filed result. Forking an ended job under the same ID starts the next numbered
attempt. Starting a fresh worker by itself does not increment that number.

Magus grades the workspace evidence and renders the job brief. The host dispatches
the worker. Every tier uses the existing worker choice. Resume when the previous
investigation is still relevant. A fresh worker can be worthwhile for a bounded
correction whose recorded failure explains what to fix, or when the earlier
approach repeatedly missed the same condition. Record that reason in
`agent.worker`. Tier alone gives no evidence about the value of cached context
on a particular job. This decision adds no per-tier defaults. See
[The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md).

### 2. The agent section is its own domain package, and the job holds it

On the wire the agent section is the Job's `spec.agent` and the Attempt's
`status.agent`. In Go it is `agent.Spec` and `agent.Status` in the new domain package
`types/agent`. Agent types get their own domain package and never sit in top-level
`types`, so the model tier types (`ModelTier`, `JobModelTier`, `ModelTiers`,
`ModelTierSet`, `ModelTierRequest`) move there too. Then `types` imports
`types/agent`, never the reverse, and `types.Job.Agent` and `types.JobPut.Agent` are
`*agent.Spec`: nil is ordinary work. Any reader, a grading rule included, reads the
field. A rule comparing the requested model with the observed one is deterministic and
is the store's to compute.

### 3. Records are `CRD`-shaped, and the conversion lives in the store

> Amended 2026-11-17: the keys are snake_case and the enum values are Go values; see
> the amendment of that date. The envelope shape stands.

Every kind is `apiVersion`, `kind`, `metadata`, `spec`, `status` in group
`batch.magus/v1alpha1`. That is the `<group>.<domain>` order of a Kubernetes CRD
group, and it departs from the `magus.<format>` spelling of other magus formats. Keys
are camelCase and enum values CamelCase. Lifecycle is `status.conditions[]` with no
`phase`. A chosen identifier is `metadata.name`. These records alone take that spelling;
every other magus record stays snake_case.

The record is the external contract and may differ from the Go domain type. Following
ADR 0030, each kind has an unexported persistence type in `internal/job` (`jobRecord`,
`attemptRecord`). It is converted to and from the domain types in one place per kind,
in that kind's file there. The Go enums keep their lowercase values, and the conversion
maps them. The envelope is an unexported generic in `internal/job` until
`libs/apiversion` provides `TypeMeta`. Then it moves onto that type.

### 4. Layout

| concept | domain type                                                                             | record                                               | file                                 |
| ------- | --------------------------------------------------------------------------------------- | ---------------------------------------------------- | ------------------------------------ |
| Job     | `types.Job`, `libs/safetyscissors/job/job.go`                                           | `jobRecord`, `libs/safetyscissors/job/record.go`     | `jobs.jsonl`                         |
| agent   | `agent.Spec`, `agent.Status` and the model tier types, `types/agent`; `types.Job.Agent` | `jobRecord.spec.agent`, `attemptRecord.status.agent` | none of its own                      |
| Attempt | `types.Attempt`, a new file in `types/`                                                 | `attemptRecord`, a new file in `internal/job`        | `attempts.jsonl` beside `jobs.jsonl` |

`attempts.jsonl` uses `file.JSONL`, as `grants.jsonl` does.

### 5. Build order

1. The model tier types move into `types/agent`, as a mechanical move in a commit of its
   own.
2. The agent section. `Model`, `ModelTier`, `FreshReason` and `Criteria` leave
   `types.Job` and `types.JobPut` for `Agent *agent.Spec`, stored as `agent` on
   `jobs.jsonl` before the envelope changes, with a store migration. After this step
   the graded members of a Job name no model.
3. Attempt. `attempts.jsonl` takes the job result, `Prior` and the attempt counters.
4. The CRD envelope and camelCase keys on both files. Conditions replace `state`, and
   `Holder` goes: a Job with no agent section and the server as its holder is the
   server's run.

### State

| item                                                                                                  | State    |
| ----------------------------------------------------------------------------------------------------- | -------- |
| model tier types moved into `types/agent`                                                             | done     |
| `agent.Spec` as `types.Job.Agent`, `JobPut.Agent`; the four flat fields deleted; store migration      | done     |
| `types.Attempt`, `attempts.jsonl` with `attemptRecord`; `Prior` and the job result move there         | done     |
| a spawn naming a row starts its try; handback, `SubagentStop` and exit end it; the deadline bounds it | done     |
| the transcript spawn scan and `StopRequest.Tasks` deleted; the stop rule reads started tries          | done     |
| CRD envelope in `batch.magus/v1alpha1` on both files; conditions replace `state`; `Holder` deleted    | done     |
| envelope on `libs/apiversion` `TypeMeta`                                                              | done     |
| `types.Schema` deleted: `Declaration`, `JobResult` and `StoredOutput` on `apiversion.Object`          | proposed |

### Deliberate break

Pre-1.0, with no compatibility reader
([Break now, hold still later](../design/principles/break-now-hold-still-later.md)). A
`jobs.jsonl` row's `model`, `model_tier` and `criteria` move under `agent` when the
store migrates it, and `fresh_reason` becomes `agent.worker` with `type: New`. The JSON output of `magus job` and `describe job`
shows them under `agent`. The job proto's `model_tier` and `criteria` fields move into
an agent message.

Step 3 moves a row's `result`, `prior` and `attempts` to `attempts.jsonl` in store
migration 3, and the names are reserved on the row. `magus job` JSON output and the Buzz
`job.list` value carry the tries as `attempts` beside the rows. `StopRequest.Tasks` and
`TasksUnknown` are gone: a stop rule reads the tries that started and have not ended.

Step 4 rewrites both files in store migration 5. A `jobs.jsonl` row becomes a `Job`
record: `metadata.name` is the id, `metadata.generation` the generation, and the
`batch.magus/requires` annotation the row's requires. The declared members move under
`spec` and the computed ones under `status`, all camelCase. `state` becomes one True
condition: `Declared`, `Running`, `Exited`, `Complete`, or `Failed` with reason
`CriteriaUnmet` or `NoReturn`. The header becomes a `JobList` line. An `attempts.jsonl`
line becomes an `Attempt` record with `spec.job` and `spec.n`. Enum values are
CamelCase on both files and lowercase in Go. `holder` goes from the row and from
`types.Job`. A server's run is a job with no agent section that the server registered
(`status.registeredBy.entryPoint: Server`), and the migration stamps that on every row that held
`holder: server`. `types.Job` loses `api_version`; its `requires` is read from the
annotation, and `unknown` names the record members this build does not declare.
`libs/apiversion` renames `Header` to `TypeMeta`.

### Principles checked

- [A harness is not an agent thing](../design/principles/a-harness-is-not-an-agent-thing.md):
  relies on it. A Job is work, and the agent is one optional section.
- [Delete before you add](../design/principles/delete-before-you-add.md): the middle
  kind was deleted before it was built.
- [Everything is a file](../design/principles/everything-is-a-file.md): one append-only
  JSON Lines file per kind, with encoding on the persistence type.
- [Abstract at the right layer](../design/principles/abstract-at-the-right-layer.md):
  the job repository owns both files. There is no generic record store and no second
  tree.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  each step migrates the store and moves every reader in the same change.

## Alternatives

### A task kind, one per job

`kind: Task` in `tasks.jsonl`, named as its Job, holding the work and its agent
section. It lost because it always maps one to one to its Job, so every reader pays a
join and nothing is gained; magus's domain type for a unit of work is already the Job.
Evidence: Eli, 2026-11-11, after reviewing full JSON examples of both shapes. It
reopens if one Job ever needs several units of work under one grade.

### An agent kind of its own

`kind: Agent`, keyed by the job name, with its own generation. It lost because the
agent has no lifecycle apart from its Job, and a second generation would let an Attempt
pin a Job and an agent that disagree. It reopens if one agent configuration must be
shared across Jobs.

### Keep the agent apart from `types.Job` in Go

Leave the model tier types in `types`, so `types/agent` imports `types`. Then
`types.Job` and `types.JobPut` cannot hold the agent, and every door (the CLI, Buzz
`putJob`, the proto) passes the agent as a second value beside the Job. It lost because
it doubles every door to dodge a cycle that a move of agentic types into their own
package removes. The earlier claim that it kept grading from reading the model was
wrong: a deterministic rule over the agent section is magus's to compute. Evidence:
`magus refs` on 2026-11-11 counts 21 to 29 files per tier type, mostly the same files.
Eli chose the move on 2026-11-11. It does not reopen.

### A parallel tree: `internal/apis/job/v1alpha1`, `internal/taskstore`, `types/task`

It lost because `job.Store` already owns sibling files (`grants.jsonl`) and ADR 0030
already fixes where a domain type and a persistence type live. Evidence: Eli's
rejection of 2026-11-11. It does not reopen.

### Flat agent members on the job, as in #734

It lost because a graded record with flat `model` and `criteria` members makes every
job agent specific. Evidence: Eli's rejection of 2026-11-11. It does not reopen.

## Consequences

- A reader that wants the model reads `Job.Agent`. In step 2 that covers the spawn
  rules, the warm-worker rule, describe job, the job service and proto, and
  `hack/policy/spawn.buzz`.
- An Attempt per try removes the cap of three on `prior`.
- A server run needs no record beyond its Job.

## Open questions

- The name of the prose list: `instructions[]` (proposed), replacing `criteria`. An
  earlier draft had `readme[]`.
- `maxAttempts` keeps today's meaning. Kubernetes' `backoffLimit` counts retries, one
  fewer than attempts, and implies a backoff magus never runs.
- ~~`libs/apiversion`'s `TypeMeta` keys: these kinds need camelCase, and
  `types.Schema` uses `api_version`.~~ Settled 2026-11-17 as `api_version`; see the
  amendment of that date.

## Amendments

### 2026-11-12: a job's checkout never migrates the shared store

Each step above ships a store migration, and `jobs.jsonl` is one file per
repository. On 2026-11-12 a worker rebuilt its job checkout's `./magus` from a
branch that added a migration. `hack/dev/bootstrap-checkout.buzz` then ran
`magus run install` with that binary, and it migrated the shared store in
place. Every other magus refused the store with MGS3051 until a person
restored it by hand. Eli decided on 2026-11-12 that a binary running in a job's
checkout never migrates the shared store.

#### Decision

| Item                                                                                                                                                                                                                                                                                    | State |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----- |
| A store behind the migrations a magus writes, opened from inside the checkout a live row's fork made or adopted, is refused before anything is read or written. The refusal names both levels and says the root integrates the change and migrates the store once from its own checkout | done  |
| The checkout is told from the store's rows, never from a path pattern. A checkout a row was only taken in, the root's own included, migrates as before, as does a person's or one no job owns                                                                                           | done  |
| Reading is unchanged: no dual reader and no compatibility shim                                                                                                                                                                                                                          | done  |
| `hack/dev/bootstrap-checkout.buzz` has the placed `./magus` open the job store before any step that writes it, so the store's own refusal stops the bootstrap                                                                                                                           | done  |

### 2026-11-17: the base, not the checkout, decides who migrates; a stale binary never writes

The 2026-11-12 refusal read the store's rows to tell a job's checkout, so a branch
binary run anywhere else, a person's checkout included, still migrated the shared
store. What makes a migration safe is the binary, not where it runs: once any
binary past the base migrates the store, every binary built on the base refuses it
as newer. Eli decided on 2026-11-17 that the base decides, and that a binary stale
against its checkout writes nothing. This replaces the first two rows of the
2026-11-12 table; its last two stand.

#### Decision

| Item                                                                                                                                                                                                                                                         | State |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----- |
| A store behind the migrations a magus writes is migrated only by a binary built on a clean commit the workspace's base contains. Any other binary is refused before anything is read or written, wherever it runs                                            | done  |
| Every write and migration stamps the writing magus in the header, and each refusal names the store's last writer                                                                                                                                             | done  |
| A headerless store whose rows are enveloped is refused as damaged, not replayed from migration 0                                                                                                                                                             | done  |
| Every job store write by a binary built from another contract than its checkout carries is refused with MGS1021. `internal/job` cannot import `internal/contract`, so each door fills `Location.Skew`, and a store with no `Skew` says so on its first write | done  |

### 2026-11-17: job records spell their keys in snake_case, like every other magus format

§3 gave these records alone camelCase keys and CamelCase enum values, the Kubernetes
spelling. Measured on main at 4584cc73a: of 1,816 multi-word `json` keys in non-test
Go, 1,690 are snake_case, and 62 of the 126 camelCase ones are these records and
`libs/apiversion`. The rest of the job's own formats were snake already: the
declaration, `job.schema.json`, `-o json`, the attest statement and grants.jsonl. One
check had two spellings, `no_default_charms` and `noDefaultCharms`, and one enum value
two, `no_return` and `NoReturn`. Eli decided on 2026-11-17 that every magus-owned JSON
format is snake_case, the job store records included.

#### Decision

| Item                                                                                                                                                           | State |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----- |
| Records keep the envelope: `api_version`, `kind`, `metadata`, `spec`, `status`, with `status.conditions[]` and `metadata.name`                                 | done  |
| Every record key is snake_case, and an enum value is stored as its Go value. `kind` values (`Job`, `JobList`, `Attempt`) stay, since a kind names a type       | done  |
| `libs/apiversion` keys `api_version`, `observed_generation` and `last_transition_time`, which settles the open question                                        | done  |
| A store migration respells jobs.jsonl and attempts.jsonl through an explicit key table and each enum's value list, and refuses a value no list spells          | done  |
| grades.jsonl has no migration: an old file is refused by the strict reader                                                                                     | done  |
| A record converter that only respelled keys or enum values is deleted; one that changes shape (the envelope, unix millisecond times, the condition fold) stays | done  |
