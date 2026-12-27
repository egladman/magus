---
title: magus ls
generated_from: internal/commands/registry.go
description: List every discovered project in the workspace with its language pack, source files, outputs, dependencies, and tool requirements.
tags: [cli, magus ls, list, projects, discovery, workspace]
---

# magus-ls

List all discovered projects

## Synopsis

**magus** ls [\<noun\>] [project...] [flags]

## Description

Print every discovered project in the workspace along with its language
pack, source files, outputs, dependencies, and tool requirements.

An optional noun narrows the listing, singular or plural: "magus ls targets"
lists what the selected projects can run, with the doc or spell ops behind each,
and takes project paths after the noun; "magus ls jobs" lists live jobs and
"magus ls checkouts" every checkout the repository registers. The noun defaults
to projects, so a bare "magus ls" keeps its meaning.

Output defaults to a human-readable text format. Use the global -o flag with
json or yaml for structured output suitable for scripting. -o name prints one
project path per line. -o template accepts a Go text/template evaluated
against the value -o json emits, so its field names are the json keys.

### ls jobs options

**--[no-]all** (default: off)
: Include ended jobs, their unmerged work and every in-flight change

### ls job options

**--[no-]all** (default: off)
: Include ended jobs, their unmerged work and every in-flight change

## Subcommands

**targets**
: List what the selected projects can run, with the doc or spell ops behind each

**target**
: The same listing; the noun takes either spelling

**jobs**
: List live jobs and the pairs that claim the same path

**job**
: The same listing; the noun takes either spelling

**checkouts**
: List every checkout the repository registers, who made it, and what keeps it

**checkout**
: The same listing; the noun takes either spelling

## Examples

*List all projects*

```sh
magus ls
```

*What the cwd project can run*

```sh
magus ls targets
```

*What one project can run*

```sh
magus ls targets libs/foo
```

*Every checkout and what keeps it*

```sh
magus ls checkouts
```

*Pipe-friendly: one path per line*

```sh
magus ls -o name
```

*JSON output*

```sh
magus ls -o json
```

*Custom Go template*

```sh
magus ls -o template='{{range .projects}}{{.path}}{{"\n"}}{{end}}'
```

## See Also

[**magus**(1)](magus.md), [**magus-describe**(1)](magus-describe.md), [**magus-where**(1)](magus-where.md), [**magus-run**(1)](magus-run.md), [**magus-affected**(1)](magus-affected.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-query**(1)](magus-query.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-session**(1)](magus-session.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-queue**(1)](magus-queue.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-buzz**(1)](magus-buzz.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

