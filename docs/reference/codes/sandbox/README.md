---
title: Sandbox diagnostics
page_type: overview
description: Landing page for the sandbox that confines magus spells to the workspace, plus its MGS2xxx diagnostics for denied reads, writes, execs, and env leaks.
tags:
  [
    sandbox,
    diagnostics,
    error codes,
    MGS2xxx,
    security,
    permissions,
    landlock,
    supply chain,
  ]
---

# Sandbox diagnostics

Start with the operation named in the diagnostic. Check which target
attempted it and whether the target declares the file, command, or
environment variable it needs.

## What sandbox blocks

The [allowlist](../../../concepts/sandbox.md#the-allowlist-is-the-policy)
determines which paths, commands, and environment variables a spell can use.

## What sandbox does not block

Check the [limits of confinement](../../../concepts/sandbox.md#what-the-sandbox-does-not-confine)
before relying on the sandbox to isolate a tool.

## Turning it on

Choose a [sandbox mode](../../../concepts/sandbox.md#modes) for your platform.
For a single build, use `magus --sandbox=required run build` to require kernel support.

## Extending the allowlist

For missing project files, check the target's
[declared inputs and outputs](../../../concepts/sandbox.md#how-a-targets-declared-footprint-becomes-the-allowlist)
before granting wider access.

## Enforcement mechanism

The [platform guide](../../../concepts/sandbox.md#platform-reality-two-enforcement-layers)
explains which checks run in the bindings and which the operating system enforces.

## Codes

- [MGS2001](MGS2001.md): path read denied.
- [MGS2002](MGS2002.md): path write denied.
- [MGS2003](MGS2003.md): env vars stripped from child.
- [MGS2004](MGS2004.md): a sandbox.allow or passthrough entry failed to resolve.
- [MGS2005](MGS2005.md): landlock unavailable; binding-level checks only.
- [MGS2006](MGS2006.md): likely PATH-shim manager (mise/asdf/direnv) stripped.
- [MGS2007](MGS2007.md): exec denied.
- [MGS2008](MGS2008.md): server socket withheld from sandboxed children.
- [MGS2010](MGS2010.md): a nested or forwarded run asked for a weaker sandbox mode.
- [MGS2012](MGS2012.md): the sandbox is required and the kernel cannot confine the run's children.
- [MGS2013](MGS2013.md): sandboxed code read a variable that is set, and the sandbox withheld it.
- MGS2014: a direct `custom-gcl` run with an unscoped cache, which the guard denies; `magus doctor` reports the same condition.
- [MGS3009](MGS3009.md): machine budget exhausted.
- [MGS3010](MGS3010.md): redundant gate deferred.
- [MGS3011](MGS3011.md): target exceeded its declared timeout.
- [MGS3012](MGS3012.md): invocation stalled with its project locks held.
- [MGS3013](MGS3013.md): every build slot held by a step that is itself waiting.
- [MGS3014](MGS3014.md): gate superseded by a later gate on the same tree.
- [MGS3016](MGS3016.md): a server call against a workspace that failed to load.
- [MGS3017](MGS3017.md): a server call against a workspace still loading.
- [MGS3018](MGS3018.md): a job forked with a directory as a write path.
- [MGS3019](MGS3019.md): the merge queue's status is required from another integration than its credential's.
- [MGS3023](MGS3023.md): a pipe whose writers loop back into the run reading it.
- [MGS3024](MGS3024.md): a hook glue call that names no agent host.
- [MGS3026](MGS3026.md): a merge queue hook flag holding shell syntax rather than a command and its arguments.
- [MGS3027](MGS3027.md): the merge queue refused a validation run the base's own queue workflow did not start.
- [MGS3028](MGS3028.md): the merge queue's plan disagrees with what apply reads itself.
- [MGS3029](MGS3029.md): a `run --stdin` that reads a malformed plan, or names a shard, target or count the plan does not have.
- [MGS3030](MGS3030.md): a magus stage upstream of this run in a pipe exited non-zero.
- [MGS3031](MGS3031.md): a job forked with a declaration claim no footprint can grade.
- [MGS3032](MGS3032.md): a job forked into an unordered share of one claimable file another live job already holds.
- [MGS3033](MGS3033.md): a buzz tool transform request was invalid or its script failed.
- [MGS3034](MGS3034.md): a client MCP script was invalid, timed out, or failed.
- [MGS3035](MGS3035.md): a tool runs but its version probe fails, so no cache key could tell its builds apart.
- [MGS3036](MGS3036.md): a job forked with a write path that holds a project's magusfile or `magus.yaml` whole.
- [MGS3037](MGS3037.md): a job record field fails its shape.
- [MGS3038](MGS3038.md): a job postcondition no evidence could grade.
- [MGS3039](MGS3039.md): a job writes with no check or postcondition, or declares no write paths and is not read-only.
- [MGS3040](MGS3040.md): a job check its worker cannot run to a passing record.
- [MGS3041](MGS3041.md): a job checkpoint this checkout cannot start from.
- [MGS3042](MGS3042.md): a job fork past `jobs.max_depth` or `jobs.max_live`.
- [MGS3043](MGS3043.md): a job write path that claims more than the workspace's breadth thresholds allow (permissible).
- [MGS3044](MGS3044.md): a regenerated output outside a job's write paths (permissible).
- [MGS3045](MGS3045.md): a ci gate over a job's write paths that nothing runs (permissible).
- [MGS3046](MGS3046.md): a job holds a workspace load file in a checkout another live job is working in.
- [MGS3051](MGS3051.md): a job store write from a magus older than the newest build that wrote it.
- [MGS3054](MGS3054.md): a stage-one plan shard computes another project's prerequisite beside its dependent.
- [MGS3055](MGS3055.md): a spawn or fork whose model tier ranks above its parent's.
- [MGS3056](MGS3056.md): a spawn rule asked to order model tiers from two declarations.
- [MGS3057](MGS3057.md): a ci run under rw that changed the working tree, so it fails until the change is committed.
- [MGS3058](MGS3058.md): a job store line in an API group or version this magus does not read and no migration reaches.
- [MGS3059](MGS3059.md): a path another job holds whose row nobody has touched within `jobs.stale_after`.
- [MGS3061](MGS3061.md): a process with no sealed bytecode store, so every magusfile load compiles from source.
- [MGS3062](MGS3062.md): an invocation the session store could not record.
- [MGS3063](MGS3063.md): a guard judgment that could not use its policy snapshot.
- [MGS3064](MGS3064.md): a run under `broker: best-effort` that no broker answered.
- [MGS3065](MGS3065.md): an agent's Buzz program starts a command from a computed argv.
- [MGS3066](MGS3066.md): an agent's Buzz program writes to a computed path.
- [MGS3067](MGS3067.md): an agent runs a program whose workspace writes the guard cannot classify.
- [MGS3068](MGS3068.md): an agent writes a workspace file outside splice.
- [MGS3069](MGS3069.md): an agent writes to a path named through a shell variable.
- [MGS3073](MGS3073.md): the command a spell supplies a variable from failed or printed nothing.
- [MGS3074](MGS3074.md): a pin finds no vouched entry for the checkout's ./magus, or one for other bytes.

MGS3061 to MGS3064 are degraded causes: the run lost a capability it normally has, and
its results stay correct, so each is a warning.

MGS3015 was retired in 2026-09. It refused a run when every holder of the
isolation gate looked stalled, and it read that from a record the gate did not
own, so it could not fire for a simple step and did fire for healthy composite
ones. The shape it was built for is prevented rather than detected; a hang that
escapes that prevention is caught by MGS3012. The number is not reused.

MGS3020 and MGS3021 were retired in 2026-09, with `--preflight`. MGS3020 reported
a failed preflight pass and MGS3021 a preflight target outside the invoked
target's closure. A pipe gates what runs after a check instead: a stage
downstream of a failed magus stage starts nothing and prints no plan (MGS3030).
The numbers are not reused.
