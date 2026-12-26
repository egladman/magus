---
title: "ADR 0095: a model tier is spend and a job kind is rights"
order: 95
description: A fork's model tier is split in two. The tier says only how much is spent and is renamed basic, basic-wide, standard, advanced and advanced-deep. A new job kind, read, write or integrate, says only what the job may change. An open flag on a read job says a reader judges its written answer; every other job is done when its check passes.
tags: [adr, decision, agents, tiers, jobs]
status: draft
date: 2026-12-25
supersedes: the tier names routine, bulk, bounded, design and frontier, and the fork flags --read-only and --delivery findings
---

# ADR 0095: a model tier is spend and a job kind is rights

## Context

One word on a job row, its model tier, carries four things. Read at `46559f444`
and in the job store's rows up to 2026-12-25:

| what the tier carries | where |
| --- | --- |
| the model | `hack/policy/models.buzz`: routine is Haiku, bounded Sonnet, design Opus, frontier Fable |
| the effort | Codex runs design and frontier on one model at medium and high; Cursor runs both on one id with no difference |
| the context cap | `bulk` is routine's model with `maxContext` 400000 against 100000 (`internal/jobs/modeltiers.buzz`) |
| the kind of work | the names themselves, and AGENTS.md: "Routine covers ...", "Use `design` for ..." |

The first three are one idea, how much is spent. The fourth is a different idea,
and the store shows the two do not move together:

- Of 699 rows created in the two weeks to 2026-12-25, 296 (42%) are read-only, and
  they sit at every tier.
- All 54 frontier rows are read-only research forked there directly. AGENTS.md says
  a job reaches frontier only by moving up; none did.
- Read-only routine rows passed 110 of 112. Routine write rows passed 22 of 63,
  bounded 72 of 156, design 103 of 184.
- `bulk` is named for a kind of work and defined by a cap.

What a job may change is already a concept in the code, with no name. It is spread
over three row fields:

| what the row says today | how the store grades it |
| --- | --- |
| `read_only: true` | writes nothing; with no check, the filed result passes it (`gradedByHolder`, `internal/jobs/lifecycle.go`) |
| `delivery: findings`, check required | may write scratch, must return the checkout to its checkpoint, needs the check's output and a conclusion |
| write paths, and neither of the others | must change a path inside its write paths |
| `integrates: [...]`, `--stdin` only | the merge range; an empty change passes when the branches are reached |

`checkDelivery` in `internal/jobs/verify.go` is a switch over exactly these. About
114 lines in 25 or more Go files branch on `ReadOnly`, `Integrating()` or
`DeliveryFindings`, and the test `!ReadOnly && !Integrating() && Delivery !=
Findings` is written out by hand in more than one place.

The row shape is where jobs fail, not the model. The rejection "not read-only and
the result claims no changed paths at all" fired on 16 attempts in the same two
weeks, at routine, bounded and design. Seven of those weeks' rows were verify-only
("No edits. Run the check"), forked with write paths; three passed. Sixteen merge
rows passed 3, and the merge-main rows among them failed on the same rule because
they did not use `integrates`. No rejection in the window names a model or a tier.

`types.JobKind` already holds the word "kind". It is what a job's work is judged by
(`check`, `symbol`, `paths`, `script`, `prose`, in `types/model.go`), and it is the
`kind` key of every stored `JobOutcome` and `ModelTierRecord`.

The evidence is in five read-only research reports kept outside the repository:
`model-tiers.md` (the job store audit), `tier-framing.md`, `tier-names.md`,
`kind-rung-names.md` and `job-kind-vocabulary.md`, read at `1f1ae044f538`.

## Decision

A fork names two things: how much it spends, its tier, and what it may change, its
kind. Neither carries the other.

| item | State |
| --- | --- |
| D1. The tiers, cheapest first, are `basic` (Haiku, 100k context), `basic-wide` (Haiku, 400k), `standard` (Sonnet), `advanced` (Opus) and `advanced-deep` (Fable). They replace `routine`, `bulk`, `bounded`, `design` and `frontier`, in that order. | planned |
| D2. A tier carries spend only: its rank, its limits (`maxLive`, `maxContext`) and its skill variant. It carries no rights and names no kind of work. | planned |
| D3. A suffix has one meaning. `-wide` is the same model with a larger context window. `-deep` is the same level with a stronger reasoning model. | planned |
| D4. A job's kind is `read`, `write` or `integrate`, and says rights only. `read` changes nothing. `write` changes files only inside its write paths. `integrate` changes its checkout by merging other jobs' branches. | planned |
| D5. `open` is a boolean field of the job spec with one meaning: a reader judges the result, and a written answer settles the job. It is valid only on `read`, and it replaces the check only on `read`. | planned |
| D6. A `read` job needs a check or `open: true`. magus infers nothing from a missing check; the fork refuses a `read` job with neither, and the refusal names both fixes. Every other job is done when its check passes. | planned |
| D7. `--kind` replaces `--read-only`, and `integrate` gets the flag it lacks today. A `delivery: findings` row becomes a `read` job with its check, and `findings` leaves the delivery enum. | planned |
| D8. `types.JobKind` is renamed first, before the kind field exists, so no record carries two `kind` keys. The proposed name is `JobGrade`. | proposed |
| Refusals rows: a model tier per kind of job; rights on a model tier. | done |
| Glossary entries: Model tier and Job kind, linked from Job. | done |

D7 on `findings`: a findings row changes nothing by its end and is settled by its
check, which is `read` with a check, not `read` with `open: true`. Every findings row
carries a check, because the declaration refuses one without
(`libs/safetyscissors/job/declaration.go`), so none needs `open`.

### What each layer holds

| layer | tier | kind |
| --- | --- | --- |
| Go | the mechanism as today: rank, limits, skill variant; names no tier | the closed set `read`, `write`, `integrate` and what each must declare; names no model |
| shipped Buzz, `magus/modeltiers` | the reference enum with the D1 names | nothing |
| workspace Buzz | its own enum, limits and default | which tier a kind starts at, if it says so |
| `magus.yaml` ([ADR 0088](0088-the-agent-table-is-yaml.md) D1) | per host and tier: model and effort | nothing |

The kind set is Go's because each kind is a grading branch: a workspace cannot add a
fourth without Go grading it, and a consumer gets the same three. An agent type's
access class (ADR 0088 D5) must admit the row's kind: a read-only type takes `read`
rows only.

### How it reads

```sh
magus job fork pr1276/guard-tests --kind read --model basic --check 'go-test .'
magus job fork research/queue-latency --kind read --open --model advanced-deep --instructions '...'
magus job fork cache/evict-by-age --kind write --model standard --write-paths internal/cache/evict.go --check 'go-test .'
magus job fork pr1276/merge-cache --kind integrate --model advanced --integrates main --check 'go-test .'
```

None of these flags or values exists yet. Whether `--model` is renamed `--tier` is
not decided here.

### Build order

Each item is one pull request, in this order.

| # | change | files | break | State |
| --- | --- | --- | --- | --- |
| 1 | rename `types.JobKind` and its `kind` key in the outcome record | `types/model.go`, `types/enums.go`, `internal/jobs/outcome.go`, `internal/jobs/model_tier.go`, the generated Buzz declarations, a store migration for stored outcomes in `internal/jobs/migrations.go` | the outcome record's key | planned |
| 2 | a derived kind on the row replaces the hand-written tests, printed at fork and in `describe job`, added to the matrix request and the outcome key; the "no changed paths" rejection names the kind and the fix; a test pins a read-only row with a target check passing reap | `libs/safetyscissors/job/job.go`, `internal/jobs/verify.go`, `internal/jobs/verify_test.go`, `internal/jobs/lifecycle.go`, `internal/jobs/render.go`, `types/model.go`, `internal/agent/skills/magus-multi-agent/SKILL.md` | none | planned |
| 3 | `--kind` and `open` stored; `read_only` and `delivery: findings` removed; the D6 refusal | `internal/commands/registry.go` and `vocabulary.go` (the command tree), `libs/safetyscissors/job/declaration.go`, `libs/safetyscissors/job/job.go`, `internal/jobs/lifecycle.go`, `internal/jobs/verify.go`, a store migration in `internal/jobs/migrations.go`, the skill, a breaking change fragment | yes | planned |
| 4 | the D1 tier names | `internal/jobs/modeltiers.buzz`, `magusfile.buzz`, `hack/policy/models.buzz`, `hack/policy/guard.buzz`, `std/examples/magus/model_tier_matrix.buzz`, the generated `internal/spell/gen/decls/magus.buzz` and `internal/langservice/manifest_data.go`, a store migration in `internal/jobs/migrations.go`, AGENTS.md, `internal/agent/skills/magus-multi-agent/SKILL.md` and `reference.md`, `docs/guides/jobs/model-tiers.md`, a breaking change fragment | yes | planned |

Item 4 is independent of 2 and 3 and may follow 1 in any order.

### Known clashes

- `verified` is a field on every job status (`libs/safetyscissors/job/job.go`), and
  `verify` names a charm and `crypto.verify`. A `verify` kind would sit beside all of
  them.
- `research` is a spawn role in `hack/policy/spawn.buzz`, beside `plan`, `review` and
  `scout`. Roles stay workspace policy (ADR 0088 D4) and bind neither tier nor kind.
- `--kind` is a `magus query` flag for node kinds, and a postcondition has a `kind`.
  Same sense, another noun; D8 removes the one that would share a record.

### Principles checked

- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md): every kind is a grading branch the store already runs, and a fork whose shape contradicts its kind is refused, not advised.
- [The checker catches it](../design/principles/the-checker-catches-it.md): a verify-only job forked as `write` fails today at reap; under D6 a `read` job with no check or `open` fails at the fork, where the fix is cheap.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a missing check never means "a reader judges it"; `open` is stated or the fork refuses (D6).
- [Delete before you add](../design/principles/delete-before-you-add.md): one field replaces a flag and an enum value, and the kind names branches that exist rather than adding any.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md): items 1, 3 and 4 break stored records and flags with a migration and a fragment, and no shim.
- [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md): the enum stays Buzz and the host table stays YAML.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md): no tier or kind is special to this repository.
- [A session belongs to no agent](../design/principles/a-session-belongs-to-no-agent.md): a row names a tier and a kind, never a model or an agent.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md): the tier still only chooses which model a host runs; magus never rewrites a spawn.

## Alternatives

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

**Rights on a tier** (`tier-framing.md`, framing 2). A `read` tier would refuse write
paths at the fork, but research is read-only and needs the costliest model, so `read`
would exist at several costs. It also puts the access class in a second place,
against ADR 0088 D5. Codex keeps `model`, `model_reasoning_effort` and `sandbox_mode`
as three keys, and Cline gives Plan and Act each its own model. Reopen if read-only
rows gather at one tier.

**Six task kinds: lookup, sweep, change, review, research, integrate**
(`tier-framing.md`, framing 3). Lookup, review and research grade the same way and
differ only in prose, so magus could check 3 of the 6 words. Reopen with two of them
graded differently.

**Four kinds with `findings` as the fourth** (`tier-framing.md`'s pick). A findings
row changes nothing by its end and is settled by a check, so it grades as `read` with
a check. Reopen if scratch writes need their own grading rule; the shape has room for
a second modifier on `read`.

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

**`read-open` as a fourth kind** (`job-kind-vocabulary.md`'s pick). It reads well, and
the store's second axis (a check or prose) varies only under `read`, as the report
shows. It lost because the kind then says two things, rights and settlement, which is
the mixing this record undoes. A boolean on the spec says settlement alone, and is
refused off `read`. Reopen if a second kind ever needs an open form.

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

**Kind only, with the tier always derived from it.** That takes the pick away from
the forker, and the record of refusals keeps it there ("a model router"). Reopen
with a workspace whose forkers never override the derived tier.

## Consequences

- A verify job is `--kind read` with a check, and a merge is `--kind integrate`. The
  "no changed paths" rejection becomes a fork refusal that names the kind. The measure
  is whether those rejections fall from 16 in two weeks.
- A research job is `--kind read --open` at whatever tier it needs. AGENTS.md drops
  "only by moving up" with item 4.
- Outcome history is keyed by tier and kind, so "writes at `basic` fail here" is a
  number a workspace rule can read.
- Every workspace that names a tier, passes `--read-only` or `--delivery findings`, or
  reads the outcome record's `kind` key breaks at upgrade. This repository migrates in
  the same changes.
- A `read` job with no check is refused at the fork rather than graded by its holder.
  Today such a row passes on its filed result.
- A tier name no longer hints at the work, so the guidance AGENTS.md gave through the
  names moves to which tier a kind starts at, which stays workspace policy.

## Open questions

- The new name for `types.JobKind`. `JobGrade` is proposed: it is what the job's work
  is graded by. Item 1 waits on it.
