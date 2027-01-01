---
title: "workspace-version-mismatch: a call into a repository whose policy this session's magus may not run"
description: "A deny rule by default: it refuses a call into a repository whose policy this session's magus may not run, and names what to run instead."
tags: [guard, rules, workspace-version-mismatch, deny]
---

# workspace-version-mismatch

A deny rule by default: it refuses a call into a repository whose policy this session's magus may not run, and names what to run instead.

## What it catches

A call into a repository whose policy this session's magus may not run.

## Why

A policy judged by a magus it was not written for can pass what it refuses. So the versions must match: this magus meets that workspace's `required_version`, and carries the same contract when that checkout is magus's own source. The refusal names both sides, and no Buzz of that repository has run. A session started in that checkout always works, since its own magus judges it.

## Default and override

This rule always takes the decision `deny`. A workspace cannot set it:
naming it in magus\guard.builtins fails to load, because the rule is how a workspace
learns that a rule of its own judged nothing.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [workspace-version-mismatch]: ...
```

`magus describe rule workspace-version-mismatch` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
