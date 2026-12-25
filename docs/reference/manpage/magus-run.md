---
title: magus run
generated_from: internal/commands/registry.go
description: Run a named target (build, test, lint, format, ci, etc.) for the selected projects, defaulting to the cwd project when no arguments are given.
tags: [cli, magus run, run, target, build, test, ci]
---

# magus-run

Run a target for selected projects

## Synopsis

**magus** run \<target\> [flags] [project... | --all] | magus run [\<target\>] --stdin [--shard \<id\>] \< plan.json

## Description

Run a named target for the selected projects. With no project
arguments, selects the project containing the current directory, or all projects
if the current directory is not inside a project. Explicit project paths on the
command line select exactly those projects, and --all selects every project
wherever the current directory is. --all takes no project arguments, and a /
argument is refused for it: / is the filesystem root to a shell, and completes
as /usr and /etc.

--skip subtracts from whatever that selection resolved to, so a CI step can gate
every project except a named few without any shell filtering. It takes the same
project reference a positional does, and refuses a reference no project matches
rather than skipping nothing quietly.

The target ci is an ordinary magusfile-defined target - magus does not hardcode
its steps; your magusfile composes them with magus.needs. magus keeps ci as
the anchor that the affected set keys off, and always runs it read-only; apply
the rw charm (e.g. 'magus run format:rw') to mutate files.

--stdin runs a saved shard plan instead of a selection: the document magus
affected \<target\> --plan printed, piped in or redirected from a file (\< plan.json).
The plan names the target and each shard's projects, so the target positional is
optional (give it to add charms, as in ci:gha) and project positionals are
refused. --shard \<id\> runs that one shard; without it every shard runs here. A
malformed plan, a shard id the plan does not have, a target other than the
plan's, or an --n-shards other than its count is refused before anything runs
(MGS3029). Under the global --dry-run nothing runs: the plan is checked and
printed, and -o json, yaml or template renders the document as read, so a saved
plan renders more than once without being computed again.

## Options

**--[no-]all** (default: off)
: Select every project in the workspace, wherever the current directory is; takes no project arguments

**--[no-]cache** (default: on)
: Replay a cache hit; --no-cache forces a fresh run, which still refreshes the entry

**--[no-]default-charms** (default: on)
: Apply magus.yaml default_charms; --no-default-charms ignores them for this run

**--depth** *int*
: With --graph: cap displayed depth (0 = unlimited)

**--[no-]detach** (default: off)
: Run in the background as its own session, writing to a log under $XDG_STATE_HOME/magus/detached/; prints the pid and the log path and returns. Needs no server

**--[no-]graph** (default: off)
: Render the dependency graph for the selected scope instead of executing

**--n-shards** *int*
: Without --stdin: the shard count the --shard label belongs to. With it the count is the saved plan's, and a different value is refused

**--[no-]open** (default: off)
: Open this run in the browser log viewer and stream to it as it goes (loopback; never leaves your machine)

**--race** *string*
: Race diagnostics: watch, replay, or watch,replay. watch flags a write two projects both claim (MGS4001, 4002, 4004). replay reruns cacheable projects in sequence and compares output hashes for non-determinism (MGS4003), at double the time.

**--[no-]redundancy-check** (default: on)
: Let the ci gate defer or reduce its tier when a passing run is on record (MGS3010); --no-redundancy-check runs it in full. ci target only

**--shard** *string*
: With --stdin: run only the saved plan's shard with this id, or every shard with "all"; a plan of several shards refuses without one. Without it: a label naming this run's shard in a CI matrix, paired with --n-shards; it selects nothing

**--skip** *string*
: Exclude projects from the selection; repeatable or comma-separated. Takes project references like positionals, or a doublestar glob over project paths (libs/\*); a value matching nothing is an error

**--[no-]stdin** (default: off)
: Run the shards of a saved shard plan, the document affected --plan prints, read from stdin; the plan names the target and the projects

**--[no-]step** (default: off)
: Pause before each subprocess for interactive stepping (needs a TTY; implies --concurrency=1)

**--timeout** *value*
: Abort if the run has not finished within this duration (e.g. 5m, 1h30m). Bare numbers are minutes.

**--[no-]upstream** (default: off)
: With --graph: show dependents instead of dependencies

**--[no-]volatility-retry** (default: on)
: Retry a target that fails with volatile output; --no-volatility-retry disables it for this run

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
: Every selected project's target succeeded, whether it ran or replayed from cache.

**1**
: At least one target failed. The failure was already reported with the path to its captured log, so there is no second error line here. This is the default failure status, not the only one: a magusfile calling os.exit(code) has that code honored verbatim, so a target may exit with a status this list does not name.

**2**
: Misuse: an unknown target, no project matched the filters, a flag that does not apply to this invocation, or a saved plan that cannot be run as asked (MGS3029).

**75**
: Nothing ran, and trying again later would succeed; 75 is EX_TEMPFAIL, the transient-failure convention. Another magus invocation held a selected project's workspace lock (refused at once; the error names the holder's pid, command and directory); the machine budget stayed full past budget_wait (MGS3009) or memory was under pressure (MGS3053); a later gate on the same tree superseded this one (MGS3014); or a ci gate was deferred as redundant (MGS3010; the error names the green gate it found and --no-redundancy-check overrides).

## Examples

*Build everything*

```sh
magus run build
```

*Test one project*

```sh
magus run test api/gateway
```

*Build two specific projects*

```sh
magus run build api/gateway web/studio
```

*Lint every project, wherever the current directory is*

```sh
magus run lint --all
```

*Every project that declares generate except two*

```sh
magus run generate --skip docs --skip console
```

*Dry-run: show what would run*

```sh
magus run build --dry-run
```

*Force a fresh rebuild past a cache hit*

```sh
magus run build --no-cache
```

*Full CI pipeline*

```sh
magus run ci
```

*Show dependency graph for build target*

```sh
magus run build --graph
```

*Graph in DOT format*

```sh
magus run build --graph -o dot
```

*Graph dependents of api/gateway*

```sh
magus run build api/gateway --graph --upstream
```

*Stream JSONL target events to a file*

```sh
magus run build -o jsonl --tee build.jsonl
```

*Run every shard of the affected ci plan here*

```sh
magus affected ci --plan | magus run --stdin
```

*Run one shard of a saved plan*

```sh
magus run ci:gha --stdin --shard 1b < plan.json
```

*Render a saved plan's summary without computing it again*

```sh
magus run --stdin --dry-run -o 'template={{.summary}}' < plan.json
```

## See Also

[**magus**(1)](magus.md), [**magus-ls**(1)](magus-ls.md), [**magus-describe**(1)](magus-describe.md), [**magus-where**(1)](magus-where.md), [**magus-affected**(1)](magus-affected.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-query**(1)](magus-query.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-session**(1)](magus-session.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-queue**(1)](magus-queue.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-buzz**(1)](magus-buzz.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

