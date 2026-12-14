---
title: The orchestrator plans, workers work, the integrator lands
order: 11
description: Delegated work has three roles; the orchestrator plans and coordinates, workers read, edit and check, and the integrator builds, regenerates and commits.
tags: [design, principle, agents, jobs]
---

# The orchestrator plans, workers work, the integrator lands

The root decides what to delegate. A worker can return a finding without
loading a large source tree into the root's context. The root can still
read a file, test a hypothesis, edit a path it owns or run a build when
that is the shortest way to finish the work.

- **The orchestrator** plans, coordinates and decides what lands. Delegating
  a task leaves its own tools available.
- **A worker** reads, edits and checks within its job's grants.
- **The integrator** owns the landing checkout and can combine finished work,
  regenerate outputs and commit.

## Enforced by

- This repository sets `orchestrator-groundwork` to `advise` in
  `hack/policy/builtins.buzz`. After delegation the guard advises once per
  class of work. Explicit safety rules and path ownership still apply.
- An unleased root can open a new desktop session. A subagent or a caller
  acting under a lease still goes through the spawn checks.
- A spawn's description names its row and role (`<parent>/<role> <job>`), so the
  guard binds each worker or integrator to its lease.
- A person at the keyboard is the [human in the loop](human-in-the-loop.md),
  not an orchestrator, and is never judged by it.

## Good

The root forks a row with a narrow write set and a check, then spawns a worker
named for it:

```sh
magus job fork design-index --model routine \
  --instructions "design.md lists every design page" \
  --write-paths 'docs/design.md' \
  --check "conventions docs"
```

## Bad

```sh
grep -rn "doctrine" .
sed -n 1,400p docs/doctrine.md
```

The root loads hundreds of lines for a question a worker could answer in one
paragraph. Those lines consume context on each later call.

## See also

- [Human in the loop](human-in-the-loop.md)
- [Jobs](../../guides/jobs.md)
- [Orchestration](../../guides/integrations/agents/orchestration.md)
