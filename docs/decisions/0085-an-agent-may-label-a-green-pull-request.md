---
title: "ADR 0085: an agent may label a green pull request"
order: 85
description: An agent may give merge intent by adding the queue label to a green pull request. It runs no merge command and enables no auto-merge.
tags: [adr, decision, merge-queue, agents]
status: accepted
date: 2026-12-23
supersedes: the part of ADR 0006 that keeps an agent from queueing its own pull request
---

# ADR 0085: an agent may label a green pull request

## Context

The [merge queue](../concepts/merge-queue.md) takes a pull request on merge intent:
auto-merge, or a `merge-queue: <method>` label.
[ADR 0006](0006-the-person-drives-review.md) said an agent never enables auto-merge or
queues its own pull request, and the queue page called intent the author's to give.

The maintainer ruled otherwise on 2026-12-12, so as not to be what blocks a green pull
request from merging, and confirmed it on 2026-12-23. The first ruling was written down
only in one agent's memory, so the repository still said the opposite.

The cost showed on 2026-12-23. `magus buzz hack/ci/pull-requests.buzz -- apply --pr 1222`
added no label to a pull request that had been green since 04:49Z, and left queueing it
to a person.

## Decision

| What                                                                                                           | State                        |
| -------------------------------------------------------------------------------------------------------------- | ---------------------------- |
| An agent may give merge intent by adding `merge-queue: <method>` to a green pull request                       | done (decided)               |
| Merging stays the person's act: an agent never merges a pull request itself or enables auto-merge              | done (decided)               |
| The guard refuses an agent `gh pr merge --auto` and `gh pr merge --admin`                                      | done (`hack/policy/gh.buzz`) |
| `pull-requests.buzz apply` labels a green pull request that is in no stack; today it labels only a stack's top | planned                      |
| The guard's `--admin` denial stops calling queueing the person's own call                                      | planned                      |

A pull request is green when its required checks passed at its head and it has no
conflict with its base. A draft is not.

A label on a stack's top queues every pull request beneath it, so an agent adds one there
only when all of them are green.

The ruling covers the intent label alone. `merge-queue: first` moves a pull request ahead
of others, and an agent does not add it.

### Principles checked

- [Human in the loop](../design/principles/human-in-the-loop.md) bends: giving merge
  intent on a green pull request is no longer a point a person must decide. The
  maintainer decided this, and the page says so.
- [Agents propose, humans dispose](../design/judgment/agents-propose-humans-dispose.md)
  bends too: an agent's label can lead to a merge that nobody accepted one by one. The
  maintainer decided this, and the page says so.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md)
  is not met for the green condition: nothing refuses a label on a red pull request. The
  queue still merges only a candidate whose gate passed.

## Alternatives

**Leave merge intent to a person.** A person decides on every change before it can reach
`main`. It lost because a green pull request then waits for that person, as #1222 did.
Reopen if a label an agent added lands a change the person would have held.

**Let an agent enable auto-merge.** The queue reads it as intent too. It lost because the
ruling grants the label only, and where the queue's status is not a required check,
GitHub can merge past the queue. Reopen if a provider offers no intent label.

**Let an agent merge a green pull request.** It lost because green checks on one head say
nothing about what merges ahead of it, which the queue validates, and because the ruling
keeps merging with the person. Reopen only on a new ruling.

## Consequences

- A green pull request can reach the queue while its author is away.
- The queue enforces the base's review rule and adds none. Where the base requires no
  approval, no person has to act between an agent's label and the merge.
- An agent working with a person's GitHub token labels as that person. The queue's
  write-access check and the pull request's timeline cannot tell the two apart.
- Changing `apply` to label a lone pull request is follow-up code work, not part of this
  change. Until it lands, an agent labels with `gh pr edit <n> --add-label`.
- `hack/policy/gh.buzz` still words queueing as the person's. This record governs where
  they differ.

## Open questions

- Does `main` here require an approving review? Nobody has read the rule, and it decides
  whether a person still acts between the label and the merge.
