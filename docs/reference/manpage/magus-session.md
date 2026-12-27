---
title: magus session
generated_from: internal/commands/registry.go
description: "One family over the repository's session store: list what magus invocations ran and the host session each ran in, list the blocks agents raised, close one by hand, and take the host-hook ingest that writes it all."
tags: [cli, magus session, sessions, attention, history, worktrees, agents, guard]
---

# magus-session

What magus invocations did and what agents are blocked on: humans read and dispose, hosts write

## Synopsis

**magus** session [ls] [flags]

## Description

One noun over the repository's session store, with a human side and a
machine side.

Humans read it. The bare command lists past magus invocations with the targets
each one ran and how those runs ended, the OS user that ran it, and the host
session it ran in (a dash when no host delivered one: the invocation is
unattributed); \`session attention\` lists the requests
agents have raised - work blocked on input or on approval - and
\`session dispose\` closes one. Nothing closes a request automatically: there is
no expiry, no severity inference and no auto-dispose flag, because a request
magus could answer by itself would not have needed a person - see the design
principles.

Agent hosts write it. Their hooks pipe every judged command through \`magus shell\`,
which records what it judged, and every attention event through \`session notify\`
(normalized; a waiting or permission outcome opens a durable request). No person
types notify; it exists to be wired. \`magus shell\` is the exception, and
deliberately so: it is the same command a person runs to ask what this workspace
would rather they ran.

The store is keyed by repository identity rather than by checkout path, so
every git worktree of one repo reads and writes the same records - what
another worktree just finished, and what it is blocked on, is visible here
without a server, a network, or a shared branch. It is append-only and never
rewritten; a line left half-written by a killed process is skipped and counted
rather than failing the read.

The listing shows this checkout's invocations; --all widens it to every checkout
of the repository. It takes --limit to bound by count and --since to bound by AGE, as a
duration back from now (2h, 45m, 168h) or an RFC3339 instant. --since compares
against each invocation's last fact, not its first, so a long one that is still
working stays listed however long ago it began.

--brief answers the listing's own question, where does the work stand, for a
model instead of a person. It prints this checkout read off disk: branch and
revision, commits not yet on the base ref, the dirty tree split by the
classifier \`magus describe file\` uses, up to a dozen live leases (editing first) with the command that
binds each one, the last recorded run's failures with the ref that holds their
output, whether any host hook config here invokes magus, and where this
workspace's rules live. Nothing in it is remembered: an agent host that
replaces a session's history with a summary can wire this to its
session-start event and hand the model state instead of prose.

## Options

**--[no-]all** (default: off)
: List invocations from every checkout of this repository, not only this one

**--[no-]brief** (default: off)
: Print this checkout's state for a session that lost its history: revision, unpushed commits, classified dirty tree, capped live leases, the last run's failures, guard wiring (--limit and --since do not apply)

**--limit** *int*
: Show at most this many invocations (0 for all)

**--since** *string*
: Show only invocations active since this point: a duration back from now (2h, 45m, 168h) or an RFC3339 timestamp

### session load options

**--file** *string*
: Read the event stream from this file instead of stdin

### session attention options

**--[no-]all** (default: off)
: List answered requests too, each with the reason given when it was disposed

### session dispose options

**--reason** *string*
: Record why the request is being closed, alongside the disposition

### session advise options

**--expect** *string*
: The start of the shell command that carries the advisory out; counts sessions that run it after being shown it

### session advisories options

**--[no-]all** (default: off)
: Also list retracted advisories

### session checkpoint options

**--agent-name** *string*
: Name of the agent host this session ran on, when one did (attribution only)

**--note** *string*
: A sentence on where the work stands

**--session** *string*
: The host's own session id for this session

**--transcript** *string*
: Path to the host's own log of this session, recorded as a pointer; magus never opens it

### session notify options

**--[no-]desktop** (default: off)
: Also raise an OS notification

**--outcome** *string*
: Outcome vocabulary for the event

## Subcommands

**ls**
: List past magus invocations and the targets they ran (the default)

**load**
: Load a normalized agent-session event stream from a host transcript

**show**
: Report one loaded session: what it ran, what the rules say, what it loaded

**hints**
: Report uptake per hint id: served, followed, rejected, reflex

**attention**
: List the open requests agents raised, oldest first; with -q, print nothing and exit 1 when the queue is empty

**dispose**
: Close one open request by id or unambiguous id prefix

**advise**
: Tell every agent session in this repository one thing, in your own words

**advisories**
: List open advisories, oldest first, with how many sessions were shown each and acted

**retract**
: Close one advisory by id or unambiguous id prefix, so no further session is shown it

**checkpoint**
: Record where the work stands, so it can be picked up later

**notify**
: Normalize an attention event and optionally notify the local desktop

## Exit status

**0**
: Sessions or requests were listed, a request was disposed, or an event was normalized and emitted. A plain listing exits 0 whether or not anything was listed, because an empty queue is the good state. notify's delivery is best-effort and never changes this: a desktop notification that could not be raised, and a durable request that could not be opened, are both reported as warnings and still exit 0.

**1**
: dispose: the request named is not in the store, or was already disposed; a request closes once and stays closed. attention with -q: the queue is empty, so a prompt or watch loop can branch on status instead of parsing the listing. notify: stdin could not be read. Text that is not a complete event envelope becomes the event's message rather than an error. load: at least one line was rejected; usable lines are still loaded and the summary is printed, so fix the adapter and run it again. show: the session named has no loaded events.

**2**
: Misuse: an unknown subcommand, an argument to a listing, or a dispose naming other than exactly one id.

## Examples

*Show recent invocations*

```sh
magus session
```

*Show today's work*

```sh
magus session --since 24h
```

*Hand a compacted session this checkout's state*

```sh
magus session --brief
```

*Full session records as JSON*

```sh
magus session -o json
```

*Load a host transcript an adapter normalized*

```sh
magus session load --file events.ndjson
```

*Read one loaded session back*

```sh
magus session show 8f1c2d4e
```

*List open attention requests*

```sh
magus session attention
```

*Ask whether anyone is waiting*

```sh
magus session attention -q
```

*Close one request, saying why*

```sh
magus session dispose att-3f9c -reason "approved and pushed by hand"
```

*Tell every agent session one thing, and count who pushes after reading it*

```sh
magus session advise "push what you have; we squash into one PR" --expect "git push"
```

*See how many sessions each advisory reached*

```sh
magus session advisories
```

*Raise a permission prompt on the desktop (host-wired)*

```sh
printf '%s\n' 'needs approval' | magus session notify --outcome permission --desktop
```

## See Also

[**magus**(1)](magus.md), [**magus-ls**(1)](magus-ls.md), [**magus-describe**(1)](magus-describe.md), [**magus-where**(1)](magus-where.md), [**magus-run**(1)](magus-run.md), [**magus-affected**(1)](magus-affected.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-query**(1)](magus-query.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-queue**(1)](magus-queue.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-buzz**(1)](magus-buzz.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

