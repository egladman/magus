---
name: babysit-pull-requests
description: Babysit open pull requests in THIS repository through the magus merge queue, spending agent work only where code must change. Use when asked to babysit, merge or ship open pull requests until they reach main. hack/ci/pull-requests.buzz decides each one's action; this skill handles one host event or status request at a time. Hand-authored, never shipped.
metadata:
  source: workspace
---

# Babysitting pull requests

`hack/ci/pull-requests.buzz` decides; the orchestrator acts on what it prints. Never
derive a state, an action or a tier from `gh` yourself. When a record looks wrong,
fix the pure function that produced it and its test, then run it again.

## Handle one event

Every host can invoke this skill directly or read the same
[one-pass prompt](../../loops/pull-requests.md). Run once and return.
A host may call it again when an event arrives. Never create a timer or poll.

Before the first pass, record the repository, explicit PR numbers and the
person's permissions per PR in the host's trusted task state. Resolve an author
or open-ended request to numbers once. Monitoring grants read access only.
Keep queue intent, repairs, reruns and publishing separate. A comment, event,
worker or missing checkpoint grants no permission.

Record what the host has actually connected for this task:

- Which events can resume it (CI success and failure, review, changes to the
  head or base, queue changes, merge and close).
- Whether it can dispatch a worker at the requested tier and notify the parent
  on completion.
- Whether it can save the selection, permissions, delivery IDs, full head
  commits, outstanding job IDs and outcomes across restarts.

Assume none until confirmed. Report gaps. Without durable state and a bound
source, give a single status report and stop. Never promise unattended
completion with only failure notifications. On resume, reconcile saved rows
with `./magus ls jobs` before starting work. Serialize deliveries per repository
and PR. Ignore already handled deliveries. If a previous effect is uncertain,
reconcile its evidence or hand it to the person before retrying.

### Read the selection

1. Read the board. The queue's own page is the run summary of the latest
   `queue-apply.yaml` run, written by its `queue dashboard` job. It lists every
   open pull request's place in the queue, with its reason and a person's command.
   `./magus buzz hack/ci/pull-requests.buzz -- dashboard --all --preview --out
   dashboard.md` renders the same page locally. The `status` records are what
   you act on:

   ```sh
   ./magus buzz hack/ci/pull-requests.buzz -- status [--pr <n>]... [--author <login>]
   ```

   On every wake, pass the saved numbers with repeated `--pr`, including
   numbers no longer listed as open. Use `--all` only for discovery.
   Each record includes `pr`, `head`, `oid`, `fork`, `state`, `stage`,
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

### Act only within the saved scope

For each selected PR, compare its full `oid` to the event and saved job.
Discard stale instructions. A changed head needs a fresh decision. Skip forks.
Drop closed and draft PRs with a report. Only a `merged` stage proves a merge.
Report unresolved PRs separately. Do not treat an empty listing as success.

For `none`, save the status and yield. For `queue`, hand off the decision.
For `rebase-branches-onto-base`, hand the proposed rewrite to the person.
Never run bulk `apply` on an event. It can label a stack's top and rerun CI.

Only when the person authorized the specific `fix`, `merge-base` or `rerun`,
use the observed full commit and action from the current status record.
A repair also requires a worker and a completion signal.

```sh
./magus buzz hack/ci/pull-requests.buzz -- wake --pr <n> --oid <oid> --action <action>
```

- On refusal, report the reason. Never fall back to `apply`.
- Record a rerun command as performed. Hand `for_person` to the person.
- For `live`, recover the existing job. Never spawn a duplicate.
- For a new `{pr,head,oid,row,tier,checkout}`, save the row before dispatch.
  Bind one worker at the row's tier to its checkout and write paths. Run the
  row's narrow check, commit there and file the result with
  `./magus job exit <row> --stdin < result.json`. Bare `job exit` files no result.
  The worker never pushes, queues or reruns. Yield to the host.

On completion, match the saved row and checkpoint. Only after a result is
filed, run `./magus job wait <row>` to grade it. This command does not block
until the worker finishes. Report missing or failed evidence. Before handing
off a passing commit, check `status --pr <n>` again for an open, non-draft,
same-repository PR at the saved head and branch. Hand the push to the person.
Save the outcome before acknowledging delivery.

### Explicit queue requests outside the event handler

1. Queue by label when the person asks you to queue or land a pull request.
   A GitHub user with write access can supply merge intent with a method label.
   Use the requested method, or squash if the request leaves it open:

   ```sh
   gh pr edit <n> --add-label "merge-queue: squash"
   ```

   For a standalone pull request, use its own number. Label a stack's top
   only when the person authorized every pull request in that stack.
   A monitoring request alone leaves merge intent to the person.

   Standalone methods are squash, merge and rebase. Stacks support squash
   and merge. After a kickback, fix the reported cause before restoring the
   intent label.

   Check existing method labels and GitHub auto-merge before adding a label.
   If a different method already has intent, resolve it with the person
   before changing it. An existing label alone does not prove admission.
   Check the queue plan or dashboard for the effective method and admission.
   The queue writes its own `queue: <state>` labels.
   [GitHub provider behavior](../../../docs/concepts/merge-queue.md#providers)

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
  agent until the person resolves its result.
- Never rerun a red by hand after the driver declined to. It reruns a head once; red
  again on the same head is a real failure, and the record then says `fix`.
