---
title: magus queue
generated_from: internal/commands/registry.go
description: List the changes carrying merge intent, plan them into partitions of independent changes, validate speculative candidates, and merge the green ones through the provider.
tags: [cli, magus queue, merge queue, stacked changes, pull requests, ci]
---

# magus-queue

Merge approved changes through a speculative, partitioned merge queue

## Synopsis

**magus** queue \<describe|ls|plan|validate|gate|apply|reviews\> [flags]

## Description

A speculative, partitioned merge queue. A queue run has three steps, each with
the rights it needs and no more.

plan reads the changes carrying merge intent (a mergequeue.changes/v1alpha1 document on
stdin or --changes, as ls prints it), checks each one's approval at its head,
finds which changes are stacked on which, drops what conflicts with the base on
its own, and splits the rest into partitions whose affected sets are disjoint.
It writes a mergequeue.plan/v1alpha1 document.

validate runs the changes' code and needs read access only. Per partition it
builds candidates base+A, base+A+B and so on onto each other, regenerates
generated files on each, runs --gate on them, and writes a mergequeue.verdict/v1alpha1
per change to --verdicts the moment that change is decided.

apply holds the write credential and runs no change's code. It rebuilds each
green change's candidate itself and merges it through the provider, with the
change's own merge method, as soon as everything beneath it has merged. Its
\<source\> is the directory validate wrote, or run:\<run\>, the artifacts of a
validation run as the provider names it (github: \<owner\>/\<name\>/runs/\<id\>).

The checkout is the one at the global --root (default: the current directory),
and every relative path resolves against it. The provider is a built-in name
(github) or a Buzz script. Every verb prints JSONL events (mergequeue.event/v1alpha1)
on stdout; ls and describe print their document instead. The global --dry-run makes
apply report what would merge and call nothing on the provider.

### queue describe options

**--app** *app*
: app apply writes with, as the provider names it (github: a GitHub App's slug[:App ID], required with a --status-context)

**--base** *branch*
: branch the queue merges into

**--provider** *provider*
: provider: a built-in name (github) or a .buzz file

**--remote** *remote* (default: origin)
: Name of the configured remote changes and the base are fetched from

**--status-context** *string* (default: merge-queue)
: Commit status the queue posts, whose wiring is described; empty describes what the provider supports and reads no setup

**--vcs** *backend* (default: git)
: Version control backend of the checkout at --root

### queue ls options

**--base** *branch*
: branch the queue merges into

**--provider** *provider*
: provider: a built-in name (github) or a .buzz file

**--remote** *remote* (default: origin)
: Name of the configured remote changes and the base are fetched from

**--vcs** *backend* (default: git)
: Version control backend of the checkout at --root

### queue plan options

**--changes** *document* (default: -)
: The mergequeue.changes/v1alpha1 document, or \`-\` for stdin

**--depth** *int* (default: 3)
: Candidates of one partition that validate at once

**--facts** *command*
: command and its arguments, run with no shell and the fact asked for appended, answering what a change affects and which files are generated, for a build tool other than magus; without it the magus workspace at --root answers

**--out** *file*
: file the mergequeue.plan/v1alpha1 document is written to

**--parallel** *int*
: Changes admitted at once; 0 is one per CPU

**--provider** *provider*
: provider approval at each head is checked with

**--remote** *remote* (default: origin)
: Name of the configured remote changes and the base are fetched from

**--target** *target* (default: ci)
: magus target the affected set is computed for; not with --facts

**--vcs** *backend* (default: git)
: Version control backend of the checkout at --root

### queue validate options

**--env** *names*
: Comma-separated names of variables passed from this environment to the gate's own magus, as queue gate does

**--facts** *command*
: command and its arguments, run with no shell and the fact asked for appended, answering what a change affects and which files are generated, for a build tool other than magus; without it the magus workspace at --root answers

**--gate** *command*
: command and its arguments, run with no shell in each candidate's checkout with the change's affected projects added ahead of its first \`--\`; exit 0 is green

**--only** *change*
: Validate this one change; the changes beneath it in its partition are merged under it but not gated

**--parallel** *int*
: Candidates built or gated at once across every partition; 0 is one per CPU

**--regenerate** *command*
: command and its arguments, run with no shell in a candidate with the change's affected projects added ahead of its first \`--\` and the generated files to rewrite listed on stdin

**--remote** *remote* (default: origin)
: Name of the configured remote changes and the base are fetched from

**--[no-]remote-cache-read** (default: off)
: Let hooks read magus's remote cache from GitHub Actions through a loopback proxy that forwards lookups with the runner's token and refuses writes. Hooks get a stand-in token. Refused without runner credentials or a trusted key

**--setup** *command*
: command and its arguments, run with no shell in each candidate's checkout and box before --gate, with nothing appended; repeatable, run in order, and a failing one fails the gate by name

**--[no-]stdin** (default: off)
: Read the mergequeue.plan/v1alpha1 document from stdin; required

**--target** *target* (default: ci)
: magus target the affected set is computed for; not with --facts

**--vcs** *backend* (default: git)
: Version control backend of the checkout at --root

**--verdicts** *directory*
: directory the plan and the verdicts are written to, one entry per change; apply reads it as its \<source\>

### queue gate options

**--cache** *directory*
: directory the command's magus keeps its local cache tier and its spells' caches in, outside the box; empty keeps them in the box, as validate does

**--env** *names*
: Comma-separated names of variables passed from this environment to the command's own magus

**--remote** *remote* (default: origin)
: Name of the configured remote changes and the base are fetched from

**--setup** *command*
: command and its arguments, run with no shell in the box before \<command\>; repeatable, run in order, and a failing one fails the gate by name

**--stdin-file** *file*
: file handed to \<command\> on its stdin; setup commands read none

**--vcs** *backend* (default: git)
: Version control backend of the checkout at --root

### queue apply options

**--app** *app*
: app whose credential the provider writes with, as the provider names it (github: a GitHub App's slug[:App ID], required). apply refuses to start when the base requires --status-context from another integration (MGS3019)

**--base** *branch*
: branch the queue merges into; a plan naming another is refused (MGS3028), and a run: source must have run on it

**--committer** *string*
: "Name \<email\>" committing each update commit, overriding the provider's committer; with neither, a change needing one waits and apply stops

**--facts** *command*
: command and its arguments, run with no shell and the fact asked for appended, answering what a change affects and which files are generated, for a build tool other than magus; without it the magus workspace at --root answers

**--interval** *value* (default: 10s)
: How often \<source\> is read while following it. Bare numbers are seconds.

**--[no-]once** (default: off)
: Apply what \<source\> holds now and stop, rather than following it until it is complete

**--provider** *provider*
: provider: a built-in name (github) or a .buzz file

**--regenerate** *command*
: The base's regeneration command, run with no shell or credential: projects go ahead of its first \`--\`, files to rewrite on stdin. It runs only where the build tool proves the change misses its code; elsewhere apply checks the rest.

**--remote** *remote* (default: origin)
: Name of the configured remote changes and the base are fetched from

**--reproduce-gate** *command*
: The command validate's --gate is given, shown on each kick-back validation decided so its author can run it again; apply never runs it, and never takes it from a verdict

**--reproduce-regenerate** *command*
: The command validate's --regenerate is given, shown beside --reproduce-gate

**--status-context** *string* (default: merge-queue)
: Commit status the queue posts; branch protection requires it

**--target** *target* (default: ci)
: magus target the affected set is computed for; not with --facts

**--vcs** *backend* (default: git)
: Version control backend of the checkout at --root

**--workflow** *definition*
: definition a run: source must have run, started by an event that runs the base's own copy of it (github: .github/workflows/queue.yaml); required with a run: source, whose uploads are otherwise refused (MGS3027)

### queue reviews options

**--base** *branch*
: branch the change targets

**--change** *id*
: id of the change, as the provider names it (github: the pull request number)

**--[no-]dismiss** (default: off)
: Dismiss each approval that does not carry, naming what changed since it

**--facts** *command*
: command and its arguments, run with no shell and the fact asked for appended, answering what a change affects and which files are generated, for a build tool other than magus; without it the magus workspace at --root answers

**--head** *commit*
: commit the change's head must be at; when it moved, nothing is classified or dismissed

**--provider** *provider*
: provider: a built-in name (github) or a .buzz file

**--remote** *remote* (default: origin)
: Name of the configured remote changes and the base are fetched from

**--target** *target* (default: ci)
: magus target the affected set is computed for; not with --facts

**--vcs** *backend* (default: git)
: Version control backend of the checkout at --root

## Subcommands

**describe**
: Ask the provider what it supports on a base and what wiring the queue up still takes; prints the steps to run, or a mergequeue.capabilities/v1alpha1 document with -o json

**ls**
: Ask the provider for the changes carrying merge intent; prints a mergequeue.changes/v1alpha1 document

**plan**
: Check approval, find stacks, drop what conflicts with the base, and partition by affected set

**validate**
: Build and gate a candidate per change, writing each verdict the moment it is decided (read access only)

**gate**
: Run a command in a checkout of HEAD boxed and sandboxed exactly as validate runs --gate in a candidate

**apply**
: Rebuild and merge the green verdicts \<source\> holds as they arrive (holds the write credential; runs no change's code)

**reviews**
: Classify the change since each approval standing on a change, as the queue admits it, and dismiss the approvals it does not carry with --dismiss

## Examples

*Print the commands that wire the queue up*

```sh
magus queue describe --provider github --base main
```

*Print the commands that move it onto your own GitHub App*

```sh
magus queue describe --provider github --base main --app acme-magus-queue
```

*The same for a private app whose App ID GitHub hides*

```sh
magus queue describe --provider github --base main --app acme-magus-queue:2034567
```

*List what carries merge intent*

```sh
magus queue ls --provider github --base main > changes.json
```

*Plan it*

```sh
magus queue plan --provider github --out plan.json < changes.json
```

*Validate every candidate*

```sh
magus queue validate --stdin --verdicts verdicts --gate 'magus run ci' < plan.json
```

*Gate HEAD in the box validate gives a candidate*

```sh
magus queue gate --sandbox=required -- magus run ci
```

*Merge the green ones as they arrive*

```sh
magus queue apply --provider github --base main verdicts
```

*Merge from a validation run's artifacts*

```sh
magus queue apply --provider github --base main --workflow .github/workflows/queue.yaml run:acme/widgets/runs/7
```

*Plan with a provider of your own*

```sh
magus queue plan --provider providers/gitlab.buzz --out plan.json < changes.json
```

*Say whether each approval on a pull request carries over the change since it*

```sh
magus queue reviews --provider github --base main --change 482
```

*Dismiss the approvals it does not carry*

```sh
magus queue reviews --provider github --base main --change 482 --dismiss
```

## See Also

[**magus**(1)](magus.md), [**magus-ls**(1)](magus-ls.md), [**magus-describe**(1)](magus-describe.md), [**magus-where**(1)](magus-where.md), [**magus-run**(1)](magus-run.md), [**magus-affected**(1)](magus-affected.md), [**magus-x**(1)](magus-x.md), [**magus-clean**(1)](magus-clean.md), [**magus-shell**(1)](magus-shell.md), [**magus-query**(1)](magus-query.md), [**magus-refs**(1)](magus-refs.md), [**magus-explain**(1)](magus-explain.md), [**magus-graph**(1)](magus-graph.md), [**magus-diff**(1)](magus-diff.md), [**magus-vcs**(1)](magus-vcs.md), [**magus-session**(1)](magus-session.md), [**magus-job**(1)](magus-job.md), [**magus-notes**(1)](magus-notes.md), [**magus-server**(1)](magus-server.md), [**magus-mcp**(1)](magus-mcp.md), [**magus-watch**(1)](magus-watch.md), [**magus-events**(1)](magus-events.md), [**magus-buzz**(1)](magus-buzz.md), [**magus-spell**(1)](magus-spell.md), [**magus-agent**(1)](magus-agent.md), [**magus-init**(1)](magus-init.md), [**magus-doctor**(1)](magus-doctor.md), [**magus-config**(1)](magus-config.md), [**magus-self**(1)](magus-self.md), [**magus-version**(1)](magus-version.md)

