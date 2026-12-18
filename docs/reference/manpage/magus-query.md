---
title: magus query
generated_from: internal/commands/registry.go
description: "Resolve search terms to knowledge-graph nodes and return the ranked matches plus their neighborhood; also reads back any ref magus prints, a target's captured output by output ref, and a run's journal by invocation id."
tags: [cli, magus query, query, knowledge graph, search, output, ref, reference, invocation, journal, audit]
---

# magus-query

Search the knowledge graph, and read back any ref magus prints

## Synopsis

**magus** query \<terms\> [flags]

## Description

Ask the workspace what it knows. query resolves terms to nodes in the
knowledge graph and returns the ranked matches plus the induced subgraph around
them, collected up to a node budget. Its sibling explain reads the same graph: one
node's context, or with --to the chain of edges connecting it to a second node.

Terms are free text plus field matchers, and they compose: kind=spell, project=pkg/foo,
relation=uses, id=build, exclusion with kind!=op, and a regex with id=~build$. A bare word
matches names and documentation. The : grammar (kind:spell, -kind:op) still parses as a
compat alias.

query is also the retrieval verb for the refs magus prints, each an EXPLICIT
subcommand rather than a shape-routed positional, so a search term can never collide
with an id:

ref \<ref\>          Any ref, of any kind: a run (out), a guard verdict (grd),
                     an MCP payload (mcp), a path set (set), a text (txt), a job
                     spec (spec) and the rest. --kinds lists every kind with its
                     store, how long it is kept, and its reader. --limit prints
                     at most that many lines and says how many there were.
  output \<ref\>       One target run's captured output, by the output ref
                     shown when the target ran (out1a2b3c). The default prints the
                     exact bytes, so it pipes anywhere. --identity shows the run's
                     identity instead - descriptor, lineage, cache key, and the
                     digests of the key's component classes, which is the
                     machine-comparable half of a works-on-my-machine report.
                     --attempts lists the ref's stored attempts, --publish uploads
                     the output to the remote cache as a signed bundle, and --open
                     hands the bytes to the browser log viewer in a URL fragment
                     (delivered privately; never uploaded).
  invocation \<id\>    One run's journal, by the invocation id shown as inv: in
                     query output \<ref\> --identity. --secrets narrows it to the
                     credential reads - which references the run reached for and
                     through which provider, never the value - which is how an audit
                     answers "what did this run touch". Run logs are trimmed to a cap
                     by the server's RotateLogs job, so this answers for recent runs
                     rather than forever.

The graph is cache-backed under \<cache\>/knowledge and only shards whose sources
changed are rebuilt, so a query is cheap to repeat; --refresh forces a full rebuild.

## Options

**--[no-]attempts** (default: off)
: output \<ref\>: list the ref's stored attempts (newest first)

**--budget** *int*
: Max nodes in the returned neighborhood (default 50)

**--[no-]global** (default: off)
: Query across the workspaces registered in config (user.knowledge_workspaces); IDs are namespaced by workspace

**--[no-]identity** (default: off)
: output \<ref\>: show the run's identity (descriptor, lineage, cache key, component digests)

**--kind** *string*
: Restrict matches to these node kinds (comma-separated)

**--[no-]kinds** (default: off)
: ref: list every ref kind with its store, retention and reader

**--limit** *int*
: ref \<ref\>: print at most this many lines, then say how many there were (0 for all)

**--[no-]open** (default: off)
: output \<ref\>: open the captured output in the browser log viewer (delivered privately)

**--[no-]print** (default: off)
: With --open, print the viewer URL instead of launching a browser

**--[no-]publish** (default: off)
: output \<ref\>: upload this run's output to the remote cache as a signed bundle

**--[no-]refresh** (default: off)
: Force a full graph rebuild before querying

**--[no-]secrets** (default: off)
: invocation \<id\>: list only the credential reads (reference and provider, never the value)

**--[no-]stdin** (default: off)
: output: print records -o jsonl wrote, from stdin; writes nothing

**--url** *string* (default: https://eli.gladman.cc/magus/console/logs/)
: With --open, base URL of the log viewer page (override for a self-hosted mirror)

## Subcommands

**ref**
: Read back any ref magus prints, of any kind

**output**
: Retrieve one target run's captured output by output ref

**invocation**
: Read one run's journal by invocation id (--secrets for the credential reads)

## Examples

*Find a spell by name*

```sh
magus query kind=spell go
```

*What uses this target*

```sh
magus query relation=uses id=build
```

*Everything but ops*

```sh
magus query docker kind!=op
```

*Read a guard verdict*

```sh
magus query ref grd0123456789abcdef
```

*List every ref kind*

```sh
magus query ref --kinds
```

*Print a run's captured output*

```sh
magus query output out1a2b3c
```

*Compare a run's cache key*

```sh
magus query output out1a2b3c --identity
```

*Audit a run's credential reads*

```sh
magus query invocation invmsm3vcou1 --secrets
```

## See Also

[**magus**(1)](magus.md), [**magus-ls**(1)](magus-ls.md), [**magus-describe**(1)](magus-describe.md), [**magus-where**(1)](magus-where.md), [**magus-run**(1)](magus-run.md), [**magus-affected**(1)](magus-affected.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-session**(1)](magus-session.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-queue**(1)](magus-queue.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-buzz**(1)](magus-buzz.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

