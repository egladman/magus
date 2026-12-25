---
title: "worker-check-only: a bound worker running other than its check or a writer of its write paths, or writing past them"
description: "A deny rule by default: it refuses a bound worker running other than its check or a writer of its write paths, or writing past them, and names what to run instead."
tags: [guard, rules, worker-check-only, deny]
---

# worker-check-only

A deny rule by default: it refuses a bound worker running other than its check or a writer of its write paths, or writing past them, and names what to run instead.

## What it catches

A bound worker running other than its check or a writer of its write paths, or writing past them.

## Why

A worker's row names one check, and the checkout's integrator runs every other target serially, in its own tree, after the units land. The integrator is a role, never a check: the subagent spawned `<parent>/integrate <job>` whose row was taken in the checkout the call runs in builds ./magus, regenerates and gates there, whatever its row's check names. A row whose check is the gate is refused it like any worker, since a job's check is never the gate. The root holds no spawn title, so it never integrates, and one build at a time per checkout is the project lock's: a second run of a project the checkout is already running is refused, naming the run holding it. Two workers running the same target at once from two worktrees double the load and prove nothing the integrator's one run does not: the cache replays a run that has landed and never two in flight, and two trees share no key. Allowed under a live lease: the row's check, with or without a charm and forwarded args; a `magus run` of a target that declares an output, or a formatter's update (ctx.writesFiles with editsExistingSource, from a target whose every op takes forwarded files through path_scope; another update target, a codemod say, runs only as the check), among the row's write paths, read from the workspace's own declarations (a `-generate` name or a charm stands in when the workspace cannot load); any target read-only, with --no-default-charms and no rw charm, over projects holding the row's write or read paths or named by its checks; and every other verb, and every run that only reports (--plan, --dry-run, --graph). A `magus run` whose target names the rw charm, the check included, is held to the write paths as well: it passes only when every glob that target declares writing (ctx.writesFiles, with or without editsExistingSource), and every file each target its ctx.needs chain reaches in the same project declares modifying, lies inside them. A needed step's outputs and another project's steps build what the run consumes, and are not counted. A target whose chain declares no write passes, since nothing says what it touches, so a formatter declares the files it rewrites. A target declaring no output, handed only existing files its update globs match, is held to those files when every op it calls maps them through path_scope and no target it needs declares an update, so `format:rw . -- a.go` passes where `a.go` is a write path. Otherwise it is held to its globs: an op without path_scope keeps its sources walk, and a forwarded file it ignores formats nothing. The refusal names the globs and a narrowed run when every op the target calls maps a forwarded file to its operands through path_scope and no target it needs rewrites: the files it was forwarded that the write paths cover, or with none forwarded the write-path files its update globs match. An op without path_scope keeps its sources walk, and its tool may drop a forwarded file, so otherwise the refusal names the same run with neither the charm nor the default charms, and says why no narrowed run exists. A run the workspace's default_charms give rw is judged the same way, unless it passes --no-default-charms. A spell op run on its own under the rw charm (`markdown::dprint:rw`, or a target no magusfile it selects exports) is refused even when the check composes it: an op declares no writes, so it would always pass and what it rewrites shows only after the write, as MGS3001. The refusal names the magusfile target that calls the op, whose declarations are judged, or the run without the charm when none does. An op whose spell declares no rw charm runs unpatched under default_charms [rw] and passes. The exception is an op whose path_scope maps a forwarded file to its operands, since the runner then hands the tool those operands in place of its sources walk: `go::go-fmt:rw . -- a.go` rewrites a.go alone. Such a run passes when every forwarded arg is an existing file the op's path_scope_files take, in every project it selects, and every operand it maps to lies inside the write paths and outside the deny paths; it is refused naming each operand that does not. A flag, a directory, a missing file or one the op takes no operand for leaves the walk in place, so that run is refused as an op. A run regenerating an output another declared or running lease holds is refused, so the two never overwrite each other's copy; a lease that filed its result holds no output. The refusal names `magus job reap` for a holder below the caller, and otherwise the root of the holder's job tree, for which it files one attention row. `magus affected` is never the check, since it takes its projects from the diff. Rebuilding magus's own binary (`go-build .`, the target whose relinks policy names it) is refused too: there is one binary per base, the integrator builds it and a copy is placed in the worker's checkout. That holds in a checkout the caller's job owns too: the root's hook runs only a ./magus a live job row pins, so a worker's build would judge nothing. An unbound caller, the checkout's integrator and a row declaring no check are untouched. The same rule grades a spawn prompt naming a live row (by `magus.lease=`, `job exec` or its JOB ID line): a prompt telling that worker to run another target is refused under spawn-command, quoting the line, before any worker exists. A run it lets through is still refused unless it carries `--budget-wait 0`, since a claim otherwise queues for the budget's 30m default and a worker never waits: the refusal names the check with the flag. A continuation to a worker already bound to a live row is not graded against the row: that worker's own runs are.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"worker-check-only": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [worker-check-only]: ...
```

A workspace that sets this rule to `advise` sees `advise [worker-check-only]: ...` instead.

`magus describe rule worker-check-only` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
