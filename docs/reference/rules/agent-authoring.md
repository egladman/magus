---
title: "agent-authoring: an agent writing a workspace file outside splice"
description: "A deny rule by default: it refuses an agent writing a workspace file outside splice, and names what to run instead."
tags: [guard, rules, agent-authoring, deny]
---

# agent-authoring

A deny rule by default: it refuses an agent writing a workspace file outside splice, and names what to run instead.

## What it catches

An agent writing a workspace file outside splice.

## Why

Splice grades the planned contents and the lease before publishing the file.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"agent-authoring": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [agent-authoring]: ...
```

A workspace that sets this rule to `advise` sees `advise [agent-authoring]: ...` instead.

`magus describe rule agent-authoring` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
