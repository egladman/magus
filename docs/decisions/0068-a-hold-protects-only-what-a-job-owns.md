---
title: "ADR 0068: a hold protects only what a job owns"
order: 68
description: "A write path holds only what the job authors. Generated outputs and lock files belong to the target that computes them and are recomputed in the integrated tree; baselines belong to the person who records them, split so each analyzer's baseline is its own key. Where two writers share a checkout a hold stays exclusive. Decided and planned first, with no bet on optimism: generated outputs, lock files and baselines never enter a write set, an intent index prints the overlap where the fork refuses today, and the job store gets an id index with the dead-job sweep off the read path. Turning a cross-checkout hold into a record checked against the base ref stays proposed, because its conflict rate is not yet measured well enough to price it."
tags: [adr, decision, jobs, leases, claims, concurrency, merge, queue, scale]
status: accepted (first stages planned; cross-checkout records proposed)
date: 2026-12-01
---

# ADR 0068: a hold protects only what a job owns

Evidence comes from the research note `lock-concurrency-research-2026-12-01.md`, written
at `a2e73b23b` from this machine's stores: `jobs.jsonl` (597 jobs, 434 writers, created
2026-11-18 to 12-01), `admissions.jsonl` (5,024 rows, 2026-11-13 to 12-01) and
`origin/main`. It covers one machine and one repository. The note is a private working
file and is not in the tree. The numbers below are quoted from it.

## Context

A write path binds two ideas. One is a **boundary**: where this job may write, enforced
by the guard and the sandbox. The other is **exclusion**: that nobody else may write
there. Nearly every writing job works in its own checkout from a recorded checkpoint, so
magus already has snapshot isolation. Across checkouts, exclusion prevents no lost write.
It prevents a merge conflict that would otherwise show up later, and it does that by
refusing or delaying the second job for the first job's whole life.

What the stores say:

- **Declared holds mostly protect nothing.** A replay over the job store and git history
  took 163 writer rows that record a checkpoint and a head. It found 207 pairs of jobs
  live at once, in different checkouts and unordered, whose write paths name one literal
  file: 2,322 (pair, file) rows. In 2,205 of them (95 percent), one side never edited the
  file.
- **The collisions that remain are mostly not source.** 70 rows had both sides edit under
  the same hunk header. 20 were in `analyzers.yaml`, a baseline with no declaration to
  name. 14 were in outputs a target regenerates (9 `MAGUS.md`, 3 `api-go.lock`, 2
  generated bindings).
- **The conflict rate is not priced.** With generated outputs, lock files,
  `analyzers.yaml` and integration rows removed, 27 rows remain, from 12 pairs and 18
  jobs: 18 of 163, about 11 percent. That figure is an upper bound and sits above the "a
  few percent" bar the research set beforehand. Three things inflate it: `updated` moves
  when a row is marked merged, so jobs that ran one after the other count as concurrent;
  a hunk header names the nearest declaration above the hunk, not the edited one; and
  identical edits count as collisions. It also undercounts, because rows with no recorded
  head are most of the store.
- **Holds outlive their holders.** 235 rows (39 percent) ended `NoReturn`. Under
  exclusive holds, each keeps its paths refused (MGS3059) until a person prunes the row.
- **Finished work waits.** From the last check to marked merged takes 89 minutes at the
  median and 425 at p90, 213 job-hours in all, against 9 minutes from fork to last check.
  No row records when its branch reached the local base, so the figure cannot separate
  the integration round from review and hosted CI.
- **The store's read cost grows with history.** One read of one job row took 1.15 s wall
  with 597 jobs in a 6.5 MB `jobs.jsonl`. The guard reads it on every call it judges, and
  the dead-job sweep runs on that read. `jobs.jsonl` was damaged three times in a month
  (`jobs.jsonl.damaged-*` for 11-13, 11-14 and 11-17).
- **The machine budget is not the bottleneck now.** 79.1 h of budget wait in all, 67.7 h
  of it on 11-15 and 11-16. From 11-18 on, no day passes 0.3 h.

### Prior art

The research read these designs against the tree. The pattern across them: what is
content-addressed or held by one process holds up at scale; a shared mutable file or a
hold with a lifetime breaks.

| design                                     | what it does                                                                   | what magus takes                                                         |
| ------------------------------------------ | ------------------------------------------------------------------------------ | ------------------------------------------------------------------------ |
| MVCC, snapshot isolation                   | private writes over a snapshot; first committer wins on overlapping write sets | the checkout is the snapshot; the missing piece is the commit-time check |
| optimistic concurrency (Kung and Robinson) | read, compute, validate, write                                                 | wins when conflicts are rare; an abort here repeats an agent run         |
| Piper, Sapling pushrebase                  | a per-file version check at commit                                             | the same check at declaration granularity, against the base ref          |
| merge queues (Bors, Zuul, SubmitQueue)     | test the post-merge candidate, batch, bisect on red                            | ADR 0025's `jobs` provider, partitioned finer than the project           |
| `git update-ref <ref> <new> <old>`         | compare-and-swap of a ref                                                      | the one serialized step                                                  |
| Pijul, Darcs                               | independent patches commute                                                    | disjoint declaration footprints merge as one candidate                   |
| CRDTs, operational transforms              | concurrent edits to one live document converge                                 | rejected; see Alternatives                                               |

## Decision

A hold protects only what a job owns. A job owns the source it authors. A generated
output or a lock file is owned by the target that computes it, and a baseline by the
person who records it, so neither enters a job's write set. A hold is exclusive only
where two writers share bytes. Across checkouts, the direction is a hold that becomes a
record, validated where work meets the base. The boundary half of a write path stays as
it is.

The person decided the direction, the first stages and the rulings in sections 1.1 and
1.2. The stage that changes whether a hold in another checkout excludes anyone stays
proposed until a better measurement prices it.

### 1. Decided: the first stages

| stage                                                               | what is built                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         | State   |
| ------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| generated outputs, lock files and baselines never enter a write set | A path some target writes (a `gen/` output, a file rewritten in place, `MAGUS.md`), a lock file (`go.sum`, `pnpm-lock.yaml`, `api.lock`, `api-go.lock`, `magus.lock`) or an analyzer baseline is not a write path. Its owning target regenerates or recomputes a generated output or a lock file in the integrated tree; a person records a baseline (section 1.2). The fork refuses a write path that names one and names its owner. MGS3044, which today asks for the output in the write paths, is retired with it | planned |
| `analyzers.yaml` baselines split by analyzer                        | Each analyzer's baseline becomes its own key or its own file, so two baselines recorded for different analyzers never meet in one key                                                                                                                                                                                                                                                                                                                                                                                 | planned |
| an intent index prints instead of refusing                          | Across checkouts, a write path is entered into an index from path prefix to job ids, rebuilt from the live rows. It is advisory and may be stale, because nothing correct depends on it. A fork looks up its own paths in O(P · depth + hits), in place of testing every pair, and prints who else holds each file. MGS3032 stops refusing an unproved pair and prints that line. It still refuses the one case it can prove: two rows that reach the same declaration                                                | planned |
| the job store gets an id index                                      | An index from job id to byte offset in `jobs.jsonl`, rebuilt on compaction, so a guard call reads one row instead of parsing the file. The dead-job sweep moves off the read path to the commands that list jobs. `jobs.jsonl` stays the one store and the index is derived from it                                                                                                                                                                                                                                   | planned |

The person accepted both deliberate breaks: MGS3032 becomes a printed line for an
unproved pair, and MGS3044 is retired. Each ships with its own change note. The guard's cross-checkout rows (`lease-write`, `leased-path`,
`claimed-declaration`) and MGS3059 do not change in these stages. MGS3032 already admits
two whole-file holds on a file without a diff driver, and the guard never refused a peer
whose write path names the same file, so printing in place of refusing creates no guard
deadlock.

### 1.1. A lock file a worker's own check needs

The model answers this case; it needs no rule of its own. A hold protects only what a job
owns, and a lock file is owned by the target that computes it from its source, as a
generated file is (section 4: one owner per generated file, regenerating is the conflict
resolution).

A worker that adds a dependency:

- owns the edit to `go.mod`. That is authored source and a write path like any other.
  `go.mod` has no diff driver, so it is one whole-file key, and ADR 0010 keeps it to one
  owner;
- runs the target that owns `go.sum` in its own checkout, so its check builds. The bytes
  that target writes are the target's output, not the job's change. `job wait` notes the
  file in the diff rather than grading it as a write, as it already does for a generated
  output outside the write paths;
- does not carry `go.sum` as a write key. The candidate recomputes it from the merged
  `go.mod`, and the worker's copy is discarded there.

So two jobs that each add a dependency meet only where they really meet, in `go.mod`, and
never in `go.sum`. The same holds for every lock file in stage 1's list.

### 1.2. Baselines stay a person's

ADR 0062 has a person record a baseline (`magus run lint:rw . -- --record <name>`) and
never the runner, and ADR 0021 has a change accept the findings it causes by name. Both
stand. A job neither holds nor recomputes a baseline. A person records one, and nothing
recomputes it in the integrated tree, because that would accept findings nobody named.
The split by analyzer removes the hot key the replay found in `analyzers.yaml` (20 of 70
same-header rows) by giving each analyzer's baseline its own key, so recordings for
different analyzers commute.

### 2. Not decided: a cross-checkout hold becomes a record

| stage                                    | what it would build                                                                                                                                                                                 | State                                                     |
| ---------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------- |
| measure                                  | record on each row when it exited, passed, reached the local base and reached the default branch; count guard denials by rule; run the replay again                                                 | proposed                                                  |
| a hold becomes a record across checkouts | the guard's other-job rows apply only when the other job works in the caller's checkout; MGS3059 stops blocking across checkouts                                                                    | proposed (unmeasured)                                     |
| validate at `job wait`                   | a change record at exit with `{key, pre, post}` digests per write key; three verdicts against the base ref: clean, clean after rebase, or a conflict naming the key and the commits that touched it | proposed                                                  |
| batch through the queue                  | ADR 0025's `jobs` provider: one candidate per conflict group, every member's check on it, bisect on red, compare-and-swap of the local base; ADR 0010's settle moves into it                        | proposed                                                  |
| binary by digest                         | the declared rebuild's product keyed by the digest of its build inputs; a placement becomes a lookup                                                                                                | proposed                                                  |
| speculative `depends_on`                 | a dependent starts on its predecessor's exited head                                                                                                                                                 | proposed (only after the queue shows kick-backs are rare) |

The record stage is the bet. It moves a conflict from the forker's minute to a possible
repeat of a whole job, which pays only if conflicts proved at the merge stay rare. The
first replay gives an upper bound of 11 percent, above the bar. The second replay that
would price it:

- takes each attempt's `ended` time as the end of work, not the row's `updated`;
- places hunks by the diff driver, not by the hunk header;
- compares `pre` and `post` digests, so two identical edits count as clean;
- excludes generated outputs, lock files and baselines, as stage 1 makes true.

Under a few percent of writer jobs, the record stage goes ahead as its own deliberate
break. Well above that, MGS3032 and the guard's cross-checkout rows keep excluding.

### 3. The design the later stages build toward

These are the shapes the later stages would take. None is decided until its stage is.

- **Change record.** Written once when a job exits, one line in a JSON Lines store:
  `job`, `generation`, `base` (the snapshot id), `head`, `writes[] {key, pre, post}`,
  `checks[]`. A key is a path for a file with no diff driver, `path#declaration` for one
  a driver places, and `path#preamble` for imports merged as a set. `pre` and `post` are
  content digests at base and head, or `absent`.
- **Validation against the base ref, never against other jobs.** For each key, read its
  digest at the tip: equal to `pre` or to `post` is clean; anything else, or a missing
  key, is a conflict. It costs O(writes), whatever the number of jobs or the size of the
  repository, and needs no shared job store, so it works across machines.
- **Candidate.** `digest(tip snapshot, ordered change heads)`, built by a tree-level
  three-way merge with no working copy (`git merge-tree --write-tree`), with generated
  outputs regenerated in it. Its verification is keyed by that id, so no machine sharing
  the cache verifies it twice.
- **Conflict groups.** A union-find over pending changes: two join when their keys
  intersect or one writes an input of a target the other's checks run. Groups merge
  independently. Only the ref swap is serialized.
- **Commit.** The queue's `apply`, typed by a person or the root, swaps the base ref from
  the tip to the candidate. On a lost swap, if the paths changed since miss the change's
  keys and its checks' inputs, the candidate is rebuilt on the new tip and the verdict
  kept. Otherwise validation runs again. The merge record is derived from the ref, so a
  crash between swap and record loses nothing.

magus computes and refuses in all of it. `job wait` prints a verdict; the ref update is
a provider operation a person or the root invokes, as `magus queue apply` is today. No
step needs a daemon.

### 4. What stays exclusive

| stays                                                                                            | why                                                                                                       |
| ------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------- |
| the project flock                                                                                | in-tree outputs are mutable files in one tree; it never waits across processes and the kernel releases it |
| small-file flocks on the JSON Lines stores, the replay record, `magus.lock` and managed sections | milliseconds, bounded at 10 s, crash-safe; one writer of one small file                                   |
| a job's own write paths and the sandbox grant                                                    | containment, not concurrency                                                                              |
| same-checkout exclusion, MGS3046, `shared-checkout`                                              | two writers there share bytes, and a half-saved magusfile stops every load                                |
| a proved same-declaration refusal at fork                                                        | provable, costly, and cheapest to say at fork                                                             |
| the machine budget and MGS3053                                                                   | capacity, not exclusion                                                                                   |
| judge pinning, and no leased call writes the judge                                               | trust (ADR 0045)                                                                                          |
| one owner per generated file                                                                     | single writer per key; regenerating is the conflict resolution                                            |
| gate supersede (MGS3014)                                                                         | a verdict on a tree that has changed is waste                                                             |

### 5. Failure modes of the record stage

| failure                                              | what happens                                                                    | cost                                                                      |
| ---------------------------------------------------- | ------------------------------------------------------------------------------- | ------------------------------------------------------------------------- |
| two changes edit one declaration                     | the later one fails validation on a digest mismatch                             | one kick-back: an agent run repeated                                      |
| write skew: each passes alone, together they break   | the candidate's checks fail                                                     | one verification, then a kick-back                                        |
| a break no check in the group covers                 | reaches the base ref; found by the next full gate and a bisect of the merge log | the base is red until reverted; the main risk                             |
| a hot declaration every job edits                    | repeated kick-backs                                                             | split it (ADR 0010), or keep a declared exclusive hold on that key        |
| a misplaced hunk, or a renamed or moved declaration  | the key is missing at the tip; validation fails closed                          | a false conflict, never a silent merge                                    |
| the worker's real base differs from the recorded one | `pre` digests are wrong; `base_verdict` refuses validation                      | a refusal                                                                 |
| a crash between swap and record                      | the row is not marked merged; the next read derives it from the ref             | none                                                                      |
| a flaky or non-hermetic check                        | a false kick-back, or a cached pass that would fail fresh                       | a wasted run; the cache-key rules are the only defense against the second |
| a file with no diff driver                           | a whole-file key                                                                | coarser conflicts on JSON, YAML and TOML                                  |
| a VCS with no tree-level merge                       | the candidate needs a working copy                                              | O(cone) in place of O(writes)                                             |

### Principles checked

- [Friction that carries meaning](../design/principles/friction-that-carries-meaning.md):
  departs. MGS3032 was written as "the fork-time cost". The replay shows the hold unused
  in 95 percent of declared shares, so for an unproved pair it tells every caller the
  same sentence. The intent index keeps the information as a printed line and keeps the
  refusal where it is proved. The person decided it.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): relied on.
  The record stage waits because its one measurement is an inflated upper bound above
  the bar, and the stages that are decided rest on the 95 percent and the collision
  breakdown.
- [Built for the expensive era](../design/principles/built-for-the-expensive-era.md):
  presses on the record stage. A kick-back repeats an agent run, which is why that stage
  needs a rate first.
- [Built for the largest monorepos](../design/principles/built-for-the-largest-monorepos.md):
  relied on. The id index and the intent index remove cost that grows with the number of
  jobs and is paid on every call.
- [Everything is a file](../design/principles/everything-is-a-file.md): relied on.
  `jobs.jsonl` stays one append-only store; the id index is derived from it and rebuilt
  on compaction. The change record would be a JSON Lines store.
- [A refusal carries its reason](../design/judgment/a-refusal-carries-its-reason.md):
  relied on. A write path naming a generated output is refused with the target that owns
  it; the proved same-declaration refusal keeps its claim pair.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  relied on. The MGS3032 and MGS3044 changes ship as recorded breaks with their own way
  to green.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md):
  relied on. Nothing here sits in the edit path or transforms what an agent sends; magus
  prints, refuses and computes verdicts.
- [Agents propose, humans dispose](../design/judgment/agents-propose-humans-dispose.md):
  relied on. The ref swap stays an act a person or the root invokes.

## Alternatives

### Keep every hold exclusive

The current model. It lost for the measured reasons: 95 percent of declared shares go
untouched by one side, a dead holder (39 percent of rows end `NoReturn`) blocks its paths
until a person prunes it, and the blocking time grows with how long agents think, not
with how often edits collide. Evidence: the replay and the job store, above. Reopen the
decided stages if the second replay shows the unused share well below the 95 percent the
first one found.

### Make every cross-checkout hold a record now

The full direction in one step. It lost because the only conflict measurement is an
11 percent upper bound, above the bar the research set before it ran. An abort repeats a
paid agent run. Reopen with the second replay described in section 2.

### Leases that expire by timeout

Expiry would free a dead holder's paths without a person. It lost because a quiet row
does not prove its holder gone, which is MGS3059's stated reason, and magus ends only a
job it can prove nobody holds. Evidence: MGS3059's page. Under the record stage the
question mostly goes away, because a record in another checkout excludes nobody. Reopen
if the record stage is refused and pruning stays a measured cost.

### CRDTs or operational transforms over source

They make concurrent edits converge without coordination. They lost three ways.
Convergence is not correctness: two merged edits to a function can converge to text that
does not compile. They need every edit to pass through one replicated structure, which
puts magus in the edit path as a running service, against
[The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md)
and against running no daemon during development. And the useful lesson, shaping data so
edits commute, is already applied without a runtime: one file per change note, import
lines merged as a set, JSON Lines with the last line per key winning, and ADR 0010's
table splits. Reopen if magus ever owns a live document that several writers edit at
once.

### Per-operation files for the job store

Jujutsu's operation log keeps one file per operation, which would remove
`jobs.jsonl.lock` and confine damage to one record. It lost because it breaks one
append-only file per store
([Everything is a file](../design/principles/everything-is-a-file.md)), and the id index
answers the read cost without it. Evidence: three damaged files in a month, cause not
yet diffed. Reopen if damage recurs after the id index ships, with a diff of each damaged
file against its successor.

### Automatic rebase, or an automatic rebuild on skew

It would act where magus computes. It lost for that reason: magus never acts, and ADR
0064 prints the declared rebuild line and runs nothing. `job wait` may say a rebase is
clean; it never performs one. Reopen only if magus's scope changes to acting, which
[What we do not build is the product](../design/principles/what-we-do-not-build.md)
refuses today.

### Overlay filesystems per job

overlayfs and copy-on-write snapshots give a private layer over a shared base at near-zero
cost. It lost because overlayfs is Linux-only, the measured machine is macOS, and a
mechanism tied to one filesystem has to sniff where it runs. A lazy checkout belongs to
the VCS driver (EdenFS, Scalar), not to magus. Reopen if a VCS driver offers one through
its own interface.

## Consequences

- The fork no longer refuses an unproved overlap in another checkout; it prints it. A root
  that read MGS3032 as a planning prompt now gets a line, and the line has to stay loud.
- A job can no longer list a generated output, a lock file or a baseline. MGS3044 goes,
  and the deny list's "shared build input" rows for lock files stop being something a job
  can ask to hold.
- A leased worker has to be able to run the target that owns a lock file in its own
  checkout, since that target's bytes are not the job's change (section 1.1). Stage 1
  builds that where the guard refuses it.
- `analyzers.yaml` changes shape when its baselines split by analyzer: a deliberate break
  for any reader of the old layout.
- Guard calls stop paying a full parse of `jobs.jsonl` and the dead-job sweep. Listing
  jobs pays the sweep instead.
- Until the record stage is decided, two models coexist: exclusive within a checkout,
  and across checkouts printed at fork but still excluded by the guard. The dividing line
  is physical, the checkout.
- Write skew stays the main risk once the record stage ships: two jobs that pass alone and
  break together. The candidate's checks are the only defense, so a batch must run every
  member's check.
- The widening cost (115 jobs, 26 percent of writers, needed one) belongs to the boundary
  and is untouched by any stage here.

## Open questions

- **Where the 89 minutes go.** Integration round, review and hosted CI cannot be told
  apart until rows record when work reached the local base and the default branch.
- **Where the 1.15 s read goes.** If parsing dominates, the id index fixes it; if the
  sweep does, moving the sweep fixes it. Profile before and after.
- **Declaration keys under renames.** Whether a declaration's key survives a rename or a
  move often enough to be a validation key is unmeasured; a vanished key fails closed as
  a false conflict.
- **Conflict-group size.** Whether groups stay small once affected targets join them, or
  collapse into one, as ADR 0025 found for projects.
- **Directory and glob write paths.** MGS3018's reason weakens if holds stop excluding.
  This record does not reopen it.
