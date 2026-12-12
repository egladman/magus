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

The sandbox confines magus's subprocesses and in-process spells to the
workspace plus a curated allowlist of toolchain, cache and system paths,
and replaces the child-process environment with a minimum allowlist so
secret-bearing variables do not leak to a compromised third-party spell.
The [sandbox model](../../../concepts/sandbox.md) describes it in full.

It is designed to neutralize the class of supply-chain attacks that have
appeared on npm and the VS Code marketplace, where a compromised package
or extension reads credentials from disk and exfiltrates them.

## What sandbox blocks

- Reads outside the workspace, its private temp dir, the system trees,
  the `PATH` directories and the tool caches and installs the spells declare. This
  denies `~/.aws/credentials`, `~/.vault-token`, `~/.ssh/id_rsa`,
  `~/.npmrc`, `~/.config/op`, `~/.docker/config.json`, `~/.kube/config`,
  and the rest of the usual supply-chain targets.
- Writes outside the workspace, its private temp dir and the tool
  caches. System paths are read-only, and the shared `/tmp` is not
  granted at all.
- Execs outside the workspace, the private temp dir, the system trees,
  the `PATH` directories and the toolchain installs.
- Inheritance of secret-bearing env vars in child processes:
  `AWS_*`, `GITHUB_TOKEN`, `VAULT_*`, `OP_SESSION_*`, `NPM_TOKEN`,
  `ANTHROPIC_API_KEY`, etc. By default only `HOME`, `PATH`, `USER`,
  locale vars and terminal vars pass through.
- Writes through magus's bindings to files other tools run code from
  later: `.git/hooks`, `.git/config`, `magus.yaml`, `mise.toml`,
  `.envrc`, `.claude/` and the rest the
  [sandbox model](../../../concepts/sandbox.md#control-files) lists.

Without kernel landlock, only what goes through magus's own bindings is
checked; see [MGS2005](MGS2005.md).

## What sandbox does not block

- **Network egress.** A compromised spell with no token in its env can
  still `curl attacker.example`.
- **In-memory secret theft from magus itself.** If magus is holding a
  secret in memory at the moment a spell runs, landlock cannot help.
- **A child writing a control file.** Landlock cannot deny a path inside
  a grant, so only magus's own bindings refuse those writes.

## Turning it on

In `magus.yaml`:

```yaml
sandbox:
  mode: best-effort
```

Or per-invocation:

```sh
MAGUS_SANDBOX=best-effort magus run build
magus --sandbox=required run build
```

`best-effort` uses kernel landlock where the host has it and falls back
to binding-level checks ([MGS2005](MGS2005.md)) where it does not.
`required` refuses that fallback, and a kernel below landlock ABI 3, and
stops with [MGS2012](MGS2012.md) instead. `off` is the default. A nested
magus inherits its parent's mode and may only strengthen it
([MGS2010](MGS2010.md)).

## Extending the allowlist

```yaml
sandbox:
  mode: best-effort
  allow:
    - path: ~/.terraform.d/plugins
      mode: rx
    - path: ~/.cache/bazel
      mode: rw
  env:
    passthrough:
      - GOPATH
      - GOCACHE
      - CARGO_HOME
      - "MISE_*"
```

`mode` is `ro` (the default), `rw`, `rx` or `rwx`; exec is never
implied. A passthrough pattern ending in `*` is a prefix match, and its
prefix must be at least three characters ending in `_`: `MISE_*` matches
everything that starts with `MISE_`. A bad entry is an error
([MGS2004](MGS2004.md)).

## Enforcement mechanism

Two layers run together:

1. **Kernel level.** On Linux 5.13 or newer, magus starts each child
   through a launcher: magus re-executed, which applies the policy's
   landlock ruleset to itself and then execs the command. The child and
   everything it starts stay confined. magus itself is never confined.
   No root required.
2. **Binding level.** magus's own `fs`, `archive`, `crypto` and `http`
   bindings, and Buzz's own `os` and `io`, check the policy before
   touching a path, and the exec binding checks the binary it starts.
   This gives a friendly `MGS2001`/`MGS2002`/`MGS2007` error and is the
   only enforcement on macOS, Windows, or older Linux kernels.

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
