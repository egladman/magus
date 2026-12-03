---
title: "agent-set-aside: an agent applying a job record that carries left_unmerged, or one whose record the guard cannot read"
description: "A deny rule by default: it refuses an agent applying a job record that carries left_unmerged, or one whose record the guard cannot read, and names what to run instead."
tags: [guard, rules, agent-set-aside, deny]
---

# agent-set-aside

A deny rule by default: it refuses an agent applying a job record that carries left_unmerged, or one whose record the guard cannot read, and names what to run instead.

## What it catches

An agent applying a job record that carries left_unmerged, or one whose record the guard cannot read.

## Why

A record carrying left_unmerged forgets work no base holds, and the apply that sets it aside answers the attention request a person would. An agent setting work aside removes the person the request exists to reach, so every agent's such apply is refused, and so is one whose record cannot be read. Hand the record back instead: a person runs `magus job apply --stdin` with it, which settles the row and disposes the request in one step.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"agent-set-aside": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [agent-set-aside]: ...
```

A workspace that sets this rule to `advise` sees `advise [agent-set-aside]: ...` instead.

`magus describe rule agent-set-aside` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
