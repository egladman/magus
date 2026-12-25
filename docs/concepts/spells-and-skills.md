---
title: Spells and skills
order: 5
page_type: overview
description: A spell is Buzz that magus calls and acts on; a skill is text an agent reads and acts on. Which one a piece of knowledge belongs in, with the cases where they meet.
tags: [spells, skills, agents, providers, guard, boundary]
---

# Spells and skills

magus calls a spell by name and acts on its typed answer. An agent reads a skill
and decides what to do next. Everything else on this page follows from who the
reader is.

|                        | Spell                                                         | Skill                                                          |
| ---------------------- | ------------------------------------------------------------- | -------------------------------------------------------------- |
| Read by                | magus                                                         | an agent, or a person                                          |
| Written in             | Buzz, against a contract of reserved function names           | Markdown                                                       |
| Holds                  | how one tool, provider or agent host is reached               | how to carry out one kind of task, and why                     |
| Answers with           | typed data: a command to fork, a list, a record               | nothing; it is read                                            |
| Checked by             | the Buzz checker and the spell contract, before anything runs | a stamp for a shipped skill; review for a local one            |
| Enters a workspace     | a magusfile binds or selects it                               | `magus agent install`, or a directory the workspace tracks     |
| Takes effect           | on every run that reaches it                                  | when a host loads it                                           |
| Changed by a workspace | copy it out and declare the copy                              | never in place for a shipped one; a local skill sits beside it |

A target that calls a spell's op runs it. Nothing makes an agent load a skill
unless a guard rule refuses an act until it has, so no rule lives in a skill. A
rule that must hold goes in the
[guard](../guides/integrations/agents/guard.md) or a lint, and a skill at most
explains it.

## Which one is it

Ask in order and stop at the first yes.

1. Must it hold whoever acts, and can a program check it? It is a guard rule
   or a lint, and neither a spell nor a skill.
2. Does magus call it by name, and does the answer change what a run does,
   hashes or records? It is a spell: an op when magus forks a command, a
   contract function when magus asks a question.
3. Is it one command that one target runs? It is a
   [cantrip](../glossary/cantrip.md), and it stays in that target.
4. Is it the order of several calls for one kind of task, with judgment
   between them? It is a skill.
5. Must every session know it on every edit? It is one short line in
   `AGENTS.md`.
6. None of these? It is a docs page or a decision record.

## What belongs in each

| It is                                                        | Home                              |
| ------------------------------------------------------------ | --------------------------------- |
| a tool's arguments, cache inputs and outputs, version window | the toolchain spell               |
| one call to a provider: list pull requests, rerun a job      | a verb in the provider's contract |
| an agent host's hooks, tool names and skill directories      | the harness spell                 |
| the order of acts, when to stop, what stays with a person    | the skill's `SKILL.md`            |
| "never do this"                                              | a guard rule                      |

## Where they meet

A harness spell says where skills go. `mgs_getSkills` names the directories a
host reads, and the spell's limits say whether the host reports a skill being
loaded. The spell is the wiring and the skill is the content.

A guard rule can hold an act until a skill is loaded. The built-in
[buzz-before-skill](../reference/rules/buzz-before-skill.md),
[spawn-before-skill](../reference/rules/spawn-before-skill.md) and
[architecture-before-skill](../reference/rules/architecture-before-skill.md)
rules do this, and stand down on a host that does not report skill loads. The
rule is the enforcement; the skill is what gets read.

## Not built yet

Two joins between spells and skills are planned and absent today:

- A workspace declaring, in its own Buzz policy, which skill must be read before
  which class of act. Today the only such rules are the three compiled ones
  above.
- A skill's part for one vendor's product, at
  `provider/<vendor>/<product>/`, named for the spell it pairs with. It would
  hold the product's own words, and the calls the spell's contract has no verb
  for yet, until the contract gains them.

## Good

- `shellcheck` is an op on the `bash` spell. Shell is a language a project
  binds, and the op has inputs worth hashing.
- `find_review` is a verb on the review provider. A pull request skill says when
  to call it and what a red check means.
- The guard refuses a raw `go test` and serves `magus run test <project>`. The
  `magus-run` skill explains how to read a failed run, which no refusal can.

## Bad

- A spell that wraps one command a single target runs. That is a cantrip.
- A spell op that polls checks, classifies the failures and decides whether to
  rerun. An op is data magus forks; a loop with a decision in it belongs to a
  skill.
- A skill line that says never to run `git add -A`. The guard already refuses
  it, and the sentence is a second copy that drifts.
- A `gh` call a skill spells out when the review provider has a verb for it.
- A skill whose body is how to call one tool. That is the tool's own
  description.

## See also

- [Spells](spells.md), [Providers](providers.md)
- [Skills](../guides/integrations/agents/skills.md)
- [What ships, and how a workspace owns it](shipped-and-yours.md)
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md)
