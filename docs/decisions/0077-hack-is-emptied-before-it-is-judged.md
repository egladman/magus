---
title: "ADR 0077: hack is emptied before it is judged"
order: 77
description: >-
  Whether this repository should have a hack/ directory, which the person suspects is a crutch. This record does not dissolve it and does not keep it. It empties it first: the scripts any workspace would want move into libraries, the finished one-time scripts are deleted, and the docs and bench scripts go to the projects that own them. Whether what remains is dissolved or kept under a written rule is decided on what remains, and stays an open question. The AGENTS.md line that sends repository-only code to hack/ stays for now. Nothing is built.
tags: [adr, decision, hack, scripts, libraries, policy, scope]
status: proposed
date: 2026-12-09
---

# ADR 0077: hack is emptied before it is judged

## Context

[magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md)
gives what developing magus needs two places to go: a general extension point any
workspace may fill, or `hack/` as this repository's policy. `AGENTS.md` carries the same
line. The person's doubt is that `hack/` has become a crutch: a place where work lands
because it is easy to put there.

[ADR 0076](0076-a-library-under-libs-is-a-nested-module-that-imports-nothing-of-magus-outside-libs.md)
found two libraries that only this repository uses, `libs/conventions` and `libs/train`,
and left their home to this record.

Measured on this tree on 2026-12-09 at `1be10ab4c`, test fixtures left out:

- `hack/` holds about 150 files and no magusfile of its own. It is part of the root
  project.
- `magusfiles/` sits beside it and holds 20 modules the root magusfile imports, under
  `build/`, `quality/` and `release/`. This repository already has a second home for its
  own policy.
- `magusfile.buzz` names `hack/` on 31 lines, `AGENTS.md` on 3, and `magus.yaml` once
  (`checkout.bootstrap`). 12 workflow and magusfile-module files name it.
- Product Go names a `hack/` path in 7 non-test files: five in `internal/guard`, one in
  `internal/settle`, and `libs/proofread` in four lines across three files. The
  principle already counts each as debt.

| Part               | Files | What reads it                                                                     | What it would be without `hack/`                                                                 |
| ------------------ | ----- | --------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| `policy/`          | 25    | `magus guard`, through the root magusfile; five files of `internal/guard` name it | generic rules in `libs/magus/guardrule` (ADRs 0062 and 0076); the rest beside the root magusfile |
| `lint/`            | 60    | the root `conventions` target                                                     | generic rules in `libs/magus/analyzer` (ADRs 0062 and 0076); the rest beside the root magusfile  |
| `dev/`             | 48    | a person or an agent; `magus.yaml` reads `bootstrap-checkout.buzz`; `AGENTS.md`   | three kinds, below                                                                               |
| `ci/`              | 9     | the workflows                                                                     | beside the workflows, or beside the root magusfile                                               |
| `retro/`           | 8     | a person or an agent                                                              | a Buzz library, if another workspace would run a retro                                           |
| `remote/`          | 2     | a person or an agent                                                              | a Buzz library: ADRs 0003 and 0004 describe both as features                                     |
| `docs/`            | 3     | a person refreshing screenshots                                                   | the `docs` project, which has a magusfile                                                        |
| `bench/`           | 1     | a person comparing two builds                                                     | `benchmarks/`, which exists                                                                      |
| `lib/`             | 1     | the scripts' `main` functions                                                     | a std module or a Buzz library                                                                   |
| `libs/conventions` | 133   | the custom golangci build                                                         | the generic analyzers stay a library; the ones that name this repository join the lint rules     |
| `libs/train`       | 55    | a person retraining the embedding table                                           | a project outside `libs/`, since only this repository runs it                                    |

`hack/README.md` lists 42 scripts under `dev/`. Sorted by who would want each, from the
README's own rows and not from reading each script:

| Kind                                   | Scripts                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| -------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| a feature any workspace would want, 29 | `rename-symbol`, `split-into-branches`, `merge-job-branches`, `merge-base-into-branches`, `rebase-branches-onto-base`, `resolve-conflicts`, `reclaim-disk-space`, `reclaim-lost-work`, `ls-worktrees`, `ls-uncommitted`, `ls-test-failures`, `diff-dirs`, `show-review-context`, `show-dependency`, `show-import-meet`, `show-job`, `show-interrupted-session`, `show-session-diagram`, `show-memory-kills`, `show-feedback`, `mark-feedback`, `count-feedback`, `count-refusals`, `count-symbols`, `check-guard-blocks`, `summarize-transcript`, `summarize-root-cost`, `example-typed-results`, `land-commits` |
| this repository's own, 11              | `bootstrap-checkout`, `bootstrap-worktree`, `bootstrap-verification`, `bootstrap-harnesses`, `issue-release`, `issue-rebuild-advisory`, `issue-mandate`, `prune-changelog-fragments`, `prune-comment-baseline`, `host-schemas`, and the part of `land-commits` that runs this repository's pull request targets                                                                                                                                                                                                                                                                                                  |
| a finished one-time change, 3          | `rename-gate-to-verification`, `rename-goal-to-postcondition`, `update-magus-module-calls`                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |

The first row is where "crutch" is true. A workspace that is not magus gets none of
those 29, because they are scripts in this repository and not something magus ships.

## Decision

Decided by the person on 2026-12-09. `hack/` is emptied first and judged afterward. A row
marked _planned_ is decided and not built.

| Item                                                                                                                                        | Enforcement                                                      | State     |
| ------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------- | --------- |
| A script any workspace would want moves into a library a workspace can import. Each move is its own change, and each names the library      | review; `hack/README.md` loses the row in the same change        | planned   |
| A library that such a script becomes is generic under `libs/<name>` or magus-specific under `libs/magus/<name>`, by ADR 0076's checks       | ADR 0076's checks                                                | planned   |
| The three finished one-time scripts are deleted: `rename-gate-to-verification`, `rename-goal-to-postcondition`, `update-magus-module-calls` | `hack/lint/hack-scripts-start-with-a-verb.buzz` reads the README | planned   |
| `hack/docs/` moves into the `docs` project                                                                                                  | the `docs` magusfile declares the capture                        | planned   |
| `hack/bench/` moves into `benchmarks/`                                                                                                      | review                                                           | planned   |
| The generic rules of `hack/policy/` and `hack/lint/` move as ADR 0062 already decided, to the paths ADR 0076 amended                        | ADR 0062                                                         | planned   |
| The `AGENTS.md` line that sends repository-only code to `hack/` stays as written until the open question is answered                        | review                                                           | done      |
| Whether what remains is dissolved or kept                                                                                                   | open question 1                                                  | not built |
| Where `libs/conventions` and `libs/train` go                                                                                                | open question 2                                                  | not built |

### Principles checked

- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  relied on. The page offers two places and this record uses the first one for 29
  scripts that went to the second. The page needs repository policy kept out of the
  product. It does not need a directory by this name.
- [Delete before you add](../design/principles/delete-before-you-add.md): relied on.
  Three scripts are deleted, and the judgment waits until the directory is smaller.
- [Capability is not a reason](../design/principles/capability-is-not-a-reason.md):
  strained. Each script that becomes a library is a capability magus starts to ship.
  Each move owes the failure it removes for a workspace that is not magus, and a script
  that cannot name one stays.
- [Abstract at the right layer, or not at all](../design/principles/abstract-at-the-right-layer.md):
  strained. Twenty-nine scripts must not become twenty-nine libraries. Scripts that share
  a subject fold into one library deep enough to hold it.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): relied on.
  Dissolve or keep is decided on a count of what remains, not on the directory's name.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md):
  departed from, for now. Nothing yet refuses a new script in `hack/dev/` that any
  workspace would want. Open question 1 is where that check is chosen.

## Alternatives

### Dissolve `hack/` now

What is there goes beside the root magusfile under `magusfiles/`, or into a project with
its own magusfile, and the `AGENTS.md` line changes. It lost for now because it would
move 29 scripts that should not be repository policy at all, and then move them again.
Evidence: the kinds table under Context. It reopens as open question 1 once the
directory is emptied.

### Keep `hack/` under a written rule now

`hack/` holds only what names this repository, and a lint refuses a script there that
names nothing of it. It lost for now because the lint would fail on 29 scripts the day
it merged, and a baseline of 29 is the crutch written down. Evidence: the same table.
It reopens as open question 1.

### Leave `hack/` as it is

It lost because a workspace that is not magus gets none of the 29, and seven product Go
files name a path only this repository has. Evidence: the counts under Context. It
reopens if the moves show that no other workspace wants what was moved.

### Rename the directory

It lost because a new name moves every path and changes what nothing holds. Evidence:
31 lines of the root magusfile name the path. It reopens only as part of dissolving it.

## Consequences

- `hack/dev/` falls from 42 listed scripts toward 11.
- magus starts to ship, as libraries, what its own repository kept to itself. Each is a
  capability with a maintenance cost.
- `hack/README.md`, the root magusfile and the workflows change with each move.
- The seven product Go files that name a `hack/` path are not fixed by this record.
  Each is fixed when the thing it names moves, or under open question 1.
- `AGENTS.md` and the principle page keep their `hack/` wording until open question 1
  is answered.

## Open questions

### 1. Is what remains dissolved, or kept under a rule?

It is asked again when the planned rows are done. The two answers:

- **Dissolve.** What remains goes beside the root magusfile under `magusfiles/`, or into
  a project with its own magusfile. `AGENTS.md` and the principle page say "the root
  magusfile, `magusfiles/` or a declared project". The lints named `hack-scripts-*` are
  renamed, and product Go stops naming the path.
- **Keep.** `hack/` holds only what names this repository, and a lint refuses a script
  there that names nothing of it.

What would decide it: how many files remain, and whether each is read by the root
magusfile (which favors `magusfiles/`) or run by a person (which favors a directory of
scripts).

### 2. Where do `libs/conventions` and `libs/train` go?

Only this repository uses either. `conventions` holds some generic Go analyzers
(`stutter`, `errmsg`) and many that hold this repository's rules. `train` trains the
embedding table `libs/embed` reads. Each could be a project of its own outside `libs/`,
and the generic analyzers could stay a library.

### 3. Which scripts fold into which library?

The 29 are not sorted by subject yet. Candidates by subject: branches and worktrees,
guard feedback, sessions and jobs, review context.

### 4. Does `land-commits` split?

It cherry-picks and opens a pull request, which any workspace would want, and it runs
this repository's pull request targets, which no other workspace has.

### 5. Do `retro/`, `remote/` and `ci/` hold anything another workspace would want?

They were counted and not read.
