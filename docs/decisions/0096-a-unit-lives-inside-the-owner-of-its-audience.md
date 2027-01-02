---
title: "ADR 0096: a unit lives inside the owner of its audience"
order: 96
description: A unit's place follows its audience, the importers outside its subtree plus the readers the graph cannot see. Core measures audience, owner and reach per directory; the workspace's Buzz judges, scoped to the zones it declares. The refusal sits at fork, where a row declares each directory it creates; the guard looks the declaration up, and lint proves it over real edges. A rule file nothing runs and a script a skill names that does not exist both fail conventions.
tags: [adr, decision, placement, packages, graph, lint, guard, jobs]
status: accepted (in progress)
date: 2026-12-25
---

# ADR 0096: a unit lives inside the owner of its audience

## Context

PR #1288 put a new Go package at `types/checkout`. Its four hand-written importers were
`cmd/magus`, `internal/disk`, `std` and `internal/checkout`, and each of the first three
also imports `internal/checkout`. The package belonged at `internal/checkout/types`, the
shape `internal/queue/types` already has. Read at `1fe4c95911` on 2026-12-25:

- No file, lint or guard rule stated that nesting. `AGENTS.md` said the opposite: a type a
  script reads "lives in `types/`", and `types/` holds what
  the `types-hold-domain-types` lint lets stay.
- That script was listed in `analyzers.buzz` by nothing, and no magusfile or workflow ran
  it. Run by hand with `--report`, it printed "103 of 574 types in types/ fail". Its keep
  rule let a type with a Buzz mirror stay at the top level, which is the opposite of the
  nesting rule. Its scope read only files directly under `types/`, so a new `types/<x>/`
  never entered it.
- The guard's `architecture-before-skill` denied the first write to `types/checkout` four
  times. It only required the architecture skill to load. The worker loaded it and wrote
  on, citing a sign-off the row relayed in free prose.

The naive rule, "every importer already depends on one owner, so nest there", was measured
over `magus\graph().imports()` at the same commit, `gen/` directories left out:

| state                                  | units |
| -------------------------------------- | ----- |
| dominated by an owner and not under it | 129   |
| dominated and already under its owner  | 53    |
| no owner                               | 143   |
| no importer                            | 54    |

Of the 129, 72 are parts an entry point, the declared `composition` layer
(`internal/server`) or the analyzer registry (`libs/conventions/plugin`) wires together.
93 of the 129 have exactly one importer. A handler imported only by the server is a part,
and a types package imported only through its owner is vocabulary. Import edges alone do
not tell them apart, so as a blanket refusal the rule fires wrongly far more often than
the 0.8 the refusals page holds a check to.

The variable is the audience, not the language and not a count. `internal/queue/types` has
7 hand-written importers and is right; `types/checkout` had 4 and was wrong. Every
language magus builds draws its import boundary at a directory (`internal/guard/dir.go`):
`internal/` and the module edge in Go, `exports` and an index file in TypeScript, `export`
and the module layers in Buzz.

## Decision

The person accepted every item on 2026-12-25, and ruled D12 against the research's
recommendation: `std`'s exported Go API is read from outside the repository. The checkout
types moved to the public `vcs/checkout` for that reason.

### The rule

A unit lives inside the unit that owns its whole audience. A path outsiders can import is
a declaration a person makes, never a default.

- Audience: the hand-written importers outside the unit's subtree, plus the readers the
  workspace declares because the graph cannot see them.
- Owner: the unit every member of the audience already depends on. None means the unit is
  shared.
- Reach: who the path lets import the unit. A unit's reach is the narrowest that covers
  its audience; with an owner, that is inside the owner.

The verdict applies only at boundaries the workspace declares. Elsewhere the measure is
shown and nothing is refused, because the predicate cannot tell a wired part from
vocabulary there.

A library may be declared public as a whole. The person ruled on 2027-01-01 that `libs/pine`
is a library, so it has no `internal` folder and every package in it is public. That is the
declaration above, made once for the module, and it stands where a package's only importer
today is pine itself, as with `libs/pine/on/web/view`. A package that only one command reads
is part of that command instead, as the writer of pine's Buzz copy is part of `cmd/drawgen`.

### Parts

- **D1.** Each Dir record carries `audience`, `owner` and `reach`. A path that does not
  exist is answered from a declared audience.
- **D2.** A spell declares the path segments that narrow reach (`internal` for Go) and which
  files are tests or generated. Core names no language.
- **D3.** `libs/analyzer` ships one rule over the measure. It judges only the zones a
  project's `analyzers.yaml` lists, with exits and a baseline that only shrinks.
- **D4.** This workspace declares `types/*` as a zone through `layers`. Its policy: a unit
  in the zone is named by the root package or another public package, or it nests under
  its owner.
- **D5.** A job row declares each directory it creates under `creates`: path, audience and
  decision. The store refuses a new directory in the write paths that `creates` does not
  declare, and runs D3's policy at fork, before a worker starts. The orchestrator, which
  coined the path, is the one refused.
- **D6.** The guard's new-directory rule checks the row's `creates`. Loading a skill clears
  nothing.
- **D7.** `describe file` and `explain dir:` on a missing path answer with the zone, the owner
  and the policy line.
- **D8.** A sign-off is a decision record: one JSON Lines store, written only through a door
  a person operates and stamped from the transport, with the measure shown beside the
  question. `creates` and `breaks` cite it by id. Prose in a row clears nothing.
- **D9.** Every rule file under `hack/lint` is reached by `analyzers.buzz`, the root
  magusfile or CI, directly or through a rule that is. A file nothing reaches fails
  conventions with its path. Every `hack/**.buzz` path a skill under `.agents/skills` or
  `internal/agent/skills` names exists. Both run in `lint/orphans.buzz`, which
  `analyzers.buzz` lists as the `orphans` rule.
- **D10.** The `types-hold-domain-types` lint and its test are deleted, and the
  `AGENTS.md` sentence that sent Buzz-read types to `types/` states this rule instead.
- **D11.** The graph answers cycles and "would this import close one". The two programs the
  architecture skill prints for an agent to save leave the skill.
- **D12.** `std` is an outside reader. `types/container` and `types/image` stay, each with an
  exit row under D3's rule. The other `types/<x>` stay because the root package or a public
  package names them: check, daemon, diff, release and vcs by the root, impact by
  `project/impact`, feedback by `std`.

### Enforcement points

| point       | parts      | who is refused                       |
| ----------- | ---------- | ------------------------------------ |
| fork        | D5, D8     | the orchestrator that coined a path  |
| guard       | D6         | a write into an undeclared directory |
| lint and CI | D3, D4, D9 | whoever runs `lint` or conventions   |
| query       | D7         | nobody: it answers                   |

### State

| part | decision                                                            | State                                                                                 |
| ---- | ------------------------------------------------------------------- | ------------------------------------------------------------------------------------- |
| D1   | audience, owner and reach on each Dir record                        | in progress (on `graph().dir`, `dirs` and `explain dir:`; a missing path waits on D5) |
| D2   | spells declare reach segments, tests and generated files            | planned (reach reads "not declared" until it lands)                                   |
| D3   | one shipped rule over the measure, judging declared zones only      | planned                                                                               |
| D4   | `types/*` declared as a zone, with its policy                       | planned                                                                               |
| D5   | `creates` on a job row, refused at fork when missing                | planned                                                                               |
| D6   | the guard's new-directory rule reads `creates`                      | planned                                                                               |
| D7   | `describe file` and `explain dir:` answer a missing path            | planned                                                                               |
| D8   | a decision record written from a person's transport                 | planned                                                                               |
| D9   | orphan rule files and missing skill scripts fail conventions        | done                                                                                  |
| D10  | the types lint and its `AGENTS.md` sentence deleted                 | done                                                                                  |
| D11  | the graph answers cycles; the skill's programs leave it             | planned                                                                               |
| D12  | `std` is an outside reader; container and image stay with exit rows | planned (the exit rows wait on D3)                                                    |

### Principles checked

- [Measures in, verdicts out](../design/principles/measures-in-verdicts-out.md): D1 measures,
  and D3 and D4 judge from files the repository owns.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  `types`, `internal` and `std` appear only in a spell and in this workspace's policy.
- [Human in the loop](../design/principles/human-in-the-loop.md): D8 stores the measure that
  was shown beside the question.
- [Agents propose, humans dispose](../design/judgment/agents-propose-humans-dispose.md): D8
  takes authorship from the transport, never from a row's claim.
- [A measure is not the goal](../design/principles/a-measure-is-not-the-goal.md): D3's rule
  page must say it cannot see outside readers or planned consumers.
- [Delete before you add](../design/principles/delete-before-you-add.md): D10 deletes the
  script rather than wiring it, since its keep rule contradicts this one.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md):
  D6 replaces a skill-load deny with a check on the row, and D9 makes a rule file that runs
  nowhere fail.

## Alternatives

- **A Go analyzer for `types/` paths only**, from the first research report. Rejected by the
  person: it encodes one language and one directory name, and it fires after the code is
  written on the wrong name. Reopen if a second language never needs the rule.
- **The rule as a refusal on every unit.** Rejected: it fires on 129 of 379 units, 72 of them
  wired parts. The refusals page dropped dep-direction at a measured 60 percent and never
  built "an export nothing uses" for the same reason. Reopen if a replay outside declared
  zones clears 0.8.
- **A guard deny that queries the graph at first write.** Rejected: it refuses the worker,
  who may not re-decide a name; the hook runs under a deadline; and the graph was cold on
  the row that coined `types/checkout`. Reopen if the guard can read a warm measure under
  its deadline.
- **The analyzer alone, with no fork declaration.** One rule, one baseline, no row schema
  change, but the refusal arrives at the worker's `lint` postcondition after the work is
  built. Kept as the fallback if D5 proves too large for one change.
- **The same last name as an existing unit as the signal.** Rejected as a refusal: 21
  import-joined pairs share a name (`cmd/pine` and `libs/pine`), most of them deliberate.
  Useful beside a question.
- **Refusing sign-off phrases in briefs.** Rejected: it judges talk, which the 2026-12-03
  refusal of message policing removed. Making the act need the record (D8) is enough.
- **`std` as no outside reader**, the research's recommendation, which would have moved
  container and image. Rejected by the person in favor of D12. Reopen if `std`'s exported
  API leaves the root package's compatibility lock.
- **Fixing and wiring the `types-hold-domain-types` lint.** Rejected: its keep rule lets a
  mirrored type stay at the top level, the opposite of this rule, and D3 covers the zone.

## Consequences

- A rule file added to `hack/lint` must be listed or imported before conventions passes. A
  rule written ahead of its listing is held in `PENDING` in `lint/orphans.buzz` with its
  reason. One is held today: `touched-functions-keep-change-risk-under-10.buzz`
  ([ADR 0023](0023-touched-functions-meet-change-risk-and-their-mutants.md)).
- The orphan check reads Buzz import strings and quoted paths, not comments. A rule reached
  only through a dynamic path is reported, and its root must name it.
- Until D3 to D6 land, placement is still prose: this ADR and `AGENTS.md` state the rule,
  and nothing refuses a misplaced unit.

## Open questions

- How often D5 asks. The last 40 merged pull requests, `ef971658f3` to `0137f5ded0`,
  created no directory. The last 200 created 191, 58 of them indexed packages.
- The precision of D3 inside declared zones. In those 200, the measure put 17 new
  packages outside their owner, and none sat under `types/`. Read by hand, 1 of the 17
  should nest; the other 16 are wired parts, `libs/` modules or public packages. So outside
  a declared zone it holds about 6 percent, far under the 0.8 a refusal needs.
- What `magus session dispose` records today, and whether its record is stamped from the
  transport, which decides whether D8 extends it or adds a door.

The dir imports edges leave out imports made from test files, so the audience counts above
hold no test-only edge.
