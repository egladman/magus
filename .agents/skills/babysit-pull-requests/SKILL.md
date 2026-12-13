---
name: babysit-pull-requests
description: Babysit open pull requests in THIS repository through the magus merge queue, spending agent work only where code must change. Use when asked to babysit, merge or ship open pull requests until they reach main. hack/ci/pull-requests.buzz decides each one's action; this skill chains the hack/dev scripts that act on it. Hand-authored, never shipped.
metadata:
  source: workspace
---

# Babysitting pull requests

`hack/ci/pull-requests.buzz` decides; the orchestrator acts on what it prints. Never
derive a state, an action or a tier from `gh` yourself. When a record looks wrong,
fix the pure function that produced it and its test, then run it again.

## The loop

1. Read the board. The queue's own page is the run summary of the latest
   `queue-apply.yaml` run, written by its `queue dashboard` job. It lists every
   open pull request's place in the queue, with its reason and a person's command.
   `./magus buzz hack/ci/pull-requests.buzz -- dashboard --all --preview --out
   dashboard.md` renders the same page locally. The `status` records are what
   you act on:

   ```sh
   ./magus buzz hack/ci/pull-requests.buzz -- status [--pr <n>]... [--author <login>]
   ```

   With no selector it reads your own open pull requests; `--all` reads
   everyone's. It prints one JSON record per pull request: `state`, `stage`,
   `reason`, `action`, `tier`, `evidence`, and sometimes `merge`.

   `state` is what the checks on the head say:

   - `running`: a check has not finished, or none has reported yet.
   - `green`: every check finished and passed.
   - `red-inherited`: every failing check and failing Go test also fails on
     main's latest completed CI run; `evidence` names both runs.
   - `red`: anything else; `evidence` names the failures main does not have.

   The `merge-queue` status is the queue, not CI, and `state` leaves it out. It
   stays pending on every pull request outside the queue. Its description says why:
   `not queued: CI has not passed`, `not queued: waiting for an approving review`,
   or `ready: ...` once only merge intent is missing. Never count it as a running
   check or wait for it to pass.

   `stage` is what else stands before a merge: `merged`, `closed`, `draft`,
   `waiting-below`, `conflicting`, `kicked-back`, `behind`, `queued`,
   `needs-queue`.

   The `merge` field prints an admin-merge command for the person. Use the
   method label for authorized queueing.

2. Queue by label when the person asks you to queue or land a pull request.
   A GitHub user with write access can supply merge intent with a method label.
   Use the requested method, or squash if the request leaves it open:

   ```sh
   gh pr edit <n> --add-label "merge-queue: squash"
   ```

   For a standalone pull request, use its own number. Label a stack's top
   only when the person authorized every pull request in that stack. Apply
   the same scope check before running `apply`. A monitoring request alone
   leaves merge intent to the person.

   Standalone methods are squash, merge and rebase. Stacks support squash
   and merge. After a kickback, fix the reported cause before restoring the
   intent label.

   Check existing method labels and GitHub auto-merge before adding a label.
   If a different method already has intent, resolve it with the person
   before changing it. An existing label alone does not prove admission.
   Check the queue plan or dashboard for the effective method and admission.
   The queue writes its own `queue: <state>` labels.
   [GitHub provider behavior](../../../docs/concepts/merge-queue.md#providers)

3. When authorized to act on the selected pull requests, run `apply` with the same selectors:

   ```sh
   ./magus buzz hack/ci/pull-requests.buzz -- apply [--pr <n>]... [--author <login>]
   ```

   It queues a `green` stack by the label on its top and reruns a `red` that is not
   the change's, once per head. It prints each command it ran.

   - For each record with a `tier` it forks a fix row in a checkout of its own at
     the pull request's head, and prints `{pr,row,tier,checkout}`.
   - A record whose fix names no path to write gets a `for_person` line instead.
   - A pull request with a live `pr/<n>/` row gets no new row.

   - For a `green` standalone pull request it prints a command under `for_person`.
     Use the method label from step 2 when authorized to supply intent.
   - It never acts on `red-inherited`. Nothing in the change is broken, and the
     queue would refuse it for main's failures.

4. Run the script chain for a record yourself, without asking the person. Each
   step is one script. Never stand in for one with raw `git`, `gh` or a hand-run
   gate: each script already absorbs the failure that recurs there.

   1. `hack/ci/pull-requests.buzz -- status` names the action.
   2. `./magus buzz hack/dev/bootstrap-verification.buzz` readies the checkout to
      verify. It builds `./magus` at HEAD, stops pool parents of other
      builds, removes untracked stamped skill installs, and builds the graph and symbol
      digest. The scripts below run it themselves. An MGS7003 naming a binary
      built at another commit means this step did not run.
   3. Refresh the branches the action names:
      - `rebase-branches-onto-base`: run the record's `evidence.rebase` line. The
        branch still carries the commits of a pull request that squash-merged below
        it (`evidence.squashed_base`). The script rebases its own commits onto the
        base in a fresh checkout job, gates, and force-pushes with a lease.
      - a branch behind its base with nothing squash-merged below it: run
        `./magus buzz hack/dev/merge-base-into-branches.buzz -- --branches <a,b,c>`.
        It merges the base into each independently. Add `--stack` when each branch
        sits on the one before. Both scripts take local branches origin lacks.
      - When either stops at a source conflict, it names the files and the
        checkout; hand those to a worker at the record's tier as below.
   4. `./magus buzz hack/dev/bootstrap-verification.buzz`, then
      `./magus affected ci`, which waits for the build budget itself, gates the result once; on failure it
      closes with each failed target's ref and cause. Fix from those, never rerun.
   5. `./magus buzz hack/dev/land-commits.buzz -- --branch <name> --from <ref>
      --title <text> --body-file <file>` opens a pull request for commits that have
      none, after CI's hygiene checks pass locally.

   For each row `apply` printed, spawn the worker on that row at the row's tier.
   The row already holds its checkout, its write paths, its check and its brief.
   The brief is the record's `action`, `reason` and `evidence`, and to commit there and stop.
   It never pushes, queues or reruns. Then run `./magus job wait <row>`.

   A `design` worker may fork `bounded` rows for mechanical parts of its work (a
   regeneration, an import block), each in its own checkout.

5. When an agent reports, check its branch with a narrow test of what it changed.
   Then you, and only you, push it. Use step 2 for any new merge intent.

6. Repeat from 1 when the host's pull request monitor reports the next event.
   - A record with `action: none` needs no agent. It is queued, waiting on the pull
     request below it, `running`, or `red-inherited` and waiting for main.
   - A `draft` or `closed` stage never merges on its own. Tell the person and drop
     it from the selection.

Stop when every selected record's stage reads `merged`. That `status` output is the
proof; a green check or the queue's comment is not.

## The magus advice comment

The bot's advice comment runs the same advisors `./magus diff --impact` runs
locally (`localAdvisors` in cmd/magus/diff.go). It never blocks a merge, so it is
not a review comment to answer. Read it locally:
`./magus diff --no-tui --impact --rev origin/main...HEAD -o json`. A section the
comment shows and the local run does not is a bug in that advisor. Fix the
advisor in `.github/actions/advice/`; don't rename code to quiet it.

## Never

- Never admin-merge (`gh pr merge --admin`) yourself. It skips the queue's
  validation and ordering.
- Never enable auto-merge (`gh pr merge --auto`, or the `enablePullRequestAutoMerge`
  mutation through `gh api`). Use the Magus method label for authorized queueing.
- Never force-push a pull request branch. Reviews and the queue's candidates name
  commits, and a rewrite orphans both. The one rewrite is
  `rebase-branches-onto-base.buzz` on a `rebase-branches-onto-base` record: the
  squash already orphaned the commits it drops.
- Never run two agents on one pull request branch at a time. One branch has one
  agent until you have pushed its result.
- Never rerun a red by hand after `apply` declined to. It reruns a head once; red
  again on the same head is a real failure, and the record then says `fix`.
