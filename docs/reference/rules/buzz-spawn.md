---
title: "buzz-spawn: a command an agent's Buzz program starts that would be refused typed"
description: "An advisory by default: it explains, and blocks nothing, on a command an agent's Buzz program starts that would be refused typed."
tags: [guard, rules, buzz-spawn, advise]
---

# buzz-spawn

An advisory by default: it explains, and blocks nothing, on a command an agent's Buzz program starts that would be refused typed.

## What it catches

A command an agent's Buzz program starts that would be refused typed.

## Why

`proc\exec`, `proc\shell`, `magus\cmd`, `vcs\cmd` and `os\execute` start a command the line never spells, so each one spelled from literals is judged as the typed call it would be, by every rule a typed line meets. The program is read from its parse, so an aliased, flat or selective import and a constant argument are read as what they bind. Programs read are the line's inline ones and the scripts it runs that no commit reviewed: one outside the workspace, or one inside it that is untracked or changed. It advises by default; a workspace that sets it to deny refuses the line under this name, with the typed rule's own in brackets. It cannot read a command computed at run time, which agent-authoring refuses, nor what a spawned program itself starts.

## Default and override

By default this rule takes the decision `advise`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"buzz-spawn": "deny"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
advise [buzz-spawn]: ...
```

A workspace that sets this rule to `deny` sees `deny [buzz-spawn]: ...` instead.

`magus describe rule buzz-spawn` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
