---
title: "session-rule-absent: a call into another repository when no rule of this workspace follows the session there"
description: "An advisory by default: it explains, and blocks nothing, on a call into another repository when no rule of this workspace follows the session there."
tags: [guard, rules, session-rule-absent, advise]
---

# session-rule-absent

An advisory by default: it explains, and blocks nothing, on a call into another repository when no rule of this workspace follows the session there.

## What it catches

A call into another repository when no rule of this workspace follows the session there.

## Why

That repository's rules judge the call, and this workspace's `magus\guard.command` and `magus\guard.write` do not. A rule about who may act belongs in `magus\guard.session`, which is asked about every call. It is said once per session.

## Default and override

By default this rule takes the decision `advise`. A workspace sets it by name, in its root
magusfile, to `advise` or `off`:

```buzz
magus\guard.builtins({"session-rule-absent": "off"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
advise [session-rule-absent]: ...
```

`magus describe rule session-rule-absent` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
