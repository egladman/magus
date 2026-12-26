---
title: "ADR 0088: the agent table is yaml"
order: 88
description: The table of hosts, tiers and models moves from Buzz match arms to magus.yaml under agents.hosts, and the script that changes it edits that YAML only. The tier enum and the matrix stay Buzz, role words stay workspace policy, and an agent type, not a role, carries a tier.
tags: [adr, decision, agents, tiers, config]
status: draft
date: 2026-12-23
---

# ADR 0088: the agent table is yaml

## Context

"Agent mapping" is four things in this tree, each with its own source and no
link between them. Read at `c54ac7066` on 2026-12-23:

- Tiers: the enum `routine, bounded, design, frontier`, with `bounds` and
  `skills`, in `internal/jobs/modeltiers.buzz`, declared by
  `magus\modelTiers(...)` at `magusfile.buzz:127-134`.
- Tier to model per host: four Buzz functions in `hack/policy/models.buzz:16-55`,
  passed as `hosts:` to `magus\modelTiers`. Harness spell rows carry their own
  `tier` and `alias`, and `magus.yaml` `agents.models` carries prices for ids the
  spells lack.
- Role words in a spawn title: three lists in `hack/policy/spawn.buzz:25-31`,
  parsed by `titleRole`, which accepts any word.
- Agent types: one, `magus-scout`, compiled into `internal/agent/agents.go:31-37`.
  Every shipped agent runs on the cheapest tier's model
  (`internal/interp/bindings/harness_spell.go:196-209`).

The three sources for one cell already disagree:

- The Codex spell maps routine to `gpt-5.6-luna`
  (`libs/spell/codex/harness/spell.buzz:17`); the workspace maps it to
  `gpt-6-luna` (`models.buzz:27`). The declaration wins, so the spell row is
  dead here.
- OpenCode's frontier is `anthropic/claude-fable-5-1` (`models.buzz:48`) with no
  price row anywhere; Claude Code's frontier is `claude-fable-5-2`.
- None of Cursor's three ids has a price row. A comment in `magus.yaml` says
  Composer has no published price, and nothing records that as a value.

Remapping one cell today touches up to seven places (the match arm, a price
row, the spell's `tier` and `alias`, a test, a load, an install, and a literal
`model: haiku` in the Claude Code mod), and nothing refuses a skipped step. A
tool that made the edit for a person would have to rewrite `match` arms, which
the record of refusals already turns down: a tool that rewrites a person's Buzz
owns that file from then on.

A workspace cannot add an agent type without editing Go, so this repository can
do something a consumer cannot. Research thread: `research/agent-mapping-script`,
2026-12-23, read-only. The person ruled on its eight questions the same day.

## Decision

| item                                                                                                                                                                                                                                  | State   |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| D1. The table of hosts, tiers and models lives in `magus.yaml` under `agents.hosts`: per host, per tier, a model id and an optional effort. `hosts:` leaves `magus\modelTiers`, a deliberate break recorded with its change fragment. | planned |
| The tier enum, `bounds`, `skills` and the matrix function stay Buzz.                                                                                                                                                                  | done    |
| The loader refuses a table with a wired host missing a tier, a tier the enum lacks, or a model id with neither a price row nor `price: unknown`, and names every problem at once.                                                     | planned |
| D2. The mapping script edits YAML only. It never adds an enum case or a `match` arm; a new tier is a hand edit to the enum, after which the script's plan refuses until every host has a cell.                                        | planned |
| D3. The script and its topic file live inside `magus-self-improvement`, as a Buzz script under its script directory and one topic page. No new skill.                                                                                 | planned |
| D4. Role words stay workspace policy in `hack/policy/spawn.buzz`. magus core knows only `integrate`, as today.                                                                                                                        | done    |
| D5. A role binds no tier and no agent type. An agent type carries a tier and an access class (`read-only` or `write`), and each harness spell maps the class to its own tools.                                                        | planned |
| D6. A workspace may retune only a shipped agent type's tier. Any other change is a new agent type the workspace declares under `agents.definitions`.                                                                                  | planned |
| D7. An agent's hand edit of `agents.hosts` or `agents.definitions` meets a skill demand for `magus-self-improvement`, not a denial. A person edits the YAML freely; the load refusal holds for everyone.                              | planned |
| D8. `price: unknown` is a stated value on a cell. A model id with no price row and no stated unknown stays refused.                                                                                                                   | planned |
| Refusals rows: a script that edits a workspace's Buzz enum or `match` arm; a model id on an agent type.                                                                                                                               | done    |

### Principles checked

- [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md): a model id, an effort word and a price carry no algorithm, so they move to YAML; the enum and the matrix carry behavior and stay Buzz.
- [A file a person edits is YAML](../design/principles/a-file-a-person-edits-is-yaml.md): the table is edited by a person, and `agents.models` already sits in `magus.yaml` beside it.
- [One source, every door](../design/principles/one-source-every-door.md): three sources for one cell become one, which the guard, the script, doctor and a person all read.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a missing price is refused and an unknown one is written down (D8), so no cell is priced by omission.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md): removing `hosts:` from `magus\modelTiers` is a break with no shim, and the change that makes it carries the fragment and this repository's move to YAML.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md): an agent type a workspace declares in YAML (D6) closes the gap where only magus's own Go could add one.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md): the rule that holds for every writer is the load refusal; the skill teaches the script and the demand only routes an agent to it.
- [Friction that carries meaning](../design/principles/friction-that-carries-meaning.md): a denial on every hand edit would tell every caller the same sentence, so D7 is a demand scoped to the two `agents` keys, not every `magus.yaml` write.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md): the table chooses which model a host runs for a tier; magus never rewrites a spawn the host sends, and the effort check still advises.
- [A session belongs to no agent](../design/principles/a-session-belongs-to-no-agent.md): job rows keep naming a tier, never a model or an agent; the script reads and writes no job row.

## Alternatives

**A YAML file this repository's `models.buzz` reads.** No core change, but a
script shipped in a skill cannot know where a workspace keeps such a file, so a
consumer gets nothing. Revisit if `magus.yaml` stops being the place a workspace
declares agent settings.

**Keep the table in Buzz and have the script print the edit.** Every gap in
Context stays: three sources, prices skipped without a word, no load refusal.
Revisit if YAML cannot express a cell, such as a model choice that depends on
something other than host and tier.

**Keep `hosts:` in `magus\modelTiers` beside the YAML.** Two doors to one cell
is how the Codex routine row went dead. A table in both refuses at load until
the break is merged. No reason to revisit is known.

**A script that edits the Buzz enum and `match` arms (D2).** Refused: a tool that
rewrites a person's Buzz owns that file from then on (record of refusals,
[ADR 0075](0075-a-process-run-in-a-container-writes-one-image-layer.md),
Alternative H). Adding a tier is rare and the checker already refuses an
incomplete `match`. Revisit if adding a tier becomes frequent enough that the
hand edit is the cost.

**A new skill for the script (D3).** The skill set's description budget is about
185 characters per skill across 13, and remapping happens a few times a year.
`magus-multi-agent` loads before every spawn, so its body should not grow for a
rare act. Revisit if `magus-self-improvement` is not merged or cannot hold
topic files.

**Role words as a magus concept, with `agents.roles` in the table (D4).** No
consumer has these words; they are this repository's Buzz, and Go knows only
`integrate`. Revisit when a second workspace declares its own roles.

**A role that binds a tier and an agent type (D5).** "Add role X with tier Y
and tools Z" would put a model choice in a spawn title, and the tier already
belongs to the job row. Revisit with a case where the title is the only place
the choice can be read.

**A workspace that rewrites a shipped agent type's instructions or access
(D6).** Then the shipped name means different things in different workspaces,
and an upgrade that changes the shipped instructions silently loses to the
workspace copy. Revisit if retuning the tier proves too narrow for a real case.

**A denial on an agent's hand edit of the table (D7).** The load refusal already
stops an inconsistent table whoever wrote it; a denial on top would block a
correct edit and teach nothing. Revisit if agents meet the demand and still
leave tables the loader refuses.

**Refuse every cell without a price row (D8, without the stated value).**
Cursor's Composer has no published price, so Cursor could not be mapped at all.
Revisit if every host publishes prices.

## Consequences

- Remapping a cell is one YAML edit and a load, or one `apply` through the
  script. The Codex spell's dead `tier` field, OpenCode's unpriced Fable and the
  three Cursor ids each become a row, a stated unknown, or a load refusal.
- Every workspace that passes `hosts:` to `magus\modelTiers` breaks at upgrade
  and must move its table to `magus.yaml`. This repository moves in the same
  change.
- The script waits on `magus-self-improvement` existing with a `script/`
  directory and topic files
  ([ADR 0087](0087-skills-nest-provider-parts.md), planned), and on a read door
  for the table (`magus describe tier`).
- Role words stay unchecked by core. A title with a role nobody declared still
  passes unless this repository's policy refuses it.
- An agent type names a tier, never a model id; its model is resolved per host
  from the table.

## Open questions

- Can `splice` write `magus.yaml` and keep its comments? The file is heavily
  commented, and a round trip that drops them would itself refuse the script's
  `apply`.
- Does a magusfile-loaded module read `magus.yaml` cells, or must the loader hand
  them in? The build rows assume the loader reads them in Go.
- What do `harness_drift` and `magus agent harness verify` report for a stale
  agent file? `harness_drift` reads no agent file today.
- Should each harness spell declare the spawn field that carries effort and the
  words it accepts, replacing the per-host `if` chain at
  `hack/policy/guard.buzz:572-590`?
