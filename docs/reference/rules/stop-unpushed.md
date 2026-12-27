---
title: "stop-unpushed: a root session stopping on a revision no remote has, though a push of it would pass"
description: "A deny rule by default: it refuses a root session stopping on a revision no remote has, though a push of it would pass, and names what to run instead."
tags: [guard, rules, stop-unpushed, deny]
---

# stop-unpushed

A deny rule by default: it refuses a root session stopping on a revision no remote has, though a push of it would pass, and names what to run instead.

## What it catches

A root session stopping on a revision no remote has, though a push of it would pass.

## Why

A revision whose checks passed and that sits only in one checkout is work nobody else can review, rebase onto or recover. A session that holds it back, to wait for another change that touches the same files, guesses at a conflict the backend settles when it happens: whichever change merges second rebases. Nothing refuses a push that was never made, so the stop is where the hold shows. At a root session's first stop, when the checkout is clean, a remote is configured, none of its refs reaches the checkout's revision and the push rules would admit that revision, the stop is refused once and says to push. A lease holder and a subagent are never asked: a worker's commits reach a remote through its orchestrator. A revision the push rules would refuse is not asked for either, so work in progress never meets this rule. The second stop passes, since the host marks it as one a stop rule already held: a deliberate hold costs one more stop. Set to advise, the stop stands and the note says what is unpushed.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"stop-unpushed": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [stop-unpushed]: ...
```

A workspace that sets this rule to `advise` sees `advise [stop-unpushed]: ...` instead.

`magus describe rule stop-unpushed` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
