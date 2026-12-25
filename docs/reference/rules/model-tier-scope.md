---
title: "model-tier-scope: a fork whose scope its model tier's context cap may not hold"
description: "An advisory by default: it explains, and blocks nothing, on a fork whose scope its model tier's context cap may not hold."
tags: [guard, rules, model-tier-scope, advise]
---

# model-tier-scope

An advisory by default: it explains, and blocks nothing, on a fork whose scope its model tier's context cap may not hold.

## What it catches

A fork whose scope its model tier's context cap may not hold.

## Why

A worker reads at least its instructions and every file its write paths name, and a scope its tier's context cap cannot hold ends in a stopped worker and a redone job. `magus job fork` sizes that scope in bytes from the checkout. Reading a byte costs at most one token, so a scope within the cap in bytes is never judged. Past that, its tokens are predicted from the median context per byte of scope that the workspace's recorded outcomes at the tier reached, and with no such outcome the fork is told the scope was not judged. The advice names the cheapest tier above whose cap holds the scope, or says to split the job. A prediction is not what the host reports, so it advises by default and model-tier-context-cap refuses on the reported context. Set to deny, a fork predicted past the cap is refused; one that could not be judged is still only advised.

## Default and override

By default this rule takes the decision `advise`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"model-tier-scope": "deny"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
advise [model-tier-scope]: ...
```

A workspace that sets this rule to `deny` sees `deny [model-tier-scope]: ...` instead.

`magus describe rule model-tier-scope` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
