---
title: magus buzz
generated_from: internal/commands/registry.go
description: Run Buzz from a REPL, a file, stdin, or an inline snippet, with the Buzz stdlib, every magus host module, and the magus namespace available.
tags: [cli, magus buzz, buzz, scripting, repl, lsp]
---

# magus-buzz

Run a Buzz script

## Synopsis

**magus** buzz [-C dir] [file...|-|lsp] [flags]

## Description

Run Buzz source from a REPL, a file, stdin, or an inline snippet.

With no argument on a terminal it opens a REPL with the magusfile at the
current directory loaded, its targets and bindings ready. A piped or
redirected stdin runs as a script instead. In both, the Buzz stdlib, every
magus host module (fs, os, http, markdown, and the rest), and the magus
namespace are available, so a one-off script needs no dependency install.

A script run inside a workspace runs under that workspace's sandbox policy,
the same one a target gets, so its file, process and network access is
governed identically and a refusal is recorded on the activity trail.

Parsing is upstream-strict by default: a file written for the magusfile
engine needs --embedded, or it fails on rules upstream Buzz enforces and
magus does not. The most common one is "argument N must be labeled".

Normal execution of .magus/harness/hooks/\<name\> runs the script and shared
helper embedded in this binary. Installed copies may be stale or missing;
they never supply runtime code. Run an authored template outside that reserved
directory to try edits. --check and -t still inspect the named files.

-t runs the test blocks of every script given and reports pass or fail, which
is how Buzz code in this ecosystem is tested. --coverprofile writes one LCOV
report across all the files under -t (a file is measured when it is a -t
subject; its imports are not). The lsp subcommand speaks the Language Server
Protocol over stdio for an editor integration.

--check parses and type-checks the named files and does not run them, which
is the only way to judge a script whose whole job is a side effect: a hook
that reads stdin and shells out cannot be validated by running it. It takes
several paths, reports every diagnostic rather than stopping at the first,
and fails on any of them, warnings included. Resolving a file import still
executes that module's top level, since there is no check-only import pass.

--check resolves magus/spell/\* to the spells this build ships, as a
magusfile load does, without loading the workspace, so a magusfile or a
target definition checks as a standalone file. A file that imports one is
checked by the --embedded rules the loader reads it under. Only the named
file's own imports decide that: a spell import reached through a module it
imports does not. A misspelled spell import fails, and a hint names the
spells that resolve. A project/\<path\> import needs the workspace and fails.

-C changes the working directory first, in every mode, so one command line
runs the same from any directory: magus buzz -C "$ROOT" -s hooks/guard.buzz.

## Options

**-C** *dir*
: Change to dir before anything else, as go -C does, so script paths and imports resolve from it; lsp takes it only as the first flag

**--[no-]autoload** (default: on)
: Execute the magusfile when the REPL starts; --no-autoload starts without it

**--[no-]check** (default: off)
: Parse and type-check the named files without running them; report every diagnostic

**--coverprofile** *-t*
: Write one LCOV coverprofile across the files under -t (requires \`-t\`)

**-e** *code*
: Execute code given on the command line instead of a file

**--[no-]embedded** (default: off)
: Relax upstream strictness (top-level statements, optional argument labels) to match the magusfile engine

**--[no-]profile** (default: off)
: Print where compile and import time went, after the script runs

**--[no-]record** (default: off)
: Keep what the script printed in the output store and print its ref, so a plan or a review can cite the run (magus query output \<ref\> reopens it)

**--[no-]restart** (default: off)
: With --record, discard the replay log of this run and start from the top, instead of resuming a run that died

**--rev** *rev*
: Read the script and the files it imports at revision rev, not from the working copy

**-t**
: Run the test "..." {} blocks of every script given and report pass/fail

**--test**
: Alias for -t

## Subcommands

**lsp**
: Language server over stdio (LSP)

## Examples

*Open a REPL with the magusfile loaded*

```sh
magus buzz
```

*Run a script*

```sh
magus buzz scripts/report.buzz
```

*Run an inline snippet*

```sh
magus buzz -e 'import "std"; fun main() > void { std\print("hi"); } main();'
```

*Run a file's test blocks*

```sh
magus buzz -t scripts/report.buzz
```

*Run the test blocks of several files*

```sh
magus buzz -t scripts/report.buzz scripts/lint.buzz
```

*Check files without running them*

```sh
magus buzz --check scripts/report.buzz scripts/build.buzz
```

*Run a magusfile-style file*

```sh
magus buzz --embedded scripts/target.buzz
```

*Write an LCOV coverprofile while testing*

```sh
magus buzz -t --coverprofile=out.lcov scripts/report.buzz
```

*See which imports a script spends its time on*

```sh
magus buzz --profile scripts/report.buzz
```

*Run a probe and keep its output to cite*

```sh
magus buzz --record probes/does-the-key-move.buzz
```

*Run a root-relative script from any directory*

```sh
magus buzz -C ~/src/app scripts/report.buzz
```

## See Also

[**magus**(1)](magus.md), [**magus-ls**(1)](magus-ls.md), [**magus-describe**(1)](magus-describe.md), [**magus-where**(1)](magus-where.md), [**magus-run**(1)](magus-run.md), [**magus-affected**(1)](magus-affected.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-query**(1)](magus-query.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-session**(1)](magus-session.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-queue**(1)](magus-queue.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

