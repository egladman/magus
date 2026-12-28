---
title: "ADR 0077: hack is emptied before it is judged"
order: 77
description: >-
  Whether this repository should have a hack/ directory, which the person suspects is a crutch. This record does not dissolve it and does not keep it. It empties it first: the scripts any workspace would want move into libraries, the finished one-time scripts are deleted, and the docs and bench scripts go to the projects that own them. Whether what remains is dissolved or kept under a written rule is decided on what remains, and stays an open question. The AGENTS.md line that sends repository-only code to hack/ stays for now. Nothing is built. Amended 2026-12-11: the person kept hack/ for what a person or an agent runs locally, sent every file a target reaches to magusfiles/ and every file a workflow runs to .github/actions/, and replaced the plan to empty hack/ into libraries with that layout, which is built in stages. Amended 2026-12-23: a script moves into a skill's script/ directory when that skill is how an agent reaches it (ADR 0087). Amended 2026-12-27: the person dissolved hack/, sent lint rules to lint/ and guard policy to guard/, and put shared modules beside their owner.
tags: [adr, decision, hack, scripts, libraries, policy, scope, layout]
status: accepted (amended 2026-12-11, 2026-12-23, 2026-12-27)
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

## Amendments

### 2026-12-11: hack/ stays for what is run locally, and the workspace layout is decided

This amendment reopens the record and answers open questions 1, 4 and 5. Open
questions 2 and 3 stay open. The text above stays as it was written.

The person asked for a layout of the whole workspace instead of a verdict on `hack/`
alone. A design round read the loader on 2026-12-11; nothing was run:

- magus globs every top-level `magusfiles/*.buzz`, sorts the paths, and loads each in
  turn in one Buzz session per project (`internal/interp/source.go`, `FindAll`).
- A root `magusfile.buzz` beside top-level `magusfiles/*.buzz` is refused, so splitting
  the root magusfile is one change.
- Every exported top-level function of a magusfile becomes a target
  (`internal/interp/runtime.go`). Code two target files share cannot be an exported
  function in either; it must be an imported file in a subdirectory.
- `magus\project` appends targets across files, while `tools` replaces and `spells`
  rebinds (`internal/workspace/registry.go`), so the project-wide keys belong in exactly
  one file.

Decided by the person on 2026-12-11. A row marked _planned_ is decided and not built.

| Item                                                                                                                                                                                                                                                                                                                                                                                                  | Enforcement                                                                                                    | State   |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------- | ------- |
| `hack/` stays. It holds what a person or an agent runs locally                                                                                                                                                                                                                                                                                                                                        | an analyzer rule: every `hack/` directory is listed in `hack/README.md`                                        | planned |
| Nothing a workflow runs lives in `hack/`. Buzz a workflow runs lives under `.github/actions/`                                                                                                                                                                                                                                                                                                         | an analyzer rule over `run:`, `uses:` and `paths:` in workflows and `action.yml` files                         | planned |
| A file goes under `magusfiles/` only when a target reaches it, by importing it or running it                                                                                                                                                                                                                                                                                                          | an analyzer rule over the union of every project's load; a test file passes when its pair is reached           | planned |
| The root `magusfile.buzz` splits into top-level `magusfiles/*.buzz` target files plus a `workspace.buzz` beside them, which declares no target and holds the project-wide keys                                                                                                                                                                                                                        | the loader refuses a root `magusfile.buzz` beside them; analyzer rules over what target files share and shadow | planned |
| Guard rules, and what they share, live in `magusfiles/guard`                                                                                                                                                                                                                                                                                                                                          | review                                                                                                         | planned |
| Analyzer rules live in `magusfiles/analyzer`, each file named as its `analyzers.yaml` key                                                                                                                                                                                                                                                                                                             | review                                                                                                         | planned |
| Imported code that is neither a guard rule nor an analyzer rule lives in one directory, `magusfiles/shared`                                                                                                                                                                                                                                                                                           | an analyzer rule: no file under `magusfiles/` declares `main`                                                  | planned |
| `magusfiles/` imports nothing from `hack/`                                                                                                                                                                                                                                                                                                                                                            | an analyzer rule over import statements                                                                        | planned |
| Directory names are singular, as Go package names are                                                                                                                                                                                                                                                                                                                                                 | an analyzer rule over `hack/` and `magusfiles/` only; names a tool fixes (`testdata`, `gen`) are exempt        | planned |
| Each `hack/` directory is the singular noun its files act on. A file name is a verb phrase that never repeats its directory's noun, singular or plural (`symbol/rename`, not `symbol/rename-symbol`; `branch/split`, not `branch/split-into-branches`). The two clause directories below are the declared exception. The exact directory and file names are settled in the stage that moves the files | an analyzer rule for each of the two rules                                                                     | planned |
| `hack/needs-a-person` holds the scripts that need a person's approval, named `to-<verb>-<object>`; `hack/runs-elsewhere` holds the scripts that run on another system, named `on-<where>`                                                                                                                                                                                                             | the clause rule below                                                                                          | planned |
| A directory may opt in to the clause pattern, where the directory and file name read as one sentence, through a row in `analyzers.yaml`                                                                                                                                                                                                                                                               | an analyzer rule: each file starts with a word the row declares, and no file outside starts with one           | planned |
| The three finished one-time scripts are deleted, as decided above                                                                                                                                                                                                                                                                                                                                     | review                                                                                                         | planned |
| The layout is built in stages. Each stage is one change, and main is green after each                                                                                                                                                                                                                                                                                                                 | review                                                                                                         | planned |

The original Decision rows change as follows:

- `hack/docs/` stays in `hack/` under its current name instead of moving into the `docs` project; this record does not rename it.
- `hack/bench/` stays as `hack/bench/` instead of moving into `benchmarks/`.
- The `AGENTS.md` line that sends repository-only code to `hack/` now names the layout
  above.
- The three deletions stand. This amendment does not change the ADR 0062 row.

The open questions above are answered:

1. Kept, under the layout above. What decides a file's home is what runs or reaches it,
   not whether it names this repository.
2. Not answered here.
3. Not answered here.
4. `land-commits` does not split. It moves whole into `hack/branch`.
5. `retro/` moves into `hack/` under a directory name settled in the stage that moves it, `remote/` becomes `hack/runs-elsewhere`, and
   each file of `ci/` goes under `.github/actions/` when a workflow runs it or under
   `magusfiles/` when a target reaches it.

Principles checked for this amendment:

- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  relied on. The layout is this repository's workspace, and Go learns none of it; the
  loader already reads `magusfiles/` for any workspace.
- [Capability is not a reason](../design/principles/capability-is-not-a-reason.md): the
  strain recorded above is gone. The 29 scripts stay repository scripts, so magus ships
  no new capability for them.
- [A file a person edits is YAML](../design/principles/a-file-a-person-edits-is-yaml.md):
  relied on. A directory opts in to the clause pattern through a row in `analyzers.yaml`.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md):
  the departure recorded above closes as each analyzer rule is built. Until then the
  layout holds by review.
- [Delete before you add](../design/principles/delete-before-you-add.md): relied on. The
  three deletions stand, and imported code gets one directory instead of two.

Alternatives considered:

- Two directories for imported code, `procedure/` for code a target body calls and
  `table/` for data a declaration or rule reads, as the design round drew it. It lost to
  one `magusfiles/shared`: both kinds are imported, declare no
  `main` and fall under the same analyzer rules. It reopens if a rule needs to tell code
  from data.
- A singular-name rule over the whole tree: `libs/`, `docs/`, `spells/`, `changes/`,
  `releases/` and `magusfiles/` itself. It lost to a rule limited to `hack/` and
  `magusfiles/` only; two of the other names are fixed by magus's core, so the rule
  would start with exemptions. It reopens if those names become a workspace's choice.
- Nine other pairs of names for the two clause directories, such as `needs-approval/`
  with `needs-another-system/`, or `with-approval/` with `elsewhere/`. They lost to
  `needs-a-person/` and `runs-elsewhere/`; `runs-elsewhere/` keeps the
  `on-<where>` names the verb-first rule already requires of `hack/remote/`. A pair
  reopens if the clause rule finds a file neither name completes.
- Dissolving `hack/` into `magusfiles/`. It lost because no target reaches a script a
  person runs, so it would break the rule that every file under `magusfiles/` is reached.

Consequences:

- `AGENTS.md`, `CONTRIBUTING.md` and the two design pages that name this repository's
  layout describe the target layout and say it is built in stages.
- Paths that name `hack/` today, in the root magusfile, the workflows, `magus.yaml` and
  product Go, keep working until the stage that moves what they name.
- The analyzer rules start with today's violations as baseline rows, which may only fall.

Still open:

- Whether a target file can name a target that a file sorted after it declares is
  unverified. If it cannot, the loader needs a two-pass load before the split.
- Whether the guard hook pays to compile every target file on each call after the split
  is unverified. If it does, the hook's load skips files that register no guard rule.

### 2026-12-23: a script a skill reaches moves into that skill

[ADR 0087](0087-skills-nest-provider-parts.md) changes one row of the 2026-12-11
amendment. The text above stays as it was written.

The 2026-12-11 row "`hack/` stays. It holds what a person or an agent runs locally" sent
every agent-run script to `hack/`. Measured from 2026-12-09 to 2026-12-23, a skill an
agent reaches only by its description loaded in 1 to 16 percent of the sessions that
needed it, so a script whose only pointer is a path in prose is mostly not found that
way. None of the noun directories above is built yet, so a script that moves now moves
once.

Decided by the person on 2026-12-23:

| Item                                                                                                                                                          | Enforcement                                  | State   |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------- | ------- |
| A script moves into a skill's `script/` directory when that skill is how an agent reaches it, one family at a time, in the shape ADR 0087 gives               | `hack/README.md` and `hack/lint/layout.buzz` | planned |
| The pull request family moves first, into `babysit-pull-requests`; the retro family follows into `magus-self-improvement`                                     | review                                       | planned |
| A script no skill reaches stays in `hack/` under the layout above: one a person runs, one the guard or `magus.yaml` names by path, and families with no skill | the analyzer rules above                     | planned |

The row "Nothing a workflow runs lives in `hack/`" is unchanged: workflow Buzz, such as
the dashboard half of `pull-requests.buzz`, still goes under `.github/actions/`. Open
question 5's answer for `retro/` changes: it moves into `magus-self-improvement`, not
into a `hack/` directory.

The rule a file follows is still what reaches it. A skill is one more thing that
reaches a file.

### 2026-12-27: hack/ is dissolved

This amendment reverses two rows: the 2026-12-11 row "`hack/` stays. It holds what a person or an agent runs locally", and the 2026-12-23 row "a script no skill reaches stays in `hack/`". The text above stays as it was written.

The person ruled on 2026-12-27: "I want to get rid of this hack directory though. It's not helpful." `hack/` is dissolved, not only emptied. No directory named `hack/` remains once the layout is built. Each file goes to the home its reader reaches it by.

Decided by the person on 2026-12-27. A row marked _planned_ is decided and not built.

| Item                                                                                                                                                                                    | Enforcement | State   |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------- | ------- |
| `hack/` is dissolved. Nothing is added under `hack/`, and each file moves in the stage that moves what reaches it                                                                       | review      | planned |
| Guard policy under `hack/policy/` goes to `guard/`, at the repository root                                                                                                              | review      | planned |
| Lint rules under `hack/lint/` go to `lint/`, at the repository root                                                                                                                     | review      | done    |
| A shared module sits beside its owner. There is no shared directory                                                                                                                     | review      | planned |
| A file goes under `magusfiles/` only when an edit to it should re-run every target                                                                                                      | review      | planned |
| A script a person or an agent runs goes into the `script/` directory of the skill that reaches it, `.agents/skills/<skill>/script/`. The pull request scripts' skill is `pull-requests` | review      | planned |
| Workflow Buzz goes under `.github/actions/`                                                                                                                                             | review      | planned |
| `hack/docs/check-recorder-parity.buzz` and `hack/retro/cursor-audit.buzz` are deleted                                                                                                   | review      | planned |

Lint rules and guard policy stay out of `magusfiles/` because every `.buzz` file under the root `magusfiles/` is in every target's cache key, so an edit to a rule would re-run every target. A stray top-level file there beside `magusfile.buzz` also stops the workspace loading.

The rows change as follows:

- `guard/` supersedes `magusfiles/guard`, from the 2026-12-11 row on guard rules.
- `lint/` supersedes `magusfiles/analyzer`, from the 2026-12-11 row on analyzer rules. Each file is still named as its `analyzers.yaml` key.
- A module beside its owner supersedes `magusfiles/shared`, from the 2026-12-11 row on other imported code.
- The 2026-12-11 row "A file goes under `magusfiles/` only when a target reaches it" is narrowed: reach is no longer enough.
- The 2026-12-11 row "`hack/` stays" and the 2026-12-23 row "a script no skill reaches stays in `hack/`" are reversed.
- The 2026-12-11 row "Nothing a workflow runs lives in `hack/`" stands as written, and the destination it names is `.github/actions/`.

Principles checked for this amendment:

- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md): relied on. Repository scripts stay in this repository's workspace, and product Go learns no path.
- [Capability is not a reason](../design/principles/capability-is-not-a-reason.md): relied on. The skills are repo-local and linked, not installed, so magus ships no new capability.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md): departed from, for now. The rule that refuses a file under `hack/` lands with the close-out stage. Until then the layout holds by review. The person decided this on 2026-12-27.

Still open:

- Which owner the prompt library and the screenshot script sit beside, and what happens to a script that no skill reaches.
- ADR 0087 names the PR skill `babysit-pull-requests`. This amendment names `pull-requests`, the person's pick. The two are not yet reconciled, and ADR 0087 stays as written.
