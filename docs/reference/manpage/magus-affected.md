---
title: magus affected
generated_from: internal/commands/registry.go
description: Run a target for every project affected by a VCS diff, with forensic modes for explain, graph, CI shard plan, and regression bisect.
tags: [cli, magus affected, affected, changed files, vcs, git, bisect, ci]
---

# magus-affected

Run a target for VCS-diff affected projects

## Synopsis

**magus** affected \<target\> [flags]

## Description

Run a named target for every project that is affected by changes in
version control. The active VCS adapter is picked by autodetect from .git, .hg,
or .jj at the workspace root, or pinned with MAGUS_VCS_NAME / vcs.name. When
MAGUS_VCS_ENABLED=false (or vcs.enabled: false) affected detection
short-circuits and falls back to the full project set with the source label
"vcs disabled".

A project is affected if any of its source files changed directly, or if a
project it depends on is affected (transitive closure over the dependency graph).

affected takes no project arguments, . and / included: the diff decides the set,
and a named project would shrink the gate the diff sized. To pick the projects,
run magus run \<target\> \<projects\>.

Use --stdin to read changed paths from a pipe instead of running a VCS diff.
This pairs with magus watch for continuous-build workflows:

magus watch | magus affected --stdin build

Forensic modes reason about the affected set instead of executing a target.
--explain shows why a project is in the set. --plan emits a provider-neutral
JSON shard plan for the named target. Combine --plan with --stdin for a one-shot
plan of proposed paths before editing. --bisect drives VCS bisect using run
history to find the commit that introduced a regression.

magus affected ci sizes its gate to the change. Each changed path gets a risk
tier (trivial, mechanical, scoped, full) and the change takes the highest. Below
full, the gate runs only what the tier needs (the drift check and lint, the
targets that declare a changed doc, or the project's test with go-test narrowed
to the packages that can observe the change) and prints every path
with its tier to stderr; a trivial change runs nothing and exits 0. With --plan,
a trivial change emits an empty matrix beside a risk block.
--no-redundancy-check runs the full gate.

--plan downstream of magus in a pipe waits for every magus stage before it to
end, and prints no plan if one failed (MGS3030). CI gates its shards on drift
that way: magus affected generate --no-default-charms | magus affected ci --plan.

## Options

**-b** *string*
: Short for --base

**--base** *string*
: Override base ref for the VCS diff (default: MAGUS_VCS_BASE_REF or per-VCS built-in)

**--bisect** *string*
: Drive VCS bisect to find the commit that broke \<project\>

**--[no-]cache** (default: on)
: Replay a cache hit; --no-cache forces a fresh run, which still refreshes the entry

**--[no-]default-charms** (default: on)
: Apply magus.yaml default_charms; --no-default-charms ignores them for this run

**--depth** *int*
: With --graph: cap displayed depth (0 = unlimited)

**--[no-]detach** (default: off)
: Run in the background as its own session, writing to a log under $XDG_STATE_HOME/magus/detached/; prints the pid and the log path and returns. Needs no server

**--[no-]detail** (default: off)
: With --plan: add per-shard detail: the invocation, its spells, the files it declares it writes, and the skills its work routes to

**--explain** *string*
: Show why \<project\> is in the affected set instead of executing

**--good** *string*
: With --bisect: known-good commit SHA (auto-detected from history when empty)

**--[no-]graph** (default: off)
: Render the dependency graph for the affected scope instead of executing

**--[no-]impact** (default: off)
: Report the blast radius of the changeset (read-only; runs nothing)

**--max-parallel-budget** *int*
: With --plan: cross-shard concurrency cap; 0 = unlimited

**--max-shards** *int* (default: 8)
: With --plan: maximum CI shards (-1 = unlimited)

**--[no-]null** (default: off)
: With --stdin: expect NUL-separated paths and double-NUL between batches

**--[no-]open** (default: off)
: Open this run in the browser log viewer and stream to it as it goes (loopback; never leaves your machine)

**--plan** *string*
: Emit a provider-neutral JSON CI shard plan for the affected set

**--race** *string*
: Race diagnostics: watch, replay, or watch,replay. watch flags a write two projects both claim (MGS4001, 4002, 4004). replay reruns cacheable projects in sequence and compares output hashes for non-determinism (MGS4003), at double the time.

**--[no-]redundancy-check** (default: on)
: Let the ci gate defer or reduce its tier when a passing run is on record (MGS3010); --no-redundancy-check runs it in full. ci target only

**--[no-]stdin** (default: off)
: Read changed file paths from stdin instead of running a VCS diff

**--[no-]step** (default: off)
: Pause before each subprocess for interactive stepping (needs a TTY; implies --concurrency=1)

**--target** *string* (default: test)
: With --bisect: magus target to bisect

**--timeout** *value*
: Abort if the run has not finished within this duration (e.g. 5m, 1h30m). Bare numbers are minutes.

**--[no-]upstream** (default: off)
: With --graph: show dependents instead of dependencies

## Operands

**ls**
: Print selected projects without executing anything

**build**
: Build selected projects

**test**
: Test selected projects

**lint**
: Lint selected projects (read-only)

**format**
: Format source files in selected projects

**clean**
: Remove declared outputs from selected projects

**generate**
: Run code generation for selected projects

**ci**
: Run the magusfile's ci target read-only (affected-set anchor)

## Exit status

**0**
: Every affected project's target succeeded. An empty affected set is also 0: nothing changed is a pass, not a fault, so a CI job gating on this stays green on a docs-only commit.

**1**
: At least one target failed, already reported with the path to its captured log.

**2**
: Misuse: no target named, or --step without an interactive terminal.

**75**
: Nothing ran, and trying again later would succeed; 75 is EX_TEMPFAIL, the transient-failure convention. Another magus invocation held a selected project's workspace lock (refused at once; the error names the holder's pid, command and directory); the machine budget stayed full past budget_wait (MGS3009) or memory was under pressure (MGS3053); a later gate on the same tree superseded this one (MGS3014); or a ci gate was deferred as redundant (MGS3010; the error names the green gate it found and --no-redundancy-check overrides).

## Examples

*Build projects changed since the default base ref*

```sh
magus affected build
```

*Use a different base ref*

```sh
magus affected build --base main
```

*Pipe from watch for continuous builds*

```sh
magus watch | magus affected --stdin build
```

*List affected projects without building*

```sh
magus affected list
```

*Show dependency graph for the affected scope*

```sh
magus affected build --graph
```

*Graph as DOT for piping to Graphviz*

```sh
magus affected build --graph -o dot | dot -Tsvg > graph.svg
```

*Emit a CI shard plan for the affected set*

```sh
magus affected ci --plan
```

*Gate a CI shard plan on drift: no plan, and no shards, unless generate passes*

```sh
magus affected generate --no-default-charms | magus affected ci --plan
```

*Shard a test plan across at most four workers*

```sh
magus affected test --plan --max-shards 4
```

*Bisect a regression in myapp*

```sh
magus affected --bisect ./apps/myapp
```

## See Also

[**magus**(1)](magus.md), [**magus-ls**(1)](magus-ls.md), [**magus-describe**(1)](magus-describe.md), [**magus-where**(1)](magus-where.md), [**magus-run**(1)](magus-run.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-query**(1)](magus-query.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-session**(1)](magus-session.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-queue**(1)](magus-queue.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-buzz**(1)](magus-buzz.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

