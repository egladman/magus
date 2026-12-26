---
title: "ADR 0095: a tier is spend, a kind is change, and postconditions say done"
order: 95
description: A job row holds four things, each in its own field. Its kind says what it changes (read, write or integrate), its paths say where it may write, its tier says what it spends, and its postconditions say when it is done. The tiers are renamed basic, basic-wide, standard, advanced and advanced-deep, and --model becomes --tier. A findings postcondition grades that the filed result carries findings, and every job declares at least one postcondition.
tags: [adr, decision, agents, tiers, jobs]
status: draft
date: 2026-12-25
supersedes: the tier names routine, bulk, bounded, design and frontier, the fork flags --model (for a tier), --read-only and --delivery findings, and the type name types.JobKind
---

# ADR 0095: a tier is spend, a kind is change, and postconditions say done

## Context

One word on a job row, its model tier, carries four things. Read at `46559f444`
and in the job store's rows up to 2026-12-25:

| what the tier carries | where                                                                                                         |
| --------------------- | ------------------------------------------------------------------------------------------------------------- |
| the model             | `hack/policy/models.buzz`: routine is Haiku, bounded Sonnet, design Opus, frontier Fable                      |
| the effort            | Codex runs design and frontier on one model at medium and high; Cursor runs both on one id with no difference |
| the context cap       | `bulk` is routine's model with `maxContext` 400000 against 100000 (`internal/jobs/modeltiers.buzz`)           |
| the kind of work      | the names themselves, and AGENTS.md: "Routine covers ...", "Use `design` for ..."                             |

The first three are one idea, how much is spent. The fourth is a different idea,
and the store shows the two do not move together:

- Of 699 rows created in the two weeks to 2026-12-25, 296 (42%) are read-only, and
  they sit at every tier.
- All 54 frontier rows are read-only research forked there directly. AGENTS.md says
  a job reaches frontier only by moving up; none did.
- Read-only routine rows passed 110 of 112. Routine write rows passed 22 of 63,
  bounded 72 of 156, design 103 of 184.
- `bulk` is named for a kind of work and defined by a cap.

What a job changes is already a concept in the code, with no name. It is spread
over three row fields:

| what the row says today                | how the store grades it                                                                                                                                                           |
| -------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `read_only: true`                      | writes nothing; with no check and no postcondition, the filed result passes it (`gradedByHolder`, `internal/jobs/lifecycle.go`)                                                   |
| `delivery: findings`, check required   | may write scratch, must return the checkout to its checkpoint, needs the check's output and a nonempty conclusion in `findings` (`findingsViolations`, `internal/jobs/verify.go`) |
| write paths, and neither of the others | must change a path inside its write paths                                                                                                                                         |
| `integrates: [...]`, `--stdin` only    | the merge range; an empty change passes when the branches are reached                                                                                                             |

`checkDelivery` in `internal/jobs/verify.go` is a switch over exactly these. About
114 lines in 25 or more Go files branch on `ReadOnly`, `Integrating()` or
`DeliveryFindings`, and the test `!ReadOnly && !Integrating() && Delivery !=
Findings` is written out by hand in more than one place.

When a job is done is stated in three ways too. A row may declare a `check`, a list
of `postconditions`, or neither. `describe job` grades the first two the same way,
one line each (`1 of 3 postcondition(s) met`, then `[met]` or `[unmet]` with the
reason), and a live write row holds three: `check`, `conventions` and `lint`. A
read-only row with neither passes on its filed result through `gradedByHolder`, and
its `describe job` block tells the worker to declare a postcondition it cannot add.

The row shape is where jobs fail, not the model. The rejection "not read-only and
the result claims no changed paths at all" fired on 16 attempts in the same two
weeks, at routine, bounded and design. Seven of those weeks' rows were verify-only
("No edits. Run the check"), forked with write paths; three passed. Sixteen merge
rows passed 3, and the merge-main rows among them failed on the same rule because
they did not use `integrates`. No rejection in the window names a model or a tier.

`types.JobKind` already holds the word "kind". It is what a job's work is judged by
(`check`, `symbol`, `paths`, `script`, `prose`, in `types/model.go`), and it is the
`kind` key of every stored `JobOutcome` and `ModelTierRecord`.

The evidence is in six read-only research reports kept outside the repository:
`model-tiers.md` (the job store audit), `tier-framing.md`, `tier-names.md`,
`kind-rung-names.md` and `job-kind-vocabulary.md`, read at `1f1ae044f538`, and
`tier-kind-dx.md`, read at `1fe4c95911`, which held this record's first draft
against Kubernetes and against the store.

## Decision

A job row holds four things, and none carries another: what the job changes, its
kind; where it may write, its paths; what it spends, its tier; and when it is done,
its postconditions.

| item                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | State   |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| D1. The tiers, cheapest first, are `basic` (Haiku, 100k context), `basic-wide` (Haiku, 400k), `standard` (Sonnet), `advanced` (Opus) and `advanced-deep` (Fable). They replace `routine`, `bulk`, `bounded`, `design` and `frontier`, in that order. These are the names printed and typed. In Buzz a hyphen cannot be an enum case (`enum T { basic, basic-wide }` fails with `expected identifier`), so the shipped enum's cases are `basic`, `basicWide`, `standard`, `advanced` and `advancedDeep`, and a name table beside it prints the hyphenated name. | planned |
| D2. A tier carries spend only: its rank, its limits (`maxLive`, `maxContext`) and its skill variant. It carries no rights and names no kind of work. A job's `timeout` and `max_attempts` are limits on the row, not on the tier.                                                                                                                                                                                                                                                                                                                              | planned |
| D3. A suffix has one meaning. `-wide` is the same model with a larger context window. `-deep` is the same level with a stronger reasoning model.                                                                                                                                                                                                                                                                                                                                                                                                               | planned |
| D4. A job's kind is `read`, `write` or `integrate`, and says what the job changes. `read` changes nothing. `write` changes files, and only inside its write paths. `integrate` changes its checkout by merging other jobs' branches. Rights stay where they are: the row's paths and the agent type's access class (ADR 0088 D5). The kind is checked against them; it does not hold them. The kind is always typed, never derived from the paths.                                                                                                             | planned |
| D5. `findings` is a postcondition kind beside `check`, `paths`, `symbol` and `script`. It grades the result the holder files: `findings` is nonempty and holds no blank entry, which is what `findingsViolations` grades today. It expects `present`, accepts the basis `reported` only, and is valid on any kind. It checks presence, never content. The fork flag is `--findings`, beside `--check`.                                                                                                                                                         | planned |
| D6. Every job declares at least one postcondition, and `check` counts as one. A `write` or `integrate` job needs one that is not `findings`. The fork refuses a row with none, and the refusal names both fixes: `--check` for a fact a command proves, `--findings` for an answer the forker will read. A job is done when every postcondition is met.                                                                                                                                                                                                        | planned |
| D7. `--kind` replaces `--read-only`, and `integrate` gets the flag it lacks today. A `delivery: findings` row becomes a `read` job with its check and the `findings` postcondition, so it keeps both rules it is graded by today, and `findings` leaves the delivery enum. A store migration gives every stored read-only row with no check and no postcondition the `findings` postcondition.                                                                                                                                                                 | planned |
| D8. `types.JobKind` is renamed `JobEvidence`, and its value `prose` becomes `findings`. It is renamed first, before the kind field exists, so no record carries two `kind` keys.                                                                                                                                                                                                                                                                                                                                                                               | planned |
| D9. The fork flag that names a tier is `--tier`. `--model` no longer takes a tier name.                                                                                                                                                                                                                                                                                                                                                                                                                                                                        | planned |
| Refusals rows: a model tier per kind of job; rights on a model tier; an `open` flag on a read job.                                                                                                                                                                                                                                                                                                                                                                                                                                                             | done    |
| Glossary entries: Model tier and Job kind, linked from Job.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | done    |

D5 on the word: `findings` is already the row's. The worker types `"findings": [...]`
in its result, and the rejection today reads "file a nonempty conclusion in
findings". The flag, the postcondition kind, the result field and the rejection are
one word.

D8 on the name: the store already calls each of these an evidence source, and its
words are `verification_evidence` and `reap --evidence`. `JobGrade` would sit beside
`Store.Grade`, where a grade is the verdict, not what it rests on.

### What each layer holds

| layer                                                         | tier                                                               | kind                                                                                   | done                                                                |
| ------------------------------------------------------------- | ------------------------------------------------------------------ | -------------------------------------------------------------------------------------- | ------------------------------------------------------------------- |
| Go                                                            | the mechanism as today: rank, limits, skill variant; names no tier | the closed set `read`, `write`, `integrate` and what each must declare; names no model | the postcondition kinds, `findings` among them, and the D6 refusals |
| shipped Buzz, `magus/modeltiers`                              | the reference enum with the D1 cases and its name table            | nothing                                                                                | nothing                                                             |
| workspace Buzz                                                | its own enum, limits and default                                   | which tier a kind starts at, if it says so                                             | nothing                                                             |
| `magus.yaml` ([ADR 0088](0088-the-agent-table-is-yaml.md) D1) | per host and tier: model and effort                                | nothing                                                                                | nothing                                                             |

The kind set is Go's because each kind is a grading branch: a workspace cannot add a
fourth without Go grading it, and a consumer gets the same three. An agent type's
access class (ADR 0088 D5) must admit the row's kind: a read-only type takes `read`
rows only.

### How it reads

```sh
magus job fork pr1276/guard-tests --kind read --tier basic --check 'go-test .'
magus job fork research/queue-latency --kind read --tier advanced-deep --findings --instructions '...'
magus job fork spike/evict-by-age --kind read --tier standard --check 'go-test .' --findings --instructions '...'
magus job fork cache/evict-by-age --kind write --tier standard --write-paths internal/cache/evict.go --check 'go-test .'
magus job fork pr1276/merge-cache --kind integrate --tier advanced --integrates main --check 'go-test .'
```

The third line is today's `delivery: findings` row: a check and a conclusion, both
graded. A research row's `describe job` block reads like any other:

```text
research/queue-latency: 0 of 1 postcondition(s) met
  [unmet] findings (reported)
      file your answer in the result's "findings"; the store checks it is there, and whoever forked the job reads it
```

None of these flags, values or lines exists yet.

### Build order

Each item is one pull request, in this order.

| # | change                                                                                                                                                                                                                                                                       | files                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | break                              | State   |
| - | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------- | ------- |
| 1 | rename `types.JobKind` to `JobEvidence`, its value `prose` to `findings`, and its `kind` key in the outcome record                                                                                                                                                           | `types/model.go`, `types/enums.go`, `internal/jobs/outcome.go`, `internal/jobs/model_tier.go`, the generated Buzz declarations, a store migration for stored outcomes in `internal/jobs/migrations.go`                                                                                                                                                                                                                                                                      | the outcome record's key and value | planned |
| 2 | a derived kind on the row replaces the hand-written tests, printed at fork and in `describe job`, added to the matrix request and the outcome key; the "no changed paths" rejection names the kind and the fix; a test pins a read-only row with a target check passing reap | `libs/safetyscissors/job/job.go`, `internal/jobs/verify.go`, `internal/jobs/verify_test.go`, `internal/jobs/lifecycle.go`, `internal/jobs/render.go`, `types/model.go`, `internal/agent/skills/magus-multi-agent/SKILL.md`                                                                                                                                                                                                                                                  | none                               | planned |
| 3 | `--kind` stored; the `findings` postcondition and `--findings`; the D6 refusals; `read_only`, `delivery: findings`, `gradedByHolder` and its `returnedReason` removed; a store migration for stored rows                                                                     | `internal/commands/registry.go` and `vocabulary.go` (the command tree), `libs/safetyscissors/job/declaration.go`, `libs/safetyscissors/job/job.go`, `libs/safetyscissors/job/postcondition.go`, `internal/jobs/lifecycle.go`, `internal/jobs/verify.go`, `internal/jobs/migrations.go`, `docs/guides/jobs/checks.md`, the skill, a breaking change fragment                                                                                                                 | yes                                | planned |
| 4 | the D1 tier names and `--tier`                                                                                                                                                                                                                                               | `internal/jobs/modeltiers.buzz`, `magusfile.buzz`, `hack/policy/models.buzz`, `hack/policy/guard.buzz`, `std/examples/magus/model_tier_matrix.buzz`, the generated `internal/spell/gen/decls/magus.buzz` and `internal/langservice/manifest_data.go`, the command tree, a store migration in `internal/jobs/migrations.go`, AGENTS.md, `internal/agent/skills/magus-multi-agent/SKILL.md` and `reference.md`, `docs/guides/jobs/model-tiers.md`, a breaking change fragment | yes                                | planned |

Item 4 is independent of 2 and 3 and may follow 1 in any order.

### Known clashes

- `verified` is a field on every job status (`libs/safetyscissors/job/job.go`), and
  `verify` names a charm and `crypto.verify`. A `verify` kind would sit beside all of
  them.
- `research` is a spawn role in `hack/policy/spawn.buzz`, beside `plan`, `review` and
  `scout`. Roles stay workspace policy (ADR 0088 D4) and bind neither tier nor kind.
- `--kind` is a `magus query` flag for node kinds, and a postcondition has a `kind`.
  Same sense, another noun, at two depths of one record; D8 removes the one that would
  share the job's own key.
- `probe` is taken (`libs/train/probe`, `--probe` on `server status`), so the
  `findings` postcondition is not called a probe.

### Principles checked

- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md): every kind is a grading branch the store already runs, and the `findings` postcondition is a presence check the store grades, not a promise that a reader judged.
- [The checker catches it](../design/principles/the-checker-catches-it.md): a verify-only job forked as `write` fails today at reap; under D6 a row with nothing that says when it is done fails at the fork, where the fix is cheap.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a missing postcondition never means "the holder grades it"; the fork refuses it (D6).
- [Delete before you add](../design/principles/delete-before-you-add.md): one postcondition kind comes in; the `read_only` field, the `findings` delivery value and the `gradedByHolder` pass go out, and the kind names branches that exist rather than adding any.
- [Clear is better than clever](../design/principles/clear-is-better-than-clever.md): `postconditions` gains a member and no existing field moves or changes meaning.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md): items 1, 3 and 4 break stored records and flags with a migration and a fragment, and no shim.
- [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md): the enum stays Buzz and the host table stays YAML.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md): no tier or kind is special to this repository.
- [A session belongs to no agent](../design/principles/a-session-belongs-to-no-agent.md): a row names a tier and a kind, never a model or an agent.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md): the tier still only chooses which model a host runs; magus never rewrites a spawn.

## Alternatives

**`open`, a boolean on the spec** (this record's first draft). `open: true` on a
`read` job said a reader judges its written answer, and replaced the check. It lost
because it defines a job by what it lacks, reads as a job state beside `running` in
`magus ls jobs`, and is a third way to say done beside `check` and
`postconditions`. "A reader judges" is true of every job (`magus job reap --help`),
and nothing checked that one did. It needed three refusals for one boolean and had
no answer for a row that wants a check and findings both. The `findings`
postcondition costs a longer stored record, 55 characters against 12, which an agent
already copies from `describe job`. Reopen if a read job needs to pass with nothing
filed at all.

**The forker accepts the findings** (`tier-kind-dx.md`, alternate). The `findings`
postcondition plus one rule: a row whose only postcondition is `findings` passes when
whoever forked it runs `magus job reap <id> --accept '<why>'`, never on filing. It is
the only shape in which "a reader judges" is something the store checks. It lost on
cost: a new flag and status; an orchestrator accepting twenty rows is an agent
accepting an agent's work, which proves little; a row nobody accepts stays `exited`;
and an unbound caller can no longer finish its own research row on filing. It can
follow this record later without moving a field. Reopen with a recorded case of
findings nobody read.

**A `done` field with values, a `judge` or `reviewer` field, or a probe**
(`tier-kind-dx.md`). Done is not one value: a live write row holds three
postconditions, so a `done` field would repeat `check` and could disagree with it.
A judge names a party, and a row names no agent; `judge` is also the function name of
every lint script here, meaning a machine verdict. `probe` is taken. Reopen if
postconditions stop being a list.

**Keep the five names and rewrite their purposes** (`model-tiers.md`). It fixed
frontier's and routine's wording and left about 250 rows unmigrated. It lost because
the names keep saying a kind of work: 296 read-only rows sit at every tier, and 54 of
54 frontier rows contradict the written rule. Reopen if a recorded case shows the
work names sent jobs to the right tier where plain names would not.

**A verify tier.** Seven verify-only rows forked with write paths passed 3; the
read-only verify rows passed 7 of 8. The 16 "no changed paths" rejections hit
routine, bounded and design alike, so a verify tier on Haiku would differ from the
cheapest tier in nothing a tier holds and would only default a row field. Reopen if
verify-only rows forked `read` with a check still fail more often at `basic` than at
`standard`.

**A merge or integrate tier.** Sixteen merge rows passed 3, across three tiers, and
`integrates` already passes an empty change once the branches are reached.
AGENTS.md says never downgrade the root integration pass, so an integrate tier would
be `advanced` under another name. [ADR 0065](0065-a-test-kind-is-a-charm.md) made the
same call for tests: a kind composes with any tier, and a tier per kind multiplies the
set. Reopen with an integrate job whose failures follow its model.

**Rights on a tier or on the kind** (`tier-framing.md`, framing 2, and this record's
first draft). A `read` tier would refuse write paths at the fork, but research is
read-only and needs the costliest model, so `read` would exist at several costs. A
kind that "says rights" gives rights three homes: the kind, the paths and the access
class (ADR 0088 D5). Kubernetes keeps them apart: a kind selects the spec's shape and
the controller, and what a workload may touch is RBAC and its security context.
Codex keeps `model`, `model_reasoning_effort` and `sandbox_mode` as three keys, and
Cline gives Plan and Act each its own model. Reopen if read-only rows gather at one
tier.

**Six task kinds: lookup, sweep, change, review, research, integrate**
(`tier-framing.md`, framing 3). Lookup, review and research grade the same way and
differ only in prose, so magus could check 3 of the 6 words. Reopen with two of them
graded differently.

**Four kinds with `findings` as the fourth** (`tier-framing.md`'s pick). A findings
row changes nothing by its end and is settled by a check and a conclusion, so it
grades as `read` with a check and the `findings` postcondition. As a postcondition
the word composes with any kind ("fix it and tell me the cause"), which a fourth
kind cannot. Reopen if scratch writes need their own grading rule.

**`verify` and `research`, or `verify` and `report`, as kinds**
(`kind-rung-names.md`, alternate). `verify` sits beside `verified` on every status,
`verification_evidence` and `charm:verify`; `report` beside the result every job
files; `research` is a spawn role. All three are activity words, and an agent does
each activity in either job, so the names blurred. Reopen if those clashes are
renamed away and a kind still needs an activity word.

**`check-only` and `report-only`** (`kind-rung-names.md`'s pick). The suffix marks
the read-only kinds, but `-only` was found unclear, `check-only` reads as a dry run of
the row, and "report-only" is a linter's mode. Reopen if `read` proves misread as "the
research job" in practice.

**`read-open` as a fourth kind** (`job-kind-vocabulary.md`'s pick). It reads well,
but the kind then says two things, what changes and when it is done, which is the
mixing this record undoes. Reopen if a second kind ever needs an open form.

**`assert` and `ask`** (`job-kind-vocabulary.md`, alternate). Named by the sentence a
person types. The two words hide that both jobs are read-only, and `ask` is a
permission answer on every host and a function in two policy files. Reopen if neither
clash holds.

**Other tier names.** `lookup`, `sweep`, `patch`, `design`, `inquiry`
(`tier-names.md`) keep naming the work, which is now the kind's. `cheapest` to
`costliest` (`kind-rung-names.md`) put price in the word, but a host that runs two
tiers on one id makes two values cost the same. `mini` to `top` and `xs` to `xl` are
size words, read as the size of the job or the diff. `low` to `max` clash with the
host effort words that `hack/policy/guard.buzz` checks on a spawn, so a cell would
read `high: {effort: medium}`. Reopen if a host's effort words change.

**Keep `--model` for the tier.** `--model basic` asks for a model and gets a class.
Kubernetes names the class it picks for what it is (`priorityClassName`,
`storageClassName`). Reopen if a fork ever names a literal model, which the refusal
of a model router rules out today.

**`JobGrade` for the renamed `types.JobKind`** (this record's first draft). It sits
beside `Store.Grade`, where a grade is the verdict. `JobEvidence` matches the store's
own words. Reopen if `verification_evidence` is renamed.

**Kind only, with the tier always derived from it.** That takes the pick away from
the forker, and the record of refusals keeps it there ("a model router"). Reopen
with a workspace whose forkers never override the derived tier.

## Consequences

- A verify job is `--kind read` with a check, and a merge is `--kind integrate`. The
  "no changed paths" rejection becomes a fork refusal that names the kind. The measure
  is whether those rejections fall from 16 in two weeks.
- A research job is `--kind read --findings` at whatever tier it needs. AGENTS.md
  drops "only by moving up" with item 4.
- A research row no longer passes with empty findings, and its `describe job` block
  names what to file instead of asking the worker to change the row.
- `describe job` can print `findings (reported)` beside `check (witnessed)`, so a
  pass on a research row is never mistaken for one a run proved.
- Outcome history is keyed by tier and kind, so "writes at `basic` fail here" is a
  number a workspace rule can read.
- Every workspace that names a tier, passes `--model` with a tier, `--read-only` or
  `--delivery findings`, or reads the outcome record's `kind` key breaks at upgrade.
  This repository migrates in the same changes.
- A Buzz policy that chooses a tier reads the same postcondition list the grader
  reads, so a policy cannot disagree with the grade.
- A tier name no longer hints at the work, so the guidance AGENTS.md gave through the
  names moves to which tier a kind starts at, which stays workspace policy.

## Open questions

- Whether the guard lets the holder of a `read` row write scratch that it removes
  before it ends. If it denies every write, D7 removes the prototype-and-discard job,
  and a scratch rule needs its own record.
- Which spelling `magus\modelTiers` takes as a tier's name when a workspace declares a
  string enum. D1's name table answers it for the shipped enum only.
