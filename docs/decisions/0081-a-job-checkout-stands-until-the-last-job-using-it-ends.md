---
title: "ADR 0081: a job checkout stands until the last job using it ends"
order: 81
description: A checkout a fork made is removed once no live job uses it, whether the jobs using it made or adopted it, and only when removing it loses nothing. Ending any of those jobs revisits the maker's kept checkout. No field or config key was added; a delay, if one is ever wanted, starts from the four shapes weighed here.
tags: [adr, decision, jobs, checkout, worktree]
status: draft
date: 2026-12-15
---

# ADR 0081: a job checkout stands until the last job using it ends

## Context

`magus job fork --checkout <dir>` makes a git worktree for a job, or adopts one that
already stands. The row records which (`Worktree.Made`), why a checkout stayed
(`Worktree.Kept`) and when it went (`Worktree.Removed`), in
`libs/safetyscissors/job/job.go`.

Before this record the rule was: a checkout a fork made is removed when its job ends,
unless this call runs inside it, a live job's checkout is that directory, or it holds
uncommitted work or commits on no branch. An adopted checkout is never removed.
Removal runs in these places, all through `endCheckout` in `internal/jobs/end.go`:

| path                                        | entry                                    | rows revisited                |
| ------------------------------------------- | ---------------------------------------- | ----------------------------- |
| `magus job exit` with a result that ends it | `jobs.EndCheckouts(..., onlyNamed=true)` | the named job only            |
| `magus job exit` without a result (abandon) | `jobs.EndCheckouts(..., onlyNamed=true)` | the named jobs only           |
| `magus job reap`                            | `jobs.EndCheckouts(..., onlyNamed=true)` | the reaped job only           |
| `magus job fork`, after its prune           | `jobs.EndCheckouts(..., onlyNamed=true)` | the rows that prune ended     |
| `magus job prune`                           | `Store.EndCheckouts`                     | every ended row               |
| the disk tick, on each due sample           | `Store.EndCheckouts`                     | every ended row               |
| deleting a row (`job rm`, retention)        | the store's `StageDelete` hook           | the deleted row               |

The sweep on every `Store.List` ends rows provably dead, including those past
`jobs.stale_after`, but never revisits their checkouts. A worker's `job exit` runs inside
its own checkout, so that end keeps it too and points at `job reap`. Until the disk tick
called `Store.EndCheckouts`, nothing came back for such a checkout but a person's
`job prune`, and on 2026-12-25 ended jobs' checkouts filled the disk.

On 2026-12-15 several jobs were forked into one landing checkout: the first made it and
the rest adopted it. Ending the maker kept the checkout while an adopter was live, but
when the last adopter ended through `job exit`, only the adopter's row was revisited. The
maker's checkout stood with a stale reason until some later `job wait` swept it. An
adopter ending first recorded that magus never removes the checkout, which was false once
another job's fork had made it.

The person ruled: fix the rule, and add no new field or config key, since no use case asks
for a delay.

## Decision

| behavior                                                                                                                                                                  | enforcement                                                                                    | State |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- | ----- |
| Every live job whose checkout is a directory holds it, made or adopted. A checkout a fork made is removed only when no live job names it.                                 | `endCheckout` in `internal/jobs/end.go`                                                        | done  |
| Ending a job through a named path also revisits an ended maker whose checkout that job used, so the last holder's end removes it.                                         | `usedByAny`, `TestSharedCheckout/TestTheMakerEndingFirstKeepsItUntilTheAdopterEnds`            | done  |
| A skipped removal names the job still using the checkout: `job adopter (declared) still uses it; it is removed once no live job does`.                                    | `TestEndCheckoutsKeepsACheckoutALiveJobIsHeldIn`                                               | done  |
| An adopter that ends before the maker records that the maker's fork made it and that magus removes it once no live job uses it.                                           | `TestSharedCheckout/TestTheAdopterEndingFirstKeepsItUntilTheMakerEnds`                         | done  |
| A directory has one maker: a fork into a directory that stands adopts it.                                                                                                 | `ForkWorktree`, `TestSharedCheckout/TestAForkIntoAMadeCheckoutAdoptsIt`                        | done  |
| Removal still never loses work: uncommitted paths or commits on no branch keep the checkout, with the reason recorded in `Kept`.                                          | `removeWorktree`, `TestSharedCheckout/TestADirtyCheckoutStaysWithItsReasonAfterTheLastJobEnds` | done  |
| An adopted checkout that no fork made is never removed.                                                                                                                   | `TestEndCheckoutsNeverRemovesACheckoutTheForkDidNotMake`                                       | done  |
| No row field and no workspace config key was added.                                                                                                                       | `job.Worktree`, `internal/config/config.go` unchanged                                          | done  |
| The disk tick ends every ended job's checkout on each due sample, whatever the free space, within a third of its time.                                                    | `Watch.Tick` in `internal/disk/tick.go`, `TestTickEndCheckouts`                                | done  |
| A failure to end checkouts never stops the tick's reclaim under pressure: the line names it and the reclaim runs.                                                        | `TestTickEndCheckouts/TestAFailureStillReclaimsUnderPressure`                                  | done  |
| A pass reads the rows again before each removal, so a job that takes the checkout after the pass began keeps it.                                                         | `TestEndCheckoutsPass/TestARowTakenMidPassKeepsItsCheckout`                                    | done  |
| A pass stops once its context ends and writes no kept reason its deadline caused.                                                                                        | `TestEndCheckoutsPass/TestAnEndedContextWritesNoKeptReason`                                    | done  |
| A pass tries rows with no kept reason before those the last pass kept.                                                                                                   | `untriedFirst`, `TestEndCheckoutsPass/TestRowsTheLastPassKeptComeLast`                         | done  |
| A worktree locked with any reason but `magus checkout` is never removed, so its checkout stays with that reason in `Kept`.                                               | `foreignCheckout` in `vcs/git.go`, `TestRemoveCheckoutKeepsAWorktreeLockedForAnotherReason`    | done  |
| The disk reclaim's worktree chunk keeps its own rule: outside its directories a checkout is foreign, and any lock keeps it.                                              | `classify` in `internal/disk/policy.go`                                                        | done  |

Ownership survives the maker's row: deleting a maker row whose checkout stays is refused
(`StageDelete` in `internal/jobs/store.go`), so the holder relation never outlives its record.

### Principles checked

- [Delete before you add](../design/principles/delete-before-you-add.md): the fix widens
  which rows a named end revisits; it adds no field, flag or key.
- [What we do not build](../design/principles/what-we-do-not-build.md): no delay knob
  ships without a use case.
- [A refusal carries its reason](../design/judgment/a-refusal-carries-its-reason.md): a
  kept checkout names the live job keeping it, or the uncommitted work.

## Alternatives

### A per-job or workspace delay before removal

Lost: no use case asks for one, and the person ruled out a knob without a use case.
Evidence: the 2026-12-15 failure was a wrong holder rule, not a missing wait. Reopen when a
workflow needs a checkout to outlive its last job by a set time. Research on 2026-12-15
weighed four shapes, each assuming the holder rule above and the existing never-lose-work
rule:

- **Per-outcome waits** (Argo `ttlStrategy`): `{"checkout_wait": {"pass": "24h", "fail": "72h"}}`.
  Strong precedent, but every key is a duration with no trigger word.
- **Trigger plus delay** (Argo `podGC` with `deleteDelayDuration`, StatefulSet
  `whenDeleted`): `{"remove_checkout": {"when": "unused", "after": "24h"}}`. Reads as a
  sentence; the shape both projects grew into after a single field failed.
- **Hold** (Nix gc roots, `git worktree lock`, Kubernetes finalizers):
  `{"hold_checkout": {"for": "72h", "if": "fail"}}`. Removal is always when the last holder
  ends, and a job may only hold longer. The normal case is an absent field. Ranked first.
- **One string with a parameter** (Docker `on-failure:3`, tmpfiles Age):
  `{"checkout_removal": "unused+24h"}`. Compact, but a parser inside a string that no other
  magus field uses.

The research found these renames and regrets, worth avoiding:

- Argo renamed `ttlSecondsAfterFinished` to `ttlStrategy.secondsAfterCompletion` to split by outcome.
- systemd's boolean `RuntimeDirectoryPreserve=` grew a third value, `restart`.
- Terraform's `prevent_destroy` could not cover a removed resource and gained a `removed` block.
- Kubernetes deprecated `Recycle` from the PV reclaim enum, and StatefulSet's `Retain`
  default leaked claims until KEP-1847 added a per-trigger policy.
- Tekton made `keep` and `keep-since` exclusive, then replaced the pruner.
- Kubernetes reads a TTL of `0` as now while magus `jobs.retain` reads `0` as forever.

A delay, if added, follows the workspace pattern beside `jobs.retain` and
`jobs.stale_after`: a duration where `0` means never.

### Count holders on the checkout instead of deriving them from rows

Lost: a counter is a second record of what the rows already say, and it drifts when a row
ends without the counter's write. Reopen if reading every row at each end becomes measurably slow.

### End checkouts from the sweep

Lost: the sweep ends a row once, so a checkout kept at that moment (a `job exit` run inside
it, a live adopter, a run lock, work committed later) has no retry. The disk tick runs on a
schedule of its own, from the prompt hook, `job fork` and `magus run`, and revisits every
ended row each time.

### Let the disk reclaim own every checkout a fork made, and lift magus's lock to remove it

Lost: `Store.EndCheckouts` already removes a magus-locked checkout through `RemoveCheckout`,
whose doubled `--force` passes the lock, so the reclaim would only reach what the job store
had just refused. The guard refuses the reclaim's `git worktree remove` on a magus-locked
tree, so the route never ran. It would also have reached a forked job not yet taken, which
the reclaim protects only through `CheckoutRoot`.

## Consequences

- A shared landing checkout stands while any job forked into it is live and goes when the last one ends.
- `job exit` output names the job still using a kept checkout.
- An ended adopter's row still records the checkout as standing after the maker removes it.
- A row the sweep ended loses its checkout at the next due disk sample, not at the next `job prune`.
  The tick's notice counts the checkouts it removed.

## Open questions

- Whether an ended adopter's row should record the removal its maker performed, so `job ls`
  stops reporting a removed checkout as standing.
