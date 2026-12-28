---
title: "hook-impersonation: an agent posing as a host's hook: a piped or caller-named `magus shell`, or a harness glue script"
description: "A deny rule by default: it refuses an agent posing as a host's hook: a piped or caller-named `magus shell`, or a harness glue script, and names what to run instead."
tags: [guard, rules, hook-impersonation, deny]
---

# hook-impersonation

A deny rule by default: it refuses an agent posing as a host's hook: a piped or caller-named `magus shell`, or a harness glue script, and names what to run instead.

## What it catches

An agent posing as a host's hook: a piped or caller-named `magus shell`, or a harness glue script.

## Why

The guard records who did what from the envelope a host's hook hands it. An agent that writes its own envelope can act, take a job or raise a request as another session.
To judge a call that arrives on stdin or as another caller, `magus --dry-run shell` answers and records nothing. The refused flags are `--session`, `--agent`, `--agent-name` and `--after-call`. `magus shell '<command>'` stays allowed, and so does any dry run. A host starts its hooks itself, so the guard never judges a hook's own command line and the installed hooks do not meet this rule. It reads the command an agent typed. A script or another binary that pipes an envelope is not seen, so this is a seatbelt, not a boundary.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"hook-impersonation": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [hook-impersonation]: ...
```

A workspace that sets this rule to `advise` sees `advise [hook-impersonation]: ...` instead.

`magus describe rule hook-impersonation` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
