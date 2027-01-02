---
title: "change-unplaced: a version control change or pull request whose directory is known only by running the line"
description: "A deny rule by default: it refuses a version control change or pull request whose directory is known only by running the line, and names what to run instead."
tags: [guard, rules, change-unplaced, deny]
---

# change-unplaced

A deny rule by default: it refuses a version control change or pull request whose directory is known only by running the line, and names what to run instead.

## What it catches

A version control change or pull request whose directory is known only by running the line.

## Why

The repository a change lands in judges it, so a change magus cannot place would be judged by the wrong one, or reach a repository the person has not listed. A directory in a variable or a substitution, a `~user`, a `cd` inside a conditional, and a git call moved by `--git-dir` or GIT_DIR are not placed. `~/...` and `$HOME/...` are, unless the line sets HOME. Reads such as `git status` pass, and so does a fetch that writes no local branch. A workspace that turns this off has such a change judged by the session's rules, whichever repository it lands in. The fix is the same call with its directory spelled as a literal path.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"change-unplaced": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [change-unplaced]: ...
```

A workspace that sets this rule to `advise` sees `advise [change-unplaced]: ...` instead.

`magus describe rule change-unplaced` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
