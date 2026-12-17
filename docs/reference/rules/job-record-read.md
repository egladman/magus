---
title: "job-record-read: a text tool or the host's read tool over a job record that was never forked"
description: "A deny rule by default: it refuses a text tool or the host's read tool over a job record that was never forked, and names what to run instead."
tags: [guard, rules, job-record-read, deny]
---

# job-record-read

A deny rule by default: it refuses a text tool or the host's read tool over a job record that was never forked, and names what to run instead.

## What it catches

A text tool or the host's read tool over a job record that was never forked.

## Why

cat, jq, head, tail, grep, sed, awk, less and the like print a record as escaped JSON, the instructions on one line and every write path in full. The refusal names `magus describe job --stdin < <path>`, which prints the record the way a live job reads and lists what a fork would refuse it for, without forking it. A record is known by its content: a .json or .jsonl file whose first value carries an id and an api_version in the safetyscissors.job group. Only the first 64 KiB are read. A job store's first line is its header, which carries no id, so reading a store is not refused; nor is a job result, whose group is another.

## Default and override

By default this rule takes the decision `deny`. A workspace sets it by name, in its root
magusfile, to `deny`, `advise` or `off`:

```buzz
magus\guard.builtins({"job-record-read": "advise"})
```

A loosening takes effect once it is committed; a tightening applies at once.

## Seeing it

A verdict names its rule in brackets, which is how you got here:

```text
deny [job-record-read]: ...
```

A workspace that sets this rule to `advise` sees `advise [job-record-read]: ...` instead.

`magus describe rule job-record-read` prints the same entry at a terminal, and
`magus describe rules` lists every rule this workspace enforces.

## See also

- [All rules](index.md) - what this workspace enforces, deny first
- [The guard](../../guides/integrations/agents/guard.md) - how a verdict is reached and wired
- [Setting a built-in rule](../../guides/integrations/agents/guard.md#setting-a-built-in-rule) - how a workspace changes this default
