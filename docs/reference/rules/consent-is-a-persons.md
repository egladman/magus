---
title: "consent-is-a-persons: an agent changing the person's own magus settings, which list the workspaces that may run rules"
description: "A deny rule by default: it refuses an agent changing the person's own magus settings, which list the workspaces that may run rules, and names what to run instead."
tags: [guard, rules, consent-is-a-persons, deny]
---

# consent-is-a-persons

A deny rule by default: it refuses an agent changing the person's own magus settings, which list the workspaces that may run rules, and names what to run instead.

## What it catches

An agent changing the person's own magus settings, which list the workspaces that may run rules.

## Why

`user.knowledge_workspaces` is the person's consent for another repository's Buzz to run in their sessions, so an agent that could add an entry would be consenting for them. The rule covers every `user.` key and each way to the file: a file write, a redirect, a move, copy, removal or link of it or of a folder above it, `magus config set`, a Buzz program, the client and splice tools, and moving the settings folder by setting XDG_CONFIG_HOME or HOME in the host's settings. Reads pass. It holds for every role, and no workspace can set or loosen it. Ask the person to make the change; the refusal names the file.

## Default and override

This rule always takes the decision `deny`. A workspace cannot set it:
naming it in magus\guard.builtins fails to load, because the rule is how a workspace
learns that a rule of its own judged nothing.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [consent-is-a-persons]: ...
```

`magus describe rule consent-is-a-persons` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
