---
title: "ADR 0093: a checkout magus may remove stands for a grace first"
order: 93
description: A checkout has one record, read by every package that decides its fate and printed by checkout\list, ls and describe. Its kind fixes its policy, keep overrides it, and a removal waits a grace during which keep undoes it, with nothing moved.
tags: [adr, decision, checkouts, jobs, disk]
status: draft
date: 2026-12-25
---

# ADR 0093: a checkout magus may remove stands for a grace first

## Context

On 2026-12-25 about 660 checkouts stood on one machine, and a bulk removal of them could
not be undone. Of the 660, 264 sat under `.claude/worktrees` (157 GiB), 19 under
`Repos/magus-jobs` and 18 under `~/.codex/worktrees`; most had no job row, so a model of
them must cover checkouts no job made.

Two packages each decided which checkouts magus owns and may remove, by different rules:
`internal/jobs` at a job's end, and `internal/disk` in the disk tick and `disk\plan`. The
five gaps that let 660 stand are one fault:

- The sweep ended rows and never revisited their checkouts; only `job prune` did.
- A checkout a fork made at a sibling path read as foreign.
- The tick acted only under pressure, two checkouts a chunk.
- The disk survey kept any locked checkout, and magus locks every checkout it makes
  (`vcs.CheckoutLockReason`), so the chunk could never take one magus made without a row.
- `dirty` counted generated files: 97 checkouts held only outputs a target writes.

Nothing listed the checkouts with why each stood. `magus ls jobs` carried an example
template, "List job checkouts", because people reached for that list.

## Decision

| item                                                                                                                                                                                                             | State   |
| ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| A checkout has one record: path, kind, branch, head, who made it, who is using it, phase, policy, protections, when it was touched and its size. `vcs/checkout` holds it.                                        | done    |
| One constructor builds the record, `vcs/checkout`'s `Rules.Record`. It reads no job row: its caller says who made and who uses each. `disk\plan` changes no decision.                                            | done    |
| Kind is `primary`, `magus`, `managed` or `other`. Policy derives from kind: `remove` for `magus` and `managed`, `keep` for the rest.                                                                             | done    |
| `checkout\list` in the `magus/checkout` module, and `std.CheckoutList` in Go, read the record. `magus ls checkouts` and `magus describe checkout` print it, and `-o json` is the same record.                    | done    |
| The typed module is the only door that acts. The views print; the command tree gains nouns and no verb.                                                                                                          | done    |
| `checkout\keep` cancels a removal and sets policy keep, with its reason.                                                                                                                                         | planned |
| `checkout\remove` and `checkout\reclaim` mark an unused, unprotected checkout `expiring` with a stamped `expires`. A config change never shortens a stamped `expires`.                                           | planned |
| The disk tick removes an expiring checkout at the first due sample after `expires`, through every protection. A protected one stays expiring with its reason.                                                    | planned |
| Below `disk.min_free_mb` the tick removes expiring checkouts early, oldest first, and prints how early and why.                                                                                                  | planned |
| `checkout.grace` sets the grace, 24h by default; 0 removes at once. A job's end marks its checkout rather than removing it ([ADR 0081](0081-a-job-checkout-stands-until-the-last-job-using-it-ends.md) amended). | planned |
| magus's own lock reason is not a protection on a checkout magus made with no row.                                                                                                                                | planned |
| `disk\plan`, `disk\apply` and `disk\render` go; `checkout.roots` replaces the `.claude/worktrees` literal in core.                                                                                               | planned |

### Principles checked

- [One source, every door](../design/principles/one-source-every-door.md): the Buzz declaration of `checkout\list` is generated from the Go one, and the views print the door's own type, so there are three doors and one record.
- [Buzz modules live in their layer](../design/principles/buzz-modules-live-in-their-layer.md): `magus/checkout` is a product mechanism, registered beside the package that owns the state, and its functions return a Result from the start.
- [Human in the loop](../design/principles/human-in-the-loop.md): nothing new acts in this record's first part; the tick already removes, and the grace makes its act one a person can undo.
- [No silent defaults](../design/judgment/no-silent-defaults.md): `checkout\list` fails on a path no checkout holds, and on a backend other than Git, rather than answering empty.
- [Abstract at the right layer](../design/principles/abstract-at-the-right-layer.md): bends for now. The survey still runs `git` through checked host operations and shares the `vcs` package's worktree parser; reading through `types.VCSDriver`, so all four backends answer, is not built.
- [A copy can be the right answer](../design/principles/a-copy-can-be-the-right-answer.md): caches and persistent directories keep their own lifecycles; they share no semantics, knobs or bugs with a checkout.
- [JSON Lines for machine state, YAML for the person](../design/principles/everything-is-a-file.md): the planned marks are one `.jsonl` store; `checkout.grace` is `magus.yaml`.

## Alternatives

**Call it a volume.** "Volume" already has four senses in this tree: image config
`Volumes` (`types/image/image.go`), docker `-v` mount targets, `filepath.VolumeName`, and
the filesystem whose free space `disk.min_free_mb` reads. A fifth breaks the one-vocabulary
rule, and [ADR 0075](0075-a-process-run-in-a-container-writes-one-image-layer.md) already
refuses a second sense in one module. Revisit when a checkout's storage gets a lifecycle of
its own apart from the working copy on it, which cloud workers may bring.

**Move a removed checkout to a trash directory.** Undo would need a move back, which works
on Git alone (`git worktree move`), refuses a locked worktree without `--force` twice, and
fails across filesystems and with submodules. A grace in place touches nothing, works on all
four backends, and keeps a process running in the checkout working. Revisit with a workflow
that needs the path free, or the directory out of sight, at once.

**A handle on the root module: `magus\workspace().checkouts()`, `magus\checkout(dir)`.**
It mirrors `jobs()` and `magus\job(id)` with one import, but the root handles still raise
where the 2026-12-05 ruling says a new method returns a Result, and
[ADR 0047](0047-the-magus-module-has-namespaces.md) points new scoped code at its
own module. A checkout's state changes under the caller (`Reclaimer.recheck` exists because
a row went stale between preview and apply), so a handle would promise an identity it cannot
keep. Revisit when the root module moves to Result and stops growing by rule.

**Stay in `magus/io`.** The module would then need a workspace for half its calls, where a
hook wanting a disk sample opens none today. No reason to revisit is known.

**A job row with a due time, or a daemon timer, for the grace.** Most of the 660 had no
job row, and with no daemon a timer never fires. The grace is a mark the tick reads.
Revisit if every checkout magus may remove comes to have a row.

**A per-job hold** ([ADR 0081](0081-a-job-checkout-stands-until-the-last-job-using-it-ends.md)).
It stays ranked first and unbuilt; the grace does not replace it.

**`git worktree lock` as the keep mark.** magus already locks every checkout it makes, so a
lock cannot tell a person's keep from magus's own, and it is Git's alone.

## Consequences

- A script author lists checkouts with `checkout\list()` and reads one record; a Go caller
  calls `std.CheckoutList`. Both see the same kind, policy and protections the disk survey
  acts on.
- `disk\plan` prints what it printed before: its rows map the record's `primary` kind to
  `main`, a checkout magus neither made nor manages to `foreign`, and the keys `unpublished`
  and `used` to `unique` and `lease`.
- `checkout\list` needs Git and a live job store; another backend fails it with a reason.
- Once the grace lands, a day of ended checkouts stands where none did. At 50 jobs a day and
  about 0.7 GiB each that is 35 GiB; early removal covers pressure.

## Open questions

- Should `dirty` leave out files a target declares it writes, as a job's end restores them?
  97 checkouts stood on that alone.
- Does the record gain `kept` and `expires` with the grace, or a mark type beside it?
