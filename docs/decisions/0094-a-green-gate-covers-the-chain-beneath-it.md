---
title: "ADR 0094: a green gate covers the chain beneath it"
order: 94
description: The merge queue gates a ladder of cumulative candidates in each partition, at 1, 2, 4 and on below n, then n, each on every unit its chain reaches. A green rung covers every change beneath it, which still merges as its own commit once apply rebuilds the same chain. Only a red at rung 1 sends an author back.
tags: [adr, decision, merge-queue, queue]
status: accepted
date: 2026-12-25
---

# ADR 0094: a green gate covers the chain beneath it

## Context

`magus queue validate --only <id>` builds a change's chain, the base plus every change
ahead of it in its partition, and gated only the top, on the top's own units. This
repository's queue workflow runs one such job per change, up to a depth the forecast
picks. Every change paid a full gate of 50 to 120 minutes, and apply merged change k
only once change k-1 merged on its own verdict. One change at the front that waited,
went red or lost its runner held every change behind it.

Sixteen green pull requests sat in one partition for four runs on 2026-12-25. Every one
reached `.`, `docs` and `libs/train`, and nine were unbounded, so no partitioning could
part them. The forecast had too little recent history and chose depth 1. Four attempts
at the front change produced no verdict, and nothing merged.

## Decision

| item                                                                                                                                                                                                                       | State |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----- |
| D1. Fold. `validate --only` gates the top of its chain once, on the union of the chain's units, or on every unit when any change's set is no proof.                                                                        | done  |
| D2. A green top records a merge for each change beneath it, `covered_by` the top, with the candidate its chain built and the regenerated candidate beside it. The top's verdict lists them in `covers`.                    | done  |
| D3. Apply rebuilds a covered change's candidate as it rebuilds any other and merges only a match, so the chain the top was gated on is proven link by link. Each change still merges as its own commit, with its method.   | done  |
| D4. Several rungs decide one change. Apply keeps a merge over a kick and a kick over a wait, else the first it read, and settles only a merge until every rung has reported. A change no rung decided waits alone.         | done  |
| D5. A red rung above 1 waits with `WAIT_BEHIND` and sends nobody back: the red belongs to the chain, not to the top. A red at rung 1 on a validated base is the change's own, as before.                                   | done  |
| D6. Ladder. `hack/ci/merge-queue.buzz` gives a partition of n changes jobs at rungs 1, 2, 4 and on below n, then n. Past the rung limit it keeps the lowest rungs and the top.                                             | done  |
| D7. The forecast bounds rungs, never fewer than two (the front and the top) unless the limit is one. Without enough history the plan uses two and warns.                                                                   | done  |

The cover rule is generic and lives in `internal/queue`. The ladder's shape, the rung
limit and the forecast are this repository's policy and live in `hack/ci` and the
workflow. The next run starts above what merged, so a change that is red with the
changes ahead of it reaches rung 1 within log2(n) runs and is sent back there.

Sixteen changes cost five jobs, and a green top merges all sixteen in one run. A lost
runner on one rung blocks nothing a green rung above it covers. Each merge a cover
earned names the change whose gate covered it in its event, so the gain per run is
read from the event stream rather than estimated.

### Principles checked

- [Human in the loop](../design/principles/human-in-the-loop.md): intent is still the
  label or auto-merge. Nothing merges a change nobody queued or reorders the queue.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a covered verdict
  names its gate, and a thin forecast says what it chose and why.
- [Measures in, verdicts out](../design/principles/measures-in-verdicts-out.md): the
  queue measures and decides covers; the ladder's shape is the workspace's choice.
- [Optimize the loop that verifies](../design/principles/optimize-the-loop-that-verifies.md):
  every merged change is still gated, with the changes beneath it, on the tree that
  lands.

## Alternatives

**One gate per change.** Pins every red on its author, at a full gate per change, and
the front of a partition blocks the rest. The blame rule survives at rung 1.

**The top rung alone.** One job, as a bors batch. A red top merges nothing and needs
more runs to bisect; a lost runner loses the whole run.

**Bisect after a red.** Each half is a run of its own. The ladder spends those jobs up
front in one run.

**Run the pull request workflow on a pushed candidate branch,** as GitHub's own queue,
Mergify and Aviator do. Same wall time as a sharded gate, and it gives up the
confinement validation has. Revisit with a sharded gate.

**A kick outranks a merge.** A flaky red at rung 1 would send back an author a green
fold vouched for, and the outcome would depend on which rung reported first.

## Consequences

- The base's commits between two batch tips were gated together, not one by one. A
  commit inside a batch may be red on its own.
- A change's verdict can come from several streams. Covered verdicts from two rungs
  agree when the build is reproducible; when they do not, apply waits the change above
  with `WAIT_REVALIDATE` rather than merging a mix.
- A kick-back waits until every rung has reported.
- `Plan.Depth` keeps its name. Under a ladder it bounds the rungs of a partition.

## Open questions

- Readiness decided at plan time, verdicts keyed by tree across runs, and validation
  that survives a push to the base each need a record of their own.
- Whether a sharded gate makes the top rung alone enough.
