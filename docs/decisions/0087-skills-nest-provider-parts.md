---
title: "ADR 0087: skills nest provider parts"
order: 87
description: >-
  One shape for every skill, shipped or local. SKILL.md and its topic pages are generic, script/ holds generic Buzz plus one script/provider.buzz with a row per provider, and provider/<vendor>/<product>/ holds the part for one product, at the same path as the spell it pairs with and selected by plain equality with that spell's stated name. No magus.yaml key is added; ci.remote_gate is renamed and checked against the registered spells. A script moves into a skill when that skill is how an agent reaches it, pull requests first. Retro joins magus-workspace-rules, which is renamed magus-self-improvement. A skill that must load gets one typed demand in workspace Buzz policy, which the guard enforces and from which the AGENTS.md table and the Go constants are generated; a skill with no demand is reference text with no load target.
tags: [adr, decision, skills, provider, agents, layout, guard]
status: accepted
date: 2026-12-23
---

# ADR 0087: skills nest provider parts

## Context

The roadmap puts the Buzz scripts agents run into the skills that send agents to them.
Two things stand in the way: those scripts call one vendor's programs, and the skills
that would hold them load too rarely to carry anything.

Where the provider is stated, read at `579e2d1da` on 2026-12-23:

- `magus.yaml` does not name the code host. Its one provider value is
  `ci.remote_gate: github-actions`, a string nothing validates
  (`internal/config/config.go:678`). `remote_gate: githib-actions` loads, and the push
  denial prints it. The key is unreleased, and its name carries a word this repository
  does not use.
- The review provider is stated in the root magusfile, `magus\review.provider(ghReview)`,
  whose spell is named `github-review`.
- Every provider spell's name is its directory under `libs/spell/` with `/` written as
  `-`: `github-actions`, `github-review`, `github-queue`, `gitlab-ci`. All four hold.
- [Providers](../concepts/providers.md) already defines a provider as a spell a
  magusfile selects for one contract. The glossary had no entry for the word.

Where scripts and skills sit:

- Shipped skills live in `internal/agent/skills/<name>/`. The catalog installs exactly
  `SKILL.md` and `reference.md`; no other file can ship.
- Local skills live in `.agents/skills/<name>/`. Bootstrap links the whole directory into
  every host root, so a nested file already reaches every host.
- The pull request family is seven scripts across `hack/ci/` and `hack/dev/`, with 29
  `gh` calls in `hack/ci/pull-requests.buzz` alone. The retro family is thirteen scripts
  across `hack/retro/` and `hack/dev/`. ADR 0077's 2026-12-11 amendment put every script
  a person or an agent runs in `hack/`.
- `hack/lint/provider-io-is-buzz.buzz` lets every file under `hack/dev/`, `hack/ci/`,
  `hack/remote/` and `hack/bench/` call a provider, so for scripts the fence is a whole
  directory.

How often a skill loads, from Claude Code transcripts of sessions started 2026-12-09 to
2026-12-23 (522 sessions, 37 roots and 485 subagents):

| Skill                     | What makes it load                  | Sessions that needed it | Loaded |
| ------------------------- | ----------------------------------- | ----------------------- | ------ |
| `magus-buzz-lang`         | guard demand                        | 30                      | 83%    |
| `magus-multi-agent`       | guard demand                        | 18                      | 61%    |
| `magus-vcs-hygiene`       | description, table, two guard hints | 267                     | 41%    |
| `babysit-pull-requests`   | description                         | 57                      | 16%    |
| `magus-run`               | description, table                  | 315                     | 7%     |
| `magus-local-development` | description                         | 107                     | 1%     |

- The seven `magus-multi-agent` sessions that never loaded it were all refused and did
  not spawn. No demanded act passed without the load.
- `magus-local-development` loaded in 1 of 107 sessions that edited Go. The refusals row
  "a skill as the home of a rule that must hold on every edit" recorded 20 percent for
  2026-09-15 to 2026-10-13; its conclusion stands and its number is stale.
- A demand can be made for three skills only, all shipped, all compiled Go
  (`internal/guard/skill.go`). A local skill cannot be demanded: it has no typed
  reference, and Buzz policy cannot ask whether a skill loaded.
- The `AGENTS.md` skills table, guard hint strings and local skills name skills in prose
  no check reads. The table names `magus-workspace-rules`, which this record renames.
- Codex reports no skill loads, so every demand stands down there.

## Decision

Decided by the person on 2026-12-23. A row marked _planned_ is decided and not built.

### The shape of a skill

One shape for a shipped skill's source, a local skill and an installed copy:

```text
<skill>/
  SKILL.md                    generic: the acts, their order, what stays with the person
  reference.md, <topic>.md    generic, read on demand
  script/                     generic Buzz
    <verb-phrase>.buzz
    provider.buzz             the one generic file that names providers: one row per stated name
  provider/
    <vendor>/<product>/       the same path as libs/spell/<vendor>/<product>/
      steps.md                the commands, labels, words and limits on this product
      calls.buzz              every call to this product, under the contract's verb names
```

| Item                                                                                                                                                                  | Enforcement                      | State   |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------- | ------- |
| `SKILL.md` and topic pages are generic: they name no provider program and no provider host                                                                            | `provider-io-is-buzz`, text half | planned |
| `script/` holds generic Buzz. Its `provider.buzz` is the one file that names providers, one row per stated name                                                       | review                           | planned |
| A stated name with no part fails, naming the path to add. `provider.buzz` never returns an empty list                                                                 | a test beside `provider.buzz`    | planned |
| A provider part sits at `provider/<vendor>/<product>/` and exists only where `libs/spell/<vendor>/<product>/` does                                                    | new lint `skill-provider-parts`  | planned |
| A stated name selects its part by plain equality: `github-review` selects `<skill>/provider/github/review/`. Nothing parses the name and nothing reads the remote URL | `skill-provider-parts`           | planned |
| A provider spell's `mgs_getName()` is its directory tail with `/` as `-`. Harness spells are exempt; their name is the host id                                        | `skill-provider-parts`           | planned |
| A provider call sits only under a `provider/<vendor>/` directory, a provider spell or `.github/`. The blanket allowance for `hack/` script directories goes           | `provider-io-is-buzz`            | planned |
| No part is written for a provider nobody uses                                                                                                                         | review                           | planned |
| `steps.md` and `calls.buzz` are working names, settled when the first part is written                                                                                 | review                           | planned |
| `script/` and `provider/` are singular, as every directory this repository names                                                                                      | ADR 0077's singular-name rule    | planned |
| A shipped skill installs every file in its `script/` directory except its tests                                                                                       | catalog tests                    | done    |
| A shipped skill installs only the provider parts its workspace states. Built when the first shipped skill carries a part                                              | catalog tests                    | planned |

`calls.buzz` is where calls wait until the contract has them. As the review and CI
contracts gain rerun, label and open ([ADR 0011](0011-typed-provider-calls.md)),
`calls.buzz` shrinks into the spell and `steps.md` stays.

### Where the provider is stated

| Item                                                                                                                            | Enforcement             | State   |
| ------------------------------------------------------------------------------------------------------------------------------- | ----------------------- | ------- |
| No new `magus.yaml` key. Review is read from `magus\review.provider`, CI from the CI key below                                  | review                  | planned |
| `ci.remote_gate` is renamed. The new name is the person's pick and drops the word "gate"                                        | the record of the break | planned |
| That key is checked against the registered CI provider spells when the workspace loads; an unknown name fails with the list     | a load test             | planned |
| [Provider](../glossary/provider.md) is a glossary entry: the spell a magusfile selects per contract, named `<vendor>-<product>` | the glossary            | done    |

### Where a script lives

| Item                                                                                                                                                           | Enforcement                                    | State   |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------- | ------- |
| A script moves into a skill's `script/` when that skill is how an agent reaches it, one family at a time. Everything else stays where ADR 0077 puts it         | `hack/README.md` and `hack/lint/layout.buzz`   | planned |
| The pull request family moves first, into `babysit-pull-requests`, which widens to cover delivery: open, update, check, merge the base in, queue. No new skill | `buzz-test`                                    | planned |
| Buzz a workflow runs, such as the dashboard half of `pull-requests.buzz` and `merge-queue.buzz`, goes to `.github/actions/queue/`, as ADR 0077 already says    | ADR 0077's workflow rule                       | planned |
| Retro joins `magus-workspace-rules`, which already holds the self-improvement checklist. That skill is renamed `magus-self-improvement`                        | `skill-names-resolve`                          | planned |
| `gopherbuzz-self-improve` leaves the shipped tree for `.agents/skills/`                                                                                        | `skills-generate-declares-every-shipped-skill` | planned |

[ADR 0077](0077-hack-is-emptied-before-it-is-judged.md) is amended to match on 2026-12-23.

### The skill demand model

| Item                                                                                                                                                           | Enforcement                                | State   |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------ | ------- |
| A skill that must load has one typed declaration: the skill, an optional section, and the act class it must precede                                            | Buzz type check at policy load             | planned |
| Demands are declared in workspace Buzz policy, through a call any workspace has. The three compiled demands become declarations in the binary's default policy | the guard                                  | planned |
| The guard enforces each demand: the act is refused until the skill or its section is read                                                                      | a generated guard test per demand          | planned |
| The `AGENTS.md` skills table is generated from the demands, inside a managed block. A row with no demand is deleted                                            | the generator's drift check                | planned |
| Go names a shipped skill through generated constants. `MustSkill` and its init panic go                                                                        | `go build`                                 | planned |
| A skill with no demand is reference text. Nothing promises it loads, and its load rate is not a target                                                         | the measure below                          | planned |
| The first new demand is `babysit-pull-requests`, at the first `gh pr` or pull request script call                                                              | the guard                                  | planned |
| Codex gets a read hook, so a read of `SKILL.md` counts as a load and demands hold there                                                                        | the Codex harness spell's hook test        | planned |
| A measure prints, per demand, the sessions where the act passed with no load. That count must be 0; a host that cannot observe loads prints as not covered     | a retro script in `magus-self-improvement` | planned |

### Principles checked

- [Told, never guessed](../design/judgment/told-never-guessed.md): relied on. The provider
  is read from what the workspace states, never from the remote URL.
- [No silent defaults](../design/judgment/no-silent-defaults.md): relied on. A stated name
  with no part fails naming the path; an unknown CI name fails with the list; a host that
  cannot observe loads is reported as not covered.
- [Provider I/O is Buzz](../design/judgment/provider-io-is-buzz.md): relied on and
  tightened. Its fence moves from whole `hack/` directories to `provider/` directories.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  relied on. Local and shipped skills share one shape, and demands are declared through a
  call any workspace has. The three compiled demands move out of Go into default policy.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md):
  relied on. A skill loads because the guard refuses the act, the only mechanism the
  measure shows working; the table is a view of the rule, not the rule.
- [One source, every door](../design/principles/one-source-every-door.md): relied on.
  One demand declaration feeds the guard, the `AGENTS.md` table and the measure.
- [A measure is not the goal](../design/principles/a-measure-is-not-the-goal.md): relied
  on. Load rate stops being a target; unloaded demanded acts are the count that matters.
- [Delete before you add](../design/principles/delete-before-you-add.md): relied on. No
  stub parts, no new config key, and `MustSkill` and the hand-written table rows go.
- [Capability is not a reason](../design/principles/capability-is-not-a-reason.md):
  relied on. The catalog learns nested files only when a shipped skill needs them.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md):
  checked. A part is chosen at install, written ahead of time and versioned. Nothing
  rewrites a skill per session, and the guard points at text rather than inserting it.

## Alternatives

### A new magus.yaml key naming the vendor

One `provider: github` key would select every part. It lost because it is a second
statement that can disagree with the spells the magusfile wires, and vendor names would
enter core as an enum. Evidence: the review provider is already stated in the magusfile
and the CI name in `ci.remote_gate`. It reopens if a contract appears with no spell to
state it.

### Parts directly under the vendor, or one directory per stated name

`<skill>/github/` is shorter, and `<skill>/provider/github-review/` mirrors the stated name. The
first lost because a lint would have to know which child directories are vendors; the
second because it breaks the one-to-one path with `libs/spell/<vendor>/<product>/`.
Evidence: all four provider spells follow the vendor and product tail. Either reopens if
a provider spell stops following it.

### The part ships with the spell

`libs/spell/<vendor>/<product>/skill/<skill>.md` would make adding a provider touch one
directory. It lost because spells publish apart from the binary, so a part could disagree
with the generic text it completes, and the person asked for the nesting inside skills.
It reopens if parts start changing with their spell more often than with their skill.

### Scripts stay in hack/ and a skill only names them

ADR 0077's 2026-12-11 amendment. It lost because a skill reached by its description loads
in 1 to 16 percent of sessions, so a script reached only through prose that names its
path is found by grep or not at all. Evidence: the load table. ADR 0077's noun directories
are unbuilt, so a script moves once. It reopens if demands make every family reachable
without moving it.

### Retro as its own local skill

The research recommended a separate `retro` skill that ends by pointing at
`magus-workspace-rules`. It lost to the person's pick: one skill for looking back and
deciding what to change, so the evidence and the decision are not split across two loads.
Evidence: `magus-workspace-rules` already holds "Self-improvement: the checklist". It
reopens if the shipped skill cannot carry this repository's scripts (open question 2).

### Demands in skill front matter

A `demand:` key in `SKILL.md` is simpler to read. It lost because it is checked only by
a lint, while a Buzz call is type-checked, testable and sits beside the other rules this
repository adds. It reopens if consumers find Buzz policy too heavy for one line.

### Accept the gap on a host that reports no loads

Print Codex as not covered and leave it. It lost because every demand would stand down on
one of the hosts this repository runs. It reopens if a read hook cannot tell a `SKILL.md`
read from any other.

### Better descriptions

Rewrite descriptions until skills load. It lost on the measure: descriptions alone sit
between 1 and 16 percent, and the 61 percent once seen for `magus-local-development`
came from job briefs naming it; it fell to 1 percent when briefs stopped. It reopens if a
host starts loading skills by description reliably.

## Consequences

- Adding a provider is a spell plus one part per skill with a `provider/` directory. It
  touches no generic prose and no script logic.
  [CONTRIBUTING.md](https://github.com/egladman/magus/blob/main/CONTRIBUTING.md#adding-a-provider)
  carries the steps.
- `hack/` loses the pull request and retro families. `hack/README.md`,
  `hack/lint/layout.buzz`, the root magusfile's globs, two docs pages, one workflow and
  about ten denial strings change with the moves. Denial text should be served from
  `scripts.idx` first, so a move edits no policy.
- Renaming `magus-workspace-rules` and `ci.remote_gate` are deliberate breaks, each
  recorded in its own change.
- Every demand spends an agent's first action at that act. A demand is added only with
  the act, the harm and a count.
- The refusals row on a skill as the home of an every-edit rule is rewritten with the new
  figures when the demand model is built.

## Open questions

### 1. What is ci.remote_gate renamed to?

The person picks the name before more reads depend on the key.

### 2. How does a shipped skill carry repository-only scripts?

`magus-self-improvement` ships in the binary, and the retro scripts are this
repository's. Either the shipped skill holds the generic checklist and a local skill
beside it carries the scripts, or the scripts become something any workspace runs and
ship with it. An installed script is run by its path under the skill directory.

### 3. What is the demand call named, and how does Buzz name a local skill?

`demand` is a placeholder. A local skill name is checked either when policy loads or
through a generated enum that `--check` can see.

### 4. Does the load marker count across checkouts?

During the research, a load in one checkout did not clear a demand in another. That is
fixed before any demand is added.

### 5. Does a demanded skill's description drop its "use before" clause?

Once the guard says it at the act, the clause costs every session and buys nothing.
