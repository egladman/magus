---
title: Model tiers
description: Declare the model tiers your jobs run at in the root magusfile, map each to a harness's model, and optionally register a function that picks a tier when a job is forked.
tags:
  [
    jobs,
    magus job,
    model tiers,
    models,
    skills,
    magus job fork,
    MGS1052,
  ]
---

# Model tiers

A job row can say which model its worker runs on. A model tier names a rung of
that choice in your own words, cheapest first, so a row, a rule or a report says
`routine` instead of a model id that changes every few months. The magusfile
declares the tiers once. magus records the tier on each job when it is forked and
never changes it afterward.

magus does not route anything. It never picks a model for a call, retries a job
at a dearer tier or switches a worker mid-run. A tier changes only when someone
edits the row, the matrix function or the declaration, which keeps the choice of
how much to spend with a [human in the loop](../../design/principles/human-in-the-loop.md).

## What a workspace gets by default

With no declaration, the workspace uses the `magus/modeltiers` module. Its five
tiers are named for the work each takes:

| tier       | the work                                              | Claude Code row |
| ---------- | ----------------------------------------------------- | --------------- |
| `routine`  | mechanical edits, fixtures, docs and lookups          | Haiku           |
| `bulk`     | routine work too large for routine's context cap      | Haiku           |
| `bounded`  | implementation inside a known scope, and the default  | Sonnet          |
| `design`   | architecture, public APIs, migrations and integration | Opus            |
| `frontier` | work moved up after it failed at `design`             | Fable           |

Routine workers have a context limit of 100000 tokens and bulk workers 400000.
Bulk runs the routine model for mechanical work that does not fit in routine's
limit, such as a rename across many files. Both prefer the `full` skill
variant, which asks for the reference up front so a smaller model can follow the
detailed steps. Other tiers prefer `short` and consult linked sections as needed.

`magus job fork` advises a job whose scope its tier's limit may not hold, under
the [`model-tier-scope`](../../reference/rules/model-tier-scope.md) rule. The
scope is the bytes of the job's instructions and of every file its write paths
name. A byte costs at most one token, so a scope within the limit in bytes is
never judged. Past that, the fork predicts the tokens from the median context
per byte that recorded jobs at the tier reached, and names the cheapest tier
above whose limit holds them. With no recorded job to predict from, the advice
says the scope was not judged. Set the rule to `deny` to refuse a fork
predicted past the limit.
No tier caps how many of its jobs
are live at once; a cap applies only where a magusfile declares one. The module
names no model, and
the default maps no harness to one: until a magusfile maps a harness with
`hosts`, below, a tier has no model alias for any harness.

`magus\modelTiers(null)` turns tiers off.

## Update a harness model

New model releases are a normal workspace configuration change. If your harness
can spawn the model, you can map it to an existing tier without updating magus.
For example, a workspace that adopts GPT-6.2 Astra for its `design` work can
keep the same tier name, rank and limits.

Choose models by the work each tier handles. This repository uses Astra for
complex Codex design work and Sol for bounded implementation.[^openai-models]
Claude Code uses Opus for design work and Fable as the next step for harder
work.[^anthropic-models] A harness can share one model across those adjacent
tiers.

1. Find `magus\modelTiers` in the root `magusfile.buzz`. Follow the function
   under `hosts` for the harness you want to update. It may live in an imported
   Buzz file. If your workspace uses the defaults and has no host mapping, start
   with [Declare your own](#declare-your-own).
2. Replace the model string in the tier's `match` arm with the exact ID the
   harness accepts for a spawn. If two adjacent tiers share the old model,
   decide whether to update both arms. Update the model IDs in your tests
   and any assertion that two tiers share an alias.

   ```diff
   -        .design -> "gpt-6-astra",
   +        .design -> "gpt-6.2-astra",
   ```

3. From the workspace root, run `magus ls` to load the declaration. If the
   mapping lives in a separate Buzz file with tests, run those too.

   ```sh
   magus buzz -t --embedded <mapping-file>
   ```

4. On the next fork at that tier, use `magus describe job <job>` to review the
   recorded tier. A job that names a concrete model explicitly keeps that
   model.

## Declare your own

To define your own tiers or supply the first harness mapping, add a declaration
to the root magusfile. If your workspace already has one, edit that declaration.

```buzz
import "magus";
import "magus/agent";
import "spells/claude-code/harness" as claudecode;

enum ModelTier { routine, bulk, bounded, design, frontier }

fun claudeCode(tier: ModelTier) > str {
    return match (tier) {
        .routine -> "haiku",
        .bulk -> "haiku",
        .bounded -> "sonnet",
        .design -> "opus",
        .frontier -> "fable",
    };
}

fun bounds(tier: ModelTier) > magus\agent\ModelTierBounds {
    return match (tier) {
        .routine -> magus\agent\ModelTierBounds{ maxContext = 100000 },
        .bulk -> magus\agent\ModelTierBounds{ maxContext = 400000 },
        .bounded -> magus\agent\ModelTierBounds{},
        .design -> magus\agent\ModelTierBounds{},
        .frontier -> magus\agent\ModelTierBounds{ maxLive = 1 },
    };
}

fun skills(tier: ModelTier) > magus\agent\SkillVariant {
    return match (tier) {
        .routine -> magus\agent\SkillVariant.full,
        .bulk -> magus\agent\SkillVariant.full,
        .bounded -> magus\agent\SkillVariant.short,
        .design -> magus\agent\SkillVariant.short,
        .frontier -> magus\agent\SkillVariant.short,
    };
}

final cc = magus\harness.provider(claudecode);

magus\modelTiers(ModelTier, default: ModelTier.bounded,
    hosts: {cc: claudeCode},
    bounds: bounds, skills: skills);
```

- **The enum is yours.** Its order is the rank, cheapest first. An invalid
  case reference fails when the workspace loads.
- **Every mapping is a `match` over the enum.** Each supplied function must
  cover every case.
- **`hosts` is keyed by harness.** `magus\harness.provider` returns the
  harness id; keep it, as `cc` above, and use it as the key. A call that
  ignores the return value wires the harness all the same. The harness must be wired
  above the declaration. The function answers the model alias that harness spawns
  for the tier, such as the string `sonnet`. A harness with fewer models than
  tiers repeats the nearest one: adjacent tiers may share an alias, and a spawn
  of it resolves to the cheaper of them. Two tiers apart cannot share one, and
  `magus describe job` names the tiers a job's alias stands for.
- **`bounds` caps a tier.** `maxLive` is how many jobs at the tier may be live at
  once and `maxContext` the tokens a worker at the tier may reach. A field left
  out is no cap.
- **`skills` sets a delivery preference** for the tier. Both `short` and
  `full` use the same [installed skill](../integrations/agents/skills.md).

magus calls each function once per tier while the magusfile loads, and keeps
none of them. A declaration it cannot use stops the load with
[MGS1052](../../reference/codes/magusfile/MGS1052.md): tiers that are not an enum,
a default that is not one of its cases, a host the magusfile did not wire, a
function that raises or answers the wrong type, a second call, or a call from a
project's magusfile instead of the root one.

## Add a tier

Add a tier when the work needs a separate rank, limit or skill policy. The
enum and its policy live in your workspace's Buzz code. A new tier requires
no magus release.

1. Add a case to your enum at the intended rank, cheapest first. If you use
   `magus/modeltiers`, declare a workspace enum with the cases you want and
   pass it to `magus\modelTiers`.
2. Supply `bounds` and `skills` functions that cover every case of your enum.
   Add an arm for the new case to each host function. An adjacent tier can
   share the same model alias. Review the default and any matrix function
   that chooses a tier.
3. Run `magus ls` and the tests for your mapping. If a function leaves out
   the new case, the workspace load reports the incomplete declaration.

## Which tier a job gets

The store assigns the tier when a row is created or its `model` changes, whichever
door writes it: `magus job fork`, `magus job apply`, or `magus\workspace().putJob` from a
magusfile or the client MCP tool. It tries these in order and records which step
decided:

1. **The row.** A `model` that is a tier name wins (`row`), and so does a `model`
   that a harness's `hosts` function maps to a tier, such as `opus`: the job takes
   that tier and keeps the model. An alias that two harnesses map to different
   tiers fails the fork, since it names no one tier. A `model` that names no tier
   and no alias is kept as the row's word and the job takes the declared default's
   rank; hosts name their models differently, so the fork records the mismatch in
   the reason instead of refusing it. `magus job fork --model` takes either.
2. **The matrix.** The function registered with `magus\modelTier`, when the
   row names no model (`matrix`). It may decline with `null`.
3. **The default.** The declaration's default, with the skill variant the
   declaration gives it (`default`). A workspace that declares nothing records the
   shipped default.

The record holds the tier, its rank, the skill variant, the source, the reason and,
for a matrix, the magusfile that registered it. `magus job fork` prints it:

```text
model tier: routine (rank 0), matrix: "1 file" at magusfile.buzz
```

`magus describe job` prints the same line and the skill variant under it, and
`magus ls jobs` shows the tier in the MODEL column of a row that names no model.
Editing a row without changing its `model` leaves the tier alone, and nothing
re-runs the matrix: a tier changes when someone edits the row, the matrix or the
declaration.

A fork that would put more jobs at a tier than its `maxLive` allows is refused
before anything is written, and the message names the bound. The count is the
live jobs recorded at that tier, read inside the write, so two forks racing for the
last place cannot both take it. A matrix that raises, or answers with a tier the
declaration lacks, a skill variant that is not one, or no reason, fails the fork;
it never falls through to the default.

`magus job apply --dry-run` assigns nothing and does not run the matrix.

## Pick a tier with a matrix

The matrix is a function of the job's declared record and the workspace's
recorded history. The record's `writeProjects` are the projects that own the
job's write paths, found the way `magus describe job` finds a job's projects.
`history` holds one record per tier and job kind, folded from the outcomes magus
keeps in the run history (`history_path`). An outcome is recorded when a job that
ran at a tier ends: its holder ends it, the sweep or `magus job prune` ends it as
`no_return`, or the session holding it closes.

It runs once, at fork, with the job store read-only: every `magus\job` member
raises inside it. It returns `null` to let the default decide, or an object with
`tier`, `skills` and a non-empty `reason`. A result missing any of the three fails
the fork.

```buzz
import "magus";
import "magus/agent";
import "magus/modeltiers" as modeltiers;

object Choice { tier: modeltiers\ModelTier, skills: magus\agent\SkillVariant, reason: str }

fun routineHolds(req: ModelTierRequest) > bool {
    foreach (r in req.history) {
        if (r.rank == 0 and r.kind == req.kind and r.jobs >= 10 and r.passLower < 0.5) { return false; }
    }
    return true;
}

fun choose(req: ModelTierRequest) > Choice? {
    if (req.readOnly or req.check == null) { return null; }
    if (req.writeFiles <= 3 and req.writeProjects.len() == 1 and routineHolds(req)) {
        return Choice{
            tier = modeltiers\ModelTier.routine,
            skills = magus\agent\SkillVariant.full,
            reason = "{req.kind.value} job, {req.writeFiles} files",
        };
    }
    return Choice{
        tier = modeltiers\ModelTier.bounded,
        skills = magus\agent\SkillVariant.short,
        reason = "wide write set, or routine failing {req.kind.value}",
    };
}

magus\modelTier(choose);
```

This one sends small, checked jobs to routine until routine has failed half of
ten or more jobs of the same kind. The history is the same set of numbers
`magus insight` reports and the `model-tier-fit` check in `magus doctor` judges,
so the matrix and a person read one record.
The same file is the compiled example under `std/examples/magus`.
Beside `passLower` over every ending, `firstPassLower` bounds the pass rate of first
attempts alone (`first_pass_lower` in `magus insight`), so a tier that passes only
once a job is forked again reads lower there.

Read-only and unchecked jobs fall through to the default, because a job nothing
can verify is the wrong place to try a cheaper model.

## Where to go next

- [Jobs](../jobs.md): the plan a tier is recorded on.
- [`magus\modelTiers`](../../reference/buzz/magus.md) and `magus\modelTier`
  in the Buzz reference.

[^openai-models]: [OpenAI model selection](https://developers.openai.com/api/docs/guides/model-selection)
    recommends Astra for complex projects and Sol for most Codex tasks.

[^anthropic-models]: [Anthropic's guidance for Fable 5.2](https://www.anthropic.com/claude-fable-and-mythos-5-2)
    describes Opus as the everyday starting point and Fable as an escalation
    for harder work.
