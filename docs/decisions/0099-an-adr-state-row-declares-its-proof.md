---
title: "ADR 0099: an ADR state row declares its proof"
order: 99
description: A State table may carry a proof column, immediately before State, whose code spans name the paths, symbols and commands the row's author says prove it. references-resolve holds the proofs of done rows through Graph.Cite and reads nothing from prose. The enforcement columns fold into it, status stops carrying build progress and the page prints a tally of its rows instead, and a shipped record's proof and State cells stay editable. It replaces pull request 1289, which inferred a row's truth from names in its prose.
tags: [adr, decision, docs, lint, graph, names]
status: accepted
date: 2026-12-26
---

# ADR 0099: an ADR state row declares its proof

## Context

A State row says whether one part of a decision was built. The idiomatic-adrs skill asks
for the State to be flipped in the commit that lands the code, and to be proved by an
artifact. Nothing checks either sentence: the `adr-template` lint checks only that the
cell holds one of the five words. ADR 0071 read _planned_ on all 19 of its rows for work
that had partly shipped, until a person set each row against the code by hand.

[Pull request 1289](https://github.com/egladman/magus/pull/1289) tried to check it and was
closed. It inferred a row's truth from bare camel-case names in the row's prose, asked
whether any symbol of that name existed anywhere in the index, and refused "planned but
exists" and "done but missing". Its own functions were replayed on 2026-12-26 over the 87
ADRs on main at `9cd93c0b8`, against a symbol index one commit behind main:

| measure                                   | count                                                                    |
| ----------------------------------------- | ------------------------------------------------------------------------ |
| State rows                                | 1,150                                                                    |
| rows the check judged                     | 125 (11%)                                                                |
| findings                                  | 78 in 47 ADRs, 30 of them status                                         |
| row findings                              | 48                                                                       |
| row findings naming a State that is wrong | none (11 dead names on rows whose State is right, 35 false, 2 unsettled) |
| stale rows caught on ADR 0071             | 5 of 17                                                                  |

A name existing is not a decision built. 22 of the 24 "planned but exists" findings named
a symbol that exists because the row is about changing, moving or deleting it, so the
printed fix would have marked unbuilt work _done_.

Two more forces bear on the same rows:

- `status` carries a build-progress parenthetical, such as `accepted (partly
  implemented)`, which a person keeps in step with the rows by hand.
- `pr-decisions` holds a shipped record's body to what it shipped, State tables included.
  Once a stable release ships a record, flipping one of its States is an edit that target
  refuses.

## Decision

A row declares what proves it, and the lint verifies exactly that declaration. A program
can know that a declared thing exists. Whether that makes the row _done_ stays the
author's claim, and the check refuses the claim only when the evidence the author named
is gone.

### A `proof` column names the evidence (D1)

A State table may carry a column named `proof`, immediately before `State`. Its cell holds
only code spans, and may be empty. Each span is one of four forms:

- a tracked path;
- a Go symbol, `pkg/dir.Symbol[.Member]`;
- a symbol a file defines, `<file>#<Symbol>`;
- a `magus` command.

A test is cited as its symbol. Nothing outside the spans is read, and nothing is read from
any other cell. `adr-proof/state-rows` builds the column, and `adr-proof/graph-cite`
resolves the four forms.

### The docs lint holds the proofs of done rows (D2)

`references-resolve` holds every proof on a _done_ row to `Graph.Cite`, the resolver of
[ADR 0090](0090-one-exact-resolver-for-workspace-names.md):

- an absent proof fails;
- a span of no proof form fails;
- an unknown verdict is reported and counted, never read as a pass or a failure.

A row in any other State is not judged: its proof may name the place planned work goes,
which can already exist. No exit and no baseline applies to a declared proof. The `decisions/**`
exit stays for prose. `adr-proof/tracked-set`, `adr-proof/graph-cite`,
`adr-proof/cite-door` and `adr-proof/proof-check` build it.

### The `enforcement` columns fold into `proof` (D3)

The 24 State tables with an `enforcement` column already name their evidence by hand. Each
becomes a `proof` column in the grammar of D1. `adr-proof/fold` does it.

### `status` records the decision only (D4)

`status` is _draft_, _accepted_, _rejected_ or _superseded (ADR NNNN)_, with no
parenthetical. The site prints a tally of the rows' States under the title, computed at
render and never stored. `adr-proof/status-plain` holds the status, and `adr-proof/tally`
prints the tally.

### A shipped record's state and proof cells stay editable (D5)

In a record that shipped in a stable release, the State cells and the proof cells stay
editable, and so does a `proof` column added later. The rest of the body and the shipped
amendments stay frozen. `adr-proof/state-rows` builds it.

### The written rules say the same (D6)

The idiomatic-adrs skill and `docs/conventions.md` describe the column, the status words
and the editable cells. `adr-proof/docs` does it.

### Parts and state

| part | decision                                                            | proof | State   |
| ---- | ------------------------------------------------------------------- | ----- | ------- |
| D1   | a `proof` column of code spans, immediately before `State`          |       | planned |
| D2   | `references-resolve` holds the proofs of done rows to `Graph.Cite`  |       | planned |
| D3   | the `enforcement` columns fold into `proof`                         |       | planned |
| D4   | `status` records the decision only, and the site prints a row tally |       | planned |
| D5   | a shipped record's State and proof cells stay editable              |       | planned |
| D6   | the idiomatic-adrs skill and the conventions page say the same      |       | planned |

### Principles checked

- [Told, never guessed](../design/judgment/told-never-guessed.md): the author writes which
  things prove a row. No word list and no shape of a name decides what a row means.
- [Measures in, verdicts out](../design/principles/measures-in-verdicts-out.md):
  `Graph.Cite` measures whether a name resolves, and `references-resolve` in `hack/lint`
  decides what fails. The tally is a measure and decides nothing.
- [No silent defaults](../design/judgment/no-silent-defaults.md): an unknown verdict is
  reported with its count and never stands in for a pass.
- [ADR 0090](0090-one-exact-resolver-for-workspace-names.md): a proof resolves through the
  one exact resolver. No second lookup over bare names is added.
- [ADR 0013](0013-the-guard-denies.md): a rule refuses when its remedy clears it. A dead
  proof is cleared by naming what exists now, or by taking the row out of _done_.
- [A measure is not the goal](../design/principles/a-measure-is-not-the-goal.md): the
  check says what it cannot see. It proves that a cited thing exists, not that the part is
  built, and a row with an empty cell passes unchecked, so citing less is always possible.

## Alternatives

### A: keep the inferred check of pull request 1289

Lost because it refuses on a guess. Of 48 row findings none named a wrong State, it judged
125 of 1,150 rows, and it caught 5 of the 17 stale rows of ADR 0071, the case that
prompted it. Its fix lines made records worse, and tuning the word list would not change
what it observes: that a name exists. Reopen with a replay over this tree in which the
inference reaches the 0.8 precision floor that [the refusals record](../design/refusals.md)
holds a conformance check to.

### C: postconditions on rows

A row declares what will be true when it is done, such as a symbol present or absent, the
shape a job postcondition already has, and the lint refuses a State that contradicts it.
It would catch what D2 cannot, a _planned_ row left behind after the code shipped, and
would judge deletions exactly. Not taken now: half the rows are behavior with nothing to
declare (574 of 1,150 carry a path, a name, a command, a code or a pull request), and D2
has not yet run, so nothing shows that authors declare proofs. Reopen only after D2 has
run on the tree.

### E: delete the feature

Close the pull request, build nothing and keep setting rows by hand. Lost because the
failure is real: ADR 0071 read as unbuilt for three weeks after #1097 shipped it, and the
idiomatic-adrs skill sends a reader to those rows before proposing. A declared proof can
be held exactly. Reopen if, with D2 on the tree, the proof cells are mostly left empty or
the check finds no dead proof a person cares about.

## Consequences

- The status sweep, 16 pages, and the fold must merge before the first stable release,
  because `pr-decisions` freezes every record then. Later, a renamed column or a dropped
  parenthetical is an edit to a frozen record.
- The docs lint reads the symbol index. A symbol proof the index does not cover is
  unknown.
- A dead name in a row's prose is still not reported.
- A _planned_ row that outlives its build is still not caught.
- No check of this design reaches a row that cites nothing a program could resolve.

## Open questions

- **What `not built` means.** It is used both for work not yet built and for a refusal the
  record keeps. The tally prints it as written and decides nothing.
- **Postconditions on rows (C).** Whether D2 leaves enough stale _planned_ rows to be
  worth a second declared thing is not measured yet.
