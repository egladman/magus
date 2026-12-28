---
title: "stale-binary: a state change while magus cannot load the tree, or a pick or merge of a load-contract change"
description: "A deny rule by default: it refuses a state change while magus cannot load the tree, or a pick or merge of a load-contract change, and names what to run instead."
tags: [guard, rules, stale-binary, deny]
---

# stale-binary

A deny rule by default: it refuses a state change while magus cannot load the tree, or a pick or merge of a load-contract change, and names what to run instead.

## What it catches

A state change while magus cannot load the tree, or a pick or merge of a load-contract change.

## Why

A magus older than the tree, or one answering for a checkout with no ./magus, cannot load the magusfile, so none of the workspace's rules run and a fresh worktree has no record of them to fall back on. The magusfile visibly registering a guard rule is enough to refuse. Edits, spawns, pushes, writing MCP tools and every command that changes state wait until a magus loads the tree. A line passes only when it proves read-only (every program reads, a substitution's programs included, and no redirect writes a file), is the fix (`./magus run go-build .`, the relink, the bootstrap over a ./magus that cannot load the tree, each alone on its line), or is a read-only scout recording its work (`magus job exec`, `magus job exit`, `magus buzz --record`). A call that puts back a file the load error names as an unresolved import (`git mv` onto it, `git restore` or `git checkout --` of it, or a write to it) also runs, with an advisory that says so; the bootstrap runs for that failure too. A leased worker is never told to rebuild the main checkout's binary: there is one binary per base and the main session places it with the script the workspace declares as serving rule:stale-binary, run with `--job <id> --from <main checkout>`. A placement can be older than a tree the worker's own commits moved. Then the checkout is rebuilt with the hook magus.yaml declares as checkout.bootstrap, `./magus buzz <checkout.bootstrap> -- -C <its checkout>`, which only the root or that checkout's integrator runs: a worker asks the root for it. A workspace with no checkout.bootstrap declared has no such route, and a placement is the way in. A load failure no newer binary fixes, such as a typo in a checkout with its own ./magus, is policy-unloaded's instead. The load contract is what a binary built before a change needs to load the tree after it: the host declarations, the API locks, the generated boundary bindings, and the Buzz checker and compiler. A binary that still loads the tree is not refused for carrying another contract than the tree does, though the job store refuses its writes (MGS1021). A `git cherry-pick` or `git merge` that brings a load-contract change straight into a checkout of magus whose tree still loads is refused: it lands in a checkout of its own first (`magus job fork <integration> --checkout <dir>`), where the whole change is applied, ./cmd/magus compiled and the guard policy loaded before this branch moves to it, because a prefix of a series can leave a tree no binary builds from. While the tree does not load, the pick is the way out, and it runs.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"stale-binary": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [stale-binary]: ...
```

A workspace that sets this rule to `advise` sees `advise [stale-binary]: ...` instead.

`magus describe rule stale-binary` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
