---
title: magus describe
generated_from: internal/commands/registry.go
description: Define a magus concept (spell, charm, target, project, workspace, module, mcp-tool, tool, file, graph, harness, checkout) and list every entity of that kind, or detail one when a name is given.
tags: [cli, magus describe, spell, charm, target, project, workspace, module, mcp-tool, tool, file, graph, harness, checkout, introspection]
---

# magus-describe

Define a magus concept and list its entities

## Synopsis

**magus** describe \<noun\> [\<name\>] [flags]

## Description

Define a magus concept and list every entity of that kind. The noun is
one of spell, charm, target, project, workspace, module, mcp-tool, tool, file,
graph, harness, or checkout; singular and plural are interchangeable. Pass a name after the noun
to detail a single entity instead of listing them all. (The knowledge graph
lives under magus graph: export for the merged graph, stats for its shape.)

The charm noun is the inverse of a target ref: "describe charm rw" lists every
target that declares the rw charm and the argv edit each one makes, the transpose
of the charms a single "describe target" lists.

For a target ref (e.g. "api:build", or ":test" for all projects) magus prints the
fully-evaluated dispatch plan: the workspace-rooted source and output globs, the
spells that fire, the charm-applied command, and any per-target policy. A target
that composes others also prints a "chain" line naming them in invocation order
(e.g. "generate -\> lint -\> build -\> test"), read from the ctx.needs calls in the
magusfile; a cross-project step reads as "project:target". It lists DIRECT steps
only, so a step that itself composes is described by its own ref. Add a charm
and --explain (e.g. "lint:rw --explain") to see each charm reshape the command one
step at a time.

### describe job options

**--[no-]stdin** (default: off)
: Read one job record that was never forked from stdin, as job fork --stdin reads it, and print it as a job; it writes no job state

### describe target options

**--against** *ref*
: With --cache-key: diff the live key inputs against the stored lines behind an output ref

**--cache**
: Same as --cache-key

**--[no-]cache-key** (default: off)
: Show the live cache key, the ref a run would print, the component classes behind it, and what moved since the last recorded run

**--[no-]default-charms** (default: on)
: With --cache-key: key with magus.yaml default_charms; --no-default-charms matches a run made without them (CI)

**-e**
: Short for --explain

**--[no-]explain** (default: off)
: For a ref with charms: show the per-charm argv trace (base then each charm)

**--[no-]inputs** (default: off)
: With --cache-key: list every key input line, so you can confirm a declared file was actually hashed

### describe projects options

**-e**
: Short for --evaluated

**--[no-]evaluated** (default: off)
: Print workspace-rooted globs, effective claims, and per-target policies

### describe spells options

**--[no-]versions** (default: off)
: Probe each spell's tools and report the versions that would key a run

### describe graph options

**--limit** *int*
: With --related, return up to this many neighbors (0 chooses up to ten by score)

**--related** *string*
: Rank the strongest connections within two hops of a node ID or workspace path

**--[no-]routing** (default: off)
: Show the workspace-wide kinds, anchors, projects and key targets behind MAGUS.md

## Subcommands

**targets**
: List every target the workspace defines

**job**
: Print one job's terms: its criteria, paths, check and dependencies

**target**
: Detail one target ref: its dispatch plan, globs, spells and policy

**projects**
: List the workspace's projects

**project**
: Detail one named project; takes the same flags as projects

**spells**
: List the spells the workspace resolves

**charms**
: List charms and the targets that declare them

**workspaces**
: List the workspaces registered in config

**modules**
: List the Buzz host modules a magusfile can import

**mcp-tools**
: List the tools the MCP server exposes

**tools**
: List the external tools the workspace's spells require

**file**
: Classify paths as generated output, declared source, maintained, or unclaimed

**graph**
: Emit the target catalog and dependency graph

**spell**
: The same listing; the noun takes either spelling

**charm**
: The same listing; the noun takes either spelling

**workspace**
: The same listing; the noun takes either spelling

**module**
: The same listing; the noun takes either spelling

**mcp-tool**
: The same listing; the noun takes either spelling

**tool**
: The same listing; the noun takes either spelling

**files**
: The same listing; the noun takes either spelling

**graphs**
: The same listing; the noun takes either spelling

**jobs**
: The same listing; the noun takes either spelling

**harnesses**
: The same listing; the noun takes either spelling

**rules**
: List the guard rules this workspace enforces, and what each one catches

**rule**
: Detail one guard rule, by the name a verdict reported

**checkout**
: Detail checkouts by directory: kind, policy, the jobs using each, and every protection

**checkouts**
: The same listing; the noun takes either spelling

**harness**
: Print the host config a wired harness needs and the command you run to merge it

## Examples

*List every target*

```sh
magus describe targets
```

*Print what every wired harness needs merged*

```sh
magus describe harness
```

*One harness's exact fragments, for review or your own merge*

```sh
magus describe harness <id> -o json
```

*List what the guard enforces*

```sh
magus describe rules
```

*Look up the rule a verdict named*

```sh
magus describe rule stage-all
```

*List a charm's declaring targets*

```sh
magus describe charm rw
```

*Detail one project*

```sh
magus describe project api
```

*Preview a charm-applied command*

```sh
magus describe target lint:rw
```

*Trace how each charm reshapes the command*

```sh
magus describe target --explain lint:rw,debug
```

## See Also

[**magus**(1)](magus.md), [**magus-ls**(1)](magus-ls.md), [**magus-where**(1)](magus-where.md), [**magus-run**(1)](magus-run.md), [**magus-affected**(1)](magus-affected.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-query**(1)](magus-query.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-session**(1)](magus-session.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-queue**(1)](magus-queue.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-buzz**(1)](magus-buzz.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

