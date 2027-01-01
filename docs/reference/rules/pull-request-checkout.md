---
title: "pull-request-checkout: a `gh pr` call that changes a pull request of a repository its checkout is not a clone of"
description: "A deny rule by default: it refuses a `gh pr` call that changes a pull request of a repository its checkout is not a clone of, and names what to run instead."
tags: [guard, rules, pull-request-checkout, deny]
---

# pull-request-checkout

A deny rule by default: it refuses a `gh pr` call that changes a pull request of a repository its checkout is not a clone of, and names what to run instead.

## What it catches

A `gh pr` call that changes a pull request of a repository its checkout is not a clone of.

## Why

The checkout a call runs in says whose rules judge it, so `--repo`, `-R`, `GH_REPO` or a pull request URL cannot name another repository. Any remote of the checkout counts, so a fork may open a pull request on its upstream. A name only running the line reveals is refused too. Reads pass. The fix is the same call from a checkout of that repository.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"pull-request-checkout": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [pull-request-checkout]: ...
```

A workspace that sets this rule to `advise` sees `advise [pull-request-checkout]: ...` instead.

`magus describe rule pull-request-checkout` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
