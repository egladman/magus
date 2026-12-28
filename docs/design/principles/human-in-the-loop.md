---
title: Human in the loop
order: 9
description: An agent proposes and does bounded work; a person decides at named points, each explicit, reasoned and recorded.
tags: [design, principle, agents, judgment]
---

# Human in the loop

magus keeps a person in the loop, the industry's term for the arrangement and
the plainest account of what the tool is for. An agent proposes and does
bounded work: it reads, drafts, runs the checks, and edits the paths a job
hands it. A person decides at named points: what lands, what leaves the
machine, what spends real money, and what changes the rules the agent works
under. One step short of landing is delegated: an agent may add the queue label
to a green pull request
([ADR 0085](../../decisions/0085-an-agent-may-label-a-green-pull-request.md)).
Where those points sit is the design. magus makes each one explicit,
gives it a reason, and records it, so a decision is something a person
made and can look up, not something that happened.

A point exists only where the person's judgment changes the outcome. Asking
for everything trains the person to confirm everything, which
[the loop that keeps you able to notice](../judgment/the-loop-keeps-you-able-to-notice.md)
names as the failure, and [friction](friction-that-carries-meaning.md) is the
test for any new point. This prevents two quiet failures that look
opposite: the agent that decides because nobody was asked, and the person who
approves because everybody was. A default that acts without saying so is a
third: a decision nobody made. [No silent defaults](../judgment/no-silent-defaults.md)
closes it.

A person's approval means something only while it stays rare; past that it
becomes the approval fatigue the loop page describes. So a point asks once per
decision, not once per line. A
[deviation ledger](a-deliberate-break-never-merges-red.md) stays one line per
finding, and the one approval is the reviewed diff that carries them. A point
asks only when the answer can change something, and it shows the reason and the
blast radius beside the question. A refusal that clears only when the person runs
the same command, unchanged, asks them nothing, so it is a harness gap to fix in
the rule that refused, not a decision point.

## Enforced by

- The guard's `ask` verdict puts a push at a commit no gate covers, or a run of
  a `needs_approval` target, in front of the person with the cost or the gate state
  attached, and refuses a leased worker outright, because a worker has no one
  to ask.
- An agent's request for attention stays open until a person disposes of it.
- A model tier and a guard rule's grade change only when a person edits the row
  that holds them, and that row is in version control.
- This repository's guard refuses an agent's `gh pr merge --auto` and
  `gh pr merge --admin`. An agent may queue a green pull request by its label
  ([ADR 0085](../../decisions/0085-an-agent-may-label-a-green-pull-request.md));
  merging stays a person's act.
- The [judgment](../judgment/agents-propose-humans-dispose.md) pages list the
  points one by one, starting with
  [Agents propose, humans dispose](../judgment/agents-propose-humans-dispose.md)
  and [Manual on purpose](../judgment/manual-on-purpose.md).

## Good

A blocked agent waits until a person has read what it asks and answers it by
typing its id:

```sh
magus session attention answer <id> <text>
```

## Bad

```yaml
on: pull_request_review
jobs:
  merge:
    steps:
      - run: gh pr merge --auto --squash
```

Every approval now lands the change, so the approval stops being a decision
and becomes a keystroke the agent waits behind.

## See also

- [Agents propose, humans dispose](../judgment/agents-propose-humans-dispose.md)
- [Manual on purpose](../judgment/manual-on-purpose.md)
- [The loop keeps you able to notice](../judgment/the-loop-keeps-you-able-to-notice.md)
