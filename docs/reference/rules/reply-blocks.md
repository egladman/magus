---
title: "reply-blocks: a stopping reply that hands the person shell work as a sequence of steps"
description: "A deny rule by default: it refuses a stopping reply that hands the person shell work as a sequence of steps, and names what to run instead."
tags: [guard, rules, reply-blocks, deny]
---

# reply-blocks

A deny rule by default: it refuses a stopping reply that hands the person shell work as a sequence of steps, and names what to run instead.

## What it catches

A stopping reply that hands the person shell work as a sequence of steps.

## Why

A person handed one command, then the next, then a nudge for the one after, does the agent's sequencing by hand. A stop is refused once when its reply holds more than one runnable shell block, or when it hands a block and the session's previous stop handed one too with no message from the person between them. One block passes whatever it holds, `a && b` included, and a block a line forbidding it introduces is not counted. The refusal counts the steps and names one command to hand instead: the workspace's served script for them, or `magus buzz <script>` with every step in one script. A magus\guard.stop rule reads the blocks and their verdicts as ShellBlocks and ShellBlocksPending, and may only strengthen this.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"reply-blocks": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [reply-blocks]: ...
```

A workspace that sets this rule to `advise` sees `advise [reply-blocks]: ...` instead.

`magus describe rule reply-blocks` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
