---
title: "ADR 0074: release branches run CI from the default branch"
order: 74
description: Trunk-based development with release branches has a name for being tedious, and the tedium is CI kept in every branch, not the branching. A release branch keeps two stub workflows that call main's reusable workflows, so every branch runs main's CI and a backport is a cherry-pick of code alone. That holds only while the workflow is thin and the branch's own magus decides what each step means. This record names the mechanism on GitHub Actions, the manifest of commands main may issue to a branch, the probe that refuses a command a branch cannot take, and the work that lands before the first release branch is cut.
tags: [adr, decision, ci, github-actions, release-branches, backport, cherry-pick, reusable-workflow, trunk-based-development, agents]
status: proposed
date: 2026-12-07
---

# ADR 0074: release branches run CI from the default branch

Evidence marks: **read** is source read at `cbb3e2be0` on `main`. **cited** is a public
page read on 2026-12-07 and listed under Sources, by its letter and number. **brief** is
a statement the owner made that no source here checks. Nothing in this record is
**ran**: no workflow was run to test a claim about GitHub Actions, and the first row of
the decision is the run that tests them.

## Context

### The style has a name

The owner develops on one trunk and, when a version ships, cuts a long-lived branch for
it. A fix lands on the trunk first and is cherry-picked to each branch that needs it.
Nothing is developed on a release branch and a release branch never merges back.

That is **trunk-based development with release branches**. The reference site for
trunk-based development calls the technique "branch for release" and states every part
of the above: a fix is reproduced and fixed on the trunk, then cherry-picked out, and a
release branch is never merged back (**cited**, B1, B2). The style has other names for
the same rule:

| who                       | what they call it                    | the rule they state                                                                          |
| ------------------------- | ------------------------------------ | -------------------------------------------------------------------------------------------- |
| trunkbaseddevelopment.com | branch for release                   | fix on trunk, cherry-pick to the release branch, never merge back (B1)                       |
| Microsoft                 | Release Flow, a trunk-based strategy | a hotfix always starts in `main`, then is cherry-picked to the release branch (B5)           |
| the Linux kernel          | the stable rules                     | a patch reaches a stable tree only if the same fix is already in mainline (B7)               |
| Go                        | minor releases                       | a fix lands on the main branch first; a backport is a cherry-pick to the release branch (B8) |
| Kubernetes                | cherry picks                         | the change must be merged to the main branch before it can be cherry-picked (B9)             |
| Martin Fowler             | the Release Branch pattern           | records fix-on-mainline-then-cherry-pick as the variant that never loses a fix (B3)          |
| DORA                      | trunk-based development              | release branches are compatible; fixes may be cherry-picked into a release (B4)              |

It is not Git Flow. In Git Flow a fix is written on the release or hotfix branch and
merged back, and its author wrote in 2020 that the model suits software that supports
several versions in the wild (**cited**, B6). The two share a reason to exist and
differ on where a fix is written, which decides everything in this record.

### Where the tedium comes from

People dismiss the style as backport toil. Three costs are named, and they are not the
same kind of cost.

1. **A cherry-pick may not apply.** The branch's code has moved away from the trunk's
   (**cited**, B3). This cost is real and belongs to supporting an old version at all.
   No CI design removes it.
2. **Every branch carries its own CI.** The trunk-based development site says so in one
   line: the pipeline that guards the trunk is duplicated to guard each release branch
   (**cited**, B1). On GitHub Actions the duplication is not a choice. A `push` or a
   `pull_request` runs the workflow files of the commit that the event names, so a
   release branch runs its own copy of `.github/workflows` (**cited**, G1). A fix to CI
   then has to be cherry-picked into every live branch, the copies drift, and a
   one-line code backport turns into a backport of CI.
3. **The tests have to be backported with their harness.** This is the worst of the
   three. An integration or end-to-end test depends on harness logic: which services
   start, which tools are installed, how shards are cut, what is retried. Where that
   logic sits in each branch's workflow files, a backported test fails on the old
   branch for reasons that have nothing to do with the fix, and the person backporting
   repairs a pipeline they did not come to touch.

Costs 2 and 3 are costs of where CI is kept. This record removes them and leaves cost 1
as it is. The claim to defend to a skeptic is narrow: the branching is cheap, and most
of the reputation was earned by per-branch pipelines.

### What this repository has today

No release branch exists (**read**: `git branch -r`, and no decision or refusal names
one; `docs/decisions` and `docs/design/refusals.md` searched 2026-12-07). Every release
so far is a tag on `main`, and `release.yaml` enforces that.

| fact                                                                                                          | where (**read**)                                          |
| ------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------- |
| The workflows are 3,661 lines in eleven files. `ci.yaml` is 1,507 of them.                                    | `.github/workflows/`                                      |
| `ci.yaml` references a local action thirty times as `uses: ./.github/actions/<name>`.                         | `.github/workflows/ci.yaml`                               |
| Those actions carry Buzz that the run's own magus executes: 18 scripts, 5,202 lines.                          | `.github/actions/advice/`, `.github/actions/ci-outcome/`  |
| CI builds magus from the commit under test and hands that binary to every later job.                          | `ci.yaml`, the `plan` job, `source-path: .`               |
| The build steps are inside the action, not read from the workspace.                                           | `.github/actions/setup-magus/action.yml`, `go build` step |
| A shard is one line with eight flags, a twelve-name `--env` list and a script path under `hack/`.             | `ci.yaml`, the `stage-0` and `stage-1` jobs               |
| The generator drift check is a shell loop with `grep` and `awk` over two magus queries.                       | `ci.yaml`, the `generate` job                             |
| A release must be tagged on `main`: `git merge-base --is-ancestor HEAD origin/main`.                          | `.github/workflows/release.yaml`, the `preflight` job     |
| A source install of magus from a ref must be an ancestor of `main`.                                           | `.github/actions/setup-magus/action.yml`                  |
| `pr.yaml` and `ci.yaml`'s push trigger name `main`. The queue acts only when a pull request's base is `main`. | `pr.yaml`, `ci.yaml`, `queue-intent.yaml`                 |
| `queue-apply.yaml` and `cd.yaml` follow every run of a workflow named `CI` through `workflow_run`.            | `queue-apply.yaml`, `cd.yaml`                             |
| `merge-queue` is the only status `main` requires.                                                             | `queue-apply.yaml`, header comment                        |
| The workspace declares the oldest magus that can load it, and the one line that builds magus with no magus.   | `magus.yaml`, `required_version`, `checkout.fallback`     |

If a release branch were cut from `main` today, it would carry all 3,661 lines and its
own copy of every action, and costs 2 and 3 would begin on the first backport.

One change is in flight. Job `gate-setup-steps` removes `hack/ci/run-with-harnesses.buzz`
and has CI spell out two named steps, one that installs the agent harnesses and one
that installs project dependencies, plus `magus queue gate --setup` (**brief**; its
checkout is another job's and was not read). That follows the owner's rule that a
workflow shows its steps and hides none in a wrapper. It also makes the workflow say
more, and under this record an older branch must understand everything `main`'s
workflow says. The decision resolves that below.

### What GitHub Actions does

Every row is **cited** and none is **ran**.

| #  | claim                                                                                                                                                                                                                                                                                                             | source      |
| -- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------- |
| 1  | A `push` runs with the tip commit pushed to the ref, and runs workflows that are not on the default branch. A `pull_request` runs with the merge commit of `refs/pull/N/merge`. Either way the workflow file is the event's commit's.                                                                             | G1, G5      |
| 2  | A job calls a reusable workflow with `uses: {owner}/{repo}/.github/workflows/{file}@{ref}`. The ref is a SHA, a release tag or a branch name. The called file declares `on: workflow_call`.                                                                                                                       | G2, G4      |
| 3  | A same-repository call written `./.github/workflows/{file}` takes the called file from the caller's commit.                                                                                                                                                                                                       | G2, G4      |
| 4  | In a called workflow the `github` context is the caller's. `actions/checkout` defaults to `github.repository` and to the event's ref. So a checkout with no inputs, inside the called workflow, checks out the caller's code. The last sentence is an inference from the two before it.                           | G3, G13     |
| 5  | `uses: ./path` on a step resolves against the runner's workspace, after a checkout. It is whatever was checked out, not the repository of the running workflow file.                                                                                                                                              | G4, G16     |
| 6  | `uses: $/path` on a step resolves to the repository of the file it is written in, at the running commit, with no checkout. It takes no `@ref`. GitHub Enterprise Server has no `$/`. The pages do not say which commit "running" is when a branch calls a reusable workflow of its own repository at another ref. | G4, G16     |
| 7  | The check a called job reports is named `<calling job> / <called job>`. A required check ignores the workflow's name and the event.                                                                                                                                                                               | G7          |
| 8  | `secrets: inherit` passes every secret of the caller. A called workflow can lower the caller's token permissions and never raise them.                                                                                                                                                                            | G3, G4      |
| 9  | A job with a matrix can call a reusable workflow. Calls nest ten deep. A caller's workflow-level `env` does not reach the called workflow.                                                                                                                                                                        | G2, G3      |
| 10 | Rerunning all jobs takes the reusable workflow from the ref again. Rerunning failed jobs takes it from the SHA the first attempt used.                                                                                                                                                                            | G3          |
| 11 | `job.workflow_ref`, `job.workflow_sha`, `job.workflow_repository` and `job.workflow_file_path` name the file that defines the running job, for a called job the reusable workflow. GitHub Enterprise Server lacks them. `github.workflow_ref` and `github.workflow_sha` name the workflow file of the run.        | G5          |
| 12 | The OIDC token carries `job_workflow_ref` and `job_workflow_sha` for a job that uses a reusable workflow.                                                                                                                                                                                                         | G6          |
| 13 | A workflow run's REST record lists `referenced_workflows`, each with a `path`, a `sha` and a `ref`.                                                                                                                                                                                                               | G15         |
| 14 | `pull_request_target` runs in the context of the default branch of the base repository. GitHub warns against building pull request code under it, and announced that from 2026-12-02 it is blocked by default in public repositories with no event policy.                                                        | G1, G9, G14 |
| 15 | `workflow_run` and `schedule` run the default branch's file at the default branch's last commit. `workflow_run` can filter on the branch of the run it follows.                                                                                                                                                   | G1          |
| 16 | A run restores caches of its own branch and of the default branch. A pull request's run adds its base branch.                                                                                                                                                                                                     | G10         |
| 17 | A ruleset can require a workflow from a chosen repository and ref to pass before merging, with no file in the target repository. The rule is set at the organization or enterprise level and answers pull request and merge group events.                                                                         | G12         |
| 18 | A merge queue is switched on per branch, and its checks need the `merge_group` trigger.                                                                                                                                                                                                                           | G8, G11     |

Two corrections to the owner's brief came out of this. The brief named
`job_workflow_sha` and `github.workflow_sha` as the place a run records its CI logic.
The first is an OIDC claim, and the context to print is `job.workflow_sha` (row 11).
The brief also said `pull_request_target` runs the base branch's file. The page read
today says the default branch's (row 14).

### Footguns this repository has already met

Each was a mismatch between a binary, a tree and the files that drive them. A release
branch makes that mismatch permanent, so each is a reason the contract below is
written down and checked.

| what happened                                                                                   | where (**read**: `git log`)                            |
| ----------------------------------------------------------------------------------------------- | ------------------------------------------------------ |
| An old binary could not load a newer magusfile, and every command that would rebuild it failed. | #921, `5578678f4`, ADR 0064, `magus.yaml`'s floor note |
| Generated files had to exist before magus could be built.                                       | #625, #1124                                            |
| A guard rule locked out the commands that would have repaired it.                               | `53a07136b`, #1124                                     |
| A committed wasm went stale against its source.                                                 | #968, #979                                             |
| Hooks pointed at a binary that was not there.                                                   | #877, `659fba980`, ADR 0057                            |

### Sources

GitHub, each read 2026-12-07:

- G1: [Events that trigger workflows](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows)
- G2: [Reuse workflows](https://docs.github.com/en/actions/how-tos/reuse-automations/reuse-workflows)
- G3: [Reusable workflows reference](https://docs.github.com/en/actions/reference/workflows-and-actions/reusable-workflows)
- G4: [Workflow syntax](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax),
  `jobs.<job_id>.uses`, `jobs.<job_id>.steps[*].uses`, `jobs.<job_id>.secrets.inherit`
- G5: [Contexts reference](https://docs.github.com/en/actions/reference/workflows-and-actions/contexts),
  the `github` and `job` contexts
- G6: [OpenID Connect reference](https://docs.github.com/en/actions/reference/security/oidc)
- G7: [Troubleshooting rules](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/troubleshooting-rules)
- G8: [Troubleshooting required status checks](https://docs.github.com/en/pull-requests/collaborating-with-pull-requests/collaborating-on-repositories-with-code-quality-features/troubleshooting-required-status-checks)
- G9: [Secure use reference](https://docs.github.com/en/actions/reference/security/secure-use)
- G10: [Dependency caching reference](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching)
- G11: [Managing a merge queue](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue)
- G12: [Available rules for rulesets](https://docs.github.com/en/enterprise-cloud@latest/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)
- G13: [actions/checkout](https://github.com/actions/checkout), the README's inputs
- G14: [pull_request_target blocked by default December 2](https://github.blog/changelog/2026-11-02-pull_request_target-blocked-by-default-december-2/)
- G15: [REST API endpoints for workflow runs](https://docs.github.com/en/rest/actions/workflow-runs)
- G16: [Using pre-written building blocks in your workflow](https://docs.github.com/en/actions/how-tos/write-workflows/choose-what-workflows-do/find-and-customize-actions)

The branching style, each read 2026-12-07:

- B1: [Branch for release](https://trunkbaseddevelopment.com/branch-for-release/),
  trunkbaseddevelopment.com
- B2: [Trunk Based Development](https://trunkbaseddevelopment.com/), the introduction
- B3: Martin Fowler,
  [Patterns for Managing Source Code Branches](https://martinfowler.com/articles/branching-patterns.html),
  the Release Branch pattern
- B4: DORA, [Trunk-based development](https://dora.dev/capabilities/trunk-based-development/)
- B5: Microsoft,
  [How Microsoft develops with DevOps](https://learn.microsoft.com/en-us/devops/develop/how-microsoft-develops-devops)
- B6: Vincent Driessen,
  [A successful Git branching model](https://nvie.com/posts/a-successful-git-branching-model/),
  with its 2020 note
- B7: [Everything you ever wanted to know about Linux -stable releases](https://docs.kernel.org/process/stable-kernel-rules.html)
- B8: [Go wiki: MinorReleases](https://go.dev/wiki/MinorReleases)
- B9: Kubernetes,
  [Overview of the cherry pick process](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-release/cherry-picks.md)

What the sources do not say: none of them measures how much of the cost of release
branches is CI. That share is the owner's experience (**brief**) and this record's
argument from the three costs. B1's one line on the duplicated pipeline is the nearest
a source comes.

## Decision

A release branch keeps two workflow files and no action. Each file is a stub that calls
a reusable workflow on `main`. The reusable workflow checks out the branch, builds or
installs the branch's own magus, and issues to it only commands from a manifest that
`main` keeps and every live branch has been checked against. What a command means is
the branch's own magusfile's business.

```text
push or pull request on release/1.x
        |
        v
release/1.x: .github/workflows/ci.yaml        the stub: triggers, permissions, one uses: line
        |  uses: egladman/magus/.github/workflows/ci-run.yaml@main
        v
main: .github/workflows/ci-run.yaml           the job graph, the runner plumbing
        |  checkout (the caller's ref: release/1.x)
        |  build the branch's magus, by the branch's own build
        |  magus ci probe                     refuses a command this branch cannot take
        v
release/1.x: magusfile.buzz, magus.yaml       what `ci`, `install` and each charm mean
```

A backport is then `git cherry-pick -x <commit>` of a commit that touches no file under
`.github`. The test that proves the fix rides in the same commit. The harness it runs
under is the branch's own, in the branch's magusfile, and a fix to that harness is code
that cherry-picks like any other.

This is the whole argument for a thin workflow. Reusing `main`'s workflow on an old
branch is safe exactly as far as the workflow knows nothing about the code. Every line
of logic in the YAML is a line that must be true of every live branch at once. Every
line in the magusfile is true of one branch, which is the only thing a line of build
logic can honestly be.

### The stub

```yaml
name: CI
on:
  pull_request:
  push:
    branches: ['release/**']
permissions:
  contents: read
jobs:
  ci:
    uses: egladman/magus/.github/workflows/ci-run.yaml@main
    secrets: inherit
```

`main` carries the same file with one line different,
`uses: ./.github/workflows/ci-run.yaml`, so a pull request to `main` that edits the
reusable workflow is tested by its own edit (row 3 of the table above). The second stub
is `release.yaml`, on a `v*` tag, calling `release-run.yaml` the same way. A tag pushed
on a release branch runs that branch's `release.yaml` (row 1), so without the stub a
release from a branch would run a stale release pipeline.

The stub holds what GitHub reads before any job starts: triggers, the permission
ceiling (row 8) and the secrets line. It takes no `with:` inputs. The reusable workflow
learns the branch from the `github` context (row 4) and learns everything else from the
branch's magus. An input would be a second place that knows something about the branch.

Every other workflow file and all of `.github/actions` are deleted from a release
branch when it is cut. A stale copy is worse than none: `uses: ./.github/actions/magus`
would resolve to it without a word (row 5), and a person or an agent reading the branch
would take it for the CI that runs. With the directory gone, the same mistake fails
with a missing file.

### The pin is `@main`

The stub names `@main`, not a tag and not a SHA.

- A SHA pin is the safest reference GitHub offers (**cited**, G2). It is also a file
  under `.github` on every live branch that must change for every CI fix, which is the
  toil this record exists to remove.
- A moving tag such as `ci/v1` adds a reviewed promotion step. Someone must remember to
  move it, and a tag that is not moved is the same drift in a smaller package. It also
  gives a second answer to "which CI runs here".
- `@main` has one answer. The reviewers of `main`'s `.github` are the reviewers of the
  release branches, and `main`'s branch rule is the strictest in the repository. The
  risk it carries, that one merge breaks every branch, is taken up by the canary below.

GitHub's advice to pin a SHA is written for a workflow someone else owns (**cited**,
G9). Here the caller and the called file are one repository under one set of rules.

What this costs is said plainly under Consequences: a rerun of all jobs months later
runs `main`'s workflow of that day (row 10).

### The reusable workflow references no file by a workspace path

Inside `ci-run.yaml` and `release-run.yaml`, an action of this repository is written
`uses: $/.github/actions/<name>`, never `./` (rows 5 and 6). `./` reads the checked-out
branch, which has no such directory.

Row 6 leaves one thing unsaid: which commit `$/` resolves to when `release/1.x` calls
`main`'s file. If the spike in row 1 below shows it is the caller's commit, the
reusable workflow instead begins each job with a sparse checkout of `.github` at
`job.workflow_sha` (row 11) into `.ci/`, outside the workspace's tracked paths, and
references `./.ci/.github/actions/<name>`. That form needs nothing newer than
`actions/checkout`'s `ref` and `path` inputs (**cited**, G13), and it also works where
`$/` does not exist.

No Buzz under `main`'s `.github` is executed by a branch's magus. Today eighteen
scripts are. A newer script run by an older binary is the #921 failure with a release
branch as the old side. Logic that judges the branch's code becomes a magus verb, so
each branch runs its own version of it. The pull request advisor does not run on a
release branch until it is such a verb.

### The manifest and the probe

`main` keeps one file, `.github/ci-manifest.yaml`, that lists every magus command line
its reusable workflows issue. A line names the argv and whether the branch must take
it:

```yaml
entrypoints:
  - argv: [run, install]
    required: true
  - argv: [agent, harness, install]
    required: true
  - argv: [affected, 'ci:gha,integration', --plan]
    required: true
  - argv: [run, 'ci:gha,integration', --stdin]
    required: true
  - argv: [run, 'security:gha']
    required: true
  - argv: [doctor]
    required: true
  - argv: [queue, gate, --setup]
    required: false
```

The list above is today's set from the owner's brief, shortened to what survives rows
5 to 7 below. It is an illustration; row 4 fixes the real one.

The first step after the branch's magus is installed is `magus ci probe`, reading the
manifest on standard input. The branch's own binary answers for each line: does this
argv parse against my command registry, and does this workspace declare the target and
charms it names. It runs nothing.

- A required line the branch cannot take fails the job there, with a new code in the
  magusfile family beside MGS1006 (unknown target). The message names the argv, the
  branch, the binary's version and the workflow's `job.workflow_sha`, and says the two
  ways out: backport the code that adds the entrypoint, or mark the line optional on
  `main`. The number is assigned when row 3 lands.
- An optional line the branch cannot take is reported as a step output, and the jobs
  that need it carry an `if:` on that output.
- A binary too old to have `ci probe` cannot exist on a release branch, since row 3
  lands before the first cut. The step still ends with a shell line that prints
  `::error::` naming the branch if the verb is unknown, so the case is a sentence and
  not a red step.

The manifest has no version number. It is versioned by the canary: a change to it
merges only when every live branch's binary accepts it. A number would be a second
statement of the same fact, kept true by hand.

**This is how the tension with the named-steps rule resolves.** The workflow may say as
many steps as make it readable, and the in-flight change that adds two named steps and
`queue gate --setup` is welcome. What a step may not do is issue an argv that is not a
manifest line. So the workflow says more and each new thing it says is checked against
every live branch before it merges. Restraint is not what keeps an old branch working.
The probe is.

Two rules keep the manifest short.

- **A flag that tunes belongs to the branch.** `--concurrency-profile aggressive`,
  `--sandbox=required` and the `--env` allowlist say how a run behaves on this
  codebase. They move into the branch's own configuration, under the `gha` charm it
  already declares, and leave the workflow's argv.
- **A fact about the run travels in the environment.** `CI_PROVIDER`, `MAGUS_SHARD` and
  the cache endpoints are already variables (**read**, `ci.yaml`). An older binary
  ignores a variable it does not know, where it refuses a flag it does not know. A
  variable that changes a verdict is still a manifest line, as an `env:` entry the
  probe checks.

### Which magus runs

The branch's, always. Never `main`'s.

- **A workspace that consumes magus** pins a release. The setup action reads the pin
  from the checked-out branch and installs that release. Its `git-ref` default of
  `v0.3.0` goes away: a default in `main`'s action is `main` deciding a branch's
  version.
- **This repository** builds magus from the commit under test, and keeps doing so. The
  action stops carrying its own `go build` line and runs the branch's
  `checkout.fallback` line from the branch's `magus.yaml`, which is the one line that
  needs no magus (ADR 0064). A release branch's Go version and build flags are then its
  own. Generated files the build needs are committed on the branch, as #625 and #1124
  settled.
- The reachable-from-`main` gate on a source install gains the release branches a
  workspace declares. A commit on `release/1.x` is not an ancestor of `main` at any
  time.

### What moves before the first cut

`ci.yaml` piece by piece (**read**):

| piece                                                            | today                                                 | before the first cut                                              |
| ---------------------------------------------------------------- | ----------------------------------------------------- | ----------------------------------------------------------------- |
| checkout, `mise-action`, artifact upload and download            | pinned actions; `mise` reads the branch's `mise.toml` | stays                                                             |
| the job graph, `needs`, the shard matrix read from plan outputs  | YAML                                                  | stays                                                             |
| Actions cache restore and save, and their keys                   | YAML                                                  | stays; a key gains the branch name (row 16 of the table above)    |
| the gate job's arithmetic over job results                       | shell, no magus                                       | stays                                                             |
| the magus build steps                                            | inside `setup-magus`                                  | moves to the branch's `checkout.fallback`                         |
| the shard plan: three invocations and two Go templates over JSON | YAML                                                  | one manifest line that prints `name=value`; the step redirects it |
| the generator drift check                                        | shell with `grep` and `awk` over two queries          | moves into magus; one manifest line                               |
| a shard: `queue gate`, eight flags and a script under `hack/`    | YAML                                                  | one manifest line; the flags become the branch's configuration    |
| `jq` over `.magus/plan.json`                                     | YAML                                                  | moves into magus                                                  |
| `ci-outcome.buzz`                                                | `main`'s Buzz on the run's magus                      | becomes a verb                                                    |
| the advisor and its index, 17 scripts                            | `main`'s Buzz on the run's magus                      | pull requests to `main` only, until it is a verb                  |
| coverage                                                         | feeds badges `cd.yaml` renders from `main`            | `main` only                                                       |
| history merge                                                    | `main` only                                           | stays `main` only                                                 |

"Stays" means version-tolerant: the piece reads nothing a branch could have changed, or
reads it from the branch's own tree.

### Rows

Ranked by what blocks the first cut. Rows 1 to 10 land before it. Each merges green
alone.

| #  | behavior                                                                                                                                                                                                                                                                  | where                                                                  | State    |
| -- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- | -------- |
| 1  | A spike in a scratch repository runs the stub from a second branch and records: the checkout is the caller's, where `$/` resolves, the check's name, what `job.workflow_sha` prints, and what each kind of rerun runs. This record is amended with the results.           | a scratch repository; this file                                        | proposed |
| 2  | `ci.yaml` splits into a caller and `ci-run.yaml`; `release.yaml` into a caller and `release-run.yaml`. Behavior on `main` is unchanged but for the check's name, `ci / ci gate`.                                                                                          | `.github/workflows/`                                                   | proposed |
| 3  | `magus ci probe` reads a manifest on standard input, checks each argv against the binary's registry and the workspace's targets, runs nothing, and fails with the new code.                                                                                               | `internal/commands/registry.go`, a new package, `docs/reference/codes` | proposed |
| 4  | `.github/ci-manifest.yaml` lists every argv the reusable workflows issue. A lint fails a `run:` or `command:` in them that issues a magus argv the manifest lacks.                                                                                                        | `.github/`, `hack/lint`                                                | proposed |
| 5  | The pieces marked "moves" in the table above move, one pull request each.                                                                                                                                                                                                 | `ci.yaml`, `internal/`                                                 | proposed |
| 6  | Tuning flags leave the workflow and become the workspace's `gha` configuration.                                                                                                                                                                                           | `magusfile.buzz`, `magus.yaml`                                         | proposed |
| 7  | `setup-magus` runs the checked-out workspace's `checkout.fallback` for a source build and reads a consumer's pin from the checkout. The ancestor gate admits declared release branches.                                                                                   | `.github/actions/setup-magus/action.yml`                               | proposed |
| 8  | The reusable workflows reference their actions by `$/`, or by the `.ci/` checkout if row 1 says so. No Buzz under `.github` runs on the branch's magus.                                                                                                                   | `.github/workflows/`, `.github/actions/`                               | proposed |
| 9  | `main` declares its live release branches in one list. A pull request to `main` that changes `.github` or the manifest runs `ci-run.yaml` from its own commit against the head of each, as a matrix, and must pass. Every other pull request runs the probe against each. | `magus.yaml` on `main`, `ci.yaml`                                      | proposed |
| 10 | Every `workflow_run` consumer names the branch it follows. `release.yaml`'s preflight accepts a tag on `main` or on a declared release branch. `cd.yaml` publishes from `main` alone.                                                                                     | `queue-apply.yaml`, `cd.yaml`, `release-run.yaml`                      | proposed |
| 11 | One command cuts a release branch: it creates the branch, deletes `.github/actions` and every workflow but the two stubs, writes the stubs, and adds the branch to `main`'s list in a pull request. It pushes nothing.                                                    | a verb or a script under `hack/release`; the owner chooses             | proposed |
| 12 | Each job of a reusable workflow writes one line to the step summary: the code's branch and SHA, and the CI logic's `job.workflow_ref` and `job.workflow_sha`.                                                                                                             | `ci-run.yaml`, `release-run.yaml`                                      | proposed |
| 13 | The skill `magus-release-branches`, shipped by `magus agent install`.                                                                                                                                                                                                     | `internal/agent`                                                       | proposed |
| 14 | Two guard rules and one `magus doctor` line, below.                                                                                                                                                                                                                       | the guard, `magus doctor`                                              | proposed |
| 15 | The guide to release branches under `docs/guides`, below.                                                                                                                                                                                                                 | `docs/guides/`                                                         | proposed |
| 16 | The first release branch is cut.                                                                                                                                                                                                                                          | the owner                                                              | proposed |

### The canary

One bad merge to `main`'s CI would break every live branch at once. Row 9 is the
answer. A change to the workflows or the manifest is run against each live branch's
head before it merges, from the pull request's own commit (row 3 of the GitHub table),
through a matrix (row 9 of that table). A change elsewhere runs only the probe, which
costs a build of each branch's magus and no test.

A pull request from a fork runs the canary without secrets, so it proves the job graph
and the probe and not the signed cache path. That gap is stated, not closed.

### The merge queue and deploys

- **The queue.** A release branch does not get the merge queue at first. A backport
  merges by pull request with `ci / ci gate` required on the branch (row 7 of the
  GitHub table gives it one name on every branch). The queue's own files already run
  from `main` whatever the branch, since `workflow_run` and a dispatch run the default
  branch's file (row 15), so a queue per release branch later is a parameter, the
  base, and not a second copy. It waits for a release branch busy enough that two
  backports break each other.
- **Releases.** A tag on a release branch publishes that version's binaries, spells and
  image tag through `release-run.yaml`. It never moves `latest` and never publishes
  the documentation site; both are `main`'s.
- **Trust.** A registry or a signer that trusts this repository's releases can trust
  the `job_workflow_ref` claim (row 12), which names `main`'s `release-run.yaml`
  whichever branch was tagged. The release logic that holds the keys is then always
  the reviewed one.

### What an agent is taught

Two trees are involved, and an agent that holds only one in mind edits the wrong file.
The skill `magus-release-branches` teaches five sentences:

1. On a release branch the code and the magusfile are the branch's. The CI logic is
   `main`'s, at the SHA the run's summary line prints.
2. To investigate a failed run on a release branch, read `main`'s `.github` at that
   SHA. The branch's stub tells you nothing. `gh api` on the run lists
   `referenced_workflows` with the SHA when the summary is gone (row 13).
3. A failure is the branch's when the probe passed and a target failed. It is `main`'s
   when the probe refused an argv or a step failed before magus ran.
4. Never fix CI by editing a release branch's stub. Never backport a change under
   `.github`. Land the CI change on `main`.
5. A backport is `git cherry-pick -x` of code. If the fix needs a CI change, the CI
   change lands on `main` first and the canary proves it against the branch.

The guard enforces sentence 4, since a rule an agent is only told gets broken
([enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md)):

- On a branch the workspace declares a release branch, an edit under `.github` is
  refused, naming `main` as the place. The cut command is the one writer.
- A cherry-pick onto a release branch whose diff touches `.github` is refused, naming
  the paths and saying to split the commit on `main`.

`magus doctor`, and the session's first line where a harness prints one, says on a
release branch: `CI for this branch runs from main: .github/workflows/ci-run.yaml`.

### What a developer is told

The guide to release branches, a new page under `docs/guides`, leads with the
cherry-pick, because that is the thing a skeptic expects to hurt:

1. **Backport a fix.** `git cherry-pick -x`, open the pull request against
   `release/1.x`, done. No backport's diff has a workflow file in it.
2. **The picture.** The diagram from this record: the stub, `main`'s workflow, the
   branch's magusfile.
3. **Cut a release branch.** The one command and the pull request it opens on `main`.
4. **Read a failing run.** The summary line, then the third sentence of the skill.
5. **Change CI.** On `main`, once. What the canary does to the pull request.
6. **Why this is not Git Flow, and what still costs.** A cherry-pick that conflicts is
   still a conflict.

### Principles checked

- [One source, every door](../design/principles/one-source-every-door.md): the CI logic
  is `main`'s file. Each branch's stub is a door onto it.
- [Abstract at the right layer](../design/principles/abstract-at-the-right-layer.md):
  the workflow holds what is true of every branch, and the magusfile what is true of
  one.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md):
  the manifest lint, the probe, the canary and the two guard rules each check a rule
  this record would otherwise only ask for.
- [The checker catches it](../design/principles/the-checker-catches-it.md): an argv a
  branch cannot take fails at the probe with a code, before any target runs.
- [Delete before you add](../design/principles/delete-before-you-add.md): a release
  branch loses 3,661 lines of workflow and every action. The manifest has no version
  number.
- [Magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  the self-hosting case is decided here and is the harder one. A consumer's is a
  subset of it.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): not yet
  met. No GitHub claim is ran. Row 1 is first for that reason.
- [Break now, hold still later](../design/principles/break-now-hold-still-later.md):
  the check's name, the action's `git-ref` default and the workflow's flags all change
  before a release branch exists to be broken by them.
- [Human in the loop](../design/principles/human-in-the-loop.md): the cut command
  pushes nothing, and the first cut is the owner's.

## Alternatives

### Each release branch keeps its own workflows

What a branch cut today would do. It lost because it is costs 2 and 3. Reopen never
for this repository. A project whose CI is one short file with no logic may not need
any of this.

### Check out `main`'s `.github` beside the code, inside the branch's own workflow

The branch keeps a real workflow file. Each job checks out the branch, then checks out
`main` into a side path with `actions/checkout`'s `ref` and `path`, and runs `main`'s
actions and scripts from there (**cited**, G13). It works, and it shows the idea holds
with no reusable workflow at all: the logic comes from one ref and the code from
another. It lost on three counts. The job graph, the matrix, the permissions and the
runner labels stay in each branch's file, and those are the parts that drift. Every job
pays a second checkout. Both trees are on disk under one workspace, so a script or an
agent can read the wrong `.github` and nothing stops it. The reusable workflow moves
the whole file, not only its helpers. The side checkout survives as the fallback for
actions in "The reusable workflow references no file by a workspace path".

### `pull_request_target`

It runs the default branch's file for a pull request to any branch (row 14), which
looks like the goal. It lost because it is built for the opposite job: it runs with
secrets and a write token, GitHub tells authors not to build the pull request's code
under it, and GitHub announced that from 2026-12-02 a public repository must opt in to
use it at all. It also covers no push and no tag. Reopen never.

### `workflow_run` after a stub

A stub on the branch does nothing, and a `workflow_run` workflow on `main` follows it
(row 15). It lost because the run belongs to the default branch's commit, so the
verdict has to be posted back to the pull request by API, and because it is a
privileged trigger carrying the same warning as the one above. This repository uses
exactly that shape for the merge queue, where a privileged second stage is the point
(**read**, `queue-apply.yaml`). CI is not that.

### A required workflow in a ruleset

No stub at all: the ruleset runs `main`'s workflow on every pull request to the
branches it targets (row 17). It lost because it is set at the organization or
enterprise level, so a workspace consuming magus on another plan could not follow, and
because it answers pull requests and merge groups and not a push or a tag. Reopen if
it reaches repository rulesets on every plan; it would delete the CI stub.

### Pin the stub to a moving tag, or to one commit

Decided under "The pin is `@main`". Reopen the tag when a merge to `main` breaks a
release branch that the canary passed.

### A numbered contract version

`ci.contract: 1` in each branch's `magus.yaml`, and a range `main` supports. It lost
because the manifest and the probe already answer the question the number would answer,
per argv and by checking. A number is right until someone forgets to raise it.

### Main passes any flag it likes and gates on the branch binary's version

`if: version >= 0.6` around a step. It lost because a version is a proxy for a
capability, and `magus.yaml`'s own note on `required_version` records how that proxy
fails (**read**). The probe asks the capability.

### Each job collapses to one entrypoint that takes nothing from the workflow

`magus ci` and nothing else. It is the thinnest workflow and it hides every step in a
wrapper, which is the thing the in-flight change is removing. It lost to the manifest,
which keeps the steps visible and still checks them. Reopen if the manifest grows past
what a person reads in one screen.

### Fix on the release branch and merge back

Git Flow's order. It lost before this record began:
the owner's practice is fix on the trunk first, and so is every project in the first
table.

### Run `main`'s magus against the branch

One binary for every branch. It lost because a newer magus loading an older magusfile
is the #921 mismatch run backwards, and because a release branch exists to ship that
branch's magus, so that is the binary to test.

## Consequences

- A backport touches no file under `.github`. A fix to CI is made once and reaches
  every branch on its next run.
- A run on a release branch is not reproducible from the branch alone. Rerunning all
  jobs months later runs `main`'s workflow of that day; rerunning failed jobs keeps the
  first attempt's (row 10). The summary line of row 12 is the record of what ran. A
  release that must be rebuilt bit for bit is rebuilt by its magus targets, which are
  the branch's, and not by its workflow.
- A merge to `main` changes what runs with a release branch's secrets, without a pull
  request to that branch. The reviewers and the branch rule are `main`'s, which are the
  strictest the repository has, and the stub's permission ceiling still binds (row 8).
  Today's model, a copy per branch, puts each change before the branch's reviewers and
  pays for it with drift. `secrets: inherit` passes every secret; naming them would put
  a list in each stub that changes when a secret is added.
- The stub is not frozen forever. A new trigger or a wider permission is a stub edit on
  every live branch, written by the cut command's sibling and not by hand. It is
  expected to be rare, and each one is counted.
- `main`'s CI becomes harder to change: a pull request that touches it runs once per
  live branch. That cost scales with the number of live branches and is the price of
  the canary.
- The required check on `main`'s pull requests is renamed `ci / ci gate`. `merge-queue`
  stays the one required status.
- A release branch's run can restore `main`'s Actions caches (row 16). The cache rule
  at the top of `ci.yaml` already treats `main`'s scope as unverified, and it applies
  unchanged.
- An old branch is not frozen as cut. It needs the entrypoints the manifest requires,
  so `main` either keeps issuing what the branch takes or the code that adds an
  entrypoint is backported. The canary names which, each time.
- `job.workflow_sha` and `$/` are not in GitHub Enterprise Server (rows 6 and 11). A
  consumer there uses the `.ci/` checkout and prints the SHA that checkout resolved.
- Cost 1 is untouched. A fix that does not apply to old code still does not apply.

## Open questions

- Everything row 1 tests. Above all, where `$/` resolves when a branch calls `main`'s
  file in its own repository, and whether a same-repository call by
  `{owner}/{repo}/...@main` behaves as a cross-repository one does. The decision has a
  fallback for the first and none for the second.
- Does the merge commit of a pull request to `release/1.x` always carry the branch's
  stub, including when the pull request's head predates the cut?
- The name and home of the cut command, and of the list of live release branches.
  `magus.yaml` on `main` is proposed. A key that only `main`'s copy means anything in
  is odd, and the owner may prefer a file under `.github`.
- Should the probe run in a consumer's workspace that has no manifest? Proposed: no
  manifest, no probe, and the skill says so.
- `secrets: inherit` or a named list. Proposed: inherit. The owner's to confirm.
- Whether the queue should cover a release branch from the first cut. Proposed: no.
  ADR 0025 has finished jobs merge through the queue, and a job that backports would be
  the first that does not.
- How long a release branch lives, and how many are live at once. The canary's cost is
  linear in that number, and this record sets no limit.
- The fork gap in the canary: the signed cache path on a release branch is first
  exercised by a push to that branch.

## Amendments

### 2026-12-08: two things a one-branch reader is told

Ruled by the owner on 2026-12-08.

- The cut writes a four-line header comment at the top of each stub. It names the branch, the file
  on the default ref that holds the jobs, the command that prints it, and what writes the stub.
- `magus describe file`, asked about a path this tree does not carry, says when the default ref
  carries it: the field `present_on`, and the hint "absent here, present on `<ref>`: this checkout
  does not carry it; read it with `git show <ref>:<path>`". The default ref is the one the VCS
  reports for the repository. It reads nothing when the path exists.

No other reader-facing text is added. A line saying CI changed on the default ref was considered
and left out.

Two open questions close by the same ruling: the list of live release refs lives in the default
ref's configuration, and the stub passes `secrets: inherit`.

Wherever this record says `main`, read "the default ref": the scripts write the stub's `@<ref>` from
`vcs.base_ref`, and no script, message or template holds the name as a literal.

`docs/concepts/targets/ci.md` changes with this amendment: "The workflow drifts out from under a
release branch" and "Sharing CI logic across branches" now describe this decision.
