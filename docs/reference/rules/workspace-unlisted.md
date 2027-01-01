---
title: "workspace-unlisted: a commit, push, pull request or file write into another repository the person has not listed"
description: "A deny rule by default: it refuses a commit, push, pull request or file write into another repository the person has not listed, and names what to run instead."
tags: [guard, rules, workspace-unlisted, deny]
---

# workspace-unlisted

A deny rule by default: it refuses a commit, push, pull request or file write into another repository the person has not listed, and names what to run instead.

## What it catches

A commit, push, pull request or file write into another repository the person has not listed.

## Why

The repository a call changes judges it, and judging runs that repository's Buzz. The person consents by listing it under `user.knowledge_workspaces`; one entry covers every worktree of its repository. The refusal prints the entry to add. A session started in that repository needs none. A repository with no magusfile has no rules to run, so a call into it passes this rule.

## Default and override

This rule always takes the decision `deny`. A workspace cannot set it:
naming it in magus\guard.builtins fails to load, because the rule is how a workspace
learns that a rule of its own judged nothing.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [workspace-unlisted]: ...
```

`magus describe rule workspace-unlisted` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
