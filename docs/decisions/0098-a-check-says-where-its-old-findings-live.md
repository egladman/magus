---
title: "ADR 0098: a check says where its old findings live"
order: 98
description: Each analyzer declares where its old findings live, in a named baseline row or at the base revision it names. Judgment findings are printed only for what a change brought, touch charging is refused, and a baseline row is debt with a deadline.
tags: [adr, decision, gates, debt, linters, baseline]
status: draft
date: 2026-12-26
---

# ADR 0098: a check says where its old findings live

## Context

The principle [A change answers only for what it did](../design/principles/a-change-answers-only-for-what-it-did.md)
states the rule. This record decides the behavior it needs, which the tree does not yet
hold. Read at commit `9cd93c0b8d` on 2026-12-26:

- Four Go analyzers charge a function because a change edited it: `inlineliteral`,
  `passthrough`, `jsonlstate` and the blank-error analyzer. Each reads its base from
  `base: origin/main` in `.golangci.yml`, not from magus. An edit inside an old function
  inherits that function's old shape.
- Count rows go stale. The 12-11 plan file records 87 stale root baselines. Counts were
  lowered by hand in #953, #1086, #1093 and #1158.
- The lint prints 94 whole-tree advice lines a run. The file-size report counted 62
  lines a run for `file-lines` and 32 for `file-symbols`, and acted on 5 of 43 files.
  `docs/design/refusals.md` deleted two advisories at 0.9% and 2.5% uptake.
- Seven places decide "new" on their own: advice targets, the `magus diff` symbols, the
  conformance ceiling, change risk, the deviations ledger, the advisory scan, and the Go
  touch analyzers. Three reach a base with raw git. They disagree on which base to read
  and on what no base means: five answers across five checks.
- The verdict of a check that reads the base is not declared anywhere. Nothing tells a
  cached verdict that read one base from one that read none.

The numbers come from a read-only research pass on 2026-12-26, whose notes are outside
the repository. Its sample was this tree at that date, and each figure is quoted from a
page, a commit or a run log it names.

## Decision

Each check says where its old findings live, and the rule holds for every check.

| item                                                                                                                                                                                                                                                                                         | State   |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| D1. An analyzer declares its home for old findings, one of three: `baseline` (named items in the project's `analyzers.yaml`, shrinking only), `base` (a magnitude or comparison read against the base revision the check names), or `none` (a mechanical rule, its sweep shipped with it). The runner gives a change only the verdicts an analyzer declared against the base, and says which base it read. | planned |
| D2. Judgment findings are printed only for what a change brought. The backlog is shown by `magus doctor` alone. No lint run and no flag prints it. Pull request advice already works this way (`keepAdded`); the lint runner does not yet.                                             | planned |
| D3. Touch charging is refused. A rule may not charge a change for a finding in code the change edited but did not make worse. The four touch-scoped Go analyzers are brought in line by a sweep or by a charge on the shape the change added.                                           | planned |
| D4. With no base, a check that reads the base fails and says it could not judge. It never treats everything as new, or nothing. The five current answers collapse into this one.                                                                                                       | planned |
| D5. A baseline row is debt with a deadline. `magus doctor` lists the rows left per rule, and a release refuses while any row remains, as it refuses a development-only shim or a draft record.                                                                                       | planned |
| D6. A row that goes stale keeps failing the change that made it stale. The merge queue prunes a row that goes stale only in its merged candidate.                                                                                                                                       | planned |
| D7. Counts move from typed numbers in `analyzers.yaml` to a comparison with the base, as a magnitude under D1.                                                                                                                                                                             | open (pick 2) |

### Principles checked

- [A change answers only for what it did](../design/principles/a-change-answers-only-for-what-it-did.md):
  this record implements it. D3 is the refusal it states.
- [Move fast, but leave nothing worse where it costs](../design/principles/move-fast-leave-nothing-worse.md):
  D1 and D3 rely on "only what a change makes worse pays". Its sentence "only code a change
  touches pays" was the touch rule, and is corrected in the same commit.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): a count typed
  into a file is an assertion that goes stale. D7 moves it to a measure the base holds.
- [Measures in, verdicts out](../design/principles/measures-in-verdicts-out.md): the base is
  a measure magus owns, so D1 and D4 read it through magus and name the revision they read.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  a comparison verdict reads the tree and the base. D4 keeps the way through a line in the diff,
  not a merge past the failure.
- [No silent defaults](../design/judgment/no-silent-defaults.md): D4 is the no-base case, which
  fails saying so rather than picking a default.

## Alternatives

### Keep touch charging for the touch-scoped Go analyzers

Lost. A touched function is charged with its whole shape, so an edit inherits what it did
not write. ADR 0023 rejected mutating untouched functions for the same reason: "it charges
bystanders". Evidence: the four analyzers above. Reopen if a finding a change causes on a
line it did not edit can only be seen by line filtering, and no base comparison catches it.

### Replace named baselines with a base comparison

Lost for named items. A base comparison makes the verdict depend on a moving revision, hides
the debt from the tree, and lets a rule arrive with no cost to its author. One tree would stop
giving one verdict. Evidence: the axis table in the research pass (determinism, explicitness,
who pays for old debt). Reopen with a replay over the last 40 pull requests showing that a base
comparison names the same debt, with no verdict that moves when the base does.

### Filter findings by the change, as `golangci-lint`'s `new-from-rev` does

Lost. The answer moves with the revision picked, and a finding the change causes on a line it
did not edit is filtered out. The golangci behavior is recalled, not fetched, and is marked so
in the research pass. Reopen if the filter is shown to miss no finding a change causes.

### Keep counts typed in `analyzers.yaml`

Lost. A count goes stale when two fixes merge: 87 stale root baselines on 12-11, and four
hand repairs (#953, #1086, #1093, #1158). Reopen with a replay of the last 40 pull requests
showing a base comparison refuses good changes that the typed count did not.

### Print the whole-tree backlog in every lint run

Lost. The lint prints 94 advice lines a run, `file-lines` counted 62 a run with 5 of 43 files
acted on, and `docs/design/refusals.md` deleted two advisories at 0.9% and 2.5% uptake. Reopen
behind a named request for a sweep, which is open as pick 5.

## Consequences

- A rule's author pays its cost in the change that adds it: the sweep, or named baseline rows.
  Later editors are not charged for old findings.
- Baseline rows become debt with a deadline. A release refuses while one remains, once D5 is
  built. Until then the release refusal is not enforced, and the principle says so.
- Advice shows only what a change brought, on the lint runner as on pull requests. The backlog
  is a `magus doctor` query.
- Four Go analyzers change: each is swept or narrowed to the shape a change added. The
  `.golangci.yml` base is replaced by the base magus resolves.
- The runner declares each analyzer's home, so a verdict that reads the base names the revision
  it read, and a cached verdict can be keyed by that revision.
- Typed counts become base comparisons, which removes the rows that go stale. A count that
  moves between checkouts is recorded in the base's measure, not in a file.

## Open questions

- Pick 2: whether counts move to a base comparison (D7). Recommended, after a replay over the
  last 40 pull requests shows what it would have refused. Not decided.
- Pick 3: the four touch-scoped Go analyzers, either swept and enforced everywhere, or charged
  only on the shape the change added. D3 refuses the touch form either way. Not decided.
- Pick 4: a stale named row fails the change that made it stale and the queue prunes it in the
  candidate (D6), or it prints and passes, as comment counts do. D6 is the recommendation. Not
  decided.
- Pick 5: whether the runner keeps a whole-tree advice print behind a named request, or
  `magus doctor` is the only door. D2 is the recommendation. Not decided.
- Whether a cached lint verdict that read one base can replay under another. The research
  pass did not check it.

## Amendments

None yet.
